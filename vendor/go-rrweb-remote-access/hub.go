package rrwebremoteaccess

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

type ClientInfo struct {
	ID       string `json:"id"`
	TabID    string `json:"tab_id"`
	Name     string `json:"name"`
	Who      string `json:"who"`
	URL      string `json:"url"`
	Title    string `json:"title"`
	Watching bool   `json:"watching"`
	Watchers int    `json:"watchers"`
}

// clientGrace keeps a client entry alive briefly after its socket drops so a
// reload or short network blip can reconnect under the same tab id without
// tearing down the viewer.
const clientGrace = 20 * time.Second

const (
	websocketKeepaliveInterval = 20 * time.Second
	websocketKeepaliveTimeout  = 10 * time.Second
)

type client struct {
	info              ClientInfo
	conn              *Conn
	goneTimer         *time.Timer
	watchers          int
	inviteSent        bool
	events            int64
	payload           int64
	watchSeq          int64
	canvasActive      bool
	canvasPresent     bool
	canvasDivisor     int
	canvasWebPQuality float64
	env               json.RawMessage
	recorder          *recorder
}

type Conn struct {
	ws               *websocket.Conn
	writeMu          sync.Mutex
	role             string
	clientID         string
	target           string
	wire             *countingConn
	compressed       bool
	awaitingSnapshot bool
	clientIP         string
	userAgent        string
	origin           string
}

func (c *Conn) wireIn() int64 {
	if c.wire == nil {
		return 0
	}
	return c.wire.readBytes.Load()
}

func (c *Conn) wireOut() int64 {
	if c.wire == nil {
		return 0
	}
	return c.wire.writeBytes.Load()
}

func newConn(ws *websocket.Conn, role string) *Conn {
	return &Conn{ws: ws, role: role}
}

func (c *Conn) send(v any) {
	if c.ws == nil {
		return
	}
	data, err := json.Marshal(v)
	if err != nil {
		log.Printf("ws marshal (%s): %v", c.role, err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := c.ws.Write(ctx, websocket.MessageText, data); err != nil {
		log.Printf("ws write (%s): %v", c.role, err)
	}
}

type inMsg struct {
	Type        string          `json:"type"`
	Who         string          `json:"who"`
	Name        string          `json:"name"`
	URL         string          `json:"url"`
	Title       string          `json:"title"`
	Target      string          `json:"target"`
	Event       json.RawMessage `json:"event"`
	Stream      string          `json:"stream"`
	Control     json.RawMessage `json:"control"`
	Result      json.RawMessage `json:"result"`
	Accepted    bool            `json:"accepted"`
	Active      bool            `json:"active"`
	Present     bool            `json:"present"`
	Divisor     int             `json:"divisor"`
	WebPQuality float64         `json:"webpQuality"`
	Client      json.RawMessage `json:"client"`
}

type Hub struct {
	cfg               *Config
	mu                sync.Mutex
	clients           map[string]*client
	supports          map[*Conn]struct{}
	pending           map[string][]*Conn
	names             map[string]string
	keepaliveInterval time.Duration
	keepaliveTimeout  time.Duration
}

func NewHub(cfg *Config) *Hub {
	h := &Hub{
		cfg:               cfg,
		clients:           make(map[string]*client),
		supports:          make(map[*Conn]struct{}),
		pending:           make(map[string][]*Conn),
		names:             make(map[string]string),
		keepaliveInterval: websocketKeepaliveInterval,
		keepaliveTimeout:  websocketKeepaliveTimeout,
	}
	h.loadNameCache()
	return h
}

func randomID(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// Names can be assigned to an id before the page connects, so a prepared link
// can be handed out and the dashboard already knows which page it points at.
func (h *Hub) loadNameCache() {
	if h.cfg.NameCache == "" {
		return
	}
	data, err := os.ReadFile(h.cfg.NameCache)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("read name cache %q: %v", h.cfg.NameCache, err)
		}
		return
	}
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		id, name, ok := strings.Cut(line, "\t")
		if !ok {
			log.Printf("name cache %s:%d: missing tab separator; ignored", h.cfg.NameCache, i+1)
			continue
		}
		id = sanitizeID(id)
		if id == "" {
			continue
		}
		name = sanitizeName(name)
		if name == "" {
			delete(h.names, id)
		} else {
			h.names[id] = name
		}
	}
	log.Printf("name cache loaded: %s (%d names)", h.cfg.NameCache, len(h.names))
}

func (h *Hub) appendNameCache(id, name string) error {
	if h.cfg.NameCache == "" {
		return nil
	}
	f, err := os.OpenFile(h.cfg.NameCache, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(f, "%s\t%s\n", id, name); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func sanitizeID(id string) string {
	id = strings.TrimSpace(id)
	id = strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' || r < 0x20 {
			return -1
		}
		return r
	}, id)
	runes := []rune(id)
	if len(runes) > 80 {
		id = string(runes[:80])
	}
	return id
}

func sanitizeName(name string) string {
	name = strings.TrimSpace(name)
	name = strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' || r < 0x20 {
			return ' '
		}
		return r
	}, name)
	name = strings.Join(strings.Fields(name), " ")
	runes := []rune(name)
	if len(runes) > 80 {
		name = string(runes[:80])
	}
	return name
}

func (h *Hub) setName(target, name string) {
	target = sanitizeID(target)
	if target == "" {
		return
	}
	name = sanitizeName(name)
	h.mu.Lock()
	if name == "" {
		delete(h.names, target)
	} else {
		h.names[target] = name
	}
	if cl := h.clients[target]; cl != nil {
		cl.info.Name = name
	}
	err := h.appendNameCache(target, name)
	h.mu.Unlock()
	if err != nil {
		log.Printf("name cache append %q: %v", h.cfg.NameCache, err)
	}
	h.broadcastList()
	h.broadcastName(target, name)
	h.broadcastNames()
}

func (h *Hub) broadcastName(target, name string) {
	h.mu.Lock()
	targets := make([]*Conn, 0, len(h.supports))
	for s := range h.supports {
		targets = append(targets, s)
	}
	h.mu.Unlock()
	payload := map[string]any{"type": "name", "target": target, "name": name}
	for _, s := range targets {
		s.send(payload)
	}
}

func (h *Hub) sendName(c *Conn, target string) {
	target = sanitizeID(target)
	if target == "" {
		return
	}
	h.mu.Lock()
	name := h.names[target]
	h.mu.Unlock()
	c.send(map[string]any{"type": "name", "target": target, "name": name})
}

func (h *Hub) namesPayload() map[string]any {
	h.mu.Lock()
	entries := make([]map[string]string, 0, len(h.names))
	for id, name := range h.names {
		entries = append(entries, map[string]string{"id": id, "name": name})
	}
	h.mu.Unlock()
	sort.Slice(entries, func(i, j int) bool {
		if entries[i]["name"] != entries[j]["name"] {
			return entries[i]["name"] < entries[j]["name"]
		}
		return entries[i]["id"] < entries[j]["id"]
	})
	return map[string]any{"type": "names", "names": entries}
}

func (h *Hub) broadcastNames() {
	payload := h.namesPayload()
	h.mu.Lock()
	targets := make([]*Conn, 0, len(h.supports))
	for s := range h.supports {
		targets = append(targets, s)
	}
	h.mu.Unlock()
	for _, s := range targets {
		s.send(payload)
	}
}

func (h *Hub) namesSnapshot() map[string]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make(map[string]string, len(h.names))
	for id, name := range h.names {
		out[id] = name
	}
	return out
}

func (h *Hub) addClient(c *Conn, id, who string) bool {
	id = sanitizeID(id)
	if id == "" {
		id = randomID(8)
	}
	who = sanitizeWho(who)
	h.mu.Lock()
	if h.cfg.Control == "off" {
		h.mu.Unlock()
		return false
	}
	if existing := h.clients[id]; existing != nil && existing.conn != nil && existing.conn != c {
		// sessionStorage can be copied when a browser duplicates or opens a tab.
		// Keep both live pages addressable rather than replacing the first socket.
		for {
			id = randomID(8)
			if h.clients[id] == nil {
				break
			}
		}
	}
	c.clientID = id
	// A page that reconnects (e.g. after a reload) keeps its id. Carry active
	// watchers over to the new connection so the viewer continues without
	// asking again, and cancel any pending grace timer.
	watchers := 0
	needInvite := false
	name := h.names[id]
	cl := h.clients[id]
	if cl != nil {
		if cl.goneTimer != nil {
			cl.goneTimer.Stop()
			cl.goneTimer = nil
		}
		watchers = cl.watchers
		if who != "" {
			cl.info.Who = who
		}
		cl.info.Name = name
		cl.info.Watching = watchers > 0
		cl.info.Watchers = watchers
		cl.events = 0
		cl.payload = 0
		needInvite = len(h.pending[id]) > 0
		cl.inviteSent = needInvite
	} else {
		cl = &client{
			info: ClientInfo{
				ID:       id,
				TabID:    id,
				Name:     name,
				Who:      who,
				Watching: false,
				Watchers: 0,
			},
			canvasDivisor:     h.cfg.ControlCanvasQuality,
			canvasWebPQuality: h.cfg.ControlCanvasWebPQuality,
		}
		h.clients[id] = cl
	}
	cl.conn = c
	cl.info.URL = ""
	cl.info.Title = ""
	canControl := h.cfg.Control != "no"
	canvasActive := cl.canvasActive
	canvasDivisor := cl.canvasDivisor
	canvasWebPQuality := cl.canvasWebPQuality
	h.mu.Unlock()

	c.send(map[string]any{"type": "identity", "id": id})
	if watchers > 0 {
		c.send(map[string]any{
			"type":              "watch-start",
			"id":                id,
			"canControl":        canControl,
			"canvasActive":      canvasActive,
			"canvasTiling":      h.canvasTiling(),
			"canvasDivisor":     canvasDivisor,
			"canvasWebpQuality": canvasWebPQuality,
			"canvasCheckSecs":   h.cfg.ControlCanvasCheckSecs,
		})
	}
	if needInvite {
		c.send(map[string]any{"type": "watch-request"})
	}
	h.broadcastList()
	log.Printf("client connected: id=%s name=%q who=%q watchers=%d", id, name, who, watchers)
	return true
}

func sanitizeWho(who string) string {
	who = strings.TrimSpace(who)
	name := []rune(who)
	if len(name) > 80 {
		who = string(name[:80])
	}
	return who
}

func (h *Hub) addSupport(c *Conn) bool {
	h.mu.Lock()
	if h.cfg.Control == "off" {
		h.mu.Unlock()
		return false
	}
	h.supports[c] = struct{}{}
	h.mu.Unlock()
	c.send(h.listPayload())
	log.Printf("support connected")
	return true
}

func (h *Hub) closeAll() {
	h.mu.Lock()
	connections := make(map[*Conn]struct{}, len(h.clients)+len(h.supports))
	for _, cl := range h.clients {
		connections[cl.conn] = struct{}{}
	}
	for c := range h.supports {
		connections[c] = struct{}{}
	}
	h.mu.Unlock()

	for c := range connections {
		if c != nil && c.ws != nil {
			c.ws.CloseNow()
		}
	}
}

func (h *Hub) removeConn(c *Conn) {
	if c.role == "client" {
		id := c.clientID
		h.mu.Lock()
		cl := h.clients[id]
		// Ignore the old socket if this page already reconnected under the same id.
		if cl == nil || cl.conn != c {
			h.mu.Unlock()
			return
		}
		if cl.watchers == 0 && len(h.pending[id]) == 0 && cl.recorder == nil {
			delete(h.clients, id)
			h.mu.Unlock()
			h.broadcastList()
			log.Printf("client disconnected: id=%s", id)
			return
		}
		// Keep the entry alive for a short grace period so a reload can
		// reconnect and keep the viewer attached.
		cl.conn = nil
		watchers := cl.watchers
		pending := len(h.pending[id])
		cl.goneTimer = time.AfterFunc(clientGrace, func() { h.expireClient(id, cl) })
		h.mu.Unlock()
		log.Printf("client disconnected (grace %s): id=%s watchers=%d pending=%d", clientGrace, id, watchers, pending)
		return
	}

	h.unwatch(c)
	h.mu.Lock()
	delete(h.supports, c)
	h.mu.Unlock()
	log.Printf("support disconnected")
}

func (h *Hub) expireClient(id string, cl *client) {
	h.mu.Lock()
	if h.clients[id] != cl || cl.conn != nil {
		h.mu.Unlock()
		return
	}
	rec := cl.recorder
	cl.recorder = nil
	delete(h.clients, id)
	pending := h.pending[id]
	delete(h.pending, id)
	var watchers []*Conn
	for s := range h.supports {
		if s.target == id {
			s.target = ""
			watchers = append(watchers, s)
		}
	}
	h.mu.Unlock()
	if rec != nil {
		rec.stop("expired")
		h.broadcastRecording(id, false, rec.meta.File)
	}

	gone := map[string]any{"type": "client-gone", "target": id}
	for _, s := range pending {
		s.send(gone)
	}
	for _, s := range watchers {
		s.send(gone)
	}
	h.broadcastList()
	log.Printf("client expired: id=%s", id)
}

func (h *Hub) readLoop(c *Conn) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go websocketKeepalive(ctx, c, h.keepaliveInterval, h.keepaliveTimeout)
	for {
		_, data, err := c.ws.Read(ctx)
		if err != nil {
			if status := websocket.CloseStatus(err); status != -1 && status != websocket.StatusNormalClosure && ctx.Err() == nil {
				log.Printf("ws read (%s): %v (status %d %s)", c.role, err, status, status)
			}
			return
		}
		h.handle(c, data)
	}
}

func websocketKeepalive(ctx context.Context, c *Conn, interval, timeout time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pingCtx, cancel := context.WithTimeout(ctx, timeout)
			err := c.ws.Ping(pingCtx)
			cancel()
			if err != nil {
				if ctx.Err() == nil {
					log.Printf("ws keepalive (%s): %v", c.role, err)
				}
				c.ws.CloseNow()
				return
			}
		}
	}
}

func (h *Hub) handle(c *Conn, data []byte) {
	var m inMsg
	if err := json.Unmarshal(data, &m); err != nil {
		log.Printf("ws bad message (%s): %v", c.role, err)
		return
	}
	if c.role == "client" {
		h.handleClient(c, &m)
	} else {
		h.handleSupport(c, &m)
	}
}

func (h *Hub) handleClient(c *Conn, m *inMsg) {
	switch m.Type {
	case "hello":
		h.mu.Lock()
		if cl := h.clients[c.clientID]; cl != nil && cl.conn == c {
			if m.Who != "" {
				cl.info.Who = sanitizeWho(m.Who)
			}
			cl.info.URL = m.URL
			cl.info.Title = m.Title
			if len(m.Client) > 0 {
				cl.env = append(cl.env[:0], m.Client...)
			}
		}
		h.mu.Unlock()
		h.broadcastList()
		if h.autoRecord() {
			h.startClientRecorder(c, true)
		}
	case "who-update":
		h.mu.Lock()
		if cl := h.clients[c.clientID]; cl != nil && cl.conn == c {
			cl.info.Who = sanitizeWho(m.Who)
		}
		h.mu.Unlock()
		h.broadcastList()
	case "rrweb":
		if len(m.Event) == 0 {
			return
		}
		if m.Stream == "archive" {
			h.appendArchive(c, m.Event)
			return
		}
		kind := eventType(m.Event)
		source := eventSource(m.Event)
		ts := eventTimestamp(m.Event)
		if h.cfg.Logging {
			log.Printf("rrweb event <- client=%s type=%d source=%d ts=%d bytes=%d", c.clientID, kind, source, ts, len(m.Event))
		}
		h.mu.Lock()
		if h.cfg.Control == "off" {
			h.mu.Unlock()
			return
		}
		cl := h.clients[c.clientID]
		if cl == nil || cl.conn != c {
			// A reloaded page already owns this id; ignore the stale socket.
			h.mu.Unlock()
			return
		}
		cl.events++
		cl.payload += int64(len(m.Event))
		var targets []*Conn
		for s := range h.supports {
			if s.target != c.clientID {
				continue
			}
			if s.awaitingSnapshot {
				if kind == 4 {
					// Meta is useful before the full snapshot.
				} else if kind == 2 {
					s.awaitingSnapshot = false
				} else {
					continue
				}
			}
			targets = append(targets, s)
		}
		h.mu.Unlock()
		if len(targets) == 0 {
			if h.cfg.Logging {
				log.Printf("rrweb event not forwarded: client=%s type=%d source=%d ts=%d reason=no-watcher", c.clientID, kind, source, ts)
			}
			return
		}
		payload := map[string]any{"type": "rrweb", "event": json.RawMessage(m.Event)}
		for _, s := range targets {
			if h.cfg.Logging {
				log.Printf("rrweb event -> support: client=%s type=%d source=%d ts=%d bytes=%d", c.clientID, kind, source, ts, len(m.Event))
			}
			s.send(payload)
		}
	case "control-result":
		if len(m.Result) == 0 {
			return
		}
		h.mu.Lock()
		cl := h.clients[c.clientID]
		if cl == nil || cl.conn != c {
			// A reloaded page already owns this id; ignore the stale socket.
			h.mu.Unlock()
			return
		}
		var targets []*Conn
		for s := range h.supports {
			if s.target == c.clientID {
				targets = append(targets, s)
			}
		}
		h.mu.Unlock()
		payload := map[string]any{"type": "control-result", "result": json.RawMessage(m.Result)}
		for _, s := range targets {
			s.send(payload)
		}
	case "invite-response":
		h.inviteResponse(c.clientID, m.Accepted)
	case "record-start":
		h.startClientRecorder(c, false)
	case "record-stop":
		h.stopClientRecorderByConn(c, "manual")
	case "canvas-present":
		h.setCanvasPresent(c, m.Present)
	}
}

func eventType(raw json.RawMessage) int {
	var ev struct {
		Type int `json:"type"`
	}
	if err := json.Unmarshal(raw, &ev); err != nil {
		return -1
	}
	return ev.Type
}

func eventSource(raw json.RawMessage) int {
	var ev struct {
		Data struct {
			Source *int `json:"source"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &ev); err != nil || ev.Data.Source == nil {
		return -1
	}
	return *ev.Data.Source
}

func eventTimestamp(raw json.RawMessage) int64 {
	var ev struct {
		Timestamp int64 `json:"timestamp"`
	}
	if err := json.Unmarshal(raw, &ev); err != nil {
		return -1
	}
	return ev.Timestamp
}

func (h *Hub) handleSupport(c *Conn, m *inMsg) {
	switch m.Type {
	case "list-request":
		c.send(h.listPayload())
	case "watch":
		h.watch(c, m.Target)
	case "unwatch":
		h.unwatch(c)
	case "control":
		h.forwardControl(c, m.Control)
	case "stats-request":
		h.sendStats(c)
	case "name-request":
		h.sendName(c, m.Target)
	case "names-request":
		c.send(h.namesPayload())
	case "name-update":
		h.setName(m.Target, m.Name)
	case "record-start":
		h.supportRecordStart(c)
	case "record-stop":
		h.supportRecordStop(c)
	case "canvas":
		h.supportCanvas(c, m.Active)
	case "canvas-config":
		h.supportCanvasConfig(c, m.Divisor, m.WebPQuality)
	}
}

func (h *Hub) setCanvasPresent(c *Conn, present bool) {
	changed := false
	h.mu.Lock()
	cl := h.clients[c.clientID]
	if cl != nil && cl.conn == c && cl.canvasPresent != present {
		cl.canvasPresent = present
		changed = true
	}
	h.mu.Unlock()
	if changed {
		h.sendCanvasState(c.clientID)
	}
}

func (h *Hub) supportCanvas(c *Conn, active bool) {
	h.mu.Lock()
	target := c.target
	cl := h.clients[target]
	if target == "" || cl == nil || cl.conn == nil {
		h.mu.Unlock()
		c.send(map[string]any{"type": "canvas-denied", "reason": "page is gone"})
		return
	}
	mode := h.cfg.ControlCanvasRecording
	if !canvasToggleAllowed(mode) {
		h.mu.Unlock()
		c.send(map[string]any{"type": "canvas-denied", "reason": "canvas recording is fixed by server policy"})
		return
	}
	if cl.canvasActive == active {
		h.mu.Unlock()
		h.sendCanvasState(target)
		return
	}
	cl.canvasActive = active
	targetConn := cl.conn
	h.mu.Unlock()

	targetConn.send(map[string]any{"type": "canvas", "active": active})
	h.sendCanvasState(target)
}

func (h *Hub) sendCanvasState(target string) {
	h.mu.Lock()
	cl := h.clients[target]
	if cl == nil {
		h.mu.Unlock()
		return
	}
	mode := h.cfg.ControlCanvasRecording
	payload := map[string]any{
		"type":        "canvas-state",
		"target":      target,
		"mode":        mode,
		"active":      cl.canvasActive,
		"present":     cl.canvasPresent,
		"toggle":      canvasToggleAllowed(mode),
		"tiling":      h.canvasTiling(),
		"divisor":     cl.canvasDivisor,
		"webpQuality": cl.canvasWebPQuality,
		"checkSecs":   h.cfg.ControlCanvasCheckSecs,
	}
	watchers := make([]*Conn, 0)
	for s := range h.supports {
		if s.target == target {
			watchers = append(watchers, s)
		}
	}
	h.mu.Unlock()
	for _, s := range watchers {
		s.send(payload)
	}
}

func (h *Hub) canvasTiling() int {
	if h.cfg.ControlCanvasTiling == nil {
		return 512
	}
	return *h.cfg.ControlCanvasTiling
}

func (h *Hub) supportCanvasConfig(c *Conn, divisor int, webpQuality float64) {
	h.mu.Lock()
	target := c.target
	cl := h.clients[target]
	if target == "" || cl == nil || cl.conn == nil {
		h.mu.Unlock()
		c.send(map[string]any{"type": "canvas-denied", "reason": "page is gone"})
		return
	}
	if divisor < 1 || divisor > 8 || webpQuality < 0.1 || webpQuality > 1 {
		h.mu.Unlock()
		c.send(map[string]any{"type": "canvas-denied", "reason": "invalid canvas quality"})
		return
	}
	if cl.canvasDivisor == divisor && cl.canvasWebPQuality == webpQuality {
		h.mu.Unlock()
		h.sendCanvasState(target)
		return
	}
	cl.canvasDivisor = divisor
	cl.canvasWebPQuality = webpQuality
	targetConn := cl.conn
	h.mu.Unlock()

	targetConn.send(map[string]any{
		"type":        "canvas-config",
		"divisor":     divisor,
		"webpQuality": webpQuality,
	})
	h.sendCanvasState(target)
}

func (h *Hub) supportRecordStart(c *Conn) {
	h.mu.Lock()
	target := c.target
	cl := h.clients[target]
	if target == "" || cl == nil || cl.conn == nil {
		h.mu.Unlock()
		c.send(map[string]any{"type": "record-denied", "reason": "page is gone"})
		return
	}
	if !h.cfg.ControlAllowRecording {
		h.mu.Unlock()
		c.send(map[string]any{"type": "record-denied", "reason": "recording is not allowed from the dashboard"})
		return
	}
	if h.cfg.Record == "off" {
		h.mu.Unlock()
		c.send(map[string]any{"type": "record-denied", "reason": "recording is disabled"})
		return
	}
	targetConn := cl.conn
	h.mu.Unlock()

	h.startClientRecorder(targetConn, true)

	h.mu.Lock()
	rec := cl.recorder
	h.mu.Unlock()
	if rec == nil {
		c.send(map[string]any{"type": "record-denied", "reason": "recording could not start"})
		return
	}
	h.broadcastRecording(target, true, rec.fileName())
}

func (h *Hub) supportRecordStop(c *Conn) {
	h.mu.Lock()
	target := c.target
	cl := h.clients[target]
	if target == "" || cl == nil || cl.conn == nil {
		h.mu.Unlock()
		c.send(map[string]any{"type": "record-denied", "reason": "page is gone"})
		return
	}
	if !h.cfg.ControlAllowRecording {
		h.mu.Unlock()
		c.send(map[string]any{"type": "record-denied", "reason": "recording is not allowed from the dashboard"})
		return
	}
	targetConn := cl.conn
	h.mu.Unlock()

	h.stopClientRecorderByConn(targetConn, "support")
	h.broadcastRecording(target, false, "")
}

func (h *Hub) broadcastRecording(target string, active bool, file string) {
	h.mu.Lock()
	watchers := make([]*Conn, 0)
	for s := range h.supports {
		if s.target == target {
			watchers = append(watchers, s)
		}
	}
	h.mu.Unlock()
	for _, s := range watchers {
		s.send(map[string]any{"type": "recording", "target": target, "active": active, "file": file})
	}
}

func (h *Hub) sendStats(c *Conn) {
	h.mu.Lock()
	target := c.target
	var cl *client
	if target != "" {
		cl = h.clients[target]
	}
	if cl == nil {
		h.mu.Unlock()
		return
	}
	events, payload := cl.events, cl.payload
	var pageUp, pageDown int64
	compressed := false
	if cl.conn != nil {
		pageUp, pageDown = cl.conn.wireIn(), cl.conn.wireOut()
		compressed = cl.conn.compressed && c.compressed
	}
	h.mu.Unlock()

	c.send(map[string]any{
		"type":       "stats",
		"target":     target,
		"events":     events,
		"payload":    payload,
		"pageUp":     pageUp,
		"pageDown":   pageDown,
		"viewerUp":   c.wireIn(),
		"viewerDown": c.wireOut(),
		"compressed": compressed,
	})
}

func (h *Hub) listPayload() map[string]any {
	h.mu.Lock()
	infos := make([]ClientInfo, 0, len(h.clients))
	for _, cl := range h.clients {
		infos = append(infos, cl.info)
	}
	h.mu.Unlock()

	sort.Slice(infos, func(i, j int) bool {
		namedI := infos[i].Name != ""
		namedJ := infos[j].Name != ""
		if namedI != namedJ {
			return namedI
		}
		if namedI {
			if infos[i].Name != infos[j].Name {
				return infos[i].Name < infos[j].Name
			}
		}
		if infos[i].Who != infos[j].Who {
			return infos[i].Who < infos[j].Who
		}
		return infos[i].ID < infos[j].ID
	})
	return map[string]any{"type": "list", "clients": infos}
}

func (h *Hub) broadcastList() {
	payload := h.listPayload()
	h.mu.Lock()
	targets := make([]*Conn, 0, len(h.supports))
	for s := range h.supports {
		targets = append(targets, s)
	}
	h.mu.Unlock()
	for _, s := range targets {
		s.send(payload)
	}
}

func (h *Hub) watch(c *Conn, target string) {
	if target == "" {
		c.send(map[string]any{"type": "watch-denied", "reason": "missing target"})
		return
	}

	h.unwatch(c)

	h.mu.Lock()
	if h.cfg.Control == "off" {
		h.mu.Unlock()
		c.send(map[string]any{"type": "watch-denied", "reason": "rrcontrol is disabled"})
		return
	}
	cl := h.clients[target]
	if cl == nil {
		h.mu.Unlock()
		c.send(map[string]any{"type": "watch-denied", "reason": "page is gone"})
		return
	}
	if h.cfg.Control == "invite" {
		h.pending[target] = append(h.pending[target], c)
		needNotify := !cl.inviteSent
		cl.inviteSent = true
		conn := cl.conn
		h.mu.Unlock()

		c.send(map[string]any{"type": "watch-pending"})
		if needNotify && conn != nil {
			conn.send(map[string]any{"type": "watch-request"})
		}
		return
	}
	h.mu.Unlock()

	h.attach(c, target)
}

func (h *Hub) attach(c *Conn, target string) {
	h.mu.Lock()
	if h.cfg.Control == "off" {
		h.mu.Unlock()
		c.send(map[string]any{"type": "watch-denied", "reason": "rrcontrol is disabled"})
		return
	}
	cl := h.clients[target]
	if cl == nil {
		h.mu.Unlock()
		c.send(map[string]any{"type": "watch-denied", "reason": "page is gone"})
		return
	}
	c.target = target
	cl.watchers++
	cl.info.Watchers = cl.watchers
	cl.info.Watching = true
	first := cl.watchers == 1
	c.awaitingSnapshot = !first
	info := cl.info
	conn := cl.conn
	canControl := h.cfg.Control != "no"
	recording := cl.recorder != nil
	recordFile := ""
	if cl.recorder != nil {
		recordFile = cl.recorder.fileName()
	}
	recordAllowed := h.cfg.ControlAllowRecording && h.cfg.Record != "off"
	canvasMode := h.cfg.ControlCanvasRecording
	if first {
		cl.canvasActive = canvasDefaultActive(canvasMode)
		cl.canvasPresent = false
		cl.canvasDivisor = h.cfg.ControlCanvasQuality
		cl.canvasWebPQuality = h.cfg.ControlCanvasWebPQuality
	}
	canvasActive := cl.canvasActive
	canvasPresent := cl.canvasPresent
	canvasDivisor := cl.canvasDivisor
	canvasWebPQuality := cl.canvasWebPQuality
	canvasToggle := canvasToggleAllowed(canvasMode)
	canvasTiling := h.canvasTiling()
	canvasCheckSecs := h.cfg.ControlCanvasCheckSecs
	needSnapshot := !first && conn != nil
	var startSeq int64
	if first {
		cl.watchSeq++
		startSeq = cl.watchSeq
	}
	h.mu.Unlock()

	if first && conn != nil {
		if h.cfg.Logging {
			log.Printf("watch-start: client=%s seq=%d canvas=%t", target, startSeq, canvasActive)
		}
		conn.send(map[string]any{
			"type":              "watch-start",
			"id":                target,
			"canControl":        canControl,
			"seq":               startSeq,
			"canvasActive":      canvasActive,
			"canvasTiling":      canvasTiling,
			"canvasDivisor":     canvasDivisor,
			"canvasWebpQuality": canvasWebPQuality,
			"canvasCheckSecs":   canvasCheckSecs,
		})
	}
	if needSnapshot {
		conn.send(map[string]any{"type": "full-snapshot"})
	}
	c.send(map[string]any{
		"type":              "watch-started",
		"target":            target,
		"canControl":        canControl,
		"recording":         recording,
		"recordFile":        recordFile,
		"recordAllowed":     recordAllowed,
		"canvasMode":        canvasMode,
		"canvasActive":      canvasActive,
		"canvasPresent":     canvasPresent,
		"canvasToggle":      canvasToggle,
		"canvasTiling":      canvasTiling,
		"canvasDivisor":     canvasDivisor,
		"canvasWebpQuality": canvasWebPQuality,
		"canvasCheckSecs":   canvasCheckSecs,
		"name":              info.Name,
		"who":               info.Who,
		"url":               info.URL,
		"title":             info.Title,
	})
	h.broadcastList()
}

func (h *Hub) unwatch(c *Conn) {
	h.mu.Lock()

	affected := make(map[string]bool)
	for id, list := range h.pending {
		kept := list[:0]
		for _, p := range list {
			if p != c {
				kept = append(kept, p)
			}
		}
		if len(kept) == 0 {
			delete(h.pending, id)
			affected[id] = true
		} else {
			h.pending[id] = kept
		}
	}
	for id := range affected {
		if cl := h.clients[id]; cl != nil {
			cl.inviteSent = false
		}
	}

	target := c.target
	if target == "" {
		h.mu.Unlock()
		return
	}
	c.target = ""
	c.awaitingSnapshot = false

	var stopConn *Conn
	var stopSeq int64
	var summary string
	if cl := h.clients[target]; cl != nil {
		if cl.watchers > 0 {
			cl.watchers--
		}
		cl.info.Watchers = cl.watchers
		cl.info.Watching = cl.watchers > 0
		if cl.watchers == 0 {
			cl.watchSeq++
			stopSeq = cl.watchSeq
			stopConn = cl.conn
			cl.canvasActive = canvasDefaultActive(h.cfg.ControlCanvasRecording)
			cl.canvasPresent = false
			var pageUp int64
			if cl.conn != nil {
				pageUp = cl.conn.wireIn()
			}
			summary = fmt.Sprintf(
				"watch ended: client=%s events=%d rrweb_payload=%dB page_wire_up=%dB",
				target, cl.events, cl.payload, pageUp,
			)
		}
	}
	h.mu.Unlock()

	if stopConn != nil {
		if h.cfg.Logging {
			log.Printf("watch-stop: client=%s seq=%d", target, stopSeq)
		}
		stopConn.send(map[string]any{"type": "watch-stop", "seq": stopSeq})
	}
	if summary != "" {
		log.Print(summary)
	}
	h.broadcastList()
}

func (h *Hub) inviteResponse(clientID string, accepted bool) {
	h.mu.Lock()
	cl := h.clients[clientID]
	pending := h.pending[clientID]
	delete(h.pending, clientID)
	if cl != nil {
		cl.inviteSent = false
	}
	h.mu.Unlock()

	if !accepted {
		for _, c := range pending {
			c.send(map[string]any{"type": "watch-denied", "reason": "declined by visitor"})
		}
		h.broadcastList()
		return
	}
	for _, c := range pending {
		h.attach(c, clientID)
	}
}

func (h *Hub) forwardControl(c *Conn, raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}

	h.mu.Lock()
	target := c.target
	policy := h.cfg.Control
	var targetConn *Conn
	if cl := h.clients[target]; cl != nil {
		targetConn = cl.conn
	}
	h.mu.Unlock()

	if target == "" {
		return
	}
	if policy == "off" || policy == "no" {
		c.send(map[string]any{"type": "control-denied", "reason": "control disabled by policy"})
		return
	}
	if targetConn == nil {
		c.send(map[string]any{"type": "watch-denied", "reason": "page is gone"})
		return
	}
	targetConn.send(map[string]any{"type": "control", "control": json.RawMessage(raw)})
}
