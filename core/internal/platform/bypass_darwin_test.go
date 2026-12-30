package platform

import (
	"os"
	"path/filepath"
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
			if strings.Contains(p, `(allow network-outbound (remote unix-socket`) != sockets ||
				strings.Contains(p, `(deny network-outbound (remote unix-socket (path-literal (param "AP_CONTROL"))))`) != sockets ||
				strings.Contains(p, `"localhost:*"`) != local || strings.Contains(p, "network-bind") ||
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
