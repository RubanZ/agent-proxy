package addon

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	maxFiles     = 20000
	maxBytes     = 200 << 20
	fetchTimeout = 5 * time.Minute
)

var scpAddress = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*@[A-Za-z0-9][A-Za-z0-9.-]*:[^:\s][^\s]*$`)

// protocol returns the only Git transport allowed for this address.
func protocol(raw string) (string, error) {
	if raw == "" || strings.HasPrefix(raw, "-") || strings.ContainsFunc(raw, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", errors.New("нужен адрес репозитория Git")
	}
	if scpAddress.MatchString(raw) {
		return "ssh", nil
	}
	u, e := url.Parse(raw)
	if e != nil {
		return "", errors.New("нужен адрес репозитория Git")
	}
	_, password := u.User.Password()
	switch {
	case u.Scheme == "https" && u.Host != "" && u.User == nil:
	case u.Scheme == "ssh" && u.Host != "" && !strings.HasPrefix(u.Host, "-") && !password && !strings.HasPrefix(u.User.Username(), "-"):
	case u.Scheme == "file" && u.Host == "" && u.Path != "":
	default:
		return "", errors.New("поддерживаются адреса https://, ssh://, git@host:path и file:// без пароля и токена; доступ настройте в Git")
	}
	return u.Scheme, nil
}
func validRef(ref string) bool {
	return ref == "" || regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./-]{0,199}$`).MatchString(ref) && !strings.Contains(ref, "..")
}

// fetch downloads one commit and writes its files itself. There is no checkout, so
// Git hooks, smudge filters and submodules of the repository never get a chance to run.
func fetch(ctx context.Context, address, ref, dst string) (string, []string, error) {
	scheme, e := protocol(address)
	if e != nil {
		return "", nil, e
	}
	if !validRef(ref) {
		return "", nil, errors.New("недопустимая версия: нужны ветка, тег или коммит")
	}
	if ref == "" {
		ref = "HEAD"
	}
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	bare, e := os.MkdirTemp("", "agentproxy-addon-")
	if e != nil {
		return "", nil, e
	}
	defer os.RemoveAll(bare)
	command := func(args ...string) *exec.Cmd {
		c := exec.CommandContext(ctx, "git", append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false", "-c", "maintenance.auto=false", "-c", "gc.auto=0", "-c", "fetch.recurseSubmodules=false"}, args...)...)
		c.Dir = bare
		c.WaitDelay = time.Second
		for _, item := range os.Environ() {
			if !strings.HasPrefix(item, "GIT_") || strings.HasPrefix(item, "GIT_SSH") || strings.HasPrefix(item, "GIT_CONFIG_GLOBAL=") || strings.HasPrefix(item, "GIT_CONFIG_NOSYSTEM=") {
				c.Env = append(c.Env, item)
			}
		}
		c.Env = append(c.Env, "GIT_DIR="+bare, "GIT_ALLOW_PROTOCOL="+scheme, "GIT_TERMINAL_PROMPT=0", "GIT_LFS_SKIP_SMUDGE=1", "GIT_NO_REPLACE_OBJECTS=1")
		return c
	}
	run := func(args ...string) ([]byte, error) {
		var stderr bytes.Buffer
		c := command(args...)
		c.Stderr = &stderr
		out, e := c.Output()
		if e != nil {
			if errors.Is(e, exec.ErrNotFound) {
				return nil, errors.New("не найден git")
			}
			return nil, fmt.Errorf("git: %s", clip(clean(strings.TrimSpace(stderr.String())), 500))
		}
		return out, nil
	}
	if _, e = run("init", "-q", "--bare", "--template=", bare); e != nil {
		return "", nil, e
	}
	if _, e = run("fetch", "-q", "--depth=1", "--no-tags", "--no-write-commit-graph", "--", address, ref); e != nil {
		return "", nil, e
	}
	out, e := run("rev-parse", "--verify", "FETCH_HEAD^{commit}")
	if e != nil {
		return "", nil, e
	}
	commit := strings.TrimSpace(string(out))
	listing, e := run("ls-tree", "-r", "-l", "-z", "--full-tree", commit)
	if e != nil {
		return "", nil, e
	}
	type entry struct {
		mode, sha, name string
		size            int64
	}
	var entries []entry
	var names, warnings []string
	var total int64
	for _, line := range strings.Split(strings.TrimSuffix(string(listing), "\x00"), "\x00") {
		meta, name, ok := strings.Cut(line, "\t")
		f := strings.Fields(meta)
		if !ok || len(f) != 4 {
			continue
		}
		if f[1] == "commit" {
			warnings = append(warnings, "вложенный репозиторий "+clean(name)+" не скачан")
			continue
		}
		size, _ := strconv.ParseInt(f[3], 10, 64)
		total += size
		entries = append(entries, entry{f[0], f[2], name, size})
		names = append(names, name)
	}
	if len(entries) == 0 || len(entries) > maxFiles || total > maxBytes {
		return "", nil, errors.New("репозиторий пуст или превышает лимит: 20 000 файлов, 200 МиБ")
	}
	if e = checkNames(names); e != nil {
		return "", nil, e
	}
	if e = os.MkdirAll(dst, 0700); e != nil {
		return "", nil, e
	}
	cat := command("cat-file", "--batch")
	var ids strings.Builder
	for _, item := range entries {
		ids.WriteString(item.sha + "\n")
	}
	cat.Stdin = strings.NewReader(ids.String())
	pipe, e := cat.StdoutPipe()
	if e != nil {
		return "", nil, e
	}
	if e = cat.Start(); e != nil {
		return "", nil, e
	}
	defer func() { cancel(); cat.Wait() }()
	r := bufio.NewReader(pipe)
	links := map[string]string{}
	for _, item := range entries {
		header, e := r.ReadString('\n')
		f := strings.Fields(header)
		if e != nil || len(f) != 3 || f[0] != item.sha || f[1] != "blob" || f[2] != strconv.FormatInt(item.size, 10) {
			return "", nil, errors.New("git: содержимое коммита не прочитано")
		}
		body := io.LimitReader(r, item.size)
		target := filepath.Join(dst, filepath.FromSlash(item.name))
		if item.mode == "120000" {
			raw, e := io.ReadAll(body)
			if e != nil {
				return "", nil, e
			}
			links[item.name] = string(raw)
		} else {
			perm := os.FileMode(0600)
			if item.mode == "100755" {
				perm = 0700
			}
			if e = os.MkdirAll(filepath.Dir(target), 0700); e != nil {
				return "", nil, e
			}
			out, e := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
			if e != nil {
				return "", nil, e
			}
			_, e = io.Copy(out, body)
			if e = errors.Join(e, out.Close()); e != nil {
				return "", nil, e
			}
		}
		if _, e = r.Discard(1); e != nil {
			return "", nil, errors.New("git: содержимое коммита не прочитано")
		}
	}
	// Links come last: no file is ever written through one.
	for _, name := range sortedKeys(links) {
		target := links[name]
		if path.IsAbs(target) || strings.Contains(target, "\\") || !filepath.IsLocal(filepath.FromSlash(path.Join(path.Dir(name), target))) {
			return "", nil, fmt.Errorf("ссылка %s ведёт за пределы дополнения", clean(name))
		}
		file := filepath.Join(dst, filepath.FromSlash(name))
		if e = os.MkdirAll(filepath.Dir(file), 0700); e != nil {
			return "", nil, e
		}
		if e = os.Symlink(filepath.FromSlash(target), file); e != nil {
			return "", nil, fmt.Errorf("ссылка %s не создана: %w", clean(name), e)
		}
	}
	root, e := filepath.EvalSymlinks(dst)
	if e != nil {
		return "", nil, e
	}
	for name := range links {
		resolved, e := filepath.EvalSymlinks(filepath.Join(dst, filepath.FromSlash(name)))
		if e != nil || !within(root, resolved) {
			return "", nil, fmt.Errorf("ссылка %s ведёт за пределы дополнения или в никуда", clean(name))
		}
	}
	return commit, warnings, nil
}

// checkNames rejects paths that escape the target or collide on a case-insensitive disk.
func checkNames(names []string) error {
	seen := map[string]string{}
	for _, name := range names {
		if name == "" || path.IsAbs(name) || path.Clean(name) != name || strings.ContainsAny(name, "\\\x00") || !filepath.IsLocal(filepath.FromSlash(name)) || runtime.GOOS == "windows" && strings.ContainsAny(name, `:*?"<>|`) {
			return fmt.Errorf("недопустимый путь в репозитории: %s", clean(name))
		}
		for dir := name; dir != "."; dir = path.Dir(dir) {
			if strings.EqualFold(path.Base(dir), ".git") {
				return fmt.Errorf("недопустимый путь в репозитории: %s", clean(name))
			}
			low := strings.ToLower(dir)
			if other, ok := seen[low]; ok && other != dir {
				return fmt.Errorf("пути %s и %s различаются только регистром", clean(other), clean(dir))
			}
			seen[low] = dir
		}
	}
	return nil
}
