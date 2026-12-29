package main

import (
	"agentproxy.dev/core/internal/engine"
	"agentproxy.dev/core/internal/platform"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type st struct {
	mu           sync.Mutex
	items        map[string]engine.Credentials
	r, w, d      time.Duration
	writes, dels int
	failDelete   bool
}

func (f *st) ReadSecret(id string) (engine.Credentials, error) {
	f.mu.Lock()
	x := f.r
	f.mu.Unlock()
	time.Sleep(x)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.items[id], nil
}
func (f *st) WriteSecret(id string, c engine.Credentials) error {
	f.mu.Lock()
	x := f.w
	f.writes++
	f.mu.Unlock()
	time.Sleep(x)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.items[id] = c
	return nil
}
func (f *st) DeleteSecret(id string) error {
	f.mu.Lock()
	x := f.d
	f.dels++
	f.mu.Unlock()
	time.Sleep(x)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failDelete {
		return errors.New("synthetic delete failure")
	}
	delete(f.items, id)
	return nil
}
func (f *st) set(r, w, d time.Duration) { f.mu.Lock(); f.r, f.w, f.d = r, w, d; f.mu.Unlock() }
func (f *st) stat() (int, int)          { f.mu.Lock(); defer f.mu.Unlock(); return f.writes, len(f.items) }
func mk(t *testing.T, wrap func(http.Handler) http.Handler) (string, *Service, *st) {
	root, err := os.MkdirTemp("", "ap-q-")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "data")
	if e := platform.CheckPrivateDir(dir); e != nil {
		t.Fatal(e)
	}
	s0, e := engine.OpenStore(dir)
	if e != nil {
		t.Fatal(e)
	}
	f := &st{items: map[string]engine.Credentials{}}
	s := &Service{store: s0, leases: map[string]*Lease{}, stop: make(chan struct{}, 1), secretStore: f}
	l, e := platform.ListenIPC(dir)
	if e != nil {
		t.Fatal(e)
	}
	var h http.Handler = http.HandlerFunc(s.handle)
	if wrap != nil {
		h = wrap(h)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close(); platform.CleanupIPC(dir); os.RemoveAll(root) })
	return dir, s, f
}
func bd(id string, rev int, ep, user string) string {
	return fmt.Sprintf(`{"operationVersion":2,"operationID":%q,"expectedRevision":%d,"profile":{"id":"test","name":"S","endpoint":%q},"credentials":{"username":%q,"password":"fx"}}`, id, rev, ep, user)
}
func TestQDroppedBeforeProcessing(t *testing.T) {
	t.Parallel()
	dir, s, _ := mk(t, func(n http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "POST" {
				c, _, _ := w.(http.Hijacker).Hijack()
				c.Close()
				return
			}
			n.ServeHTTP(w, r)
		})
	})
	e := saveProfileCommand(dir, strings.NewReader(bd("drop", 0, "http://a.invalid:1", "ua")))
	t.Logf("profile-save err=%v profiles=%d", e, len(s.store.Config().Profiles))
	if e == nil {
		t.Fatal("CLI exit 0 although nothing was saved")
	}
}
func TestQOversizeHasMarker(t *testing.T) {
	t.Parallel()
	dir, _, _ := mk(t, nil)
	e := saveProfileCommand(dir, strings.NewReader(strings.Replace(bd("big", 0, "http://a.invalid:1", "ua"), `"S"`, `"`+strings.Repeat("x", 17000)+`"`, 1)))
	t.Logf("err=%v", e)
	if e == nil || !strings.Contains(e.Error(), "PROFILE_SAVE_NOT_SENT:") {
		t.Fatal("no definite marker: UI treats it as unknown")
	}
}
func TestQDeleteAfterConfigRemoval(t *testing.T) {
	t.Parallel()
	dir, s, f := mk(t, nil)
	if e := saveProfileCommand(dir, strings.NewReader(bd("a", 0, "http://a.invalid:1", "ua"))); e != nil {
		t.Fatal(e)
	}
	c := s.store.Config()
	c.Profiles = nil
	if e := s.store.SetConfig(c); e != nil {
		t.Fatal(e)
	}
	e := secretCommand(dir, []string{"delete", "test"}, nil)
	_, n := f.stat()
	t.Logf("secret delete err=%v items left=%d", e, n)
	if n != 0 {
		t.Fatal("acknowledged delete left the secret in storage")
	}
}

func TestProfileMutationOutputRequiresCommit(t *testing.T) {
	for _, state := range []string{"unknown", "pending", "cancelled", "failed"} {
		t.Run(state, func(t *testing.T) {
			e := outputCommittedProfile(map[string]any{"operationState": state})
			marker := "PROFILE_RESULT_UNKNOWN"
			if state == "cancelled" || state == "failed" {
				marker = "PROFILE_SAVE_REJECTED"
			}
			if e == nil || !strings.Contains(e.Error(), marker) {
				t.Fatalf("state %s must fail with %s: %v", state, marker, e)
			}
		})
	}
}
func TestProfileLocalRejectionDoesNotPost(t *testing.T) {
	var posts atomic.Int32
	dir, _, _ := mk(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "POST" {
				posts.Add(1)
			}
			next.ServeHTTP(w, r)
		})
	})
	for _, body := range []string{"{", `{"operationVersion":1}`, bd("bad/id", 0, "http://test.invalid:9", "synthetic"), bd("size", 0, "http://test.invalid:9", "synthetic") + strings.Repeat(" ", 16<<10)} {
		e := saveProfileCommand(dir, strings.NewReader(body))
		if e == nil || !strings.Contains(e.Error(), "PROFILE_SAVE_NOT_SENT:") {
			t.Fatalf("local rejection must be definite: %v", e)
		}
	}
	if posts.Load() != 0 {
		t.Fatal("local rejection sent a mutation")
	}
}
func TestOrphanDeleteTargetsOneItemAndReportsFailure(t *testing.T) {
	dir, s, f := mk(t, nil)
	if e := saveProfileCommand(dir, strings.NewReader(bd("seed", 0, "http://a.invalid:1", "ua"))); e != nil {
		t.Fatal(e)
	}
	ref := s.store.ProfileSecretID("test")
	f.mu.Lock()
	f.items["unrelated"] = engine.Credentials{Username: "other-synthetic"}
	f.failDelete = true
	f.mu.Unlock()
	c := s.store.Config()
	c.Profiles = nil
	if e := s.store.SetConfig(c); e != nil {
		t.Fatal(e)
	}
	if e := secretCommand(dir, []string{"delete", "test"}, nil); e == nil {
		t.Fatal("delete failure reported success")
	}
	f.mu.Lock()
	f.failDelete = false
	_, exists := f.items[ref]
	f.mu.Unlock()
	if !exists {
		t.Fatal("failure unexpectedly deleted item")
	}
	if e := secretCommand(dir, []string{"delete", "test"}, nil); e != nil {
		t.Fatal(e)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.items[ref]; ok {
		t.Fatal("target remains")
	}
	if _, ok := f.items["unrelated"]; !ok {
		t.Fatal("unrelated secret deleted")
	}
}
