package terminal

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestMultiplexerSessionPrefixIsStableScopedAndBounded(t *testing.T) {
	prefix := multiplexerSessionPrefix("tmux", "fs_projects", "collab_context", "/home/u/projects", "src")
	if got := multiplexerSessionPrefix("tmux", "fs_projects", "collab_context", "/home/u/projects", "src"); got != prefix {
		t.Fatalf("same scope generated different names: %q and %q", prefix, got)
	}
	if !strings.HasPrefix(prefix, "w-fs_p-text-src-") {
		t.Fatalf("prefix %q does not include expected workspace/context/directory fragments", prefix)
	}
	for _, scope := range [][4]string{
		{"tmux", "other_project", "collab_context", "src"},
		{"tmux", "fs_projects", "different_context", "src"},
		{"tmux", "fs_projects", "collab_context", "other"},
	} {
		got := multiplexerSessionPrefix(scope[0], scope[1], scope[2], "/home/u/projects", scope[3])
		if got == prefix {
			t.Fatalf("different scope %v collided with %q", scope, prefix)
		}
	}
	name := prefix + strings.Repeat("9", 20)
	if len(name) > 64 {
		t.Fatalf("session name is %d bytes, want at most 64: %q", len(name), name)
	}
}

func TestMultiplexerCommandsReattachOrCreate(t *testing.T) {
	tmux := newMultiplexerDriver("tmux").command("w-project-collab-src-hash-term-23", filepath.Clean("/tmp"))
	if got := strings.Join(tmux.Args[1:], " "); !strings.Contains(got, "new-session -A -s") {
		t.Fatalf("tmux command %q does not attach or create", tmux.Args)
	}
	screen := newMultiplexerDriver("screen").command("w-project-collab-src-hash-term-23", filepath.Clean("/tmp"))
	if got := strings.Join(screen.Args[1:], " "); !strings.Contains(got, "-d -R -S") {
		t.Fatalf("screen command %q does not reattach or create", screen.Args)
	}
}

func TestTerminalDirectoryRejectsPathsOutsideRoot(t *testing.T) {
	root := t.TempDir()
	if got := terminalDirectory(root, filepath.Join("..", "outside")); got != root {
		t.Fatalf("terminalDirectory escaped workspace: got %q, want %q", got, root)
	}
}
