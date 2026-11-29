package terminal

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/creack/pty"
	"github.com/gorilla/websocket"
)

type WorkspaceProvider interface {
	Current() string
	OnChange(func(string))
}

// subscriber is one websocket attached to a shared terminal session. Each has
// its own write mutex so concurrent broadcasts to different subscribers don't
// serialize through a single lock, while writes to the *same* socket stay ordered.
type subscriber struct {
	conn *websocket.Conn
	wmu  sync.Mutex
}

// write serializes a single message to this subscriber's socket.
func (sub *subscriber) write(msgType int, data []byte) error {
	sub.wmu.Lock()
	defer sub.wmu.Unlock()
	return sub.conn.WriteMessage(msgType, data)
}

// session holds a persistent pty shared by all subscribers in a room. The pty
// survives websocket reconnects and is fanned out to every connected subscriber.
type session struct {
	id      string
	key     string
	muxName string
	ptmx    *os.File
	cmd     *exec.Cmd
	mu      sync.Mutex               // guards subs + closed
	subs    map[*subscriber]struct{} // all connected viewers (shared terminal)
	pmu     sync.Mutex               // serializes input writes to the pty
	buf     *ringBuffer              // scrollback buffer for replay on (re)connect
	done    chan struct{}
	closed  bool
}

// addSub registers a websocket as a subscriber and returns its handle.
func (s *session) addSub(conn *websocket.Conn) *subscriber {
	sub := &subscriber{conn: conn}
	s.mu.Lock()
	s.subs[sub] = struct{}{}
	s.mu.Unlock()
	return sub
}

// removeSub detaches a subscriber (does not kill the pty — the session persists).
func (s *session) removeSub(sub *subscriber) {
	s.mu.Lock()
	delete(s.subs, sub)
	s.mu.Unlock()
}

// subCount reports how many viewers are currently attached.
func (s *session) subCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.subs)
}

// broadcast writes data to every subscriber, pruning any that error. Subscribers
// are snapshotted under the lock, then written to outside it so a slow/blocked
// socket can't stall the pty reader while holding s.mu.
func (s *session) broadcast(msgType int, data []byte) {
	s.mu.Lock()
	subs := make([]*subscriber, 0, len(s.subs))
	for sub := range s.subs {
		subs = append(subs, sub)
	}
	s.mu.Unlock()

	var dead []*subscriber
	for _, sub := range subs {
		if err := sub.write(msgType, data); err != nil {
			dead = append(dead, sub)
		}
	}
	if len(dead) > 0 {
		s.mu.Lock()
		for _, sub := range dead {
			delete(s.subs, sub)
			sub.conn.Close()
		}
		s.mu.Unlock()
	}
}

// closeConns closes and clears all subscriber sockets. Caller must hold s.mu.
func (s *session) closeConns() {
	for sub := range s.subs {
		sub.conn.Close()
	}
	s.subs = make(map[*subscriber]struct{})
}

// ringBuffer stores the last N bytes of terminal output for replay on reconnect.
type ringBuffer struct {
	mu   sync.Mutex
	data []byte
	max  int
}

func newRingBuffer(size int) *ringBuffer {
	return &ringBuffer{data: make([]byte, 0, size), max: size}
}

func (rb *ringBuffer) Write(p []byte) {
	rb.mu.Lock()
	defer rb.mu.Unlock()
	rb.data = append(rb.data, p...)
	if len(rb.data) > rb.max {
		rb.data = rb.data[len(rb.data)-rb.max:]
	}
}

func (rb *ringBuffer) Bytes() []byte {
	rb.mu.Lock()
	defer rb.mu.Unlock()
	out := make([]byte, len(rb.data))
	copy(out, rb.data)
	return out
}

// parseOrigins splits a space-separated frame_ancestors value into a set of
// allowed origin strings.  Each entry should be an origin like
// "https://vulos.org" (no trailing slash, no path).
func parseOrigins(frameAncestors string) map[string]struct{} {
	set := make(map[string]struct{})
	for _, o := range strings.Fields(frameAncestors) {
		set[o] = struct{}{}
	}
	return set
}

// checkOrigin enforces WebSocket origin validation.
//
//   - No Origin header (e.g. a native tool or curl) → allowed (non-browser client).
//   - Origin matches the Host header → same-origin → allowed.
//   - Origin is in the allowedOrigins set (from frame_ancestors config) → allowed
//     so that the Vulos OS shell, which legitimately embeds wede in an iframe,
//     can also open the terminal WebSocket.
//   - Anything else → rejected.
func checkOrigin(r *http.Request, allowedOrigins map[string]struct{}) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		// No Origin header: non-browser client (e.g. curl, native app). Allow.
		return true
	}

	// Derive the expected same-origin value from the Host header.
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	// X-Forwarded-Proto from a trusted reverse proxy takes precedence.
	if proto := r.Header.Get("X-Forwarded-Proto"); proto == "https" || proto == "http" {
		scheme = proto
	}
	selfOrigin := scheme + "://" + r.Host
	if origin == selfOrigin {
		return true
	}

	// Allowed cross-origin embedding (e.g. Vulos shell).
	if _, ok := allowedOrigins[origin]; ok {
		return true
	}

	log.Printf("[terminal] rejected WebSocket upgrade from origin %q (host=%s)", origin, r.Host)
	return false
}

type Handler struct {
	ws          WorkspaceProvider
	workspace   string
	persistMode string
	driver      *multiplexerDriver
	mu          sync.Mutex
	sessions    map[string]*session
	upgrader    websocket.Upgrader
	termNextId  int // sequential counter for terminal IDs (1-based)
}

// New creates a terminal handler.  allowedOrigins is the space-separated list
// from the frame_ancestors config (e.g. "https://vulos.org").  When empty,
// only same-origin WebSocket upgrades are allowed.
func New(ws WorkspaceProvider, allowedOrigins string) *Handler {
	return NewWithOptions(ws, allowedOrigins, Options{})
}

func NewWithOptions(ws WorkspaceProvider, allowedOrigins string, options Options) *Handler {
	allowed := parseOrigins(allowedOrigins)
	h := &Handler{
		ws:          ws,
		workspace:   options.Workspace,
		persistMode: options.PersistMode,
		driver:      newMultiplexerDriver(options.PersistMode),
		sessions:    make(map[string]*session),
		upgrader: websocket.Upgrader{
			CheckOrigin: func(r *http.Request) bool {
				return checkOrigin(r, allowed)
			},
		},
	}
	// Kill all terminal sessions when workspace changes so new ones open in the new directory
	ws.OnChange(func(string) {
		h.mu.Lock()
		for key, s := range h.sessions {
			s.mu.Lock()
			s.closeConns()
			if s.ptmx != nil {
				s.ptmx.Close()
			}
			if s.cmd != nil && s.cmd.Process != nil {
				_ = s.cmd.Process.Kill()
			}
			s.closed = true
			s.mu.Unlock()
			delete(h.sessions, key)
		}
		h.mu.Unlock()
	})
	return h
}

func (h *Handler) SetPersistMode(mode string) {
	h.mu.Lock()
	if mode == "" {
		mode = "none"
	}
	if h.persistMode == mode {
		h.mu.Unlock()
		return
	}
	for key, s := range h.sessions {
		s.mu.Lock()
		s.closeConns()
		if s.ptmx != nil {
			_ = s.ptmx.Close()
		}
		if s.cmd != nil && s.cmd.Process != nil {
			_ = s.cmd.Process.Kill()
		}
		s.closed = true
		s.mu.Unlock()
		delete(h.sessions, key)
	}
	h.termNextId = 0
	h.persistMode = mode
	h.driver = newMultiplexerDriver(mode)
	h.mu.Unlock()
}

// Close terminates every terminal session owned by this handler — closing the
// active websocket, the PTY, and killing the shell process. Called when the
// owning room is closed.
func (h *Handler) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for key, s := range h.sessions {
		s.mu.Lock()
		s.closeConns()
		if s.ptmx != nil {
			s.ptmx.Close()
		}
		if s.cmd != nil && s.cmd.Process != nil {
			s.cmd.Process.Kill() //nolint:errcheck
		}
		s.closed = true
		s.mu.Unlock()
		delete(h.sessions, key)
	}
}

func (h *Handler) sessionIdentity(id, context, dir string) (string, string, string) {
	if h.driver == nil {
		return id, "", ""
	}
	root := terminalDirectory(h.ws.Current(), dir)
	prefix := multiplexerSessionPrefix(h.persistMode, h.workspace, context, root, "")
	suffix := strings.TrimPrefix(id, "term-")
	if suffix == "" || suffix == id || strings.Trim(suffix, "0123456789") != "" {
		hash := sha256.Sum256([]byte(id))
		suffix = "id-" + hex.EncodeToString(hash[:4])
	}
	name := prefix + suffix
	return name, name, prefix
}

func parseTerminalID(id string) (int, bool) {
	if !strings.HasPrefix(id, "term-") {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimPrefix(id, "term-"))
	return n, err == nil && n > 0
}

func terminalDirectory(root, requested string) string {
	if root == "" {
		root, _ = os.UserHomeDir()
	}
	if requested == "" || filepath.IsAbs(requested) {
		return root
	}
	candidate := filepath.Clean(filepath.Join(root, requested))
	rel, err := filepath.Rel(root, candidate)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return root
	}
	info, err := os.Stat(candidate)
	if err != nil || !info.IsDir() {
		return root
	}
	return candidate
}

func (h *Handler) getOrCreateSession(id string, scope ...string) (*session, bool, error) {
	context, requestedDir := "", ""
	if len(scope) > 0 {
		context = scope[0]
	}
	if len(scope) > 1 {
		requestedDir = scope[1]
	}
	h.mu.Lock()
	defer h.mu.Unlock()

	key, muxName, _ := h.sessionIdentity(id, context, requestedDir)
	if s, ok := h.sessions[key]; ok && !s.closed {
		log.Printf("[terminal] reattaching to existing session %q (buf=%d bytes)", id, len(s.buf.data))
		return s, true, nil
	}
	log.Printf("[terminal] creating new session %q (existing sessions: %d)", id, len(h.sessions))

	shell := os.Getenv("SHELL")
	if shell == "" {
		if runtime.GOOS == "windows" {
			shell = "cmd.exe"
		} else {
			shell = "/bin/bash"
		}
	}

	dir := terminalDirectory(h.ws.Current(), requestedDir)
	var cmd *exec.Cmd
	if h.driver != nil {
		cmd = h.driver.command(muxName, dir)
	} else {
		cmd = exec.Command(shell, "-l")
		cmd.Dir = dir
	}
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}
	cmd.Env = append(cmd.Env, "TERM=xterm-256color")

	ptmx, err := pty.Start(cmd)
	if err != nil {
		return nil, false, err
	}

	// Set a safe default size so full-screen apps (nvim, top, etc.) work
	// even before the first resize message arrives from the client.
	pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80}) //nolint:errcheck

	s := &session{
		id:      id,
		key:     key,
		muxName: muxName,
		ptmx:    ptmx,
		cmd:     cmd,
		subs:    make(map[*subscriber]struct{}),
		buf:     newRingBuffer(64 * 1024), // 64KB scrollback
		done:    make(chan struct{}),
	}
	h.sessions[key] = s

	// pty reader goroutine — reads from the pty and fans output out to every
	// connected subscriber (shared terminal), buffering for late-joiner replay.
	go func() {
		buf := make([]byte, 32768)
		for {
			n, err := ptmx.Read(buf)
			if err != nil {
				s.mu.Lock()
				s.closed = true
				s.closeConns()
				s.mu.Unlock()
				close(s.done)
				h.mu.Lock()
				delete(h.sessions, key)
				h.mu.Unlock()
				return
			}
			data := make([]byte, n)
			copy(data, buf[:n])
			s.buf.Write(data)
			s.broadcast(websocket.BinaryMessage, data)
		}
	}()

	return s, false, nil
}

// CloseSession terminates a single terminal session by id. A "close" request is
// demoted to a plain detach (hide) when another viewer is still attached, so one
// user closing the tab doesn't kill the PTY that others are using. Returns
// "closed" when the PTY was actually killed, "detached" when the request was
// demoted, or "not-found".
func (h *Handler) CloseSession(id string, scope ...string) string {
	context, dir := "", ""
	if len(scope) > 0 {
		context = scope[0]
	}
	if len(scope) > 1 {
		dir = scope[1]
	}
	h.mu.Lock()
	key, muxName, _ := h.sessionIdentity(id, context, dir)
	s, ok := h.sessions[key]
	if !ok || s.closed {
		driver := h.driver
		h.mu.Unlock()
		if driver != nil && muxName != "" {
			if err := driver.kill(muxName); err == nil {
				return "closed"
			}
		}
		return "not-found"
	}
	s.mu.Lock()
	others := len(s.subs) > 1
	if others {
		// Keep the pty alive for the remaining viewers; the PTY persists until
		// the last viewer leaves or the workspace closes.
		s.mu.Unlock()
		h.mu.Unlock()
		return "detached"
	}
	s.closeConns()
	if s.ptmx != nil {
		s.ptmx.Close()
	}
	if s.cmd != nil && s.cmd.Process != nil {
		s.cmd.Process.Kill() //nolint:errcheck
	}
	if h.driver != nil && s.muxName != "" {
		_ = h.driver.kill(s.muxName)
	}
	s.closed = true
	s.mu.Unlock()
	delete(h.sessions, key)
	h.mu.Unlock()
	return "closed"
}

// HandleClose closes a single terminal session by id (POST body {id} or query
// id). The id is the client terminal id; the session key is "term-<id>". A
// "close" is demoted to a plain detach when another viewer is still attached, so
// one user closing the tab doesn't kill the shared PTY. Responds with the
// outcome so the client knows whether the PTY was actually killed.
func (h *Handler) HandleClose(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		body, _ := io.ReadAll(r.Body)
		var payload struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(body, &payload) == nil {
			id = payload.ID
		}
	}
	sessionKey := "term-" + id
	outcome := h.CloseSession(sessionKey, r.URL.Query().Get("context"), r.URL.Query().Get("dir"))
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"id": id, "result": outcome})
}

// NextTermID returns the next sequential terminal ID. The ID is 1-based and
// increments atomically so two users in different browser tabs never get the
// same ID. Before incrementing, it scans existing sessions to ensure the counter
// is at least as high as any existing session ID (handles server restarts).
// The returned ID is used as the PTY session key "term-<id>".
func (h *Handler) NextTermID(scope ...string) int {
	context, dir := "", ""
	if len(scope) > 0 {
		context = scope[0]
	}
	if len(scope) > 1 {
		dir = scope[1]
	}
	h.mu.Lock()
	// Scan existing sessions to find the max ID — this ensures the counter
	// never goes backward after a server restart.
	maxId := h.termNextId
	prefix := ""
	if h.driver != nil {
		prefix = multiplexerSessionPrefix(h.persistMode, h.workspace, context, h.ws.Current(), dir)
	}
	for _, s := range h.sessions {
		if prefix != "" && !strings.HasPrefix(s.key, prefix) {
			continue
		}
		if n, ok := parseTerminalID(s.id); ok && n > maxId {
			maxId = n
		}
	}
	if h.driver != nil {
		if names, err := h.driver.list(prefix); err == nil {
			for _, name := range names {
				if n, ok := terminalSuffix(name, prefix); ok && n > maxId {
					maxId = n
				}
			}
		} else {
			log.Printf("[terminal] could not list %s sessions: %v", h.persistMode, err)
		}
	}
	h.termNextId = maxId + 1
	id := h.termNextId
	h.mu.Unlock()
	return id
}

// HandleNextTermID serves GET /terminal/next-id — returns the next sequential
// terminal ID so the frontend can create a new terminal tab with a unique key.
func (h *Handler) HandleNextTermID(w http.ResponseWriter, r *http.Request) {
	id := h.NextTermID(r.URL.Query().Get("context"), r.URL.Query().Get("dir"))
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"id": id})
}

// ListSessions returns active session IDs via HTTP.
func (h *Handler) ListSessions(w http.ResponseWriter, r *http.Request) {
	context, dir := r.URL.Query().Get("context"), r.URL.Query().Get("dir")
	h.mu.Lock()
	ids := make([]string, 0, len(h.sessions))
	prefix := ""
	if h.driver != nil {
		prefix = multiplexerSessionPrefix(h.persistMode, h.workspace, context, h.ws.Current(), dir)
	}
	for _, s := range h.sessions {
		if prefix != "" && !strings.HasPrefix(s.key, prefix) {
			continue
		}
		if !s.closed {
			ids = append(ids, s.id)
		}
	}
	driver := h.driver
	h.mu.Unlock()
	if driver != nil {
		if names, err := driver.list(prefix); err == nil {
			seen := make(map[string]bool, len(ids))
			for _, id := range ids {
				seen[id] = true
			}
			for _, name := range names {
				if n, ok := terminalSuffix(name, prefix); ok {
					id := "term-" + strconv.Itoa(n)
					if !seen[id] {
						ids = append(ids, id)
						seen[id] = true
					}
				}
			}
		} else {
			log.Printf("[terminal] could not list %s sessions: %v", driver.mode, err)
		}
	}
	sort.Strings(ids)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"sessions": ids})
}

func (h *Handler) HandleWS(w http.ResponseWriter, r *http.Request) {
	// The auth token is conveyed via the "auth.<token>" WebSocket subprotocol so
	// it never appears in server access logs.  The Middleware already validated
	// the request before this handler is reached; we echo the chosen subprotocol
	// back to the client so the browser's WebSocket handshake succeeds.
	var chosenProto string
	for _, p := range websocket.Subprotocols(r) {
		if strings.HasPrefix(p, "auth.") {
			chosenProto = p
			break
		}
	}
	var upgradeHeader http.Header
	if chosenProto != "" {
		upgradeHeader = http.Header{"Sec-Websocket-Protocol": {chosenProto}}
	}

	conn, err := h.upgrader.Upgrade(w, r, upgradeHeader)
	if err != nil {
		log.Println("websocket upgrade error:", err)
		return
	}

	// Session ID from query param only (token no longer passed in URL).
	sessionID := r.URL.Query().Get("session")
	if sessionID == "" {
		// Fallback: derive session from the token subprotocol value so existing
		// single-tab sessions continue to work even without an explicit session param.
		if chosenProto != "" {
			sessionID = strings.TrimPrefix(chosenProto, "auth.")
		}
	}

	log.Printf("[terminal] ws connect: session=%q", sessionID)
	s, reconnected, err := h.getOrCreateSession(sessionID, r.URL.Query().Get("context"), r.URL.Query().Get("dir"))
	if err != nil {
		log.Println("pty start error:", err)
		conn.WriteMessage(websocket.TextMessage, []byte("Error starting terminal: "+err.Error()))
		conn.Close()
		return
	}

	// Attach this connection as a subscriber (shared terminal — existing viewers
	// stay connected). _ = reconnected: replay is now unconditional below.
	_ = reconnected
	sub := s.addSub(conn)

	// Replay scrollback so a (re)joining viewer immediately sees the current
	// screen state. Harmless for a brand-new session (empty buffer).
	if replay := s.buf.Bytes(); len(replay) > 0 {
		sub.write(websocket.BinaryMessage, replay) //nolint:errcheck
	}

	// Per-connection ping/pong keepalive.
	conn.SetReadDeadline(time.Now().Add(60 * time.Second)) //nolint:errcheck
	conn.SetPongHandler(func(string) error {
		conn.SetReadDeadline(time.Now().Add(60 * time.Second)) //nolint:errcheck
		return nil
	})
	connDone := make(chan struct{})
	go func() {
		ticker := time.NewTicker(25 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if err := sub.write(websocket.PingMessage, nil); err != nil {
					return
				}
			case <-connDone:
				return
			case <-s.done:
				return
			}
		}
	}()

	// websocket -> pty. Any subscriber may type (multi-writer); pty writes are
	// serialized via s.pmu. Resize uses a last-writer-wins policy: the most
	// recent client's dimensions apply to the shared pty.
	log.Printf("[terminal] session %q: subscriber attached (viewers=%d)", sessionID, s.subCount())
	for {
		msgType, msg, err := conn.ReadMessage()
		if err != nil {
			// This viewer disconnected — detach but keep the pty alive for others.
			s.removeSub(sub)
			conn.Close()
			close(connDone)
			return
		}
		if msgType == websocket.TextMessage {
			var resize struct {
				Type string `json:"type"`
				Cols int    `json:"cols"`
				Rows int    `json:"rows"`
			}
			if json.Unmarshal(msg, &resize) == nil && resize.Type == "resize" {
				// Ignore degenerate sizes: a buggy client can send null/0 (e.g.
				// NaN serialised as null), and a 0x0 winsize breaks full-screen
				// apps like vim/top.
				if resize.Cols <= 0 || resize.Rows <= 0 {
					continue
				}
				pty.Setsize(s.ptmx, &pty.Winsize{ //nolint:errcheck
					Rows: uint16(resize.Rows),
					Cols: uint16(resize.Cols),
				})
				continue
			}
		}
		s.pmu.Lock()
		_, werr := io.WriteString(s.ptmx, string(msg))
		s.pmu.Unlock()
		if werr != nil {
			s.removeSub(sub)
			conn.Close()
			close(connDone)
			return
		}
	}
}
