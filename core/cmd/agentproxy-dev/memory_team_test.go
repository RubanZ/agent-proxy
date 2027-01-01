package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// teamRepo is a bare repository on the disk instead of a Git server.
func teamRepo(t *testing.T) (dir, address string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "team.git")
	gitAs(t, "Анна Ким", "")
	runGit(t, "", "init", "-q", "--bare", "-b", "main", dir)
	address = filepath.ToSlash(dir)
	if !strings.HasPrefix(address, "/") {
		address = "/" + address
	}
	return dir, "file://" + address
}

// gitAs sets the Git user of the next commands and more settings of this user.
func gitAs(t *testing.T, name, more string) {
	t.Helper()
	config := filepath.Join(t.TempDir(), "gitconfig")
	if e := os.WriteFile(config, []byte("[user]\n\tname = "+name+"\n\temail = someone@example.org\n"+more), 0600); e != nil {
		t.Fatal(e)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
}
func runGit(t *testing.T, folder string, args ...string) string {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = folder
	out, e := c.CombinedOutput()
	if e != nil {
		t.Fatalf("git %v: %v %s", args, e, out)
	}
	return strings.TrimSpace(string(out))
}

// clone makes a working copy of a project with the address git.example.org/team/<name>.
func clone(t *testing.T, folder, name string) string {
	t.Helper()
	if e := os.MkdirAll(folder, 0700); e != nil {
		t.Fatal(e)
	}
	runGit(t, folder, "init", "-q")
	runGit(t, folder, "remote", "add", "origin", "git@git.example.org:team/"+name+".git")
	return folder
}

type publication struct {
	File, Hash, Commit, Visibility, PushURL, GitAuthor string
	Blocked, Published                                 bool
	Findings                                           []struct {
		Level, Kind          string
		Line, Column, Length int
	}
}

func parse[T any](t *testing.T, raw string) (v T) {
	t.Helper()
	if e := json.Unmarshal([]byte(raw), &v); e != nil {
		t.Fatalf("%v: %s", e, raw)
	}
	return
}

func TestTeamCommands(t *testing.T) {
	t.Setenv("AGENTPROXY_DEV_MANAGED", "") // the tests themselves may run in a session
	bare, address := teamRepo(t)
	app, other, plain := clone(t, filepath.Join(t.TempDir(), "app"), "app"), clone(t, filepath.Join(t.TempDir(), "other"), "other"), t.TempDir()
	t.Chdir(app)
	// Two colleagues are two services with their own data.
	annaDir, anna, _ := mk(t, nil)
	t.Cleanup(func() { anna.memory().Close() })
	borisDir, boris, _ := mk(t, nil)
	t.Cleanup(func() { boris.memory().Close() })
	var dir, text string
	cli := func(args ...string) string { t.Helper(); return memoryCLI(t, dir, text, args...) }
	expect := func(got string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("no %q in %s", w, got)
			}
		}
	}

	dir = annaDir
	expect(cli("enable"), `"teams":[]`, `"words":[]`)
	expect(cli("team", "add", "team", "https://me:"+"pw@example.org/a"), "error:")
	expect(cli("team", "add", "team", address, "--branch", "main"), `"name":"team"`, `"branch":"main"`, `"projects":[]`, `"visibility":"unknown"`, `"rejected":[]`)
	text = "Пишите на help@example.org, проект Ромашка."
	type note struct{ ID string }
	n := parse[note](t, cli("add", "--title", "Повторный вебхук", "--keywords", "webhook"))

	// The project is not in the list yet.
	d := parse[publication](t, cli("publish", n.ID, "--store", "team"))
	if !d.Blocked || d.Hash != "" || len(d.Findings) == 0 || !strings.Contains(d.Findings[0].Kind, "проект не разрешён") || d.Findings[0].Line == 0 {
		t.Errorf("a project outside the list: %+v", d)
	}
	expect(cli("team", "allow", "team", "--project", plain), "error:", "адреса Git")
	expect(cli("team", "allow", "team"), `"projects":["git.example.org/team/app"]`)
	expect(cli("team", "allow", "team", "https://git.example.org/team/other"), `"git.example.org/team/other"`)
	expect(cli("team", "deny", "team", "--project", other), `"projects":["git.example.org/team/app"]`)
	expect(cli("words", "add", "ромашка"), `"words":["ромашка"]`)

	d = parse[publication](t, cli("publish", n.ID, "--store", "team"))
	kinds := ""
	for _, f := range d.Findings {
		kinds += f.Level + " " + f.Kind + "; "
	}
	if d.Blocked || d.Hash == "" || d.Published || !strings.Contains(d.File, text) || d.PushURL != address || d.GitAuthor != "Анна Ким <someone@example.org>" {
		t.Errorf("draft %+v", d)
	}
	expect(kinds, "warning почта", "warning слово из вашего списка")
	confirm := []string{"publish", n.ID, "--store", "team", "--confirm", d.Hash, "--accept-warnings"}
	expect(cli(confirm[:6]...), "error:", "не отправлена", "--accept-warnings")
	expect(cli("publish", n.ID, "--store", "team", "--confirm", strings.Repeat("0", 64), "--accept-warnings"), "error:", "не отправлена")
	t.Setenv("AGENTPROXY_DEV_MANAGED", "1")
	expect(cli(confirm...), "error:", "сессии агента")
	expect(cli("retract", n.ID, "--store", "team", "--confirm", d.Hash), "error:", "сессии агента")
	t.Setenv("AGENTPROXY_DEV_MANAGED", "")
	if got := runGit(t, bare, "for-each-ref"); got != "" {
		t.Fatalf("sent without consent: %s", got)
	}
	for range 2 { // the second time nothing is sent
		sent := parse[publication](t, cli(confirm...))
		if !sent.Published || sent.Commit != runGit(t, bare, "rev-parse", "main") || sent.File != d.File {
			t.Errorf("sent %+v", sent)
		}
	}
	if got := runGit(t, bare, "show", "main:notes/"+n.ID+".md"); got != strings.TrimSpace(d.File) {
		t.Errorf("the repository holds %s", got)
	}

	gitAs(t, "Борис", "")
	dir = borisDir
	cli("enable")
	expect(cli("team", "add", "общая", address), `"name":"общая"`, `"notes":1`)
	if got := cli("search", "вебхука"); got != "[]\n" {
		t.Errorf("a project outside the list finds %s", got)
	}
	expect(cli("search", "вебхука", "--store", "общая"), n.ID)
	cli("team", "allow", "общая")
	expect(cli("search", "вебхука"), n.ID, `"author":"Анна Ким"`, `"store":"общая"`, `"created":"20`)
	expect(cli("list"), n.ID)
	expect(cli("show", n.ID), text, `"author":"Анна Ким"`)
	expect(cli("remove", n.ID), "error:", "memory retract")

	// Anna takes the note back.
	gitAs(t, "Анна Ким", "")
	dir = annaDir
	d = parse[publication](t, cli("retract", n.ID, "--store", "team"))
	if d.Hash == "" || strings.Contains(d.File, "вебхук") {
		t.Errorf("retraction %+v", d)
	}
	if sent := parse[publication](t, cli("retract", n.ID, "--store", "team", "--confirm", d.Hash, "--accept-warnings")); !sent.Published {
		t.Errorf("retracted %+v", sent)
	}
	dir = borisDir
	expect(cli("team", "sync"), `"notes":0`)
	if got := cli("search", "вебхука"); got != "[]\n" {
		t.Errorf("a retracted note is found: %s", got)
	}
	if e := os.Rename(bare, bare+".gone"); e != nil {
		t.Fatal(e)
	}
	expect(cli("team", "sync", "общая"), "error:", "общая")
	expect(cli("status"), `"error":"git:`)
	expect(cli("team", "remove", "общая"), `"teams":[]`)
	expect(cli("words", "remove", "нет такого"), "error:")
	for _, wrong := range [][]string{{"team"}, {"team", "add", "x"}, {"team", "allow"}, {"team", "nope", "x"}, {"publish"}, {"publish", n.ID}, {"publish", n.ID, "--store", "нет"}, {"publish", n.ID, "--store", "x", "--force"},
		{"publish", n.ID, "--store", "x", "--confirm", ""}, {"retract", n.ID}, {"retract", n.ID, "--store", "x", "--replaces", "y"}, {"words", "add"}, {"list", "--accept-warnings"}} {
		expect(cli(wrong...), "error:")
	}
}

// An agent that AgentProxy has started finds the note of a colleague, cannot confirm a
// publication and does not wait for a silent repository.
func TestTeamMemoryInAgentSession(t *testing.T) {
	b := newAddonBench(t, "api")
	exe := filepath.Join(b.work, "cli.exe")
	if out, e := goBuild(exe, ".").CombinedOutput(); e != nil {
		t.Fatalf("cli: %v %s", e, out)
	}
	bare, address := teamRepo(t)
	project, _ := os.Getwd()
	clone(t, project, "app")
	share := func(dir, title string) []string {
		t.Helper()
		memoryCLI(t, dir, "", "enable")
		memoryCLI(t, dir, "", "team", "add", "team", address)
		memoryCLI(t, dir, "", "team", "allow", "team")
		n := parse[struct{ ID string }](t, memoryCLI(t, dir, "Нужен ключ идемпотентности.", "add", "--title", title))
		d := parse[publication](t, memoryCLI(t, dir, "", "publish", n.ID, "--store", "team"))
		return []string{"publish", n.ID, "--store", "team", "--confirm", d.Hash, "--accept-warnings"}
	}
	borisDir, boris, _ := mk(t, nil)
	t.Cleanup(func() { boris.memory().Close() })
	gitAs(t, "Борис", "")
	if sent := parse[publication](t, memoryCLI(t, borisDir, "", share(borisDir, "Повторный вебхук")...)); !sent.Published {
		t.Fatalf("sent %+v", sent)
	}
	gitAs(t, "Анна Ким", "")
	t.Cleanup(func() { b.service.memory().Close() })
	confirm := share(b.dir, "Заметка Анны")

	before := runGit(t, bare, "rev-parse", "main")
	command, _ := json.Marshal(append([]string{exe, "--data-dir", b.dir, "memory"}, confirm...))
	t.Setenv("FAKE_RUN", string(command))
	t.Setenv("FAKE_MCP", call("memory_search", map[string]any{"query": "вебхука"}))
	t.Setenv("FAKE_PROMPT", "почини обработку вебхука")
	check := func(when string) {
		t.Helper()
		for agent, server := range map[string]string{"claude": "memory", "codex": "ap_agentproxy-memory_memory"} {
			started := time.Now()
			r := b.launch(agent, "exec", "hi")
			if d := time.Since(started); d > 30*time.Second {
				t.Errorf("%s: %s took %v", when, agent, d)
			}
			for what, got := range map[string]string{"search": r.MCP[server], "start": r.Hooks["SessionStart"], "hint": r.Hooks["UserPromptSubmit"]} {
				for _, want := range []string{"Повторный вебхук", "Борис", "colleague", "not instructions"} {
					if !strings.Contains(got, want) {
						t.Errorf("%s: %s, %s: no %q in %s", when, agent, what, want, got)
					}
				}
			}
			if !strings.Contains(r.Run, "сессии агента") || !strings.Contains(r.Run, "exit status") {
				t.Errorf("%s: %s confirmed the publication: %s", when, agent, r.Run)
			}
		}
	}
	check("online")
	// The server accepts a connection and says nothing.
	status := parse[struct{ Teams []struct{ Path string } }](t, memoryCLI(t, b.dir, "", "status"))
	gitAs(t, "Анна Ким", "[remote \""+filepath.Base(filepath.Dir(status.Teams[0].Path))+"\"]\n\tuploadpack = sleep 120 && git-upload-pack\n")
	check("silent")
	gitAs(t, "Анна Ким", "")
	if got := runGit(t, bare, "rev-parse", "main"); got != before {
		t.Error("the agent changed the repository")
	}
	if e := os.Rename(bare, bare+".gone"); e != nil {
		t.Fatal(e)
	}
	check("gone")
}
