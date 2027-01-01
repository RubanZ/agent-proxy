package memory

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"agentproxy.dev/core/internal/git"
	"agentproxy.dev/core/internal/secrets"
)

// A team store is a private Git repository. The service keeps its own bare copy and an index
// made from it: working copies of the user are never touched, and search needs no network.

const (
	gitLimit     = 2 * time.Minute  // one command that uses the network
	syncLimit    = 30 * time.Minute // with the first index of a large store
	waitLimit    = time.Minute      // a person waits for a synchronization at most this long
	syncEvery    = 10 * time.Minute
	teamHead     = "refs/team/head"
	maxRejected  = 50 // shown in status
	maxTeamWords = 200
)

type teamEntry struct {
	storeEntry
	URL        string   `json:"url"`
	Branch     string   `json:"branch"`
	Projects   []string `json:"projects"` // only these publish to the store and read it
	Visibility string   `json:"visibility"`
}

// RejectedFile did not pass the checks and is not in the index.
type RejectedFile struct {
	File   string `json:"file"`
	Reason string `json:"reason"`
}
type TeamStatus struct {
	Name          string         `json:"name"`
	URL           string         `json:"url"`
	Branch        string         `json:"branch"`
	Path          string         `json:"path"`
	Projects      []string       `json:"projects"`
	Visibility    string         `json:"visibility"` // private or unknown, when it was connected
	Notes         int            `json:"notes"`
	Synced        string         `json:"synced,omitempty"` // the last success
	Syncing       bool           `json:"syncing"`
	Rejected      []RejectedFile `json:"rejected"`
	RejectedTotal int            `json:"rejectedTotal"`
	Error         string         `json:"error,omitempty"` // why the last synchronization failed
}

// teamRun allows one Git operation at a time in a copy.
type teamRun struct {
	busy   chan struct{}
	mu     sync.Mutex
	stop   context.CancelFunc // of a synchronization
	failed string
}

func (s settings) team(name string) (teamEntry, error) {
	for _, t := range s.Teams {
		if strings.EqualFold(t.Name, name) {
			return t, nil
		}
	}
	return teamEntry{}, fmt.Errorf("командное хранилище %q не найдено", name)
}

// teamsOf lists the stores that the project may use.
func (s settings) teamsOf(project string) []teamEntry {
	var out []teamEntry
	for _, t := range s.Teams {
		if slices.Contains(t.Projects, project) {
			out = append(out, t)
		}
	}
	return out
}
func (m *Manager) snapshot() settings {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cfg
}
func (m *Manager) run(t teamEntry) *teamRun {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.runs[t.File] == nil {
		m.runs[t.File] = &teamRun{busy: make(chan struct{}, 1)}
	}
	return m.runs[t.File]
}

// take waits for the copy to be free. An urgent operation stops a synchronization that may
// be waiting for a silent server.
func (r *teamRun) take(ctx context.Context, urgent bool) error {
	for {
		r.mu.Lock()
		if r.stop != nil && urgent {
			r.stop()
		}
		r.mu.Unlock()
		select {
		case r.busy <- struct{}{}:
			return nil
		case <-ctx.Done():
			return errors.New("хранилище занято другой операцией, повторите позже")
		case <-time.After(100 * time.Millisecond): // it may have started just now
		}
	}
}
func (m *Manager) repo(t teamEntry) git.Repo {
	return git.Repo{Dir: filepath.Join(m.teamDir(t), "repo"), Unattended: true,
		// A hostile object must not stop the others: nothing is checked out, files are checked one by one.
		// No command uses the remote "team": it only lets includeIf choose the identity by the address.
		Options: []string{"remote.team.url=" + t.URL, "fetch.fsckObjects=false", "transfer.fsckObjects=false", "core.longPaths=true", "user.useConfigOnly=true", "push.pushOption="},
		Env:     []string{"GIT_NO_LAZY_FETCH=1", "GIT_DEFAULT_HASH=sha1"}}
}

// address is where Git really goes for the store. The settings of the user may replace the
// address, for example HTTPS with SSH, but not lead to another repository.
func (m *Manager) address(ctx context.Context, t teamEntry, push bool) (string, error) {
	address, write, e := m.repo(t).Addresses(ctx, t.URL)
	if e != nil {
		return "", masked(e)
	}
	if push {
		address = write
	}
	if _, e = git.Protocol(address); e != nil || strings.Contains(address, "=") || len(refuse(address, 1)) > 0 {
		return "", errors.New("настройки Git (insteadOf) подставляют вместо адреса хранилища недопустимый: с паролем, токеном или другим протоколом. Уберите эту замену или подключите хранилище по адресу SSH")
	}
	if !sameRepository(ctx, t.URL, address) {
		return "", fmt.Errorf("настройки Git (insteadOf) ведут вместо адреса хранилища в другой репозиторий: %s", address)
	}
	return address, nil
}

// reader returns the copy and the name of the server to read from. Git keeps this name in the
// copy, so it does not change, but it is random for every store: settings for a remote with
// a usual name do not apply.
func (m *Manager) reader(t teamEntry, address string) (git.Repo, string) {
	repo, server := m.repo(t).At(address)
	name := path.Dir(t.File)
	repo.Options = append(repo.Options, "remote."+name+".url="+server)
	return repo, name
}

// check looks at what the status shows and a server receives, before it is saved or sent.
func (t teamEntry) check() error {
	for _, f := range []struct{ where, text string }{{"имени хранилища", t.Name}, {"адресе репозитория", t.URL}, {"имени ветки", t.Branch}} {
		if found := refuse(f.text, 1); len(found) > 0 {
			return fmt.Errorf("в %s найден секрет или невидимый символ: %s", f.where, found[0].Kind)
		}
	}
	return nil
}
func (m *Manager) teamDir(t teamEntry) string {
	return filepath.Dir(filepath.Join(m.dir, "stores", t.File))
}

// webAddress is where the same repository would be open to everyone.
func webAddress(ctx context.Context, address string) string {
	host, path, ssh := locate(ctx, address)
	if !ssh {
		if strings.HasPrefix(address, "https://") {
			return address
		}
		return ""
	}
	if part := strings.Split(strings.TrimPrefix(path, "v3/"), "/"); host == "dev.azure.com" && len(part) == 3 {
		path = part[0] + "/" + part[1] + "/_git/" + part[2]
	}
	return "https://" + host + "/" + path
}

var plainRefs = regexp.MustCompile(`^[0-9a-f]{40,64}\t`)

// openAddress chooses what to ask as a stranger: the place where Git goes if it is a web
// address, or else the address of the store.
func openAddress(t teamEntry, address string) string {
	if strings.HasPrefix(address, "https://") {
		return address
	}
	return t.URL
}

// visibility asks for the repository as a stranger. This is not done with Git: its helpers,
// .netrc and extra headers could silently add the user's access.
func (m *Manager) visibility(ctx context.Context, address string) string {
	web := webAddress(ctx, address)
	if web == "" {
		return "unknown"
	}
	r, e := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(web, "/")+"/info/refs?service=git-upload-pack", nil)
	if e != nil {
		return "unknown"
	}
	r.Header.Set("User-Agent", "git/2")
	resp, e := m.http.Do(r)
	if e != nil {
		return "unknown"
	}
	defer resp.Body.Close()
	start, _ := io.ReadAll(io.LimitReader(resp.Body, 100))
	switch {
	case resp.StatusCode == 200 && (strings.HasPrefix(resp.Header.Get("Content-Type"), "application/x-git-upload-pack-advertisement") || plainRefs.Match(start)):
		return "public"
	case resp.StatusCode == 401:
		return "private"
	}
	return "unknown" // a login page, a missing address, a refusal of a firewall
}

var errPublic = errors.New("репозиторий публичный: его прочитает любой. Для командной памяти нужен закрытый репозиторий")

// AddTeam connects a repository. An empty branch means the main one of the repository.
func (m *Manager) AddTeam(ctx context.Context, name, address, branch string) error {
	if !storeName.MatchString(name) {
		return errStoreName
	}
	if _, e := git.Protocol(address); e != nil {
		return e
	}
	if len(secrets.Find(address)) > 0 || strings.Contains(address, "=") || strings.Contains(address, "://") && strings.ContainsAny(address, "?#") {
		return errors.New("в адресе репозитория не должно быть пароля, токена, параметров и знака «=»; доступ настройте в Git")
	}
	if branch != "" && !git.ValidRef(branch) {
		return errors.New("недопустимое имя ветки")
	}
	if e := m.snapshot().free(name, ""); e != nil {
		return e
	}
	t := teamEntry{storeEntry: storeEntry{name, "team-" + strings.ToLower(rand.Text()[:16]) + "/index.sqlite"}, URL: address, Branch: branch, Projects: []string{}}
	if e := t.check(); e != nil {
		return e
	}
	limited, cancel := context.WithTimeout(ctx, gitLimit)
	defer cancel()
	actual, e := m.address(limited, t, false)
	if e != nil {
		return e
	}
	if t.Visibility = m.visibility(ctx, openAddress(t, actual)); t.Visibility == "public" {
		return errPublic
	}
	repo, server := m.reader(t, actual)
	out, e := repo.Run(limited, nil, "ls-remote", "--symref", server, "HEAD", "refs/heads/*")
	if e != nil {
		return fmt.Errorf("репозиторий не прочитан: %w", masked(e))
	}
	if t.Branch == "" {
		t.Branch = "main"
		if target, ok := strings.CutPrefix(out, "ref: refs/heads/"); ok {
			if target, _, _ = strings.Cut(target, "\t"); git.ValidRef(target) {
				t.Branch = target
			}
		}
		if e = t.check(); e != nil { // the server has chosen this name
			return e
		}
	}
	if strings.Contains(out, "\trefs/heads/") && !strings.Contains(out, "\trefs/heads/"+t.Branch+"\n") {
		return fmt.Errorf("в репозитории нет ветки %s", t.Branch)
	}
	if _, e = m.renew(ctx, t); e == nil {
		e = m.change(func(s *settings) error {
			s.Teams = append(s.Teams, t)
			return s.free(name, t.File)
		})
	}
	if e != nil {
		return errors.Join(e, m.discard(t))
	}
	m.Sync(ctx, name) // a failure is visible in status, the store stays connected
	return nil
}

// discard deletes the local copy and the index.
func (m *Manager) discard(t teamEntry) error {
	m.mu.Lock()
	s := m.opened[t.File]
	delete(m.opened, t.File)
	m.mu.Unlock()
	if s != nil {
		s.close()
	}
	return os.RemoveAll(m.teamDir(t))
}

// free tells whether a store may have this name; the file is the store itself.
func (s settings) free(name, file string) error {
	same := func(o storeEntry) bool { return strings.EqualFold(o.Name, name) && o.File != file }
	if slices.ContainsFunc(s.Stores, same) || slices.ContainsFunc(s.Teams, func(t teamEntry) bool { return same(t.storeEntry) }) {
		return errors.New("хранилище с таким именем уже есть")
	}
	return nil
}

// RemoveTeam forgets the local copy and the index. The repository stays as it is.
func (m *Manager) RemoveTeam(name string) error {
	t, e := m.snapshot().team(name)
	if e != nil {
		return e
	}
	e = m.change(func(s *settings) error {
		s.Teams = slices.DeleteFunc(s.Teams, func(o teamEntry) bool { return o.File == t.File })
		return nil
	})
	if e != nil {
		return e
	}
	ctx, cancel := context.WithTimeout(m.life, waitLimit)
	defer cancel()
	if e = m.run(t).take(ctx, true); e != nil {
		return e
	}
	// The place stays taken: nothing may use the copy any more.
	if e = m.discard(t); e != nil {
		return fmt.Errorf("хранилище отключено, но файлы не удалены: %w", e)
	}
	return nil
}

// Allow changes the local list of projects that publish to the store and read it.
func (m *Manager) Allow(name, project string, allowed bool) error {
	key := project
	if !strings.HasPrefix(project, "folder:") {
		if key = repository(context.Background(), project); key == "" {
			key = repository(context.Background(), "https://"+project)
		}
	}
	if allowed && len(refuse(key, 1)) > 0 {
		return errors.New("в адресе проекта найден секрет или невидимый символ")
	}
	return m.change(func(s *settings) error {
		i := slices.IndexFunc(s.Teams, func(t teamEntry) bool { return strings.EqualFold(t.Name, name) })
		if i < 0 {
			_, e := s.team(name)
			return e
		}
		t := &s.Teams[i]
		if !allowed {
			n := len(t.Projects)
			if t.Projects = slices.DeleteFunc(t.Projects, func(p string) bool { return p == key || p == project }); len(t.Projects) == n {
				return errors.New("этого проекта нет в списке хранилища")
			}
			return nil
		}
		if key == "" || strings.HasPrefix(key, "folder:") {
			return errors.New("у проекта нет адреса Git: разрешить можно только проект с адресом")
		}
		if !slices.Contains(t.Projects, key) {
			t.Projects = append(t.Projects, key)
			slices.Sort(t.Projects)
		}
		return nil
	})
}

// Words changes the list of words to point out before publishing. It never leaves the computer.
func (m *Manager) Words(word string, add bool) error {
	word = visible(word, false)
	if word == "" || len([]rune(word)) > maxKeyword {
		return fmt.Errorf("слово — от 1 до %d знаков", maxKeyword)
	}
	if add && len(secrets.Find(word)) > 0 {
		return errors.New("это секрет: проверка не пропустит его и без списка, а список хранится открытым текстом")
	}
	return m.change(func(s *settings) error {
		i := slices.IndexFunc(s.Words, func(w string) bool { return strings.EqualFold(w, word) })
		switch {
		case add && i < 0 && len(s.Words) >= maxTeamWords:
			return fmt.Errorf("слов в списке не больше %d", maxTeamWords)
		case add && i < 0:
			s.Words = append(s.Words, word)
		case !add && i < 0:
			return errors.New("такого слова нет в списке")
		case !add:
			s.Words = slices.Delete(s.Words, i, i+1)
		}
		return nil
	})
}

// background starts work that ends before the service does.
func (m *Manager) background(f func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.life.Err() == nil {
		m.work.Add(1)
		go func() {
			defer m.work.Done()
			f()
		}()
	}
}

// StartSync keeps the copies fresh while memory is on.
func (m *Manager) StartSync() {
	m.background(func() {
		for {
			if cfg := m.snapshot(); cfg.Enabled {
				m.syncSoon(cfg.Teams)
			}
			select {
			case <-m.life.Done():
				return
			case <-time.After(syncEvery):
			}
		}
	})
}

// syncSoon returns at once. A store that is already in work is skipped.
func (m *Manager) syncSoon(teams []teamEntry) {
	for _, t := range teams {
		m.background(func() {
			r := m.run(t)
			select {
			case r.busy <- struct{}{}:
				m.syncTaken(t, r)
			default:
			}
		})
	}
}

// syncTaken expects the place in r.busy and gives it back.
func (m *Manager) syncTaken(t teamEntry, r *teamRun) error {
	ctx, cancel := context.WithTimeout(m.life, syncLimit)
	r.mu.Lock()
	r.stop = cancel
	r.mu.Unlock()
	_, e := m.pull(ctx, t)
	stopped := errors.Is(ctx.Err(), context.Canceled)
	cancel()
	r.mu.Lock()
	r.stop = nil
	if !stopped {
		r.failed = ""
		if e != nil {
			r.failed = e.Error()
		}
	}
	r.mu.Unlock()
	<-r.busy
	if stopped {
		return errors.New("синхронизация прервана")
	}
	return e
}

// Sync updates one store, or all of them, and waits for a while. Longer work goes on.
func (m *Manager) Sync(ctx context.Context, name string) error {
	cfg := m.snapshot()
	teams := cfg.Teams
	if name != "" {
		t, e := cfg.team(name)
		if e != nil {
			return e
		}
		teams = []teamEntry{t}
	}
	ctx, cancel := context.WithTimeout(ctx, waitLimit)
	defer cancel()
	results := make(chan error, len(teams))
	for _, t := range teams {
		m.background(func() {
			r := m.run(t)
			e := r.take(ctx, false)
			if e == nil {
				e = m.syncTaken(t, r)
			}
			if e != nil {
				e = fmt.Errorf("%s: %w", t.Name, e)
			}
			results <- e
		})
	}
	var failed []error
	for range teams {
		select {
		case e := <-results:
			failed = append(failed, e)
		case <-ctx.Done():
			return errors.Join(append(failed, errors.New("синхронизация ещё идёт, результат покажет memory status"))...)
		case <-m.life.Done():
			return errors.New("служба останавливается")
		}
	}
	return errors.Join(failed...)
}

// masked hides what a server or Git may repeat in its message.
func masked(e error) error { return errors.New(secrets.Mask(e.Error())) }

// pull brings the copy and the index up to date and returns the last commit, which is empty
// for a repository without commits. It expects the place in teamRun.busy.
func (m *Manager) pull(ctx context.Context, t teamEntry) (string, error) {
	if e := t.check(); e != nil {
		return "", e
	}
	address, e := m.address(ctx, t, false)
	if e != nil {
		return "", e
	}
	repo, server := m.reader(t, address)
	network := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, gitLimit)
		defer cancel()
		out, e := repo.Run(ctx, nil, args...)
		if e != nil {
			e = masked(e)
		}
		return out, e
	}
	branch := "refs/heads/" + t.Branch
	out, e := network("ls-remote", server, branch)
	if e != nil {
		return "", e
	}
	head := ""
	for _, line := range strings.Split(out, "\n") {
		if id, name, _ := strings.Cut(line, "\t"); name == branch {
			head = id
		}
	}
	d, e := m.teamDB(ctx, t)
	if e != nil {
		return "", e
	}
	if head == "" {
		if known, _, e := d.state(ctx); e != nil || known != "" {
			return "", errors.Join(e, fmt.Errorf("в репозитории больше нет ветки %s, работает последняя копия", t.Branch))
		}
		return "", d.synced(ctx)
	}
	if len(head) == 64 {
		repo.Env = append(repo.Env, "GIT_DEFAULT_HASH=sha256")
	}
	local := func() string {
		out, _ := repo.Run(ctx, nil, "rev-parse", "--verify", "-q", teamHead+"^{commit}")
		return strings.TrimSpace(out)
	}
	fetch := func() error {
		if _, e := os.Stat(filepath.Join(repo.Dir, "HEAD")); e != nil {
			if e = repo.Init(ctx); e != nil {
				return e
			}
		}
		// Servers that can leave large files out do so; others send them, and they are skipped later.
		_, e := network("fetch", "-q", "--depth=1", "--no-tags", "--no-write-commit-graph", fmt.Sprintf("--filter=blob:limit=%d", maxFile+1), server, "+"+branch+":"+teamHead)
		return e
	}
	if local() != head {
		e = fetch()
	}
	if e == nil {
		head = local()
		e = m.reindex(ctx, t, repo, d, head)
	}
	if e != nil && ctx.Err() == nil {
		// The server has just answered, so the copy itself may be damaged. It holds nothing
		// that the repository does not have.
		if e = os.RemoveAll(repo.Dir); e == nil {
			e = fetch()
		}
		if e == nil {
			if d, e = m.renew(ctx, t); e == nil {
				head = local()
				e = m.reindex(ctx, t, repo, d, head)
			}
		}
	}
	if e != nil {
		return "", e
	}
	return head, d.synced(ctx)
}

// teamDB opens the index or makes a new one instead of a damaged or missing file.
func (m *Manager) teamDB(ctx context.Context, t teamEntry) (*database, error) {
	d, e := m.db(t.File)
	if _, missing := os.Stat(filepath.Join(m.dir, "stores", t.File)); errors.Is(e, errDamaged) || os.IsNotExist(missing) {
		return m.renew(ctx, t)
	}
	return d, e
}
func (m *Manager) renew(ctx context.Context, t teamEntry) (*database, error) {
	m.mu.Lock()
	s := m.opened[t.File]
	if s == nil {
		s = &slot{}
		m.opened[t.File] = s
	}
	m.mu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		s.db.sql.Close()
		s.db = nil
	}
	file := filepath.Join(m.dir, "stores", t.File)
	if e := errors.Join(removeDatabase(file), os.MkdirAll(filepath.Dir(file), 0700)); e != nil {
		return nil, e
	}
	d, e := openDatabase(ctx, file, true, true)
	if e == nil {
		s.db = d
	}
	return d, e
}
func (d *database) state(ctx context.Context) (head, synced string, e error) {
	e = d.sql.QueryRowContext(ctx, "SELECT head,synced FROM state").Scan(&head, &synced)
	return
}
func (d *database) synced(ctx context.Context) error {
	return d.write(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE state SET synced=?", now())
		return e
	})
}

// build changes with the program: new checks must also see the files that the old ones passed.
var build = sync.OnceValue(func() string {
	self, _ := os.Executable()
	info, e := os.Stat(self)
	if e != nil {
		return ""
	}
	return fmt.Sprint(info.Size(), info.ModTime().UnixNano())
})

// reindex makes the index equal to the files of the commit in one transaction: a search never
// sees a replaced note without its replacement.
func (m *Manager) reindex(ctx context.Context, t teamEntry, repo git.Repo, d *database, head string) error {
	if known, _, e := d.state(ctx); e != nil {
		return d.explain(e)
	} else if known == head+" "+build() {
		return nil
	}
	folder, e := notesFolder(ctx, repo, head)
	if e != nil {
		return e
	}
	var files []git.Entry
	if folder != "" {
		if files, e = repo.Tree(ctx, folder); e != nil {
			return e
		}
	}
	// Large files are missing from a partial copy. Asking for one would download it.
	objects, e := repo.Run(ctx, nil, "rev-list", "--objects", "--missing=print", "--no-walk", head)
	if e != nil {
		return e
	}
	missing := map[string]bool{}
	for _, line := range strings.Split(objects, "\n") {
		if id, ok := strings.CutPrefix(line, "?"); ok {
			missing[id] = true
		}
	}
	e = d.write(ctx, func(tx *sql.Tx) error {
		known, e := column(tx.QueryContext(ctx, "SELECT name||char(0)||sha FROM files WHERE build=?", build()))
		if e != nil {
			return e
		}
		old, names := map[string]bool{}, map[string]int{}
		for _, line := range known {
			old[line] = true
		}
		for _, f := range files {
			names[f.Name]++
		}
		// Everything that is not the same file, checked by the same program, goes away first.
		same := map[string]bool{}
		for _, f := range files {
			same[f.Name] = names[f.Name] == 1 && old[f.Name+"\x00"+f.Mode+" "+f.ID]
		}
		if e = forget(ctx, tx, same); e != nil {
			return e
		}
		record := func(f git.Entry, reason string) error {
			_, e := tx.ExecContext(ctx, "INSERT OR REPLACE INTO files(name,sha,build,reason) VALUES(?,?,?,?)", f.Name, f.Mode+" "+f.ID, build(), reason)
			return e
		}
		var read []git.Entry
		var ids []string
		for _, f := range files {
			reason := ""
			name, ok := strings.CutSuffix(f.Name, ".md")
			switch {
			case same[f.Name]:
				continue
			case names[f.Name] > 1:
				reason = "имя файла повторяется"
			case f.Mode == "120000":
				reason = "символическая ссылка"
			case f.Type != "blob":
				reason = "вложенная папка или репозиторий"
			case !ok || !noteID.MatchString(name):
				reason = "имя файла не похоже на ID заметки"
			case missing[f.ID]:
				reason = "файл больше 64 КиБ"
			default:
				read, ids = append(read, f), append(ids, f.ID)
				continue
			}
			if e = record(f, reason); e != nil {
				return e
			}
		}
		if len(read) > 0 {
			e = repo.Blobs(ctx, ids, func(i int, size int64, body io.Reader) error {
				raw, e := io.ReadAll(io.LimitReader(body, maxFile+1)) // a longer file is refused by its size
				if e != nil {
					return e
				}
				n, found, wrong := inspect(string(raw))
				if wrong == nil && len(found) == 0 && n.ID+".md" != read[i].Name {
					wrong = errors.New("ID в файле не совпадает с его именем")
				}
				if wrong != nil || len(found) > 0 {
					return record(read[i], reasons(found, wrong))
				}
				if e = put(ctx, tx, n); e != nil {
					return e
				}
				if _, e = tx.ExecContext(ctx, "UPDATE notes SET author=? WHERE id=?", n.Author, n.ID); e != nil {
					return e
				}
				return record(read[i], "")
			})
			if e != nil {
				return e
			}
		}
		if e = d.replacements(ctx, tx); e != nil {
			return e
		}
		_, e = tx.ExecContext(ctx, "UPDATE state SET head=?", head+" "+build())
		return e
	})
	return d.explain(e)
}

// notesFolder returns the tree with the notes, or nothing if there is none.
func notesFolder(ctx context.Context, repo git.Repo, head string) (string, error) {
	top, e := repo.Tree(ctx, head)
	if e != nil {
		return "", e
	}
	for _, f := range top {
		if f.Name == "notes" && f.Type == "tree" {
			return f.ID, nil
		}
	}
	return "", nil
}

// forget removes the files that are gone or changed, together with their notes.
func forget(ctx context.Context, tx *sql.Tx, keep map[string]bool) error {
	gone, e := column(tx.QueryContext(ctx, "SELECT name FROM files"))
	for _, name := range gone {
		if keep[name] {
			continue
		}
		id := strings.TrimSuffix(name, ".md")
		for _, q := range []struct{ text, arg string }{{"DELETE FROM files WHERE name=?", name}, {"DELETE FROM note_index WHERE rowid=(SELECT seq FROM notes WHERE id=?)", id}, {"DELETE FROM notes WHERE id=?", id}} {
			if _, e = tx.ExecContext(ctx, q.text, q.arg); e != nil {
				return e
			}
		}
	}
	return e
}

// column reads the only column of a query.
func column(rows *sql.Rows, e error) ([]string, error) {
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if e = rows.Scan(&s); e != nil {
			return nil, e
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// replacements derives from all the notes at once which of them are replaced, so the order
// in which they came does not matter. A replacement from another project does not count.
func (d *database) replacements(ctx context.Context, tx *sql.Tx) error {
	rows, e := tx.QueryContext(ctx, `SELECT n.id, coalesce((SELECT r.id FROM notes r WHERE r.supersedes<>'' AND r.supersedes=n.id AND r.project=n.project AND r.deleted='' ORDER BY r.created DESC, r.id LIMIT 1), '') AS actual
		FROM notes n WHERE n.deleted='' AND actual<>n.superseded_by`)
	if e != nil {
		return e
	}
	changed := map[string]string{}
	for rows.Next() {
		var id, by string
		if e = rows.Scan(&id, &by); e != nil {
			break
		}
		changed[id] = by
	}
	if e = errors.Join(e, rows.Err(), rows.Close()); e != nil {
		return e
	}
	for id, by := range changed {
		n, seq, e := d.get(ctx, tx, id)
		if e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, "UPDATE notes SET superseded_by=? WHERE seq=?", by, seq); e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, "DELETE FROM note_index WHERE rowid=?", seq); e == nil && by == "" {
			e = index(ctx, tx, seq, n)
		}
		if e != nil {
			return e
		}
	}
	return nil
}

func (m *Manager) teamStatus(ctx context.Context, t teamEntry) TeamStatus {
	r := m.run(t)
	r.mu.Lock()
	out := TeamStatus{Name: t.Name, URL: t.URL, Branch: t.Branch, Path: filepath.Join(m.dir, "stores", filepath.FromSlash(t.File)), Projects: append([]string{}, t.Projects...),
		Visibility: t.Visibility, Syncing: len(r.busy) > 0, Error: r.failed, Rejected: []RejectedFile{}}
	r.mu.Unlock()
	e := m.use(t.File, func(d *database) (e error) {
		if out.Notes, e = d.count(ctx); e != nil {
			return e
		}
		if _, out.Synced, e = d.state(ctx); e != nil {
			return e
		}
		if e = d.sql.QueryRowContext(ctx, "SELECT count(*) FROM files WHERE reason<>''").Scan(&out.RejectedTotal); e != nil {
			return e
		}
		rows, e := d.sql.QueryContext(ctx, "SELECT name,reason FROM files WHERE reason<>'' ORDER BY name LIMIT ?", maxRejected)
		if e != nil {
			return e
		}
		defer rows.Close()
		for rows.Next() {
			var f RejectedFile
			if e = rows.Scan(&f.File, &f.Reason); e != nil {
				return e
			}
			// The name itself is text from a colleague.
			f.File = "notes/" + clip(secrets.Mask(visible(f.File, false)), 100)
			out.Rejected = append(out.Rejected, f)
		}
		return rows.Err()
	})
	if e != nil && out.Error == "" {
		out.Error = e.Error()
	}
	return out
}
