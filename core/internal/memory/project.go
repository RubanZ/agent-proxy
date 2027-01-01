package memory

import (
	"context"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Project says where a session works. The CLI finds it, not the service: on a Mac
// the service may have no access to the folder that the user's terminal has.
type Project struct {
	Key    string `json:"key"`            // repository address or folder:<path>
	Folder string `json:"folder"`         // selects the store
	Root   string `json:"root,omitempty"` // main working copy of a worktree
	// Custom means that the session itself chose a provider address or a profile.
	Custom bool `json:"custom,omitempty"`
}

// folderGit asks Git about the working copy of the user.
func folderGit(ctx context.Context, dir string, args ...string) (string, error) {
	c := exec.CommandContext(ctx, "git", args...)
	c.Dir = dir
	c.WaitDelay = 100 * time.Millisecond
	for _, item := range os.Environ() {
		// A parent git process may point these at another repository.
		if !strings.HasPrefix(item, "GIT_") || strings.HasPrefix(item, "GIT_CONFIG_") {
			c.Env = append(c.Env, item)
		}
	}
	out, e := c.Output()
	return strings.TrimSpace(string(out)), e
}

// Head is the current commit of a folder, empty outside Git.
func Head(dir string) string {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	commit, e := folderGit(ctx, dir, "rev-parse", "--verify", "-q", "HEAD")
	if e != nil {
		return ""
	}
	return commit
}

// Identify gives every working copy of a repository the same key.
func Identify(ctx context.Context, dir string) (Project, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	dir, e := filepath.Abs(dir)
	if e == nil {
		dir, e = filepath.EvalSymlinks(dir)
	}
	if e != nil {
		return Project{}, errors.New("папка проекта не найдена")
	}
	p := Project{Key: "folder:" + filepath.ToSlash(dir), Folder: dir}
	inside := false
	for at := dir; ; at = filepath.Dir(at) {
		if _, e := os.Lstat(filepath.Join(at, ".git")); e == nil {
			inside = true
		}
		if inside || filepath.Dir(at) == at {
			break
		}
	}
	if !inside {
		return p, nil
	}
	common, e := folderGit(ctx, dir, "rev-parse", "--git-common-dir")
	if e != nil {
		// Falling back to the folder would split the notes of one project.
		return Project{}, errors.New("git не смог прочитать репозиторий проекта")
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(dir, common)
	}
	if real, e := filepath.EvalSymlinks(common); e == nil {
		common = real
	}
	p.Root = strings.TrimSuffix(common, string(filepath.Separator)+".git")
	p.Key = "folder:" + filepath.ToSlash(p.Root)
	remotes, e := folderGit(ctx, dir, "remote")
	if e != nil {
		return Project{}, errors.New("git не смог прочитать адрес репозитория")
	}
	names := strings.Fields(remotes)
	if len(names) == 0 {
		return p, nil
	}
	name := names[0]
	for _, n := range names {
		if n == "origin" {
			name = n
		}
	}
	address, e := folderGit(ctx, dir, "remote", "get-url", name)
	if e != nil {
		return Project{}, errors.New("git не смог прочитать адрес репозитория")
	}
	if key := repository(ctx, address); key != "" {
		p.Key = key
	}
	return p, nil
}

var scp = regexp.MustCompile(`^(?:[^@/\\:]+@)?([A-Za-z0-9._-]{2,}):(.+)$`)

// sshHost resolves a name from the user's SSH settings, often one per account.
func sshHost(ctx context.Context, host string) string {
	c := exec.CommandContext(ctx, "ssh", "-G", "--", host)
	c.WaitDelay = 100 * time.Millisecond
	out, _ := c.Output()
	for _, line := range strings.Split(string(out), "\n") {
		if real, ok := strings.CutPrefix(strings.TrimSpace(line), "hostname "); ok {
			host = real
		}
	}
	return host
}

// sameRepository tells whether two addresses lead to one repository. SSH and HTTPS have their
// own ports, but another port of HTTPS is another server.
func sameRepository(ctx context.Context, a, b string) bool {
	if a == b {
		return true
	}
	one, e := url.Parse(a)
	two, e2 := url.Parse(b)
	if e == nil && e2 == nil && one.Scheme == "https" && two.Scheme == "https" && !strings.EqualFold(one.Host, two.Host) {
		return false
	}
	keys := func(address string) []string {
		out := []string{repository(ctx, address)}
		if host, path, ssh := locate(ctx, address); ssh { // a name such as github.com-work
			out = append(out, repository(ctx, "ssh://"+sshHost(ctx, host)+"/"+path))
		}
		return out
	}
	others := keys(b)
	return slices.ContainsFunc(keys(a), func(key string) bool { return key != "" && slices.Contains(others, key) })
}

// locate finds the server and the path in an address. Names that only SSH uses are
// replaced with those of the website.
func locate(ctx context.Context, address string) (host, path string, ssh bool) {
	if u, e := url.Parse(address); e == nil && u.Host != "" && u.Scheme != "file" {
		host, path, ssh = u.Hostname(), u.Path, strings.Contains(u.Scheme, "ssh")
	} else if m := scp.FindStringSubmatch(address); m != nil && !strings.Contains(address, "://") {
		host, path, ssh = m[1], m[2], true
	} else {
		return "", "", false
	}
	if ssh && !strings.Contains(host, ".") {
		host = sshHost(ctx, host)
	}
	switch host = strings.ToLower(host); host {
	case "ssh.github.com":
		host = "github.com"
	case "altssh.gitlab.com":
		host = "gitlab.com"
	case "altssh.bitbucket.org":
		host = "bitbucket.org"
	case "ssh.dev.azure.com":
		host = "dev.azure.com"
	}
	return host, strings.Trim(path, "/"), ssh
}

// repository reduces SSH and HTTPS addresses to host/path without credentials. An
// empty result means a local repository. Ports differ between the two protocols of
// one server, and letter case rarely matters, so both are ignored.
func repository(ctx context.Context, address string) string {
	host, path, ssh := locate(ctx, address)
	path = strings.TrimSuffix(strings.ToLower(path), ".git")
	if host == "dev.azure.com" {
		path = strings.Replace(strings.TrimPrefix(path, "v3/"), "/_git/", "/", 1)
	}
	if !ssh {
		path = strings.TrimPrefix(path, "scm/") // Bitbucket Server
	}
	if path == "" {
		return ""
	}
	return host + "/" + path
}
