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
	// Logging enables verbose rrweb/control diagnostics.
	Logging bool
	// MaskPasswords hides password field values in the rrweb stream. wede
	// defaults to false so remote support can fill login forms; the library
	// default is true.
	MaskPasswords *bool
	// Compress enables permessage-deflate. Nil uses the library default (on).
	Compress *bool
	// NameCache is the append-only file that remembers prepared ids and names.
	// Empty keeps names in memory only.
	NameCache string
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
	maskPasswords := false
	if options.MaskPasswords != nil {
		maskPasswords = *options.MaskPasswords
	}
	return rrwebremoteaccess.New(
		rrwebremoteaccess.Config{
			Control:       options.ControlMode,
			MaskPasswords: &maskPasswords,
			Compress:      options.Compress,
			Logging:       options.Logging,
			NameCache:     options.NameCache,
			AuthTokenKeys: options.AuthTokenKeys,
		},
		rrwebremoteaccess.Hooks{
			Authenticate: options.Authenticate,
			IsTeacher:    options.IsTeacher,
		},
	)
}
