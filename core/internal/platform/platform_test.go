//go:build !windows

package platform

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDiscoveryRejectsWrapperAndRecursion(t *testing.T) {
	dir := t.TempDir()
	wrapper := filepath.Join(dir, "codex")
	os.WriteFile(wrapper, []byte("#!/bin/sh\nexec agent-proxy run codex"), 0700)
	if _, e := ResolveCLI("codex", "", dir, "/missing/self"); e == nil {
		t.Fatal("wrapper selected")
	}
	if _, e := ResolveCLI("codex", wrapper, dir, "/missing/self"); e == nil {
		t.Fatal("explicit wrapper selected")
	}
	real := filepath.Join(dir, "real")
	os.WriteFile(filepath.Join(dir, "node"), []byte("\x7fELFfixture-runtime"), 0700)
	os.WriteFile(real, []byte("#!/usr/bin/env node\nconsole.log('test')"), 0700)
	os.Remove(wrapper)
	os.Symlink(real, wrapper)
	if got, e := ResolveCLI("codex", "", dir, "/missing/self"); e != nil || got != func() string { p, _ := filepath.EvalSymlinks(real); return p }() {
		t.Fatal(got, e)
	}
	t.Setenv("AGENTPROXY_DEV_MANAGED", "1")
	if _, e := ResolveCLI("codex", real, dir, "/missing/self"); e == nil {
		t.Fatal("recursive launch allowed")
	}
}
func TestPrivateDataAndLock(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0700)
	if e := CheckPrivateDir(dir); e != nil {
		t.Fatal(e)
	}
	lock, e := Lock(filepath.Join(dir, "lock"))
	if e != nil {
		t.Fatal(e)
	}
	defer lock.Close()
	if _, e = Lock(filepath.Join(dir, "lock")); e == nil {
		t.Fatal("double lock")
	}
	linked := filepath.Join(dir, "symlink")
	os.Symlink(dir, linked)
	if CheckPrivateDir(linked) == nil {
		t.Fatal("symlink accepted")
	}
	os.Chmod(dir, 0755)
	defer os.Chmod(dir, 0700)
	if CheckPrivateDir(dir) == nil {
		t.Fatal("public directory accepted")
	}
}
func TestStrictRemainsBlocked(t *testing.T) {
	if StrictAvailable() == nil {
		t.Fatal("unconfirmed system protection")
	}
	p := GuardProfile(12345)
	if runtime.GOOS == "darwin" && (!strings.Contains(p, "deny network*") || !strings.Contains(p, "localhost:12345")) {
		t.Fatal("missing rules")
	}
}
