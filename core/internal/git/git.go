// Package git runs the user's Git in bare repositories that only AgentProxy uses. There is
// no checkout, so hooks, filters, LFS and submodules of a repository never get a chance to run.
package git

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"agentproxy.dev/core/internal/platform"
)

var scpAddress = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*@[A-Za-z0-9][A-Za-z0-9.-]*:[^:\s][^\s]*$`)

// Protocol returns the only Git transport allowed for this address.
func Protocol(raw string) (string, error) {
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

var ref = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./-]{0,199}$`)

// ValidRef accepts a branch, a tag or a commit, but never an option or a refspec.
func ValidRef(name string) bool { return ref.MatchString(name) && !strings.Contains(name, "..") }

type Repo struct {
	Dir       string
	Protocols string   // allowed transports, separated by colons
	Options   []string // more settings as name=value
	Env       []string
	// Unattended commands run in the service: nobody answers a question, and helpers
	// such as ssh stop together with the command. In a terminal ssh may still ask.
	Unattended bool
}

// command returns a function to call after the process ends: it stops helpers left behind.
func (r Repo) command(ctx context.Context, args ...string) (*exec.Cmd, func()) {
	settings := append([]string{"core.hooksPath=" + os.DevNull, "core.fsmonitor=false", "maintenance.auto=false", "gc.auto=0", "fetch.recurseSubmodules=false"}, r.Options...)
	var all []string
	for _, s := range settings {
		all = append(all, "-c", s)
	}
	c := exec.CommandContext(ctx, "git", append(all, args...)...)
	stop := func() {}
	if c.WaitDelay = time.Second; r.Unattended {
		stop = platform.OwnTree(c)
	}
	c.Dir = os.TempDir() // the repository may not exist yet
	for _, item := range os.Environ() {
		if !strings.HasPrefix(item, "GIT_") || strings.HasPrefix(item, "GIT_SSH") || strings.HasPrefix(item, "GIT_CONFIG_GLOBAL=") || strings.HasPrefix(item, "GIT_CONFIG_NOSYSTEM=") {
			c.Env = append(c.Env, item)
		}
	}
	c.Env = append(c.Env, "GIT_DIR="+r.Dir, "GIT_ALLOW_PROTOCOL="+r.Protocols, "GIT_TERMINAL_PROMPT=0", "GIT_LFS_SKIP_SMUDGE=1", "GIT_NO_REPLACE_OBJECTS=1")
	if r.Unattended {
		c.Env = append(c.Env, "GIT_ASKPASS=", "SSH_ASKPASS_REQUIRE=never", "GCM_INTERACTIVE=never")
	}
	c.Env = append(c.Env, r.Env...)
	return c, stop
}

// Run returns the output of one command, also if it has failed. The input may be nil.
func (r Repo) Run(ctx context.Context, input io.Reader, args ...string) (string, error) {
	var stderr bytes.Buffer
	c, stop := r.command(ctx, args...)
	c.Stdin, c.Stderr = input, &stderr
	out, e := c.Output()
	stop()
	switch {
	case e == nil:
		return string(out), nil
	case errors.Is(e, exec.ErrNotFound):
		return "", errors.New("не найден git")
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "", errors.New("git не ответил вовремя")
	case ctx.Err() != nil:
		return "", ctx.Err()
	}
	return string(out), fmt.Errorf("git: %s", printable(strings.TrimSpace(stderr.String()), 500))
}

// Push sends a commit to a branch, never by force: the server accepts it only on top of what
// it has. The push is surely refused only if Git reports an answer for this branch. After any
// other failure the commit may have been accepted.
func (r Repo) Push(ctx context.Context, server, commit, branch string) (refused bool, e error) {
	return r.push(ctx, server, commit, branch)
}

// MayPush asks whether the server lets this user write. Git connects as for a push, but sends
// neither the commit nor a request to change the branch.
func (r Repo) MayPush(ctx context.Context, server, commit, branch string) error {
	refused, e := r.push(ctx, server, commit, branch, "--dry-run")
	if e == nil || refused { // refused: a colleague was first, so the server has let us in
		return nil
	}
	// Servers explain this in different words, so reading is tried: it needs the other right.
	if _, unread := r.Run(ctx, nil, "ls-remote", "-q", server, "refs/heads/"+branch); unread == nil {
		return fmt.Errorf("нет права записи в репозиторий: %w", e)
	}
	return e
}

func (r Repo) push(ctx context.Context, server, commit, branch string, more ...string) (refused bool, e error) {
	target := commit + ":refs/heads/" + branch
	args := append([]string{"push", "-q", "--porcelain", "--no-verify", "--no-signed", "--no-follow-tags", "--no-recurse-submodules"}, more...)
	out, e := r.Run(ctx, nil, append(args, server, target)...)
	if e == nil {
		return false, nil
	}
	for _, line := range strings.Split(out, "\n") {
		answer, found := strings.CutPrefix(line, "!\t"+target+"\t")
		// Over HTTPS an older Git also says "remote rejected" if the server has not reported anything.
		if found && (strings.HasPrefix(answer, "[rejected]") || strings.HasPrefix(answer, "[remote rejected]") && !strings.Contains(answer, "(expecting report)")) {
			return true, fmt.Errorf("%w %s", e, printable(answer, 200))
		}
	}
	return false, e
}

// printable keeps the text of a server from driving the terminal or hiding what it says.
func printable(s string, limit int) string {
	text := []rune(strings.Map(func(r rune) rune {
		switch {
		case r == '\n', r == '\t', r == '\r':
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			return unicode.ReplacementChar
		}
		return r
	}, s))
	if len(text) > limit {
		return string(text[:limit]) + "…"
	}
	return string(text)
}

// Addresses tells where Git goes to read and to write for this address. The user's rules
// url.*.insteadOf and pushInsteadOf may replace its beginning; the longest one wins.
func (r Repo) Addresses(ctx context.Context, address string) (read, write string, e error) {
	out, e := r.Run(ctx, nil, "config", "--list", "-z")
	if e != nil {
		return "", "", e
	}
	replace := func(rule, otherwise string) string {
		longest := -1
		for _, item := range strings.Split(out, "\x00") {
			key, prefix, _ := strings.Cut(item, "\n")
			base, is := strings.CutSuffix(key, "."+rule)
			base, url := strings.CutPrefix(base, "url.")
			if is && url && len(prefix) > longest && strings.HasPrefix(address, prefix) {
				longest, otherwise = len(prefix), base+address[len(prefix):]
			}
		}
		return otherwise
	}
	read = replace("insteadof", address)
	return read, replace("pushinsteadof", read), nil
}

// At fixes the address for the commands of the returned repository. They know it only by the
// returned name, which no setting can mention, so nothing leads them to another place later.
func (r Repo) At(address string) (Repo, string) {
	name := "agentproxy-" + rand.Text()
	r.Protocols, _ = Protocol(address)
	r.Options = append(slices.Clone(r.Options), "url."+address+".insteadOf="+name, "url."+address+".pushInsteadOf="+name)
	return r, name
}

// Git prefers these in the same order. An alias runs in the shell of Git itself.
const askSSH = `!f() { c=${GIT_SSH_COMMAND:-$(git config core.sshCommand)}; if test -n "$c"; then eval "$c -G \"\$@\""; else "${GIT_SSH:-ssh}" -G "$@"; fi; }; f`

// SSHTarget tells where the ssh of the user goes for this address: a name from its settings,
// often one per account, stands for a server with its port and user. It asks the command
// that Git runs, and fails if this is not OpenSSH, which always names all three.
func (r Repo) SSHTarget(ctx context.Context, user, host, port string) (string, string, string, error) {
	args := []string{"agentproxy-ssh"}
	if port != "" {
		args = append(args, "-p", port)
	}
	name := host
	if user != "" {
		name = user + "@" + host
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second) // another client may not know the option
	defer cancel()
	r.Options = append(slices.Clone(r.Options), "alias.agentproxy-ssh="+askSSH)
	out, e := r.Run(ctx, nil, append(args, "--", name)...)
	if e != nil {
		return "", "", "", e
	}
	found := map[string]string{"user": "", "hostname": "", "port": ""}
	for _, line := range strings.Split(out, "\n") {
		key, value, _ := strings.Cut(strings.TrimSpace(line), " ")
		if _, known := found[key]; known {
			found[key] = value
		}
	}
	for key, value := range found {
		if value == "" {
			return "", "", "", errors.New("ssh не сообщил " + key)
		}
	}
	return found["user"], strings.ToLower(found["hostname"]), found["port"], nil
}

// Init creates the repository.
func (r Repo) Init(ctx context.Context) error {
	_, e := r.Run(ctx, nil, "init", "-q", "--bare", "--template=", r.Dir)
	return e
}

type Entry struct {
	Mode, Type, ID, Name string
	Size                 int64 // only with the option -l
}

// Tree lists a tree without reading its files.
func (r Repo) Tree(ctx context.Context, id string, options ...string) ([]Entry, error) {
	out, e := r.Run(ctx, nil, append(append([]string{"ls-tree", "-z", "--full-tree"}, options...), id)...)
	if e != nil {
		return nil, e
	}
	var list []Entry
	for _, line := range strings.Split(strings.TrimSuffix(out, "\x00"), "\x00") {
		meta, name, ok := strings.Cut(line, "\t")
		f := strings.Fields(meta)
		if !ok || len(f) < 3 {
			continue
		}
		item := Entry{Mode: f[0], Type: f[1], ID: f[2], Name: name}
		if len(f) > 3 {
			item.Size, _ = strconv.ParseInt(f[3], 10, 64)
		}
		list = append(list, item)
	}
	return list, nil
}

// Blobs streams the contents in the given order, so the reader decides what to keep.
func (r Repo) Blobs(ctx context.Context, ids []string, read func(i int, size int64, body io.Reader) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c, stop := r.command(ctx, "cat-file", "--batch")
	c.Stdin = strings.NewReader(strings.Join(ids, "\n") + "\n")
	pipe, e := c.StdoutPipe()
	if e != nil {
		return e
	}
	if e = c.Start(); e != nil {
		return e
	}
	defer func() { cancel(); c.Wait(); stop() }()
	broken := errors.New("git: содержимое коммита не прочитано")
	in := bufio.NewReader(pipe)
	for i, id := range ids {
		header, e := in.ReadString('\n')
		f := strings.Fields(header)
		if e != nil || len(f) != 3 || f[0] != id || f[1] != "blob" {
			return broken
		}
		size, e := strconv.ParseInt(f[2], 10, 64)
		if e != nil {
			return broken
		}
		body := &io.LimitedReader{R: in, N: size}
		if e = read(i, size, body); e != nil {
			return e
		}
		// The reader may skip a file or a part of it; a line break follows every file.
		if _, e = io.CopyN(io.Discard, in, body.N+1); e != nil {
			return broken
		}
	}
	return nil
}
