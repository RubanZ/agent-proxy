package engine

import (
	"context"
	"os"
	"sync"
	"testing"
)

func TestProfileReadRevalidatesRetiredReference(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0700)
	s, e := OpenStore(dir)
	if e != nil {
		t.Fatal(e)
	}
	secrets := map[string]Credentials{}
	var mu sync.Mutex
	write := func(id string, c Credentials) error { mu.Lock(); defer mu.Unlock(); secrets[id] = c; return nil }
	remove := func(id string) error { mu.Lock(); defer mu.Unlock(); delete(secrets, id); return nil }
	p := Profile{"test", "Synthetic", "http://old.invalid:9"}
	if e = s.SaveProfile(0, p, &Credentials{Username: "old"}, write, remove); e != nil {
		t.Fatal(e)
	}
	oldRef := s.ProfileSecretID("test")
	entered, release := make(chan struct{}), make(chan struct{})
	done := make(chan Credentials, 1)
	go func() {
		c, e := s.ProfileCredentials("test", func(id string) (Credentials, error) {
			if id == oldRef {
				close(entered)
				<-release
			}
			mu.Lock()
			defer mu.Unlock()
			return secrets[id], nil
		})
		if e != nil {
			t.Error(e)
		}
		done <- c
	}()
	<-entered
	p.Endpoint = "https://new.invalid:443"
	if e = s.SaveProfile(1, p, &Credentials{Username: "new"}, write, remove); e != nil {
		t.Fatal(e)
	}
	close(release)
	c := <-done
	if c.Username != "new" || c.Endpoint != p.Endpoint {
		t.Fatal("read used a retired reference")
	}
}
func TestProfileReceiptSurvivesReopen(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0700)
	s, e := OpenStore(dir)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.SaveProfileContext(context.Background(), "persisted-op", 0, Profile{"test", "Synthetic", "http://proxy.invalid:9"}, nil, func(string, Credentials) error { return nil }, func(string) error { return nil }); e != nil {
		t.Fatal(e)
	}
	reopened, e := OpenStore(dir)
	if e != nil {
		t.Fatal(e)
	}
	receipt, config, rev := reopened.ProfileResult("persisted-op")
	if receipt.State != "committed" || receipt.Revision != 1 || rev != 1 || len(config.Profiles) != 1 {
		t.Fatal("committed outcome was lost on reopen")
	}
}
