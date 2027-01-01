package memory

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentproxy.dev/core/internal/git"
)

// The programs that play git and ssh are made once for all the tests.
var programs = sync.OnceValues(func() (string, error) {
	if dir := os.Getenv("TEST_PROGRAMS"); dir != "" {
		return dir, nil
	}
	dir, e := os.MkdirTemp("", "fakegit")
	if e != nil {
		return "", e
	}
	os.Setenv("TEST_PROGRAMS", dir) // also for the tests in their own processes
	end := ""
	if runtime.GOOS == "windows" {
		end = ".exe"
	}
	for _, name := range []string{"git", "ssh"} {
		if out, e := exec.Command("go", "build", "-o", filepath.Join(dir, name, name+end), "testdata/fakegit/main.go").CombinedOutput(); e != nil {
			return "", fmt.Errorf("%w\n%s", e, out)
		}
	}
	return dir, nil
})

func TestMain(m *testing.M) {
	mine := os.Getenv("TEST_PROGRAMS") == ""
	code := m.Run()
	if dir := os.Getenv("TEST_PROGRAMS"); mine && dir != "" {
		os.RemoveAll(dir)
	}
	os.Exit(code)
}

// together lets a test run at the same time as others, if its parts are apart.
func together(t *testing.T) {
	if os.Getenv("TEST_APART") == "" {
		t.Parallel()
	}
}

// apart runs the rest of a test in its own process, at the same time as others. Git takes its
// settings from the environment, and a process has only one. It returns true when this is done.
func apart(t *testing.T) bool {
	t.Helper()
	if os.Getenv("TEST_APART") != "" {
		return false
	}
	t.Parallel()
	_, e := programs()
	ok(t, e)
	var name []string
	for _, part := range strings.Split(t.Name(), "/") {
		name = append(name, "^"+regexp.QuoteMeta(part)+"$")
	}
	c := exec.Command(os.Args[0], "-test.v", "-test.timeout=3m", "-test.run="+strings.Join(name, "/"))
	c.Env = append(os.Environ(), "TEST_APART=1", "GORACE="+os.Getenv("GORACE")+" atexit_sleep_ms=0")
	out, e := c.CombinedOutput()
	switch {
	case strings.Contains(string(out), "--- SKIP: "+t.Name()+" ("):
		t.Skipf("%s", out)
	case e != nil || !strings.Contains(string(out), "--- PASS: "+t.Name()+" ("): // the second means that nothing was run
		t.Errorf("%v\n%s", e, out)
	}
	return true
}

// pushes tells how the next pushes go, one letter for each.
func pushes(t *testing.T, r remote, letters string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "pushes")
	ok(t, os.WriteFile(file, []byte(letters), 0600))
	t.Setenv("TEST_PUSHES", file)
	t.Setenv("TEST_REPOSITORY", r.dir)
	play(t, "git")
	t.Cleanup(func() {
		if left, e := os.ReadFile(file); e != nil || len(left) > 0 {
			t.Errorf("pushes left: %q %v", left, e)
		}
	})
}

// play puts the programs before the real ones.
func play(t *testing.T, names ...string) {
	t.Helper()
	if os.Getenv("TEST_GIT") == "" { // a test may come here twice
		real, e := exec.LookPath("git")
		ok(t, e)
		t.Setenv("TEST_GIT", real)
	}
	dir, e := programs()
	ok(t, e)
	for _, name := range names {
		t.Setenv("PATH", filepath.Join(dir, name)+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	if slices.Contains(names, "ssh") {
		t.Setenv("GIT_SSH", filepath.Join(dir, "ssh", "ssh")) // whatever the environment of the tests has
		t.Setenv("GIT_SSH_COMMAND", "")
		os.Unsetenv("GIT_SSH_COMMAND")
	}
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
	together(t)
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
				if apart(t) {
					return
				}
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

// The address may change only in ways that surely lead to the same place. A project key
// forgets the port, the user, the letter case and ".git"; here each of them may mean another
// server or another folder.
func TestSameRepository(t *testing.T) {
	if apart(t) {
		return
	}
	play(t, "ssh")
	repo := git.Repo{Dir: filepath.Join(t.TempDir(), "none")}
	const web, ssh = "https://git.example.org/Team/Notes.git", "ssh://git@git.example.org/Team/Notes.git"
	for pair, want := range map[[2]string]bool{
		{web, web}: true, {web, "https://GIT.example.org:443/Team/Notes.git"}: true,
		{web, "git@git.example.org:Team/Notes.git"}: true, {web, ssh}: true, {web, "ssh://git@git.example.org:22/Team/Notes.git"}: true, {web, "git@git.example.org-work:Team/Notes.git"}: true,
		{ssh, "ssh://git@git.example.org-work:22/Team/Notes.git"}: true, {"ssh://git@git.example.org:2222/a", "ssh://git@git.example.org-port/a"}: true,
		{"https://github.com/T/a.git", "ssh://git@ssh.github.com:443/T/a.git"}: true, {"git@github.com:T/a.git", "ssh://git@ssh.github.com:443/T/a.git"}: true,
		{"git@gitlab.com:T/a.git", "ssh://git@altssh.gitlab.com:443/T/a.git"}: true, {"https://bitbucket.org/T/a.git", "ssh://git@altssh.bitbucket.org:443/T/a.git"}: true,
		{"https://dev.azure.com/Org/Proj/_git/app", "git@ssh.dev.azure.com:v3/Org/Proj/app"}: true,

		{web, "https://git.example.org/team/notes.git"}: false, {web, "https://git.example.org/Team/Notes"}: false, {web, "https://git.example.org/Team/Notes.git/"}: false, {web, "https://git.example.org/Team%2FNotes.git"}: false,
		{web, "https://git.example.org:8443/Team/Notes.git"}: false, {web, "https://git.example.org/Team/Notes.git?x"}: false, {web, "https://other.example.org/Team/Notes.git"}: false,
		{web, "git@git.example.org:team/Notes.git"}: false, {web, "git@git.example.org:Team/Notes"}: false, {web, "git@git.example.org:Team/Other.git"}: false, {web, "git@other.example.org:Team/Notes.git"}: false, {web, "git@other.example.org-work:Team/Notes.git"}: false,
		{web, "ssh://git@git.example.org:2222/Team/Notes.git"}: false, {web, "git@git.example.org-port:Team/Notes.git"}: false, {web, "alice@git.example.org:Team/Notes.git"}: false, {web, "ssh://git.example.org/Team/Notes.git"}: false, {web, "ssh://git.example.org-alice/Team/Notes.git"}: false,
		{"https://git.example.org:8443/Team/Notes.git", ssh}: false, {ssh, "ssh://git@git.example.org:2222/Team/Notes.git"}: false, {ssh, "ssh://git@git.example.org-port/Team/Notes.git"}: false, {ssh, "ssh://alice@git.example.org/Team/Notes.git"}: false,
		{ssh, "ssh://git@git.example.org/Team/Notes"}: false, {ssh, "git@git.example.org:Team/Notes.git"}: false, {"ssh://alice@git.example.org/~/Notes.git", "ssh://bob@git.example.org/~/Notes.git"}: false,
		{"git@github.com:T/a.git", "ssh://git@ssh.github.com/T/a.git"}: false, {"git@github.com:T/a.git", "ssh://git@ssh.github.com:443/t/a.git"}: false, {"git@github.com:T/a.git", "ssh://alice@ssh.github.com:443/T/a.git"}: false,
		{"https://dev.azure.com/Org/Proj/_git/app", "git@ssh.dev.azure.com:v3/Org/Other/app"}: false,
		{web, "file:///srv/Team/Notes.git"}:                                                   false, {"file:///srv/a.git", "file:///srv/b.git"}: false,
	} {
		if sameRepository(ctx, repo, pair[0], pair[1]) != want || sameRepository(ctx, repo, pair[1], pair[0]) != want {
			t.Errorf("%s and %s: not %v", pair[0], pair[1], want)
		}
	}
	// An SSH client that cannot tell where it goes.
	t.Setenv("GIT_SSH", filepath.Join(t.TempDir(), "plink"))
	if !sameRepository(ctx, repo, ssh, ssh) || sameRepository(ctx, repo, web, ssh) || sameRepository(ctx, repo, ssh, "ssh://git@git.example.org:22/Team/Notes.git") {
		t.Error("an unknown SSH client")
	}
}

// Another port is another server: whether this one is closed to strangers says nothing about that one.
func TestAnotherPortIsAnotherServer(t *testing.T) {
	if apart(t) {
		return
	}
	const address, other = "ssh://git@git.example.org:22/Team/Notes.git", "ssh://git@git.example.org:2222/Team/Notes.git"
	first, second := newRemote(t), newRemote(t)
	play(t, "ssh")
	t.Setenv("TEST_SSH_REPOSITORY", first.dir)
	t.Setenv("TEST_SSH_PORT_2222", second.dir)
	m := manager(t)
	m.http = &http.Client{Transport: server(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) })}
	ok(t, m.AddTeam(ctx, "team", address, "main"))
	ok(t, m.Allow("team", app.Key, true))
	n := add(t, m, app, Note{Title: "Только для первого сервера"})
	d, e := m.Publish(ctx, Publication{Store: "team", ID: n.ID})
	ok(t, e)
	if d.Visibility != "private" || team(t, m).Visibility != "private" {
		t.Errorf("the usual address: %s", d.Visibility)
	}
	plain, e := os.ReadFile(os.Getenv("GIT_CONFIG_GLOBAL"))
	ok(t, e)
	for _, rule := range []string{"pushInsteadOf", "insteadOf"} {
		ok(t, os.WriteFile(os.Getenv("GIT_CONFIG_GLOBAL"), []byte(string(plain)+"[url \"ssh://git@git.example.org:2222/\"]\n\t"+rule+" = ssh://git@git.example.org:22/\n"), 0600))
		for _, hash := range []string{"", d.Hash} {
			if _, e = m.Publish(ctx, Publication{Store: "team", ID: n.ID, Hash: hash, Accept: true}); e == nil || !strings.Contains(e.Error(), other) || !strings.Contains(e.Error(), "одключите") {
				t.Errorf("%s, hash %q: %v", rule, hash, e)
			}
		}
	}
	if got := second.git("", "for-each-ref"); got != "" {
		t.Errorf("the other server received %s", got)
	}
	// Connected by its own address it works, but nobody knows who can read it.
	ok(t, os.WriteFile(os.Getenv("GIT_CONFIG_GLOBAL"), plain, 0600))
	ok(t, m.RemoveTeam("team"))
	ok(t, m.AddTeam(ctx, "team", other, "main"))
	ok(t, m.Allow("team", app.Key, true))
	if sent := publish(t, m, Publication{ID: n.ID}); sent.Visibility != "unknown" || len(sent.Findings) == 0 || team(t, m).Visibility != "unknown" || r1(second) != sent.Commit || r1(first) != "" {
		t.Errorf("the other server: %+v, status %+v", sent, team(t, m))
	}
}

// The command that the user has given to Git may choose the port as well, or not be OpenSSH at all.
func TestSSHCommandOfTheUser(t *testing.T) {
	if apart(t) {
		return
	}
	const address = "git@git.example.org:Team/Notes.git"
	first, second := newRemote(t), newRemote(t)
	play(t, "ssh")
	t.Setenv("TEST_SSH_REPOSITORY", first.dir)
	t.Setenv("TEST_SSH_PORT_2222", second.dir)
	ssh := filepath.ToSlash(os.Getenv("GIT_SSH"))
	os.Unsetenv("GIT_SSH")
	m := manager(t)
	m.http = &http.Client{Transport: server(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) })}
	plain, e := os.ReadFile(os.Getenv("GIT_CONFIG_GLOBAL"))
	ok(t, e)
	for options, want := range map[string]string{"-i ~/key": "private", "-p 2222": "unknown", "-silent": "unknown"} {
		ok(t, os.WriteFile(os.Getenv("GIT_CONFIG_GLOBAL"), []byte(string(plain)+"[core]\n\tsshCommand = \\\""+ssh+"\\\" "+options+"\n"), 0600))
		ok(t, m.AddTeam(ctx, "team", address, "main"))
		if got := team(t, m).Visibility; got != want {
			t.Errorf("%s: %s, want %s", options, got, want)
		}
		// Whatever is known about it, an address that was given directly works.
		ok(t, m.Allow("team", app.Key, true))
		if sent := publish(t, m, Publication{ID: add(t, m, app, Note{Title: "Заметка"}).ID}); sent.Visibility != want {
			t.Errorf("%s: published as %s, want %s", options, sent.Visibility, want)
		}
		ok(t, m.RemoveTeam("team"))
		// The same command may stand between HTTPS and SSH.
		addSettings(t, "[url \"git@git.example.org:\"]\n\tinsteadOf = https://git.example.org/\n")
		e := m.AddTeam(ctx, "team", "https://git.example.org/Team/Notes.git", "main")
		if (e == nil) != (want == "private") {
			t.Errorf("%s, HTTPS replaced with SSH: %v", options, e)
		}
		if e == nil {
			ok(t, m.RemoveTeam("team"))
		}
	}
}

// Many people read by HTTPS addresses and let Git use SSH for the same repository.
func TestAnotherAddressOfTheSameRepositoryWorks(t *testing.T) {
	together(t)
	for _, base := range []string{"git@git.example.org:", "ssh://git@git.example.org/", "git@git.example.org-work:"} {
		t.Run(base, func(t *testing.T) {
			if apart(t) {
				return
			}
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
			addSettings(t, "[url \"ssh://git@git.example.org:22/\"]\n\tpushInsteadOf = https://git.example.org/\n")
			if _, e = m.Publish(ctx, p); e == nil || !strings.Contains(e.Error(), "изменились") || r.commits() != 1 {
				t.Errorf("sent to an address that was not shown: %v", e)
			}
		})
	}
}

// The commit has one identity, the shown one, and it cannot change after the last check.
func TestCommitHasOnlyTheShownIdentity(t *testing.T) {
	together(t)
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
			if apart(t) {
				return
			}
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
	if apart(t) {
		return
	}
	r := newRemote(t)
	m := colleague(t, r)
	n := add(t, m, app, Note{Title: "Доставка с потерянным ответом"})
	p := Publication{Store: "team", ID: n.ID}
	d, e := m.Publish(ctx, p)
	ok(t, e)
	pushes(t, r, "l")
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

const anotherName = "[user]\n\tname = Другое Имя\n"

// The commit in the history of the branch proves that it was accepted. The files do not
// matter: a colleague has already undone it, and the settings would not allow it any more.
func TestAcceptedPushIsFoundInTheHistory(t *testing.T) {
	together(t)
	for _, retract := range []bool{false, true} {
		for _, filter := range []string{"true", "false"} { // whether the server can leave files out
			t.Run(fmt.Sprintf("retract %v, filter %s", retract, filter), func(t *testing.T) {
				if apart(t) {
					return
				}
				r := newRemote(t)
				r.git("", "config", "uploadpack.allowFilter", filter)
				r.push(note(id("a"), func(n *Note) { n.Title = "Порт первый" }))
				m := colleague(t, r)
				p := Publication{Store: "team", ID: add(t, m, app, Note{Title: "Порт второй"}).ID, Retract: retract}
				if retract {
					publish(t, m, Publication{ID: p.ID})
				}
				d, e := m.Publish(ctx, p)
				ok(t, e)
				pushes(t, r, "u")
				settingsAt(t, "TEST_AFTER", "push", anotherName)
				p.Hash, p.Accept = d.Hash, true
				sent, e := m.Publish(ctx, p)
				ok(t, e)
				if !sent.Published || sent.File != d.File || sent.Commit != r.git("", "rev-parse", "main~1") {
					t.Errorf("accepted and undone: %+v", sent)
				}
				// The copy is in order after that.
				later := add(t, m, app, Note{Title: "Порт третий"})
				publish(t, m, Publication{ID: later.ID})
				r.push(note(id("b"), func(n *Note) { n.Title = "Порт четвёртый" }))
				sync1(t, m)
				if got := team(t, m); got.Notes != 1 || got.Error != "" || got.RejectedTotal != 0 {
					t.Errorf("status %+v", got)
				}
			})
		}
	}
}

// After a push without an answer no later refusal means that the note was not sent.
func TestUnclearPushStaysUnclear(t *testing.T) {
	together(t)
	hidden := func(t *testing.T, r remote) { r.git("", "config", "receive.hideRefs", "refs/heads/main") }
	for name, c := range map[string]struct {
		pushes, settings, report string
		prepare                  func(t *testing.T, r remote)
		retract                  bool
	}{
		"another author":              {pushes: "d", settings: anotherName},
		"another author of a removal": {pushes: "d", settings: anotherName, retract: true},
		"blocked":                     {pushes: "d", settings: "[user]\n\tname = " + fakeKey + "\n"},
		"another repository":          {pushes: "d", settings: "[url \"file:///nowhere\"]\n\tpushInsteadOf = file:\n"},
		"no time left":                {pushes: "d", prepare: func(t *testing.T, r remote) { pushRetries = 0 }},
		"no new commit":               {pushes: "d", prepare: func(t *testing.T, r remote) { t.Setenv("TEST_EXTRA_FILE", "mktree") }},
		"refused the next time":       {pushes: "d", prepare: hidden},
		"no report":                   {pushes: "d", settings: anotherName, report: "[remote failure] (remote failed to report status)"},
		"no report, an older Git":     {pushes: "d", settings: anotherName, report: "[remote rejected] (expecting report)"},
		"the repository is gone":      {pushes: "g"},
	} {
		t.Run(name, func(t *testing.T) {
			if apart(t) {
				return
			}
			defer func(before time.Duration) { pushRetries = before }(pushRetries)
			r := newRemote(t)
			r.push(note(id("a"), func(*Note) {}))
			m := colleague(t, r)
			p := Publication{Store: "team", ID: add(t, m, app, Note{Title: "Заметка"}).ID, Retract: c.retract}
			if c.retract {
				publish(t, m, Publication{ID: p.ID})
			}
			d, e := m.Publish(ctx, p)
			ok(t, e)
			pushes(t, r, c.pushes)
			t.Setenv("TEST_REPORT", c.report)
			if c.settings != "" {
				settingsAt(t, "TEST_AFTER", "push", c.settings)
			}
			if c.prepare != nil {
				c.prepare(t, r)
			}
			p.Hash, p.Accept = d.Hash, true
			sent, e := m.Publish(ctx, p)
			if e == nil || !strings.HasPrefix(e.Error(), "неизвестно, ушла ли заметка: ") || strings.Contains(e.Error(), "не отправлена") || strings.Contains(e.Error(), fakeKey) {
				t.Errorf("%+v %v", sent, e)
			}
			if name == "the repository is gone" {
				ok(t, os.Rename(r.dir+".gone", r.dir))
				if sent, e = m.Publish(ctx, p); e != nil || !sent.Published || sent.Commit != r1(r) {
					t.Errorf("repeated: %+v %v", sent, e)
				}
			}
		})
	}
}

// The server has answered for the branch: this is a refusal, and nothing unclear is left.
func TestRefusalOfTheServerIsCertain(t *testing.T) {
	together(t)
	for name, c := range map[string]struct{ pushes, settings, reason string }{
		"the server does not allow it": {"", "", "[remote rejected]"},
		"a rival, then another author": {"r", anotherName, "изменились"},
		"a rival, then no identity":    {"r", "[user]\n\tname =\n\temail =\n", "user.name"},
	} {
		t.Run(name, func(t *testing.T) {
			if apart(t) {
				return
			}
			r := newRemote(t)
			r.push(note(id("a"), func(*Note) {}))
			m := colleague(t, r)
			p := Publication{Store: "team", ID: add(t, m, app, Note{Title: "Заметка"}).ID}
			d, e := m.Publish(ctx, p)
			ok(t, e)
			if pushes(t, r, c.pushes); c.pushes == "" {
				r.git("", "config", "receive.hideRefs", "refs/heads/main")
			} else {
				settingsAt(t, "TEST_AFTER", "push", c.settings)
			}
			p.Hash, p.Accept = d.Hash, true
			if _, e = m.Publish(ctx, p); e == nil || !strings.HasPrefix(e.Error(), "заметка не отправлена: ") || !strings.Contains(e.Error(), c.reason) || strings.Contains(e.Error(), "неизвестно") {
				t.Errorf("%v", e)
			}
			if files := r.files(); len(files) != 2 {
				t.Errorf("the repository has %v", files)
			}
		})
	}
}

// Reading is allowed and writing is not: a usual mistake of the first connection. It is found
// before the push, so a person does not withdraw keys that have not left the computer.
func TestNoRightToWrite(t *testing.T) {
	if apart(t) {
		return
	}
	r := newRemote(t)
	play(t, "ssh")
	t.Setenv("TEST_SSH_REPOSITORY", r.dir)
	m := manager(t)
	m.http = &http.Client{Transport: server(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) })}
	noRight(t, r, m, "git@git.example.org:Team/Notes.git", "denied to reader", func(no string) { t.Setenv("TEST_SSH_READ_ONLY", no) })
}
func noRight(t *testing.T, r remote, m *Manager, address, reason string, readOnly func(no string)) {
	t.Helper()
	r.push(note(id("a"), func(*Note) {}))
	ok(t, m.AddTeam(ctx, "team", address, "main"))
	ok(t, m.Allow("team", app.Key, true))
	for _, p := range []Publication{{Store: "team", ID: add(t, m, app, Note{Title: "Заметка"}).ID}, {Store: "team", ID: id("a"), Retract: true}} {
		d, e := m.Publish(ctx, p)
		ok(t, e)
		p.Hash, p.Accept = d.Hash, true
		readOnly("1")
		before := r1(r)
		if _, e = m.Publish(ctx, p); e == nil || !strings.HasPrefix(e.Error(), "заметка не отправлена: нет права записи в репозиторий") || !strings.Contains(e.Error(), reason) || r1(r) != before {
			t.Errorf("read only, %+v: %v", p, e)
		}
		readOnly("")
		if sent, e := m.Publish(ctx, p); e != nil || sent.Commit != r1(r) {
			t.Errorf("the right is given: %+v %v", sent, e)
		}
	}
}

// The same with the HTTPS client and server of Git itself.
func TestNoRightToWriteOverHTTPS(t *testing.T) {
	if apart(t) {
		return
	}
	free, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil && os.Getenv("CI") == "" {
		t.Skip("no ports in a session of an agent: ", e)
	}
	ok(t, e)
	free.Close()
	program, e := exec.LookPath("git")
	ok(t, e)
	r := newRemote(t)
	r.git("", "config", "http.receivepack", "true")
	addSettings(t, "[http]\n\tsslVerify = false\n[credential]\n\thelper =\n\thelper = \"!f() { echo username=reader; echo password=x; }; f\"\n")
	t.Setenv("NO_PROXY", "127.0.0.1")
	t.Setenv("no_proxy", "127.0.0.1")
	backend := &cgi.Handler{Path: program, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + filepath.ToSlash(filepath.Dir(r.dir)), "GIT_HTTP_EXPORT_ALL=1"}}
	var readOnly atomic.Bool
	var received atomic.Int32
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _, known := r.BasicAuth()
		switch write := strings.Contains(r.URL.String(), "git-receive-pack"); {
		case !known:
			w.Header().Set("WWW-Authenticate", `Basic realm="notes"`)
			w.WriteHeader(401)
			return
		case write && readOnly.Load():
			w.WriteHeader(403)
			return
		case write && r.Method == "POST":
			received.Add(1)
		}
		backend.ServeHTTP(w, r)
	}))
	defer s.Close()
	m := manager(t)
	m.http = s.Client()
	noRight(t, r, m, s.URL+"/team.git", "403", func(no string) { readOnly.Store(no != "") })
	if got := received.Load(); got != 2 { // two publications: the question before each one has sent nothing
		t.Errorf("the server has received %d pushes", got)
	}
}

// The repository disappears before the push: nothing was sent, but the rights are not the reason.
func TestNoAnswerBeforeThePush(t *testing.T) {
	r := newRemote(t)
	m := colleague(t, r)
	p := Publication{Store: "team", ID: add(t, m, app, Note{Title: "Заметка"}).ID}
	d, e := m.Publish(ctx, p)
	ok(t, e)
	pushes(t, r, "")
	t.Setenv("TEST_CHECK", "gone")
	p.Hash, p.Accept = d.Hash, true
	if _, e = m.Publish(ctx, p); e == nil || !strings.HasPrefix(e.Error(), "заметка не отправлена: ") || strings.Contains(e.Error(), "права записи") {
		t.Errorf("%v", e)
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
	if apart(t) {
		return
	}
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
	together(t)
	for _, letters := range []string{"rrrrrrr", "dr"} { // in the second case the first push is lost on the way
		t.Run(letters, func(t *testing.T) {
			if apart(t) {
				return
			}
			r := newRemote(t)
			r.push(note(id("a"), func(*Note) {}))
			m := colleague(t, r)
			n := add(t, m, app, Note{Title: "Заметка"})
			pushes(t, r, letters)
			if sent := publish(t, m, Publication{ID: n.ID}); r1(r) != sent.Commit || len(r.files()) != 3 {
				t.Errorf("sent %s, the repository has %s with %v", sent.Commit, r1(r), r.files())
			}
		})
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
