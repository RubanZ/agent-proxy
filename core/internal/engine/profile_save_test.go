package engine

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
)

// Runtime assertion keeps the first RED run behavioral: the original store cannot
// perform a coordinated save, rather than a test failing to compile.
type coordinatedProfileStore interface {
	SaveProfile(uint64, Profile, *Credentials, func(string, Credentials) error, func(string) error) error
	ConfigSnapshot() (Config, uint64)
	ProfileSecretID(string) string
}

func TestProfileSaveConcurrentWritersHaveOneWinner(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0700)
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	tx := any(s).(coordinatedProfileStore)
	_, revision := tx.ConfigSnapshot()
	var mu sync.Mutex
	secrets := map[string]Credentials{}
	write := func(id string, c Credentials) error { mu.Lock(); defer mu.Unlock(); secrets[id] = c; return nil }
	remove := func(id string) error { mu.Lock(); defer mu.Unlock(); delete(secrets, id); return nil }
	errors := make(chan error, 2)
	for _, endpoint := range []string{"http://a.invalid:8080", "https://b.invalid:443"} {
		go func(endpoint string) {
			errors <- tx.SaveProfile(revision, Profile{"test", "Synthetic", endpoint}, &Credentials{Username: "synthetic"}, write, remove)
		}(endpoint)
	}
	wins := 0
	for i := 0; i < 2; i++ {
		if <-errors == nil {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("same-revision writers: %d succeeded", wins)
	}
	c, _ := tx.ConfigSnapshot()
	active := secrets[tx.ProfileSecretID("test")]
	if active.Endpoint != c.Profiles[0].Endpoint || len(secrets) != 1 {
		t.Fatal("concurrent save mixed profiles/credentials or leaked staging")
	}
}

func TestProfileSavePreservesCredentialsOnNameOnlyEdit(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0700)
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	tx := any(s).(coordinatedProfileStore)
	secrets := map[string]Credentials{}
	write := func(id string, c Credentials) error { secrets[id] = c; return nil }
	remove := func(id string) error { delete(secrets, id); return nil }
	_, revision := tx.ConfigSnapshot()
	p := Profile{"test", "Before", "socks5://proxy.invalid:1080"}
	if err = tx.SaveProfile(revision, p, &Credentials{Username: "fixture-user", Password: "fixture-only"}, write, remove); err != nil {
		t.Fatal(err)
	}
	id := tx.ProfileSecretID("test")
	_, revision = tx.ConfigSnapshot()
	p.Name = "Renamed"
	if err = tx.SaveProfile(revision, p, nil, func(string, Credentials) error { t.Fatal("name edit wrote credentials"); return nil }, remove); err != nil {
		t.Fatal(err)
	}
	if tx.ProfileSecretID("test") != id || secrets[id].Password != "fixture-only" {
		t.Fatal("name edit lost credentials")
	}
}

func TestProfileSaveTransaction(t *testing.T) {
	for _, failure := range []string{"secret", "config", "config-cleanup", "cleanup", "none"} {
		t.Run(failure, func(t *testing.T) {
			dir := t.TempDir()
			os.Chmod(dir, 0700)
			s, err := OpenStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			c := DefaultConfig()
			c.Profiles = []Profile{{"original", "Before", "socks5://old.invalid:1080"}}
			c.Agents[0].ProfileID = "original"
			if err = s.SetConfig(c); err != nil {
				t.Fatal(err)
			}
			tx, ok := any(s).(coordinatedProfileStore)
			if !ok {
				t.Fatal("store cannot save a profile and credentials as one revision-checked operation")
			}
			before, revision := tx.ConfigSnapshot()
			oldSecret := Credentials{Username: "synthetic-old", Password: "fixture-only", Endpoint: "socks5://old.invalid:1080"}
			secrets := map[string]Credentials{"original": oldSecret}
			write := func(id string, value Credentials) error {
				secrets[id] = value
				if failure == "secret" {
					return errors.New("synthetic partial write")
				}
				return nil
			}
			remove := func(id string) error {
				if failure == "cleanup" || failure == "config-cleanup" {
					return errors.New("synthetic cleanup failure")
				}
				delete(secrets, id)
				return nil
			}
			next := Profile{"original", "After", "https://new.invalid:443"}
			nextSecret := Credentials{Username: "synthetic-new", Password: "fixture-new"}
			path := s.path
			if failure == "config" || failure == "config-cleanup" {
				// Fail at the atomic rename, after both staged secret and state
				// bytes have been written, rather than only failing file creation.
				s.path = filepath.Join(dir, "blocked-state")
				if err = os.Mkdir(s.path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			err = tx.SaveProfile(revision, next, &nextSecret, write, remove)
			s.path = path
			got, gotRevision := tx.ConfigSnapshot()
			if failure == "secret" || failure == "config" || failure == "config-cleanup" {
				if err == nil {
					t.Fatal("injected write failure acknowledged")
				}
				if !reflect.DeepEqual(got, before) || gotRevision != revision {
					t.Fatal("failed save changed config or revision")
				}
				if secrets[tx.ProfileSecretID("original")] != oldSecret {
					t.Fatal("failed save changed active credentials")
				}
				if failure != "config-cleanup" && len(secrets) != 1 {
					t.Fatal("failed save did not roll back staged credentials")
				}
				// The same draft/revision can be retried after storage recovers.
				write = func(id string, value Credentials) error { secrets[id] = value; return nil }
				remove = func(id string) error { delete(secrets, id); return nil }
				err = tx.SaveProfile(revision, next, &nextSecret, write, remove)
			}
			if err != nil {
				t.Fatal(err)
			}
			reopened, err := OpenStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			rtx := any(reopened).(coordinatedProfileStore)
			loaded, savedRevision := rtx.ConfigSnapshot()
			if loaded.Profiles[0].Endpoint != "https://new.invalid:443" || savedRevision != revision+1 {
				t.Fatal("committed profile/revision did not survive reopen")
			}
			active := secrets[rtx.ProfileSecretID("original")]
			if active.Username != "synthetic-new" || active.Password != "fixture-new" || active.Endpoint != "https://new.invalid:443" {
				t.Fatal("reopened profile did not select matching credentials")
			}
			if !reflect.DeepEqual(loaded.Agents, before.Agents) {
				t.Fatal("profile save changed agent routes")
			}
		})
	}
}

func TestProfileSaveRejectsStaleRevisionAndEndpointChangeWithoutCredentials(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0700)
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	tx, ok := any(s).(coordinatedProfileStore)
	if !ok {
		t.Fatal("store has no coordinated profile operation")
	}
	_, revision := tx.ConfigSnapshot()
	writes := 0
	write := func(string, Credentials) error { writes++; return nil }
	remove := func(string) error { return nil }
	p := Profile{"test", "Synthetic", "http://old.invalid:8080"}
	if err = tx.SaveProfile(revision, p, &Credentials{}, write, remove); err != nil {
		t.Fatal(err)
	}
	writes = 0
	if err = tx.SaveProfile(revision, p, &Credentials{}, write, remove); err == nil {
		t.Fatal("stale revision accepted")
	}
	_, revision = tx.ConfigSnapshot()
	p.Endpoint = "https://new.invalid:443"
	if err = tx.SaveProfile(revision, p, nil, write, remove); err == nil {
		t.Fatal("endpoint changed while retaining previous credentials")
	}
	if writes != 0 {
		t.Fatal("rejected save wrote credentials")
	}
	// An unrelated config edit also invalidates the revision, including after ABA.
	c := s.Config()
	if err = s.SetConfig(c); err != nil {
		t.Fatal(err)
	}
	if err = tx.SaveProfile(revision, p, &Credentials{}, write, remove); err == nil {
		t.Fatal("config update did not invalidate revision")
	}
}
