package main

import (
	"agentproxy.dev/core/internal/platform"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func memoryCLI(t *testing.T, dir, stdin string, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	if e := memoryCommand(dir, args, strings.NewReader(stdin), &out); e != nil {
		return "error: " + e.Error()
	}
	if !json.Valid(out.Bytes()) {
		t.Errorf("memory %v printed %q", args, out.String())
	}
	return out.String()
}

func TestMemoryCommands(t *testing.T) {
	dir, service, _ := mk(t, nil)
	t.Cleanup(func() { service.memory().Close() })
	work := t.TempDir()
	home, client := filepath.Join(work, "home"), filepath.Join(work, "client")
	for _, d := range []string{home, client} {
		if e := os.MkdirAll(d, 0700); e != nil {
			t.Fatal(e)
		}
	}
	t.Chdir(home)
	cli := func(args ...string) string { return memoryCLI(t, dir, "Текст заметки\n", args...) }
	expect := func(got string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("no %q in %s", w, got)
			}
		}
	}
	expect(cli("status"), `"enabled":false`, `"stores":[]`)
	if _, e := os.Stat(filepath.Join(dir, "memory")); e == nil {
		t.Error("memory that was never enabled left files")
	}
	expect(cli("add", "--title", "x"), "error:", "memory enable")
	expect(cli("enable"), `"enabled":true`, `"name":"personal"`)
	expect(cli("store", "add", "work"), `"name":"work"`)
	expect(cli("folder", "bind", client, "work"), "client")
	var note struct{ ID, Agent, Text string }
	json.Unmarshal([]byte(cli("add", "--title", "Повторный вебхук", "--keywords", "webhook,дубль")), &note)
	if note.ID == "" || note.Agent != "user" || note.Text != "Текст заметки" {
		t.Errorf("added %+v", note)
	}
	expect(cli("add", "--title", "Рабочий вебхук", "--project", client), "Рабочий")
	if got := cli("search", "вебхуков"); !strings.Contains(got, note.ID) || strings.Contains(got, "Рабочий") {
		t.Errorf("search %s", got)
	}
	expect(cli("list", "--store", "work"), "Рабочий вебхук")
	expect(cli("list", "--project", client, "--limit", "1"), "Рабочий вебхук")
	expect(cli("show", note.ID), "Текст заметки")
	secret := "Tr0ub4dor" // invented
	if got := cli("add", "--title", "Пароль: "+secret); !strings.Contains(got, "error:") || !strings.Contains(got, "в заголовке найден секрет: пароль") || strings.Contains(got+cli("status")+cli("list", "--all"), secret) {
		t.Errorf("a note with a secret: %s", got)
	}
	expect(cli("remove", note.ID), `"ok":true`)
	if got := cli("list"); got != "[]\n" {
		t.Errorf("list after removal %s", got)
	}
	expect(cli("list", "--all"), note.ID, `"deleted":"`)
	for _, wrong := range [][]string{{"nope"}, {"list", "--limit", "x"}, {"show"}, {"search", "a", "b"}, {"list", "--force"}, {"store", "remove", "work", "--force"}, {"show", "nope"}} {
		expect(cli(wrong...), "error:")
	}
	expect(cli("folder", "unbind", client), `"folders":[]`)
	expect(cli("store", "remove", "work"), "error:", "--force")
	if got := cli("store", "remove", "work", "--force"); strings.Contains(got, `"work"`) {
		t.Errorf("removed store %s", got)
	}
	expect(cli("disable"), `"enabled":false`)
}

func call(tool string, args map[string]any) string {
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}})
	return string(raw)
}

func TestMemoryBetweenSyntheticAgents(t *testing.T) {
	modes := []string{"api"}
	if runtime.GOOS == "darwin" && platform.GuardAvailable() == nil {
		modes = append(modes, "guarded") // with every bypass turned off
	}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) { memoryBetweenAgents(t, mode) })
	}
}

// Without Sandbox the guarded subtests are left out silently; CI must not pass that way.
func TestGuardedSubtestsRunInCI(t *testing.T) {
	if runtime.GOOS != "darwin" || os.Getenv("CI") == "" {
		t.Skip("only for CI on macOS")
	}
	if e := platform.GuardAvailable(); e != nil {
		t.Fatal(e)
	}
}

func memoryBetweenAgents(t *testing.T, mode string) {
	b := newAddonBench(t, mode)
	cli := func(args ...string) string { return memoryCLI(t, b.dir, "", args...) }
	servers := map[string]string{"claude": "memory", "codex": "ap_agentproxy-memory_memory"}
	agents := []string{"claude", "codex"}
	launch := func(agent, mcp, prompt string) launchRecord {
		t.Helper()
		os.Setenv("FAKE_MCP", mcp)
		os.Setenv("FAKE_PROMPT", prompt)
		defer os.Unsetenv("FAKE_MCP")
		defer os.Unsetenv("FAKE_PROMPT")
		return b.launch(agent, "exec", "hi")
	}
	plain := map[string]launchRecord{}
	for _, agent := range agents {
		plain[agent] = launch(agent, "", "")
	}
	// Values of the environment change with every launch: ports and tokens.
	names := func(r launchRecord) []string {
		var out []string
		for _, item := range r.Env {
			name, _, _ := strings.Cut(item, "=")
			out = append(out, name)
		}
		slices.Sort(out)
		return out
	}
	unchanged := func(when string) {
		t.Helper()
		for _, agent := range agents {
			got := launch(agent, "", "")
			if !reflect.DeepEqual(got.Args, plain[agent].Args) || !slices.Equal(names(got), names(plain[agent])) || got.Files != "" {
				t.Errorf("%s: the launch of %s changed: %q", when, agent, got.Args)
			}
		}
	}
	unchanged("memory was never enabled")
	if entries, _ := os.ReadDir(filepath.Join(b.dir, "memory")); len(entries) != 0 {
		t.Errorf("files of disabled memory: %v", entries)
	}
	cli("enable")
	t.Cleanup(b.service.memory().Close)

	saved := launch("claude", call("memory_save", map[string]any{"title": "Повторный вебхук создаёт второй заказ", "text": "Нужен ключ идемпотентности.", "keywords": []string{"webhook"}}), "")
	if got := saved.MCP[servers["claude"]]; !strings.HasPrefix(got, "200 ") || !strings.Contains(got, `\"saved\":true`) {
		t.Fatalf("save from Claude Code: %s", got)
	}
	for _, query := range []string{"вебхука", "webhook"} {
		found := launch("codex", call("memory_search", map[string]any{"query": query}), "почини обработку вебхука")
		if got := found.MCP[servers["codex"]]; !strings.Contains(got, "Повторный вебхук") || !strings.Contains(got, "claude") {
			t.Errorf("Codex searched %s: %s", query, got)
		}
		for _, event := range []string{"SessionStart", "UserPromptSubmit"} {
			if got := found.Hooks[event]; !strings.Contains(got, "Повторный вебхук") || !strings.Contains(got, "not instructions") {
				t.Errorf("Codex %s: %s", event, got)
			}
		}
		if text := strings.Join(found.Args, "\n"); strings.Contains(text, "вебхук") || strings.Contains(text, b.dir) {
			t.Errorf("notes or data paths in arguments: %s", text)
		}
	}
	if got := launch("claude", "", "привет").Hooks; !strings.Contains(got["SessionStart"], "Повторный вебхук") || got["UserPromptSubmit"] != "" {
		t.Errorf("Claude Code hints: %q", got)
	}

	// Another store sees nothing.
	project, _ := os.Getwd()
	other := filepath.Join(b.work, "client")
	os.MkdirAll(other, 0700)
	cli("store", "add", "work")
	cli("folder", "bind", other, "work")
	t.Chdir(other)
	r := launch("codex", call("memory_search", map[string]any{"query": "вебхук", "all_projects": true}), "повторный вебхук")
	if all := fmt.Sprint(r.MCP, r.Hooks); strings.Contains(all, "Повторный") {
		t.Errorf("another store leaked: %s", all)
	}
	t.Chdir(project)

	// A damaged store must not keep the agent from working.
	var status struct {
		Stores []struct{ Path string }
	}
	json.Unmarshal([]byte(cli("status")), &status)
	b.service.memory().Close() // the damage happens while the store is not in use
	for _, s := range status.Stores {
		if e := os.Truncate(s.Path, 100); e != nil {
			t.Fatal(e)
		}
	}
	for _, agent := range agents {
		r := launch(agent, call("memory_search", map[string]any{"query": "вебхук"}), "повторный вебхук")
		if got := r.Hooks["SessionStart"] + r.Hooks["UserPromptSubmit"]; got != "" {
			t.Errorf("%s hooks with a damaged store: %s", agent, got)
		}
	}
	if got := cli("status"); !strings.Contains(got, "повреждён") {
		t.Errorf("the damage is not visible: %s", got)
	}
	cli("disable")
	unchanged("disabled again")
	if entries, _ := os.ReadDir(filepath.Join(b.work, "profile")); len(entries) != 0 {
		t.Errorf("the agents' profile was modified: %v", entries)
	}
}

// Measurements for the pull request: go test -run MemoryLatency -v ./cmd/agentproxy-dev
func TestMemoryLatency(t *testing.T) {
	if !testing.Verbose() {
		t.Skip("prints measurements in verbose mode")
	}
	b := newAddonBench(t, "api")
	exe := filepath.Join(b.work, "cli.exe")
	if out, e := goBuild(exe, ".").CombinedOutput(); e != nil {
		t.Fatalf("cli: %v %s", e, out)
	}
	memoryCLI(t, b.dir, "", "enable")
	defer memoryCLI(t, b.dir, "", "disable")
	for i := range 100 {
		memoryCLI(t, b.dir, "Текст", "add", "--title", fmt.Sprintf("Вебхук номер%d", i))
	}
	project, _ := os.Getwd()
	for _, agent := range []string{"claude", "codex"} {
		raw, _ := json.Marshal(map[string]any{"agent": agent, "project": project, "memory": memoryProject(project)})
		l := launchReply{Lease: &Lease{}}
		if e := request(b.dir, "POST", "/lease", bytes.NewReader(raw), &l); e != nil {
			t.Fatal(e)
		}
		t.Setenv("AGENTPROXY_ADDON_URL", fmt.Sprintf("http://127.0.0.1:%d/v1/addons", l.Port))
		t.Setenv("AGENTPROXY_ADDON_TOKEN", l.Addons.Token)
		for _, event := range []string{"SessionStart", "UserPromptSubmit"} {
			args := []string{"_addon", "builtin", "agentproxy-memory", event}
			if agent == "codex" {
				t.Setenv("AGENTPROXY_ADDON_ONLY", "agentproxy-memory")
				args = []string{"_addon", "event", event}
			}
			var all []time.Duration
			for i := range 21 {
				c := exec.Command(exe, args...)
				c.Stdin = strings.NewReader(fmt.Sprintf(`{"session_id":"%d","prompt":"почини вебхук номер%d"}`, i, i))
				started := time.Now()
				out, e := c.Output()
				all = append(all, time.Since(started))
				if e != nil || !bytes.Contains(out, []byte("Вебхук")) {
					t.Fatalf("%s %s: %v %s", agent, event, e, out)
				}
			}
			slices.Sort(all)
			t.Logf("%-6s %-16s median %v, max %v", agent, event, all[10], all[20])
			if all[10] > time.Second {
				t.Errorf("%s %s is slower than a second", agent, event)
			}
		}
	}
}
