// Package rrwebremoteaccess is a reusable rrweb co-browsing / remote-control
// library. Mount Server.Handler() under any HTTP prefix and embed the client
// script on the pages that should be observable.
package rrwebremoteaccess

import (
	"fmt"
	"net/http"
)

// Config is the library runtime configuration. Hosts can fill it from their
// own config file (the yaml/json tags match the standalone demo).
type Config struct {
	// Control accepts off, no, ask/invite, or yes.
	//   off   - the whole feature is disabled
	//   no    - support can watch, but not control
	//   ask   - the visitor approves each watch request (alias: invite)
	//   yes   - support can watch and control immediately
	Control string `json:"control,omitempty" yaml:"control,omitempty"`
	// Record is an independent recording state: off, always, or manual.
	//   off    - recording is disabled (API requests are denied)
	//   always - the archive recorder starts when the page connects
	//   manual - only startRecording() or a support watcher starts a recording
	Record string `json:"record,omitempty" yaml:"record,omitempty"`
	// ControlAllowRecording lets a support watcher start and stop an archive
	// recording for the page they are watching. It requires Record != off and
	// is enforced on the server; the dashboard shows the buttons when enabled.
	ControlAllowRecording bool `json:"control_allow_recording,omitempty" yaml:"control_allow_recording,omitempty"`
	// MaskPasswords is a deprecated alias for ControlMaskPasswords. It never
	// affects the archive: recordings default to masking passwords so a host
	// that disables live masking for login forms cannot accidentally write
	// passwords to disk. Set RecordMaskPasswords explicitly to override.
	MaskPasswords *bool `json:"mask_passwords,omitempty" yaml:"mask_passwords,omitempty"`
	// ControlMaskPasswords hides password values in the live/watch stream.
	// Default true. Remote control of a login form needs false so the mirror
	// and the real page agree on the typed value.
	ControlMaskPasswords *bool `json:"control_mask_passwords,omitempty" yaml:"control_mask_passwords,omitempty"`
	// RecordMaskPasswords hides password values in the archive stream written
	// to disk. Default true.
	RecordMaskPasswords *bool `json:"record_mask_passwords,omitempty" yaml:"record_mask_passwords,omitempty"`
	// Compress controls permessage-deflate on the single WebSocket. Nil enables
	// compression. It is a transport setting, not a per-stream setting.
	Compress *bool `json:"compress,omitempty" yaml:"compress,omitempty"`
	// Logging enables verbose rrweb/control diagnostics on the server and in
	// the browser console. Off by default.
	Logging bool `json:"logging,omitempty" yaml:"logging,omitempty"`
	// NameCache is an optional append-only file mapping prepared ids to names
	// so a link can be handed out before the page connects. Empty keeps names
	// in memory only.
	NameCache string `json:"name_cache,omitempty" yaml:"name_cache,omitempty"`
	// RecordingsDirectory is where archive recordings (.rrweb + .json) are
	// written. Required when Record is not off.
	RecordingsDirectory string `json:"recordings_directory,omitempty" yaml:"recordings_directory,omitempty"`
	// AuthTokenKeys names the sessionStorage/localStorage keys the dashboard
	// should read to find a support-session token. When non-empty, the browser
	// sends the token as an "auth.<token>" WebSocket subprotocol. Leave empty
	// when Authenticate uses cookies, which browsers attach automatically.
	AuthTokenKeys []string `json:"auth_token_keys,omitempty" yaml:"auth_token_keys,omitempty"`
}

// Hooks supplies host authentication. They are only required when Control is
// not off: support routes and the support WebSocket role must be authorized.
type Hooks struct {
	// Authenticate wraps support HTTP routes and the support WebSocket role.
	// Client sockets remain open so external pages can embed the client script.
	Authenticate func(next http.Handler) http.Handler
	// IsTeacher authorizes support connections after Authenticate has run.
	// Non-teachers cannot open the dashboard or connect as support.
	IsTeacher func(r *http.Request) bool
	// ClientIP optionally resolves the visitor address (for example behind a
	// trusted tunnel/proxy). Nil uses the WebSocket request's RemoteAddr.
	ClientIP func(r *http.Request) string
}

func normalizeControlMode(mode string) (string, error) {
	if mode == "" {
		mode = "off"
	}
	switch mode {
	case "ask", "invite":
		return "invite", nil
	case "off", "no", "yes":
		return mode, nil
	default:
		return "", fmt.Errorf("control must be one of: off, no, ask, invite, yes")
	}
}

func normalizeRecordMode(mode string) (string, error) {
	if mode == "" {
		mode = "off"
	}
	switch mode {
	case "off", "always", "manual":
		return mode, nil
	case "on", "yes", "true":
		return "always", nil
	case "no", "false":
		return "off", nil
	default:
		return "", fmt.Errorf("record must be one of: off, always, manual")
	}
}

func maskValue(value *bool, fallback bool) bool {
	if value != nil {
		return *value
	}
	return fallback
}

func normalizeMaskPasswords(value *bool) *bool {
	enabled := maskValue(value, true)
	return &enabled
}
