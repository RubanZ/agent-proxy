package main

import (
	"agentproxy.dev/core/internal/engine"
	"agentproxy.dev/core/internal/platform"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type slowSecrets struct {
	mu                    sync.Mutex
	items                 map[string]engine.Credentials
	readDelay, writeDelay time.Duration
	writes                int
	writeEntered          chan struct{}
}

func (f *slowSecrets) ReadSecret(id string) (engine.Credentials, error) {
	time.Sleep(f.readDelay)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.items[id], nil
}
func (f *slowSecrets) WriteSecret(id string, c engine.Credentials) error {
	if f.writeEntered != nil {
		select {
		case f.writeEntered <- struct{}{}:
		default:
		}
	}
	time.Sleep(f.writeDelay)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.items[id] = c
	f.writes++
	return nil
}
func (f *slowSecrets) DeleteSecret(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.items, id)
	return nil
}
func rig(t *testing.T) (string, *Service, *slowSecrets) {
	return rigWithHandler(t, nil)
}
func rigWithHandler(t *testing.T, decorate func(http.Handler) http.Handler) (string, *Service, *slowSecrets) {
	root, _ := os.MkdirTemp("", "ap-r-")
	t.Cleanup(func() { os.RemoveAll(root) })
	dir := filepath.Join(root, "data")
	if e := platform.CheckPrivateDir(dir); e != nil {
		t.Fatal(e)
	}
	st, e := engine.OpenStore(dir)
	if e != nil {
		t.Fatal(e)
	}
	f := &slowSecrets{items: map[string]engine.Credentials{}}
	s := &Service{store: st, leases: map[string]*Lease{}, stop: make(chan struct{}, 1), secretStore: f}
	l, e := platform.ListenIPC(dir)
	if e != nil {
		t.Fatal(e)
	}
	var handler http.Handler = http.HandlerFunc(s.handle)
	if decorate != nil {
		handler = decorate(handler)
	}
	srv := &http.Server{Handler: handler}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close(); platform.CleanupIPC(dir) })
	return dir, s, f
}

func TestR6LostResponseRecoversWithoutAnotherWrite(t *testing.T) {
	dir, s, f := rigWithHandler(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "POST" && r.URL.Path == "/profile-save" {
				rec := httptest.NewRecorder()
				next.ServeHTTP(rec, r)
				conn, _, e := w.(http.Hijacker).Hijack()
				if e != nil {
					t.Error(e)
					return
				}
				conn.Close()
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	requestBody := fmt.Sprintf(`{"operationVersion":%d,"operationID":"lost-ack","expectedRevision":0,"profile":{"id":"test","name":"Synthetic","endpoint":"http://proxy.invalid:9"},"credentials":{"username":"fixture","password":"fixture-only"}}`, profileSaveVersion)
	if e := saveProfileCommand(dir, strings.NewReader(requestBody)); e != nil {
		t.Fatalf("lost acknowledgement reported failure: %v", e)
	}
	c, rev := s.store.ConfigSnapshot()
	if len(c.Profiles) != 1 || rev != 1 {
		t.Fatal("lost response did not restore committed state")
	}
	f.mu.Lock()
	writes := f.writes
	f.mu.Unlock()
	if writes != 1 {
		t.Fatalf("recovery performed %d writes", writes)
	}
}

func TestR6DisconnectBeforeCommitRollsBack(t *testing.T) {
	dir, s, f := rig(t)
	f.writeDelay = 300 * time.Millisecond
	f.writeEntered = make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	requestBody := fmt.Sprintf(`{"operationVersion":%d,"operationID":"cancel-before-commit","expectedRevision":0,"profile":{"id":"test","name":"Synthetic","endpoint":"http://proxy.invalid:9"},"credentials":{"username":"fixture"}}`, profileSaveVersion)
	done := make(chan error, 1)
	go func() {
		done <- requestContext(ctx, dir, "POST", "/profile-save", bytes.NewBufferString(requestBody), nil, true)
	}()
	select {
	case <-f.writeEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("write did not enter the synthetic store")
	}
	cancel()
	e := <-done
	if _, ok := e.(uncertainProfileResult); !ok {
		t.Fatalf("lost POST confirmation is not uncertain: %v", e)
	}
	deadline := time.Now().Add(time.Second)
	for {
		f.mu.Lock()
		done := f.writes == 1 && len(f.items) == 0
		f.mu.Unlock()
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("cancelled stage did not roll back")
		}
		time.Sleep(10 * time.Millisecond)
	}
	c, rev := s.store.ConfigSnapshot()
	if rev != 0 || len(c.Profiles) != 0 {
		t.Fatal("cancelled request committed later")
	}
	var result struct {
		State string `json:"operationState"`
	}
	raw, e := lookupProfileResult(dir, "cancel-before-commit")
	if e != nil {
		t.Fatal(e)
	}
	encoded, _ := json.Marshal(raw)
	json.Unmarshal(encoded, &result)
	if result.State != "cancelled" {
		t.Fatalf("cancelled receipt: %s", result.State)
	}
}

func TestR6CancellationAfterCommitKeepsConfirmedOutcome(t *testing.T) {
	committed := make(chan struct{})
	dir, s, f := rigWithHandler(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "POST" && r.URL.Path == "/profile-save" {
				rec := httptest.NewRecorder()
				next.ServeHTTP(rec, r)
				close(committed)
				<-r.Context().Done()
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	requestBody := fmt.Sprintf(`{"operationVersion":%d,"operationID":"cancel-after-commit","expectedRevision":0,"profile":{"id":"test","name":"Synthetic","endpoint":"http://proxy.invalid:9"},"credentials":{"username":"fixture"}}`, profileSaveVersion)
	go func() {
		done <- requestContext(ctx, dir, "POST", "/profile-save", bytes.NewBufferString(requestBody), nil, true)
	}()
	<-committed
	cancel()
	if _, ok := (<-done).(uncertainProfileResult); !ok {
		t.Fatal("cancelled confirmation was reported as definite failure")
	}
	receipt, _, rev := s.store.ProfileResult("cancel-after-commit")
	f.mu.Lock()
	writes := f.writes
	f.mu.Unlock()
	if receipt.State != "committed" || rev != 1 || writes != 1 {
		t.Fatal("post-commit cancellation lost the commit or repeated a write")
	}
}

const body = `{"operationVersion":2,"expectedRevision":0,"profile":{"id":"test","name":"S","endpoint":"http://p.invalid:8080"},"credentials":{"username":"u","password":"fixture"}}`

func TestR6SaveReportedFailedButCommitted(t *testing.T) {
	dir, s, f := rig(t)
	f.writeDelay = 12 * time.Second
	t0 := time.Now()
	e := saveProfileCommand(dir, strings.NewReader(body))
	t.Logf("client after %v: err=%v", time.Since(t0).Round(100*time.Millisecond), e)
	time.Sleep(3 * time.Second)
	c, rev := s.store.ConfigSnapshot()
	t.Logf("store afterwards: profiles=%d revision=%d", len(c.Profiles), rev)

	if e != nil || len(c.Profiles) != 1 || rev != 1 {
		t.Fatal("save reported as failed but was committed")
	}
}
func TestR6KeychainPromptBlocksCore(t *testing.T) {
	dir, _, f := rig(t)
	if e := saveProfileCommand(dir, strings.NewReader(body)); e != nil {
		t.Fatal(e)
	}
	f.readDelay = 15 * time.Second
	got := make(chan error, 1)
	go func() { got <- secretCommand(dir, []string{"get", "test"}, nil) }()
	time.Sleep(300 * time.Millisecond)
	t0 := time.Now()
	st := request(dir, "GET", "/status", nil, nil)
	t.Logf("concurrent status after %v: %v", time.Since(t0).Round(100*time.Millisecond), st)
	ge := <-got
	t.Logf("secret get (15s dialog): %v", ge)
	if st != nil || ge != nil {
		t.Fatal("dialog longer than 10s breaks secret get and blocks status")
	}
}
