package memory

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"agentproxy.dev/core/internal/git"
)

const (
	publishLimit = 150 * time.Second
	pushAttempts = 6
)

// Publication is a request of a person. Without the hash nothing is sent: the answer shows
// the file, and its hash is the consent to send exactly this file.
type Publication struct {
	Store    string `json:"store"`
	ID       string `json:"id"`
	Replaces string `json:"replaces,omitempty"` // a note of the team; by default the published ancestor
	Retract  bool   `json:"retract,omitempty"`
	Hash     string `json:"hash,omitempty"`
	Accept   bool   `json:"accept,omitempty"` // the person has seen the warnings
}
type Draft struct {
	Action     string    `json:"action"` // publish or retract
	ID         string    `json:"id"`
	Store      string    `json:"store"`
	URL        string    `json:"url"`
	Branch     string    `json:"branch"`
	Visibility string    `json:"visibility"` // private, public or unknown
	Path       string    `json:"path"`
	File       string    `json:"file,omitempty"` // absent if it holds a secret or hidden characters
	GitAuthor  string    `json:"gitAuthor"`      // of the commit, also visible to the team
	Findings   []Finding `json:"findings"`
	Blocked    bool      `json:"blocked"`
	Hash       string    `json:"hash,omitempty"` // absent if blocked
	Published  bool      `json:"published"`      // exactly this file is in the repository
	Commit     string    `json:"commit,omitempty"`
	Notice     string    `json:"notice"`
}

const (
	publishNotice = "Файл увидят все, у кого есть доступ к репозиторию. Убрать его бесследно нельзя: он останется в истории Git и в копиях коллег. Проверка находит не все секреты."
	retractNotice = "Заметка пропадёт из поиска коллег после синхронизации, но останется в истории Git и в их копиях. Если в ней был ключ или пароль, отзовите его."
)

// Publish shows a file or, with its hash, sends it.
func (m *Manager) Publish(ctx context.Context, p Publication) (Draft, error) {
	t, e := m.snapshot().team(p.Store)
	if e != nil {
		return Draft{}, e
	}
	if p.Hash == "" {
		return m.draft(ctx, p)
	}
	// The answer of a push must not get lost because the person closed the terminal.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), publishLimit)
	defer cancel()
	stop := context.AfterFunc(m.life, cancel)
	defer stop()
	r := m.run(t)
	if e = r.take(ctx, true); e != nil {
		return Draft{}, e
	}
	defer func() { <-r.busy }()
	return m.send(ctx, t, p)
}

func (m *Manager) send(ctx context.Context, t teamEntry, p Publication) (Draft, error) {
	repo, parent := m.repo(t), ""
	var refused error // the last push
	for attempt := 1; ; attempt++ {
		head, e := m.pull(ctx, t)
		if e != nil && refused != nil {
			return Draft{}, fmt.Errorf("неизвестно, ушла ли заметка: %w. Повторите ту же команду: второй копии не будет", e)
		}
		notSent := func(e error) (Draft, error) {
			return Draft{}, fmt.Errorf("заметка не отправлена: %w", e)
		}
		if e != nil {
			return notSent(e)
		}
		d, e := m.draft(ctx, p)
		if e != nil {
			return notSent(e)
		}
		if d.Published {
			d.Commit = head
			return d, nil
		}
		switch {
		case d.Blocked:
			return notSent(errors.New(reasons(blocking(d.Findings), nil)))
		case d.Hash != p.Hash:
			return notSent(errors.New("файл, правила или результаты проверок изменились. Посмотрите новый файл и подтвердите его хеш"))
		case len(d.Findings) > 0 && !p.Accept:
			return notSent(errors.New("есть предупреждения: " + reasons(d.Findings, nil) + ". Если всё верно, подтвердите их параметром --accept-warnings"))
		// A push is refused when a colleague was first. If nobody was, the reason is another one,
		// and a second attempt only covers a push that was still going on.
		case refused != nil && (attempt > pushAttempts || attempt > 2 && head == parent):
			return notSent(refused)
		}
		if refused != nil {
			time.Sleep(time.Duration(attempt*100+rand.IntN(300)) * time.Millisecond)
		}
		parent = head
		if len(head) == 64 {
			repo.Env = append(repo.Env, "GIT_DEFAULT_HASH=sha256")
		}
		if d.Commit, e = commitFile(ctx, repo, head, strings.TrimPrefix(d.Path, "notes/"), d.File, "AgentProxy: "+d.Action+" "+d.ID); e != nil {
			return notSent(e)
		}
		// Never forced: the server accepts it only on top of the commit that we have seen.
		if _, e = repo.Run(ctx, nil, "push", "-q", "--no-verify", "--no-signed", "--no-follow-tags", "--no-recurse-submodules", "team", d.Commit+":refs/heads/"+t.Branch); e != nil {
			refused = masked(e)
			continue
		}
		d.Published = true
		// The next synchronization repeats this if it fails.
		if _, e = repo.Run(ctx, nil, "update-ref", teamHead, d.Commit); e == nil {
			if db, e := m.teamDB(ctx, t); e == nil && m.reindex(ctx, t, repo, db, d.Commit) == nil {
				db.synced(ctx)
			}
		}
		return d, nil
	}
}
func blocking(found []Finding) []Finding {
	return slices.DeleteFunc(slices.Clone(found), func(f Finding) bool { return f.Level != "block" })
}

// draft makes the file again from the note and the current rules, so the second step cannot
// send anything that differs from the first one.
func (m *Manager) draft(ctx context.Context, p Publication) (Draft, error) {
	cfg := m.snapshot()
	t, e := cfg.team(p.Store)
	if e != nil {
		return Draft{}, e
	}
	if !noteID.MatchString(p.ID) {
		return Draft{}, errNoNote
	}
	repo := m.repo(t)
	out, e := repo.Run(ctx, nil, "var", "GIT_AUTHOR_IDENT")
	identity, rest, ok := strings.Cut(out, "> ")
	name, _, named := strings.Cut(identity, " <")
	if e != nil || !ok || !named || rest == "" {
		return Draft{}, errors.New("Git не знает, кто вы: задайте user.name и user.email командой git config --global")
	}
	d := Draft{Action: "publish", ID: p.ID, Store: t.Name, URL: t.URL, Branch: t.Branch, Path: "notes/" + p.ID + ".md", Notice: publishNotice, Findings: []Finding{}}
	db, e := m.db(t.File)
	if e != nil {
		return d, e
	}
	n := Note{ID: p.ID, Author: name}
	if p.Retract {
		d.Action, d.Notice = "retract", retractNotice
		// Only the date: the person has until midnight to confirm the same file.
		n.Deleted = time.Now().UTC().Format(time.DateOnly)
	} else if n, e = m.ownNote(ctx, db, p); e != nil {
		return d, e
	}
	n.Author = name
	file := encode(n)
	blob, e := repo.Run(ctx, strings.NewReader(file), "hash-object", "--no-filters", "--stdin")
	if e != nil {
		return d, e
	}
	var present string
	if e = db.sql.QueryRowContext(ctx, "SELECT sha FROM files WHERE name=?", p.ID+".md").Scan(&present); e != nil && !errors.Is(e, sql.ErrNoRows) {
		return d, db.explain(e)
	}
	d.Published = present == "100644 "+strings.TrimSpace(blob)
	if !d.Published {
		there, _, _ := db.get(ctx, db.sql, p.ID)
		switch {
		case p.Retract && present == "":
			return d, errors.New("в командном хранилище нет такой заметки")
		case p.Retract && there.Deleted != "":
			return d, errors.New("заметка уже убрана из хранилища")
		case !p.Retract && there.Deleted != "":
			return d, errors.New("эту заметку убрали из хранилища. Чтобы вернуть её, сохраните текст новой заметкой")
		case !p.Retract && present != "":
			return d, fmt.Errorf("заметка уже опубликована. Чтобы изменить её, опубликуйте новую с --replaces %s", p.ID)
		}
	}

	_, found, wrong := inspect(file)
	line := func(field string) int { return strings.Count(file[:strings.Index(file, "\n"+field+": ")+1], "\n") + 1 }
	block := func(kind string, at int) {
		d.Findings = append(d.Findings, Finding{Level: "block", Kind: kind, Line: at})
	}
	d.Findings = append(d.Findings, found...)
	if wrong != nil {
		block(wrong.Error(), 0)
	}
	if !p.Retract && !slices.Contains(t.Projects, n.Project) && !strings.HasPrefix(n.Project, "folder:") {
		block("проект не разрешён для этого хранилища: memory team allow", line("project"))
	}
	d.Visibility = m.visibility(ctx, t.URL)
	switch d.Visibility {
	case "public":
		block(errPublic.Error(), 0)
	case "unknown":
		d.Findings = append(d.Findings, Finding{Level: "warning", Kind: "не удалось проверить, что репозиторий закрыт от посторонних"})
	}
	// The commit also carries the address of its author.
	if len(found) == 0 && len(refuse(identity, 1)) > 0 {
		block("секрет или невидимый символ в user.name или user.email", 0)
	} else if len(found) == 0 {
		d.File, d.GitAuthor = file, identity+">"
	}
	d.Findings = append(d.Findings, highlight(file, cfg.Words)...)
	if d.Blocked = len(blocking(d.Findings)) > 0; !d.Blocked {
		d.Hash = fmt.Sprintf("%x", sha256.Sum256([]byte(plainJSON([]any{d.Action, d.Store, t.URL, t.Branch, d.Path, file, identity, d.Findings, cfg.Words, t.Projects}))))
	}
	return d, nil
}

// ownNote reads the personal note and finds which note of the team it replaces.
func (m *Manager) ownNote(ctx context.Context, team *database, p Publication) (Note, error) {
	var n Note
	target := p.Replaces
	e := m.byID("", func(d *database) (e error) {
		if n, _, e = d.get(ctx, d.sql, p.ID); e != nil || target != "" {
			return e
		}
		// Private versions in between were never published.
		for id := n.Supersedes; id != ""; {
			if there, _, e := team.get(ctx, team.sql, id); e == nil && there.Deleted == "" {
				target = id
				return nil
			}
			previous, _, e := d.get(ctx, d.sql, id)
			if e != nil {
				return nil // the chain ends with a note of another store
			}
			id = previous.Supersedes
		}
		return nil
	})
	switch {
	case e != nil:
		return n, e
	case n.Deleted != "":
		return n, errors.New("заметка удалена")
	case n.SupersededBy != "":
		return n, fmt.Errorf("заметка заменена на %s: публикуйте новую", n.SupersededBy)
	}
	if n.Supersedes = target; target == "" {
		return n, nil
	}
	there, _, e := team.get(ctx, team.sql, target)
	switch {
	case e != nil || there.Deleted != "":
		return n, errors.New("в командном хранилище нет заметки, которую нужно заменить")
	case there.Project != n.Project:
		return n, errors.New("заменить можно только заметку своего проекта")
	case there.SupersededBy != "" && there.SupersededBy != n.ID:
		return n, fmt.Errorf("эту заметку команда уже заменила на %[1]s. Чтобы заменить новую, добавьте --replaces %[1]s", there.SupersededBy)
	}
	return n, nil
}

// commitFile makes a commit with one changed file. Trees are edited as they are, so strange
// names and links of others are neither unpacked nor lost.
func commitFile(ctx context.Context, repo git.Repo, head, name, file, message string) (string, error) {
	var top, notes []git.Entry
	var e error
	if head == "" { // the first note of an empty repository
		if e = repo.Init(ctx); e != nil {
			return "", e
		}
	} else {
		if top, e = repo.Tree(ctx, head); e != nil {
			return "", e
		}
		if i := slices.IndexFunc(top, func(f git.Entry) bool { return f.Name == "notes" }); i >= 0 {
			if top[i].Type != "tree" {
				return "", errors.New("в репозитории notes — не папка")
			}
			if notes, e = repo.Tree(ctx, top[i].ID); e != nil {
				return "", e
			}
		}
	}
	trimmed := func(input string, args ...string) string {
		if e != nil {
			return ""
		}
		var out string
		out, e = repo.Run(ctx, strings.NewReader(input), args...)
		return strings.TrimSpace(out)
	}
	tree := func(list []git.Entry, f git.Entry) string {
		var b strings.Builder
		for _, item := range append(slices.DeleteFunc(list, func(o git.Entry) bool { return o.Name == f.Name }), f) {
			fmt.Fprintf(&b, "%s %s %s\t%s\x00", item.Mode, item.Type, item.ID, item.Name)
		}
		return trimmed(b.String(), "mktree", "-z", "--missing") // large files may be absent here
	}
	blob := trimmed(file, "hash-object", "-w", "--no-filters", "--stdin")
	folder := tree(notes, git.Entry{Mode: "100644", Type: "blob", ID: blob, Name: name})
	args := []string{"commit-tree", "-m", message, tree(top, git.Entry{Mode: "040000", Type: "tree", ID: folder, Name: "notes"})}
	if head != "" {
		args = append(args, "-p", head)
	}
	commit := trimmed("", args...)
	return commit, e
}
