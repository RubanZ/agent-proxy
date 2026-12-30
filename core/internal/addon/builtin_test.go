package addon

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func builtinLaunch(t *testing.T, agent string) (*Manager, *Launch) {
	t.Helper()
	m := OpenManager(dataDir(t), memorySecrets{})
	echo := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		io.WriteString(w, r.URL.Path+" "+string(raw))
	})
	l := m.Launch(agent, t.TempDir(), Builtin{ID: MemoryID, Hooks: []string{"SessionStart", "UserPromptSubmit"}, Handler: echo})
	if l == nil || len(l.Addons) != 1 {
		t.Fatalf("launch %+v", l)
	}
	return m, l
}

func TestBuiltinArguments(t *testing.T) {
	_, l := builtinLaunch(t, "claude")
	args, env, warnings := Prepare(l.Public(), Options{Dir: l.manager.dir, Self: "/app/agentproxy", URL: "http://127.0.0.1:1/v1/addons", Args: []string{"hi"}})
	if len(args) != 3 || args[0] != "--plugin-dir" || len(warnings) != 0 || len(env) != 2 {
		t.Fatalf("%q %q %q", args, env, warnings)
	}
	hooks, _ := os.ReadFile(filepath.Join(args[1], "hooks", "hooks.json"))
	servers, _ := os.ReadFile(filepath.Join(args[1], ".mcp.json"))
	if !strings.Contains(string(hooks), "_addon builtin "+MemoryID+" UserPromptSubmit") || !strings.Contains(string(hooks), `"timeout": 1`) {
		t.Errorf("hooks %s", hooks)
	}
	if !strings.Contains(string(servers), "/mcp/"+MemoryID+"/memory") || strings.Contains(string(servers), l.Token) {
		t.Errorf("servers %s", servers)
	}

	_, l = builtinLaunch(t, "codex")
	cli := filepath.Join(t.TempDir(), "codex")
	os.WriteFile(cli, nil, 0700)
	trust := func([]string) ([]HookTrust, error) {
		var out []HookTrust
		for _, event := range []string{"SessionStart", "UserPromptSubmit"} {
			out = append(out, HookTrust{Key: "/<session-flags>/config.toml:" + event + ":0:0", Hash: "sha256:" + strings.Repeat("a", 64), Command: shellQuote("/app/agentproxy") + " _addon event " + event})
		}
		return out, nil
	}
	args, env, warnings = Prepare(l.Public(), Options{Dir: l.manager.dir, Self: "/app/agentproxy", CLI: cli, URL: "http://127.0.0.1:1/v1/addons", Args: []string{"hi"}, Trust: trust})
	all := strings.Join(args, "\n")
	// The commands are shared with other add-ons: the user confirms them only once.
	for _, want := range []string{"_addon event SessionStart", "_addon event UserPromptSubmit", "mcp_servers.ap_" + MemoryID + "_memory={url=", "bearer_token_env_var"} {
		if !strings.Contains(all, want) {
			t.Errorf("no %q in %s", want, all)
		}
	}
	if len(warnings) != 0 || !strings.Contains(strings.Join(env, "\n"), OnlyVariable+"="+MemoryID) || strings.Contains(all, l.Token) {
		t.Errorf("%q %q", env, warnings)
	}
}

func TestBuiltinEndpointNeedsTheLaunchToken(t *testing.T) {
	_, l := builtinLaunch(t, "codex")
	call := func(path, token string) string {
		r := httptest.NewRequest("POST", Prefix+path, strings.NewReader("in"))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		l.Handler(http.DefaultTransport).ServeHTTP(w, r)
		return w.Body.String()
	}
	for _, path := range []string{"mcp/" + MemoryID + "/memory", "builtin/" + MemoryID + "/SessionStart"} {
		if got := call(path, l.Token); got != Prefix+path+" in" {
			t.Errorf("%s: %s", path, got)
		}
		if got := call(path, "wrong"); got != "forbidden\n" {
			t.Errorf("%s without the token: %s", path, got)
		}
	}
	if got := call("builtin/other/SessionStart", l.Token); strings.Contains(got, "in") {
		t.Errorf("unknown built-in: %s", got)
	}
}

func TestBuiltinHookIsMergedAndBounded(t *testing.T) {
	needShell(t)
	_, l := builtinLaunch(t, "codex")
	l.Addons = append(l.Addons, codexAddon(t, "one", `{"SessionStart":[{"hooks":[{"type":"command","command":"echo from-addon"}]}]}`, nil))
	var reports []string
	r := testRunner(l, &reports)
	r.Builtin = func(_ context.Context, id, event string, in []byte) []byte {
		return []byte(`{"hookSpecificOutput":{"hookEventName":"` + event + `","additionalContext":"from-` + id + `"}}`)
	}
	var out bytes.Buffer
	if e := r.Event(context.Background(), "SessionStart", strings.NewReader(`{}`), &out); e != nil || !strings.Contains(out.String(), "from-"+MemoryID+`\n\nfrom-addon`) {
		t.Errorf("%v %s", e, out.String())
	}
	// Memory alone needs no list of add-ons, so a stuck service costs one short wait.
	r.Only = MemoryID
	r.Fetch = func(string, string) ([]Active, error) { t.Error("asked for add-ons"); return nil, nil }
	r.Builtin = func(ctx context.Context, _, _ string, _ []byte) []byte { <-ctx.Done(); return nil }
	started := time.Now()
	out.Reset()
	if e := r.Event(context.Background(), "UserPromptSubmit", strings.NewReader(`{}`), &out); e != nil || out.Len() != 0 {
		t.Errorf("%v %s", e, out.String())
	}
	if d := time.Since(started); d > time.Second {
		t.Errorf("waited %v", d)
	}
}

func TestBuiltinKeepsItsNameAndReportsFailures(t *testing.T) {
	if validAddonID(MemoryID) {
		t.Error("an add-on from Git can take the built-in name")
	}
	m, _ := builtinLaunch(t, "claude")
	m.Report(MemoryID, "synthetic failure")
	if got := m.Failures(MemoryID); len(got) != 1 || got[0].Message != "synthetic failure" || len(m.List()) != 0 {
		t.Errorf("%v %v", got, m.List())
	}
	l := m.Launch("claude", t.TempDir(), Builtin{ID: MemoryID, Failure: "synthetic reason"})
	if l == nil || len(l.Addons) != 0 || len(l.Warnings) != 1 || !strings.Contains(l.Warnings[0], "synthetic reason") {
		t.Errorf("failed built-in: %+v", l)
	}
}
