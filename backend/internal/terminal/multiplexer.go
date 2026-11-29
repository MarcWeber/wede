package terminal

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

type Options struct {
	PersistMode string
	Workspace   string
}

type multiplexerDriver struct {
	mode string
}

var unsafeSessionName = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

func newMultiplexerDriver(mode string) *multiplexerDriver {
	if mode != "tmux" && mode != "screen" {
		return nil
	}
	return &multiplexerDriver{mode: mode}
}

func (d *multiplexerDriver) command(name, directory string) *exec.Cmd {
	var cmd *exec.Cmd
	switch d.mode {
	case "tmux":
		shell := os.Getenv("SHELL")
		if shell == "" {
			shell = "sh"
		}
		cmd = exec.Command("tmux", "new-session", "-A", "-s", name, "-c", directory, shell, "-l")
	case "screen":
		cmd = exec.Command("screen", "-d", "-R", "-S", name)
	}
	if cmd != nil {
		cmd.Dir = directory
		cmd.Env = withoutNestedMultiplexerEnv(os.Environ())
	}
	return cmd
}

func withoutNestedMultiplexerEnv(environment []string) []string {
	clean := make([]string, 0, len(environment))
	for _, entry := range environment {
		if strings.HasPrefix(entry, "TMUX=") || strings.HasPrefix(entry, "TMUX_PANE=") || strings.HasPrefix(entry, "STY=") {
			continue
		}
		clean = append(clean, entry)
	}
	return clean
}

func (d *multiplexerDriver) list(prefix string) ([]string, error) {
	if _, err := exec.LookPath(d.mode); err != nil {
		return nil, err
	}
	var cmd *exec.Cmd
	if d.mode == "tmux" {
		cmd = exec.Command("tmux", "list-sessions", "-F", "#{session_name}")
	} else {
		cmd = exec.Command("screen", "-ls")
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		text := strings.ToLower(string(out))
		if strings.Contains(text, "no server running") || strings.Contains(text, "no sockets found") || strings.Contains(text, "no sessions") {
			return nil, nil
		}
		return nil, fmt.Errorf("list %s sessions: %w: %s", d.mode, err, strings.TrimSpace(string(out)))
	}
	var names []string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if d.mode == "screen" {
			fields := strings.Fields(line)
			if len(fields) == 0 {
				continue
			}
			idAndName := strings.SplitN(fields[0], ".", 2)
			if len(idAndName) != 2 || idAndName[1] == "" {
				continue
			}
			line = idAndName[1]
		}
		if strings.HasPrefix(line, prefix) {
			names = append(names, line)
		}
	}
	return names, nil
}

func (d *multiplexerDriver) kill(name string) error {
	if d.mode == "tmux" {
		return exec.Command("tmux", "kill-session", "-t", name).Run()
	}
	return exec.Command("screen", "-S", name, "-X", "quit").Run()
}

func multiplexerSessionPrefix(mode, workspace, context, root, dir string) string {
	if strings.TrimSpace(context) == "" {
		context = workspace
	}
	fullDir := root
	if dir != "" {
		fullDir = filepath.Join(root, dir)
	}
	fullDir = filepath.Clean(fullDir)
	identity, _ := json.Marshal([]string{mode, workspace, context, fullDir})
	hash := sha256.Sum256(identity)
	wsLabel := sessionLabel(workspace, false)
	contextLabel := sessionLabel(context, true)
	dirLabel := sessionLabel(filepath.Base(fullDir), false)
	return fmt.Sprintf("w-%s-%s-%s-%s-term-", wsLabel, contextLabel, dirLabel, hex.EncodeToString(hash[:6]))
}

func sessionLabel(value string, trailing bool) string {
	value = unsafeSessionName.ReplaceAllString(value, "-")
	value = strings.Trim(value, "-_")
	if value == "" {
		return "none"
	}
	if len(value) <= 4 {
		return value
	}
	if trailing {
		return value[len(value)-4:]
	}
	return value[:4]
}

func terminalSuffix(name, prefix string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimPrefix(name, prefix))
	return n, err == nil && n > 0 && strings.HasPrefix(name, prefix)
}
