package addon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"agentproxy.dev/core/internal/git"
)

const (
	maxFiles     = 20000
	maxBytes     = 200 << 20
	fetchTimeout = 5 * time.Minute
)

// fetch downloads one commit and writes its files itself. There is no checkout, so
// Git hooks, smudge filters and submodules of the repository never get a chance to run.
func fetch(ctx context.Context, address, ref, dst string) (string, []string, error) {
	scheme, e := git.Protocol(address)
	if e != nil {
		return "", nil, e
	}
	if ref == "" {
		ref = "HEAD"
	}
	if !git.ValidRef(ref) {
		return "", nil, errors.New("недопустимая версия: нужны ветка, тег или коммит")
	}
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	bare, e := os.MkdirTemp("", "agentproxy-addon-")
	if e != nil {
		return "", nil, e
	}
	defer os.RemoveAll(bare)
	repo := git.Repo{Dir: bare, Protocols: scheme}
	if e = repo.Init(ctx); e != nil {
		return "", nil, e
	}
	if _, e = repo.Run(ctx, nil, "fetch", "-q", "--depth=1", "--no-tags", "--no-write-commit-graph", "--", address, ref); e != nil {
		return "", nil, e
	}
	out, e := repo.Run(ctx, nil, "rev-parse", "--verify", "FETCH_HEAD^{commit}")
	if e != nil {
		return "", nil, e
	}
	commit := strings.TrimSpace(out)
	listing, e := repo.Tree(ctx, commit, "-r", "-l")
	if e != nil {
		return "", nil, e
	}
	var entries []git.Entry
	var names, ids, warnings []string
	var total int64
	for _, item := range listing {
		if item.Type == "commit" {
			warnings = append(warnings, "вложенный репозиторий "+clean(item.Name)+" не скачан")
			continue
		}
		total += item.Size
		entries, names, ids = append(entries, item), append(names, item.Name), append(ids, item.ID)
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
	links := map[string]string{}
	e = repo.Blobs(ctx, ids, func(i int, _ int64, body io.Reader) error {
		item := entries[i]
		if item.Mode == "120000" {
			raw, e := io.ReadAll(body)
			links[item.Name] = string(raw)
			return e
		}
		perm := os.FileMode(0600)
		if item.Mode == "100755" {
			perm = 0700
		}
		target := filepath.Join(dst, filepath.FromSlash(item.Name))
		if e := os.MkdirAll(filepath.Dir(target), 0700); e != nil {
			return e
		}
		out, e := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
		if e != nil {
			return e
		}
		_, e = io.Copy(out, body)
		return errors.Join(e, out.Close())
	})
	if e != nil {
		return "", nil, e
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
