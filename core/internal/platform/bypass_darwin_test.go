package platform

import (
	"strings"
	"testing"
)

func TestBypassGuardProfile(t *testing.T) {
	for _, localhost := range []bool{false, true} {
		profile := LaunchGuardProfile(12345, localhost)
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
	if GuardProfile(12345) != LaunchGuardProfile(12345, false) {
		t.Fatal("probe policy changed")
	}
}
