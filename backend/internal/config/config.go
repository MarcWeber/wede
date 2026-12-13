package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"wede/backend/internal/weakpass"
)

// ── Config schema ────────────────────────────────────────────────────────────

type VisibleTabPolicy string

const (
	VisibleTabChoose       VisibleTabPolicy = "choose"
	VisibleTabForce        VisibleTabPolicy = "force"
	VisibleTabForceVisible VisibleTabPolicy = "force-visible"
	VisibleTabDisabled     VisibleTabPolicy = "false"
)

// UnmarshalJSON accepts legacy booleans as well as the explicit visibility
// policies. A legacy true allowed a user choice; false disabled the tab type.
func (p *VisibleTabPolicy) UnmarshalJSON(data []byte) error {
	var enabled bool
	if err := json.Unmarshal(data, &enabled); err == nil {
		if enabled {
			*p = VisibleTabChoose
		} else {
			*p = VisibleTabDisabled
		}
		return nil
	}
	var value string
	if err := json.Unmarshal(data, &value); err != nil {
		return fmt.Errorf("visible_tab_types values must be choose, force, force-visible, or false")
	}
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "false" {
		*p = VisibleTabDisabled
		return nil
	}
	switch VisibleTabPolicy(value) {
	case VisibleTabChoose, VisibleTabForce, VisibleTabForceVisible:
		*p = VisibleTabPolicy(value)
		return nil
	default:
		return fmt.Errorf("invalid visible_tab_types policy %q (want choose, force, force-visible, or false)", value)
	}
}

// RRControlConfig is the rrweb co-browsing / remote-control configuration.
//
// The preferred form is a mapping:
//
//	rrcontrol:
//	  control: yes
//	  record: manual
//	  mask_passwords: false
//	  control_mask_passwords: false
//	  record_mask_passwords: true
//	  compress: true
//	  logging: false
//	  name_cache: ./.wede/rrcontrol-names
//	  recordings_directory: ./.wede/recordings
//
// The legacy scalar shorthand (rrcontrol: yes) is still accepted.
type RRControlConfig struct {
	// Control is off, no (watch only), ask (visitor consent), or yes (control).
	Control string `json:"control,omitempty"`
	// Record is an independent recording state: off, always, or manual.
	Record string `json:"record,omitempty"`
	// ControlCanvasRecording controls PDF/canvas capture in the live stream. always
	// and never are fixed; opt-in starts hidden with a viewer toggle, opt-out
	// starts shared with a viewer toggle. It does not affect archive recording.
	ControlCanvasRecording string `json:"control_canvas_recording,omitempty"`
	// ControlCanvasTiling is the live canvas tile size in CSS pixels. Nil uses 512;
	// 0 sends whole canvases. Archive recording is unaffected.
	ControlCanvasTiling *int `json:"control_canvas_tiling,omitempty"`
	// ControlCanvasQuality is the live canvas resolution divisor (1..8).
	ControlCanvasQuality int `json:"control_canvas_quality,omitempty"`
	// ControlCanvasWebPQuality is the live canvas WebP quality (0.1..1.0).
	ControlCanvasWebPQuality float64 `json:"control_canvas_webp_quality,omitempty"`
	// ControlCanvasCheckSecs is how often static canvases are rechecked (1..30).
	ControlCanvasCheckSecs int `json:"control_canvas_check_secs,omitempty"`
	// ControlAllowRecording lets a support watcher start/stop recording from
	// the dashboard. Requires record != off.
	ControlAllowRecording bool `json:"control_allow_recording,omitempty"`
	// MaskPasswords is a deprecated alias for the live stream only. The
	// archive defaults to masking; use record_mask_passwords to override.
	MaskPasswords *bool `json:"mask_passwords,omitempty"`
	// ControlMaskPasswords hides password values in the live stream. wede
	// defaults to false so support can fill login forms.
	ControlMaskPasswords *bool `json:"control_mask_passwords,omitempty"`
	// RecordMaskPasswords hides password values in the on-disk archive. wede
	// defaults to true.
	RecordMaskPasswords *bool `json:"record_mask_passwords,omitempty"`
	// Compress enables permessage-deflate on the WebSocket stream. Nil means
	// the library default (enabled).
	Compress *bool `json:"compress,omitempty"`
	// Logging enables verbose rrweb/control diagnostics.
	Logging bool `json:"logging,omitempty"`
	// NameCache is the append-only id->name file. Empty keeps names in memory.
	NameCache string `json:"name_cache,omitempty"`
	// RecordingsDirectory stores archive recordings. Empty uses
	// <data-dir>/recordings when recording is enabled.
	RecordingsDirectory string `json:"recordings_directory,omitempty"`
}

// UnmarshalJSON accepts either the mapping form or the legacy scalar mode.
func (c *RRControlConfig) UnmarshalJSON(data []byte) error {
	var mode string
	if err := json.Unmarshal(data, &mode); err == nil {
		*c = RRControlConfig{Control: mode}
		return nil
	}
	type plain RRControlConfig
	var value plain
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&value); err != nil {
		return err
	}
	*c = RRControlConfig(value)
	return nil
}

// Config is the merged runtime configuration. It intentionally keeps the
// legacy single-password fields for backwards compatibility; when Users is
// non-empty each configured user signs in with their own entry.
type Config struct {
	Branding             string                     `json:"branding,omitempty"`
	Password             string                     `json:"password,omitempty"`
	Users                map[string]string          `json:"users,omitempty"`
	Teachers             StringList                 `json:"teachers,omitempty"`
	Port                 string                     `json:"port,omitempty"`
	Host                 string                     `json:"host,omitempty"`
	Workspaces           map[string]WorkspaceConfig `json:"workspaces,omitempty"`
	Defaults             Defaults                   `json:"defaults,omitempty"`
	TokenLinkLogin       string                     `json:"token_link_login,omitempty"`
	RRControl            RRControlConfig            `json:"rrcontrol,omitempty"`
	SessionTimeoutHours  int                        `json:"session_timeout_hours,omitempty"`
	PersistMode          string                     `json:"persist_mode,omitempty"`
	PersistModeDirtySecs int                        `json:"persist_mode_dirty_secs,omitempty"`

	// Deprecated flat rrcontrol keys, kept so older configs keep loading.
	// They are merged into RRControl by normalizeRRControl.
	RRControlLogging       bool   `json:"rrcontrol_logging,omitempty"`
	RRControlMaskPasswords *bool  `json:"rrcontrol_mask_passwords,omitempty"`
	RRControlNameCache     string `json:"rrcontrol_name_cache,omitempty"`

	// MinPasswordChars is the minimum length for a plaintext password or user
	// entry. 0 disables the check. Defaults to 12.
	MinPasswordChars int `json:"min_password_chars,omitempty"`

	// Host is the interface address wede binds to. Defaults to "127.0.0.1"
	// (localhost only). Set to "0.0.0.0" to listen on all interfaces, which is
	// required when wede is accessed from another machine or a Docker host.
	// Keeping the default protects users running wede on a shared machine.

	// FrameAncestors controls which origins may embed wede in an iframe.
	// Emitted as: Content-Security-Policy: frame-ancestors <value>
	// Leave empty (default) for 'self' — blocks all cross-origin framing.
	FrameAncestors string `json:"frame_ancestors,omitempty"`

	// DotWede is the directory under which wede keeps its owner-controlled
	// .wede state directory. The default "." stores state in ./.wede relative
	// to the process working directory. Set WEDE_DATA_DIR to override the exact
	// state directory, or set DotWede directly to a .wede path.
	DotWede string `json:"dotwede,omitempty"`

	// WorkspaceRoot is the base directory under which dynamic workspaces may be
	// opened. Default (empty): the user's home directory. Override with the
	// WEDE_WORKSPACE_ROOT environment variable or this config key.
	WorkspaceRoot string `json:"workspace_root,omitempty"`

	// WorkspaceAllowCustomDirectory enables creating a workspace from an
	// arbitrary directory path (WorkspaceSwitcher / ?workspace=directory:...).
	// Disabled by default so deployments stay limited to configured templates.
	WorkspaceAllowCustomDirectory bool `json:"workspace_allow_custom_directory,omitempty"`

	// ServeLanding controls whether the marketing landing page and /site/*
	// docs viewer are hosted. Cloud-only; local wede serves only the IDE.
	ServeLanding bool `json:"serve_landing,omitempty"`

	TunnelEnabled bool `json:"tunnel_enabled,omitempty"`

	// Debug enables verbose debug logging (collab cursor messages, presence
	// broadcasts, etc.). Defaults to false.
	Debug bool `json:"debug,omitempty"`

	// VisibleTabTypes controls whether users can choose, must be able to choose,
	// must keep visible, or may not use each tab type.
	VisibleTabTypes map[string]VisibleTabPolicy `json:"visible_tab_types,omitempty"`

	// ViewImage controls how image files are opened by default:
	//   "tab-viewer" — embed the image viewer in a tab (default)
	//   "external"   — offer an external-tab link instead
	// Users can override this in Settings; the config value is only the default.
	ViewImage string `json:"view_image,omitempty"`

	// ViewPdf controls how PDF files are opened by default:
	//   "tab-pdf-js"  — embed the pdf.js viewer in a tab (default)
	//   "tab-choose"  — show [open here] / [open in external tab] buttons
	//   "external"    — offer an external-tab link instead
	// Users can override this in Settings; the config value is only the default.
	ViewPdf string `json:"view_pdf,omitempty"`

	// FileHidePatterns is a list of glob patterns for files and directories
	// that should be hidden in the FileExplorer. Matching entries are excluded
	// from the file tree, Quick Open, and search. Supports shell-style wildcards
	// (*, ?, [abc]). Default hides common noise: .wede-collab-*, .DS_Store,
	// .nfs*, node_modules, dist, build, .next, vendor, .cache, target.
	FileHidePatterns StringList `json:"file_hide_patterns,omitempty"`
}

const defaultSessionTimeoutHours = 24

// SessionTimeout returns the absolute lifetime of an authenticated session.
func (c *Config) SessionTimeout() time.Duration {
	if c == nil || c.SessionTimeoutHours <= 0 {
		return time.Duration(defaultSessionTimeoutHours) * time.Hour
	}
	return time.Duration(c.SessionTimeoutHours) * time.Hour
}

// DataDir returns the absolute owner-controlled state directory. DotWede names
// the parent directory (default "."), so dotwede: ./ stores state in ./.wede.
// A dotwede value whose final component is already .wede is used verbatim.
// WEDE_DATA_DIR overrides the resolved path exactly.
func (c *Config) DataDir() string {
	if env := strings.TrimSpace(os.Getenv("WEDE_DATA_DIR")); env != "" {
		clean := filepath.Clean(expandHomePath(env))
		if abs, err := filepath.Abs(clean); err == nil {
			clean = abs
		}
		return clean
	}
	raw := "."
	if c != nil && strings.TrimSpace(c.DotWede) != "" {
		raw = strings.TrimSpace(c.DotWede)
	}
	clean := filepath.Clean(expandHomePath(raw))
	if abs, err := filepath.Abs(clean); err == nil {
		clean = abs
	}
	if filepath.Base(clean) == ".wede" {
		return clean
	}
	return filepath.Join(clean, ".wede")
}

func expandHomePath(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			if path == "~" {
				return home
			}
			return filepath.Join(home, path[2:])
		}
	}
	return path
}

// WorkspaceConfig is one workspace template. A template is not a running
// session: joining/creating a session instantiates it.
type WorkspaceConfig struct {
	Path string `json:"path,omitempty"`
	// TimeoutSecs is the idle timeout after the last user leaves. nil uses
	// defaults.workspace_timeout_secs. 0 means never expire.
	TimeoutSecs *int `json:"timeout_secs,omitempty"`
	// Timeout is accepted as a shorter alias for timeout_secs.
	Timeout *int `json:"timeout,omitempty"`
	// LSP optionally names the language servers enabled for this template.
	LSP StringList `json:"lsp,omitempty"`
	// VisibleTo lists usernames allowed to use a workspace with lock: users.
	VisibleTo StringList `json:"visible_to,omitempty"`
	// Lock controls who may join this workspace template.
	Lock string `json:"lock,omitempty"`
	// OpenToAnybody is retained to read legacy configs. New configs should use Lock.
	OpenToAnybody *bool `json:"open_to_anybody,omitempty"`
	// LegacyOpenToAnybody preserves the old authenticated-user-only behavior.
	LegacyOpenToAnybody bool `json:"-"`
	// VisibleTabTypes overrides which tab types are shown for this workspace.
	// Merged with global config: workspace-level values override global values.
	VisibleTabTypes map[string]VisibleTabPolicy `json:"visible_tab_types,omitempty"`
}

// EffectiveTimeout returns the template timeout, falling back to def.
func (w WorkspaceConfig) EffectiveTimeout(def int) int {
	if w.TimeoutSecs != nil {
		return *w.TimeoutSecs
	}
	if w.Timeout != nil {
		return *w.Timeout
	}
	return def
}

// EffectiveVisibleTabTypes merges global visible_tab_types with workspace-level
// overrides. If global is nil, all tabs default to true. Workspace-level entries
// override the global values. Returns nil if both are nil (meaning all tabs visible).
func (w WorkspaceConfig) EffectiveVisibleTabTypes(global map[string]VisibleTabPolicy) map[string]VisibleTabPolicy {
	if global == nil && w.VisibleTabTypes == nil {
		return nil
	}
	merged := make(map[string]VisibleTabPolicy)
	if global != nil {
		for k, v := range global {
			merged[k] = v
		}
	}
	for k, v := range w.VisibleTabTypes {
		merged[k] = v
	}
	return merged
}

// Defaults holds cross-template defaults.
type Defaults struct {
	WorkspaceTimeoutSecs int `json:"workspace_timeout_secs,omitempty"`
	// WorkspcaeTimeoutSecs tolerates the original draft's spelling.
	WorkspcaeTimeoutSecs int `json:"workspcae_timeout_secs,omitempty"`
}

func (d Defaults) Timeout() int {
	if d.WorkspaceTimeoutSecs > 0 || d.WorkspcaeTimeoutSecs == 0 {
		return d.WorkspaceTimeoutSecs
	}
	return d.WorkspcaeTimeoutSecs
}

// StringList accepts either a JSON/YAML list or a comma/space-separated string
// (the design draft used `teachers: name1, name2`).
type StringList []string

func (s *StringList) UnmarshalJSON(data []byte) error {
	var list []string
	if err := json.Unmarshal(data, &list); err == nil {
		*s = list
		return nil
	}
	var str string
	if err := json.Unmarshal(data, &str); err != nil {
		return err
	}
	*s = splitList(str)
	return nil
}

func splitList(s string) []string {
	fields := strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' })
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// ── Layered loading ─────────────────────────────────────────────────────────

const configName = "wede.config.yaml"

// Layer is one entry from --configs: keys:mode:source.
type Layer struct {
	Keys   []string
	Hot    bool
	Source string
}

var validKeys = map[string]bool{
	"all": true, "users": true, "teachers": true, "workspaces": true, "defaults": true, "rrcontrol": true, "rrcontrol_logging": true, "rrcontrol_mask_passwords": true, "rrcontrol_name_cache": true, "persist_mode": true, "persist_mode_dirty_secs": true,
}

// ParseLayerSpec parses "users,teachers:hot:foo.yaml". The source may itself
// contain colons (only the first two colons are separators).
func ParseLayerSpec(spec string) (Layer, error) {
	parts := strings.SplitN(strings.TrimSpace(spec), ":", 3)
	if len(parts) != 3 {
		return Layer{}, fmt.Errorf("invalid config layer %q (want keys:mode:source)", spec)
	}
	keys := splitList(parts[0])
	if len(keys) == 0 {
		return Layer{}, fmt.Errorf("invalid config layer %q (no keys)", spec)
	}
	for _, k := range keys {
		if !validKeys[k] {
			return Layer{}, fmt.Errorf("invalid config key %q (want all|users|teachers|workspaces|defaults|rrcontrol|rrcontrol_logging|rrcontrol_mask_passwords|rrcontrol_name_cache|persist_mode|persist_mode_dirty_secs)", k)
		}
	}
	mode := strings.ToLower(strings.TrimSpace(parts[1]))
	if mode != "cached" && mode != "hot" {
		return Layer{}, fmt.Errorf("invalid config mode %q (want cached|hot)", parts[1])
	}
	source := strings.TrimSpace(parts[2])
	if source == "" {
		return Layer{}, fmt.Errorf("invalid config layer %q (empty source)", spec)
	}
	return Layer{Keys: keys, Hot: mode == "hot", Source: source}, nil
}

// ParseLayerSpecs accepts repeated/comma/space-separated --configs values.
func ParseLayerSpecs(specs []string) ([]Layer, error) {
	var out []Layer
	for _, raw := range specs {
		for _, spec := range splitLayerSpecs(raw) {
			l, err := ParseLayerSpec(spec)
			if err != nil {
				return nil, err
			}
			out = append(out, l)
		}
	}
	return out, nil
}

func splitLayerSpecs(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if strings.Contains(raw, ",") {
		return splitList(raw)
	}
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return nil
	}
	// Treat whitespace as a separator only when every token looks like a
	// layer (keys:mode:source). Otherwise a source path containing spaces is
	// kept intact.
	for _, f := range fields {
		if strings.Count(f, ":") < 2 {
			return []string{raw}
		}
	}
	return fields
}

// Store holds the merged config and can rebuild it for hot layers.
type Store struct {
	mu      sync.RWMutex
	cfg     *Config
	layers  []Layer
	cached  map[int][]byte
	sources []string

	watchMu sync.Mutex
	mods    map[int]fileStamp
}

type fileStamp struct {
	mod  time.Time
	size int64
}

// Load loads the legacy single config (used by tests and old callers).
func Load() *Config {
	st, err := LoadLayers(nil)
	if err != nil {
		log.Fatal(err)
	}
	return st.Current()
}

// LoadLayers merges the given layers. With no layers it searches for the
// legacy wede.config.yaml exactly like the original single-file loader.
func LoadLayers(layers []Layer) (*Store, error) {
	st := &Store{
		layers: layers,
		cached: make(map[int][]byte),
		mods:   make(map[int]fileStamp),
	}
	if len(layers) == 0 {
		path, data, err := findLegacy()
		if err != nil {
			return nil, err
		}
		st.layers = []Layer{{Keys: []string{"all"}, Source: path}}
		st.cached[0] = data
		st.sources = []string{path}
	}
	for i, l := range st.layers {
		if _, ok := st.cached[i]; ok {
			continue
		}
		if l.Source == "-" {
			data, err := os.ReadFile("/dev/stdin")
			if err != nil {
				return nil, fmt.Errorf("read config stdin: %w", err)
			}
			st.cached[i] = data
			continue
		}
		if !l.Hot {
			data, err := os.ReadFile(l.Source)
			if err != nil {
				return nil, fmt.Errorf("read config %s: %w", l.Source, err)
			}
			st.cached[i] = data
		}
	}
	cfg, err := st.build()
	if err != nil {
		return nil, err
	}
	st.cfg = cfg
	if len(st.sources) == 0 {
		for _, l := range st.layers {
			st.sources = append(st.sources, l.Source)
		}
	}
	// Record hot-layer stamps now so the first change after startup triggers a
	// reload (the initial stamp is not itself treated as a change).
	st.hotChanged()
	return st, nil
}

// Current returns the current merged config. Callers must treat it as read-only.
func (s *Store) Current() *Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

// Sources returns the layer sources (for startup logging).
func (s *Store) Sources() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]string(nil), s.sources...)
}

// Reload rebuilds the config atomically. On any error the previous snapshot is
// kept and the error returned.
func (s *Store) Reload() error {
	cfg, err := s.build()
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.cfg = cfg
	s.mu.Unlock()
	return nil
}

// StartHotReload polls hot layers and calls onChange with a new snapshot after a
// successful rebuild. Cached layers never trigger reloads.
func (s *Store) StartHotReload(interval time.Duration, onChange func(*Config)) {
	hot := false
	for _, l := range s.layers {
		if l.Hot && l.Source != "-" {
			hot = true
			break
		}
	}
	if !hot {
		return
	}
	if interval <= 0 {
		interval = time.Second
	}
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for range t.C {
			if !s.hotChanged() {
				continue
			}
			if err := s.Reload(); err != nil {
				log.Printf("config reload: %v (keeping last good config)", err)
				continue
			}
			log.Printf("config reloaded")
			if onChange != nil {
				onChange(s.Current())
			}
		}
	}()
}

func (s *Store) hotChanged() bool {
	s.watchMu.Lock()
	defer s.watchMu.Unlock()
	changed := false
	for i, l := range s.layers {
		if !l.Hot || l.Source == "-" {
			continue
		}
		info, err := os.Stat(l.Source)
		if err != nil {
			if _, had := s.mods[i]; had {
				delete(s.mods, i)
				changed = true
			}
			continue
		}
		st := fileStamp{mod: info.ModTime(), size: info.Size()}
		prev, had := s.mods[i]
		if !had || prev != st {
			s.mods[i] = st
			if had { // first observation only records the stamp
				changed = true
			}
		}
	}
	return changed
}

func (s *Store) build() (*Config, error) {
	merged := map[string]any{}
	for i, l := range s.layers {
		data, err := s.layerData(i, l)
		if err != nil {
			return nil, err
		}
		m, err := decodeMap(data, l.Source)
		if err != nil {
			return nil, err
		}
		selected := selectKeys(m, l.Keys)
		mergeInto(merged, selected)
	}
	raw, err := json.Marshal(merged)
	if err != nil {
		return nil, err
	}
	cfg := &Config{
		Branding:             "wede",
		Port:                 "9090",
		Host:                 "127.0.0.1",
		Defaults:             Defaults{WorkspaceTimeoutSecs: 600},
		MinPasswordChars:     12,
		TokenLinkLogin:       "off",
		RRControl:            RRControlConfig{Control: "no"},
		SessionTimeoutHours:  defaultSessionTimeoutHours,
		PersistMode:          "none",
		PersistModeDirtySecs: defaultPersistModeDirtySecs,
		ViewImage:            "tab-viewer",
		ViewPdf:              "tab-pdf-js",
		DotWede:              ".",
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(cfg); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if err := normalizeSessionTimeout(cfg); err != nil {
		return nil, err
	}
	if err := normalizePersistMode(cfg); err != nil {
		return nil, err
	}
	if err := normalizePersistModeDirtySecs(cfg); err != nil {
		return nil, err
	}
	if len(cfg.Users) == 0 && cfg.Password == "" {
		return nil, fmt.Errorf("password or users required in config")
	}
	if err := validatePasswords(cfg); err != nil {
		return nil, err
	}
	cfg.Branding = strings.TrimSpace(cfg.Branding)
	if cfg.Branding == "" {
		cfg.Branding = "wede"
	}
	if len(cfg.Branding) > 64 {
		return nil, fmt.Errorf("branding must be at most 64 characters")
	}
	if err := normalizeTokenLinkLogin(cfg); err != nil {
		return nil, err
	}
	if err := normalizeRRControl(cfg); err != nil {
		return nil, err
	}
	if cfg.Defaults.Timeout() < 0 {
		return nil, fmt.Errorf("defaults.workspace_timeout_secs must be >= 0")
	}
	if err := normalizeViewModes(cfg); err != nil {
		return nil, err
	}
	if err := normalizeWorkspaceLocks(cfg); err != nil {
		return nil, err
	}
	resolveWorkspaceRoot(cfg)
	return cfg, nil
}

func (s *Store) layerData(i int, l Layer) ([]byte, error) {
	if data, ok := s.cached[i]; ok {
		return data, nil
	}
	data, err := os.ReadFile(l.Source)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", l.Source, err)
	}
	return data, nil
}

func findLegacy() (string, []byte, error) {
	if cwd, err := os.Getwd(); err == nil {
		dir := cwd
		for {
			p := filepath.Join(dir, configName)
			if d, err := os.ReadFile(p); err == nil {
				return p, d, nil
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		p := filepath.Join(home, ".config", "wede", configName)
		if d, err := os.ReadFile(p); err == nil {
			return p, d, nil
		}
	}
	if exe, err := os.Executable(); err == nil {
		p := filepath.Join(filepath.Dir(exe), configName)
		if d, err := os.ReadFile(p); err == nil {
			return p, d, nil
		}
	}
	return "", nil, fmt.Errorf("wede.config.yaml not found (searched cwd, parent dirs, ~/.config/wede/, and next to executable)")
}

func decodeMap(data []byte, source string) (map[string]any, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return map[string]any{}, nil
	}
	lower := strings.ToLower(source)
	jsonFirst := strings.HasSuffix(lower, ".json") || trimmed[0] == '{'
	if jsonFirst {
		var m map[string]any
		if err := json.Unmarshal(trimmed, &m); err == nil {
			return normalizeMap(m), nil
		}
	}
	var m map[string]any
	if err := yaml.Unmarshal(trimmed, &m); err != nil {
		if jsonFirst {
			var jm map[string]any
			if jerr := json.Unmarshal(trimmed, &jm); jerr == nil {
				return normalizeMap(jm), nil
			}
		}
		return nil, fmt.Errorf("parse config %s: %w", source, err)
	}
	return normalizeMap(m), nil
}

func normalizeMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = normalizeValue(v)
	}
	return out
}

func normalizeValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return normalizeMap(x)
	case map[any]any:
		m := make(map[string]any, len(x))
		for k, v := range x {
			m[fmt.Sprint(k)] = normalizeValue(v)
		}
		return m
	case []any:
		for i := range x {
			x[i] = normalizeValue(x[i])
		}
		return x
	default:
		return v
	}
}

func selectKeys(m map[string]any, keys []string) map[string]any {
	for _, k := range keys {
		if k == "all" {
			return m
		}
	}
	out := make(map[string]any, len(keys))
	for _, k := range keys {
		if v, ok := m[k]; ok {
			out[k] = v
		}
	}
	return out
}

func mergeInto(dst, src map[string]any) {
	for k, v := range src {
		if v == nil {
			delete(dst, k)
			continue
		}
		if sm, ok := v.(map[string]any); ok {
			dm, ok := dst[k].(map[string]any)
			if !ok {
				dm = map[string]any{}
				dst[k] = dm
			}
			mergeInto(dm, sm)
			continue
		}
		dst[k] = v
	}
}

func resolveWorkspaceRoot(cfg *Config) {
	if env := os.Getenv("WEDE_WORKSPACE_ROOT"); env != "" {
		cfg.WorkspaceRoot = env
	}
	if cfg.WorkspaceRoot == "" {
		if home, err := os.UserHomeDir(); err == nil {
			cfg.WorkspaceRoot = home
		}
	}
	if abs, err := filepath.Abs(cfg.WorkspaceRoot); err == nil {
		cfg.WorkspaceRoot = abs
	}
}

// parse keeps the original single-buffer parsing contract for tests. YAML is
// accepted too.
func parse(data []byte) (*Config, error) {
	m, err := decodeMap(data, "config")
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	cfg := &Config{
		Branding:             "wede",
		Port:                 "9090",
		Host:                 "127.0.0.1",
		Defaults:             Defaults{WorkspaceTimeoutSecs: 600},
		TokenLinkLogin:       "off",
		RRControl:            RRControlConfig{Control: "no"},
		SessionTimeoutHours:  defaultSessionTimeoutHours,
		PersistMode:          "none",
		PersistModeDirtySecs: defaultPersistModeDirtySecs,
		ViewImage:            "tab-viewer",
		ViewPdf:              "tab-pdf-js",
		DotWede:              ".",
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(cfg); err != nil {
		return nil, fmt.Errorf("invalid wede.config.yaml: %w", err)
	}
	if err := normalizeSessionTimeout(cfg); err != nil {
		return nil, err
	}
	if err := normalizePersistMode(cfg); err != nil {
		return nil, err
	}
	if err := normalizePersistModeDirtySecs(cfg); err != nil {
		return nil, err
	}
	if err := normalizeTokenLinkLogin(cfg); err != nil {
		return nil, err
	}
	if err := normalizeRRControl(cfg); err != nil {
		return nil, err
	}
	if len(cfg.Users) == 0 && cfg.Password == "" {
		return nil, fmt.Errorf("password is required in wede.config.yaml")
	}
	if err := normalizeViewModes(cfg); err != nil {
		return nil, err
	}
	if err := normalizeWorkspaceLocks(cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

func normalizeSessionTimeout(cfg *Config) error {
	if cfg.SessionTimeoutHours == 0 {
		cfg.SessionTimeoutHours = defaultSessionTimeoutHours
	}
	maxHours := int((1<<63 - 1) / int64(time.Hour))
	if cfg.SessionTimeoutHours < 1 || cfg.SessionTimeoutHours > maxHours {
		return fmt.Errorf("session_timeout_hours must be between 1 and %d", maxHours)
	}
	return nil
}

func normalizePersistMode(cfg *Config) error {
	cfg.PersistMode = strings.ToLower(strings.TrimSpace(cfg.PersistMode))
	if cfg.PersistMode == "" {
		cfg.PersistMode = "none"
	}
	switch cfg.PersistMode {
	case "none", "tmux", "screen":
		return nil
	default:
		return fmt.Errorf("persist_mode must be one of: none, tmux, screen")
	}
}

const defaultPersistModeDirtySecs = 300
const minPersistModeDirtySecs = 20

func normalizePersistModeDirtySecs(cfg *Config) error {
	if cfg.PersistModeDirtySecs == 0 {
		cfg.PersistModeDirtySecs = defaultPersistModeDirtySecs
	}
	maxSeconds := int((1<<63 - 1) / int64(time.Second))
	if cfg.PersistModeDirtySecs < minPersistModeDirtySecs || cfg.PersistModeDirtySecs > maxSeconds {
		return fmt.Errorf("persist_mode_dirty_secs must be between %d and %d", minPersistModeDirtySecs, maxSeconds)
	}
	return nil
}

func normalizeTokenLinkLogin(cfg *Config) error {
	if cfg.TokenLinkLogin == "" {
		cfg.TokenLinkLogin = "off"
	}
	switch cfg.TokenLinkLogin {
	case "off", "keep", "remove":
		return nil
	default:
		return fmt.Errorf("token_link_login must be one of: off, keep, remove")
	}
}

func normalizeRRControl(cfg *Config) error {
	if cfg.RRControlLogging {
		cfg.RRControl.Logging = true
	}
	if cfg.RRControl.MaskPasswords == nil && cfg.RRControlMaskPasswords != nil {
		cfg.RRControl.MaskPasswords = cfg.RRControlMaskPasswords
	}
	if cfg.RRControl.NameCache == "" && cfg.RRControlNameCache != "" {
		cfg.RRControl.NameCache = cfg.RRControlNameCache
	}
	if cfg.RRControl.Control == "" {
		cfg.RRControl.Control = "no"
	}
	switch cfg.RRControl.Control {
	case "off", "ask", "no", "yes":
	default:
		return fmt.Errorf("rrcontrol.control must be one of: off, ask, no, yes")
	}
	switch cfg.RRControl.Record {
	case "":
		cfg.RRControl.Record = "off"
	case "off", "always", "manual":
	case "on", "yes", "true":
		cfg.RRControl.Record = "always"
	case "no", "false":
		cfg.RRControl.Record = "off"
	default:
		return fmt.Errorf("rrcontrol.record must be one of: off, always, manual")
	}
	switch cfg.RRControl.ControlCanvasRecording {
	case "":
		cfg.RRControl.ControlCanvasRecording = "never"
	case "always", "never", "opt-in", "opt-out":
	case "optin", "opt_in":
		cfg.RRControl.ControlCanvasRecording = "opt-in"
	case "optout", "opt_out":
		cfg.RRControl.ControlCanvasRecording = "opt-out"
	case "on", "yes", "true":
		cfg.RRControl.ControlCanvasRecording = "always"
	case "off", "no", "false":
		cfg.RRControl.ControlCanvasRecording = "never"
	default:
		return fmt.Errorf("rrcontrol.control_canvas_recording must be one of: always, never, opt-in, opt-out")
	}
	if cfg.RRControl.ControlCanvasTiling == nil {
		size := 512
		cfg.RRControl.ControlCanvasTiling = &size
	} else if size := *cfg.RRControl.ControlCanvasTiling; size < 0 || size > 4096 || (size > 0 && size < 64) {
		return fmt.Errorf("rrcontrol.control_canvas_tiling must be 0 or between 64 and 4096")
	}
	if cfg.RRControl.ControlCanvasQuality == 0 {
		cfg.RRControl.ControlCanvasQuality = 2
	} else if cfg.RRControl.ControlCanvasQuality < 1 || cfg.RRControl.ControlCanvasQuality > 8 {
		return fmt.Errorf("rrcontrol.control_canvas_quality must be between 1 and 8")
	}
	if cfg.RRControl.ControlCanvasWebPQuality == 0 {
		cfg.RRControl.ControlCanvasWebPQuality = 0.6
	} else if cfg.RRControl.ControlCanvasWebPQuality < 0.1 || cfg.RRControl.ControlCanvasWebPQuality > 1 {
		return fmt.Errorf("rrcontrol.control_canvas_webp_quality must be between 0.1 and 1.0")
	}
	if cfg.RRControl.ControlCanvasCheckSecs == 0 {
		cfg.RRControl.ControlCanvasCheckSecs = 2
	} else if cfg.RRControl.ControlCanvasCheckSecs < 1 || cfg.RRControl.ControlCanvasCheckSecs > 30 {
		return fmt.Errorf("rrcontrol.control_canvas_check_secs must be between 1 and 30")
	}
	return nil
}

func normalizeWorkspaceLocks(cfg *Config) error {
	for name, workspace := range cfg.Workspaces {
		workspace.Lock = strings.ToLower(strings.TrimSpace(workspace.Lock))
		if workspace.Lock != "" && workspace.OpenToAnybody != nil {
			return fmt.Errorf("workspaces.%s: use lock instead of open_to_anybody, not both", name)
		}
		if workspace.Lock == "" {
			switch {
			case workspace.OpenToAnybody != nil && *workspace.OpenToAnybody:
				workspace.Lock = "users"
				workspace.LegacyOpenToAnybody = true
			case len(workspace.VisibleTo) > 0:
				workspace.Lock = "users"
			default:
				workspace.Lock = "closed"
			}
		}
		switch workspace.Lock {
		case "closed", "users", "anon-ro", "anon-rw":
		default:
			return fmt.Errorf("workspaces.%s.lock must be one of: closed, users, anon-ro, anon-rw", name)
		}
		cfg.Workspaces[name] = workspace
	}
	return nil
}

// normalizeViewModes applies defaults and validates the media view preferences.
// These are defaults only: the UI lets each user override them locally.
func normalizeViewModes(cfg *Config) error {
	if cfg.ViewImage == "" {
		cfg.ViewImage = "tab-viewer"
	}
	switch cfg.ViewImage {
	case "tab-viewer", "external":
	default:
		return fmt.Errorf("view_image must be one of: tab-viewer, external")
	}

	if cfg.ViewPdf == "" {
		cfg.ViewPdf = "tab-pdf-js"
	}
	switch cfg.ViewPdf {
	case "tab-pdf-js", "tab-choose", "external":
	default:
		return fmt.Errorf("view_pdf must be one of: tab-pdf-js, tab-choose, external")
	}
	return nil
}

// validatePasswords enforces the password policy on plaintext passwords and
// user entries. `sha256:` entries are opaque digests and are skipped.
func validatePasswords(cfg *Config) error {
	if cfg.MinPasswordChars <= 0 {
		return nil
	}
	if pw := cfg.Password; pw != "" && !strings.HasPrefix(pw, "sha256:") {
		if err := checkPassword(pw, cfg.MinPasswordChars); err != nil {
			return fmt.Errorf("password: %w", err)
		}
	}
	for name, pw := range cfg.Users {
		if pw == "" || strings.HasPrefix(pw, "sha256:") {
			continue
		}
		if err := checkPassword(pw, cfg.MinPasswordChars); err != nil {
			return fmt.Errorf("user %q: %w", name, err)
		}
	}
	return nil
}

func checkPassword(pw string, min int) error {
	if len(pw) < min {
		return fmt.Errorf("min %d chars required for password. Your password might be right, we still reject it for security concerns.", min)
	}
	if weakpass.IsCommon(pw) {
		return fmt.Errorf("password is too common. Your password might be right, we still reject it for security concerns.")
	}
	return nil
}

// PasswordMatches reports whether password matches a configured value. Plain
// values are supported for backwards compatibility; values with a `sha256:`
// prefix are compared as SHA-256 hex digests.
func PasswordMatches(expected, given string) bool {
	if strings.HasPrefix(expected, "sha256:") {
		sum := sha256.Sum256([]byte(given))
		return subtleEqual(strings.TrimPrefix(expected, "sha256:"), hex.EncodeToString(sum[:]))
	}
	return subtleEqual(expected, given)
}

func subtleEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	var v byte
	for i := 0; i < len(a); i++ {
		v |= a[i] ^ b[i]
	}
	return v == 0
}
