package config

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParseDefaults(t *testing.T) {
	cfg, err := parse([]byte(`{"password":"x"}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if cfg.Port != "9090" {
		t.Errorf("Port = %q, want default 9090", cfg.Port)
	}
	if cfg.Host != "127.0.0.1" {
		t.Errorf("Host = %q, want default 127.0.0.1", cfg.Host)
	}
	// ServeLanding is cloud-only: a local self-hosted wede must default to off so
	// the marketing landing never shadows the IDE's own /assets/*.
	if cfg.ServeLanding {
		t.Error("ServeLanding should default to false")
	}
	if cfg.TunnelEnabled {
		t.Error("TunnelEnabled should default to false")
	}
	if cfg.TokenLinkLogin != "off" {
		t.Errorf("TokenLinkLogin = %q, want default off", cfg.TokenLinkLogin)
	}
	if cfg.RRControl.Control != "no" {
		t.Errorf("RRControl.Control = %q, want default no", cfg.RRControl.Control)
	}
	if cfg.RRControl.Record != "off" {
		t.Errorf("RRControl.Record = %q, want default off", cfg.RRControl.Record)
	}
	if cfg.SessionTimeoutHours != 24 {
		t.Errorf("SessionTimeoutHours = %d, want default 24", cfg.SessionTimeoutHours)
	}
	if cfg.PersistMode != "none" {
		t.Errorf("PersistMode = %q, want default none", cfg.PersistMode)
	}
	if cfg.PersistModeDirtySecs != 300 {
		t.Errorf("PersistModeDirtySecs = %d, want default 300", cfg.PersistModeDirtySecs)
	}
}

func TestParsePersistMode(t *testing.T) {
	for _, mode := range []string{"none", "tmux", "screen"} {
		t.Run(mode, func(t *testing.T) {
			cfg, err := parse([]byte(`{"password":"x","persist_mode":"` + mode + `"}`))
			if err != nil {
				t.Fatalf("parse persist_mode %q: %v", mode, err)
			}
			if cfg.PersistMode != mode {
				t.Errorf("PersistMode = %q, want %q", cfg.PersistMode, mode)
			}
		})
	}
	if _, err := parse([]byte(`{"password":"x","persist_mode":"other"}`)); err == nil {
		t.Fatal("expected invalid persist_mode to be rejected")
	}
	layer, err := ParseLayerSpec("persist_mode:hot:mode.yaml")
	if err != nil || len(layer.Keys) != 1 || layer.Keys[0] != "persist_mode" {
		t.Fatalf("persist_mode config layer = %+v, err=%v", layer, err)
	}
}

func TestParseVisibleTabPolicies(t *testing.T) {
	cfg, err := parse([]byte(`{"password":"x","visible_tab_types":{"files":"choose","search":"force","settings":"force-visible","log":"false","git":true,"api":false}}`))
	if err != nil {
		t.Fatalf("parse visible tab policies: %v", err)
	}
	want := map[string]VisibleTabPolicy{
		"files": VisibleTabChoose, "search": VisibleTabForce,
		"settings": VisibleTabForceVisible, "log": VisibleTabDisabled,
		"git": VisibleTabChoose, "api": VisibleTabDisabled,
	}
	for key, value := range want {
		if got := cfg.VisibleTabTypes[key]; got != value {
			t.Errorf("visible_tab_types[%q] = %q, want %q", key, got, value)
		}
	}
	yamlConfig, err := parse([]byte("password: x\nvisible_tab_types:\n  settings: force-visible\n"))
	if err != nil || yamlConfig.VisibleTabTypes["settings"] != VisibleTabForceVisible {
		t.Fatalf("parse YAML force-visible policy: config=%+v err=%v", yamlConfig, err)
	}
	if _, err := parse([]byte(`{"password":"x","visible_tab_types":{"settings":"always"}}`)); err == nil {
		t.Fatal("expected an unknown tab visibility policy to be rejected")
	}
}

func TestParsePersistModeDirtySecs(t *testing.T) {
	cfg, err := parse([]byte(`{"password":"x","persist_mode_dirty_secs":20}`))
	if err != nil {
		t.Fatalf("parse persist_mode_dirty_secs: %v", err)
	}
	if cfg.PersistModeDirtySecs != 20 {
		t.Fatalf("PersistModeDirtySecs = %d, want 20", cfg.PersistModeDirtySecs)
	}
	if cfg, err := parse([]byte(`{"password":"x","persist_mode_dirty_secs":0}`)); err != nil || cfg.PersistModeDirtySecs != 300 {
		t.Fatalf("zero dirty timeout should use default 300 seconds; config=%+v err=%v", cfg, err)
	}
	if _, err := parse([]byte(`{"password":"x","persist_mode_dirty_secs":19}`)); err == nil {
		t.Fatal("expected dirty timeout below 20 seconds to be rejected")
	}
	layer, err := ParseLayerSpec("persist_mode_dirty_secs:hot:mode.yaml")
	if err != nil || len(layer.Keys) != 1 || layer.Keys[0] != "persist_mode_dirty_secs" {
		t.Fatalf("persist_mode_dirty_secs config layer = %+v, err=%v", layer, err)
	}
}

func TestParseSessionTimeoutHours(t *testing.T) {
	cfg, err := parse([]byte(`{"password":"x","session_timeout_hours":48}`))
	if err != nil {
		t.Fatalf("parse session timeout: %v", err)
	}
	if cfg == nil {
		t.Fatal("parse returned nil config")
	}
	if cfg.SessionTimeoutHours != 48 || cfg.SessionTimeout() != 48*time.Hour {
		t.Fatalf("session timeout = %d hours / %s, want 48 hours", cfg.SessionTimeoutHours, cfg.SessionTimeout())
	}
	if cfg, err := parse([]byte(`{"password":"x","session_timeout_hours":0}`)); err != nil || cfg.SessionTimeoutHours != 24 {
		t.Fatalf("zero session timeout should use default 24 hours; config=%+v err=%v", cfg, err)
	}
	if _, err := parse([]byte(`{"password":"x","session_timeout_hours":-1}`)); err == nil {
		t.Fatal("expected negative session timeout to be rejected")
	}
}

func TestParseTokenLinkLoginModes(t *testing.T) {
	for _, mode := range []string{"off", "keep", "remove"} {
		t.Run(mode, func(t *testing.T) {
			cfg, err := parse([]byte(`{"password":"x","token_link_login":"` + mode + `"}`))
			if err != nil {
				t.Fatalf("parse token_link_login %q: %v", mode, err)
			}
			if cfg.TokenLinkLogin != mode {
				t.Errorf("TokenLinkLogin = %q, want %q", cfg.TokenLinkLogin, mode)
			}
		})
	}
	if _, err := parse([]byte(`{"password":"x","token_link_login":"yes"}`)); err == nil {
		t.Fatal("expected invalid token_link_login mode to be rejected")
	}
}

func TestParseRRControlModes(t *testing.T) {
	for _, mode := range []string{"off", "ask", "no", "yes"} {
		t.Run(mode, func(t *testing.T) {
			cfg, err := parse([]byte(`{"password":"x","rrcontrol":"` + mode + `"}`))
			if err != nil {
				t.Fatalf("parse rrcontrol %q: %v", mode, err)
			}
			if cfg.RRControl.Control != mode {
				t.Errorf("RRControl.Control = %q, want %q", cfg.RRControl.Control, mode)
			}
		})
	}
	if _, err := parse([]byte(`{"password":"x","rrcontrol":"maybe"}`)); err == nil {
		t.Fatal("expected invalid rrcontrol mode to be rejected")
	}
}

func TestParseRRControlMapping(t *testing.T) {
	cfg, err := parse([]byte(`{"password":"x","rrcontrol":{
		"control":"ask","record":"manual","control_allow_recording":true,"mask_passwords":false,
		"control_mask_passwords":false,"record_mask_passwords":true,
		"control_canvas_recording":"opt-out","control_canvas_tiling":1024,"control_canvas_quality":4,
		"control_canvas_webp_quality":0.75,"control_canvas_check_secs":4,
		"compress":false,"logging":true,"name_cache":"/tmp/names",
		"recordings_directory":"/tmp/recordings"}}`))
	if err != nil {
		t.Fatalf("parse rrcontrol mapping: %v", err)
	}
	if cfg.RRControl.Control != "ask" {
		t.Errorf("control = %q, want ask", cfg.RRControl.Control)
	}
	if cfg.RRControl.MaskPasswords == nil || *cfg.RRControl.MaskPasswords {
		t.Error("mask_passwords = nil/true, want false")
	}
	if cfg.RRControl.ControlMaskPasswords == nil || *cfg.RRControl.ControlMaskPasswords {
		t.Error("control_mask_passwords = nil/true, want false")
	}
	if cfg.RRControl.RecordMaskPasswords == nil || !*cfg.RRControl.RecordMaskPasswords {
		t.Error("record_mask_passwords = nil/false, want true")
	}
	if cfg.RRControl.Record != "manual" {
		t.Errorf("record = %q, want manual", cfg.RRControl.Record)
	}
	if cfg.RRControl.ControlCanvasRecording != "opt-out" {
		t.Errorf("control_canvas_recording = %q, want opt-out", cfg.RRControl.ControlCanvasRecording)
	}
	if cfg.RRControl.ControlCanvasTiling == nil || *cfg.RRControl.ControlCanvasTiling != 1024 {
		t.Errorf("control_canvas_tiling = %v, want 1024", cfg.RRControl.ControlCanvasTiling)
	}
	if cfg.RRControl.ControlCanvasQuality != 4 {
		t.Errorf("control_canvas_quality = %d, want 4", cfg.RRControl.ControlCanvasQuality)
	}
	if cfg.RRControl.ControlCanvasWebPQuality != 0.75 {
		t.Errorf("control_canvas_webp_quality = %v, want 0.75", cfg.RRControl.ControlCanvasWebPQuality)
	}
	if cfg.RRControl.ControlCanvasCheckSecs != 4 {
		t.Errorf("control_canvas_check_secs = %d, want 4", cfg.RRControl.ControlCanvasCheckSecs)
	}
	if !cfg.RRControl.ControlAllowRecording {
		t.Error("control_allow_recording = false, want true")
	}
	if cfg.RRControl.RecordingsDirectory != "/tmp/recordings" {
		t.Errorf("recordings_directory = %q, want /tmp/recordings", cfg.RRControl.RecordingsDirectory)
	}
	if cfg.RRControl.Compress == nil || *cfg.RRControl.Compress {
		t.Error("compress = nil/true, want false")
	}
	if !cfg.RRControl.Logging {
		t.Error("logging = false, want true")
	}
	if cfg.RRControl.NameCache != "/tmp/names" {
		t.Errorf("name_cache = %q, want /tmp/names", cfg.RRControl.NameCache)
	}
}

func TestParseRRControlRecordModes(t *testing.T) {
	for input, want := range map[string]string{
		"":       "off",
		"off":    "off",
		"always": "always",
		"manual": "manual",
		"yes":    "always",
		"true":   "always",
		"no":     "off",
		"false":  "off",
	} {
		cfg, err := parse([]byte(`{"password":"x","rrcontrol":{"record":"` + input + `"}}`))
		if err != nil {
			t.Fatalf("parse record %q: %v", input, err)
		}
		if cfg.RRControl.Record != want {
			t.Errorf("record %q = %q, want %q", input, cfg.RRControl.Record, want)
		}
	}
	if _, err := parse([]byte(`{"password":"x","rrcontrol":{"record":"maybe"}}`)); err == nil {
		t.Fatal("expected invalid record mode to be rejected")
	}
}

func TestParseRRControlCanvasModes(t *testing.T) {
	for input, want := range map[string]string{
		"":        "never",
		"always":  "always",
		"never":   "never",
		"opt-in":  "opt-in",
		"opt_in":  "opt-in",
		"opt-out": "opt-out",
		"opt_out": "opt-out",
		"yes":     "always",
		"no":      "never",
	} {
		cfg, err := parse([]byte(`{"password":"x","rrcontrol":{"control_canvas_recording":"` + input + `"}}`))
		if err != nil {
			t.Fatalf("parse control_canvas_recording %q: %v", input, err)
		}
		if cfg.RRControl.ControlCanvasRecording != want {
			t.Errorf("control_canvas_recording %q = %q, want %q", input, cfg.RRControl.ControlCanvasRecording, want)
		}
	}
	if _, err := parse([]byte(`{"password":"x","rrcontrol":{"control_canvas_recording":"sometimes"}}`)); err == nil {
		t.Fatal("expected invalid control_canvas_recording mode to be rejected")
	}
}

func TestParseRRControlCanvasCaptureDefaults(t *testing.T) {
	cfg, err := parse([]byte(`{"password":"x","rrcontrol":{}}`))
	if err != nil {
		t.Fatalf("parse rrcontrol defaults: %v", err)
	}
	if cfg.RRControl.ControlCanvasTiling == nil || *cfg.RRControl.ControlCanvasTiling != 512 {
		t.Errorf("control_canvas_tiling = %v, want 512", cfg.RRControl.ControlCanvasTiling)
	}
	if cfg.RRControl.ControlCanvasQuality != 2 || cfg.RRControl.ControlCanvasWebPQuality != 0.6 || cfg.RRControl.ControlCanvasCheckSecs != 2 {
		t.Errorf("canvas capture defaults = quality %d webp %v check %d", cfg.RRControl.ControlCanvasQuality, cfg.RRControl.ControlCanvasWebPQuality, cfg.RRControl.ControlCanvasCheckSecs)
	}
	if _, err := parse([]byte(`{"password":"x","rrcontrol":{"control_canvas_tiling":32}}`)); err == nil {
		t.Fatal("expected too-small control_canvas_tiling to be rejected")
	}
	if _, err := parse([]byte(`{"password":"x","rrcontrol":{"control_canvas_quality":9}}`)); err == nil {
		t.Fatal("expected out-of-range control_canvas_quality to be rejected")
	}
	if _, err := parse([]byte(`{"password":"x","rrcontrol":{"control_canvas_webp_quality":1.5}}`)); err == nil {
		t.Fatal("expected out-of-range control_canvas_webp_quality to be rejected")
	}
	if _, err := parse([]byte(`{"password":"x","rrcontrol":{"control_canvas_check_secs":0.5}}`)); err == nil {
		t.Fatal("expected too-small control_canvas_check_secs to be rejected")
	}
}

func TestParseRRControlLegacyFlatKeys(t *testing.T) {
	cfg, err := parse([]byte(`{"password":"x","rrcontrol":"yes",
		"rrcontrol_logging":true,"rrcontrol_mask_passwords":true,
		"rrcontrol_name_cache":"/tmp/legacy"}`))
	if err != nil {
		t.Fatalf("parse legacy rrcontrol keys: %v", err)
	}
	if cfg.RRControl.Control != "yes" {
		t.Errorf("control = %q, want yes", cfg.RRControl.Control)
	}
	if !cfg.RRControl.Logging {
		t.Error("legacy rrcontrol_logging was not merged")
	}
	if cfg.RRControl.MaskPasswords == nil || !*cfg.RRControl.MaskPasswords {
		t.Error("legacy rrcontrol_mask_passwords was not merged")
	}
	if cfg.RRControl.NameCache != "/tmp/legacy" {
		t.Errorf("name_cache = %q, want /tmp/legacy", cfg.RRControl.NameCache)
	}
}

func TestParseRRControlMappingRejectsUnknownKey(t *testing.T) {
	if _, err := parse([]byte(`{"password":"x","rrcontrol":{"control":"no","nope":true}}`)); err == nil {
		t.Fatal("expected unknown rrcontrol key to be rejected")
	}
}

func TestWorkspaceLockModesAndLegacyOpenToAnybody(t *testing.T) {
	cases := []struct {
		name           string
		workspace      string
		wantLock       string
		wantLegacyOpen bool
	}{
		{name: "default closed", workspace: `{}`, wantLock: "closed"},
		{name: "users inferred", workspace: `{"visible_to":["marc"]}`, wantLock: "users"},
		{name: "read only", workspace: `{"lock":"anon-ro"}`, wantLock: "anon-ro"},
		{name: "read write", workspace: `{"lock":"anon-rw"}`, wantLock: "anon-rw"},
		{name: "legacy open", workspace: `{"open_to_anybody":true}`, wantLock: "users", wantLegacyOpen: true},
		{name: "legacy closed", workspace: `{"open_to_anybody":false}`, wantLock: "closed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := parse([]byte(`{"password":"x","workspaces":{"project":` + tc.workspace + `}}`))
			if err != nil {
				t.Fatalf("parse workspace lock: %v", err)
			}
			workspace := cfg.Workspaces["project"]
			if workspace.Lock != tc.wantLock || workspace.LegacyOpenToAnybody != tc.wantLegacyOpen {
				t.Fatalf("workspace policy = lock %q, legacy-open %v; want %q, %v", workspace.Lock, workspace.LegacyOpenToAnybody, tc.wantLock, tc.wantLegacyOpen)
			}
		})
	}
	if _, err := parse([]byte(`{"password":"x","workspaces":{"project":{"lock":"anon"}}}`)); err == nil {
		t.Fatal("expected unsupported workspace lock to be rejected")
	}
	if _, err := parse([]byte(`{"password":"x","workspaces":{"project":{"lock":"anon-rw","open_to_anybody":true}}}`)); err == nil {
		t.Fatal("expected mixing lock and legacy open_to_anybody to be rejected")
	}
}

func TestParseTunnelEnabled(t *testing.T) {
	cfg, err := parse([]byte(`{"password":"x","tunnel_enabled":true}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !cfg.TunnelEnabled {
		t.Error("tunnel_enabled:true should set TunnelEnabled")
	}
}

func TestParseServeLanding(t *testing.T) {
	cfg, err := parse([]byte(`{"password":"x","serve_landing":true}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !cfg.ServeLanding {
		t.Error("serve_landing:true should set ServeLanding")
	}
}

func TestParseRequiresPassword(t *testing.T) {
	if _, err := parse([]byte(`{"port":"1234"}`)); err == nil {
		t.Fatal("expected error when password is missing")
	}
}

func TestParseRejectsUnknownFields(t *testing.T) {
	if _, err := parse([]byte(`{"password":"x","bogus":1}`)); err == nil {
		t.Fatal("expected error for unknown config key")
	}
}

func TestParseRejectsMalformedJSON(t *testing.T) {
	if _, err := parse([]byte(`{not json`)); err == nil {
		t.Fatal("expected error for malformed JSON")
	}
}

func TestParseOverridesDefaults(t *testing.T) {
	cfg, err := parse([]byte(`{"password":"x","port":"3000","host":"0.0.0.0"}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if cfg.Port != "3000" || cfg.Host != "0.0.0.0" {
		t.Errorf("overrides not applied: port=%q host=%q", cfg.Port, cfg.Host)
	}
}

func TestParseLayerSpec(t *testing.T) {
	l, err := ParseLayerSpec("users,teachers:hot:foo.yaml")
	if err != nil {
		t.Fatalf("ParseLayerSpec: %v", err)
	}
	if !l.Hot || l.Source != "foo.yaml" || len(l.Keys) != 2 {
		t.Fatalf("layer = %+v", l)
	}
	if _, err := ParseLayerSpec("users:fast:foo"); err == nil {
		t.Fatal("expected invalid mode error")
	}
	if _, err := ParseLayerSpec("bogus:hot:foo"); err == nil {
		t.Fatal("expected invalid key error")
	}
}

func TestParseLayerSpecsSpaces(t *testing.T) {
	layers, err := ParseLayerSpecs([]string{"users:hot:a.yaml teachers:hot:b.yaml"})
	if err != nil {
		t.Fatalf("ParseLayerSpecs: %v", err)
	}
	if len(layers) != 2 || layers[0].Source != "a.yaml" || layers[1].Source != "b.yaml" {
		t.Fatalf("layers = %+v", layers)
	}
	layers, err = ParseLayerSpecs([]string{"users:hot:/tmp/my config.yaml"})
	if err != nil {
		t.Fatalf("ParseLayerSpecs spaces in path: %v", err)
	}
	if len(layers) != 1 || layers[0].Source != "/tmp/my config.yaml" {
		t.Fatalf("layers = %+v", layers)
	}
}

func TestLayeredConfigMergeYAML(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base.json")
	over := filepath.Join(dir, "over.yaml")
	del := filepath.Join(dir, "del.json")
	if err := os.WriteFile(base, []byte(`{
		"password":"legacy",
		"min_password_chars":0,
		"token_link_login":"keep",
		"port":"9090",
		"users":{"alice":"a","bob":"b"},
		"teachers":["alice"],
		"defaults":{"workspace_timeout_secs":300},
		"workspaces":{"main":{"path":".","timeout":60}}
	}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(over, []byte(`
port: "8080"
token_link_login: remove
users:
  bob: b2
  carol: c
teachers: "carol, bob"
defaults:
  workspace_timeout_secs: 600
workspaces:
  lab:
    path: ./lab
    lsp: [go, python]
`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(del, []byte(`{"users":{"bob":null}}`), 0600); err != nil {
		t.Fatal(err)
	}
	st, err := LoadLayers([]Layer{
		{Keys: []string{"all"}, Source: base},
		{Keys: []string{"all"}, Source: over},
		{Keys: []string{"users"}, Source: del},
	})
	if err != nil {
		t.Fatalf("LoadLayers: %v", err)
	}
	cfg := st.Current()
	if cfg.Port != "8080" {
		t.Errorf("port = %q, want 8080", cfg.Port)
	}
	if cfg.TokenLinkLogin != "remove" {
		t.Errorf("TokenLinkLogin = %q, want remove", cfg.TokenLinkLogin)
	}
	if _, ok := cfg.Users["bob"]; ok {
		t.Error("bob should be deleted")
	}
	if cfg.Users["alice"] != "a" || cfg.Users["carol"] != "c" {
		t.Errorf("users = %+v", cfg.Users)
	}
	if len(cfg.Teachers) != 2 || cfg.Teachers[0] != "carol" || cfg.Teachers[1] != "bob" {
		t.Errorf("teachers = %+v", cfg.Teachers)
	}
	if cfg.Defaults.Timeout() != 600 {
		t.Errorf("timeout = %d", cfg.Defaults.Timeout())
	}
	main := cfg.Workspaces["main"]
	if main.Timeout == nil || *main.Timeout != 60 {
		t.Errorf("main timeout = %+v", main)
	}
	lab := cfg.Workspaces["lab"]
	if lab.Path != "./lab" || len(lab.LSP) != 2 {
		t.Errorf("lab = %+v", lab)
	}
}

func TestPasswordMatches(t *testing.T) {
	if !PasswordMatches("secret", "secret") || PasswordMatches("secret", "no") {
		t.Fatal("plain password comparison failed")
	}
	sum := sha256.Sum256([]byte("secret"))
	hashed := "sha256:" + hex.EncodeToString(sum[:])
	if !PasswordMatches(hashed, "secret") || PasswordMatches(hashed, "no") {
		t.Fatal("sha256 password comparison failed")
	}
}

func TestReloadKeepsLastGoodConfig(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "hot.yaml")
	if err := os.WriteFile(src, []byte("password: x\nmin_password_chars: 0\nport: \"7000\"\nteachers: [a]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	st, err := LoadLayers([]Layer{{Keys: []string{"all"}, Hot: true, Source: src}})
	if err != nil {
		t.Fatal(err)
	}
	if st.Current().Port != "7000" {
		t.Fatalf("initial port = %q", st.Current().Port)
	}
	if err := os.WriteFile(src, []byte("password: x\nmin_password_chars: 0\nport: \"7001\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := st.Reload(); err != nil {
		t.Fatal(err)
	}
	if st.Current().Port != "7001" {
		t.Fatalf("reloaded port = %q", st.Current().Port)
	}
	if err := os.WriteFile(src, []byte("password: x\nmin_password_chars: 0\nport: [not,a,string]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := st.Reload(); err == nil {
		t.Fatal("expected invalid config error")
	}
	if st.Current().Port != "7001" {
		t.Fatalf("bad reload replaced last-good config: %q", st.Current().Port)
	}
}

func TestExplicitZeroGlobalTimeout(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "zero.yaml")
	if err := os.WriteFile(src, []byte("password: x\nmin_password_chars: 0\ndefaults:\n  workspace_timeout_secs: 0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	st, err := LoadLayers([]Layer{{Keys: []string{"all"}, Source: src}})
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Current().Defaults.Timeout(); got != 0 {
		t.Fatalf("explicit zero timeout = %d, want 0", got)
	}
}

func TestBrandingDefaultAndOverride(t *testing.T) {
	dir := t.TempDir()
	def := filepath.Join(dir, "def.yaml")
	if err := os.WriteFile(def, []byte("password: x\nmin_password_chars: 0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	st, err := LoadLayers([]Layer{{Keys: []string{"all"}, Source: def}})
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Current().Branding; got != "wede" {
		t.Fatalf("default branding = %q", got)
	}

	named := filepath.Join(dir, "named.yaml")
	if err := os.WriteFile(named, []byte("password: x\nmin_password_chars: 0\nbranding: \"Acme IDE\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	st, err = LoadLayers([]Layer{{Keys: []string{"all"}, Source: named}})
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Current().Branding; got != "Acme IDE" {
		t.Fatalf("branding = %q", got)
	}
}

func TestPasswordPolicy(t *testing.T) {
	dir := t.TempDir()
	load := func(body string) error {
		p := filepath.Join(dir, "c.yaml")
		if err := os.WriteFile(p, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadLayers([]Layer{{Keys: []string{"all"}, Source: p}})
		return err
	}

	if err := load("password: short\n"); err == nil {
		t.Error("expected short password to be rejected (default min 12)")
	}
	if err := load("users:\n  bob: short\n"); err == nil {
		t.Error("expected short user password to be rejected")
	}
	if err := load("password: 123456789012\n"); err == nil {
		t.Error("expected commonly used password to be rejected")
	}
	if err := load("password: 12345678901234\n"); err == nil {
		t.Error("expected long password sharing a common 12-char prefix to be rejected")
	}
	if err := load("password: wede-local-2026\n"); err != nil {
		t.Errorf("unexpected error for long uncommon password: %v", err)
	}
	if err := load("password: short\nmin_password_chars: 0\n"); err != nil {
		t.Errorf("min_password_chars:0 should disable the policy: %v", err)
	}
	sum := sha256.Sum256([]byte("short"))
	if err := load("users:\n  alice: sha256:" + hex.EncodeToString(sum[:]) + "\n"); err != nil {
		t.Errorf("sha256 user entry should be skipped: %v", err)
	}
}

func TestViewModeDefaultsAndValidation(t *testing.T) {
	cfg, err := parse([]byte(`{"password":"x"}`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ViewImage != "tab-viewer" {
		t.Errorf("default view_image = %q, want tab-viewer", cfg.ViewImage)
	}
	if cfg.ViewPdf != "tab-pdf-js" {
		t.Errorf("default view_pdf = %q, want tab-pdf-js", cfg.ViewPdf)
	}

	cfg, err = parse([]byte(`{"password":"x","view_image":"external","view_pdf":"tab-choose"}`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ViewImage != "external" || cfg.ViewPdf != "tab-choose" {
		t.Errorf("view modes = %q/%q, want external/tab-choose", cfg.ViewImage, cfg.ViewPdf)
	}

	if _, err := parse([]byte(`{"password":"x","view_image":"bogus"}`)); err == nil {
		t.Error("expected invalid view_image to be rejected")
	}
	if _, err := parse([]byte(`{"password":"x","view_pdf":"bogus"}`)); err == nil {
		t.Error("expected invalid view_pdf to be rejected")
	}
}

func TestWorkspaceAllowCustomDirectoryDefaultAndOptIn(t *testing.T) {
	cfg, err := parse([]byte(`{"password":"x"}`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WorkspaceAllowCustomDirectory {
		t.Error("workspace_allow_custom_directory should default to false")
	}
	cfg, err = parse([]byte(`{"password":"x","workspace_allow_custom_directory":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.WorkspaceAllowCustomDirectory {
		t.Error("workspace_allow_custom_directory:true was not parsed")
	}
}

func TestDataDir(t *testing.T) {
	t.Setenv("WEDE_DATA_DIR", "")
	cfg, err := parse([]byte(`{"password":"x"}`))
	if err != nil {
		t.Fatal(err)
	}
	cwd, _ := os.Getwd()
	if got, want := cfg.DataDir(), filepath.Join(cwd, ".wede"); got != want {
		t.Errorf("default DataDir = %q, want %q", got, want)
	}

	cfg, err = parse([]byte(`{"password":"x","dotwede":"/tmp/wede-state"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := cfg.DataDir(), "/tmp/wede-state/.wede"; got != want {
		t.Errorf("custom DataDir = %q, want %q", got, want)
	}

	cfg, err = parse([]byte(`{"password":"x","dotwede":"/tmp/wede-state/.wede"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := cfg.DataDir(), "/tmp/wede-state/.wede"; got != want {
		t.Errorf("exact .wede DataDir = %q, want %q", got, want)
	}

	t.Setenv("WEDE_DATA_DIR", "/tmp/override")
	if got := cfg.DataDir(); got != "/tmp/override" {
		t.Errorf("env override = %q, want /tmp/override", got)
	}
}
