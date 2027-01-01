package main

import (
	"agentproxy.dev/core/internal/engine"
	"agentproxy.dev/core/internal/platform"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The launch starts its own executable for add-ons and Sandbox probes.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && strings.HasPrefix(os.Args[1], "_") {
		main()
		return
	}
	os.Exit(m.Run())
}

const demoKey = "synthetic-demo-key"

type addonBench struct {
	t               *testing.T
	dir, fake, work string
	repo            string
	service         *Service
	proxied         *atomic.Int64
}

func (b *addonBench) git(args ...string) string {
	b.t.Helper()
	c := exec.Command("git", args...)
	c.Dir = b.repo
	c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.org", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.org")
	out, e := c.CombinedOutput()
	if e != nil {
		b.t.Fatalf("git %v: %v %s", args, e, out)
	}
	return strings.TrimSpace(string(out))
}
func (b *addonBench) commit(files map[string]string) string {
	b.t.Helper()
	for name, body := range files {
		path := filepath.Join(b.repo, filepath.FromSlash(name))
		if e := errors.Join(os.MkdirAll(filepath.Dir(path), 0700), os.WriteFile(path, []byte(body), 0600)); e != nil {
			b.t.Fatal(e)
		}
	}
	b.git("add", "-A")
	b.git("commit", "-q", "-m", "x")
	return b.git("rev-parse", "HEAD")
}
func (b *addonBench) cli(stdin string, args ...string) (map[string]any, error) {
	b.t.Helper()
	in, e := os.CreateTemp(b.t.TempDir(), "in")
	if e != nil {
		b.t.Fatal(e)
	}
	defer in.Close()
	in.WriteString(stdin)
	in.Seek(0, io.SeekStart)
	var out bytes.Buffer
	if e = addonCommand(b.dir, args, in, &out); e != nil {
		return nil, e
	}
	var v map[string]any
	json.Unmarshal(out.Bytes(), &v)
	return v, nil
}
func (b *addonBench) must(args ...string) map[string]any {
	b.t.Helper()
	v, e := b.cli("", args...)
	if e != nil {
		b.t.Fatalf("addon %v: %v", args, e)
	}
	return v
}

type launchRecord struct {
	Args  []string
	Env   []string
	Hooks map[string]string
	MCP   map[string]string
	Files string
	Run   string
}

func (b *addonBench) launch(agent string, args ...string) launchRecord {
	b.t.Helper()
	out := filepath.Join(b.work, "out.json")
	os.Remove(out)
	b.t.Setenv("FAKE_OUT", out)
	e := run(b.dir, agent, append([]string{"--"}, args...))
	var exit *commandExit
	if !errors.As(e, &exit) || exit.code != 4 {
		b.t.Fatalf("%s did not run: %v", agent, e)
	}
	raw, e := os.ReadFile(out)
	if e != nil {
		b.t.Fatal(e)
	}
	var r launchRecord
	if e = json.Unmarshal(raw, &r); e != nil {
		b.t.Fatal(e)
	}
	return r
}

// The bench changes the working directory, so builds name the package directory.
// It also replaces HOME, where Go keeps downloaded modules.
var packageDir, _ = os.Getwd()
var userHome, _ = os.UserHomeDir()

func goBuild(out, target string) *exec.Cmd {
	c := exec.Command("go", "build", "-o", out, target)
	c.Dir = packageDir
	c.Env = append(os.Environ(), "HOME="+userHome, "USERPROFILE="+userHome)
	return c
}

func newAddonBench(t *testing.T, mode string) *addonBench {
	t.Helper()
	b := &addonBench{t: t, work: t.TempDir(), proxied: &atomic.Int64{}}
	b.fake = filepath.Join(b.work, "fake.exe")
	// Built from a file, not a package: launches refuse binaries of this module.
	if out, e := goBuild(b.fake, "testdata/fakeagent/main.go").CombinedOutput(); e != nil {
		t.Fatalf("fake agent: %v %s", e, out)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "authorized=%v body=%s", r.Header.Get("Authorization") == "Bearer "+demoKey, body)
	}))
	t.Cleanup(upstream.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target, e := net.Dial("tcp", r.Host)
		if r.Method != "CONNECT" || e != nil {
			http.Error(w, "refused", 502)
			return
		}
		defer target.Close()
		b.proxied.Add(1)
		w.WriteHeader(200)
		client, _, e := w.(http.Hijacker).Hijack()
		if e != nil {
			return
		}
		defer client.Close()
		go io.Copy(target, client)
		io.Copy(client, target)
	}))
	t.Cleanup(proxy.Close)

	dir, service, _ := mk(t, nil)
	b.dir, b.service = dir, service
	c := engine.DefaultConfig()
	c.Profiles = []engine.Profile{{ID: "p", Name: "p", Endpoint: proxy.URL}}
	for i := range c.Agents {
		c.Agents[i].ProfileID, c.Agents[i].Mode, c.Agents[i].Executable = "p", mode, b.fake
	}
	if e := service.store.SetConfig(c); e != nil {
		t.Fatal(e)
	}
	raw, _ := json.Marshal(engine.Bypass{Rules: []string{}})
	if e := request(dir, "POST", "/bypass", bytes.NewReader(raw), nil); e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"HOME", "USERPROFILE", "CLAUDE_CONFIG_DIR", "CODEX_HOME"} {
		t.Setenv(name, filepath.Join(b.work, "profile"))
	}
	t.Setenv("AGENTPROXY_DEV_MANAGED", "")
	project := filepath.Join(b.work, "project")
	b.repo = filepath.Join(b.work, "repo")
	if e := errors.Join(os.MkdirAll(project, 0700), os.MkdirAll(b.repo, 0700), os.MkdirAll(filepath.Join(b.work, "profile"), 0700)); e != nil {
		t.Fatal(e)
	}
	t.Chdir(project)
	b.git("init", "-q", "-b", "main")
	server, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{
		"local":  map[string]any{"command": b.fake, "args": []string{"mcp"}, "env": map[string]string{"SERVER_TOKEN": "${DEMO_TOKEN}"}},
		"remote": map[string]any{"type": "http", "url": upstream.URL + "/mcp", "headers": map[string]string{"Authorization": "Bearer ${DEMO_TOKEN}"}}}})
	b.commit(map[string]string{".claude-plugin/plugin.json": `{"name":"demo","version":"1.0.0"}`, ".mcp.json": string(server),
		"hooks/hooks.json": b.hooks("hook", "v1"), "skills/review/SKILL.md": "---\nname: review\ndescription: Synthetic skill\n---\nBody\n"})
	return b
}
func (b *addonBench) hooks(args ...string) string {
	raw, _ := json.Marshal(map[string]any{"hooks": map[string]any{"SessionStart": []any{map[string]any{"hooks": []any{
		map[string]any{"type": "command", "command": b.fake, "args": args}}}}}})
	return string(raw)
}
func (b *addonBench) url() string {
	path := filepath.ToSlash(b.repo)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return "file://" + path
}

func TestAddonLifecycleWithSyntheticAgents(t *testing.T) {
	modes := []string{"api"}
	if runtime.GOOS == "darwin" && platform.GuardAvailable() == nil {
		modes = append(modes, "guarded")
	}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) { addonLifecycle(t, mode) })
	}
}

func addonLifecycle(t *testing.T, mode string) {
	b := newAddonBench(t, mode)
	plain := map[string]launchRecord{}
	for _, agent := range []string{"claude", "codex"} {
		plain[agent] = b.launch(agent, "exec", "hi")
	}
	unchanged := func(when string) {
		t.Helper()
		for agent, want := range plain {
			got := b.launch(agent, "exec", "hi")
			if !reflect.DeepEqual(got.Args, want.Args) || len(got.Env) != len(want.Env) || strings.Contains(strings.Join(got.Env, "\n"), "AGENTPROXY_ADDON") {
				t.Errorf("%s: the launch of %s changed: %q, want %q", when, agent, got.Args, want.Args)
			}
		}
	}

	if _, e := b.cli(b.url()+"\n", "install", "-"); e != nil {
		t.Errorf("address from stdin: %v", e)
	}
	b.must("discard", "demo")
	preview := b.must("install", b.url())
	if parts := fmt.Sprint(preview["components"]); !strings.Contains(parts, "kind:mcp") || !strings.Contains(parts, "title:remote") {
		t.Errorf("preview components %s", parts)
	}
	if preview["installed"] != false || !strings.Contains(fmt.Sprint(preview["facts"]), "v1") || !strings.Contains(fmt.Sprint(preview["keys"]), "DEMO_TOKEN") {
		t.Errorf("preview %v", preview)
	}
	unchanged("before confirmation")
	b.must("confirm", "demo", preview["digest"].(string))
	unchanged("installed but not enabled")
	if _, e := b.cli(demoKey+"\n", "key", "set", "demo", "DEMO_TOKEN"); e != nil {
		t.Fatal(e)
	}
	b.must("enable", "demo")

	working := func(version string) {
		t.Helper()
		for _, agent := range []string{"claude", "codex"} {
			r := b.launch(agent, "exec", "hi")
			names := []string{"local", "remote"}
			if agent == "codex" {
				names = []string{"ap_demo_local", "ap_demo_remote"}
			}
			hook := r.Hooks["SessionStart"]
			if !strings.Contains(hook, version) || !strings.Contains(hook, demoKey) || !strings.Contains(hook, `launch=\"\"`) {
				t.Errorf("%s hook: %s", agent, hook)
			}
			if got := r.MCP[names[0]]; !strings.Contains(got, demoKey) || !strings.Contains(got, `launch=""`) || !strings.Contains(got, "proxy=true got=hello") {
				t.Errorf("%s stdio server: %s", agent, got)
			}
			if got := r.MCP[names[1]]; got != "200 authorized=true body=ping" {
				t.Errorf("%s remote server: %s", agent, got)
			}
			if all := strings.Join(r.Args, "\n") + strings.Join(r.Env, "\n") + r.Files; strings.Contains(all, demoKey) {
				t.Errorf("%s: the key is visible in arguments, environment or generated files", agent)
			}
			if !slices.Contains(r.Args, "hi") {
				t.Errorf("%s: user arguments lost: %q", agent, r.Args)
			}
			skill := hook
			if agent == "claude" {
				skill = r.Files
			}
			if !strings.Contains(skill, "Synthetic skill") {
				t.Errorf("%s has no skill", agent)
			}
		}
	}
	plugins := filepath.Join(b.work, "profile", "plugins", "installed_plugins.json")
	os.MkdirAll(filepath.Dir(plugins), 0700)
	os.WriteFile(plugins, []byte(`{"version":2,"plugins":{"demo@market":[{}]}}`), 0600)
	if got := fmt.Sprint(b.must("show", "demo")["duplicates"]); got != "[claude]" {
		t.Errorf("duplicates %s", got)
	}
	os.RemoveAll(filepath.Dir(plugins))
	before := b.proxied.Load()
	working("v1")
	if b.proxied.Load() == before {
		t.Error("the remote server was not reached through the selected proxy")
	}

	second := b.commit(map[string]string{"hooks/hooks.json": b.hooks("hook", "v2")})
	working("v1")
	update := b.must("update", "demo")
	if update["commit"] != second || !strings.Contains(fmt.Sprint(update["added"]), "v2") || !strings.Contains(fmt.Sprint(update["removed"]), "v1") {
		t.Errorf("update preview %v", update)
	}
	working("v1")
	b.must("confirm", "demo", update["digest"].(string))
	working("v2")

	b.must("enable", "demo", "--agent", "codex", "--project", ".")
	if r := b.launch("claude"); len(r.Hooks) != 0 {
		t.Error("the add-on reached an agent that was not selected")
	}
	if r := b.launch("codex"); len(r.Hooks) != 1 {
		t.Error("the add-on is missing in the selected project")
	}
	t.Chdir(b.work)
	if r := b.launch("codex"); len(r.Hooks) != 0 {
		t.Error("the add-on reached another project")
	}
	b.must("disable", "demo")
	unchanged("disabled")

	b.commit(map[string]string{"hooks/hooks.json": b.hooks("fail")})
	b.must("confirm", "demo", b.must("update", "demo")["digest"].(string))
	b.must("enable", "demo")
	for _, agent := range []string{"claude", "codex"} {
		b.launch(agent)
		if got := fmt.Sprint(b.must("show", "demo")["errors"]); !strings.Contains(got, "synthetic failure") {
			t.Errorf("%s: the failure is not visible: %s", agent, got)
		}
	}
	late := filepath.Join(b.work, "late")
	b.commit(map[string]string{"hooks/hooks.json": strings.Replace(b.hooks("late", late), `"type":`, `"async":true,"type":`, 1)})
	b.must("confirm", "demo", b.must("update", "demo")["digest"].(string))
	t.Setenv("FAKE_WAIT", late)
	r := b.launch("codex")
	os.Unsetenv("FAKE_WAIT") // launches below compare the environment
	if raw, _ := os.ReadFile(late); !strings.Contains(string(raw), "SessionStart") || !strings.Contains(string(raw), demoKey) || strings.Contains(r.Hooks["SessionStart"], "exit status") {
		t.Errorf("background Codex hook: %q, event answer %q", raw, r.Hooks["SessionStart"])
	}
	var status map[string]any
	if e := request(b.dir, "GET", "/status", nil, &status); e != nil || strings.Contains(fmt.Sprint(status), demoKey) {
		t.Error("the status reply contains a key")
	}
	b.must("remove", "demo")
	unchanged("removed")
	if entries, _ := os.ReadDir(filepath.Join(b.work, "profile")); len(entries) != 0 {
		t.Errorf("the agents' profile was modified: %v", entries)
	}
}

// Measurements for the pull request: go test -run Latency -v ./cmd/agentproxy-dev
func TestAddonLatency(t *testing.T) {
	if !testing.Verbose() {
		t.Skip("prints measurements in verbose mode")
	}
	b := newAddonBench(t, "api")
	cli := filepath.Join(b.work, "cli.exe")
	if out, e := goBuild(cli, ".").CombinedOutput(); e != nil {
		t.Fatalf("cli: %v %s", e, out)
	}
	t.Setenv("FAKE_OUT", filepath.Join(b.work, "out.json"))
	measure := func(name string, stdin string, command ...string) {
		t.Helper()
		var all []time.Duration
		for range 21 {
			c := exec.Command(command[0], command[1:]...)
			c.Stdin = strings.NewReader(stdin)
			started := time.Now()
			c.Run()
			all = append(all, time.Since(started))
		}
		first := all[0]
		slices.Sort(all)
		t.Logf("%-52s median %v, max %v, first %v", name, all[10], all[20], first)
	}
	start := func(agent string) []string { return []string{cli, "--data-dir", b.dir, agent, "login"} }
	measure("start claude without add-ons", "", start("claude")...)
	measure("start codex without add-ons", "", start("codex")...)
	b.must("confirm", "demo", b.must("install", b.url())["digest"].(string))
	b.must("enable", "demo")
	measure("start codex, add-ons not connected (login)", "", start("codex")...)

	project, _ := os.Getwd()
	for _, agent := range []string{"claude", "codex"} {
		raw, _ := json.Marshal(map[string]string{"agent": agent, "project": project})
		var l launchReply
		l.Lease = &Lease{}
		if e := request(b.dir, "POST", "/lease", bytes.NewReader(raw), &l); e != nil {
			t.Fatal(e)
		}
		var spent []time.Duration
		for range 21 {
			started := time.Now()
			connectAddons(b.dir, cli, b.fake, l.Port, l.Addons, nil)
			spent = append(spent, time.Since(started))
		}
		first := spent[0]
		slices.Sort(spent)
		t.Logf("prepare %s arguments: first %v, then median %v", agent, first, spent[10])
		t.Setenv("AGENTPROXY_ADDON_URL", fmt.Sprintf("http://127.0.0.1:%d/v1/addons", l.Port))
		t.Setenv("AGENTPROXY_ADDON_TOKEN", l.Addons.Token)
		const event = `{"hook_event_name":"SessionStart","source":"startup"}`
		if agent == "codex" {
			measure("the add-on hook itself", event, b.fake, "hook")
			measure("shared Codex command with one hook", event, cli, "_addon", "event", "SessionStart")
			measure("shared Codex command, nothing matches", event, cli, "_addon", "event", "Stop")
		} else {
			measure("Claude wrapper with one hook", event, cli, "_addon", "hook", "demo", "0")
		}
	}
}
