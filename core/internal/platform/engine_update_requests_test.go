package platform

import (
	"archive/tar"
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentproxy.dev/core/internal/engine"
)

// Opening the proxy page, refreshing and reading status must only ask for the
// release list. The archive is requested by the explicit install action alone.
func TestEngineCheckRefreshAndStatusNeverDownloadArchive(t *testing.T) {
	v := engine.ConnectionEngineVersion
	payload := fixtureArchive(t, v, "", tar.TypeReg, []byte("synthetic-not-an-engine"))
	release, asset := fixtureRelease(v, payload)
	list, e := json.Marshal([]engineRelease{release})
	if e != nil {
		t.Fatal(e)
	}
	var lists, archives, other atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Host == "api.github.com" && r.URL.Path == "/repos/SagerNet/sing-box/releases":
			lists.Add(1)
			w.Write(list)
		case r.Host == "github.com" && "https://github.com"+r.URL.Path == asset.URL:
			archives.Add(1)
			w.Write(payload)
		default:
			other.Add(1)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	// engineHTTPClient clones the default transport, so every release request
	// of this test lands on the local counter instead of the network.
	previous := http.DefaultTransport
	http.DefaultTransport = &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) { return nil, os.ErrPermission },
		DialTLSContext: func(context.Context, string, string) (net.Conn, error) {
			return tls.Dial("tcp", server.Listener.Addr().String(), &tls.Config{InsecureSkipVerify: true})
		},
	}
	defer func() { http.DefaultTransport = previous }()

	// t.TempDir inherits its parent's ACL on Windows, where Chmod cannot make it
	// private. Let the product create the data directory, as it does for users.
	dir := filepath.Join(t.TempDir(), "data")
	if e := CheckPrivateDir(dir); e != nil {
		t.Fatal(e)
	}
	settle := func() ConnectionEngineStatus {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if s := ConnectionEngineState(dir); s.UpdateState != "checking" && s.UpdateState != "installing" {
				return s
			}
		}
		t.Fatal("update did not settle")
		return ConnectionEngineStatus{}
	}
	untouched := func(step string, wantLists int32) {
		t.Helper()
		if lists.Load() != wantLists || archives.Load() != 0 || other.Load() != 0 {
			t.Fatalf("%s: release lists=%d archives=%d other=%d", step, lists.Load(), archives.Load(), other.Load())
		}
		if found, _ := filepath.Glob(filepath.Join(dir, "engines", "*", "*")); len(found) != 0 {
			t.Fatalf("%s: engine files appeared without install: %v", step, found)
		}
		if _, e := ManagedConnectionEngine(dir); e == nil {
			t.Fatalf("%s: engine became available without install", step)
		}
	}

	for i := 0; i < 3; i++ {
		ConnectionEngineState(dir)
	}
	untouched("status before any check", 0)

	StartConnectionEngineUpdate(dir, "check", "")
	status := settle()
	untouched("automatic check", 1)
	if status.State != "missing" || status.AvailableVersion != v || !status.CanInstall || status.InstalledVersion != "" {
		t.Fatalf("check must only offer the release: %+v", status)
	}

	StartConnectionEngineUpdate(dir, "check", "")
	settle()
	untouched("cached check", 1)

	StartConnectionEngineUpdate(dir, "refresh", "")
	settle()
	untouched("manual refresh", 2)

	for _, action := range []string{"", "status", "open", "update"} {
		StartConnectionEngineUpdate(dir, action, v)
		settle()
	}
	for i := 0; i < 3; i++ {
		ConnectionEngineState(dir)
	}
	untouched("unknown actions and status polling", 2)

	if rejected := StartConnectionEngineUpdate(dir, "install", "1.14.99"); rejected.UpdateState != "error" {
		t.Fatalf("install of an unchecked version accepted: %+v", rejected)
	}
	settle()
	untouched("install of another version", 2)

	// Only now is the archive requested, exactly once. The synthetic payload
	// fails verification, so nothing is installed.
	StartConnectionEngineUpdate(dir, "install", v)
	status = settle()
	if archives.Load() != 1 || other.Load() != 0 {
		t.Fatalf("install: archives=%d other=%d", archives.Load(), other.Load())
	}
	if status.UpdateState != "error" || status.State != "missing" || status.InstalledVersion != "" {
		t.Fatalf("synthetic archive must be rejected: %+v", status)
	}
	if _, e := ManagedConnectionEngine(dir); e == nil {
		t.Fatal("synthetic archive was installed")
	}
	locks, _ := filepath.Glob(filepath.Join(dir, "engines", "*", "update.lock"))
	if len(locks) != 1 || !strings.HasSuffix(locks[0], "update.lock") {
		t.Fatalf("install lock expected only after the install action: %v", locks)
	}
}
