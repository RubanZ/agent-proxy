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
	"time"

	"agentproxy.dev/core/internal/git"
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
	var in io.Reader = os.Stdin
	pushes, _ := os.ReadFile(os.Getenv("TEST_PUSHES"))
	if at("TEST_EXTRA_FILE") && len(pushes) == 0 {
		raw, _ := io.ReadAll(in)
		first, _, _ := strings.Cut(string(raw), "\t")
		in = strings.NewReader(string(raw) + first + "\textra\x00")
	}
	code := 0
	if len(pushes) > 0 && slices.Contains(args, "push") {
		if e := os.WriteFile(os.Getenv("TEST_PUSHES"), pushes[1:], 0600); e != nil {
			panic(e)
		}
		code = playPush(rune(pushes[0]), args)
	} else {
		code = runReal(in, args...)
	}
	if at("TEST_AFTER") {
		change()
	}
	return code
}

// playPush is one push that does not go as usual.
func playPush(what rune, args []string) int {
	repository := os.Getenv("TEST_REPOSITORY")
	commit := func(message, tree string) {
		c := exec.Command(os.Getenv("TEST_GIT"), "--git-dir="+repository, "commit-tree", "-p", "main", "-m", message, tree)
		out, e := c.Output()
		if e == nil {
			e = exec.Command(os.Getenv("TEST_GIT"), "--git-dir="+repository, "update-ref", "refs/heads/main", strings.TrimSpace(string(out))).Run()
		}
		if e != nil {
			panic(e)
		}
	}
	if what == 'r' { // a rival is first
		commit("rival", "main^{tree}")
		return runReal(os.Stdin, args...)
	}
	if what != 'd' { // dropped on the way to the server
		c := exec.Command(os.Getenv("TEST_GIT"), args...)
		if out, e := c.CombinedOutput(); e != nil {
			panic(string(out))
		}
	}
	switch what {
	case 'u': // a colleague undoes it at once
		commit("undo", "main~1^{tree}")
	case 'g': // the repository is gone
		if e := os.Rename(repository, repository+".gone"); e != nil {
			panic(e)
		}
	}
	// In all these cases the answer is lost, whatever the text for the person looks like.
	if report := os.Getenv("TEST_REPORT"); report != "" {
		fmt.Printf("To x\n!\t%s\t%s\nDone\n", args[len(args)-1], report)
	}
	fmt.Fprintln(os.Stderr, " ! [rejected] main -> main (fetch first)\nerror: the connection is lost")
	return 1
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

// playSSH is a server with one repository, and maybe with another one behind port 2222. It
// also answers what a name from the settings stands for.
func playSSH(args []string) int {
	if slices.Contains(args, "-G") {
		user, host, port := "local", args[len(args)-1], "22"
		if name, rest, ok := strings.Cut(host, "@"); ok {
			user, host = name, rest
		} else if strings.HasSuffix(host, "-alice") {
			user = "alice"
		}
		if i := slices.Index(args, "-p"); i >= 0 {
			port = args[i+1]
		} else if strings.HasSuffix(host, "-port") {
			port = "2222"
		}
		for _, end := range []string{"-work", "-alice", "-port"} {
			host = strings.TrimSuffix(host, end)
		}
		fmt.Printf("user %s\nhostname %s\nport %s\n", user, host, port)
		return 0
	}
	command, path, _ := strings.Cut(strings.TrimPrefix(args[len(args)-1], "git-"), " ")
	if strings.Trim(path, "'/") != "Team/Notes.git" {
		return 1
	}
	repository := os.Getenv("TEST_SSH_REPOSITORY")
	if other := os.Getenv("TEST_SSH_PORT_2222"); other != "" && slices.Contains(args, "2222") {
		repository = other
	}
	return runReal(os.Stdin, command, repository)
}

// play puts the programs of this file before the real ones.
func play(t *testing.T, names ...string) {
	t.Helper()
	real := os.Getenv("TEST_GIT") // a test may come here twice
	if real == "" {
		found, e := exec.LookPath("git")
		ok(t, e)
		real = found
	}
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

// The address may change only in ways that surely lead to the same place. A project key
// forgets the port, the user, the letter case and ".git"; here each of them may mean another
// server or another folder.
func TestSameRepository(t *testing.T) {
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
	for options, want := range map[string]string{"-i ~/key": "private", "-p 2222": "unknown"} {
		ok(t, os.WriteFile(os.Getenv("GIT_CONFIG_GLOBAL"), []byte(string(plain)+"[core]\n\tsshCommand = \\\""+ssh+"\\\" "+options+"\n"), 0600))
		ok(t, m.AddTeam(ctx, "team", address, "main"))
		if got := team(t, m).Visibility; got != want {
			t.Errorf("%s: %s, want %s", options, got, want)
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
	for _, base := range []string{"git@git.example.org:", "ssh://git@git.example.org/", "git@git.example.org-work:"} {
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
			addSettings(t, "[url \"ssh://git@git.example.org:22/\"]\n\tpushInsteadOf = https://git.example.org/\n")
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
	for _, retract := range []bool{false, true} {
		for _, filter := range []string{"true", "false"} { // whether the server can leave files out
			t.Run(fmt.Sprintf("retract %v, filter %s", retract, filter), func(t *testing.T) {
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
	for name, c := range map[string]struct{ pushes, settings, reason string }{
		"the server does not allow it": {"", "", "[remote rejected]"},
		"a rival, then another author": {"r", anotherName, "изменились"},
		"a rival, then no identity":    {"r", "[user]\n\tname =\n\temail =\n", "user.name"},
	} {
		t.Run(name, func(t *testing.T) {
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
	for _, letters := range []string{"rrrrrrr", "dr"} { // in the second case the first push is lost on the way
		r := newRemote(t)
		r.push(note(id("a"), func(*Note) {}))
		m := colleague(t, r)
		n := add(t, m, app, Note{Title: "Заметка"})
		pushes(t, r, letters)
		if sent := publish(t, m, Publication{ID: n.ID}); r1(r) != sent.Commit || len(r.files()) != 3 {
			t.Errorf("%s: sent %s, the repository has %s with %v", letters, sent.Commit, r1(r), r.files())
		}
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
