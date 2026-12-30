package platform

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestBypassGuardProfile(t *testing.T) {
	for _, localhost := range []bool{false, true} {
		profile := LaunchGuardProfile(12345, localhost, false)
		port := "12345"
		if localhost {
			port = "*"
		}
		if !strings.Contains(profile, `(allow network-outbound (remote tcp "localhost:`+port+`"))`) ||
			!strings.Contains(profile, "(deny network*)") || strings.Count(profile, "(allow network") != 1 ||
			!strings.Contains(profile, "(deny process-exec") {
			t.Fatal(profile)
		}
	}
	if GuardProfile(12345) != LaunchGuardProfile(12345, false, false) {
		t.Fatal("probe policy changed")
	}
}

func TestUnixGuardProfile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), `test " sample`)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, local := range []bool{false, true} {
		for _, sockets := range []bool{false, true} {
			p := LaunchGuardProfile(4433, local, sockets)
			// The TCP broker is the only IP grant. Turning on Unix sockets
			// must never grant IP bind/listen or expose the control endpoint.
			wantGrants := 1
			if sockets {
				wantGrants += 2
			}
			for _, rule := range []string{
				`(allow network-bind (local unix-socket (path-regex #"^/")))`,
				`(deny network-bind (local unix-socket (path-literal (param "AP_CONTROL"))))`,
				`(allow network-outbound (remote unix-socket (path-regex #"^/")))`,
				`(deny network-outbound (remote unix-socket (path-literal (param "AP_CONTROL"))))`,
			} {
				if strings.Contains(p, rule) != sockets {
					t.Fatalf("unixSockets=%t, unexpected rule state for %s: %s", sockets, rule, p)
				}
			}
			if strings.Contains(p, `"localhost:*"`) != local || strings.Count(p, "(allow network") != wantGrants ||
				!strings.Contains(p, "(deny network*)") || !strings.Contains(p, "(deny process-exec") {
				t.Fatal(p)
			}
			c, err := LaunchGuardCommand(4433, local, sockets, dir, "/usr/bin/true", nil)
			if err != nil {
				t.Fatal(err)
			}
			if sockets && (c.Args[1] != "-D" || c.Args[2] != "AP_CONTROL="+filepath.Join(resolved, "core.sock") || strings.Contains(p, dir)) {
				t.Fatal("untrusted path in policy")
			}
		}
	}
	if _, err := LaunchGuardCommand(4433, false, true, filepath.Join(dir, "missing"), "/usr/bin/true", nil); err == nil {
		t.Fatal("missing protected path accepted")
	}
}

// Use an empty directory: an existing core.sock would fail bind even without
// a sandbox rule, masking a regression when the service restarts.
func TestUnixGuardBindings(t *testing.T) {
	if dir := os.Getenv("AP_TEST_BIND_DIR"); dir != "" {
		want := os.Getenv("AP_TEST_BIND_ALLOWED") == "true"
		for _, name := range []string{"SingletonSocket", "core.sock"} {
			l, err := net.Listen("unix", filepath.Join(dir, name))
			if err == nil {
				l.Close()
			}
			if name == "SingletonSocket" && want {
				if err != nil {
					t.Fatalf("listen on %s: %v", name, err)
				}
			} else if !errors.Is(err, os.ErrPermission) {
				t.Fatalf("expected denied bind for %s, got %v", name, err)
			}
		}
		if l, err := net.Listen("tcp4", "127.0.0.1:0"); err == nil {
			l.Close()
			t.Fatal("TCP listener unexpectedly allowed")
		} else if !errors.Is(err, os.ErrPermission) {
			t.Fatal(err)
		}
		if c, err := net.ListenPacket("udp4", "127.0.0.1:0"); err == nil {
			c.Close()
			t.Fatal("UDP bind unexpectedly allowed")
		} else if !errors.Is(err, os.ErrPermission) {
			t.Fatal(err)
		}
		return
	}

	dir, err := os.MkdirTemp("/private/tmp", "ap-bind-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, sockets := range []bool{false, true} {
		cmd, err := LaunchGuardCommand(4433, true, sockets, dir, self, []string{"-test.run=^TestUnixGuardBindings$"})
		if err != nil {
			t.Fatal(err)
		}
		cmd.Env = []string{"AP_TEST_BIND_DIR=" + dir, "AP_TEST_BIND_ALLOWED=" + strconv.FormatBool(sockets)}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("unixSockets=%t: %v: %s", sockets, err, out)
		}
	}
}
