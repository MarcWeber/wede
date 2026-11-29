package workspace

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// TabViewState is the server-side record of one user's window layout inside a
// session (workspace:context). Clients re-send the container tree on
// open/close/reorder/dock so a lost client view is recoverable from here.
//
// Data is an opaque JSON payload owned by the client (container tree, tab
// order, scroll positions, per-tab prevent_hide). The server stores it verbatim
// and never inspects its contents.
type TabViewState struct {
	Name      string          `json:"name"` // user:name or device:<id>
	UpdatedAt int64           `json:"updated_at"`
	Data      json.RawMessage `json:"data"` // client-owned layout dump
}

// tabSessionStore holds per-session tab_view_states. Keys are session keys
// ("workspace:context" or "workspace:context:dir"); values are maps of
// "user:name" -> state. Order is preserved for stable listing.
type tabSessionStore struct {
	mu                 sync.Mutex
	sessions           map[string]map[string]*TabViewState
	order              map[string][]string
	persistencePath    string
	persistenceEnabled bool
	lastDump           []byte
	dirtyTimeout       time.Duration
	dirtyTimer         *time.Timer
}

type tabSessionSnapshot struct {
	Version  int                                 `json:"version"`
	Sessions map[string]map[string]*TabViewState `json:"sessions"`
	Order    map[string][]string                 `json:"order"`
}

func newTabSessionStore() *tabSessionStore {
	return &tabSessionStore{
		sessions:     make(map[string]map[string]*TabViewState),
		order:        make(map[string][]string),
		dirtyTimeout: 5 * time.Minute,
	}
}

func (s *tabSessionStore) ConfigurePersistence(path string, enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dirtyTimer != nil {
		s.dirtyTimer.Stop()
		s.dirtyTimer = nil
	}
	s.persistencePath = path
	s.persistenceEnabled = enabled && strings.TrimSpace(path) != ""
	if !s.persistenceEnabled {
		return nil
	}

	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	missingFile := errors.Is(err, os.ErrNotExist)
	var diskDump []byte
	if err == nil {
		var snapshot tabSessionSnapshot
		if err := json.Unmarshal(data, &snapshot); err != nil {
			return err
		}
		diskDump, err = json.Marshal(snapshot)
		if err != nil {
			return err
		}
		if snapshot.Sessions != nil {
			for key, users := range snapshot.Sessions {
				if s.sessions[key] == nil {
					s.sessions[key] = make(map[string]*TabViewState)
				}
				for name, state := range users {
					if state != nil {
						if _, exists := s.sessions[key][name]; !exists {
							cp := *state
							cp.Data = append(json.RawMessage(nil), state.Data...)
							s.sessions[key][name] = &cp
						}
					}
				}
				for _, name := range snapshot.Order[key] {
					if s.sessions[key][name] != nil && !tabStateContains(s.order[key], name) {
						s.order[key] = append(s.order[key], name)
					}
				}
			}
		}
	}
	for key, users := range s.sessions {
		var missing []string
		for name := range users {
			if !tabStateContains(s.order[key], name) {
				missing = append(missing, name)
			}
		}
		sort.Strings(missing)
		s.order[key] = append(s.order[key], missing...)
	}
	s.lastDump, err = s.snapshotLocked()
	if err != nil {
		return err
	}
	if missingFile {
		if len(s.sessions) > 0 {
			if err := s.writeSnapshotLocked(s.lastDump); err != nil {
				return err
			}
		}
	} else if !bytes.Equal(diskDump, s.lastDump) {
		if err := s.writeSnapshotLocked(s.lastDump); err != nil {
			return err
		}
	}
	return nil
}

func (s *tabSessionStore) SetDirtyTimeout(timeout time.Duration) {
	s.mu.Lock()
	s.dirtyTimeout = timeout
	s.mu.Unlock()
}

// Get returns the stored state for a user inside a session, or nil.
func (s *tabSessionStore) Get(sessionKey, user string) *TabViewState {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.sessions[sessionKey]
	if !ok {
		return nil
	}
	st, ok := m[user]
	if !ok {
		return nil
	}
	cp := *st
	return &cp
}

// Put stores (or replaces) a user's state inside a session.
func (s *tabSessionStore) Put(sessionKey, user string, data json.RawMessage) (*TabViewState, error) {
	canonical, err := canonicalJSON(data)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.sessions[sessionKey]
	if !ok {
		m = make(map[string]*TabViewState)
		s.sessions[sessionKey] = m
	}
	if existing := m[user]; existing != nil && bytes.Equal(existing.Data, canonical) {
		cp := *existing
		cp.Data = append(json.RawMessage(nil), existing.Data...)
		return &cp, nil
	}
	st := &TabViewState{Name: user, Data: canonical, UpdatedAt: time.Now().Unix()}
	m[user] = st
	if !tabStateContains(s.order[sessionKey], user) {
		s.order[sessionKey] = append(s.order[sessionKey], user)
	}
	if err := s.persistLocked(); err != nil {
		return nil, err
	}
	cp := *st
	cp.Data = append(json.RawMessage(nil), st.Data...)
	return &cp, nil
}

// List returns the users with stored states in a session, in insertion order.
func (s *tabSessionStore) List(sessionKey string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.order[sessionKey]...)
}

// Delete removes a user's state from a session.
func (s *tabSessionStore) Delete(sessionKey, user string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.sessions[sessionKey]
	if !ok {
		return false, nil
	}
	if _, ok := m[user]; !ok {
		return false, nil
	}
	delete(m, user)
	s.order[sessionKey] = tabStateRemove(s.order[sessionKey], user)
	if len(m) == 0 {
		delete(s.sessions, sessionKey)
		delete(s.order, sessionKey)
	}
	return true, s.persistLocked()
}

func canonicalJSON(data []byte) (json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	canonical, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return canonical, nil
}

func (s *tabSessionStore) persistLocked() error {
	if !s.persistenceEnabled {
		return nil
	}
	data, err := s.snapshotLocked()
	if err != nil {
		return err
	}
	if bytes.Equal(data, s.lastDump) {
		return nil
	}
	if s.dirtyTimer == nil {
		s.dirtyTimer = time.AfterFunc(s.dirtyTimeout, s.flushDirty)
	}
	return nil
}

func (s *tabSessionStore) flushDirty() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dirtyTimer = nil
	if err := s.flushLocked(); err != nil {
		log.Printf("tab session persistence: %v", err)
	}
}

func (s *tabSessionStore) Flush() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dirtyTimer != nil {
		s.dirtyTimer.Stop()
		s.dirtyTimer = nil
	}
	return s.flushLocked()
}

func (s *tabSessionStore) flushLocked() error {
	if !s.persistenceEnabled {
		return nil
	}
	data, err := s.snapshotLocked()
	if err != nil {
		return err
	}
	if bytes.Equal(data, s.lastDump) {
		return nil
	}
	if err := s.writeSnapshotLocked(data); err != nil {
		return err
	}
	s.lastDump = data
	return nil
}

func (s *tabSessionStore) snapshotLocked() ([]byte, error) {
	return json.Marshal(tabSessionSnapshot{Version: 1, Sessions: s.sessions, Order: s.order})
}

func (s *tabSessionStore) writeSnapshotLocked(data []byte) error {
	if err := os.MkdirAll(filepath.Dir(s.persistencePath), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.persistencePath), ".tab-sessions-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, s.persistencePath)
}

func tabStateContains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func tabStateRemove(list []string, v string) []string {
	out := make([]string, 0, len(list))
	for _, x := range list {
		if x != v {
			out = append(out, x)
		}
	}
	return out
}

// tabStateKey builds the session key "workspace:context[:dir]" from request
// parts. context defaults to the workspace id; dir is an optional relative path.
func tabStateKey(workspace, context, dir string) string {
	if strings.TrimSpace(context) == "" {
		context = workspace
	}
	key := workspace + ":" + context
	if dir = strings.Trim(strings.TrimSpace(dir), "/"); dir != "" {
		key += ":" + dir
	}
	return key
}
