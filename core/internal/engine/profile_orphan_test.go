package engine

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestOrphanDeleteReservesOnlyItsProfileWithoutBlockingStatus(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0700)
	s, e := OpenStore(dir)
	if e != nil {
		t.Fatal(e)
	}
	p := Profile{ID: "orphan", Name: "Synthetic", Endpoint: "http://proxy.invalid:9"}
	c := s.Config()
	c.Profiles = []Profile{p}
	if e = s.SetConfig(c); e != nil {
		t.Fatal(e)
	}
	c.Profiles = nil
	if e = s.SetConfig(c); e != nil {
		t.Fatal(e)
	}
	entered, release, done := make(chan string, 1), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- s.DeleteOrphanSecretContext(context.Background(), "delete-op", p.ID, func(id string) error { entered <- id; <-release; return nil })
	}()
	select {
	case id := <-entered:
		if id != p.ID {
			t.Fatal("legacy item target changed")
		}
	case <-time.After(time.Second):
		t.Fatal("delete never reached storage")
	}
	defer close(release)
	snapshotDone := make(chan struct{})
	go func() { s.ConfigSnapshot(); close(snapshotDone) }()
	select {
	case <-snapshotDone:
	case <-time.After(time.Second):
		t.Fatal("status blocked by OS storage")
	}
	c.Profiles = []Profile{p}
	if e = s.SetConfig(c); e == nil {
		t.Fatal("config set reattached an item being deleted")
	}
	c.Profiles = []Profile{{ID: "unrelated", Name: "Other", Endpoint: "http://other.invalid:9"}}
	if e = s.SetConfig(c); e != nil {
		t.Fatal("unrelated change blocked", e)
	}
	// Let cleanup finish, then verify its receipt and the unrelated config survive.
	release <- struct{}{}
	if e = <-done; e != nil {
		t.Fatal(e)
	}
	r, config, _ := s.ProfileResult("delete-op")
	if r.State != "committed" || len(config.Profiles) != 1 || config.Profiles[0].ID != "unrelated" {
		t.Fatal("cleanup lost receipt or concurrent unrelated config")
	}
}
