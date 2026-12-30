package addon

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"agentproxy.dev/core/internal/engine"
)

// Agents that can receive add-ons.
var Agents = []string{"claude", "codex"}

type Source struct {
	URL  string `json:"url"`
	Ref  string `json:"ref,omitempty"`
	Path string `json:"path,omitempty"` // add-on directory inside the repository
}
type Entry struct {
	ID string `json:"id"`
	Source
	Commit    string   `json:"commit"`
	Digest    string   `json:"digest"`
	Dir       string   `json:"dir"` // relative to <data>/addons
	Installed string   `json:"installed"`
	Enabled   bool     `json:"enabled"`
	Agents    []string `json:"agents"`
	Projects  []string `json:"projects,omitempty"` // empty: every project
	SecretRef string   `json:"secretRef,omitempty"`
	KeysSet   []string `json:"keysSet,omitempty"`
	Spec      Spec     `json:"spec"`
}
type Failure struct {
	Time    string `json:"time"`
	Message string `json:"message"`
}
type Status struct {
	Entry
	Errors      []Failure `json:"errors,omitempty"`
	MissingKeys []string  `json:"missingKeys,omitempty"`
	Facts       []string  `json:"facts"`
}

// Preview is what the user sees before anything from the add-on may run.
type Preview struct {
	ID string `json:"id"`
	Source
	Commit         string      `json:"commit"`
	Digest         string      `json:"digest"`
	Version        string      `json:"version,omitempty"`
	Description    string      `json:"description,omitempty"`
	License        string      `json:"license,omitempty"`
	Facts          []string    `json:"facts"`
	Components     []Component `json:"components"`
	Keys           []Key       `json:"keys,omitempty"`
	Warnings       []string    `json:"warnings,omitempty"`
	PreviousCommit string      `json:"previousCommit,omitempty"`
	Added          []string    `json:"added,omitempty"`
	Removed        []string    `json:"removed,omitempty"`
	Files          []string    `json:"files,omitempty"`
}
type SecretStore interface {
	ReadSecret(string) (engine.Credentials, error)
	WriteSecret(string, engine.Credentials) error
	DeleteSecret(string) error
}

// Manager owns the registry. It lives in the service, the only writer.
type Manager struct {
	mu       sync.Mutex
	dir      string
	secrets  SecretStore
	entries  []Entry
	failures map[string][]Failure
	launches map[*Launch]bool
	damaged  error
	patience time.Duration // total wait for keys at launch
}

func base(dir string) string { return filepath.Join(dir, "addons") }

func OpenManager(dir string, secrets SecretStore) *Manager {
	m := &Manager{dir: dir, secrets: secrets, failures: map[string][]Failure{}, launches: map[*Launch]bool{}, patience: 4 * time.Second}
	raw, e := os.ReadFile(filepath.Join(base(dir), "registry.json"))
	if e == nil && json.Unmarshal(raw, &m.entries) != nil || e != nil && !os.IsNotExist(e) {
		m.entries, m.damaged = nil, errors.New("реестр дополнений повреждён, дополнения не подключены")
	}
	if raw, e = os.ReadFile(filepath.Join(base(dir), "errors.json")); e == nil {
		if json.Unmarshal(raw, &m.failures) != nil || m.failures == nil {
			m.failures = map[string][]Failure{}
		}
	}
	m.collect()
	return m
}

func writeJSON(path string, v any) error {
	raw, e := json.MarshalIndent(v, "", "  ")
	if e != nil {
		return e
	}
	return writeFile(path, raw, 0600)
}

// writeFile replaces the file atomically, so concurrent launches never see half of it.
func writeFile(path string, raw []byte, perm os.FileMode) error {
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".new-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	_, e = f.Write(raw)
	if e = errors.Join(e, f.Chmod(perm), f.Close()); e != nil {
		return e
	}
	return os.Rename(f.Name(), path)
}

type staged struct {
	Source
	Commit string `json:"commit"`
}

func digestOf(meta staged, spec Spec, files map[string]string) string {
	h := sha256.New()
	enc := json.NewEncoder(h)
	enc.Encode(meta)
	enc.Encode(spec)
	enc.Encode(files) // maps encode with sorted keys
	return hex.EncodeToString(h.Sum(nil))
}
func hashFiles(root string) (map[string]string, error) {
	out := map[string]string{}
	e := filepath.WalkDir(root, func(file string, d fs.DirEntry, e error) error {
		if e != nil || d.IsDir() {
			return e
		}
		rel, _ := filepath.Rel(root, file)
		info, e := d.Info()
		if e != nil {
			return e
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, e := os.Readlink(file)
			out[filepath.ToSlash(rel)] = "link " + target
			return e
		}
		if !info.Mode().IsRegular() {
			return errors.New("неожиданный тип файла")
		}
		f, e := os.Open(file)
		if e != nil {
			return e
		}
		defer f.Close()
		h := sha256.New()
		_, e = io.Copy(h, f)
		out[filepath.ToSlash(rel)] = fmt.Sprintf("%x %v", h.Sum(nil), info.Mode().Perm()&0100 != 0)
		return e
	})
	return out, e
}

// inspect parses and hashes a downloaded tree; Stage and Confirm must agree on it.
func inspect(src string, meta staged) (Spec, map[string]string, string, error) {
	root := src
	if meta.Path != "" {
		if !filepath.IsLocal(filepath.FromSlash(meta.Path)) {
			return Spec{}, nil, "", errors.New("--path должен быть относительным путём внутри репозитория")
		}
		root = filepath.Join(src, filepath.FromSlash(meta.Path))
		real, e := filepath.EvalSymlinks(root)
		top, e2 := filepath.EvalSymlinks(src)
		if e != nil || e2 != nil || !within(top, real) {
			return Spec{}, nil, "", errors.New("каталог --path не найден в репозитории")
		}
	}
	spec, e := Parse(root)
	if e != nil {
		return spec, nil, "", e
	}
	files, e := hashFiles(src)
	return spec, files, digestOf(meta, spec, files), e
}

// Stage downloads a version next to the installed one and describes it. It runs in
// the CLI, with the user's Git access, and changes nothing that launches use. A new
// source may turn out to be one of the known add-ons; then it is shown as an update.
func Stage(ctx context.Context, dir string, source Source, installed *Entry, known ...Entry) (Preview, error) {
	staging := filepath.Join(base(dir), "staging")
	if e := os.MkdirAll(staging, 0700); e != nil {
		return Preview{}, e
	}
	entries, _ := os.ReadDir(staging)
	for _, entry := range entries {
		if info, e := entry.Info(); e == nil && strings.HasPrefix(entry.Name(), ".new-") && time.Since(info.ModTime()) > time.Hour {
			os.RemoveAll(filepath.Join(staging, entry.Name()))
		}
	}
	tmp, e := os.MkdirTemp(staging, ".new-")
	if e != nil {
		return Preview{}, e
	}
	defer os.RemoveAll(tmp)
	commit, warnings, e := fetch(ctx, source.URL, source.Ref, filepath.Join(tmp, "src"))
	if e != nil {
		return Preview{}, e
	}
	meta := staged{source, commit}
	spec, files, digest, e := inspect(filepath.Join(tmp, "src"), meta)
	if e != nil {
		return Preview{}, e
	}
	id := strings.ToLower(spec.Name)
	p := Preview{ID: id, Source: source, Commit: commit, Digest: digest, Version: clean(spec.Version), Description: clean(spec.Description), License: clean(spec.License), Facts: spec.Facts(), Components: spec.Components(), Keys: spec.Keys, Warnings: append(warnings, spec.Warnings...)}
	if i := slices.IndexFunc(known, func(e Entry) bool { return e.ID == id }); installed == nil && i >= 0 {
		if installed = &known[i]; installed.URL != source.URL || installed.Path != source.Path {
			return Preview{}, errOtherSource(id)
		}
	}
	if installed != nil {
		if installed.ID != id {
			return Preview{}, fmt.Errorf("имя дополнения изменилось с %s на %s: удалите старое и установите новое", installed.ID, id)
		}
		p.PreviousCommit = installed.Commit
		old := installed.Spec.Facts()
		for _, line := range p.Facts {
			if !slices.Contains(old, line) {
				p.Added = append(p.Added, line)
			}
		}
		for _, line := range old {
			if !slices.Contains(p.Facts, line) {
				p.Removed = append(p.Removed, line)
			}
		}
		// Commands may stay the same while the scripts behind them change.
		before, e := hashFiles(filepath.Join(base(dir), filepath.FromSlash(strings.TrimSuffix(installed.Dir, "/"+installed.Path))))
		if e != nil {
			return Preview{}, errors.New("файлы установленной версии не прочитаны")
		}
		for _, name := range sortedKeys(files) {
			if old, ok := before[name]; !ok {
				p.Files = append(p.Files, "+ "+clean(name))
			} else if old != files[name] {
				p.Files = append(p.Files, "~ "+clean(name))
			}
		}
		for _, name := range sortedKeys(before) {
			if _, ok := files[name]; !ok {
				p.Files = append(p.Files, "- "+clean(name))
			}
		}
	}
	if e = writeJSON(filepath.Join(tmp, "meta.json"), meta); e != nil {
		return Preview{}, e
	}
	target := filepath.Join(staging, id)
	if e = os.RemoveAll(target); e != nil {
		return Preview{}, e
	}
	return p, os.Rename(tmp, target)
}

func errOtherSource(id string) error {
	return fmt.Errorf("дополнение %s уже установлено из другого источника: сначала удалите его", id)
}
func validAddonID(id string) bool {
	return id != MemoryID && nativeName.MatchString(id) && id == strings.ToLower(id) && !strings.Contains(id, "..")
}

// Confirm installs exactly the version the user has seen: the digest covers the
// source, the commit, the parsed commands and every file.
func (m *Manager) Confirm(id, digest string) (Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.damaged != nil {
		return Entry{}, m.damaged
	}
	if !validAddonID(id) {
		return Entry{}, errors.New("неверное имя дополнения")
	}
	staging := filepath.Join(base(m.dir), "staging", id)
	var meta staged
	raw, e := os.ReadFile(filepath.Join(staging, "meta.json"))
	if e != nil || json.Unmarshal(raw, &meta) != nil {
		return Entry{}, errors.New("нет скачанной версии для подтверждения: сначала выполните install или update")
	}
	src := filepath.Join(staging, "src")
	spec, _, actual, e := inspect(src, meta)
	if e != nil {
		return Entry{}, e
	}
	if actual != digest || strings.ToLower(spec.Name) != id {
		return Entry{}, errors.New("подтверждение не совпадает со скачанной версией: посмотрите её заново")
	}
	i := m.index(id)
	entry := Entry{ID: id, Agents: slices.Clone(Agents)}
	if i >= 0 {
		entry = m.entries[i]
		if entry.URL != meta.URL || entry.Path != meta.Path {
			return Entry{}, errOtherSource(id)
		}
	}
	rel := filepath.Join("pkg", id, digest[:16]+"-"+strings.ToLower(rand.Text()[:6]))
	if e = os.MkdirAll(filepath.Join(base(m.dir), rel), 0700); e != nil {
		return Entry{}, e
	}
	if e = os.Rename(src, filepath.Join(base(m.dir), rel, "src")); e != nil {
		return Entry{}, e
	}
	entry.Source, entry.Commit, entry.Digest, entry.Spec = meta.Source, meta.Commit, digest, spec
	entry.Dir = filepath.ToSlash(rel) + "/src"
	if meta.Path != "" {
		entry.Dir += "/" + meta.Path
	}
	entry.Installed = time.Now().UTC().Format(time.RFC3339)
	old := slices.Clone(m.entries)
	if i >= 0 {
		m.entries[i] = entry
	} else {
		m.entries = append(m.entries, entry)
	}
	if e = m.save(old); e != nil {
		return Entry{}, e
	}
	delete(m.failures, id)
	m.saveFailures()
	os.RemoveAll(staging)
	m.collect()
	return entry, nil
}
func (m *Manager) index(id string) int {
	return slices.IndexFunc(m.entries, func(e Entry) bool { return e.ID == id })
}
func (m *Manager) save(old []Entry) error {
	if m.damaged != nil {
		m.entries = old
		return m.damaged
	}
	if e := writeJSON(filepath.Join(base(m.dir), "registry.json"), m.entries); e != nil {
		m.entries = old
		return e
	}
	return nil
}
func (m *Manager) saveFailures() {
	writeJSON(filepath.Join(base(m.dir), "errors.json"), m.failures)
}

// change edits one entry and rolls it back if the registry cannot be written.
func (m *Manager) change(id string, edit func(*Entry) error) (Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.index(id)
	if m.damaged != nil {
		return Entry{}, m.damaged
	}
	if i < 0 {
		return Entry{}, fmt.Errorf("дополнение %s не установлено", clean(id))
	}
	old := slices.Clone(m.entries)
	entry := m.entries[i]
	if e := edit(&entry); e != nil {
		return Entry{}, e
	}
	m.entries[i] = entry
	return entry, m.save(old)
}

// Enable without agents or projects means all of them.
func (m *Manager) Enable(id string, agents, projects []string) (Entry, error) {
	if len(agents) == 0 {
		agents = slices.Clone(Agents)
	}
	for _, a := range agents {
		if !slices.Contains(Agents, a) {
			return Entry{}, fmt.Errorf("дополнения для агента %s не поддерживаются, доступны: %s", clean(a), strings.Join(Agents, ", "))
		}
	}
	var dirs []string
	for _, p := range projects {
		real, e := filepath.EvalSymlinks(p)
		if e != nil || !filepath.IsAbs(real) {
			return Entry{}, fmt.Errorf("каталог проекта не найден: %s", clean(p))
		}
		dirs = append(dirs, real)
	}
	return m.change(id, func(e *Entry) error { e.Enabled, e.Agents, e.Projects = true, agents, dirs; return nil })
}
func (m *Manager) Disable(id string) error {
	_, e := m.change(id, func(e *Entry) error { e.Enabled = false; return nil })
	return e
}

// Discard deletes a downloaded version that was not confirmed. Unlike Remove, it
// can never touch an installed add-on.
func (m *Manager) Discard(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !validAddonID(id) {
		return errors.New("неверное имя дополнения")
	}
	staging := filepath.Join(base(m.dir), "staging", id)
	if _, e := os.Stat(staging); e != nil {
		return errors.New("нет скачанной версии для удаления")
	}
	return os.RemoveAll(staging)
}
func (m *Manager) Remove(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !validAddonID(id) {
		return errors.New("неверное имя дополнения")
	}
	i := m.index(id)
	staging := filepath.Join(base(m.dir), "staging", id)
	if i < 0 {
		if _, e := os.Stat(staging); e == nil && m.damaged == nil {
			return os.RemoveAll(staging) // a declined preview
		}
		return cmpErr(m.damaged, fmt.Errorf("дополнение %s не установлено", id))
	}
	if ref := m.entries[i].SecretRef; ref != "" {
		if e := m.secrets.DeleteSecret(ref); e != nil {
			return e
		}
	}
	old := slices.Clone(m.entries)
	m.entries = slices.Delete(m.entries, i, i+1)
	if e := m.save(old); e != nil {
		return e
	}
	delete(m.failures, id)
	m.saveFailures()
	os.RemoveAll(staging)
	os.RemoveAll(filepath.Join(base(m.dir), "data", id))
	m.collect()
	return nil
}
func cmpErr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

var reservedKeys = []string{"PATH", "HOME", "SHELL", "ENV", "BASH_ENV", "NODE_OPTIONS", "PYTHONPATH"}

func validKey(name string) bool {
	up := strings.ToUpper(name)
	for _, prefix := range []string{"AGENTPROXY_", "PLUGIN_", "CLAUDE_PLUGIN_", "DYLD_", "LD_"} {
		if strings.HasPrefix(up, prefix) {
			return false
		}
	}
	return envName.MatchString(name) && !slices.Contains(reservedKeys, up) && !strings.HasSuffix(up, "_PROXY")
}

var errKeysLost = errors.New("ключи дополнения не найдены в защищённом хранилище, задайте их заново")

// All keys of an add-on share one item in the system secret storage. The item name
// is random, so a reinstalled add-on cannot pick up keys given to an earlier one.
func (m *Manager) readKeys(e Entry) (map[string]string, error) {
	keys := map[string]string{}
	if e.SecretRef == "" || len(e.KeysSet) == 0 {
		return keys, nil
	}
	c, err := m.secrets.ReadSecret(e.SecretRef)
	if err != nil {
		return nil, err
	}
	if c.Options == "" || json.Unmarshal([]byte(c.Options), &keys) != nil {
		return nil, errKeysLost
	}
	return keys, nil
}

// SetKey stores a value; an empty value deletes the key.
func (m *Manager) SetKey(id, name, value string) error {
	if !validKey(name) {
		return errors.New("недопустимое имя ключа")
	}
	if len(value) > 8192 || strings.ContainsAny(value, "\x00\r\n") {
		return errors.New("ключ должен быть одной строкой до 8 КиБ")
	}
	_, e := m.change(id, func(entry *Entry) error {
		keys, e := m.readKeys(*entry)
		if errors.Is(e, errKeysLost) {
			keys = map[string]string{}
		} else if e != nil {
			return e
		}
		if value == "" {
			delete(keys, name)
		} else {
			keys[name] = value
		}
		entry.KeysSet = sortedKeys(keys)
		if len(keys) == 0 {
			ref := entry.SecretRef
			entry.SecretRef = ""
			if ref == "" {
				return nil
			}
			return m.secrets.DeleteSecret(ref)
		}
		if entry.SecretRef == "" {
			entry.SecretRef = "addon-" + strings.ToLower(rand.Text())
		}
		raw, _ := json.Marshal(keys)
		return m.secrets.WriteSecret(entry.SecretRef, engine.Credentials{Options: string(raw)})
	})
	return e
}

func (m *Manager) List() []Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Status{}
	for _, e := range m.entries {
		s := Status{Entry: e, Errors: slices.Clone(m.failures[e.ID]), Facts: e.Spec.Facts()}
		for _, k := range e.Spec.Keys {
			if k.Required && !slices.Contains(e.KeysSet, k.Name) {
				s.MissingKeys = append(s.MissingKeys, k.Name)
			}
		}
		out = append(out, s)
	}
	return out
}
func (m *Manager) Failures(id string) []Failure {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.failures[id])
}
func (m *Manager) Damaged() error { m.mu.Lock(); defer m.mu.Unlock(); return m.damaged }

// Report keeps the last failures of an add-on for `addon show`.
func (m *Manager) Report(id, message string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reportLocked(id, message)
}
func (m *Manager) reportLocked(id, message string) {
	if m.index(id) < 0 && id != MemoryID {
		return
	}
	for l := range m.launches {
		for _, a := range l.Addons {
			if a.ID == id {
				for _, v := range a.Keys {
					if len(v) > 3 {
						message = strings.ReplaceAll(message, v, "***")
					}
				}
			}
		}
	}
	list := m.failures[id]
	message = clip(strings.TrimSpace(clean(message)), 500)
	now := time.Now().UTC().Format(time.RFC3339)
	if n := len(list); n > 0 && list[n-1].Message == message {
		list[n-1].Time = now
	} else {
		list = append(list, Failure{now, message})
	}
	m.failures[id] = list[max(0, len(list)-5):]
	m.saveFailures()
}

// MemoryID is reserved: an add-on from Git cannot take this name.
const MemoryID = "agentproxy-memory"

// Builtin is a part of AgentProxy that reaches agents the same way as add-ons. The
// service answers its hooks and its MCP server "memory" itself, without a process.
type Builtin struct {
	ID      string
	Hooks   []string // events
	Handler http.Handler
	Failure string // why it cannot be connected
}

func (m *Manager) builtin(b Builtin, project string) (Active, error) {
	if b.Failure != "" {
		return Active{}, errors.New(b.Failure)
	}
	cache := filepath.Join(base(m.dir), "builtin", b.ID)
	a := Active{ID: b.ID, Name: b.ID, Cache: cache, Project: project, Builtin: true, handler: b.Handler}
	for _, event := range b.Hooks {
		a.Components.Hooks = append(a.Components.Hooks, Hook{Event: event, Timeout: 1})
	}
	a.Components.Servers = []Server{{Name: "memory", Type: "http"}}
	return a, os.MkdirAll(cache, 0700)
}

// Launch selects the add-ons for one agent in one project; nil means none.
func (m *Manager) Launch(agent, project string, builtin ...Builtin) *Launch {
	if !slices.Contains(Agents, agent) {
		return nil
	}
	if real, e := filepath.EvalSymlinks(project); e == nil {
		project = real
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	l := &Launch{Agent: agent, Project: project, Token: rand.Text(), manager: m}
	// Built-ins go first: their output is small and must survive a shared limit.
	for _, b := range builtin {
		a, e := m.builtin(b, project)
		if e != nil {
			m.reportLocked(b.ID, "не подключено: "+e.Error())
			l.Warnings = append(l.Warnings, b.ID+" не подключено: "+clean(e.Error()))
			continue
		}
		l.Addons = append(l.Addons, a)
	}
	if m.damaged != nil {
		l.Warnings = append(l.Warnings, m.damaged.Error())
		return l
	}
	// The system storage may ask the user first; the agent must not wait for that.
	deadline := time.After(m.patience)
	expired := false
	keysOf := func(e Entry) (map[string]string, error) {
		type answer struct {
			keys map[string]string
			err  error
		}
		slow := errors.New("защищённое хранилище не ответило вовремя")
		if e.SecretRef != "" && expired {
			return nil, slow
		}
		done := make(chan answer, 1)
		go func() { keys, err := m.readKeys(e); done <- answer{keys, err} }()
		select {
		case a := <-done:
			return a.keys, a.err
		case <-deadline:
			expired = true
			return nil, slow
		}
	}
	for _, e := range m.entries {
		if !e.Enabled || !slices.Contains(e.Agents, agent) {
			continue
		}
		if len(e.Projects) > 0 && !slices.ContainsFunc(e.Projects, func(dir string) bool { return within(dir, project) }) {
			continue
		}
		keys, err := keysOf(e)
		root := filepath.Join(base(m.dir), filepath.FromSlash(e.Dir))
		if err == nil {
			_, err = os.Stat(root)
		}
		data := filepath.Join(base(m.dir), "data", e.ID)
		if err == nil {
			err = os.MkdirAll(data, 0700)
		}
		if err != nil {
			m.reportLocked(e.ID, "не подключено: "+err.Error())
			l.Warnings = append(l.Warnings, "дополнение "+e.ID+" не подключено: "+clean(err.Error()))
			continue
		}
		c := e.Spec.Claude
		if agent == "codex" {
			c = e.Spec.Codex
		}
		if len(c.Hooks)+len(c.Servers)+len(c.Skills) == 0 {
			continue
		}
		plain := []string{}
		for _, k := range e.Spec.Keys {
			if !k.Secret {
				plain = append(plain, k.Name)
			}
		}
		l.Addons = append(l.Addons, Active{ID: e.ID, Name: e.Spec.Name, Version: e.Spec.Version, Root: root, Data: data, Cache: filepath.Join(base(m.dir), filepath.FromSlash(path.Dir(strings.TrimSuffix(e.Dir, "/"+e.Path)))), Project: project, Components: c, Plain: plain, Keys: keys})
	}
	if len(l.Addons) == 0 && len(l.Warnings) == 0 {
		return nil
	}
	m.launches[l] = true
	return l
}

// Release ends a launch and lets old versions of its add-ons go.
func (m *Manager) Release(l *Launch) {
	if l == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.launches, l)
	m.collect()
}

// collect deletes versions that neither the registry nor a running session uses.
func (m *Manager) collect() {
	if m.damaged != nil {
		return
	}
	used := []string{}
	for _, e := range m.entries {
		used = append(used, filepath.Join(base(m.dir), filepath.FromSlash(e.Dir)))
	}
	for l := range m.launches {
		for _, a := range l.Addons {
			used = append(used, a.Root)
		}
	}
	pkg := filepath.Join(base(m.dir), "pkg")
	addons, _ := os.ReadDir(pkg)
	for _, a := range addons {
		versions, _ := os.ReadDir(filepath.Join(pkg, a.Name()))
		for _, v := range versions {
			path := filepath.Join(pkg, a.Name(), v.Name())
			if !slices.ContainsFunc(used, func(root string) bool { return within(path, root) }) {
				os.RemoveAll(path)
			}
		}
		os.Remove(filepath.Join(pkg, a.Name())) // only succeeds when empty
	}
}
