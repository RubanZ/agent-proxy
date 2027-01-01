package memory

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// TestMain also plays git and ssh, so that a test can step in between two commands of a
// publication on every system. The real Git still does all the work.
func TestMain(m *testing.M) {
	switch strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") {
	case "git":
		os.Exit(playGit(os.Args[1:]))
	case "ssh":
		os.Exit(playSSH(os.Args[1:]))
	}
	os.Exit(m.Run())
}
func runReal(stdin io.Reader, args ...string) int {
	c := exec.Command(os.Getenv("TEST_GIT"), args...)
	c.Stdin, c.Stdout, c.Stderr = stdin, os.Stdout, os.Stderr
	if c.Run() != nil {
		return max(c.ProcessState.ExitCode(), 1)
	}
	return 0
}
func playGit(args []string) int {
	at := func(name string) bool { return os.Getenv(name) != "" && slices.Contains(args, os.Getenv(name)) }
	change := func() {
		raw, e := os.ReadFile(os.Getenv("TEST_SETTINGS"))
		if e == nil {
			e = os.WriteFile(os.Getenv("GIT_CONFIG_GLOBAL"), raw, 0600)
		}
		if e != nil {
			panic(e)
		}
	}
	if at("TEST_BEFORE") {
		change()
	}
	if left, _ := os.ReadFile(os.Getenv("TEST_RIVALS")); len(left) > 0 && slices.Contains(args, "push") {
		at := "--git-dir=" + os.Getenv("TEST_RIVALS_REPOSITORY")
		out, e := exec.Command(os.Getenv("TEST_GIT"), at, "commit-tree", "-p", "main", "-m", "rival", "main^{tree}").Output()
		if e == nil {
			e = exec.Command(os.Getenv("TEST_GIT"), at, "update-ref", "refs/heads/main", strings.TrimSpace(string(out))).Run()
		}
		if e = errors.Join(e, os.WriteFile(os.Getenv("TEST_RIVALS"), left[1:], 0600)); e != nil {
			panic(e)
		}
	}
	var in io.Reader = os.Stdin
	if at("TEST_EXTRA_FILE") {
		raw, _ := io.ReadAll(in)
		first, _, _ := strings.Cut(string(raw), "\t")
		in = strings.NewReader(string(raw) + first + "\textra\x00")
	}
	code := runReal(in, args...)
	if at("TEST_AFTER") {
		change()
	}
	if at("TEST_LOSE") && code == 0 {
		fmt.Fprintln(os.Stderr, "the connection is lost")
		return 1
	}
	return code
}

// playSSH is a server with one repository. It also answers what an alias stands for.
func playSSH(args []string) int {
	if args[0] == "-G" {
		fmt.Println("hostname " + strings.TrimSuffix(args[len(args)-1], "-work"))
		return 0
	}
	command, path, _ := strings.Cut(strings.TrimPrefix(args[len(args)-1], "git-"), " ")
	if strings.Trim(path, "'/") != "Team/Notes.git" {
		return 1
	}
	return runReal(os.Stdin, command, os.Getenv("TEST_SSH_REPOSITORY"))
}

// play puts the programs of this file before the real ones.
func play(t *testing.T, names ...string) {
	t.Helper()
	real, e := exec.LookPath("git")
	ok(t, e)
	self, e := os.Executable()
	ok(t, e)
	raw, e := os.ReadFile(self)
	ok(t, e)
	dir := t.TempDir()
	for _, name := range names {
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		ok(t, os.WriteFile(filepath.Join(dir, name), raw, 0700))
	}
	t.Setenv("TEST_GIT", real)
	t.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0") // or every command takes a second longer
	if slices.Contains(names, "ssh") {
		t.Setenv("GIT_SSH", filepath.Join(dir, "ssh")) // whatever the environment of the tests has
		t.Setenv("GIT_SSH_COMMAND", "")
		os.Unsetenv("GIT_SSH_COMMAND")
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// settings adds lines to the settings of the Git user at once.
func addSettings(t *testing.T, more string) {
	t.Helper()
	raw, e := os.ReadFile(os.Getenv("GIT_CONFIG_GLOBAL"))
	ok(t, e)
	ok(t, os.WriteFile(os.Getenv("GIT_CONFIG_GLOBAL"), []byte(string(raw)+more), 0600))
}

// settingsAt does the same when a command of Git starts or ends.
func settingsAt(t *testing.T, moment, command, more string) {
	t.Helper()
	raw, e := os.ReadFile(os.Getenv("GIT_CONFIG_GLOBAL"))
	ok(t, e)
	file := filepath.Join(t.TempDir(), "settings")
	ok(t, os.WriteFile(file, []byte(string(raw)+more), 0600))
	t.Setenv("TEST_SETTINGS", file)
	t.Setenv(moment, command)
	play(t, "git")
}

// answer is the JSON for the application.
func answer(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, e := json.Marshal(v)
	ok(t, e)
	var out map[string]any
	ok(t, json.Unmarshal(raw, &out))
	return out
}

// Whatever the settings of Git say, a note goes to the repository that the person has seen.
func TestNoteGoesOnlyToTheShownRepository(t *testing.T) {
	for name, more := range map[string]func(shown, other string) string{
		"pushurl":             func(_, other string) string { return "[remote \"team\"]\n\tpushurl = " + other + "\n" },
		"url":                 func(_, other string) string { return "[remote \"team\"]\n\turl = " + other + "\n" },
		"two pushurls":        func(a, b string) string { return "[remote \"team\"]\n\tpushurl = " + a + "\n\tpushurl = " + b + "\n" },
		"pushurl by address":  func(a, b string) string { return "[remote \"" + a + "\"]\n\tpushurl = " + b + "\n" },
		"insteadOf":           func(a, b string) string { return "[url \"" + b + "\"]\n\tinsteadOf = " + a + "\n" },
		"pushInsteadOf":       func(a, b string) string { return "[url \"" + b + "\"]\n\tpushInsteadOf = " + a + "\n" },
		"insteadOf, a prefix": func(a, b string) string { return "[url \"" + b + "?\"]\n\tinsteadOf = file:\n\tpushInsteadOf = \"\"\n" },
	} {
		for _, moment := range []string{"after the preview", "before the push"} {
			t.Run(name+" "+moment, func(t *testing.T) {
				shown, other := newRemote(t), newRemote(t)
				m := colleague(t, shown)
				n := add(t, m, app, Note{Title: "Заметка для своей команды"})
				p := Publication{Store: "team", ID: n.ID}
				d, e := m.Publish(ctx, p)
				ok(t, e)
				p.Hash, p.Accept = d.Hash, true
				if moment == "after the preview" {
					addSettings(t, more(shown.url(), other.url()))
				} else {
					settingsAt(t, "TEST_BEFORE", "push", more(shown.url(), other.url()))
				}
				sent, e := m.Publish(ctx, p)
				if got := other.git("", "for-each-ref"); got != "" {
					t.Errorf("another repository received the note: %s", got)
				}
				if e == nil && (!sent.Published || r1(shown) != sent.Commit) {
					t.Errorf("neither sent nor refused: %+v", sent)
				}
				if moment == "before the push" && e != nil {
					t.Errorf("the address was already fixed: %v", e)
				}
			})
		}
	}
}
func r1(r remote) string { return r.git("", "for-each-ref", "--format=%(objectname)") }

// A replaced address is refused for reading too, so notes of others do not get in.
func TestSyncStaysInItsRepository(t *testing.T) {
	shown, other := newRemote(t), newRemote(t)
	shown.push(note(id("a"), func(n *Note) { n.Title = "Порт своей команды" }))
	other.push(note(id("b"), func(n *Note) { n.Title = "Порт чужой команды" }))
	m := colleague(t, shown)
	sync1(t, m)
	addSettings(t, "[url \""+other.url()+"\"]\n\tinsteadOf = "+shown.url()+"\n[remote \"team\"]\n\turl = "+other.url()+"\n")
	if e := m.Sync(ctx, "team"); e == nil || !strings.Contains(e.Error(), "insteadOf") || team(t, m).Error == "" {
		t.Errorf("sync: %v, status %+v", e, team(t, m))
	}
	if got := find(t, m, app, "порт"); got != "Порт своей команды" {
		t.Errorf("found %q", got)
	}
	again := manager(t)
	if e := again.AddTeam(ctx, "team", shown.url(), "main"); e == nil || len(again.Status(ctx).Teams) != 0 {
		t.Errorf("connected through a replaced address: %v", e)
	}
}

func TestSameRepository(t *testing.T) {
	play(t, "ssh")
	const address = "https://git.example.org/Team/Notes.git"
	for other, want := range map[string]bool{
		address: true, "https://git.example.org/team/notes": true, "git@git.example.org:Team/Notes.git": true, "ssh://git@git.example.org:2222/Team/Notes": true, "git@git.example.org-work:Team/Notes.git": true,
		"https://git.example.org:8443/Team/Notes.git": false, "git@git.example.org:Team/Other.git": false, "git@other.example.org:Team/Notes.git": false, "git@other.example.org-work:Team/Notes.git": false, "file:///srv/notes.git": false,
	} {
		if sameRepository(ctx, address, other) != want || sameRepository(ctx, other, address) != want {
			t.Errorf("%s and %s: not %v", address, other, want)
		}
	}
	if sameRepository(ctx, "file:///srv/a.git", "file:///srv/b.git") || !sameRepository(ctx, "git@github.com:T/a.git", "ssh://git@ssh.github.com:443/T/a.git") {
		t.Error("two folders are one repository, or two addresses of GitHub are not")
	}
}

// Many people read by HTTPS addresses and let Git use SSH for the same repository.
func TestAnotherAddressOfTheSameRepositoryWorks(t *testing.T) {
	for _, base := range []string{"git@git.example.org:", "ssh://git@git.example.org:2222/", "git@git.example.org-work:"} {
		t.Run(base, func(t *testing.T) {
			r := newRemote(t)
			addSettings(t, "[url \""+base+"\"]\n\tinsteadOf = https://git.example.org/\n")
			play(t, "ssh")
			t.Setenv("TEST_SSH_REPOSITORY", r.dir)
			m := manager(t)
			asked := ""
			m.http = &http.Client{Transport: server(func(w http.ResponseWriter, r *http.Request) {
				asked = r.URL.String()
				w.WriteHeader(401)
			})}
			ok(t, m.AddTeam(ctx, "team", "https://git.example.org/Team/Notes.git", "main"))
			ok(t, m.Allow("team", app.Key, true))
			n := add(t, m, app, Note{Title: "Заметка"})
			asked = ""
			sent := publish(t, m, Publication{ID: n.ID})
			if got := answer(t, sent); got["url"] != "https://git.example.org/Team/Notes.git" || got["pushURL"] != base+"Team/Notes.git" || got["visibility"] != "private" {
				t.Errorf("answer %v", got)
			}
			if r1(r) != sent.Commit || !strings.HasPrefix(asked, "https://git.example.org/Team/Notes.git/info/refs") {
				t.Errorf("sent %s, the repository has %s, asked %s", sent.Commit, r1(r), asked)
			}
			// The same rule for a push to another place changes what was agreed.
			next := add(t, m, app, Note{Title: "Ещё одна"})
			p := Publication{Store: "team", ID: next.ID}
			d, e := m.Publish(ctx, p)
			ok(t, e)
			p.Hash, p.Accept = d.Hash, true
			addSettings(t, "[url \"other@git.example.org:\"]\n\tpushInsteadOf = https://git.example.org/\n")
			if _, e = m.Publish(ctx, p); e == nil || !strings.Contains(e.Error(), "изменились") || r.commits() != 1 {
				t.Errorf("sent to an address that was not shown: %v", e)
			}
		})
	}
}

// The commit has one identity, the shown one, and it cannot change after the last check.
func TestCommitHasOnlyTheShownIdentity(t *testing.T) {
	bad := "[user]\n\tname = " + fakeKey + "\n\temail = changed@example.org\n[author]\n\tname = " + fakeKey + "\n[committer]\n\tname = " + fakeKey + "\n[i18n]\n\tcommitEncoding = latin1\n"
	for name, prepare := range map[string]func(t *testing.T){
		"another committer": func(t *testing.T) {
			addSettings(t, "[committer]\n\tname = "+fakeKey+"\n\temail = release@example.org\n")
		},
		"after the last check": func(t *testing.T) { settingsAt(t, "TEST_AFTER", "var", bad) },
		"before the files":     func(t *testing.T) { settingsAt(t, "TEST_BEFORE", "mktree", bad) },
		"before the push":      func(t *testing.T) { settingsAt(t, "TEST_BEFORE", "push", bad) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRemote(t)
			m := colleague(t, r)
			n := add(t, m, app, Note{Title: "Проверенная заметка"})
			p := Publication{Store: "team", ID: n.ID}
			d, e := m.Publish(ctx, p)
			ok(t, e)
			if name == "another committer" {
				prepare(t)
				d, e = m.Publish(ctx, p)
				ok(t, e)
			} else {
				prepare(t)
			}
			p.Hash, p.Accept = d.Hash, true
			sent, e := m.Publish(ctx, p)
			ok(t, e)
			commit := r.git("", "cat-file", "commit", "main")
			var people []string
			for _, line := range strings.Split(commit, "\n") {
				if role, who, _ := strings.Cut(line, " "); role == "author" || role == "committer" {
					people = append(people, who)
				}
			}
			// The time is in UTC: the time zone of the author is nobody's business.
			if len(people) != 2 || people[0] != people[1] || !strings.HasPrefix(people[0], d.GitAuthor+" ") || !strings.HasSuffix(people[0], " +0000") ||
				strings.Contains(commit, fakeKey) || strings.Contains(commit, "encoding") || !strings.HasSuffix(commit, "\n\nAgentProxy: publish "+n.ID) || sent.Commit != r1(r) {
				t.Errorf("shown %q, sent\n%s", d.GitAuthor, commit)
			}
		})
	}
}

// The finished commit is read back before it goes out.
func TestCommitWithAnotherChangeIsNotSent(t *testing.T) {
	r := newRemote(t)
	r.push(note(id("a"), func(n *Note) {}))
	m := colleague(t, r)
	before := r1(r)
	n := add(t, m, app, Note{Title: "Заметка"})
	p := Publication{Store: "team", ID: n.ID}
	d, e := m.Publish(ctx, p)
	ok(t, e)
	play(t, "git")
	t.Setenv("TEST_EXTRA_FILE", "mktree")
	p.Hash, p.Accept = d.Hash, true
	if _, e = m.Publish(ctx, p); e == nil || !strings.Contains(e.Error(), "не отправлена") || r1(r) != before {
		t.Errorf("a commit with an extra file: %v", e)
	}
}

// The server accepted the note, but the answer did not arrive.
func TestAcceptedPushWithLostAnswer(t *testing.T) {
	r := newRemote(t)
	m := colleague(t, r)
	n := add(t, m, app, Note{Title: "Доставка с потерянным ответом"})
	p := Publication{Store: "team", ID: n.ID}
	d, e := m.Publish(ctx, p)
	ok(t, e)
	play(t, "git")
	t.Setenv("TEST_LOSE", "push")
	p.Hash, p.Accept = d.Hash, true
	for range 2 {
		sent, e := m.Publish(ctx, p)
		ok(t, e)
		if !sent.Published || sent.File != d.File || sent.Commit != r1(r) {
			t.Fatalf("the accepted file was not recognized: %+v", sent)
		}
	}
	if r.commits() != 1 {
		t.Errorf("%d commits", r.commits())
	}
}

// After a lost answer a failure on this computer does not mean that the note was not sent.
func TestLostAnswerAndThenAFailure(t *testing.T) {
	r, other := newRemote(t), newRemote(t)
	m := colleague(t, r)
	n := add(t, m, app, Note{Title: "Заметка"})
	p := Publication{Store: "team", ID: n.ID}
	d, e := m.Publish(ctx, p)
	ok(t, e)
	settingsAt(t, "TEST_AFTER", "push", "[url \""+other.url()+"\"]\n\tpushInsteadOf = "+r.url()+"\n")
	t.Setenv("TEST_LOSE", "push")
	p.Hash, p.Accept = d.Hash, true
	if _, e = m.Publish(ctx, p); e == nil || !strings.Contains(e.Error(), "неизвестно") || r.commits() != 1 {
		t.Errorf("the note is in the repository, but: %v", e)
	}
}

// The name of a store, its address and branch are in the status, and a server sees the last two.
func TestSecretsInSettingsOfAStore(t *testing.T) {
	m := manager(t)
	m.http = &http.Client{Transport: server(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a server was asked before the check: %s", r.URL.Host)
		w.WriteHeader(401)
	})}
	refused := func(what string, e error) {
		t.Helper()
		if e == nil || strings.Contains(e.Error(), fakeKey) || !strings.Contains(e.Error(), "секрет") && !strings.Contains(e.Error(), "токена") {
			t.Errorf("%s: %v", what, e)
		}
	}
	const address = "https://git.example.org/Team/Notes.git"
	refused("branch", m.AddTeam(ctx, "team", address, fakeKey))
	refused("part of a branch", m.AddTeam(ctx, "team", address, "notes/"+fakeKey))
	refused("address", m.AddTeam(ctx, "team", "https://git.example.org/"+fakeKey+"/Notes.git", "main"))
	refused("name", m.AddTeam(ctx, fakeKey, address, "main"))
	refused("name of a personal store", m.AddStore(fakeKey))
	refused("word", m.Words(fakeKey, true))

	// The main branch is named by the server.
	r := newRemote(t)
	r.git("", "symbolic-ref", "HEAD", "refs/heads/"+fakeKey)
	r.push(note(id("a"), func(n *Note) {}))
	r.git("", "update-ref", "refs/heads/"+fakeKey, "main")
	refused("branch of the server", m.AddTeam(ctx, "team", r.url(), ""))

	// Settings edited by hand.
	r = newRemote(t)
	ok(t, m.AddTeam(ctx, "team", r.url(), "main"))
	ok(t, m.Allow("team", app.Key, true))
	refused("project", m.Allow("team", "git.example.org/team/"+fakeKey, true))
	n := add(t, m, app, Note{Title: "Заметка"})
	m.cfg.Teams[0].Branch = fakeKey
	refused("sync", m.Sync(ctx, "team"))
	_, e := m.Publish(ctx, Publication{Store: "team", ID: n.ID})
	refused("publication", e)
	if got := r.git("", "for-each-ref"); got != "" {
		t.Errorf("the repository received %s", got)
	}
	m.cfg.Teams[0].Branch = "main"
	if raw := fmt.Sprint(m.Status(ctx)); strings.Contains(raw, fakeKey) {
		t.Errorf("status %s", raw)
	}
	if left, _ := filepath.Glob(filepath.Join(m.dir, "stores", "team-*")); len(left) != 1 {
		t.Errorf("left after refusals: %v", left)
	}
}

// Whoever writes to the repository knows the IDs of published notes. Under another project
// an ID means another note: it neither hides nor replaces ours.
func TestAnotherProjectCannotTouchNotesByID(t *testing.T) {
	r := newRemote(t)
	m := colleague(t, r)
	n := add(t, m, app, Note{Title: "Вебхук своего проекта", Keywords: []string{"вебхук"}})
	publish(t, m, Publication{ID: n.ID})
	foreign := "git.example.org/team/other"
	ours := func(when string) {
		t.Helper()
		s := session(t, m, "claude", app)
		for what, got := range map[string]string{
			"search": rpc(s, tool("search", `{"query":"вебхук"}`)), "open": rpc(s, tool("open", `{"id":"`+n.ID+`"}`)), "start": hook(s, "SessionStart", `{}`), "hint": hook(s, "UserPromptSubmit", `{"prompt":"почини вебхук"}`),
			"list": fmt.Sprint(m.List(ctx, "", app, false, 10, 0)),
		} {
			if !strings.Contains(got, n.Title) || strings.Contains(got, "Чуж") {
				t.Errorf("%s, %s: %s", when, what, got)
			}
		}
	}
	r.push(note(n.ID, func(x *Note) { x.Project, x.Title = foreign, "Чужой вебхук" }),
		note(id("z"), func(x *Note) { x.Project, x.Title, x.Supersedes = foreign, "Чужая замена", n.ID }))
	sync1(t, m)
	ours("replaced by another project")
	ok(t, m.Allow("team", foreign, true))
	ours("the other project is allowed too")

	// A new version is published as usual: the file of another project is not its ancestor.
	next := add(t, m, app, Note{Title: "Новый вебхук", Supersedes: n.ID})
	if sent := publish(t, m, Publication{ID: next.ID}); strings.Contains(sent.File, n.ID) {
		t.Errorf("the new version refers to a note of another project:\n%s", sent.File)
	}
	if _, e := m.Publish(ctx, Publication{Store: "team", ID: next.ID, Replaces: n.ID}); e == nil {
		t.Error("a note of another project was replaced by an explicit ID")
	}
	// Another computer of the same person: the place of the ID is taken by another project.
	second := colleague(t, r)
	old(t, second, Note{Project: app.Key, Title: "x", Text: "x"})
	db, _ := second.db(second.cfg.Stores[0].File)
	_, e := db.sql.Exec("UPDATE notes SET id=?", n.ID)
	ok(t, e)
	if _, e = second.Publish(ctx, Publication{Store: "team", ID: n.ID}); e == nil || !strings.Contains(e.Error(), "другого проекта") {
		t.Errorf("the ID is taken: %v", e)
	}
}

// Every refusal here means that somebody else's commit got through, so it is not a reason to give up.
func TestColleaguesWhoAreFirstManyTimes(t *testing.T) {
	r := newRemote(t)
	r.push(note(id("a"), func(*Note) {}))
	m := colleague(t, r)
	n := add(t, m, app, Note{Title: "Заметка"})
	rivals := filepath.Join(t.TempDir(), "rivals")
	ok(t, os.WriteFile(rivals, []byte("1234567"), 0600))
	t.Setenv("TEST_RIVALS", rivals)
	t.Setenv("TEST_RIVALS_REPOSITORY", r.dir)
	play(t, "git")
	sent := publish(t, m, Publication{ID: n.ID})
	if left, e := os.ReadFile(rivals); e != nil || len(left) > 0 || r1(r) != sent.Commit || len(r.files()) != 3 {
		t.Errorf("%q left, %v, sent %s, the repository has %s with %v", left, e, sent.Commit, r1(r), r.files())
	}
}

// Search, hints and opening choose the same copy.
func TestRemovedPersonalCopyLeavesTheTeamOne(t *testing.T) {
	r := newRemote(t)
	m := colleague(t, r)
	n := add(t, m, app, Note{Title: "Командный вебхук", Keywords: []string{"вебхук"}})
	publish(t, m, Publication{ID: n.ID})
	ok(t, m.Delete(ctx, "", n.ID))
	s := session(t, m, "claude", app)
	for what, got := range map[string]string{
		"search": rpc(s, tool("search", `{"query":"вебхук"}`)), "open": rpc(s, tool("open", `{"id":"`+n.ID+`"}`)), "start": hook(s, "SessionStart", `{}`), "hint": hook(s, "UserPromptSubmit", `{"prompt":"почини вебхук"}`),
		"list --all": fmt.Sprintf("%+v", first(m.List(ctx, "", app, true, 10, 0))), "show": fmt.Sprintf("%+v", first(m.Show(ctx, "", n.ID))),
	} {
		if !strings.Contains(got, n.Title) || !strings.Contains(got, "Анна Ким") || strings.Contains(got, `"isError":true`) {
			t.Errorf("%s: %s", what, got)
		}
	}
	publish(t, m, Publication{ID: n.ID, Retract: true})
	if got := rpc(s, tool("open", `{"id":"`+n.ID+`"}`)); !strings.Contains(got, "удалена") || strings.Contains(rpc(s, tool("search", `{"query":"вебхук"}`)), n.ID) {
		t.Errorf("removed everywhere: %s", got)
	}
}
func first[T any](v T, e error) any {
	if e != nil {
		return errors.Join(e)
	}
	return v
}

func TestProjectOutsideTheListCannotOpenByID(t *testing.T) {
	r := newRemote(t)
	r.push(note(id("a"), func(n *Note) { n.Title = "Чужой вебхук" }))
	m := colleague(t, r)
	s := session(t, m, "claude", project("git.example.org/team/denied"))
	for _, request := range []string{tool("search", `{"query":"вебхук","all_projects":true}`), tool("open", `{"id":"`+id("a")+`"}`)} {
		if got := rpc(s, request); strings.Contains(got, "Чужой вебхук") {
			t.Errorf("a project outside the list got %s", got)
		}
	}
	s = session(t, m, "claude", app)
	if got := rpc(s, tool("open", `{"id":"`+id("a")+`"}`)); !strings.Contains(got, "Чужой вебхук") {
		t.Errorf("an allowed project: %s", got)
	}
	ok(t, m.Allow("team", app.Key, false)) // takes effect in the open session
	if got := rpc(s, tool("open", `{"id":"`+id("a")+`"}`)); strings.Contains(got, "Чужой вебхук") {
		t.Errorf("after the permission was withdrawn: %s", got)
	}
}
