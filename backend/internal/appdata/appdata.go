// Package appdata resolves wede's owner-controlled state directory.
//
// The directory holds global runtime state (sessions, tokens, tab sessions,
// recordings, tunnel config, trust list, language/debug/task/formatter config,
// and workspace .wede host choices). It is configured once at startup from
// dotwede / WEDE_DATA_DIR; packages that only see an HTTP handler can call
// Dir and Path instead of re-deriving ~/.wede.
package appdata

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
)

var (
	mu  sync.RWMutex
	dir string
)

// SetDir configures the process-wide state directory. Empty restores the
// default (~/.wede).
func SetDir(path string) {
	path = strings.TrimSpace(path)
	if path != "" {
		if abs, err := filepath.Abs(path); err == nil {
			path = abs
		}
	}
	mu.Lock()
	dir = path
	mu.Unlock()
}

// Dir returns the configured state directory, falling back to ~/.wede.
func Dir() string {
	mu.RLock()
	path := dir
	mu.RUnlock()
	if path != "" {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".wede"
	}
	return filepath.Join(home, ".wede")
}

// Path joins elems onto the state directory.
func Path(elems ...string) string {
	return filepath.Join(append([]string{Dir()}, elems...)...)
}
