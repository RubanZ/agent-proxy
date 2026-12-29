package platform

import (
	"os"
	"path/filepath"
	"testing"
)

func TestManagedConnectionEngineAdditionAndTampering(t *testing.T) {
	source := os.Getenv("AGENTPROXY_ENGINE_PATH")
	if source == "" {
		t.Skip("pinned local engine source required")
	}
	root := t.TempDir()
	os.Chmod(root, 0700)
	if s := ConnectionEngineState(root); s.State != "missing" {
		t.Fatal("new user directory is not missing")
	}
	bad := filepath.Join(t.TempDir(), "untrusted")
	os.WriteFile(bad, []byte("not executable"), 0600)
	if _, e := AddConnectionEngine(root, bad); e == nil {
		t.Fatal("untrusted source added")
	}
	if _, e := AddConnectionEngine(root, source); e != nil {
		t.Fatal(e)
	}
	path, e := ManagedConnectionEngine(root)
	if e != nil {
		t.Fatal(e)
	}
	if ConnectionEngineState(root).State != "ready" {
		t.Fatal("added engine not ready")
	}
	// Re-resolving after a GUI/service client restart uses only the owned path.
	t.Setenv("AGENTPROXY_ENGINE_PATH", "")
	if loaded, e := ManagedConnectionEngine(root); e != nil || loaded != path {
		t.Fatal("restart needs a path environment variable")
	}
	os.Chmod(path, 0700)
	os.WriteFile(path, []byte("tampered"), 0500)
	os.Chmod(path, 0500)
	if ConnectionEngineState(root).State != "invalid" {
		t.Fatal("tamper not visible")
	}
	if _, e := ManagedConnectionEngine(root); e == nil {
		t.Fatal("tampered engine resolved")
	}
	if _, e := AddConnectionEngine(root, source); e != nil {
		t.Fatal(e)
	}
	if ConnectionEngineState(root).State != "ready" {
		t.Fatal("verified replacement failed")
	}
}
func TestManagedConnectionEngineRejectsUnsafeDirectories(t *testing.T) {
	if os.PathSeparator == '\\' {
		t.Skip("Unix mode/symlink probe")
	}
	root := t.TempDir()
	os.Chmod(root, 0700)
	elsewhere := t.TempDir()
	os.Chmod(elsewhere, 0700)
	if e := os.Symlink(elsewhere, filepath.Join(root, "engines")); e != nil {
		t.Fatal(e)
	}
	if s := ConnectionEngineState(root); s.State != "invalid" {
		t.Fatal("symlink directory accepted")
	}
	source := filepath.Join(root, "source")
	os.WriteFile(source, []byte("untrusted"), 0600)
	if _, e := AddConnectionEngine(root, source); e == nil {
		t.Fatal("write followed symlink")
	}
	entries, _ := os.ReadDir(elsewhere)
	if len(entries) != 0 {
		t.Fatal("unsafe target changed")
	}
}
