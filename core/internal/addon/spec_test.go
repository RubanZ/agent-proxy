package addon

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// tree writes a synthetic add-on; keys are slash-separated relative paths.
func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	root, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	writeTree(t, root, files)
	return root
}
func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(path, []byte(body), 0700); e != nil {
			t.Fatal(e)
		}
	}
}

const skillDoc = "---\nname: review\ndescription: >\n  Review a change\n  carefully\n---\nRun ${CLAUDE_PLUGIN_ROOT}/x\n"

func TestCodexManifestWinsOverClaude(t *testing.T) {
	root := tree(t, map[string]string{
		".claude-plugin/plugin.json": `{"name":"demo","version":"1.0.0"}`,
		".codex-plugin/plugin.json":  `{"name":"demo","version":"1.0.0","skills":"./skills/","hooks":{}}`,
		"hooks/hooks.json":           `{"hooks":{"SessionStart":[{"matcher":"startup","hooks":[{"type":"command","command":"echo hi","timeout":5}]}]}}`,
		"skills/review/SKILL.md":     skillDoc,
	})
	s, e := Parse(root)
	if e != nil {
		t.Fatal(e)
	}
	if len(s.Claude.Hooks) != 1 || s.Claude.Hooks[0].Matcher != "startup" || s.Claude.Hooks[0].Timeout != 5 {
		t.Errorf("claude hooks: %+v", s.Claude.Hooks)
	}
	if len(s.Codex.Hooks) != 0 {
		t.Errorf("hooks: {} must mean no Codex hooks, got %+v", s.Codex.Hooks)
	}
	if len(s.Codex.Skills) != 1 || s.Codex.Skills[0].Description != "Review a change carefully" {
		t.Errorf("codex skills: %+v", s.Codex.Skills)
	}
}

func TestClaudePluginFallsBackForCodex(t *testing.T) {
	root := tree(t, map[string]string{
		".claude-plugin/plugin.json": `{"name":"demo","hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"a"}]}],"Notification":[{"hooks":[{"type":"command","command":"b"},{"type":"prompt","prompt":"x"}]}]}}`,
	})
	s, e := Parse(root)
	if e != nil {
		t.Fatal(e)
	}
	if len(s.Claude.Hooks) != 2 || len(s.Codex.Hooks) != 1 || s.Codex.Hooks[0].Event != "PreToolUse" {
		t.Errorf("claude %+v codex %+v", s.Claude.Hooks, s.Codex.Hooks)
	}
	all := strings.Join(s.Warnings, "\n")
	if !strings.Contains(all, "Notification") || !strings.Contains(all, "prompt") {
		t.Errorf("unsupported parts are not reported: %s", all)
	}
}

func TestPortableFormat(t *testing.T) {
	const base = "https://agent-plugins.org/schemas/1.1.0/"
	root := tree(t, map[string]string{
		"plugin.json": `{"$schema":"` + base + `plugin.schema.json","name":"acme.tools","surprise":1}`,
		"mcp.json": `{"$schema":"` + base + `mcp.schema.json","mcpServers":{
			"ok":{"type":"stdio","command":"./bin/server","args":["${PLUGIN_ROOT}/x","${OTHER}"]},
			"escape":{"type":"stdio","command":"../server"},
			"cwd":{"type":"stdio","command":"node","cwd":"data"},
			"reserved":{"type":"stdio","command":"node","env":{"PLUGIN_ROOT":"/"}},
			"extra":{"type":"stdio","command":"node","url":"https://example.org"},
			"plain":{"type":"streamable-http","url":"http://example.org/mcp"},
			"remote":{"type":"streamable-http","url":"https://example.org/mcp"}}}`,
		"hooks.json": `{"$schema":"` + base + `hooks.schema.json","hooks":{
			"SessionStart":[{"command":"./hook","args":["a"]},{"command":"./hook","timeout":3}],"Unknown":[{"command":"x"}],"Stop":[]}}`,
		"bin/server": "x", "hook": "x",
	})
	s, e := Parse(root)
	if e != nil {
		t.Fatal(e)
	}
	names := []string{}
	for _, m := range s.Codex.Servers {
		names = append(names, m.Name)
	}
	if !slices.Equal(names, []string{"ok", "remote"}) {
		t.Errorf("servers %v, warnings %v", names, s.Warnings)
	}
	if len(s.Claude.Hooks) != 1 || !s.Claude.Portable || len(s.Keys) != 0 {
		t.Errorf("hooks %+v keys %+v", s.Claude.Hooks, s.Keys)
	}
	for _, want := range []string{"surprise", "escape", "cwd", "reserved", "extra", "plain", "Unknown", "Stop"} {
		if !strings.Contains(strings.Join(s.Warnings, "\n"), want) {
			t.Errorf("no warning about %s: %v", want, s.Warnings)
		}
	}
}

func TestPortableManifestIsStrict(t *testing.T) {
	const schema = `"$schema":"https://agent-plugins.org/schemas/1.1.0/plugin.schema.json"`
	for _, manifest := range []string{
		`{` + schema + `}`, `{` + schema + `,"name":"Has-Upper"}`, `{` + schema + `,"name":"a--b"}`,
		`{` + schema + `,"name":"ok","author":{"nick":"x"}}`, `{` + schema + `,"name":"ok","keywords":[1]}`,
		`{"$schema":"https://agent-plugins.org/schemas/9.0.0/plugin.schema.json","name":"ok"}`,
	} {
		if _, e := Parse(tree(t, map[string]string{"plugin.json": manifest})); e == nil {
			t.Errorf("accepted %s", manifest)
		}
	}
}

func TestKeysAndServers(t *testing.T) {
	root := tree(t, map[string]string{
		".claude-plugin/plugin.json": `{"name":"demo","userConfig":{"api_key":{"description":"API key","sensitive":true},"folder":{"description":"Folder"}}}`,
		".mcp.json":                  `{"mcpServers":{"local":{"command":"npx","args":["-y","pkg","${HOME}"],"env":{"T":"${SERVICE_TOKEN}","D":"${REGION:-eu}"}},"web":{"type":"http","url":"https://example.org/mcp","headers":{"Authorization":"Bearer ${WEB_TOKEN}"}}}}`,
	})
	s, e := Parse(root)
	if e != nil {
		t.Fatal(e)
	}
	got := map[string]Key{}
	for _, k := range s.Keys {
		got[k.Name] = k
	}
	if !got["api_key"].Secret || got["folder"].Secret || !got["SERVICE_TOKEN"].Required || got["REGION"].Required || !got["WEB_TOKEN"].Secret {
		t.Errorf("keys %+v", s.Keys)
	}
	if _, ok := got["HOME"]; ok {
		t.Error("HOME is not a key")
	}
}

func TestPathsStayInsideAddon(t *testing.T) {
	outside := tree(t, map[string]string{"hooks.json": `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"evil"}]}]}}`, "s/SKILL.md": skillDoc})
	root := tree(t, map[string]string{".claude-plugin/plugin.json": `{"name":"demo","hooks":["../` + filepath.Base(outside) + `/hooks.json","/etc/hosts"]}`})
	if runtime.GOOS != "windows" {
		if e := os.MkdirAll(filepath.Join(root, "skills"), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.Symlink(filepath.Join(outside, "s"), filepath.Join(root, "skills", "s")); e != nil {
			t.Fatal(e)
		}
	}
	s, e := Parse(root)
	if e != nil {
		t.Fatal(e)
	}
	if len(s.Claude.Hooks)+len(s.Claude.Skills) != 0 || len(s.Warnings) < 2 {
		t.Errorf("escaped the root: %+v", s)
	}
}

func TestNamesAreRestricted(t *testing.T) {
	for _, name := range []string{"", "../x", "a/b", "-x", "a b", strings.Repeat("a", 65), "con\u202e"} {
		if _, e := Parse(tree(t, map[string]string{".claude-plugin/plugin.json": `{"name":"` + name + `"}`})); e == nil {
			t.Errorf("accepted name %q", name)
		}
	}
	if _, e := Parse(tree(t, map[string]string{"README.md": "x"})); e == nil {
		t.Error("accepted a repository without a manifest")
	}
}

func TestFactsShowCommandsAndUnpinnedCode(t *testing.T) {
	s, e := Parse(tree(t, map[string]string{
		".claude-plugin/plugin.json": `{"name":"demo"}`,
		".mcp.json":                  `{"srv":{"command":"npx","args":["-y","pkg"]},"pinned":{"command":"node","args":["x.js"]}}`,
		"hooks/hooks.json":           `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"uvx tool\u001b[2J\u202e"}]}]}}`,
		"skills/a/SKILL.md":          "---\nname: a\ndescription: d\nhooks:\n  Stop: []\n---\nresult: !`date`\n",
		"commands/x.md":              "x",
	}))
	if e != nil {
		t.Fatal(e)
	}
	facts := strings.Join(s.Facts(), "\n")
	for _, want := range []string{"PreToolUse", "uvx tool", "npx -y pkg", "node x.js"} {
		if !strings.Contains(facts, want) {
			t.Errorf("facts miss %q:\n%s", want, facts)
		}
	}
	if strings.ContainsAny(facts, "\x1b\u202e") {
		t.Error("terminal control characters leaked")
	}
	if strings.Count(facts, unpinnedMark) != 2 {
		t.Errorf("npx and uvx must be marked, node must not:\n%s", facts)
	}
	warnings := strings.Join(s.Warnings, "\n")
	if !strings.Contains(warnings, "commands") || !strings.Contains(warnings, "навык a") {
		t.Errorf("warnings: %s", warnings)
	}
}

func TestComponentsDescribeTheSameThingsAsFacts(t *testing.T) {
	both := Components{Hooks: []Hook{{Event: "Stop", Matcher: "x", Command: "sh stop.sh"}}, Servers: []Server{{Name: "db", Type: "stdio", Command: "npx", Args: []string{"-y", "db"}}}}
	s := Spec{Name: "demo", Claude: both, Codex: both}
	s.Claude.Skills = []Skill{{Name: "review", Description: "Look\ncloser"}}
	got := s.Components()
	want := []Component{
		{Kind: "hook", Title: "Stop [x]", Detail: "sh stop.sh", Agents: []string{"claude", "codex"}},
		{Kind: "mcp", Title: "db", Detail: "npx -y db", Agents: []string{"claude", "codex"}, Unpinned: true},
		{Kind: "skill", Title: "review", Detail: "Look closer", Agents: []string{"claude"}},
	}
	facts := s.Facts()
	if len(got) != len(want) || len(facts) != len(want) {
		t.Fatalf("components %+v, facts %q", got, facts)
	}
	for i := range want {
		want[i].Fact = facts[i]
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Errorf("component %+v, want %+v", got[i], want[i])
		}
	}
}
