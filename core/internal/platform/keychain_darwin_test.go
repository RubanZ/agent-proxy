//go:build darwin && cgo

package platform

import (
	"agentproxy.dev/core/internal/engine"
	"fmt"
	"os"
	"testing"
	"time"
)

func TestIsolatedKeychainRoundTrip(t *testing.T) {
	if os.Getenv("AGENTPROXY_TEST_KEYCHAIN") != "1" {
		t.Skip("explicit opt-in for temporary development Keychain item")
	}
	id := fmt.Sprintf("selftest-%d-%d", os.Getpid(), time.Now().UnixNano())
	want := engine.Credentials{Username: "local-test", Password: "synthetic-not-an-api-key"}
	if e := WriteSecret(id, want); e != nil {
		t.Fatal(e)
	}
	defer DeleteSecret(id)
	got, e := ReadSecret(id)
	if e != nil {
		t.Fatal(e)
	}
	if got != want {
		t.Fatal("Keychain roundtrip mismatch")
	}
	if e = DeleteSecret(id); e != nil {
		t.Fatal(e)
	}
	got, e = ReadSecret(id)
	if e != nil || got != (engine.Credentials{}) {
		t.Fatal("Keychain delete failed")
	}
}
