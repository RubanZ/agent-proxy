package addon

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func demoLaunch(t *testing.T, agent string, files map[string]string) *Launch {
	t.Helper()
	root := tree(t, files)
	s, e := Parse(root)
	if e != nil {
		t.Fatal(e)
	}
	c := s.Claude
	if agent == "codex" {
		c = s.Codex
	}
	plain := []string{}
	for _, k := range s.Keys {
		if !k.Secret {
			plain = append(plain, k.Name)
		}
	}
	return &Launch{Agent: agent, Project: root, Token: "launch-token", Addons: []Active{{ID: "demo", Name: "demo", Root: root, Data: dataDir(t), Cache: dataDir(t), Project: root, Components: c, Plain: plain, Keys: map[string]string{"SECRET": "s3cret-value"}}}}
}

var launchFiles = map[string]string{
	".claude-plugin/plugin.json": `{"name":"demo"}`,
	"hooks/hooks.json":           `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"guard","timeout":7,"statusMessage":"x"}]}]}}`,
	".mcp.json": `{"local":{"command":"node","env":{"K":"${SECRET}"}},"web":{"type":"http","url":"https://example.org/mcp","headers":{"Authorization":"Bearer ${SECRET}"}},
		"open":{"type":"http","url":"https://example.org/open"}}`,
	"skills/a/SKILL.md":     "---\nname: a\ndescription: Skill A\n---\nrun ${CLAUDE_PLUGIN_ROOT}/x\n",
	"skills/a/ref/notes.md": "notes",
}

func TestClaudeArguments(t *testing.T) {
	l := demoLaunch(t, "claude", launchFiles)
	user := []string{"--settings", "{}", "--mcp-config", "x.json", "--plugin-dir", "/mine", "-p", "hi"}
	args, env, warnings := Prepare(l, Options{Self: "/App dir/agentproxy", URL: "http://127.0.0.1:1/v1/addons", Args: user})
	if len(warnings) != 0 || len(args) != len(user)+2 || args[0] != "--plugin-dir" || !slices.Equal(args[2:], user) {
		t.Fatalf("args %q warnings %q", args, warnings)
	}
	view := args[1]
	hooks, _ := os.ReadFile(filepath.Join(view, "hooks", "hooks.json"))
	mcp, _ := os.ReadFile(filepath.Join(view, ".mcp.json"))
	skill, _ := os.ReadFile(filepath.Join(view, "skills", "a", "SKILL.md"))
	notes, _ := os.ReadFile(filepath.Join(view, "skills", "a", "ref", "notes.md"))
	for _, want := range []string{`_addon hook demo 0`, `"matcher": "Bash"`, `"timeout": 7`, `"statusMessage"`} {
		if !strings.Contains(string(hooks), want) {
			t.Errorf("hooks miss %s: %s", want, hooks)
		}
	}
	if !strings.Contains(string(mcp), "https://example.org/open") || strings.Contains(string(mcp), "example.org/mcp") {
		t.Errorf("mcp %s", mcp)
	}
	if !strings.Contains(string(skill), l.Addons[0].Root+"/x") || string(notes) != "notes" {
		t.Errorf("skill %q notes %q", skill, notes)
	}
	all := strings.Join(append(slices.Clone(args), env...), "\n") + string(hooks) + string(mcp)
	if strings.Contains(all, "s3cret") {
		t.Error("a key leaked into arguments, environment or generated files")
	}
	if strings.Contains(strings.Join(args, "\n")+string(hooks)+string(mcp), "launch-token") {
		t.Error("the launch token leaked into arguments")
	}
	again, _, _ := Prepare(l, Options{Self: "/App dir/agentproxy", URL: "http://127.0.0.1:2/v1/addons", Args: nil})
	if again[1] != view {
		t.Error("the generated plugin must be reused between launches")
	}
	for _, admin := range [][]string{{"mcp", "list"}, {"--version"}, {"plugin", "list"}} {
		if args, env, _ := Prepare(l, Options{Self: "/a", Args: admin}); !slices.Equal(args, admin) || env != nil {
			t.Errorf("management command changed: %q", args)
		}
	}
}

func fakeTrust(calls *int) func([]string) ([]HookTrust, error) {
	return func(args []string) ([]HookTrust, error) {
		*calls++
		return []HookTrust{{Key: "/<session-flags>/config.toml:pre_tool_use:0:0", Hash: "sha256:" + strings.Repeat("a", 64), Command: shellQuote("/a b/agentproxy") + " _addon event PreToolUse"},
			{Key: "/<session-flags>/config.toml:session_start:0:0", Hash: "sha256:" + strings.Repeat("b", 64), Command: shellQuote("/a b/agentproxy") + " _addon event SessionStart"},
			{Key: "user", Hash: "sha256:" + strings.Repeat("c", 64), Command: "user-hook"}}, nil
	}
}

func TestCodexArguments(t *testing.T) {
	l := demoLaunch(t, "codex", launchFiles)
	calls := 0
	o := Options{Dir: dataDir(t), Self: "/a b/agentproxy", CLI: os.Args[0], URL: "http://127.0.0.1:1/v1/addons", Args: []string{"--no-daemon", "exec", "hi"}, Trust: fakeTrust(&calls)}
	args, env, warnings := Prepare(l, o)
	text := strings.Join(args, "\n")
	if len(warnings) != 0 || !slices.Equal(args[len(args)-3:], o.Args) {
		t.Fatalf("args %q warnings %q", args, warnings)
	}
	for _, want := range []string{
		`hooks.PreToolUse=[{hooks=[{type="command",command=` + toml(shellQuote("/a b/agentproxy")+" _addon event PreToolUse") + `,timeout=600,additionalContextLimit=`,
		`hooks.SessionStart=[`, `trusted_hash="sha256:aaaa`, `trusted_hash="sha256:bbbb`,
		`mcp_servers.ap_demo_local={command="/a b/agentproxy",args=["_addon","mcp","demo","local"]`,
		`mcp_servers.ap_demo_web={url="http://127.0.0.1:1/v1/addons/mcp/demo/web",bearer_token_env_var="AGENTPROXY_ADDON_TOKEN"}`,
		`mcp_servers.ap_demo_open={url="https://example.org/open"}`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("no %s in\n%s", want, text)
		}
	}
	if strings.Contains(text, "sha256:cccc") {
		t.Error("a foreign hook was trusted")
	}
	if strings.Contains(text, "hooks.Stop") {
		t.Error("an unused event was registered")
	}
	if strings.Contains(text+strings.Join(env, "\n"), "s3cret") || strings.Contains(text, "launch-token") {
		t.Error("a secret leaked")
	}
	if Prepare(l, o); calls != 1 {
		t.Errorf("trust computed %d times, want a cached value", calls)
	}
	for _, admin := range [][]string{{"login"}, {"mcp", "list"}, {"--version"}, {"app-server"}} {
		o.Args = admin
		if args, env, _ := Prepare(l, o); !slices.Equal(args, admin) || env != nil {
			t.Errorf("management command changed: %q", args)
		}
	}
}

func TestCodexKeepsUserOverrides(t *testing.T) {
	l := demoLaunch(t, "codex", launchFiles)
	calls := 0
	o := Options{Dir: dataDir(t), Self: "/a b/agentproxy", CLI: os.Args[0], URL: "u", Trust: fakeTrust(&calls)}
	o.Args = []string{"-c", `hooks.PreToolUse=[{hooks=[{type="command",command="mine"}]}]`, "exec", "-c", `hooks.state={"k"={trusted_hash="h"}}`, "--config=model=\"x\"", "hi", "--", "-c", "hooks.PreToolUse=[]"}
	args, _, warnings := Prepare(l, o)
	text := strings.Join(args, "\n")
	if len(warnings) != 0 || strings.Count(text, "hooks.PreToolUse=") != 2 || strings.Count(text, "hooks.state=") != 1 {
		t.Fatalf("%q %q", args, warnings)
	}
	if !strings.Contains(text, `hooks.PreToolUse=[{hooks=[{type="command",command="mine"}]},{hooks=[{type="command",command=`+toml(shellQuote("/a b/agentproxy")+" _addon event PreToolUse")) || !strings.Contains(text, `{"k"={trusted_hash="h"},"/<session`) {
		t.Errorf("not merged:\n%s", text)
	}
	if !slices.Equal(args[len(args)-4:], o.Args[len(o.Args)-4:]) {
		t.Errorf("prompt data changed: %q", args)
	}
	o.Args = []string{"-c", `hooks={PreToolUse=[{hooks=[{type="command",command="mine"}]}]}`}
	args, _, warnings = Prepare(l, o)
	text = strings.Join(args, "\n")
	if len(warnings) != 1 || !strings.Contains(text, "hooks.SessionStart=") || strings.Contains(text, "_addon event PreToolUse") {
		t.Errorf("a whole hooks table must win for its events: %q %q", args, warnings)
	}
}

func TestCodexTrustFallbacks(t *testing.T) {
	l := demoLaunch(t, "codex", launchFiles)
	o := Options{Dir: dataDir(t), Self: "/a", CLI: os.Args[0], URL: "u", Trust: func([]string) ([]HookTrust, error) { return nil, ErrTrustUnavailable }}
	args, _, warnings := Prepare(l, o)
	text := strings.Join(args, "\n")
	if !strings.Contains(text, "hooks.PreToolUse=") || strings.Contains(text, "hooks.state") || !strings.Contains(strings.Join(warnings, ""), "/hooks") {
		t.Errorf("want untrusted hooks and a hint: %q %q", args, warnings)
	}
	o.Trust = func([]string) ([]HookTrust, error) { return nil, io.ErrUnexpectedEOF }
	args, _, warnings = Prepare(l, o)
	text = strings.Join(args, "\n")
	if strings.Contains(text, "hooks.") || !strings.Contains(text, "mcp_servers.") || len(warnings) == 0 {
		t.Errorf("a Codex that rejects the hooks must still start: %q %q", args, warnings)
	}
}

func TestServiceEndpointIsolatesAddons(t *testing.T) {
	l := demoLaunch(t, "claude", launchFiles)
	other := l.Addons[0]
	other.ID, other.Keys = "other", map[string]string{"OTHER": "other-secret"}
	other.Components.Hooks = nil
	l.Addons = append(l.Addons, other)
	upstream := roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://example.org/mcp" || r.Header.Get("Authorization") != "Bearer s3cret-value" || r.Header.Get("Proxy-Authorization") != "" {
			t.Errorf("upstream got %s %v", r.URL, r.Header)
		}
		body, _ := io.ReadAll(r.Body)
		return &http.Response{StatusCode: 200, Header: http.Header{"Mcp-Session-Id": {"1"}}, Body: io.NopCloser(strings.NewReader("echo:" + string(body)))}, nil
	})
	h := l.Handler(upstream)
	call := func(token, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "http://127.0.0.1:1"+Prefix+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Proxy-Authorization", "Basic x")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := call("wrong", "runtime", `{"id":"demo"}`); w.Code != 403 {
		t.Errorf("wrong token: %d", w.Code)
	}
	if w := call("launch-token", "runtime", `{"id":"demo"}`); w.Code != 200 || !strings.Contains(w.Body.String(), "s3cret-value") || strings.Contains(w.Body.String(), "other-secret") {
		t.Errorf("runtime: %d %s", w.Code, w.Body)
	}
	if w := call("launch-token", "runtime", `{"event":"PreToolUse"}`); strings.Contains(w.Body.String(), "other-secret") {
		t.Error("an add-on without hooks for the event was included")
	}
	if w := call("launch-token", "mcp/demo/web", "ping"); w.Code != 200 || w.Body.String() != "echo:ping" || w.Header().Get("Mcp-Session-Id") != "1" {
		t.Errorf("mcp: %d %s", w.Code, w.Body)
	}
	if w := call("launch-token", "mcp/demo/local", ""); w.Code != 404 {
		t.Errorf("stdio server over http: %d", w.Code)
	}
	raw, _ := json.Marshal(l.Public())
	if strings.Contains(string(raw), "secret-") || strings.Contains(string(raw), "-secret") || strings.Contains(string(raw), "s3cret") {
		t.Error("keys reached the launch description")
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDuplicatePluginDetection(t *testing.T) {
	claude := tree(t, map[string]string{"plugins/installed_plugins.json": `{"version":2,"plugins":{"demo@market":[{}],"off@market":[{}]}}`, "settings.json": `{"enabledPlugins":{"off@market":false}}`})
	codex := tree(t, map[string]string{"config.toml": "[plugins.\"demo@market\"]\nenabled = true\n[plugins.\"off@market\"]\nenabled = false\n[other]\nenabled = false\n"})
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	t.Setenv("CODEX_HOME", codex)
	for _, agent := range Agents {
		if !InstalledInAgent(agent, "demo") || InstalledInAgent(agent, "off") || InstalledInAgent(agent, "dem") {
			t.Errorf("%s: wrong duplicates", agent)
		}
	}
}
