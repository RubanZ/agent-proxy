package main

import (
	"agentproxy.dev/core/internal/platform"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestEngineUpdatesRefuseOldServiceWithoutMutation(t *testing.T) {
	root, e := os.MkdirTemp("", "ap-e-")
	if e != nil {
		t.Fatal(e)
	}
	defer os.RemoveAll(root)
	dir := filepath.Join(root, "data")
	if e = platform.CheckPrivateDir(dir); e != nil {
		t.Fatal(e)
	}
	l, e := platform.ListenIPC(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer platform.CleanupIPC(dir)
	var writes atomic.Int32
	s := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			writes.Add(1)
		}
		writeJSON(w, map[string]any{"protocolVersion": 2})
	})}
	go s.Serve(l)
	defer s.Close()
	e = mainCommand([]string{"--data-dir", dir, "engine", "updates"})
	if e == nil || !strings.Contains(e.Error(), "перезапустите AgentProxy вручную") || writes.Load() != 0 {
		t.Fatal("old service was modified or not explained", e)
	}
}
