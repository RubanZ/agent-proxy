package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sync"
)

type Profile struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Endpoint string `json:"endpoint"`
}
type Agent struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	ProfileID  string `json:"profileID"`
	Executable string `json:"executable"`
	Mode       string `json:"mode"`
}
type Config struct {
	Version  int       `json:"version"`
	Profiles []Profile `json:"profiles"`
	Agents   []Agent   `json:"agents"`
}
type Counts struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	Cached     int64 `json:"cached"`
	CacheWrite int64 `json:"cacheWrite"`
	Reasoning  int64 `json:"reasoning"`
}
type UsageRow struct {
	Agent     string   `json:"agent"`
	Model     string   `json:"model"`
	Source    string   `json:"source"`
	Counts    Counts   `json:"counts"`
	Updated   string   `json:"updated"`
	Available []string `json:"available"`
}
type Database struct {
	Bypass         Bypass                    `json:"bypass"`
	Config         Config                    `json:"config"`
	ConfigRevision uint64                    `json:"configRevision"`
	SecretRefs     map[string]string         `json:"secretRefs,omitempty"`
	ProfileCommits map[string]ProfileReceipt `json:"profileCommits,omitempty"`
	Usage          []UsageRow                `json:"usage"`
	Counters       map[string]Counts         `json:"counters"`
	Seen           map[string]bool           `json:"seen"`
}
type Store struct {
	mu                sync.Mutex
	path              string
	db                Database
	saveGate          chan struct{}
	profileOperations map[string]*profileOperation
	orphanDeletes     map[string]bool
}

func (s *Store) Directory() string { return filepath.Dir(s.path) }

var identifier = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func ValidID(s string) bool { return identifier.MatchString(s) }
func DefaultConfig() Config {
	return Config{Version: 1, Profiles: []Profile{}, Agents: []Agent{
		{ID: "codex", Name: "Codex", Mode: "guarded"}, {ID: "claude", Name: "Claude Code", Mode: "guarded"}, {ID: "agy", Name: "Antigravity", Mode: "guarded"},
	}}
}
func ValidateConfig(c Config) error {
	if c.Version != 1 || len(c.Agents) != 3 || len(c.Profiles) > 64 {
		return errors.New("неподдерживаемая структура настроек")
	}
	profiles := map[string]bool{}
	for _, p := range c.Profiles {
		if !ValidID(p.ID) || profiles[p.ID] || len(p.Name) > 120 || p.Name == "" {
			return errors.New("неверный ID или имя профиля")
		}
		parsed, e := ParseProxy(p.Endpoint)
		if e != nil || parsed.HasCredentials || isConnectionLink(p.Endpoint) && parsed.Endpoint != p.Endpoint {
			return errors.New("нужен корректный адрес прокси без реквизитов в URL")
		}
		profiles[p.ID] = true
	}
	agents := map[string]bool{}
	for _, a := range c.Agents {
		if (a.ID != "codex" && a.ID != "claude" && a.ID != "agy") || agents[a.ID] {
			return errors.New("неверный агент")
		}
		agents[a.ID] = true
		if a.ProfileID != "" && !profiles[a.ProfileID] {
			return errors.New("профиль агента не существует")
		}
		if a.Mode != "guarded" && a.Mode != "api" && a.Mode != "strict" {
			return errors.New("неверный режим защиты")
		}
		if a.Executable != "" && !filepath.IsAbs(a.Executable) {
			return errors.New("путь CLI должен быть абсолютным")
		}
	}
	return nil
}
func OpenStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info, e := os.Lstat(dir)
	if e != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("каталог данных должен принадлежать пользователю и иметь права 0700")
	}
	s := &Store{path: filepath.Join(dir, "state.json"), saveGate: make(chan struct{}, 1), profileOperations: map[string]*profileOperation{}, orphanDeletes: map[string]bool{}}
	s.db = Database{Config: DefaultConfig(), Bypass: DefaultBypass(), Usage: []UsageRow{}, Counters: map[string]Counts{}, Seen: map[string]bool{}}
	if i, err := os.Lstat(s.path); err == nil {
		if !i.Mode().IsRegular() || runtime.GOOS != "windows" && i.Mode().Perm()&0077 != 0 {
			return nil, errors.New("state.json должен быть обычным приватным файлом 0600")
		}
		if i.Size() > 16<<20 {
			return nil, errors.New("состояние превышает лимит 16 MiB")
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	raw, e := os.ReadFile(s.path)
	if e == nil {
		if e = json.Unmarshal(raw, &s.db); e != nil {
			return nil, errors.New("повреждена база состояния; автоматический сброс запрещён")
		}
		if e = ValidateConfig(s.db.Config); e != nil {
			return nil, e
		}
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	policy, err := s.db.Bypass.compile()
	if err != nil {
		return nil, err
	}
	s.db.Bypass = policy.settings
	if s.db.Counters == nil {
		s.db.Counters = map[string]Counts{}
	}
	if s.db.Seen == nil {
		s.db.Seen = map[string]bool{}
	}
	if s.db.SecretRefs == nil {
		s.db.SecretRefs = map[string]string{}
	}
	if s.db.ProfileCommits == nil {
		s.db.ProfileCommits = map[string]ProfileReceipt{}
	}
	return s, nil
}
func (s *Store) saveLocked() error {
	b, e := json.MarshalIndent(s.db, "", "  ")
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(s.path), ".state-")
	if e != nil {
		return e
	}
	name := f.Name()
	defer os.Remove(name)
	if _, e = f.Write(b); e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	return os.Rename(name, s.path)
}
func (s *Store) Config() Config {
	c, _ := s.ConfigSnapshot()
	return c
}
func (s *Store) ConfigSnapshot() (Config, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, _ := json.Marshal(s.db.Config)
	var c Config
	json.Unmarshal(b, &c)
	return c, s.db.ConfigRevision
}
func (s *Store) SetConfig(c Config) error {
	if e := ValidateConfig(c); e != nil {
		return e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range c.Profiles {
		if s.orphanDeletes[p.ID] {
			return errors.New("удаление реквизитов профиля ещё выполняется; повторите изменение настроек позже")
		}
	}
	old := s.db.Config
	oldRevision := s.db.ConfigRevision
	s.db.Config = c
	s.db.ConfigRevision++
	if e := s.saveLocked(); e != nil {
		s.db.Config = old
		s.db.ConfigRevision = oldRevision
		return e
	}
	return nil
}
func (s *Store) Usage() []UsageRow {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]UsageRow{}, s.db.Usage...)
}
func (s *Store) Agent(id string) (Agent, Profile, error) {
	c := s.Config()
	for _, a := range c.Agents {
		if a.ID == id {
			for _, p := range c.Profiles {
				if p.ID == a.ProfileID {
					return a, p, nil
				}
			}
			return a, Profile{}, errors.New("сначала выберите прокси-профиль")
		}
	}
	return Agent{}, Profile{}, fmt.Errorf("неизвестный агент")
}
