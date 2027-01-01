package main

import (
	"agentproxy.dev/core/internal/memory"
	"agentproxy.dev/core/internal/platform"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWriterCommandsAskForConsent(t *testing.T) {
	dir, service, _ := mk(t, nil)
	t.Cleanup(func() { service.memory().Close() })
	cli := func(args ...string) string { return memoryCLI(t, dir, "", args...) }
	cli("enable")
	for agent, want := range map[string][]string{"claude": {"Anthropic", "сессии Codex", "лимиты вашей подписки"}, "codex": {"OpenAI", "сессии Claude Code"}} {
		got := cli("writer", "on", "--agent", agent)
		for _, w := range append(want, "error:", "--sessions all") {
			if !strings.Contains(got, w) {
				t.Errorf("%s: no %q in %s", agent, w, got)
			}
		}
	}
	if got := cli("status"); !strings.Contains(got, `"writer":{"agent":"","otherProviders":false`) {
		t.Errorf("enabled without consent: %s", got)
	}
	for _, bad := range [][]string{{"on"}, {"on", "--agent", "agy", "--sessions", "own"}, {"on", "--agent", "codex", "--sessions", "maybe"}, {"on", "--agent", "codex", "--sessions", "own", "--limit", "0"}, {"reset"}, {"off", "--store", "nope"}} {
		if got := cli(append([]string{"writer"}, bad...)...); !strings.HasPrefix(got, "error:") {
			t.Errorf("%v: %s", bad, got)
		}
	}
	if got := cli("writer", "on", "--agent", "claude", "--sessions", "own"); !strings.Contains(got, `"writer":{"agent":"claude","model":"haiku","limit":30,"otherProviders":false`) {
		t.Errorf("defaults: %s", got)
	}
	cli("store", "add", "work")
	if got := cli("writer", "on", "--store", "work", "--agent", "codex", "--sessions", "all", "--model", "small", "--limit", "5"); !strings.Contains(got, `"writer":{"agent":"codex","model":"small","limit":5,"otherProviders":true}`) || !strings.Contains(got, `"agent":"claude"`) {
		t.Errorf("settings of a store: %s", got)
	}
	if got := cli("writer", "reset", "--store", "work"); strings.Contains(got, "small") {
		t.Errorf("reset: %s", got)
	}
	if got := cli("writer", "off"); !strings.Contains(got, `"writer":{"agent":""`) {
		t.Errorf("off: %s", got)
	}
}

func TestWriterAnswers(t *testing.T) {
	for _, out := range []string{`{"type":"result","is_error":false,"structured_output":{"notes":[]}}`, `{"type":"result","result":"{\"notes\":[]}"}`, `[{"type":"system"},{"type":"result","structured_output":{"notes":[]}}]`} {
		if got, e := claudeAnswer([]byte(out)); e != nil || got != `{"notes":[]}` {
			t.Errorf("%s: %q %v", out, got, e)
		}
	}
	const message = `{"type":"item.completed","item":{"type":"agent_message","text":"{\"notes\":[]}"}}` + "\n"
	if got, e := codexAnswer([]byte(`{"type":"thread.started"}` + "\n" + `{"type":"item.completed","item":{"type":"error","message":"x"}}` + "\n" + message)); e != nil || got != `{"notes":[]}` {
		t.Errorf("codex: %q %v", got, e)
	}
	for _, item := range []string{"command_execution", "mcp_tool_call", "tool_call", "web_search", "file_change", "something_new"} {
		if _, e := codexAnswer([]byte(`{"type":"item.started","item":{"type":"` + item + `"}}` + "\n" + message)); e == nil {
			t.Errorf("the answer after %s is accepted", item)
		}
	}
	for out, want := range map[string]string{
		"Not logged in · Please run /login SECRETOUTPUT":            "вход не выполнен",
		`{"type":"turn.failed","error":{"message":"usage limit"}}`:  "лимит",
		"error: unknown option '--safe-mode'":                       "обновите",
		"The model 'x' does not exist or you do not have access":    "модель недоступна",
		"stream disconnected before completion: Connection refused": "нет связи",
		"SECRETOUTPUT": "завершился с ошибкой",
	} {
		if e := writerFailure("codex", []byte(out)); !strings.Contains(e.Error(), want) || strings.Contains(e.Error(), "SECRETOUTPUT") {
			t.Errorf("%s: %v", out, e)
		}
	}
	if _, e := claudeAnswer([]byte(`{"type":"result","is_error":true,"result":"You've hit your limit"}`)); e == nil || !strings.Contains(e.Error(), "лимит") {
		t.Errorf("limit of Claude Code: %v", e)
	}
	if got := codexToolsOff([]byte("shell_tool  stable  true\nhooks  stable  false\nnews  stable  true\n")); !slices.Equal(got, []string{"--disable", "shell_tool"}) {
		t.Errorf("features %q", got)
	}
}

func TestSessionsWithTheirOwnProvider(t *testing.T) {
	for _, name := range []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME", "ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY", "OPENAI_API_KEY", "OPENAI_BASE_URL"} {
		t.Setenv(name, "")
	}
	home, project := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if customProvider([]string{"exec", "привет"}, project, "") {
		t.Error("an ordinary session")
	}
	for _, args := range [][]string{{"--oss"}, {"-c", `model_provider="x"`}, {"--settings", "{}"}, {"--profile=work"}} {
		if !customProvider(args) {
			t.Errorf("not noticed: %q", args)
		}
	}
	os.MkdirAll(filepath.Join(project, ".claude"), 0700)
	os.WriteFile(filepath.Join(project, ".claude", "settings.json"), []byte(`{"env":{"ANTHROPIC_BASE_URL":"https://gate.example.org"}}`), 0600)
	if !customProvider(nil, project) {
		t.Error("settings of the project are not noticed")
	}
	t.Setenv("ANTHROPIC_BASE_URL", "https://gate.example.org")
	if !customProvider(nil) {
		t.Error("the environment is not noticed")
	}
	if env := writerEnvironment([]string{"ANTHROPIC_BASE_URL=x", "CODEX_HOME=x", "PATH=/bin"}); !slices.Equal(env, []string{"PATH=/bin"}) {
		t.Errorf("environment %q", env)
	}
	os.MkdirAll(filepath.Join(home, ".codex"), 0700)
	config := func(text string) ([]string, error) {
		os.WriteFile(filepath.Join(home, ".codex", "config.toml"), []byte(text), 0600)
		return codexDefaults()
	}
	if args, e := config("model = \"x\"\ncli_auth_credentials_store = \"keyring\"\n[mcp_servers.a]\nprofile = \"b\"\n"); e != nil || len(args) != 2 {
		t.Errorf("defaults %q %v", args, e)
	}
	if _, e := config("model_provider = \"corp\"\n"); e == nil {
		t.Error("another provider of Codex would be replaced with OpenAI")
	}
}

type writerRun struct {
	Args, Env []string
	Input     string
}

// The whole way: a synthetic session ends, the service starts a synthetic writer
// through its own route, the note appears in the store.
func TestWriterWithSyntheticAgents(t *testing.T) {
	modes := []string{"api"}
	if runtime.GOOS == "darwin" {
		modes = nil // the writer works only in Sandbox there
		if platform.GuardAvailable() == nil {
			modes = []string{"guarded"}
		}
	}
	for _, mode := range modes {
		b := newAddonBench(t, mode)
		exe, runs := filepath.Join(b.work, "cli.exe"), filepath.Join(b.work, "runs")
		if out, e := goBuild(exe, ".").CombinedOutput(); e != nil {
			t.Fatalf("cli: %v %s", e, out)
		}
		old := writerSelf
		writerSelf = func() (string, error) { return exe, nil }
		t.Cleanup(func() { writerSelf = old })
		os.MkdirAll(runs, 0700)
		t.Setenv("FAKE_WRITER", runs)
		cli := func(args ...string) string { return memoryCLI(t, b.dir, "", args...) }
		cli("enable")
		t.Cleanup(b.service.memory().Close)
		status := func() (s struct{ Writer memory.WriterStatus }) {
			json.Unmarshal([]byte(cli("status")), &s)
			return
		}
		settle := func() {
			t.Helper()
			for range 300 {
				time.Sleep(50 * time.Millisecond)
				b.service.mu.Lock()
				open := len(b.service.leases)
				b.service.mu.Unlock()
				if w := status().Writer; open == 0 && w.Waiting == 0 && !w.Running {
					return
				}
			}
			t.Fatal("the writer did not finish")
		}
		n := 0
		session := func(agent, writerMode string) {
			t.Helper()
			n++
			file := filepath.Join(b.work, fmt.Sprintf("j%d.jsonl", n))
			var lines []string
			for range 3 {
				for _, role := range []string{"user", "assistant"} {
					text := strings.Repeat("Повторный вебхук создаёт второй заказ. ", 10)
					if agent == "claude" {
						lines = append(lines, fmt.Sprintf(`{"type":%q,"message":{"role":%q,"content":%q}}`, role, role, text))
					} else {
						lines = append(lines, fmt.Sprintf(`{"type":"response_item","payload":{"type":"message","role":%q,"content":[{"type":"input_text","text":%q}]}}`, role, text))
					}
				}
			}
			os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0600)
			t.Setenv("FAKE_JOURNAL", file)
			t.Setenv("FAKE_SESSION", fmt.Sprint(n))
			t.Setenv("FAKE_WRITER_MODE", writerMode)
			b.launch(agent, "exec", "hi")
			settle()
		}
		started := func() []writerRun {
			t.Helper()
			var out []writerRun
			files, _ := filepath.Glob(filepath.Join(runs, "*.json"))
			for _, file := range files {
				var r writerRun
				raw, _ := os.ReadFile(file)
				if e := json.Unmarshal(raw, &r); e != nil {
					t.Fatal(e)
				}
				out = append(out, r)
			}
			return out
		}

		session("claude", "")
		if len(started()) != 0 {
			t.Fatal("the separate agent works without being chosen")
		}
		for i, writer := range []string{"claude", "codex"} {
			cli("writer", "on", "--agent", writer, "--sessions", "all")
			session("codex", "")
			list := started()
			if len(list) != i+1 {
				t.Fatalf("%s: runs %d: %+v", writer, len(list), status())
			}
			r := list[i]
			env := strings.ToUpper(strings.Join(r.Env, "\n")) // Windows keeps one of HTTPS_PROXY and https_proxy
			if strings.Contains(env, "AGENTPROXY_ADDON") || !strings.Contains(env, "HTTPS_PROXY=HTTP://") || strings.Contains(env, "CODEX_HOME=") {
				t.Errorf("%s: environment", writer)
			}
			if args := strings.Join(r.Args, " "); strings.Contains(args, "agentproxy-memory") || strings.Contains(args, "--plugin-dir") || strings.Contains(args, "второй заказ") {
				t.Errorf("%s: arguments %s", writer, args)
			}
			if !strings.Contains(r.Input, "второй заказ") {
				t.Errorf("%s: input %s", writer, r.Input)
			}
			if got := cli("list"); strings.Count(got, writer+"-writer") != 1 {
				t.Errorf("%s: notes %s", writer, got)
			}
		}
		session("codex", "login")
		if w := status().Writer; w.Recent[0].Reason != "Codex: вход не выполнен" || w.Today != 3 {
			t.Errorf("login: %+v", w)
		}
		session("codex", "tool")
		if w := status().Writer; !strings.Contains(w.Recent[0].Reason, "инструмент") {
			t.Errorf("tool: %+v", w)
		}
		cli("writer", "on", "--agent", "codex", "--sessions", "own")
		session("claude", "")
		if w := status().Writer; len(started()) != 4 || !strings.Contains(w.Recent[0].Reason, "нет согласия") {
			t.Errorf("another provider without consent: %+v", w)
		}
	}
}
