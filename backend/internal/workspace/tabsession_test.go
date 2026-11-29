package workspace

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTabSessionPersistenceSkipsUnchangedLayout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tab-sessions.json")
	store := newTabSessionStore()
	if err := store.ConfigurePersistence(path, true); err != nil {
		t.Fatal(err)
	}
	first, err := store.Put("stable-workspace:collab", "user:marc", json.RawMessage(`{"tabs":[1],"active":"one"}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	if first == nil {
		t.Fatal("Put returned no state")
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put("stable-workspace:collab", "user:marc", json.RawMessage(` { "active" : "one", "tabs" : [1] } `)); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("identical layout rewrote snapshot: modtime changed from %v to %v", before.ModTime(), after.ModTime())
	}
	afterBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(written, afterBytes) {
		t.Fatal("identical layout changed snapshot bytes")
	}
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}

	reloaded := newTabSessionStore()
	if err := reloaded.ConfigurePersistence(path, true); err != nil {
		t.Fatal(err)
	}
	reloadedInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reloadedInfo.ModTime().Equal(old) {
		t.Fatalf("loading unchanged snapshot rewrote file: modtime = %v, want %v", reloadedInfo.ModTime(), old)
	}
	state := reloaded.Get("stable-workspace:collab", "user:marc")
	if state == nil || !bytes.Equal(state.Data, []byte(`{"active":"one","tabs":[1]}`)) {
		t.Fatalf("restored state = %#v, want canonical saved layout", state)
	}
}

func TestTabSessionReloadPreservesEntryOrder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tab-sessions.json")
	store := newTabSessionStore()
	if err := store.ConfigurePersistence(path, true); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"user:zeta", "user:alpha"} {
		if _, err := store.Put("stable", name, json.RawMessage(`{}`)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	reloaded := newTabSessionStore()
	if err := reloaded.ConfigurePersistence(path, true); err != nil {
		t.Fatal(err)
	}
	got := reloaded.List("stable")
	if len(got) != 2 || got[0] != "user:zeta" || got[1] != "user:alpha" {
		t.Fatalf("restored order = %v, want [user:zeta user:alpha]", got)
	}
}

func TestTabSessionKeySurvivesWorkspaceManagerRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tab-sessions.json")
	root := t.TempDir()
	firstManager := NewManager("", "")
	if err := firstManager.SetTabSessionPath(path); err != nil {
		t.Fatal(err)
	}
	if err := firstManager.SetPersistMode("tmux"); err != nil {
		t.Fatal(err)
	}
	firstWorkspace, err := firstManager.Create("project-session", root)
	if err != nil {
		t.Fatal(err)
	}
	key := firstWorkspace.tabSessionKey("collab", "src")
	if _, err := firstManager.TabSessions().Put(key, "user:marc", json.RawMessage(`{"tabs":["src/main.go"]}`)); err != nil {
		t.Fatal(err)
	}
	if err := firstManager.FlushTabSessions(); err != nil {
		t.Fatal(err)
	}

	restartedManager := NewManager("", "")
	if err := restartedManager.SetTabSessionPath(path); err != nil {
		t.Fatal(err)
	}
	if err := restartedManager.SetPersistMode("tmux"); err != nil {
		t.Fatal(err)
	}
	restartedWorkspace, err := restartedManager.Create("project-session", root)
	if err != nil {
		t.Fatal(err)
	}
	if firstWorkspace.ID == restartedWorkspace.ID {
		t.Fatal("test requires distinct runtime workspace IDs")
	}
	if firstWorkspace.tabSessionKey("collab", "src") != restartedWorkspace.tabSessionKey("collab", "src") {
		t.Fatal("stable tab-session key changed across managers")
	}
	got := restartedWorkspace.tabSession("collab", "src", "user:marc")
	if !bytes.Equal(got, []byte(`{"tabs":["src/main.go"]}`)) {
		t.Fatalf("restored layout = %s", got)
	}
}

func TestTabSessionDirtySnapshotFlushesAfterTimeout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tab-sessions.json")
	store := newTabSessionStore()
	store.dirtyTimeout = 300 * time.Millisecond
	if err := store.ConfigurePersistence(path, true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put("workspace:context", "user:marc", json.RawMessage(`{"tabs":["first"]}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("dirty snapshot was written before timeout: stat err = %v", err)
	}
	if _, err := store.Put("workspace:context", "user:marc", json.RawMessage(`{"tabs":["latest"]}`)); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("dirty snapshot was not flushed: %v", err)
	}
	var snapshot tabSessionSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		t.Fatal(err)
	}
	state := snapshot.Sessions["workspace:context"]["user:marc"]
	if state == nil || string(state.Data) != `{"tabs":["latest"]}` {
		t.Fatalf("persisted layout = %#v, want latest layout", state)
	}
}

func TestManagerSetsTabSessionDirtyTimeout(t *testing.T) {
	manager := NewManager("", "")
	if err := manager.SetPersistModeDirtySecs(20); err != nil {
		t.Fatal(err)
	}
	if got := manager.tabSessions.dirtyTimeout; got != 20*time.Second {
		t.Fatalf("dirty timeout = %v, want 20s", got)
	}
	if err := manager.SetPersistModeDirtySecs(19); err == nil {
		t.Fatal("expected dirty timeout below 20 seconds to fail")
	}
}
