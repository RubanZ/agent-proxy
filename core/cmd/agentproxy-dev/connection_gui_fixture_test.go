package main

import (
	"agentproxy.dev/core/internal/engine"
	"agentproxy.dev/core/internal/platform"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type memoryOnlyLinkSecrets struct {
	mu    sync.Mutex
	items map[string]engine.Credentials
}

func (s *memoryOnlyLinkSecrets) ReadSecret(id string) (engine.Credentials, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.items[id], nil
}
func (s *memoryOnlyLinkSecrets) WriteSecret(id string, c engine.Credentials) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items[id] = c
	return nil
}
func (s *memoryOnlyLinkSecrets) DeleteSecret(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.items, id)
	return nil
}

// Test-binary-only IPC service for actual GUI smoke. No production switch or
// plaintext secret backend exists. The caller must supply its new smoke dir.
func TestConnectionGUIFixture(t *testing.T) {
	dir := os.Getenv("AGENTPROXY_LINK_GUI_FIXTURE")
	if dir == "" {
		t.Skip("explicit private GUI fixture directory required")
	}
	if !filepath.IsAbs(dir) || !strings.Contains(filepath.Base(dir), "ap-link-smoke-") {
		t.Fatal("unsafe fixture directory")
	}
	if e := os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	if e := platform.CheckPrivateDir(dir); e != nil {
		t.Fatal(e)
	}
	store, e := engine.OpenStore(dir)
	if e != nil {
		t.Fatal(e)
	}
	s := &Service{store: store, leases: map[string]*Lease{}, stop: make(chan struct{}, 1), secretStore: &memoryOnlyLinkSecrets{items: map[string]engine.Credentials{}}}
	l, e := platform.ListenIPC(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer platform.CleanupIPC(dir)
	server := &http.Server{Handler: http.HandlerFunc(s.handle), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		select {
		case <-s.stop:
		case <-time.After(300 * time.Second):
		}
		server.Close()
	}()
	if e = server.Serve(l); e != nil && e != http.ErrServerClosed {
		t.Fatal(e)
	}
	for _, lease := range s.leases {
		lease.broker.Close()
	}
}
