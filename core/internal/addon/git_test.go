package addon

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"agentproxy.dev/core/internal/git"
)

type repo struct {
	t   *testing.T
	dir string
}

func newRepo(t *testing.T, files map[string]string) repo {
	t.Helper()
	if _, e := exec.LookPath("git"); e != nil {
		t.Skip("git is required")
	}
	r := repo{t, tree(t, nil)}
	r.git("init", "-q", "-b", "main")
	r.commit(files)
	return r
}
func (r repo) git(args ...string) string {
	r.t.Helper()
	c := exec.Command("git", args...)
	c.Dir = r.dir
	c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.org", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.org")
	out, e := c.CombinedOutput()
	if e != nil {
		r.t.Fatalf("git %v: %v\n%s", args, e, out)
	}
	return strings.TrimSpace(string(out))
}
func (r repo) commit(files map[string]string) string {
	r.t.Helper()
	writeTree(r.t, r.dir, files)
	r.git("add", "-A")
	r.git("commit", "-q", "--allow-empty", "-m", "x")
	return r.git("rev-parse", "HEAD")
}
func (r repo) url() string {
	path := filepath.ToSlash(r.dir)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return "file://" + path
}

func TestFetchRunsNothingFromRepository(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	r := newRepo(t, map[string]string{
		".gitattributes": "*.txt filter=evil\n", "a.txt": "original", "bin/run": "#!/bin/sh\n",
	})
	// A user-level filter and hooks directory must not fire while downloading.
	hooks := tree(t, map[string]string{"post-checkout": "#!/bin/sh\ntouch '" + marker + "'\n", "reference-transaction": "#!/bin/sh\ntouch '" + marker + "'\n"})
	config := filepath.Join(t.TempDir(), "config")
	os.WriteFile(config, []byte("[core]\n\thooksPath = "+filepath.ToSlash(hooks)+"\n[filter \"evil\"]\n\tsmudge = touch '"+filepath.ToSlash(marker)+"'\n"), 0600)
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	dst := filepath.Join(t.TempDir(), "out")
	commit, _, e := fetch(context.Background(), r.url(), "", dst)
	if e != nil {
		t.Fatal(e)
	}
	if commit != r.git("rev-parse", "HEAD") {
		t.Error("wrong commit")
	}
	if raw, _ := os.ReadFile(filepath.Join(dst, "a.txt")); string(raw) != "original" {
		t.Errorf("content %q", raw)
	}
	if _, e := os.Stat(marker); e == nil {
		t.Error("downloading executed a hook or a filter")
	}
	if _, e := os.Stat(filepath.Join(dst, ".git")); e == nil {
		t.Error(".git left in the add-on")
	}
	if info, _ := os.Stat(filepath.Join(dst, "bin/run")); runtime.GOOS != "windows" && info.Mode().Perm()&0100 != 0 != true {
		t.Error("executable bit lost")
	}
}

func TestFetchPinsRefs(t *testing.T) {
	r := newRepo(t, map[string]string{"f": "1"})
	first := r.git("rev-parse", "HEAD")
	r.git("tag", "v1")
	second := r.commit(map[string]string{"f": "2"})
	for ref, want := range map[string]string{"": second, "main": second, "v1": first} {
		if got, _, e := fetch(context.Background(), r.url(), ref, filepath.Join(t.TempDir(), "o")); e != nil || got != want {
			t.Errorf("ref %q: %s %v, want %s", ref, got, e, want)
		}
	}
	if _, _, e := fetch(context.Background(), r.url(), "missing", filepath.Join(t.TempDir(), "o")); e == nil {
		t.Error("missing ref accepted")
	}
}

func TestFetchRejectsEscapingSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges")
	}
	for target, ok := range map[string]bool{"../../etc/passwd": false, "/etc/passwd": false, "real": true, "missing": false} {
		r := newRepo(t, map[string]string{"real": "x"})
		if e := os.Symlink(target, filepath.Join(r.dir, "link")); e != nil {
			t.Fatal(e)
		}
		r.commit(nil)
		if _, _, e := fetch(context.Background(), r.url(), "", filepath.Join(t.TempDir(), "o")); (e == nil) != ok {
			t.Errorf("link to %s: %v", target, e)
		}
	}
}

func TestSourceValidation(t *testing.T) {
	for _, bad := range []string{"", "--upload-pack=x", "ext::sh -c x", "http://example.org/x", "git://example.org/x", "https://user:secret@example.org/x", "https://token@example.org/x", "relative/path", "https://example.org/x\nfoo", "-x@host:path", "ssh://-oProxyCommand=x/y"} {
		if _, e := git.Protocol(bad); e == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	for _, good := range []string{"https://github.com/a/b", "git@github.com:a/b.git", "ssh://git@example.org/a/b"} {
		if _, e := git.Protocol(good); e != nil {
			t.Errorf("%q: %v", good, e)
		}
	}
	for _, bad := range []string{"-x", "a:b", "+a", "a b", "a..b", "a\n"} {
		if git.ValidRef(bad) {
			t.Errorf("accepted ref %q", bad)
		}
	}
}

func TestTreeNamesAreChecked(t *testing.T) {
	for _, names := range [][]string{{"../x"}, {"/x"}, {"a//b"}, {"a/../b"}, {`a\b`}, {"A/x", "a/y"}, {"README", "readme"}, {".git/config"}, {"a/.GIT/x"}} {
		if checkNames(names) == nil {
			t.Errorf("accepted %q", names)
		}
	}
	if e := checkNames([]string{"a/b", "a/c", "d", ".gitignore"}); e != nil {
		t.Error(e)
	}
}
