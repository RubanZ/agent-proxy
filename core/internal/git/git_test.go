package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Addresses must agree with Git itself, whatever rules the user has.
func TestAddressesAreThoseOfGit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "repo")
	config := filepath.Join(t.TempDir(), "config")
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	const address = "https://github.com/Team/Notes.git"
	for name, rules := range map[string]string{
		"no rules":             "",
		"ssh":                  "[url \"git@github.com:\"]\n\tinsteadOf = https://github.com/\n",
		"only for push":        "[url \"git@github.com:\"]\n\tpushInsteadOf = https://github.com/\n",
		"the longest wins":     "[url \"ssh://a/\"]\n\tinsteadOf = https://github.com/Team/\n[url \"ssh://b/\"]\n\tinsteadOf = https://github.com/\n\tpushInsteadOf = https://\n",
		"several in one place": "[url \"ssh://a/\"]\n\tinsteadOf = gh:\n\tinsteadOf = https://github.com/\n\tpushInsteadOf = nothing\n",
		"everything":           "[url \"ssh://a/?\"]\n\tinsteadOf = \"\"\n",
		"another case":         "[URL \"ssh://a/\"]\n\tINSTEADOF = https://github.com/\n\tinsteadOf = HTTPS://GITHUB.COM/Team\n",
	} {
		if e := os.WriteFile(config, []byte(rules), 0600); e != nil {
			t.Fatal(e)
		}
		r := Repo{Dir: dir}
		read, write, e := r.Addresses(context.Background(), address) // works before the repository exists
		if e == nil {
			e = r.Init(context.Background())
		}
		if e == nil {
			_, e = r.Run(context.Background(), nil, "config", "remote.x.url", address)
		}
		if e != nil {
			t.Fatal(e)
		}
		want := func(args ...string) string {
			out, e := r.Run(context.Background(), nil, append([]string{"remote", "get-url"}, args...)...)
			if e != nil {
				t.Fatal(e)
			}
			return strings.TrimSpace(out)
		}
		if read != want("x") || write != want("--push", "x") {
			t.Errorf("%s: %s and %s, Git goes to %s and %s", name, read, write, want("x"), want("--push", "x"))
		}
		// Once fixed, the address does not depend on the rules any more.
		fixed, server := r.At(address)
		out, e := fixed.Run(context.Background(), nil, "ls-remote", "--get-url", server)
		if e != nil || strings.TrimSpace(out) != address || fixed.Protocols != "https" {
			t.Errorf("%s: fixed as %s %s %v", name, out, fixed.Protocols, e)
		}
	}
}

// Only an answer of the server for this branch is a refusal.
func TestPushTellsARefusalFromSilence(t *testing.T) {
	ctx := context.Background()
	config := filepath.Join(t.TempDir(), "config")
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	if e := os.WriteFile(config, []byte("[user]\n\tname = a\n\temail = a@example.org\n"), 0600); e != nil {
		t.Fatal(e)
	}
	run := func(r Repo, args ...string) string {
		t.Helper()
		out, e := r.Run(ctx, strings.NewReader(""), args...)
		if e != nil {
			t.Fatal(e)
		}
		return strings.TrimSpace(out)
	}
	remote, local := Repo{Dir: filepath.Join(t.TempDir(), "remote")}, Repo{Dir: filepath.Join(t.TempDir(), "local")}
	for _, r := range []Repo{remote, local} {
		if e := r.Init(ctx); e != nil {
			t.Fatal(e)
		}
	}
	tree := run(local, "hash-object", "-t", "tree", "-w", "--stdin")
	first, other := run(local, "commit-tree", "-m", "1", tree), run(local, "commit-tree", "-m", "2", tree)
	next := run(local, "commit-tree", "-m", "3", "-p", first, tree)
	push := func(dir, commit string) (bool, error) {
		path := filepath.ToSlash(dir)
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
		fixed, server := local.At("file://" + path)
		return fixed.Push(ctx, server, commit, "main")
	}
	if refused, e := push(remote.Dir, first); refused || e != nil || run(remote, "rev-parse", "main") != first {
		t.Errorf("accepted: %v %v", refused, e)
	}
	// The question sends nothing, and a colleague who was first does not mean a refusal.
	path := filepath.ToSlash(remote.Dir)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	for commit, where := range map[string]string{next: "on top", other: "behind"} {
		fixed, server := local.At("file://" + path)
		if e := fixed.MayPush(ctx, server, commit, "main"); e != nil || run(remote, "rev-parse", "main") != first {
			t.Errorf("may push %s: %v", where, e)
		}
		if _, e := remote.Run(ctx, nil, "cat-file", "-e", commit); e == nil {
			t.Errorf("the question has sent the commit %s", where)
		}
		fixed, server = local.At("file://" + path + "-none")
		if e := fixed.MayPush(ctx, server, commit, "main"); e == nil || strings.Contains(e.Error(), "права записи") {
			t.Errorf("no repository: %v", e)
		}
	}
	if refused, e := push(remote.Dir, other); !refused || e == nil || !strings.Contains(e.Error(), "[rejected]") {
		t.Errorf("somebody else was first: %v %v", refused, e)
	}
	if refused, e := push(remote.Dir+"-none", next); refused || e == nil {
		t.Errorf("no repository: %v %v", refused, e)
	}
	run(remote, "config", "receive.hideRefs", "refs/heads/main")
	if refused, e := push(remote.Dir, next); !refused || e == nil || !strings.Contains(e.Error(), "[remote rejected]") {
		t.Errorf("the server does not allow it: %v %v", refused, e)
	}
}

// The real ssh, started by Git as it starts it for a fetch, with settings of this test.
func TestSSHTargetIsThatOfGit(t *testing.T) {
	if _, e := exec.LookPath("ssh"); e != nil {
		t.Skip("no ssh")
	}
	dir := t.TempDir()
	settings := filepath.Join(dir, "ssh settings")
	if e := os.WriteFile(settings, []byte("Host work\n\tHostName Git.Example.org\n\tPort 2222\n\tUser alice\n"), 0600); e != nil {
		t.Fatal(e)
	}
	config := filepath.Join(dir, "config")
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, name := range []string{"GIT_SSH", "GIT_SSH_COMMAND"} {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}
	r := Repo{Dir: filepath.Join(dir, "none")}
	for _, c := range []struct{ options, user, host, port, want string }{
		{"", "", "work", "", "alice git.example.org 2222"},
		{"", "git", "work", "22", "git git.example.org 22"},
		{"", "git", "other.example.org", "", "git other.example.org 22"},
		{" -p 2200", "git", "other.example.org", "", "git other.example.org 2200"},
		{"", "", "other.example.org", "", " other.example.org 22"}, // the name of whoever runs it
	} {
		command := "ssh -F '" + filepath.ToSlash(settings) + "'" + c.options
		if e := os.WriteFile(config, []byte("[core]\n\tsshCommand = \""+command+"\"\n"), 0600); e != nil {
			t.Fatal(e)
		}
		user, host, port, e := r.SSHTarget(context.Background(), c.user, c.host, c.port)
		if c.user == "" && c.host != "work" {
			if user == "" {
				t.Error("no user")
			}
			user = ""
		}
		if got := user + " " + host + " " + port; e != nil || got != c.want {
			t.Errorf("%+v: %s %v", c, got, e)
		}
	}
	// Another client: it fails, says nothing or not everything.
	for _, command := range []string{"no-such-ssh", "true", "echo hostname", "echo port"} {
		t.Setenv("GIT_SSH_COMMAND", command)
		if user, host, port, e := r.SSHTarget(context.Background(), "git", "work", "22"); e == nil {
			t.Errorf("%s has answered: %s %s %s", command, user, host, port)
		}
	}
}
