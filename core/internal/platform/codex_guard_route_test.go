package platform

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCodexGuardedInteractiveRoutes(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Guard execution is unavailable on this OS")
	}
	path := buildCodexDouble(t)
	var direct, routed, stale atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		direct.Add(1)
		fmt.Fprint(w, "DIRECT")
	}))
	defer origin.Close()
	route := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routed.Add(1)
		if r.URL.String() != origin.URL+"/" {
			t.Errorf("unexpected target %s", r.URL)
		}
		fmt.Fprint(w, "CURRENT")
	}))
	defer route.Close()
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stale.Add(1)
		fmt.Fprint(w, "OLD")
	}))
	defer daemon.Close()
	port, err := strconv.Atoi(strings.TrimPrefix(route.URL, "http://127.0.0.1:"))
	if err != nil {
		t.Fatal(err)
	}
	run := func(args []string) (string, error) {
		t.Helper()
		guarded, err := GuardCommand(GuardProfile(port), path, args)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		command := exec.CommandContext(ctx, guarded.Path, guarded.Args[1:]...)
		command.Env = []string{"HTTPS_PROXY=" + route.URL, "SYNTHETIC_CODEX_TARGET=" + origin.URL, "SYNTHETIC_CODEX_DAEMON=" + daemon.URL}
		out, err := command.CombinedOutput()
		return string(out), err
	}
	for _, args := range [][]string{
		nil, {"resume", "--last"}, {"fork", "--last"}, {"agents"}, {"-C", "/synthetic workspace", "agents"},
		{"-i", "a.png", "exec", "--", "hi"}, {"--image", "a.png", "review", "--", "agents"},
		{"exec", "--json", "hi"}, {"review"},
	} {
		if out, err := run(PrepareAgentArgs("codex", "guarded", path, args)); err != nil || out != "CURRENT" {
			t.Errorf("guarded %q: %q, %v", args, out, err)
		}
	}
	if routed.Load() != 9 || direct.Load() != 0 || stale.Load() != 0 {
		t.Errorf("guarded counts: routed=%d direct=%d stale=%d", routed.Load(), direct.Load(), stale.Load())
	}
	// Even if the foreground flag is missing, Guard must deny the unrelated
	// shared-server port rather than relaxing its network rules.
	if out, err := run([]string{"agents"}); err == nil || !strings.Contains(out, "request failed") {
		t.Errorf("unguarded shared-server escape: %q, %v", out, err)
	}
	setCodexFixture(t, path, "busy")
	if out, err := run(PrepareAgentArgs("codex", "guarded", path, []string{"resume", "--last"})); err == nil || !strings.Contains(out, "session already open") {
		t.Errorf("busy guarded resume: %q, %v", out, err)
	}
	setCodexFixture(t, path, "unsupported")
	if out, err := run(PrepareAgentArgs("codex", "guarded", path, []string{"agents"})); err == nil || !strings.Contains(out, "request failed") {
		t.Errorf("unsupported guarded fallback must retain Guard: %q, %v", out, err)
	}
	if routed.Load() != 9 || direct.Load() != 0 || stale.Load() != 0 {
		t.Error("failed guarded launch touched a route")
	}
}
