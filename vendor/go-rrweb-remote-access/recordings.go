package rrwebremoteaccess

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"hash"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// maxRecordingList caps the dashboard list. The last N recordings are shown.
const maxRecordingList = 2000

// RecordingMeta is the sidecar (<name>.json) describing one .rrweb archive.
type RecordingMeta struct {
	Version       int             `json:"version"`
	File          string          `json:"file"`
	ID            string          `json:"id"`
	TabID         string          `json:"tab_id"`
	Who           string          `json:"who"`
	Name          string          `json:"name"`
	URL           string          `json:"url"`
	Title         string          `json:"title"`
	Started       time.Time       `json:"started"`
	Ended         *time.Time      `json:"ended,omitempty"`
	DurationMS    int64           `json:"duration_ms"`
	Status        string          `json:"status"`
	StopReason    string          `json:"stop_reason,omitempty"`
	Events        int64           `json:"events"`
	Bytes         int64           `json:"bytes"`
	Format        string          `json:"format"`
	MaskPasswords bool            `json:"mask_passwords"`
	Control       string          `json:"control"`
	Record        string          `json:"record"`
	Compress      bool            `json:"compress"`
	ClientIP      string          `json:"client_ip,omitempty"`
	UserAgent     string          `json:"user_agent,omitempty"`
	Origin        string          `json:"origin,omitempty"`
	Client        json.RawMessage `json:"client,omitempty"`
	SHA256        string          `json:"sha256,omitempty"`
	Active        bool            `json:"active,omitempty"`
}

type connMeta struct {
	ip     string
	ua     string
	origin string
}

type recorder struct {
	mu     sync.Mutex
	file   *os.File
	hash   hash.Hash
	meta   RecordingMeta
	path   string
	closed bool
}

func sanitizePart(value string) string {
	value = strings.TrimSpace(value)
	value = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		case r == '.', r == '_', r == '-':
			return r
		default:
			return '-'
		}
	}, value)
	value = strings.Join(strings.FieldsFunc(value, func(r rune) bool { return r == '-' }), "-")
	value = strings.Trim(value, ".-_")
	runes := []rune(value)
	if len(runes) > 40 {
		value = string(runes[:40])
	}
	return value
}

var secretQueryKeys = map[string]bool{
	"token":         true,
	"access_token":  true,
	"refresh_token": true,
	"login_token":   true,
	"invite":        true,
	"code":          true,
	"key":           true,
	"password":      true,
	"auth":          true,
	"session":       true,
	"jwt":           true,
}

// redactURL removes likely credentials from a recorded URL or referrer. The
// archive should describe where the page was, not leak reusable secrets.
func redactURL(raw string) string {
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	query := parsed.Query()
	changed := false
	for key := range query {
		if secretQueryKeys[strings.ToLower(key)] {
			query.Set(key, "REDACTED")
			changed = true
		}
	}
	if changed {
		parsed.RawQuery = query.Encode()
	}
	return parsed.String()
}

func sanitizeClientEnv(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || len(raw) > 32*1024 {
		return nil
	}
	var env map[string]any
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil
	}
	if referrer, ok := env["referrer"].(string); ok {
		env["referrer"] = redactURL(referrer)
	}
	out, err := json.Marshal(env)
	if err != nil {
		return nil
	}
	return out
}

func newRecorder(dir string, info ClientInfo, env json.RawMessage, conn connMeta, control, record string, mask, compress bool) (*recorder, error) {
	if dir == "" {
		return nil, fmt.Errorf("recordings_directory is empty")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create recordings directory: %w", err)
	}
	started := time.Now()
	who := sanitizePart(info.Who)
	if who == "" {
		who = "anon"
	}
	name := sanitizePart(info.Name)
	if name == "" {
		name = "unnamed"
	}
	identity := sanitizePart(info.ID)
	if identity == "" {
		identity = "unknown"
	}
	stem := fmt.Sprintf("%s-%s-%s-%s", started.Format("060102-150405"), who, name, identity)

	var file *os.File
	var filePath string
	for attempt := 1; attempt <= 100; attempt++ {
		suffix := ""
		if attempt > 1 {
			suffix = fmt.Sprintf("-%d", attempt)
		}
		filePath = filepath.Join(dir, stem+suffix+".rrweb")
		f, err := os.OpenFile(filePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			file = f
			break
		}
		if !os.IsExist(err) {
			return nil, fmt.Errorf("create recording: %w", err)
		}
	}
	if file == nil {
		return nil, fmt.Errorf("create recording: too many name collisions for %s", stem)
	}
	meta := RecordingMeta{
		Version:       1,
		File:          filepath.Base(filePath),
		ID:            info.ID,
		TabID:         info.ID,
		Who:           info.Who,
		Name:          info.Name,
		URL:           redactURL(info.URL),
		Title:         info.Title,
		Started:       started,
		Status:        "recording",
		Format:        "ndjson",
		MaskPasswords: mask,
		Control:       control,
		Record:        record,
		Compress:      compress,
		ClientIP:      conn.ip,
		UserAgent:     conn.ua,
		Origin:        conn.origin,
		Client:        sanitizeClientEnv(env),
	}
	rec := &recorder{file: file, hash: sha256.New(), meta: meta, path: filePath}
	if err := rec.writeMeta(); err != nil {
		_ = file.Close()
		return nil, err
	}
	log.Printf("recording started: %s id=%s who=%q name=%q", meta.File, info.ID, info.Who, info.Name)
	return rec, nil
}

func (r *recorder) sidecarPath() string {
	return strings.TrimSuffix(r.path, ".rrweb") + ".json"
}

func (r *recorder) writeMeta() error {
	data, err := json.MarshalIndent(r.meta, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.WriteFile(r.sidecarPath(), data, 0o600); err != nil {
		return fmt.Errorf("write recording metadata: %w", err)
	}
	return nil
}

func (r *recorder) fileName() string {
	return r.meta.File
}

func (r *recorder) append(raw json.RawMessage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || len(raw) == 0 || !json.Valid(raw) {
		return
	}
	line := make([]byte, 0, len(raw)+1)
	line = append(line, raw...)
	line = append(line, '\n')
	if _, err := r.file.Write(line); err != nil {
		log.Printf("recording write %q: %v", r.meta.File, err)
		r.closed = true
		_ = r.file.Close()
		return
	}
	_, _ = r.hash.Write(line)
	r.meta.Events++
	r.meta.Bytes += int64(len(line))
}

func (r *recorder) stop(reason string) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	ended := time.Now()
	if err := r.file.Close(); err != nil {
		log.Printf("recording close %q: %v", r.meta.File, err)
	}
	r.meta.Ended = &ended
	r.meta.DurationMS = ended.Sub(r.meta.Started).Milliseconds()
	r.meta.Status = "finished"
	r.meta.StopReason = reason
	r.meta.SHA256 = fmt.Sprintf("%x", r.hash.Sum(nil))
	err := r.writeMeta()
	r.mu.Unlock()
	if err != nil {
		log.Printf("recording metadata %q: %v", r.meta.File, err)
		return
	}
	log.Printf("recording stopped: %s reason=%s events=%d bytes=%d", r.meta.File, reason, r.meta.Events, r.meta.Bytes)
}

func (h *Hub) autoRecord() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cfg.Record == "always"
}

func (h *Hub) startClientRecorder(c *Conn, notifyStart bool) {
	h.mu.Lock()
	cl := h.clients[c.clientID]
	if cl == nil || cl.conn != c {
		h.mu.Unlock()
		return
	}
	mode := h.cfg.Record
	if mode == "off" {
		h.mu.Unlock()
		c.send(map[string]any{"type": "record-denied", "reason": "recording is disabled"})
		return
	}
	if cl.recorder != nil {
		rec := cl.recorder
		meta := rec.meta
		h.mu.Unlock()
		if notifyStart {
			c.send(map[string]any{"type": "record-start", "file": meta.File})
		}
		c.send(map[string]any{"type": "recording", "active": true, "file": meta.File, "started": meta.Started})
		return
	}
	info := cl.info
	env := append(json.RawMessage(nil), cl.env...)
	conn := connMeta{}
	if cl.conn != nil {
		conn = connMeta{ip: cl.conn.clientIP, ua: cl.conn.userAgent, origin: cl.conn.origin}
	}
	dir := h.cfg.RecordingsDirectory
	control := h.cfg.Control
	mask := maskValue(h.cfg.RecordMaskPasswords, true)
	compress := maskValue(h.cfg.Compress, true)
	h.mu.Unlock()

	rec, err := newRecorder(dir, info, env, conn, control, mode, mask, compress)
	if err != nil {
		log.Printf("recording start: %v", err)
		c.send(map[string]any{"type": "record-denied", "reason": err.Error()})
		return
	}

	h.mu.Lock()
	if h.clients[c.clientID] != cl || cl.conn != c {
		h.mu.Unlock()
		rec.stop("disconnected")
		return
	}
	if cl.recorder != nil {
		existing := cl.recorder
		h.mu.Unlock()
		rec.stop("duplicate")
		meta := existing.meta
		if notifyStart {
			c.send(map[string]any{"type": "record-start", "file": meta.File})
		}
		c.send(map[string]any{"type": "recording", "active": true, "file": meta.File, "started": meta.Started})
		return
	}
	cl.recorder = rec
	h.mu.Unlock()

	if notifyStart {
		c.send(map[string]any{"type": "record-start", "file": rec.meta.File})
	}
	c.send(map[string]any{"type": "recording", "active": true, "file": rec.meta.File, "started": rec.meta.Started})
}

// stopClientRecorder detaches the recorder and returns it; the caller stops it
// outside the hub lock. Used by expireClient.
func (h *Hub) stopClientRecorder(cl *client, reason string) *recorder {
	if cl == nil {
		return nil
	}
	h.mu.Lock()
	rec := cl.recorder
	cl.recorder = nil
	h.mu.Unlock()
	return rec
}

func (h *Hub) stopClientRecorderByConn(c *Conn, reason string) {
	h.mu.Lock()
	cl := h.clients[c.clientID]
	if cl == nil || cl.conn != c || cl.recorder == nil {
		h.mu.Unlock()
		return
	}
	rec := cl.recorder
	cl.recorder = nil
	h.mu.Unlock()
	rec.stop(reason)
	c.send(map[string]any{"type": "recording", "active": false, "file": rec.meta.File})
}

func (h *Hub) appendArchive(c *Conn, raw json.RawMessage) {
	h.mu.Lock()
	cl := h.clients[c.clientID]
	var rec *recorder
	if cl != nil && cl.conn == c {
		rec = cl.recorder
	}
	h.mu.Unlock()
	if rec != nil {
		rec.append(raw)
	}
}

func (h *Hub) listRecordings() []RecordingMeta {
	dir := h.cfg.RecordingsDirectory
	if dir == "" {
		return nil
	}
	active := make(map[string]bool)
	h.mu.Lock()
	for _, cl := range h.clients {
		if cl.recorder != nil {
			active[cl.recorder.fileName()] = true
		}
	}
	h.mu.Unlock()

	entries, err := os.ReadDir(dir)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("list recordings %q: %v", dir, err)
		}
		return nil
	}
	out := make([]RecordingMeta, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".rrweb") {
			continue
		}
		metaPath := filepath.Join(dir, strings.TrimSuffix(name, ".rrweb")+".json")
		data, err := os.ReadFile(metaPath)
		if err != nil {
			continue
		}
		var meta RecordingMeta
		if err := json.Unmarshal(data, &meta); err != nil || meta.File == "" {
			continue
		}
		meta.Active = active[meta.File]
		if !meta.Active && meta.Status == "recording" {
			meta.Status = "incomplete"
		}
		out = append(out, meta)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.After(out[j].Started) })
	if len(out) > maxRecordingList {
		out = out[:maxRecordingList]
	}
	return out
}

func (s *Server) serveRecordings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-cache")
	_ = json.NewEncoder(w).Encode(map[string]any{"recordings": s.hub.listRecordings()})
}

func validRecordingName(name string) bool {
	return name != "" && name != "." && name != ".." && name == path.Base(name) &&
		!strings.ContainsAny(name, `/\`) && !strings.HasPrefix(name, ".")
}

func (s *Server) serveRecordingFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := path.Base(r.URL.Path)
	if !validRecordingName(name) {
		http.NotFound(w, r)
		return
	}
	var full string
	contentType := "application/x-ndjson; charset=utf-8"
	switch {
	case strings.HasSuffix(name, ".rrweb"):
		full = filepath.Join(s.cfg.RecordingsDirectory, name)
	case strings.HasSuffix(name, ".json"):
		full = filepath.Join(s.cfg.RecordingsDirectory, name)
		contentType = "application/json; charset=utf-8"
	default:
		http.NotFound(w, r)
		return
	}
	if filepath.Dir(full) != filepath.Clean(s.cfg.RecordingsDirectory) {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(full)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, name, info.ModTime(), f)
}

func (s *Server) serveReplay(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	base := path.Base(r.URL.Path)
	if !validRecordingName(base) {
		http.NotFound(w, r)
		return
	}
	if _, err := os.Stat(filepath.Join(s.cfg.RecordingsDirectory, base+".rrweb")); err != nil {
		http.NotFound(w, r)
		return
	}
	s.page("web/replay.html")(w, r)
}
