// Package memory keeps notes that Claude Code and Codex share. The service is the
// only writer; agents reach it through the launch port.
package memory

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

type storeEntry struct {
	Name string `json:"name"`
	File string `json:"file"`
}
type settings struct {
	Enabled bool                      `json:"enabled"`
	Default string                    `json:"default"`
	Stores  []storeEntry              `json:"stores"`
	Folders map[string]string         `json:"folders"` // folder → store name
	Writer  WriterSettings            `json:"writer"`
	Writers map[string]WriterSettings `json:"writers,omitempty"` // by store name
	// Teams are not in Stores: older versions would take them for personal ones.
	Teams []teamEntry `json:"teams,omitempty"`
	Words []string    `json:"words,omitempty"` // to point out before publishing
}
type Manager struct {
	Report  func(string) // optional
	mu      sync.Mutex
	dir     string
	cfg     settings
	damaged error
	opened  map[string]*slot
	writer  writer
	runs    map[string]*teamRun // by file of a team store
	http    *http.Client
	life    context.Context // of the background work
	end     context.CancelFunc
	work    sync.WaitGroup
}

// slot has its own lock: a store that is slow to open must not delay the others.
type slot struct {
	mu sync.Mutex
	db *database
}

func (s *slot) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		s.db.sql.Close()
		s.db = nil
	}
}

type StoreStatus struct {
	Name    string          `json:"name"`
	Path    string          `json:"path"`
	Default bool            `json:"default"`
	Folders []string        `json:"folders"`
	Notes   int             `json:"notes"`
	Bytes   int64           `json:"bytes"`
	Error   string          `json:"error,omitempty"`
	Writer  *WriterSettings `json:"writer,omitempty"` // only its own
}
type Status struct {
	Enabled bool          `json:"enabled"`
	Stores  []StoreStatus `json:"stores"`
	Error   string        `json:"error,omitempty"`
	Writer  WriterStatus  `json:"writer"`
	Teams   []TeamStatus  `json:"teams"`
	Words   []string      `json:"words"`
}

// Open reads the settings of <data>/memory and creates nothing.
func Open(data string) *Manager {
	m := &Manager{dir: filepath.Join(data, "memory"), opened: map[string]*slot{}, runs: map[string]*teamRun{}, http: &http.Client{Timeout: 10 * time.Second}}
	m.life, m.end = context.WithCancel(context.Background())
	raw, e := os.ReadFile(filepath.Join(m.dir, "config.json"))
	if e == nil && json.Unmarshal(raw, &m.cfg) != nil || e != nil && !os.IsNotExist(e) {
		m.cfg, m.damaged = settings{}, errors.New("настройки памяти повреждены: "+filepath.Join(m.dir, "config.json"))
	}
	if raw, e = os.ReadFile(m.writerFile()); e == nil && json.Unmarshal(raw, &m.writer) != nil {
		m.writer = writer{} // only the queue and today's count are lost
	}
	return m
}
func (m *Manager) Close() {
	m.stopWriter()
	m.mu.Lock()
	m.end() // under the lock: nothing new starts after this
	m.mu.Unlock()
	m.work.Wait()
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.opened {
		s.close()
	}
}

// Wanted is also true for damaged settings: the launch then prints the reason.
func (m *Manager) Wanted() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cfg.Enabled || m.damaged != nil
}
func (m *Manager) report(e error) {
	if m.Report != nil {
		m.Report(e.Error())
	}
}

// change saves edited settings atomically or keeps the old ones.
func (m *Manager) change(edit func(*settings) error) error {
	e := m.edit(edit)
	if e == nil {
		m.recheckWriter()
	}
	return e
}
func (m *Manager) edit(edit func(*settings) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.damaged != nil {
		return m.damaged
	}
	next := m.cfg
	next.Stores, next.Teams, next.Words = slices.Clone(m.cfg.Stores), slices.Clone(m.cfg.Teams), slices.Clone(m.cfg.Words)
	for i := range next.Teams {
		next.Teams[i].Projects = append([]string{}, next.Teams[i].Projects...)
	}
	next.Folders = map[string]string{}
	for k, v := range m.cfg.Folders {
		next.Folders[k] = v
	}
	next.Writers = map[string]WriterSettings{}
	for k, v := range m.cfg.Writers {
		next.Writers[k] = v
	}
	if e := os.MkdirAll(filepath.Join(m.dir, "stores"), 0700); e != nil {
		return e
	}
	if e := edit(&next); e != nil {
		return e
	}
	e := writeFile(filepath.Join(m.dir, "config.json"), next)
	if e == nil {
		m.cfg = next
	}
	return e
}

var errStoreName = errors.New("имя хранилища: до 40 букв, цифр и знаков . _ -")
var storeName = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N}._-]{0,39}$`)

func (s settings) store(name string) (storeEntry, error) {
	for _, entry := range s.Stores {
		if strings.EqualFold(entry.Name, name) {
			return entry, nil
		}
	}
	if _, e := s.team(name); e == nil {
		return storeEntry{}, fmt.Errorf("%s — командное хранилище: заметки попадают в него через memory publish", name)
	}
	return storeEntry{}, fmt.Errorf("хранилище %q не найдено", name)
}
func (m *Manager) create(s *settings, name string) error {
	entry := storeEntry{Name: name, File: strings.ToLower(rand.Text()[:16]) + ".sqlite"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	d, e := openDatabase(ctx, filepath.Join(m.dir, "stores", entry.File), true, false)
	if e != nil {
		return e
	}
	m.opened[entry.File] = &slot{db: d}
	s.Stores = append(s.Stores, entry)
	if s.Default == "" {
		s.Default = name
	}
	return nil
}
func (m *Manager) Enable() error {
	return m.change(func(s *settings) error {
		s.Enabled = true
		if len(s.Stores) == 0 {
			return m.create(s, "personal")
		}
		return nil
	})
}
func (m *Manager) Disable() error {
	return m.change(func(s *settings) error { s.Enabled = false; return nil })
}
func (m *Manager) AddStore(name string) error {
	if !storeName.MatchString(name) {
		return errStoreName
	}
	if e := (teamEntry{storeEntry: storeEntry{Name: name}}).check(); e != nil {
		return e
	}
	return m.change(func(s *settings) error {
		if e := s.free(name, ""); e != nil {
			return e
		}
		return m.create(s, name)
	})
}
func (m *Manager) SetDefault(name string) error {
	return m.change(func(s *settings) error {
		entry, e := s.store(name)
		if e == nil {
			s.Default = entry.Name
		}
		return e
	})
}

// RemoveStore deletes the notes for good, so a store with notes needs force.
func (m *Manager) RemoveStore(name string, force bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m.mu.Lock()
	entry, e := m.cfg.store(name)
	m.mu.Unlock()
	if e != nil {
		return e
	}
	if !force {
		d, e := m.db(entry.File)
		n := 0
		if e == nil {
			n, e = d.count(ctx)
		}
		if e != nil {
			return fmt.Errorf("%w; чтобы всё равно удалить хранилище, добавьте --force", e)
		}
		if n > 0 {
			return fmt.Errorf("в хранилище %d заметок; чтобы удалить их навсегда, добавьте --force", n)
		}
	}
	e = m.change(func(s *settings) error {
		if s.Default == entry.Name {
			return errors.New("это хранилище по умолчанию: сначала назначьте другое")
		}
		for folder, store := range s.Folders {
			if store == entry.Name {
				return fmt.Errorf("к хранилищу привязана папка %s: сначала отвяжите её", folder)
			}
		}
		delete(s.Writers, entry.Name)
		s.Stores = slices.DeleteFunc(s.Stores, func(o storeEntry) bool { return o.File == entry.File })
		return nil
	})
	if e != nil {
		return e
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if d := m.opened[entry.File]; d != nil {
		d.close()
		delete(m.opened, entry.File)
	}
	if e = removeDatabase(filepath.Join(m.dir, "stores", entry.File)); e != nil {
		return fmt.Errorf("хранилище отключено, но файл не удалён: %w", e)
	}
	return nil
}
func removeDatabase(file string) error {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if e := os.Remove(file + suffix); e != nil && !os.IsNotExist(e) {
			return e
		}
	}
	return nil
}
func (m *Manager) Bind(folder, name string) error {
	if !filepath.IsAbs(folder) && runtime.GOOS != "windows" {
		return errors.New("нужен полный путь к папке")
	}
	return m.change(func(s *settings) error {
		entry, e := s.store(name)
		if e == nil {
			s.Folders[filepath.Clean(folder)] = entry.Name
		}
		return e
	})
}
func (m *Manager) Unbind(folder string) error {
	return m.change(func(s *settings) error {
		if _, ok := s.Folders[filepath.Clean(folder)]; !ok {
			return errors.New("папка не привязана к хранилищу")
		}
		delete(s.Folders, filepath.Clean(folder))
		return nil
	})
}

// select finds the store by name, or by the closest bound folder of the project.
func (m *Manager) choose(name string, p Project) (storeEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.damaged != nil {
		return storeEntry{}, m.damaged
	}
	if name != "" {
		return m.cfg.store(name)
	}
	if len(m.cfg.Stores) == 0 {
		return storeEntry{}, errors.New("хранилищ ещё нет: включите память командой memory enable")
	}
	for _, start := range []string{p.Folder, p.Root} {
		if start == "" {
			continue
		}
		best, chosen := -1, ""
		for folder, store := range m.cfg.Folders {
			if contains(folder, start) && len(folder) > best {
				best, chosen = len(folder), store
			}
		}
		if best >= 0 {
			return m.cfg.store(chosen)
		}
	}
	return m.cfg.store(m.cfg.Default)
}
func contains(folder, path string) bool {
	if runtime.GOOS != "linux" { // Mac and Windows ignore letter case in paths
		folder, path = strings.ToLower(folder), strings.ToLower(path)
	}
	rel, e := filepath.Rel(folder, path)
	return e == nil && filepath.IsLocal(rel)
}

// db opens a store on first use. A removed store never comes back.
func (m *Manager) db(file string) (*database, error) {
	m.mu.Lock()
	team := slices.ContainsFunc(m.cfg.Teams, func(t teamEntry) bool { return t.File == file })
	if !team && !slices.ContainsFunc(m.cfg.Stores, func(s storeEntry) bool { return s.File == file }) {
		m.mu.Unlock()
		return nil, errors.New("хранилище удалено")
	}
	s := m.opened[file]
	if s == nil {
		s = &slot{}
		m.opened[file] = s
	}
	m.mu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		if _, e := os.Stat(s.db.file); e == nil {
			return s.db, nil
		}
		s.db.sql.Close() // someone deleted the file under us
		s.db = nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), hookLimit)
	defer cancel()
	d, e := openDatabase(ctx, filepath.Join(m.dir, "stores", file), false, team)
	if e == nil {
		s.db = d
	}
	return d, e
}

// use runs one operation and records a failure of the storage itself.
func (m *Manager) use(file string, f func(*database) error) error {
	d, e := m.db(file)
	if e == nil {
		raw := f(d)
		if e = d.explain(raw); raw == nil || e == raw {
			return raw // a wrong request, not a broken store
		}
	}
	m.report(e)
	return e
}
func (m *Manager) Status(ctx context.Context) Status {
	writer := m.WriterStatus()
	m.mu.Lock()
	cfg, out := m.cfg, Status{Writer: writer, Enabled: m.cfg.Enabled, Stores: []StoreStatus{}, Teams: []TeamStatus{}, Words: append([]string{}, m.cfg.Words...)}
	if m.damaged != nil {
		out.Error = m.damaged.Error()
	}
	m.mu.Unlock()
	for _, entry := range cfg.Stores {
		s := StoreStatus{Name: entry.Name, Path: filepath.Join(m.dir, "stores", entry.File), Default: entry.Name == cfg.Default, Folders: []string{}}
		for folder, name := range cfg.Folders {
			if name == entry.Name {
				s.Folders = append(s.Folders, folder)
			}
		}
		slices.Sort(s.Folders)
		if w, own := cfg.Writers[entry.Name]; own {
			s.Writer = &w
		}
		if info, e := os.Stat(s.Path); e == nil {
			s.Bytes = info.Size()
		}
		if e := m.use(entry.File, func(d *database) (e error) { s.Notes, e = d.count(ctx); return }); e != nil {
			s.Error = e.Error()
		}
		out.Stores = append(out.Stores, s)
	}
	for _, t := range cfg.Teams {
		out.Teams = append(out.Teams, m.teamStatus(ctx, t))
	}
	return out
}

// sources lists the stores to read: the named one, or the personal store of the project
// together with the team stores where the project is allowed.
func (m *Manager) sources(name string, p Project) ([]storeEntry, error) {
	cfg := m.snapshot()
	if t, e := cfg.team(name); e == nil {
		return []storeEntry{t.storeEntry}, nil
	}
	entry, e := m.choose(name, p)
	if e != nil {
		return nil, e
	}
	out := []storeEntry{entry}
	if name == "" {
		for _, t := range cfg.teamsOf(p.Key) {
			out = append(out, t.storeEntry)
		}
	}
	return out, nil
}

func byScore(a, b Note) int { return cmp.Compare(b.score, a.score) }
func byDate(a, b Note) int  { return cmp.Compare(b.Created, a.Created) }

// gather asks the stores at once and merges what came in time: a slow or broken store must
// not hide the notes of the others. The error means that no store has answered. Replaced
// notes stay only if all are asked for.
func (m *Manager) gather(ctx context.Context, stores []storeEntry, limit int, all bool, order func(a, b Note) int, ask func(context.Context, *database) ([]Note, error)) ([]Note, error) {
	type answer struct {
		store int
		notes []Note
		e     error
	}
	answers := make(chan answer, len(stores))
	for i, s := range stores {
		go func() {
			a := answer{store: i}
			a.e = m.use(s.File, func(d *database) (e error) { a.notes, e = ask(ctx, d); return })
			answers <- a
		}()
	}
	found := make([][]Note, len(stores))
	var failed error
	answered := 0
wait:
	for range stores {
		select {
		case a := <-answers:
			if a.e != nil {
				failed = a.e
				continue
			}
			answered++
			for i := range a.notes {
				a.notes[i].Store = stores[a.store].Name
			}
			found[a.store] = a.notes
		case <-ctx.Done(): // SQLite may still wait for a lock; the agent must not
			failed = errors.New("хранилище не ответило вовремя")
			break wait
		}
	}
	if answered == 0 {
		return nil, failed
	}
	if len(stores) == 1 {
		return found[0], nil
	}
	// A published note is in two stores. The personal copy comes first, but a removed one does
	// not hide a copy that is still there. An ID belongs to its project: under another one it
	// is another note, whoever made it.
	type key struct{ project, id string }
	out, seen, ids := []Note{}, map[key]int{}, []any{}
	for _, notes := range found {
		for _, n := range notes {
			i, known := seen[key{n.Project, n.ID}]
			if !known {
				seen[key{n.Project, n.ID}] = len(out)
				out, ids = append(out, n), append(ids, n.ID)
			} else if out[i].Deleted != "" && n.Deleted == "" {
				out[i] = n
			}
		}
	}
	// A note replaced in one of the stores is outdated in the others as well.
	for i, s := range stores {
		if found[i] == nil || len(out) == 0 {
			continue
		}
		m.use(s.File, func(d *database) error {
			rows, e := d.sql.QueryContext(ctx, "SELECT project,id,superseded_by FROM notes WHERE superseded_by<>'' AND deleted='' AND id IN (?"+strings.Repeat(",?", len(ids)-1)+")", ids...)
			if e != nil {
				return e
			}
			defer rows.Close()
			for rows.Next() {
				var k key
				var by string
				if e = rows.Scan(&k.project, &k.id, &by); e != nil {
					return e
				}
				if i, ok := seen[k]; ok && out[i].Deleted == "" {
					out[i].SupersededBy = by
				}
			}
			return rows.Err()
		})
	}
	if !all {
		out = slices.DeleteFunc(out, func(n Note) bool { return n.SupersededBy != "" })
	}
	slices.SortStableFunc(out, order)
	return out[:min(limit, len(out))], nil
}

// The methods below serve the person at the CLI. An empty store name means the
// store of the project; an empty project key means every project of the store.
func (m *Manager) Add(ctx context.Context, store string, p Project, n Note) (Note, error) {
	entry, e := m.choose(store, p)
	if e != nil {
		return n, e
	}
	return n, m.save(ctx, entry.File, p, &n)
}
func (m *Manager) save(ctx context.Context, file string, p Project, n *Note) error {
	n.Project = p.Key
	return m.use(file, func(d *database) error { return d.add(ctx, n) })
}
func (m *Manager) Search(ctx context.Context, store string, p Project, text string, limit int) ([]Note, error) {
	stores, e := m.sources(store, p)
	if e != nil {
		return nil, e
	}
	return m.gather(ctx, stores, limit, false, byScore, func(ctx context.Context, d *database) ([]Note, error) {
		return d.search(ctx, p.Key, text, limit, false)
	})
}
func (m *Manager) List(ctx context.Context, store string, p Project, all bool, limit, offset int) ([]Note, error) {
	stores, e := m.sources(store, p)
	if e != nil {
		return nil, e
	}
	if len(stores) == 1 {
		return m.gather(ctx, stores, limit, all, byDate, func(ctx context.Context, d *database) ([]Note, error) { return d.list(ctx, p.Key, all, limit, offset) })
	}
	notes, e := m.gather(ctx, stores, limit+offset, all, byDate, func(ctx context.Context, d *database) ([]Note, error) {
		return d.list(ctx, p.Key, all, limit+offset, 0)
	})
	return notes[min(offset, len(notes)):], e
}

// byID looks through every store: the person knows only the ID.
func (m *Manager) byID(store string, f func(*database) error) error {
	m.mu.Lock()
	stores, e := slices.Clone(m.cfg.Stores), m.damaged
	if e == nil && store != "" {
		var entry storeEntry
		entry, e = m.cfg.store(store)
		stores = []storeEntry{entry}
	}
	m.mu.Unlock()
	if e != nil {
		return e
	}
	failed := errNoNote
	for _, entry := range stores {
		e := m.use(entry.File, f)
		if e == nil {
			return nil
		}
		if e != errNoNote {
			failed = fmt.Errorf("%s: %w", entry.Name, e)
		}
	}
	return failed
}
func (m *Manager) Show(ctx context.Context, store, id string) (n Note, e error) {
	find := func(d *database) (e error) { n, _, e = d.get(ctx, d.sql, id); return }
	if _, e = m.snapshot().team(store); e != nil { // not the name of a team store
		if e = m.byID(store, find); e != errNoNote && (e != nil || n.Deleted == "" || store != "") {
			return
		}
		if own := n; e == nil { // removed here, but the team may still have it
			if m.byTeamID("", &n, func(d *database) error {
				if e := find(d); e != nil || n.Deleted == "" && n.Project == own.Project {
					return e
				}
				return errNoNote
			}) != nil {
				n = own
			}
			return
		}
	}
	e = m.byTeamID(store, &n, find)
	return
}
func (m *Manager) Delete(ctx context.Context, store, id string) error {
	e := m.byID(store, func(d *database) error { return d.remove(ctx, id) })
	if e == errNoNote && m.byTeamID("", &Note{}, func(d *database) error { _, _, e := d.get(ctx, d.sql, id); return e }) == nil {
		return errors.New("это заметка командного хранилища: её убирает memory retract")
	}
	return e
}

// byTeamID looks for a note in the team stores.
func (m *Manager) byTeamID(store string, n *Note, f func(*database) error) error {
	for _, t := range m.snapshot().Teams {
		if store != "" && !strings.EqualFold(store, t.Name) {
			continue
		}
		if m.use(t.File, f) == nil {
			n.Store = t.Name
			return nil
		}
	}
	return errNoNote
}
