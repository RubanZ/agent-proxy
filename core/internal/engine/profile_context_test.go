package engine

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

type contextProfileSaver interface {
	SaveProfileContext(context.Context, string, uint64, Profile, *Credentials, func(string, Credentials) error, func(string) error) error
}

func TestProfileSaveCancellationAndConcurrentConfig(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		t.Run(map[bool]string{false: "revision", true: "cancel"}[cancel], func(t *testing.T) {
			dir := t.TempDir()
			os.Chmod(dir, 0700)
			s, e := OpenStore(dir)
			if e != nil {
				t.Fatal(e)
			}
			tx, ok := any(s).(contextProfileSaver)
			if !ok {
				t.Fatal("profile save does not honor request context")
			}
			entered, release := make(chan struct{}), make(chan struct{})
			done := make(chan error, 1)
			removed := false
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			go func() {
				done <- tx.SaveProfileContext(ctx, "test-op", 0, Profile{"test", "Synthetic", "http://proxy.invalid:9"}, &Credentials{Username: "fixture"}, func(string, Credentials) error { close(entered); <-release; return nil }, func(string) error { removed = true; return nil })
			}()
			<-entered
			responsive := make(chan struct{})
			go func() {
				s.ConfigSnapshot()
				if !cancel {
					_ = s.SetConfig(DefaultConfig())
				}
				close(responsive)
			}()
			select {
			case <-responsive:
			case <-time.After(time.Second):
				close(release)
				<-done
				t.Fatal("protected-store wait holds Store.mu")
			}
			if cancel {
				stop()
			}
			close(release)
			e = <-done
			if e == nil || cancel && !errors.Is(e, context.Canceled) {
				t.Fatalf("late write ignored cancellation/conflict: %v", e)
			}
			if len(s.Config().Profiles) != 0 || !removed {
				t.Fatal("cancelled/conflicting write activated a profile or missed rollback")
			}
		})
	}
}
