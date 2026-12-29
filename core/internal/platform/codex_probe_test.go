package platform

import (
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"runtime"
	"testing"
	"time"
)

func TestCodexProtectedProbeContract(t *testing.T) {
	path := buildCodexDouble(t)
	denied := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("compatibility probe reached unrelated loopback listener")
	}))
	defer denied.Close()
	if err := os.WriteFile(path+".denied-address", []byte(denied.Listener.Addr().String()), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENAI_API_KEY", "synthetic-test-secret")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	for _, fixture := range []string{"supported", "unsupported", "failed", "misleading", "stderr", "flood", "hang", "network"} {
		t.Run(fixture, func(t *testing.T) {
			setCodexFixture(t, path, fixture)
			os.Remove(path + ".probe-home")
			start := time.Now()
			got := codexSupportsNoDaemon(path)
			if elapsed := time.Since(start); elapsed > 5*time.Second {
				t.Errorf("compatibility probe exceeded bound: %s", elapsed)
			}
			want := runtime.GOOS == "darwin" && (fixture == "supported" || fixture == "network")
			if got != want {
				t.Errorf("support=%v, want %v", got, want)
			}
			home, err := os.ReadFile(path + ".probe-home")
			if runtime.GOOS != "darwin" {
				if !os.IsNotExist(err) {
					t.Error("executed compatibility probe without a platform Guard")
				}
				return
			}
			if err != nil {
				t.Fatalf("protected double did not run in a private working directory: %v", err)
			}
			if _, err := os.Stat(string(home)); !os.IsNotExist(err) {
				t.Errorf("probe home not removed: %v", err)
			}
		})
	}
	// An explicitly selected API-only launch must not execute a separate CLI
	// probe on any OS. A hanging --help would expose an accidental probe here.
	setCodexFixture(t, path, "hang")
	os.Remove(path + ".probe-home")
	start := time.Now()
	got := PrepareAgentArgs("codex", "api", path, []string{"resume", "--last"})
	if !reflect.DeepEqual(got, []string{"--no-daemon", "resume", "--last"}) {
		t.Errorf("API-only foreground args: %q", got)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("API-only preparation waited for a compatibility probe: %s", elapsed)
	}
	if _, err := os.Stat(path + ".probe-home"); !os.IsNotExist(err) {
		t.Error("API-only preparation executed a compatibility probe")
	}
}
