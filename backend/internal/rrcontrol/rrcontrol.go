// Package rrcontrol adapts the reusable rrweb remote-access library to wede's
// configuration and authentication model.
package rrcontrol

import (
	"net/http"

	rrwebremoteaccess "go-rrweb-remote-access"
)

// Options configures the rrcontrol handler for wede.
type Options struct {
	// ControlMode accepts off, ask, no, or yes.
	ControlMode string
	// Record is off, always, or manual.
	Record string
	// ControlCanvasRecording is always, never, opt-in, or opt-out. Opt-in/opt-out
	// expose a viewer toggle for PDFs and other canvas content.
	ControlCanvasRecording string
	// ControlCanvasTiling is the live canvas tile size in CSS pixels (0 = whole canvas).
	ControlCanvasTiling *int
	// ControlCanvasQuality is the live canvas resolution divisor (1..8).
	ControlCanvasQuality int
	// ControlCanvasWebPQuality is the live canvas WebP quality (0.1..1.0).
	ControlCanvasWebPQuality float64
	// ControlCanvasCheckSecs is how often static canvases are rechecked (1..30).
	ControlCanvasCheckSecs int
	// ControlAllowRecording lets a support watcher start/stop recording.
	ControlAllowRecording bool
	// Logging enables verbose rrweb/control diagnostics.
	Logging bool
	// MaskPasswords is a deprecated alias for the live stream only. The
	// archive always defaults to masking; set RecordMaskPasswords to override.
	MaskPasswords *bool
	// ControlMaskPasswords hides password values in the live stream. wede
	// defaults to false so remote support can fill login forms.
	ControlMaskPasswords *bool
	// RecordMaskPasswords hides password values in the on-disk archive. wede
	// defaults to true.
	RecordMaskPasswords *bool
	// Compress enables permessage-deflate. Nil uses the library default (on).
	Compress *bool
	// NameCache is the append-only file that remembers prepared ids and names.
	// Empty keeps names in memory only.
	NameCache string
	// RecordingsDirectory stores archive recordings. Empty disables recording.
	RecordingsDirectory string
	// AuthTokenKeys are the storage keys that hold the wede session token. The
	// dashboard sends it as the "auth.<token>" WebSocket subprotocol, which
	// auth.Middleware validates for support connections.
	AuthTokenKeys []string
	// Authenticate wraps only support WebSocket connections.
	Authenticate func(next http.Handler) http.Handler
	// IsTeacher authorizes support connections after Authenticate has run.
	IsTeacher func(r *http.Request) bool
}

// New constructs the library server with wede's defaults applied.
func New(options Options) (*rrwebremoteaccess.Server, error) {
	controlMask := false
	if options.ControlMaskPasswords != nil {
		controlMask = *options.ControlMaskPasswords
	} else if options.MaskPasswords != nil {
		controlMask = *options.MaskPasswords
	}
	recordMask := true
	if options.RecordMaskPasswords != nil {
		recordMask = *options.RecordMaskPasswords
	}
	return rrwebremoteaccess.New(
		rrwebremoteaccess.Config{
			Control:                  options.ControlMode,
			Record:                   options.Record,
			ControlCanvasRecording:   options.ControlCanvasRecording,
			ControlCanvasTiling:      options.ControlCanvasTiling,
			ControlCanvasQuality:     options.ControlCanvasQuality,
			ControlCanvasWebPQuality: options.ControlCanvasWebPQuality,
			ControlCanvasCheckSecs:   options.ControlCanvasCheckSecs,
			ControlAllowRecording:    options.ControlAllowRecording,
			MaskPasswords:            options.MaskPasswords,
			ControlMaskPasswords:     &controlMask,
			RecordMaskPasswords:      &recordMask,
			Compress:                 options.Compress,
			Logging:                  options.Logging,
			NameCache:                options.NameCache,
			RecordingsDirectory:      options.RecordingsDirectory,
			AuthTokenKeys:            options.AuthTokenKeys,
		},
		rrwebremoteaccess.Hooks{
			Authenticate: options.Authenticate,
			IsTeacher:    options.IsTeacher,
		},
	)
}
