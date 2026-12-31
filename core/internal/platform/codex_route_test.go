package platform

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func buildCodexDouble(t *testing.T) string {
	t.Helper()
	path := buildCodexExecutable(t, "codex")
	setCodexFixture(t, path, "supported")
	return path
}

func buildCodexExecutable(t *testing.T, source string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "synthetic codex")
	if runtime.GOOS == "windows" {
		path += ".exe"
	}
	// No deadline of its own: with an empty build cache on a busy machine this also
	// compiles the standard library. The limit of the whole test run still applies.
	cmd := exec.Command("go", "build", "-o", path, "./testdata/"+source)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build owned test double: %v\n%s", err, output)
	}
	return path
}

func setCodexFixture(t *testing.T, path, value string) {
	t.Helper()
	if err := os.WriteFile(path+".fixture", []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
}

// Reusing a loopback server can preserve another launch's proxy even though
// the client received new proxy env. This models that contract, not a proven
// bypass by an installed Codex or system-wide isolation of API-only mode.
func TestCodexAPISharedServerRoutes(t *testing.T) {
	path := buildCodexDouble(t)
	var direct, old, a, b, reused atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		direct.Add(1)
		fmt.Fprint(w, "DIRECT")
	}))
	defer origin.Close()
	route := func(marker string, count *atomic.Int32) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			count.Add(1)
			if r.URL.String() != origin.URL+"/" {
				t.Errorf("unexpected synthetic proxy target %s", r.URL)
			}
			fmt.Fprint(w, marker)
		}))
	}
	oldRoute := route("OLD", &old)
	defer oldRoute.Close()
	routeA := route("A", &a)
	defer routeA.Close()
	routeB := route("B", &b)
	defer routeB.Close()
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reused.Add(1)
		// The shared server kept its own old route, irrespective of client env.
		proxy, _ := url.Parse(oldRoute.URL)
		client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxy)}, Timeout: time.Second}
		defer client.CloseIdleConnections()
		response, err := client.Get(origin.URL)
		if err != nil {
			t.Errorf("old route: %v", err)
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer response.Body.Close()
		io.Copy(w, response.Body)
	}))
	defer daemon.Close()
	run := func(args []string, proxy string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, path, args...)
		cmd.Env = []string{"HTTPS_PROXY=" + proxy, "SYNTHETIC_CODEX_TARGET=" + origin.URL, "SYNTHETIC_CODEX_DAEMON=" + daemon.URL}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	// Positive control: an unmanaged client really exercises the stale route.
	if out, err := run(nil, routeA.URL); err != nil || out != "OLD" {
		t.Fatalf("shared-server control: %q, %v", out, err)
	}
	for _, tc := range []struct {
		name  string
		args  []string
		proxy string
		want  string
	}{
		{"new A", nil, routeA.URL, "A"},
		{"resume B", []string{"resume", "--last"}, routeB.URL, "B"},
		{"fork A", []string{"-C", "/synthetic workspace", "fork", "session-id"}, routeA.URL, "A"},
		{"agents B", []string{"agents"}, routeB.URL, "B"},
		{"agents cwd A", []string{"-C", "/synthetic workspace", "agents"}, routeA.URL, "A"},
		{"short images B", []string{"-i", "a.png", "exec", "--", "hi"}, routeB.URL, "B"},
		{"long images A", []string{"--image", "a.png", "review", "--", "agents"}, routeA.URL, "A"},
		{"exec B", []string{"exec", "--json", "hi"}, routeB.URL, "B"},
		{"review A", []string{"review"}, routeA.URL, "A"},
		{"agents explicit before A", []string{"--no-daemon", "agents"}, routeA.URL, "A"},
		{"agents explicit after B", []string{"agents", "--no-daemon"}, routeB.URL, "B"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := PrepareAgentArgs("codex", "api", path, tc.args)
			if out, err := run(args, tc.proxy); err != nil || out != tc.want {
				t.Fatalf("inherited route: got %q, %v; want %q (args %q)", out, err, tc.want, args)
			}
		})
	}
	assertCounts := func(wantA, wantB int32) {
		t.Helper()
		if reused.Load() != 1 || direct.Load() != 0 || old.Load() != 1 || a.Load() != wantA || b.Load() != wantB {
			t.Errorf("route counts: shared=%d direct=%d old=%d A=%d B=%d; want 1/0/1/%d/%d", reused.Load(), direct.Load(), old.Load(), a.Load(), b.Load(), wantA, wantB)
		}
	}
	assertCounts(6, 5)
	for _, args := range [][]string{{"--no-daemon", "--no-daemon", "agents"}, {"agents", "--no-daemon", "--no-daemon"}, {"resume", "--no-daemon", "--no-daemon"}} {
		if out, err := run(PrepareAgentArgs("codex", "api", path, args), routeA.URL); err == nil || !strings.Contains(out, "duplicate --no-daemon") {
			t.Errorf("invalid duplicate flags must fail before routing: %q, %v", out, err)
		}
	}
	setCodexFixture(t, path, "busy")
	if out, err := run(PrepareAgentArgs("codex", "api", path, []string{"resume", "--last"}), routeB.URL); err == nil || !strings.Contains(out, "session already open") {
		t.Errorf("busy resume must fail without a flag-free retry: %q, %v", out, err)
	}
	assertCounts(6, 5)
	if out, err := run(PrepareAgentArgs("codex", "api", path, []string{"fork", "--last"}), routeB.URL); err != nil || out != "B" {
		t.Errorf("fork of busy session: %q, %v", out, err)
	}
	// Unsupported versions must reject before any route or shared-server use;
	// never silently retry without the foreground flag.
	setCodexFixture(t, path, "unsupported")
	for _, command := range []string{"agents", "resume", "fork"} {
		if out, err := run(PrepareAgentArgs("codex", "api", path, []string{command}), routeA.URL); err == nil || !strings.Contains(out, "unsupported option --no-daemon") {
			t.Errorf("unsupported %s must explicitly fail: %q, %v", command, out, err)
		}
	}
	assertCounts(6, 6)
}
