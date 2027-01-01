package memory

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"agentproxy.dev/core/internal/secrets"
	"modernc.org/sqlite"
)

const (
	maxTitle    = 200
	maxText     = 8000
	maxKeywords = 20
	maxKeyword  = 64
	maxTerms    = 32
	// bm25 visits every match, so frequent words must not reach it: 10 000 matches
	// take up to 70 ms on a slow computer, and such words rank little anyway.
	maxMatches = 10_000
	candidates = 50
	writeLimit = 3 * time.Second // wait for a lock of another program
)

// Note is one record. A team store keeps it as one file, so every field is plain text
// and the ID is valid in a file name.
type Note struct {
	ID           string   `json:"id"`
	Project      string   `json:"project"`
	Title        string   `json:"title"`
	Text         string   `json:"text,omitempty"`
	Keywords     []string `json:"keywords,omitempty"`
	Agent        string   `json:"agent"`            // claude, codex or user
	Author       string   `json:"author,omitempty"` // who published it, only in a team store
	Store        string   `json:"store,omitempty"`  // in answers: the name of the store
	Created      string   `json:"created"`
	Modified     string   `json:"modified"`
	Commit       string   `json:"commit,omitempty"`
	Supersedes   string   `json:"supersedes,omitempty"`
	SupersededBy string   `json:"supersededBy,omitempty"`
	Deleted      string   `json:"deleted,omitempty"`
	score        float64
}

func (n *Note) check() error {
	if e := n.limits(); e != nil {
		return e
	}
	return n.secrets()
}
func (n *Note) limits() error {
	n.Title, n.Text = visible(n.Title, false), visible(n.Text, true)
	var keywords []string
	for _, k := range n.Keywords {
		if k = visible(k, false); k != "" && !slices.Contains(keywords, k) {
			keywords = append(keywords, k)
		}
		if len([]rune(k)) > maxKeyword {
			return fmt.Errorf("ключевое слово длиннее %d знаков", maxKeyword)
		}
	}
	if len(n.Keywords) > maxKeywords {
		return fmt.Errorf("ключевых слов больше %d", maxKeywords)
	}
	n.Keywords = keywords
	switch {
	case n.Title == "" || n.Text == "":
		return errors.New("нужны заголовок и текст заметки")
	case len([]rune(n.Title)) > maxTitle:
		return fmt.Errorf("заголовок длиннее %d знаков", maxTitle)
	case len([]rune(n.Text)) > maxText:
		return fmt.Errorf("текст длиннее %d знаков", maxText)
	}
	return nil
}

// secrets names what was found and where, but never the value.
func (n *Note) secrets() error {
	var fields, kinds []string
	for _, f := range []struct {
		name  string
		texts []string
	}{{"заголовке", []string{n.Title}}, {"тексте", []string{n.Text}}, {"ключевых словах", n.Keywords}} {
		for _, text := range f.texts {
			for _, found := range secrets.Find(text) {
				if !slices.Contains(fields, f.name) {
					fields = append(fields, f.name)
				}
				if !slices.Contains(kinds, found.Kind) {
					kinds = append(kinds, found.Kind)
				}
			}
		}
	}
	if len(kinds) == 0 {
		return nil
	}
	return fmt.Errorf("заметка не сохранена: в %s найден секрет: %s. Уберите значение и напишите, где оно хранится", strings.Join(fields, ", "), strings.Join(kinds, ", "))
}

// migrations[i] moves a store from version i to i+1. Never edit a released one.
var migrations = []string{`
CREATE TABLE notes (
	seq INTEGER PRIMARY KEY,
	id TEXT NOT NULL UNIQUE,
	project TEXT NOT NULL,
	title TEXT NOT NULL,
	body TEXT NOT NULL,
	keywords TEXT NOT NULL,
	agent TEXT NOT NULL,
	created TEXT NOT NULL,
	modified TEXT NOT NULL,
	git_commit TEXT NOT NULL,
	supersedes TEXT NOT NULL,
	superseded_by TEXT NOT NULL DEFAULT '',
	deleted TEXT NOT NULL DEFAULT ''
);
CREATE INDEX notes_live ON notes(project, seq) WHERE superseded_by='' AND deleted='';
CREATE VIRTUAL TABLE note_index USING fts5(project, title, keywords, body, tokenize='unicode61 remove_diacritics 0');
CREATE VIRTUAL TABLE note_terms USING fts5vocab(note_index, row);
INSERT INTO note_index(note_index, rank) VALUES('secure-delete', 1);
`}

// The index of a team store is made from its repository and can always be made again, so it
// has no migrations of its own.
const teamSchema = `
ALTER TABLE notes ADD COLUMN author TEXT NOT NULL DEFAULT '';
CREATE INDEX notes_replace ON notes(supersedes) WHERE supersedes<>'';
CREATE INDEX notes_recent ON notes(project, created) WHERE superseded_by='' AND deleted='';
CREATE TABLE files (name TEXT PRIMARY KEY, sha TEXT NOT NULL, build TEXT NOT NULL, reason TEXT NOT NULL) WITHOUT ROWID;
CREATE TABLE state (head TEXT NOT NULL, synced TEXT NOT NULL);
INSERT INTO state VALUES('', '');
`

const columns = "n.id,n.project,n.title,n.body,n.keywords,n.agent,n.created,n.modified,n.git_commit,n.supersedes,n.superseded_by,n.deleted,"
const live = "n.superseded_by='' AND n.deleted=''"

type database struct {
	sql    *sql.DB
	file   string
	writer chan struct{} // a queue: SQLite's own waiting for a lock is not fair
	team   bool
}

// columns match scan. Personal stores have no author.
func (d *database) columns() string {
	if d.team {
		return columns + "n.author"
	}
	return columns + "''"
}

// newest is the order of a list. Files of a team store come in any order.
func (d *database) newest() string {
	if d.team {
		return "n.created DESC,n.seq DESC"
	}
	return "n.seq DESC"
}

// dsn never creates the file: a missing store must be reported, not replaced.
func dsn(file string) string {
	path := filepath.ToSlash(file)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=rw&_txlock=immediate&_pragma=busy_timeout(500)&_pragma=secure_delete(1)&_pragma=temp_store(2)"}
	return u.String()
}

func openDatabase(ctx context.Context, file string, create, team bool) (*database, error) {
	if create {
		f, e := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return nil, e
		}
		f.Close()
	} else if _, e := os.Stat(file); e != nil {
		return nil, fmt.Errorf("файл хранилища не найден: %s", file)
	}
	handle, e := sql.Open("sqlite", dsn(file))
	if e != nil {
		return nil, e
	}
	handle.SetMaxOpenConns(4)
	d := &database{handle, file, make(chan struct{}, 1), team}
	if create {
		_, e = handle.ExecContext(ctx, "PRAGMA journal_mode=WAL")
	}
	if e == nil {
		e = d.migrate(ctx, create)
	}
	if e == nil && create && team {
		_, e = handle.ExecContext(ctx, teamSchema)
	}
	if e != nil {
		handle.Close()
		if create {
			os.Remove(file)
		}
		return nil, d.explain(e)
	}
	return d, nil
}

func (d *database) migrate(ctx context.Context, create bool) error {
	var version int
	if e := d.sql.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); e != nil {
		return e
	}
	if version == 0 && !create {
		return errDamaged // an existing store always has a version
	}
	if version > len(migrations) {
		return errors.New("хранилище создано более новой версией AgentProxy: обновите приложение")
	}
	if version == len(migrations) {
		return nil
	}
	return d.write(ctx, func(tx *sql.Tx) error {
		if e := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); e != nil {
			return e
		}
		for ; version < len(migrations); version++ {
			if _, e := tx.ExecContext(ctx, migrations[version]); e != nil {
				return e
			}
		}
		_, e := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version=%d", version))
		return e
	})
}

var errDamaged = errors.New("файл хранилища повреждён")

func errorCode(e error) int {
	var s *sqlite.Error
	if errors.As(e, &s) {
		return s.Code() & 0xff
	}
	return 0
}

// explain turns storage errors into text for the CLI and the agent.
func (d *database) explain(e error) error {
	code := errorCode(e)
	switch {
	case (e == errDamaged || code == 11 || code == 26) && d.team:
		return fmt.Errorf("%w, его заменит следующая синхронизация", errDamaged)
	case e == errDamaged || code == 11 || code == 26:
		return fmt.Errorf("%w, AgentProxy его не меняет: %s", errDamaged, d.file)
	case code == 5 || code == 6:
		return errors.New("хранилище занято другой программой, повторите позже")
	case errors.Is(e, context.DeadlineExceeded) || code == 9:
		return errors.New("хранилище не ответило вовремя")
	}
	return e
}

func (d *database) write(ctx context.Context, f func(*sql.Tx) error) error {
	select {
	case d.writer <- struct{}{}:
		defer func() { <-d.writer }()
	case <-ctx.Done():
		return ctx.Err()
	}
	started := time.Now()
	tx, e := d.sql.BeginTx(ctx, nil)
	for errorCode(e) == 5 && ctx.Err() == nil && time.Since(started) < writeLimit {
		tx, e = d.sql.BeginTx(ctx, nil)
	}
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if e = f(tx); e != nil {
		return e
	}
	return tx.Commit()
}

func scan(row interface{ Scan(...any) error }, extra ...any) (Note, error) {
	var n Note
	var keywords string
	e := row.Scan(append([]any{&n.ID, &n.Project, &n.Title, &n.Text, &keywords, &n.Agent, &n.Created, &n.Modified, &n.Commit, &n.Supersedes, &n.SupersededBy, &n.Deleted, &n.Author}, extra...)...)
	if e == nil && keywords != "" {
		e = json.Unmarshal([]byte(keywords), &n.Keywords)
	}
	return n, e
}
func (d *database) get(ctx context.Context, from interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id string) (Note, int64, error) {
	var seq int64
	n, e := scan(from.QueryRowContext(ctx, "SELECT "+d.columns()+",n.seq FROM notes n WHERE n.id=?", id), &seq)
	if errors.Is(e, sql.ErrNoRows) {
		return n, 0, errNoNote
	}
	return n, seq, e
}

var errNoNote = errors.New("заметка не найдена в хранилище")

// projectToken is the project as one word of the index.
func projectToken(key string) string { return fmt.Sprintf("p%x", sha256.Sum256([]byte(key)))[:25] }

func index(ctx context.Context, tx *sql.Tx, seq int64, n Note) error {
	_, e := tx.ExecContext(ctx, "INSERT INTO note_index(rowid,project,title,keywords,body) VALUES(?,?,?,?,?)", seq, projectToken(n.Project), stems(n.Title), stems(strings.Join(n.Keywords, " ")), stems(n.Text))
	return e
}
func now() string { return time.Now().UTC().Format(time.RFC3339) }

func insert(ctx context.Context, tx *sql.Tx, n *Note) error {
	n.ID, n.Created = "m"+strings.ToLower(rand.Text()[:20]), now()
	n.Modified = n.Created
	return put(ctx, tx, *n)
}
func put(ctx context.Context, tx *sql.Tx, n Note) error {
	keywords, _ := json.Marshal(n.Keywords)
	r, e := tx.ExecContext(ctx, "INSERT INTO notes(id,project,title,body,keywords,agent,created,modified,git_commit,supersedes,deleted) VALUES(?,?,?,?,?,?,?,?,?,?,?)",
		n.ID, n.Project, n.Title, n.Text, string(keywords), n.Agent, n.Created, n.Modified, n.Commit, n.Supersedes, n.Deleted)
	if e != nil || n.Deleted != "" {
		return e
	}
	seq, e := r.LastInsertId()
	if e != nil {
		return e
	}
	return index(ctx, tx, seq, n)
}

// add is the only way into a personal store, so the checks are here.
func (d *database) add(ctx context.Context, n *Note) error {
	if e := n.check(); e != nil {
		return e
	}
	return d.write(ctx, func(tx *sql.Tx) error {
		var old int64
		if n.Supersedes != "" {
			previous, seq, e := d.get(ctx, tx, n.Supersedes)
			switch {
			case e != nil:
				return e
			case previous.Project != n.Project:
				return errors.New("заменить можно только заметку своего проекта")
			case previous.Deleted != "":
				return errors.New("заменяемая заметка удалена")
			case previous.SupersededBy != "":
				return fmt.Errorf("заметка уже заменена на %s", previous.SupersededBy)
			}
			old = seq
		}
		if e := insert(ctx, tx, n); e != nil || old == 0 {
			return e
		}
		if _, e := tx.ExecContext(ctx, "UPDATE notes SET superseded_by=?,modified=? WHERE seq=?", n.ID, n.Created, old); e != nil {
			return e
		}
		_, e := tx.ExecContext(ctx, "DELETE FROM note_index WHERE rowid=?", old)
		return e
	})
}

// remove erases the text and leaves a mark, so that a copy cannot bring the note
// back. Deleting the latest replacement shows the note that it replaced.
func (d *database) remove(ctx context.Context, id string) error {
	e := d.write(ctx, func(tx *sql.Tx) error {
		n, seq, e := d.get(ctx, tx, id)
		if e != nil || n.Deleted != "" {
			return e
		}
		if _, e = tx.ExecContext(ctx, "UPDATE notes SET title='',body='',keywords='',deleted=?,modified=? WHERE seq=?", now(), now(), seq); e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, "DELETE FROM note_index WHERE rowid=?", seq); e != nil || n.Supersedes == "" || n.SupersededBy != "" {
			return e
		}
		old, seq, e := d.get(ctx, tx, n.Supersedes)
		if e != nil || old.Deleted != "" {
			return e
		}
		if _, e = tx.ExecContext(ctx, "UPDATE notes SET superseded_by='',modified=? WHERE seq=?", now(), seq); e != nil {
			return e
		}
		return index(ctx, tx, seq, old)
	})
	if e == nil {
		// The log still holds the old pages. A reader may delay this until later.
		d.sql.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
	}
	return e
}

// list returns the newest notes first; an empty project means the whole store.
func (d *database) list(ctx context.Context, project string, all bool, limit, offset int) ([]Note, error) {
	where := "1"
	args := []any{}
	if !all {
		where = live
	}
	if project != "" {
		where += " AND n.project=?"
		args = append(args, project)
	}
	rows, e := d.sql.QueryContext(ctx, "SELECT "+d.columns()+" FROM notes n WHERE "+where+" ORDER BY "+d.newest()+" LIMIT ? OFFSET ?", append(args, limit, offset)...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Note{}
	for rows.Next() {
		n, e := scan(rows)
		if e != nil {
			return nil, e
		}
		out = append(out, n)
	}
	return out, rows.Err()
}
func (d *database) count(ctx context.Context) (n int, e error) {
	e = d.sql.QueryRowContext(ctx, "SELECT count(*) FROM notes n WHERE "+live).Scan(&n)
	return
}

// search finds candidates with FTS5 and ranks them here: rare words and words of
// the title weigh more, then the same form as in the query, then a recent date.
func (d *database) search(ctx context.Context, project, text string, limit int, hint bool) ([]Note, error) {
	terms := query(text, hint)
	if len(terms) == 0 {
		return []Note{}, nil
	}
	var total int
	if e := d.sql.QueryRowContext(ctx, "SELECT coalesce(max(seq),0) FROM notes").Scan(&total); e != nil {
		return nil, e
	}
	known := terms[:0:0]
	for _, t := range terms {
		e := d.sql.QueryRowContext(ctx, "SELECT doc FROM note_terms WHERE term=?", t.stem).Scan(&t.count)
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			return nil, e
		}
		// A word from most notes, such as the product name, is no reason for a hint.
		if t.count > 0 && !(hint && t.count > max(5, total/4)) {
			known = append(known, t)
		}
	}
	if len(known) == 0 {
		return []Note{}, nil
	}
	slices.SortStableFunc(known, func(a, b term) int { return cmp.Compare(a.count, b.count) })
	rare, matches := 0, 0
	for rare < len(known) && matches+known[rare].count <= maxMatches {
		matches += known[rare].count
		rare++
	}
	fields := "{title keywords body}"
	if hint {
		fields = "{title keywords}"
	}
	expression := func(fields, operator string, terms []term) string {
		var quoted []string
		for _, t := range terms {
			quoted = append(quoted, `"`+t.stem+`"`)
		}
		out := fields + " : (" + strings.Join(quoted, " "+operator+" ") + ")"
		if project != "" {
			out = "project : " + projectToken(project) + " AND " + out
		}
		return out
	}
	found := map[int64]bool{}
	collect := func(expression, order string) error {
		rows, e := d.sql.QueryContext(ctx, "SELECT rowid FROM note_index WHERE note_index MATCH ? ORDER BY "+order+" LIMIT ?", expression, candidates)
		if e != nil {
			return e
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if e = rows.Scan(&id); e != nil {
				return e
			}
			found[id] = true
		}
		return rows.Err()
	}
	const relevant, recent = "bm25(note_index,0,8,5,1)", "rowid DESC"
	var e error
	if rare > 0 {
		e = errors.Join(collect(expression(fields, "OR", known[:rare]), relevant), collect(expression(fields, "OR", known[:rare]), recent))
	} else {
		e = errors.Join(collect(expression(fields, "AND", known), recent), collect(expression("{title keywords}", "OR", known), recent))
	}
	if e != nil {
		return nil, e
	}
	return d.rank(ctx, found, terms, known, total, text, limit, hint)
}

func (d *database) rank(ctx context.Context, found map[int64]bool, terms, known []term, total int, text string, limit int, hint bool) ([]Note, error) {
	if len(found) == 0 {
		return []Note{}, nil
	}
	ids := []string{}
	for id := range found {
		ids = append(ids, fmt.Sprint(id))
	}
	rows, e := d.sql.QueryContext(ctx, "SELECT "+d.columns()+",i.title,i.keywords,i.body,n.seq FROM notes n JOIN note_index i ON i.rowid=n.seq WHERE "+live+" AND n.seq IN ("+strings.Join(ids, ",")+")")
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	type hit struct {
		Note
		seq int64
	}
	var hits []hit
	phrase := strings.Join(words(text), " ")
	for rows.Next() {
		var title, keywords, body string
		var h hit
		if h.Note, e = scan(rows, &title, &keywords, &body, &h.seq); e != nil {
			return nil, e
		}
		inTitle, inKeywords, inBody := set(title), set(keywords), set(body)
		exact := words(h.Title + " " + strings.Join(h.Keywords, " "))
		matched := 0
		for _, t := range known {
			weight := 0.0
			switch {
			case inTitle[t.stem]:
				weight = 4
			case inKeywords[t.stem]:
				weight = 3
			case inBody[t.stem] && !hint:
				weight = 1
			}
			if weight == 0 {
				continue
			}
			matched++
			if slices.Contains(exact, t.form) {
				weight *= 1.3
			}
			h.score += weight * math.Log(2+float64(total)/float64(t.count))
		}
		// ponytail: a hint needs two words of the title or keywords, or one that is
		// a third of the request. Tune on real notes if hints are noisy or rare.
		if share := float64(matched) / float64(len(terms)); hint && !(matched >= 2 && share >= 0.15 || matched == 1 && share >= 1.0/3) {
			continue
		}
		if strings.Contains(" "+strings.Join(words(h.Title), " ")+" ", " "+phrase+" ") {
			h.score *= 1.5
		}
		if created, e := time.Parse(time.RFC3339, h.Created); e == nil {
			h.score *= 1 + 0.25*math.Exp(-max(0, time.Since(created).Hours())/24/60)
		}
		hits = append(hits, h)
	}
	if e = rows.Err(); e != nil {
		return nil, e
	}
	slices.SortFunc(hits, func(a, b hit) int { return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(b.seq, a.seq)) })
	out := []Note{}
	for _, h := range hits[:min(limit, len(hits))] {
		out = append(out, h.Note)
	}
	return out, nil
}
