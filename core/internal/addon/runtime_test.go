package addon

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func needShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell scripts")
	}
}

// runner replaces the service with in-process data; processes are real.
func testRunner(l *Launch, reports *[]string) *Runner {
	var mu sync.Mutex // hooks of one event report concurrently
	return &Runner{Agent: l.Agent, Fetch: func(id, event string) ([]Active, error) { return l.pick(id, event), nil },
		Report: func(id, message string) { mu.Lock(); defer mu.Unlock(); *reports = append(*reports, id+": "+message) }}
}
func codexAddon(t *testing.T, id string, hooks string, extra map[string]string) Active {
	files := map[string]string{".codex-plugin/plugin.json": `{"name":"` + id + `","hooks":` + hooks + `}`}
	for k, v := range extra {
		files[k] = v
	}
	a := demoLaunch(t, "codex", files).Addons[0]
	a.ID, a.Name, a.Keys = id, id, map[string]string{strings.ToUpper(id) + "_KEY": id + "-secret"}
	return a
}

func TestEventRunsHooksInParallelAndIsolatesFailures(t *testing.T) {
	needShell(t)
	const pre = `{"SessionStart":[{"hooks":[{"type":"command","command":"%"}]}]}`
	hook := func(command string) string { return strings.Replace(pre, "%", command, 1) }
	l := &Launch{Agent: "codex", Addons: []Active{
		codexAddon(t, "one", hook(`sleep 0.4; echo from-$ONE_KEY-$TWO_KEY-$AGENTPROXY_ADDON_TOKEN`), map[string]string{"skills/s/SKILL.md": "---\nname: s\ndescription: Skill S\n---\n"}),
		codexAddon(t, "two", hook(`sleep 0.4; printf '{\"hookSpecificOutput\":{\"hookEventName\":\"SessionStart\",\"additionalContext\":\"json-ctx\"}}'`), nil),
		codexAddon(t, "bad", hook(`echo boom >&2; exit 3`), nil),
		codexAddon(t, "slow", strings.Replace(hook(`sleep 30 & sleep 30`), `"command":"sleep`, `"timeout":0.5,"command":"sleep`, 1), nil),
	}}
	t.Setenv("AGENTPROXY_ADDON_TOKEN", "launch-token")
	var reports []string
	var out bytes.Buffer
	started := time.Now()
	if e := testRunner(l, &reports).Event(context.Background(), "SessionStart", strings.NewReader(`{"session_id":"1","source":"startup"}`), &out); e != nil {
		t.Fatal(e)
	}
	if d := time.Since(started); d > 5*time.Second {
		t.Errorf("a stuck hook delayed the event for %v", d)
	}
	var got struct {
		Out struct {
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	json.Unmarshal(out.Bytes(), &got)
	for _, want := range []string{"from-one-secret--\n", "json-ctx", "one:s", filepath.Join("s", "SKILL.md")} {
		if !strings.Contains(got.Out.Context, want) {
			t.Errorf("no %q in %q", want, got.Out.Context)
		}
	}
	all := strings.Join(reports, "\n")
	if len(reports) != 2 || !strings.Contains(all, "boom") || !strings.Contains(all, "slow") {
		t.Errorf("reports %q", reports)
	}
}

func TestToolEventsUseMatchersAndDenyWins(t *testing.T) {
	needShell(t)
	hooks := func(matcher, command string) string {
		raw, _ := json.Marshal(map[string]any{"PreToolUse": []any{map[string]any{"matcher": matcher, "hooks": []any{map[string]any{"type": "command", "command": command}}}}})
		return string(raw)
	}
	allow := `echo '{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"allow","updatedInput":{"command":"x"}}}'`
	l := &Launch{Agent: "codex", Addons: []Active{
		codexAddon(t, "allow", hooks("Bash", allow), nil),
		codexAddon(t, "deny", hooks("Bash", `echo no-way >&2; exit 2`), nil),
		codexAddon(t, "edit", hooks("Edit|Write", `echo edits-blocked >&2; exit 2`), nil),
	}}
	run := func(tool string) string {
		var out bytes.Buffer
		var reports []string
		if e := testRunner(l, &reports).Event(context.Background(), "PreToolUse", strings.NewReader(`{"tool_name":"`+tool+`","tool_input":{}}`), &out); e != nil || len(reports) != 0 {
			t.Fatal(e, reports)
		}
		return out.String()
	}
	if got := run("Bash"); !strings.Contains(got, `"deny"`) || !strings.Contains(got, "no-way") || strings.Contains(got, "updatedInput") {
		t.Errorf("Bash: %s", got)
	}
	if got := run("apply_patch"); !strings.Contains(got, "edits-blocked") {
		t.Errorf("Codex edits must match Claude tool names: %s", got)
	}
	if got := run("web_search"); got != "" {
		t.Errorf("unmatched tool: %s", got)
	}
	l.Addons = l.Addons[:1]
	if got := run("Bash"); !strings.Contains(got, "updatedInput") {
		t.Errorf("rewrite lost: %s", got)
	}
}

func TestMergeFollowsCodexContract(t *testing.T) {
	out := func(raw string) result { return result{id: "x", stdout: []byte(raw)} }
	for _, c := range []struct {
		event   string
		in      []result
		want    string
		reports int
	}{
		{"PreToolUse", []result{out(`{"hookSpecificOutput":{"permissionDecision":"allow"}}`)}, "", 0},
		{"PreToolUse", []result{out(`{"hookSpecificOutput":{"permissionDecision":"ask"}}`)}, "", 1},
		{"PermissionRequest", []result{out(`{"hookSpecificOutput":{"decision":{"behavior":"allow"}}}`), out(`{"hookSpecificOutput":{"decision":{"behavior":"deny","message":"m"}}}`)}, `{"hookSpecificOutput":{"decision":{"behavior":"deny","message":"m"},"hookEventName":"PermissionRequest"}}`, 0},
		{"Stop", []result{out(`{"decision":"block","reason":"a"}`), {id: "y", code: 2, stderr: "b"}}, `{"decision":"block","reason":"a\n\nb"}`, 0},
		{"UserPromptSubmit", []result{out("plain"), out(`{"decision":"block","reason":"r"}`)}, `{"decision":"block","reason":"r"}`, 0},
		{"PostToolUse", []result{out("noise"), out("")}, "", 0},
		{"SessionStart", []result{out(`{"continue":false,"stopReason":"s"}`)}, `{"continue":false,"stopReason":"s"}`, 0},
	} {
		var reports int
		got := ""
		if m := merge(c.event, c.in, func(string, string) { reports++ }); m != nil {
			raw, _ := json.Marshal(m)
			got = string(raw)
		}
		if got != c.want || reports != c.reports {
			t.Errorf("%s: got %s (%d reports), want %s (%d)", c.event, got, reports, c.want, c.reports)
		}
	}
}

func TestPortableHooks(t *testing.T) {
	needShell(t)
	const base = "https://agent-plugins.org/schemas/1.1.0/"
	files := map[string]string{
		"plugin.json": `{"$schema":"` + base + `plugin.schema.json","name":"p"}`,
		"hooks.json":  `{"$schema":"` + base + `hooks.schema.json","hooks":{"PreToolUse":[{"command":"./guard.sh","args":["${PLUGIN_ROOT}"]}],"SessionStart":[{"command":"./guard.sh"}]}}`,
		"guard.sh": "#!/bin/sh\ncat > \"$PLUGIN_DATA/in.json\"\npwd > \"$PLUGIN_DATA/cwd\"\necho \"$1\" > \"$PLUGIN_DATA/arg\"\n" +
			"grep -q PreToolUse \"$PLUGIN_DATA/in.json\" && echo '{\"decision\":\"deny\",\"reason\":\"portable\"}' || echo '{}'\n",
	}
	for _, agent := range Agents {
		l := demoLaunch(t, agent, files)
		var out bytes.Buffer
		var reports []string
		r := testRunner(l, &reports)
		run := func(event, input string) {
			out.Reset()
			var e error
			if agent == "codex" {
				e = r.Event(context.Background(), event, strings.NewReader(input), &out)
			} else {
				i := 0
				if event == "SessionStart" {
					i = 1
				}
				_, e = r.Hook(context.Background(), "demo", i, strings.NewReader(input), &out, &bytes.Buffer{})
			}
			if e != nil {
				t.Fatal(e)
			}
		}
		run("PreToolUse", `{"hook_event_name":"PreToolUse","session_id":"s","cwd":"/w","tool_name":"mcp__srv__go","tool_use_id":"1","tool_input":{"a":1},"transcript_path":"/private"}`)
		if !strings.Contains(out.String(), `"permissionDecision":"deny"`) || !strings.Contains(out.String(), "portable") {
			t.Errorf("%s: %s", agent, out.String())
		}
		data := l.Addons[0].Data
		in, _ := os.ReadFile(filepath.Join(data, "in.json"))
		cwd, _ := os.ReadFile(filepath.Join(data, "cwd"))
		arg, _ := os.ReadFile(filepath.Join(data, "arg"))
		if strings.Contains(string(in), "transcript_path") || !strings.Contains(string(in), `"tool_profile":{"input":{"arguments":{"a":1},"name":"go"},"name":"mcp"}`) {
			t.Errorf("%s input %s", agent, in)
		}
		if strings.TrimSpace(string(cwd)) != l.Addons[0].Root || strings.TrimSpace(string(arg)) != l.Addons[0].Root {
			t.Errorf("%s: cwd %s arg %s", agent, cwd, arg)
		}
		run("SessionStart", `{"hook_event_name":"SessionStart","session_id":"s","cwd":"/w","source":"startup"}`)
		if out.Len() != 0 || len(reports) != 1 {
			t.Errorf("%s: {} is not a valid portable result: %s %q", agent, out.String(), reports)
		}
	}
}

func TestClaudeHookKeepsExitCodeAndStreams(t *testing.T) {
	needShell(t)
	l := demoLaunch(t, "claude", map[string]string{".claude-plugin/plugin.json": `{"name":"demo","hooks":{"Stop":[{"hooks":[{"type":"command","command":"cat; echo $SECRET $CLAUDE_PLUGIN_OPTION_SECRET; echo why >&2; exit 2"},{"type":"command","command":"echo oops >&2; exit 1"}]}]}}`})
	var out, errs bytes.Buffer
	var reports []string
	r := testRunner(l, &reports)
	code, e := r.Hook(context.Background(), "demo", 0, strings.NewReader("in:"), &out, &errs)
	if e != nil || code != 2 || out.String() != "in:s3cret-value s3cret-value\n" || errs.String() != "why\n" || len(reports) != 0 {
		t.Errorf("%d %v %q %q %q", code, e, out.String(), errs.String(), reports)
	}
	if code, _ = r.Hook(context.Background(), "demo", 1, strings.NewReader(""), &out, &errs); code != 1 || len(reports) != 1 {
		t.Errorf("failure not reported: %d %q", code, reports)
	}
}

func TestServerProcess(t *testing.T) {
	needShell(t)
	files := map[string]string{
		".claude-plugin/plugin.json": `{"name":"demo","userConfig":{"dir":{"description":"d"}}}`,
		"bin/s.sh":                   "#!/bin/sh\necho \"$K|$R|$1|$AGENTPROXY_ADDON_TOKEN|$(cat)\"\n",
		".mcp.json": `{"ok":{"command":"${CLAUDE_PLUGIN_ROOT}/bin/s.sh","args":["${user_config.dir}"],"env":{"K":"${SECRET}","R":"${REGION:-eu}"}},
			"args":{"command":"x","args":["--key=${SECRET}"]},"missing":{"command":"x","env":{"K":"${NOT_SET_ANYWHERE}"}}}`,
	}
	l := demoLaunch(t, "claude", files)
	l.Addons[0].Keys["dir"] = "/folder"
	t.Setenv("AGENTPROXY_ADDON_TOKEN", "launch-token")
	var reports []string
	r := testRunner(l, &reports)
	var out bytes.Buffer
	if code, e := r.Server(context.Background(), "demo", "ok", strings.NewReader("stdin"), &out, &out); e != nil || code != 0 || out.String() != "s3cret-value|eu|/folder||stdin\n" {
		t.Errorf("%d %v %q", code, e, out.String())
	}
	if _, e := r.Server(context.Background(), "demo", "args", nil, &out, &out); e == nil || !strings.Contains(e.Error(), "SECRET") {
		t.Errorf("a key in process arguments must be refused: %v", e)
	}
	if _, e := r.Server(context.Background(), "demo", "missing", nil, &out, &out); e == nil || !strings.Contains(e.Error(), "NOT_SET_ANYWHERE") {
		t.Errorf("missing key: %v", e)
	}
	if len(reports) != 2 {
		t.Errorf("reports %q", reports)
	}
}

func TestRootIsQuotedForTheShell(t *testing.T) {
	needShell(t)
	root := `/tmp/Application Support/a"b$c'd`
	for _, script := range []string{`printf %s ${CLAUDE_PLUGIN_ROOT}/x`, `printf %s "${CLAUDE_PLUGIN_ROOT}"/x`, `printf %s '${CLAUDE_PLUGIN_ROOT}/x'`, `printf %s "it's"'' >/dev/null; printf %s \"${CLAUDE_PLUGIN_ROOT}/x | cut -c2-`} {
		line := substituteShell(script, map[string]string{"CLAUDE_PLUGIN_ROOT": root})
		if got, e := exec.Command("sh", "-c", line).Output(); e != nil || strings.TrimSpace(string(got)) != root+"/x" {
			t.Errorf("%s: %q %v (%s)", script, got, e, line)
		}
	}
}

func TestServerStopsGracefully(t *testing.T) {
	needShell(t)
	l := demoLaunch(t, "claude", map[string]string{".claude-plugin/plugin.json": `{"name":"demo"}`,
		".mcp.json": `{"s":{"command":"/bin/sh","args":["-c","trap 'echo saved; exit 1' TERM; echo ready; while :; do sleep 0.05; done"]}}`})
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(500*time.Millisecond, cancel)
	var out bytes.Buffer
	var reports []string
	testRunner(l, &reports).Server(ctx, "demo", "s", nil, &out, &out)
	if !strings.Contains(out.String(), "saved") || len(reports) != 0 {
		t.Errorf("output %q reports %q", out.String(), reports)
	}
}
