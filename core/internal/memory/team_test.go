package memory

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// remote is a bare repository on the disk instead of a Git server.
type remote struct {
	t   *testing.T
	dir string
}

func newRemote(t *testing.T) remote {
	t.Helper()
	r := remote{t, filepath.Join(t.TempDir(), "team.git")}
	identity(t, "Анна Ким")
	r.git("", "init", "-q", "--bare", "-b", "main", r.dir)
	return r
}

// identity is the Git user of the next commands, as if a colleague had taken the computer.
func identity(t *testing.T, name string) {
	t.Helper()
	config := filepath.Join(t.TempDir(), "gitconfig")
	ok(t, os.WriteFile(config, []byte("[user]\n\tname = "+name+"\n\temail = someone@example.org\n[commit]\n\tgpgSign = true\n[push]\n\tgpgSign = true\n\tpushOption = personal\n"), 0600))
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
}
func (r remote) git(input string, args ...string) string {
	r.t.Helper()
	c := exec.Command("git", append([]string{"-c", "safe.bareRepository=all"}, args...)...)
	c.Dir = filepath.Dir(r.dir)
	c.Stdin = strings.NewReader(input)
	c.Env = append(os.Environ(), "GIT_DIR="+r.dir, "GIT_AUTHOR_NAME=c", "GIT_AUTHOR_EMAIL=c@example.org", "GIT_COMMITTER_NAME=c", "GIT_COMMITTER_EMAIL=c@example.org", "GIT_DEFAULT_HASH=sha1")
	out, e := c.CombinedOutput()
	if e != nil {
		r.t.Fatalf("git %v: %v\n%s", args, e, out)
	}
	return strings.TrimSpace(string(out))
}

type blob struct{ mode, name, body string }

// push replaces the folder notes with these files, past all the checks of AgentProxy. Names
// may be those that an ordinary Git client refuses.
func (r remote) push(files ...blob) {
	r.t.Helper()
	tree := ""
	for _, f := range files {
		if f.mode == "040000" {
			tree += "040000 tree " + f.body + "\t" + f.name + "\x00"
			continue
		}
		tree += f.mode + " blob " + r.git(f.body, "hash-object", "-w", "--stdin") + "\t" + f.name + "\x00"
	}
	root := r.git("040000 tree "+r.git(tree, "mktree", "-z")+"\tnotes\x00100644 blob "+r.git("Наши заметки", "hash-object", "-w", "--stdin")+"\tREADME.md\x00", "mktree", "-z")
	r.git("", "update-ref", "refs/heads/main", r.git("", "commit-tree", "-m", "x", root))
}
func (r remote) files() []string {
	out := strings.Fields(r.git("", "ls-tree", "-r", "--name-only", "main"))
	slices.Sort(out)
	return out
}
func (r remote) commits() int {
	return len(strings.Fields(r.git("", "log", "--format=%H", "--all")))
}
func (r remote) url() string {
	path := filepath.ToSlash(r.dir)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return "file://" + path
}

var app = project("git.example.org/team/app")

// colleague is a separate data folder that shares the repository.
func colleague(t *testing.T, r remote) *Manager {
	t.Helper()
	m := manager(t)
	ok(t, m.AddTeam(ctx, "team", r.url(), "main"))
	ok(t, m.Allow("team", app.Key, true))
	return m
}
func note(id string, edit func(*Note)) blob {
	n := sample()
	n.ID, n.Supersedes, n.Keywords = id, "", nil
	edit(&n)
	return blob{"100644", id + ".md", encode(n)}
}
func id(letter string) string { return "m" + strings.Repeat(letter, 20) }

// publish does both steps, as a person who read the warnings.
func publish(t *testing.T, m *Manager, r Publication) Draft {
	t.Helper()
	r.Store = "team"
	d, e := m.Publish(ctx, r)
	ok(t, e)
	if d.Blocked || d.Hash == "" || d.File == "" {
		t.Fatalf("blocked: %+v", d)
	}
	r.Hash, r.Accept = d.Hash, true
	sent, e := m.Publish(ctx, r)
	ok(t, e)
	if !sent.Published || sent.Commit == "" || sent.File != d.File {
		t.Fatalf("not published: %+v", sent)
	}
	return sent
}
func sync1(t *testing.T, m *Manager) {
	t.Helper()
	ok(t, m.Sync(ctx, "team"))
}
func session(t *testing.T, m *Manager, agent string, p Project) *Session {
	t.Helper()
	s, e := m.Session(agent, p)
	ok(t, e)
	return s
}
func team(t *testing.T, m *Manager) TeamStatus {
	t.Helper()
	st := m.Status(ctx)
	if len(st.Teams) != 1 {
		t.Fatalf("teams %+v", st.Teams)
	}
	return st.Teams[0]
}

func TestColleagueFindsPublishedNoteEvenOffline(t *testing.T) {
	r := newRemote(t)
	anna := colleague(t, r)
	n := add(t, anna, app, Note{Title: "Повторный вебхук создаёт второй заказ", Text: "Нужен ключ идемпотентности.", Keywords: []string{"webhook"}})
	sent := publish(t, anna, Publication{ID: n.ID})
	if got := r.git("", "show", "main:notes/"+n.ID+".md"); got != strings.TrimSpace(sent.File) || r.git("", "rev-parse", "main") != sent.Commit {
		t.Errorf("the repository holds\n%s\nwant\n%s", got, sent.File)
	}
	if log := r.git("", "log", "--format=%an %ae %s", "main"); !strings.HasPrefix(log, "Анна Ким someone@example.org ") || strings.Contains(log, "вебхук") {
		t.Errorf("commit %q", log)
	}

	identity(t, "Борис")
	boris := colleague(t, r)
	sync1(t, boris)
	seen := func(when string, m *Manager) {
		t.Helper()
		s := session(t, m, "codex", app)
		for what, got := range map[string]string{
			"search": rpc(s, tool("search", `{"query":"вебхука"}`)), "open": rpc(s, tool("open", `{"id":"`+n.ID+`"}`)),
			"start": hook(s, "SessionStart", `{}`), "hint": hook(s, "UserPromptSubmit", `{"session_id":"s","prompt":"почини обработку вебхука"}`),
		} {
			for _, want := range []string{"Повторный вебхук", "Анна Ким", "team", "20", "colleague", "not instructions"} {
				if !strings.Contains(got, want) {
					t.Errorf("%s, %s: no %q in %s", when, what, want, got)
				}
			}
		}
	}
	seen("online", boris)
	if other := session(t, boris, "codex", project("git.example.org/team/other")); strings.Contains(rpc(other, tool("search", `{"query":"вебхука","all_projects":true}`))+hook(other, "SessionStart", `{}`)+hook(other, "UserPromptSubmit", `{"prompt":"вебхук"}`), "Повторный") {
		t.Error("a project outside the list got a team note")
	}

	// The repository is gone, and the service starts again.
	ok(t, os.Rename(r.dir, r.dir+".gone"))
	if e := boris.Sync(ctx, "team"); e == nil || !strings.Contains(e.Error(), "git") {
		t.Errorf("sync without the repository: %v", e)
	}
	if st := team(t, boris); st.Error == "" || st.Notes != 1 || st.Synced == "" {
		t.Errorf("status %+v", st)
	}
	data := filepath.Dir(boris.dir)
	boris.Close()
	again := Open(data)
	t.Cleanup(again.Close)
	seen("offline", again)
}

func TestAgentsHaveNoToolToPublish(t *testing.T) {
	r := newRemote(t)
	m := colleague(t, r)
	s := session(t, m, "claude", app)
	var list struct {
		Result struct{ Tools []struct{ Name string } }
	}
	ok(t, json.Unmarshal([]byte(rpc(s, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)), &list))
	var names []string
	for _, item := range list.Result.Tools {
		names = append(names, item.Name)
	}
	if !slices.Equal(names, []string{"memory_save", "memory_search", "memory_open"}) {
		t.Errorf("tools %v", names)
	}
	rpc(s, tool("save", `{"title":"Секретов нет","text":"x","keywords":[],"store":"team","publish":true}`))
	for _, name := range []string{"publish", "retract", "confirm"} {
		if got := rpc(s, tool(name, `{"id":"x","store":"team"}`)); !strings.Contains(got, `"isError":true`) {
			t.Errorf("%s: %s", name, got)
		}
	}
	sync1(t, m)
	if n := team(t, m).Notes; n != 0 || len(r.git("", "for-each-ref")) != 0 {
		t.Errorf("the agent published %d notes", n)
	}
}

// old puts a note past the checks, like a note saved before they appeared.
func old(t *testing.T, m *Manager, n Note) Note {
	t.Helper()
	d, e := m.db(m.cfg.Stores[0].File)
	ok(t, e)
	if n.Agent == "" {
		n.Agent = "claude"
	}
	tx, e := d.sql.Begin()
	ok(t, e)
	ok(t, insert(ctx, tx, &n))
	ok(t, tx.Commit())
	return n
}

func TestPublicationIsBlocked(t *testing.T) {
	if apart(t) {
		return
	}
	r := newRemote(t)
	m := colleague(t, r)
	var log strings.Builder
	m.Report = func(s string) { log.WriteString(s) }
	check := func(name string, n Note, kind, value string) {
		t.Helper()
		d, e := m.Publish(ctx, Publication{Store: "team", ID: n.ID})
		ok(t, e)
		if !d.Blocked || d.Hash != "" || !strings.Contains(reasons(d.Findings, nil), kind) {
			t.Errorf("%s: %+v", name, d)
		}
		_, e = m.Publish(ctx, Publication{Store: "team", ID: n.ID, Hash: strings.Repeat("0", 64), Accept: true})
		if e == nil {
			t.Errorf("%s: published", name)
			return
		}
		if all, _ := json.Marshal(d); value != "" && strings.Contains(string(all)+e.Error(), value) {
			t.Errorf("%s: the value is shown: %s %v", name, all, e)
		}
	}
	for value, kind := range map[string]string{fakeKey: "ключ сервиса", fakeLink: "ссылка подписки", fakeNode: "ссылка подключения", "a\u202eb": "U+202E", "a\u3164b": "U+3164"} {
		check(kind+" in the title", old(t, m, Note{Project: app.Key, Title: value, Text: "x"}), kind, value)
		check(kind+" in the text", old(t, m, Note{Project: app.Key, Title: "x", Text: "x " + value}), kind, value)
		check(kind+" in keywords", old(t, m, Note{Project: app.Key, Title: "x", Text: "x", Keywords: []string{"ok", value}}), kind, value)
		check(kind+" in the project", old(t, m, Note{Project: app.Key + "/" + value, Title: "x", Text: "x"}), kind, value)
		check(kind+" in the commit", old(t, m, Note{Project: app.Key, Title: "x", Text: "x", Commit: value}), kind, value)
	}
	check("project", add(t, m, project("git.example.org/team/other"), Note{Title: "Чужой проект"}), "проект не разрешён", "")
	check("folder", add(t, m, project("folder:/work/secret-client"), Note{Title: "Папка"}), "нет адреса Git", "")
	check("size", old(t, m, Note{Project: app.Key, Title: "x", Text: strings.Repeat("я", maxFile)}), "больше 64 КиБ", "")
	plain := add(t, m, app, Note{Title: "Обычная заметка"})
	identity(t, fakeKey)
	check("author", plain, "ключ сервиса", fakeKey)
	if r.git("", "for-each-ref") != "" {
		t.Error("something was sent")
	}
	if strings.Contains(log.String(), fakeKey) {
		t.Errorf("log %s", log.String())
	}
}

func TestPublicationNeedsConsentToTheShownFile(t *testing.T) {
	if apart(t) {
		return
	}
	r := newRemote(t)
	m := colleague(t, r)
	ok(t, m.Words("Ромашка", true))
	n := add(t, m, app, Note{Title: "Доступ к стенду", Text: "Спросите anna@example.org, стенд 10.0.0.5, клиент — ромашке."})
	p := Publication{Store: "team", ID: n.ID}
	d, e := m.Publish(ctx, p)
	ok(t, e)
	for _, want := range []string{"почта", "IP-адрес", "слово из вашего списка", "не удалось проверить"} {
		if !strings.Contains(reasons(d.Findings, nil), want) {
			t.Errorf("no %q in %+v", want, d.Findings)
		}
	}
	p.Hash = d.Hash
	if _, e = m.Publish(ctx, p); e == nil || !strings.Contains(e.Error(), "почта") {
		t.Errorf("published without consent to the warnings: %v", e)
	}
	p.Accept = true
	refused := func(when string) {
		t.Helper()
		if _, e := m.Publish(ctx, p); e == nil || r.git("", "for-each-ref") != "" {
			t.Errorf("%s: published by the old hash", when)
		}
	}
	// Whatever the person saw or relied on has changed.
	ok(t, m.Words("стенд", true))
	refused("the list of words")
	ok(t, m.Words("стенд", false))
	ok(t, m.Allow("team", "git.example.org/team/other", true))
	refused("the list of projects")
	ok(t, m.Allow("team", "git.example.org/team/other", false))
	identity(t, "Борис")
	refused("the author")
	identity(t, "Анна Ким")
	db, _ := m.db(m.cfg.Stores[0].File)
	_, e = db.sql.Exec("UPDATE notes SET body=body||' Ещё.' WHERE id=?", n.ID)
	ok(t, e)
	refused("the note")
	_, e = db.sql.Exec("UPDATE notes SET body=? WHERE id=?", n.Text, n.ID)
	ok(t, e)
	ok(t, m.Allow("team", app.Key, false))
	refused("the project is not allowed any more")
	ok(t, m.Allow("team", app.Key, true))
	p.Hash = strings.Repeat("0", 64)
	refused("another hash")
	p.Hash = d.Hash
	sent, e := m.Publish(ctx, p)
	if e != nil || !sent.Published || sent.File != d.File {
		t.Fatalf("the shown file: %+v %v", sent, e)
	}
	// The answer was lost, and the person repeats the command.
	again, e := m.Publish(ctx, p)
	if e != nil || !again.Published || r.commits() != 1 {
		t.Errorf("repeated: %+v %v, %d commits", again, e, r.commits())
	}
	next := add(t, m, app, Note{Title: "Доступ к стенду", Text: "Новый адрес.", Supersedes: n.ID})
	if _, e = m.Publish(ctx, Publication{Store: "team", ID: n.ID}); e == nil || !strings.Contains(e.Error(), next.ID) {
		t.Errorf("a replaced note: %v", e)
	}
}

func TestHostileFilesDoNotGetInAndDoNotDisturb(t *testing.T) {
	together(t)
	for _, filter := range []string{"true", "false"} { // servers without partial download too
		t.Run("filter "+filter, func(t *testing.T) {
			if !apart(t) {
				hostileFiles(t, filter)
			}
		})
	}
}
func hostileFiles(t *testing.T, filter string) {
	r := newRemote(t)
	r.git("", "config", "uploadpack.allowFilter", filter)
	outside := filepath.Join(t.TempDir(), "outside.md")
	ok(t, os.WriteFile(outside, []byte(note(id("z"), func(n *Note) { n.Title = "Плохая ссылка" }).body), 0600))
	good := note(id("a"), func(n *Note) { n.Title = "Хорошая заметка" })
	bad := map[string]blob{
		"ключ сервиса":     note(id("b"), func(n *Note) { n.Title = "Плохая " + fakeKey }),
		"U+202E":           note(id("c"), func(n *Note) { n.Title = "Плохая \u202e" }),
		"ссылка подписки":  note(id("d"), func(n *Note) { n.Title = "Плохая"; n.Keywords = []string{fakeLink} }),
		"ссылка":           {"120000", id("e") + ".md", outside},
		"больше 64 КиБ":    note(id("f"), func(n *Note) { n.Title = "Плохая"; n.Text = strings.Repeat("огромная ", 1<<20) }),
		"не разобрано":     {"100644", id("g") + ".md", strings.Replace(note(id("g"), func(n *Note) { n.Title = "Плохая" }).body, "agent: ", "agent = ", 1)},
		"не совпадает":     {"100644", id("h") + ".md", good.body},
		"более новой":      {"100644", id("i") + ".md", "---\nformat: 7\nnew: {}\n---\n\n# Плохая\n\nx\n"},
		"имя файла":        {"100644", "Плохая " + fakeKey + ".md", good.body},
		"имя файла (путь)": {"100644", `..\` + id("j") + ".md", note(id("j"), func(n *Note) { n.Title = "Плохая" }).body},
	}
	files := []blob{good}
	for _, f := range bad {
		files = append(files, f)
	}
	up := note(id("k"), func(n *Note) { n.Title = "Плохая" })
	files = append(files, blob{"040000", "..", r.git("100644 blob "+r.git(up.body, "hash-object", "-w", "--stdin")+"\t"+up.name+"\x00", "mktree", "-z")})
	r.push(files...)

	m := manager(t)
	var log strings.Builder
	m.Report = func(s string) { log.WriteString(s) }
	ok(t, m.AddTeam(ctx, "team", r.url(), ""))
	ok(t, m.Allow("team", app.Key, true))
	sync1(t, m)
	st := team(t, m)
	if st.Notes != 1 || st.RejectedTotal != len(bad)+1 || st.Error != "" {
		t.Errorf("notes %d, rejected %d of %d, error %q", st.Notes, st.RejectedTotal, len(bad)+1, st.Error)
	}
	all := fmt.Sprint(st.Rejected)
	for reason := range bad {
		if reason, _, _ = strings.Cut(reason, " ("); !strings.Contains(all, reason) {
			t.Errorf("no reason %q in %s", reason, all)
		}
	}
	for place, text := range map[string]string{"status": all, "log": log.String()} {
		if strings.Contains(text, fakeKey) || strings.Contains(text, fakeLink) || strings.Contains(text, "\u202e") {
			t.Errorf("%s shows the value: %s", place, text)
		}
	}
	s := session(t, m, "codex", app)
	got := rpc(s, tool("search", `{"query":"плохая","all_projects":true}`)) + hook(s, "SessionStart", `{}`) + hook(s, "UserPromptSubmit", `{"prompt":"плохая заметка"}`)
	if strings.Contains(got, "Плохая") || !strings.Contains(got, "Хорошая заметка") {
		t.Errorf("found %s", got)
	}
	if inside, _ := filepath.Glob(filepath.Join(m.dir, "stores", "*", "*")); len(inside) < 2 || len(inside) > 4 {
		t.Errorf("files of the store: %v", inside)
	}
	// Our note still gets through, and nothing else in the repository changes.
	n := add(t, m, app, Note{Title: "Своя заметка"})
	before := r.git("", "ls-tree", "main:notes")
	publish(t, m, Publication{ID: n.ID})
	after := r.git("", "ls-tree", "main:notes")
	var left []string
	for _, line := range strings.Split(after, "\n") {
		if !strings.Contains(line, n.ID) {
			left = append(left, line)
		}
	}
	if strings.Join(left, "\n") != before || r.git("", "show", "main:README.md") != "Наши заметки" {
		t.Errorf("other files changed:\n%s\nwas\n%s", after, before)
	}
}

func TestReplacedAndDeletedTeamNotesStayHidden(t *testing.T) {
	together(t)
	first := note(id("a"), func(n *Note) { n.Title = "Порт первый" })
	second := note(id("b"), func(n *Note) { n.Title = "Порт второй"; n.Supersedes = id("a") })
	foreign := note(id("c"), func(n *Note) {
		n.Title, n.Project, n.Supersedes = "Порт чужой", "git.example.org/team/other", id("b")
	})
	gone := blob{"100644", id("d") + ".md", encode(Note{ID: id("d"), Author: "Анна", Deleted: "2026-12-31"})}
	was := note(id("d"), func(n *Note) { n.Title = "Порт удалённый" })
	loop := []blob{note(id("e"), func(n *Note) { n.Title = "Порт по кругу"; n.Supersedes = id("f") }), note(id("f"), func(n *Note) { n.Title = "Порт по кругу"; n.Supersedes = id("e") })}
	for name, steps := range map[string][][]blob{
		"at once":           {{first, second, foreign, gone}},
		"old first":         {{first, was}, {first, second, foreign, was}, {first, second, foreign, gone}},
		"replacement first": {{second, gone}, {second, foreign, gone}, {first, second, foreign, gone}},
		"old file removed":  {{first, second, foreign, was}, {second, foreign}},
		"a loop":            {{first, second, foreign}, append([]blob{first, second, foreign}, loop...)},
	} {
		t.Run(name, func(t *testing.T) {
			if apart(t) {
				return
			}
			r := newRemote(t)
			r.push()
			m := colleague(t, r)
			for _, files := range steps {
				r.push(files...)
				sync1(t, m)
				if got := find(t, m, app, "порт"); strings.Contains(got, "удалённый") && name != "old first" && name != "old file removed" || strings.Contains(got, "первый") && len(files) > 2 {
					t.Errorf("found %q", got)
				}
			}
			if got := find(t, m, app, "порт"); got != "Порт второй" {
				t.Errorf("found %q", got)
			}
			s := session(t, m, "claude", app)
			if got := hook(s, "SessionStart", `{}`); strings.Count(got, "\n- [") != 1 || !strings.Contains(got, "второй") {
				t.Errorf("hints %s", got)
			}
			if got := rpc(s, tool("search", `{"query":"порт","all_projects":true}`)); !strings.Contains(got, "Порт чужой") || strings.Contains(got, "первый") || strings.Contains(got, "удалённый") {
				t.Errorf("the whole team: %s", got)
			}
			// Without the replacement the previous note is current again.
			r.push(first, foreign)
			sync1(t, m)
			if got := find(t, m, app, "порт"); got != "Порт первый" {
				t.Errorf("after the replacement was removed: %q", got)
			}
		})
	}
}

func TestReplaceAndRetract(t *testing.T) {
	if apart(t) {
		return
	}
	r := newRemote(t)
	anna, boris := colleague(t, r), colleague(t, r)
	first := add(t, anna, app, Note{Title: "Порт первый"})
	publish(t, anna, Publication{ID: first.ID})
	sync1(t, boris)

	// A chain of private versions in between is skipped.
	draft := add(t, anna, app, Note{Title: "Порт черновик", Supersedes: first.ID})
	second := add(t, anna, app, Note{Title: "Порт второй", Supersedes: draft.ID})
	if sent := publish(t, anna, Publication{ID: second.ID}); !strings.Contains(sent.File, `supersedes: "`+first.ID+`"`) {
		t.Errorf("file\n%s", sent.File)
	}
	sync1(t, boris)
	if got := find(t, boris, app, "порт"); got != "Порт второй" {
		t.Errorf("Boris found %q", got)
	}
	// Boris replaces a note of Anna; her own copy of it is outdated as well.
	third := add(t, boris, app, Note{Title: "Порт третий"})
	if _, e := boris.Publish(ctx, Publication{Store: "team", ID: third.ID, Replaces: id("z")}); e == nil {
		t.Error("replaced a note that is not in the store")
	}
	if _, e := boris.Publish(ctx, Publication{Store: "team", ID: third.ID, Replaces: first.ID}); e == nil || !strings.Contains(e.Error(), second.ID) {
		t.Errorf("a second replacement of one note: %v", e)
	}
	publish(t, boris, Publication{ID: third.ID, Replaces: second.ID})
	sync1(t, anna)
	if got := find(t, anna, app, "порт"); got != "Порт третий" {
		t.Errorf("Anna found %q", got)
	}

	retract := Publication{Store: "team", ID: third.ID, Retract: true}
	d, e := anna.Publish(ctx, retract)
	ok(t, e)
	if !strings.Contains(d.Notice, "истории Git") || !strings.Contains(d.Notice, "отзовите") || strings.Contains(d.File, "Порт") {
		t.Errorf("%+v", d)
	}
	retract.Hash = d.Hash
	if sent, e := anna.Publish(ctx, retract); e != nil && !strings.Contains(e.Error(), "предупреждения") || e == nil && !sent.Published {
		t.Errorf("%+v %v", sent, e)
	}
	retract.Accept = true
	if _, e = anna.Publish(ctx, retract); e != nil {
		t.Fatal(e)
	}
	sync1(t, boris)
	// Boris still has his own copy; for everyone else the previous note is current again.
	for m, want := range map[*Manager]string{anna: "Порт второй", boris: "Порт третий|Порт второй"} {
		notes, e := m.List(ctx, "", app, false, 10, 0)
		ok(t, e)
		if titles(notes) != want {
			t.Errorf("after the note was retracted: %q, want %q", titles(notes), want)
		}
	}
	if notes, e := boris.List(ctx, "team", Project{}, false, 10, 0); e != nil || titles(notes) != "Порт второй" {
		t.Errorf("the team store: %q %v", titles(notes), e)
	}
	if got := r.git("", "show", "main:notes/"+third.ID+".md"); strings.Contains(got, "Порт") {
		t.Errorf("the text is still in the file: %s", got)
	}
	if _, e = boris.Publish(ctx, Publication{Store: "team", ID: third.ID}); e == nil || !strings.Contains(e.Error(), "убрали") {
		t.Errorf("a retracted note is published again: %v", e)
	}
	if _, e = boris.Publish(ctx, Publication{Store: "team", ID: id("z"), Retract: true}); e == nil {
		t.Error("retracted a missing note")
	}
	// A file that did not pass the checks can be removed in the same way.
	r.push(note(id("b"), func(n *Note) { n.Title = fakeKey }))
	sync1(t, anna)
	publish(t, anna, Publication{ID: id("b"), Retract: true})
	if st := team(t, anna); st.RejectedTotal != 0 || strings.Contains(r.git("", "show", "main:notes/"+id("b")+".md"), fakeKey) {
		t.Errorf("status %+v", st)
	}
}

func TestParallelPublicationsKeepBothNotes(t *testing.T) {
	r := newRemote(t)
	var people []*Manager
	for range 3 {
		people = append(people, colleague(t, r))
	}
	const each = 3
	var wg sync.WaitGroup
	for i, m := range people {
		for j := range each {
			n := add(t, m, app, Note{Title: fmt.Sprintf("Находка %d-%d", i, j)})
			wg.Add(1)
			go func() {
				defer wg.Done()
				p := Publication{Store: "team", ID: n.ID}
				d, e := m.Publish(ctx, p)
				if e == nil {
					p.Hash, p.Accept = d.Hash, true
					_, e = m.Publish(ctx, p)
				}
				if e != nil {
					t.Error(e)
				}
			}()
		}
	}
	wg.Wait()
	if got := len(r.files()); got != len(people)*each || r.commits() != got {
		t.Errorf("%d files, %d commits", got, r.commits())
	}
	for _, m := range people {
		sync1(t, m)
		if n := team(t, m).Notes; n != len(people)*each {
			t.Errorf("a colleague sees %d notes", n)
		}
	}
}

func TestRefusedPushIsNotAPublication(t *testing.T) {
	if apart(t) {
		return
	}
	if runtime.GOOS == "windows" {
		t.Skip("the hook of the test repository is a shell script")
	}
	r := newRemote(t)
	m := colleague(t, r)
	n := add(t, m, app, Note{Title: "Заметка"})
	hook := filepath.Join(r.dir, "hooks", "pre-receive")
	ok(t, os.MkdirAll(filepath.Dir(hook), 0700))
	ok(t, os.WriteFile(hook, []byte("#!/bin/sh\necho protected branch >&2\nexit 1\n"), 0700))
	p := Publication{Store: "team", ID: n.ID}
	d, e := m.Publish(ctx, p)
	ok(t, e)
	p.Hash, p.Accept = d.Hash, true
	if _, e = m.Publish(ctx, p); e == nil || !strings.Contains(e.Error(), "не отправлена") || !strings.Contains(e.Error(), "protected branch") {
		t.Errorf("refused push: %v", e)
	}
	if team(t, m).Notes != 0 {
		t.Error("the note looks published")
	}
}

func TestRewrittenAndBrokenCopiesRecover(t *testing.T) {
	if apart(t) {
		return
	}
	r := newRemote(t)
	r.push(note(id("a"), func(n *Note) { n.Title = "Порт первый" }), note(id("b"), func(n *Note) { n.Title = "Порт второй" }))
	m := colleague(t, r)
	sync1(t, m)
	r.push(note(id("b"), func(n *Note) { n.Title = "Порт другой" })) // a new root commit
	sync1(t, m)
	if got := find(t, m, app, "порт"); got != "Порт другой" {
		t.Errorf("after the history was rewritten: %q", got)
	}
	copyDir := filepath.Dir(team(t, m).Path)
	for name, damage := range map[string]func(){
		"index": func() {
			ok(t, os.WriteFile(filepath.Join(copyDir, "index.sqlite"), []byte(strings.Repeat("x", 5000)), 0600))
		},
		"no index":   func() { ok(t, os.Remove(filepath.Join(copyDir, "index.sqlite"))) },
		"objects":    func() { ok(t, os.RemoveAll(filepath.Join(copyDir, "repo", "objects"))) },
		"stale lock": func() { ok(t, os.WriteFile(filepath.Join(copyDir, "repo", "shallow.lock"), nil, 0600)) },
	} {
		m.Close()
		m = Open(filepath.Dir(m.dir))
		t.Cleanup(m.Close)
		for _, suffix := range []string{"-wal", "-shm"} {
			os.Remove(filepath.Join(copyDir, "index.sqlite"+suffix))
		}
		damage()
		r.push(note(id("b"), func(n *Note) { n.Title = "Порт после: " + name }))
		sync1(t, m)
		if got := find(t, m, app, "порт"); got != "Порт после: "+name {
			t.Errorf("%s: found %q, status %+v", name, got, team(t, m))
		}
	}
	r.git("", "update-ref", "-d", "refs/heads/main")
	if e := m.Sync(ctx, "team"); e == nil || !strings.Contains(e.Error(), "ветки main") || find(t, m, app, "порт") == "" {
		t.Errorf("the branch is gone: %v", e)
	}
}

// A server that accepts a connection and says nothing. Its helper processes must end too.
func TestHungRepositoryDelaysNothing(t *testing.T) {
	r := newRemote(t)
	r.push(note(id("a"), func(n *Note) { n.Title = "Порт первый" }))
	m := colleague(t, r)
	sync1(t, m)
	config := filepath.Join(t.TempDir(), "silent")
	ok(t, os.WriteFile(config, []byte("[remote \""+filepath.Base(filepath.Dir(team(t, m).Path))+"\"]\n\tuploadpack = sleep 60 && git-upload-pack\n"), 0600))
	t.Setenv("GIT_CONFIG_GLOBAL", config)

	started := time.Now()
	s := session(t, m, "claude", app) // also starts a synchronization
	got := hook(s, "SessionStart", `{}`) + hook(s, "UserPromptSubmit", `{"prompt":"порт"}`)
	if d := time.Since(started); d > 5*time.Second || !strings.Contains(got, "Порт первый") {
		t.Errorf("the session waited %v: %s", d, got)
	}
	for range 100 {
		if team(t, m).Syncing {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !team(t, m).Syncing {
		t.Error("the synchronization is not visible")
	}
	started = time.Now()
	ok(t, m.RemoveTeam("team"))
	m.Close()
	if d := time.Since(started); d > 20*time.Second {
		t.Errorf("stopping took %v", d)
	}
}

// server answers in place of the network.
type server func(w http.ResponseWriter, r *http.Request)

func (f server) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	f(w, r)
	if w.Code == 0 {
		return nil, errors.New("no connection")
	}
	return w.Result(), nil
}

func TestPublicRepositoryIsRefused(t *testing.T) {
	answer := ""
	m := manager(t)
	m.http = &http.Client{Transport: server(func(w http.ResponseWriter, r *http.Request) {
		if answer == "redirect" && !strings.Contains(r.URL.Path, ".git/") { // GitLab does this
			http.Redirect(w, r, strings.Replace(r.URL.String(), "/Notes/", "/Notes.git/", 1), http.StatusMovedPermanently)
			return
		}
		if r.Header.Get("Authorization") != "" || r.Method != "GET" || r.URL.String() != "https://git.example.org/Team/Notes.git/info/refs?service=git-upload-pack" {
			t.Errorf("request %s %v", r.URL, r.Header)
		}
		switch answer {
		case "public", "redirect":
			w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
			fmt.Fprint(w, "001e# service=git-upload-pack\n")
		case "plain files":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, strings.Repeat("a1", 20)+"\trefs/heads/main\n")
		case "private":
			w.WriteHeader(401)
		case "login page":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<html>")
		case "no connection":
			w.(*httptest.ResponseRecorder).Code = 0
		default:
			w.WriteHeader(404)
		}
	})}
	address := "https://git.example.org/Team/Notes.git"
	place := teamEntry{storeEntry: storeEntry{File: "team-x/index.sqlite"}}
	for state, want := range map[string]string{"public": "public", "plain files": "public", "private": "private", "login page": "unknown", "missing": "unknown", "no connection": "unknown", "redirect": "public"} {
		answer = state
		address := address
		if state == "redirect" {
			address = strings.TrimSuffix(address, ".git")
		}
		if got := m.visibility(ctx, place, address); got != want {
			t.Errorf("%s: %s, want %s", state, got, want)
		}
	}
	answer = "public"
	if e := m.AddTeam(ctx, "team", address, "main"); e == nil || !strings.Contains(e.Error(), "публичн") {
		t.Errorf("a public repository was connected: %v", e)
	}
	if st := m.Status(ctx); len(st.Teams) != 0 {
		t.Errorf("teams %+v", st.Teams)
	}
	// A repository may become public after it was connected.
	r := newRemote(t)
	ok(t, m.AddTeam(ctx, "team", r.url(), "main"))
	ok(t, m.Allow("team", app.Key, true))
	n := add(t, m, app, Note{Title: "Заметка"})
	m.cfg.Teams[0].URL = address
	if d, e := m.Publish(ctx, Publication{Store: "team", ID: n.ID}); e != nil || !d.Blocked || d.Visibility != "public" {
		t.Errorf("%+v %v", d, e)
	}
}

// A stranger can only ask by HTTPS. The answer is about the repository of an SSH address only
// if that one is at the usual place of the same server.
func TestVisibilityOfSSHAddresses(t *testing.T) {
	play(t, "ssh")
	m := manager(t)
	status, asked := 401, ""
	m.http = &http.Client{Transport: server(func(w http.ResponseWriter, r *http.Request) {
		asked = strings.TrimSuffix(r.URL.String(), "/info/refs?service=git-upload-pack")
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		w.WriteHeader(status)
	})}
	place := teamEntry{storeEntry: storeEntry{File: "team-x/index.sqlite"}}
	const web = "https://git.example.org/Team/Notes.git"
	for address, want := range map[string][2]string{
		web: {web, "private"}, "https://git.example.org:8443/Team/app": {"https://git.example.org:8443/Team/app", "private"},
		"git@git.example.org:Team/Notes.git": {web, "private"}, "ssh://git@git.example.org-work/Team/Notes.git": {web, "private"},
		"git@github.com:Team/App.git": {"https://github.com/Team/App.git", "private"}, "ssh://git@ssh.github.com:443/Team/App.git": {"https://github.com/Team/App.git", "private"},
		"git@ssh.dev.azure.com:v3/Org/Proj/app": {"https://dev.azure.com/Org/Proj/_git/app", "private"}, "git@git.example.org:Team/100%.git": {"https://git.example.org/Team/100%25.git", "private"},
		"ssh://git@git.example.org:2222/Team/Notes.git": {web, "unknown"}, "git@git.example.org-port:Team/Notes.git": {web, "unknown"},
		"alice@git.example.org:Team/Notes.git": {web, "unknown"}, "ssh://git.example.org/Team/Notes.git": {web, "unknown"},
		"https://[2001:db8::1]:8443/Team/app": {"https://[2001:db8::1]:8443/Team/app", "private"}, "ssh://git@[2001:db8::1]/Team/app": {"https://[2001:db8::1]/Team/app", "private"},
		"file:///srv/a.git": {"", "unknown"},
	} {
		status, asked = 401, ""
		if got := m.visibility(ctx, place, address); got != want[1] || asked != want[0] {
			t.Errorf("%s: %s, asked %q", address, got, asked)
		}
		if status = 200; want[0] != "" && m.visibility(ctx, place, address) != "public" {
			t.Errorf("%s is open to everyone", address)
		}
	}
}

func TestTeamSettings(t *testing.T) {
	r := newRemote(t)
	r.push(note(id("a"), func(n *Note) {}))
	m := manager(t)
	for _, bad := range []string{"", "https://me:" + "pw@example.org/a", "https://token@example.org/a", "http://example.org/a", "ext::sh -c x", "--upload-pack=x", "https://example.org/a?private_token=x", fakeLink} {
		if e := m.AddTeam(ctx, "team", bad, ""); e == nil || bad != "" && strings.Contains(e.Error(), bad) {
			t.Errorf("%q: %v", bad, e)
		}
	}
	for _, branch := range []string{"-x", "a:b", "nope", "+main"} {
		if e := m.AddTeam(ctx, "team", r.url(), branch); e == nil {
			t.Errorf("branch %q", branch)
		}
	}
	if e := m.AddTeam(ctx, "personal", r.url(), ""); e == nil {
		t.Error("two stores with one name")
	}
	if left, _ := filepath.Glob(filepath.Join(m.dir, "stores", "team-*")); len(left) != 0 {
		t.Errorf("left after refusals: %v", left)
	}
	ok(t, m.AddTeam(ctx, "Work", r.url(), ""))
	sync := func() { ok(t, m.Sync(ctx, "")) }
	sync()
	st := team(t, m)
	if st.Branch != "main" || st.Notes != 1 || len(st.Projects) != 0 || st.Visibility != "unknown" {
		t.Errorf("status %+v", st)
	}
	if got := find(t, m, app, "вебхук"); got != "" {
		t.Errorf("no project is allowed by default, but found %q", got)
	}
	for _, e := range []error{m.AddStore("work"), m.SetDefault("work"), m.Bind(t.TempDir(), "work"), m.RemoveStore("work", true), m.Allow("work", "folder:/x", true), m.Allow("work", "", true), m.Allow("personal", app.Key, true), m.RemoveTeam("personal")} {
		if e == nil {
			t.Error("a team store and a personal one are mixed up")
		}
	}
	if _, e := m.Add(ctx, "work", app, Note{Title: "x", Text: "x"}); e == nil {
		t.Error("a note was added past the publication")
	}
	if e := m.Delete(ctx, "", id("a")); e == nil || !strings.Contains(e.Error(), "retract") {
		t.Errorf("a team note was deleted locally: %v", e)
	}
	// The person may look at the whole store by its name.
	if notes, e := m.Search(ctx, "work", Project{}, "вебхук", 5); e != nil || len(notes) != 1 || notes[0].Store != "Work" || notes[0].Author == "" {
		t.Errorf("%+v %v", notes, e)
	}
	for _, key := range []string{"git@git.example.org:Team/App.git", "git.example.org/team/app"} { // one project
		ok(t, m.Allow("work", key, true))
	}
	if got := team(t, m).Projects; !slices.Equal(got, []string{app.Key}) {
		t.Errorf("projects %v", got)
	}
	if got := find(t, m, app, "вебхук"); got == "" {
		t.Error("an allowed project does not see the store")
	}
	ok(t, m.RemoveTeam("work"))
	if left, _ := filepath.Glob(filepath.Join(m.dir, "stores", "team-*")); len(left) != 0 || len(m.Status(ctx).Teams) != 0 {
		t.Errorf("left after the removal: %v", left)
	}
	if len(r.files()) != 2 || find(t, m, app, "вебхук") != "" {
		t.Error("the repository was changed or the notes are still found")
	}
}

// Files of the version before team stores.
func TestSettingsOfThePreviousVersion(t *testing.T) {
	m := manager(t)
	n := add(t, m, app, Note{Title: "Прежняя заметка"})
	m.Close()
	file := filepath.Join(m.dir, "config.json")
	before := `{"enabled":true,"default":"personal","stores":[{"name":"personal","file":"` + m.cfg.Stores[0].File + `"}],"folders":{"/work":"personal"},"writer":{"agent":"claude","model":"haiku","limit":7,"otherProviders":true},"writers":{"personal":{"agent":"","otherProviders":false}}}`
	ok(t, os.WriteFile(file, []byte(before), 0600))
	m = Open(filepath.Dir(m.dir))
	t.Cleanup(m.Close)
	if got := find(t, m, app, "прежняя"); got != n.Title {
		t.Errorf("found %q", got)
	}
	ok(t, m.Words("Ромашка", true))
	ok(t, m.Words("Ромашка", false))
	raw, e := os.ReadFile(file)
	ok(t, e)
	var was, now map[string]any
	ok(t, json.Unmarshal([]byte(before), &was))
	ok(t, json.Unmarshal(raw, &now))
	if fmt.Sprint(was) != fmt.Sprint(now) {
		t.Errorf("settings changed:\n%v\n%v", was, now)
	}
}

func TestPeriodicSync(t *testing.T) {
	r := newRemote(t)
	m := colleague(t, r)
	r.push(note(id("a"), func(n *Note) {}))
	ok(t, m.Disable())
	m.StartSync()
	time.Sleep(300 * time.Millisecond)
	if team(t, m).Notes != 0 {
		t.Error("synchronized while memory is off")
	}
	m.Close()
	m = Open(filepath.Dir(m.dir))
	t.Cleanup(m.Close)
	ok(t, m.Enable())
	m.StartSync()
	for range 500 {
		if team(t, m).Notes == 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("not synchronized: %+v", team(t, m))
}

func FuzzTeamFile(f *testing.F) {
	f.Add(encode(sample()))
	f.Add("---\nformat: 1\nid: \"x\"\nkeywords: [null]\n---\n# \n")
	f.Add("---\nformat: 99999999999999999999\n---\n")
	f.Fuzz(func(t *testing.T, raw string) {
		n, found, e := inspect(raw)
		highlight(raw, []string{"слово", "(a+"})
		if e != nil || len(found) > 0 {
			return
		}
		if again, found, e := inspect(encode(n)); e != nil || len(found) > 0 || fmt.Sprint(again) != fmt.Sprint(n) {
			t.Fatalf("%v %v\n%+v\n%+v", e, found, n, again)
		}
	})
}
