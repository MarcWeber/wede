package rrwebremoteaccess

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"strings"
	"time"
)

//go:embed all:dist web/remote-control.html web/test-page.html
var assets embed.FS

// Server owns the rrweb client registry and serves the bundled dashboard.
type Server struct {
	cfg          *Config
	hub          *Hub
	authenticate func(http.Handler) http.Handler
	isTeacher    func(*http.Request) bool
}

// New creates a reusable rrweb remote-access server. Support connections are
// always authenticated and must pass IsTeacher; client connections may
// originate from external pages that load the embeddable script.
func New(config Config, hooks Hooks) (*Server, error) {
	control, err := normalizeControlMode(config.Control)
	if err != nil {
		return nil, err
	}
	if control != "off" && (hooks.Authenticate == nil || hooks.IsTeacher == nil) {
		return nil, errSupportAuthRequired
	}
	compress := config.Compress
	if compress == nil {
		enabled := true
		compress = &enabled
	}
	cfg := &Config{
		Control:       control,
		Compress:      compress,
		Logging:       config.Logging,
		MaskPasswords: normalizeMaskPasswords(config.MaskPasswords),
		NameCache:     config.NameCache,
		AuthTokenKeys: append([]string(nil), config.AuthTokenKeys...),
	}
	return &Server{
		cfg:          cfg,
		hub:          NewHub(cfg),
		authenticate: hooks.Authenticate,
		isTeacher:    hooks.IsTeacher,
	}, nil
}

var errSupportAuthRequired = &configurationError{"enabled remote access requires support authentication and teacher authorization"}

type configurationError struct{ message string }

func (e *configurationError) Error() string { return e.message }

// SetControlMode changes the runtime policy, suitable for a config hot reload.
func (s *Server) SetControlMode(mode string) error {
	control, err := normalizeControlMode(mode)
	if err != nil {
		return err
	}
	s.hub.mu.Lock()
	wasEnabled := s.cfg.Control != "off"
	s.cfg.Control = control
	s.hub.mu.Unlock()
	if wasEnabled && control == "off" {
		s.hub.closeAll()
	}
	return nil
}

// SetName assigns a display name to an id ahead of time. A prepared link can
// then be handed out before the page connects; the dashboard already knows
// which page that id belongs to. An empty name removes the assignment.
func (s *Server) SetName(id, name string) {
	s.hub.setName(id, name)
}

// Names returns a copy of the prepared id->name assignments.
func (s *Server) Names() map[string]string {
	return s.hub.namesSnapshot()
}

// SetMaskPasswords toggles password masking for new recordings. Existing
// recordings keep the options they started with.
func (s *Server) compressionEnabled() bool {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	return s.cfg.Compress != nil && *s.cfg.Compress
}

// SetCompress toggles permessage-deflate for subsequent WebSocket connections.
func (s *Server) SetCompress(enabled bool) {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	s.cfg.Compress = &enabled
}

func (s *Server) SetMaskPasswords(enabled bool) {
	s.hub.mu.Lock()
	value := enabled
	s.cfg.MaskPasswords = &value
	s.hub.mu.Unlock()
}

// SetLogging toggles verbose diagnostics, suitable for a config hot reload.
func (s *Server) SetLogging(enabled bool) {
	s.hub.mu.Lock()
	s.cfg.Logging = enabled
	s.hub.mu.Unlock()
}

func (s *Server) enabled() bool {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	return s.cfg.Control != "off"
}

// Handler serves the dashboard and client endpoints relative to a mount point.
// Example: mux.Handle("/rrcontrol/", http.StripPrefix("/rrcontrol", h.Handler())).
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	dist, err := fs.Sub(assets, "dist")
	if err != nil {
		panic(err)
	}
	fileServer := http.FileServer(http.FS(dist))
	mux.Handle("/embed/", fileServer)
	mux.Handle("/rc/", fileServer)
	mux.Handle("/chunks/", fileServer)
	mux.HandleFunc("/remote-control", s.page("web/remote-control.html"))
	mux.HandleFunc("/test-page", s.page("web/test-page.html"))
	mux.HandleFunc("/script.js", s.serveLoader)
	mux.HandleFunc("/config.js", s.serveClientConfig)
	mux.HandleFunc("/ws", s.handleWS)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, "remote-control", http.StatusFound)
	})
	return logRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.enabled() {
			http.NotFound(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	}))
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		if r.URL.Path != "/ws" {
			log.Printf("rrcontrol %s %s %s", r.Method, r.URL.Path, time.Since(start).Round(time.Millisecond))
		}
	})
}

func (s *Server) page(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.enabled() {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		data, err := assets.ReadFile(name)
		if err != nil {
			log.Printf("rrcontrol page %s: %v", name, err)
			http.Error(w, "page not found", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(data)
	}
}

const loaderJS = `(function () {
  var script = document.currentScript;
  if (!script || !script.src) return;
  var here = new URL(script.src, location.href);
  var base = here.pathname.replace(/script\.js$/, '');
  var mod = new URL(base + 'embed/main.js', here.origin);
  var params = new URLSearchParams(here.search);
  for (var key of ['who', 'tab_id']) {
    var value = params.get(key);
    if (value) mod.searchParams.set(key, value);
  }
  if (%t) mod.searchParams.set('logging', '1');
  mod.searchParams.set('maskPasswords', '%s');
  var tag = document.createElement('script');
  tag.type = 'module';
  tag.src = mod.href;
  (document.head || document.documentElement).appendChild(tag);
})();
`

func (s *Server) serveLoader(w http.ResponseWriter, r *http.Request) {
	if !s.enabled() {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	logging, maskPasswords, _ := s.clientConfig()
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = fmt.Fprintf(w, loaderJS, logging, boolFlag(maskPasswords))
}

func (s *Server) serveClientConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	logging, maskPasswords, authTokenKeys := s.clientConfig()
	keysJSON, err := json.Marshal(authTokenKeys)
	if err != nil {
		keysJSON = []byte("[]")
	}
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = fmt.Fprintf(
		w,
		"window.__rrwRemoteLogging = %t;\nwindow.__rrwRemoteConfig = { logging: %t, maskPasswords: %t, authTokenKeys: %s };\n",
		logging,
		logging,
		maskPasswords,
		keysJSON,
	)
}

func (s *Server) clientConfig() (logging, maskPasswords bool, authTokenKeys []string) {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	logging = s.cfg.Logging
	maskPasswords = s.cfg.MaskPasswords == nil || *s.cfg.MaskPasswords
	authTokenKeys = append(authTokenKeys, s.cfg.AuthTokenKeys...)
	return logging, maskPasswords, authTokenKeys
}

func boolFlag(value bool) string {
	if value {
		return "1"
	}
	return "0"
}

func (s *Server) supportHandler(next http.Handler) http.Handler {
	if s.authenticate == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "support authentication unavailable", http.StatusUnauthorized)
		})
	}
	return s.authenticate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.isTeacher == nil || !s.isTeacher(r) {
			http.Error(w, "teacher access required", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	}))
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	if !s.enabled() {
		http.NotFound(w, r)
		return
	}
	if r.URL.Query().Get("role") == "support" {
		s.supportHandler(http.HandlerFunc(s.serveWS)).ServeHTTP(w, r)
		return
	}
	s.serveWS(w, r)
}

func (s *Server) serveWS(w http.ResponseWriter, r *http.Request) {
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		s.handleWebSocket(w, r)
		return
	}
	http.Error(w, "websocket upgrade required", http.StatusBadRequest)
}
