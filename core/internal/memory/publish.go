package memory

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"agentproxy.dev/core/internal/git"
)

const publishLimit = 150 * time.Second

var pushRetries = time.Minute // for how long a push is repeated while colleagues are first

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
	PushURL    string    `json:"pushURL"` // where Git really sends it, for example the SSH address of the same repository
	Branch     string    `json:"branch"`
	Visibility string    `json:"visibility"` // private, public or unknown
	Path       string    `json:"path"`
	File       string    `json:"file,omitempty"` // absent if it holds a secret or hidden characters
	GitAuthor  string    `json:"gitAuthor"`      // the author and committer, also visible to the team
	Findings   []Finding `json:"findings"`
	Blocked    bool      `json:"blocked"`
	Hash       string    `json:"hash,omitempty"` // absent if blocked
	Published  bool      `json:"published"`      // exactly this file has got into the repository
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
		return m.draft(ctx, t, p)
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
	const again = ". Повторите ту же команду: второй копии не будет"
	parent := ""
	var failed error    // the last push
	var unclear []Draft // sent, but the server has not answered: it may have accepted them
	started := time.Now()
	// After "not sent" the person does not withdraw a key, so it must be certain.
	stop := func(e error, hint string) (Draft, error) {
		if len(unclear) == 0 {
			return Draft{}, fmt.Errorf("заметка не отправлена: %w", e)
		}
		return Draft{}, fmt.Errorf("неизвестно, ушла ли заметка: %w%s", e, hint)
	}
	for attempt := 1; ; attempt++ {
		head, e := m.pull(ctx, t)
		if e != nil {
			return stop(e, again)
		}
		if d, ok := m.delivered(ctx, t, head, unclear); ok {
			return d, nil
		}
		// From here on only what the draft holds is used. Nothing is read from the settings again.
		d, e := m.draft(ctx, t, p)
		if e != nil {
			return stop(e, again)
		}
		if d.Published {
			d.Commit = head
			return d, nil
		}
		switch {
		case d.Blocked:
			return stop(errors.New(reasons(blocking(d.Findings), nil)), "")
		case d.Hash != p.Hash:
			return stop(errors.New("файл, правила или результаты проверок изменились. Посмотрите новый файл и подтвердите его хеш"), "")
		case len(d.Findings) > 0 && !p.Accept:
			return stop(errors.New("есть предупреждения: "+reasons(d.Findings, nil)+". Если всё верно, подтвердите их параметром --accept-warnings"), "")
		// A push is refused when a colleague was first. Any number of them may be, one after
		// another, so time is limited and not attempts. If nobody was, the reason is another one,
		// and a second attempt only covers a push that was still going on.
		case failed != nil && (time.Since(started) > pushRetries || attempt > 2 && head == parent):
			return stop(failed, again)
		}
		if failed != nil {
			time.Sleep(time.Duration(min(attempt, 5)*100+rand.IntN(300)) * time.Millisecond)
		}
		parent = head
		repo, server := m.repo(t).At(d.PushURL)
		if len(head) == 64 {
			repo.Env = append(repo.Env, "GIT_DEFAULT_HASH=sha256")
		}
		if d.Commit, e = commitFile(ctx, repo, head, d); e != nil {
			return stop(e, again)
		}
		if attempt == 1 { // asked while nothing has been sent, so a failure here is certain
			if e = repo.MayPush(ctx, server, d.Commit, d.Branch); e != nil {
				return stop(masked(e), again)
			}
		}
		refused, e := repo.Push(ctx, server, d.Commit, d.Branch)
		d.Published = true
		if e != nil {
			if failed = masked(e); !refused {
				unclear = append(unclear, d)
			}
			continue
		}
		// The next synchronization repeats this if it fails.
		if _, e = repo.Run(ctx, nil, "update-ref", teamHead, d.Commit); e == nil {
			if db, e := m.teamDB(ctx, t); e == nil && m.reindex(ctx, t, repo, db, d.Commit) == nil {
				db.synced(ctx)
			}
		}
		return d, nil
	}
}

// delivered looks for the commits of unclear pushes in the history of the branch. Only this
// proves that one was accepted: a colleague may have changed the files since.
func (m *Manager) delivered(ctx context.Context, t teamEntry, head string, unclear []Draft) (Draft, bool) {
	if len(unclear) == 0 {
		return Draft{}, false
	}
	accepted := func(d Draft) bool { return d.Commit == head }
	if !slices.ContainsFunc(unclear, accepted) {
		address, e := m.address(ctx, t, false)
		if e != nil {
			return Draft{}, false
		}
		ctx, cancel := context.WithTimeout(ctx, gitLimit)
		defer cancel()
		repo, server := m.reader(t, address)
		// Only commits, if the server can do that.
		// ponytail: the push was moments ago; behind more commits than this it stays unclear.
		if _, e = repo.Run(ctx, nil, "fetch", "-q", "--depth=100", "--no-tags", "--no-write-commit-graph", "--filter=tree:0", server, "refs/heads/"+t.Branch); e != nil {
			return Draft{}, false
		}
		accepted = func(d Draft) bool {
			_, e := repo.Run(ctx, nil, "merge-base", "--is-ancestor", d.Commit, "FETCH_HEAD")
			return e == nil
		}
	}
	i := slices.IndexFunc(unclear, accepted)
	if i < 0 {
		return Draft{}, false
	}
	return unclear[i], true
}
func blocking(found []Finding) []Finding {
	return slices.DeleteFunc(slices.Clone(found), func(f Finding) bool { return f.Level != "block" })
}

// draft makes the file again from the note and the current rules, so the second step cannot
// send anything that differs from the first one.
func (m *Manager) draft(ctx context.Context, t teamEntry, p Publication) (Draft, error) {
	cfg := m.snapshot()
	now, e := cfg.team(p.Store)
	if e == nil && now.File != t.File {
		e = errors.New("хранилище с этим именем подключили заново, посмотрите файл ещё раз")
	}
	if t = now; e == nil {
		e = t.check()
	}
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
	target, e := m.address(ctx, t, true)
	if e != nil {
		return Draft{}, e
	}
	d := Draft{Action: "publish", ID: p.ID, Store: t.Name, URL: t.URL, PushURL: target, Branch: t.Branch, Path: "notes/" + p.ID + ".md", Notice: publishNotice, Findings: []Finding{}}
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
		case !p.Retract && present != "" && there.Project != "" && there.Project != n.Project:
			return d, errors.New("под этим ID в хранилище лежит заметка другого проекта. Сохраните текст новой заметкой и опубликуйте её")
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
	d.Visibility = m.visibility(ctx, t, target)
	switch d.Visibility {
	case "public":
		block(errPublic.Error(), 0)
	case "unknown":
		d.Findings = append(d.Findings, Finding{Level: "warning", Kind: "не удалось проверить, что репозиторий закрыт от посторонних"})
	}
	// The commit also carries the address of its author.
	if len(found) == 0 && (len(refuse(identity, 1)) > 0 || !utf8.ValidString(identity)) {
		block("секрет или невидимый символ в user.name или user.email", 0)
	} else if len(found) == 0 {
		d.File, d.GitAuthor = file, identity+">"
	}
	d.Findings = append(d.Findings, highlight(file, cfg.Words)...)
	if d.Blocked = len(blocking(d.Findings)) > 0; !d.Blocked {
		d.Hash = fmt.Sprintf("%x", sha256.Sum256([]byte(plainJSON([]any{d.Action, d.Store, t.URL, target, t.Branch, d.Path, file, identity, d.Findings, cfg.Words, t.Projects}))))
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
			if there, _, e := team.get(ctx, team.sql, id); e == nil && there.Deleted == "" && there.Project == n.Project {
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

// commitFile makes a commit with one changed file, as the draft shows it. Trees are edited as
// they are, so strange names and links of others are neither unpacked nor lost.
func commitFile(ctx context.Context, repo git.Repo, head string, d Draft) (string, error) {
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
	run := func(input string, args ...string) (out string) {
		if e == nil {
			out, e = repo.Run(ctx, strings.NewReader(input), args...)
		}
		return
	}
	// The finished objects are read back: nothing but this commit and this file may go out.
	expect := func(same bool) {
		if e == nil && !same {
			e = errors.New("готовый коммит отличается от показанного")
		}
	}
	tree := func(list []git.Entry, f git.Entry) string {
		list = append(slices.DeleteFunc(slices.Clone(list), func(o git.Entry) bool { return o.Name == f.Name }), f)
		var b strings.Builder
		for _, item := range list {
			fmt.Fprintf(&b, "%s %s %s\t%s\x00", item.Mode, item.Type, item.ID, item.Name)
		}
		id := strings.TrimSpace(run(b.String(), "mktree", "-z", "--missing")) // large files may be absent here
		if e != nil {
			return ""
		}
		var made []git.Entry
		made, e = repo.Tree(ctx, id)
		order := func(a, b git.Entry) int {
			return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Mode, b.Mode), cmp.Compare(a.ID, b.ID))
		}
		slices.SortFunc(list, order)
		slices.SortFunc(made, order)
		expect(slices.Equal(list, made))
		return id
	}
	blob := strings.TrimSpace(run(d.File, "hash-object", "-w", "--no-filters", "--stdin"))
	expect(run("", "cat-file", "blob", blob) == d.File)
	folder := tree(notes, git.Entry{Mode: "100644", Type: "blob", ID: blob, Name: strings.TrimPrefix(d.Path, "notes/")})
	text := "tree " + tree(top, git.Entry{Mode: "040000", Type: "tree", ID: folder, Name: "notes"}) + "\n"
	if head != "" {
		text += "parent " + head + "\n"
	}
	// Written as a whole, not by commit-tree: that one would read the names, the encoding and
	// the time zone from the settings again.
	who := fmt.Sprintf("%s %d +0000\n", d.GitAuthor, time.Now().Unix())
	text += "author " + who + "committer " + who + "\nAgentProxy: " + d.Action + " " + d.ID + "\n"
	commit := strings.TrimSpace(run(text, "hash-object", "-t", "commit", "-w", "--stdin"))
	expect(run("", "cat-file", "commit", commit) == text)
	return commit, e
}
