package engine

import (
	"context"
	"errors"
)

var ErrConfigChanged = errors.New("настройки изменились; обновите состояние и откройте профиль заново")

type ProfileReceipt struct {
	State     string `json:"operationState"`
	ProfileID string `json:"profileID,omitempty"`
	Revision  uint64 `json:"operationRevision,omitempty"`
	ErrorCode string `json:"errorCode,omitempty"`
}
type profileOperation struct {
	receipt ProfileReceipt
	ctx     context.Context
}

// Committed receipts contain no credentials and share the atomic state commit.
// Looking up a receipt can acknowledge a lost response without writing again.
func (s *Store) ProfileResult(id string) (ProfileReceipt, Config, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := ProfileReceipt{State: "unknown"}
	if saved, ok := s.db.ProfileCommits[id]; ok {
		r = saved
	} else if op := s.profileOperations[id]; op != nil {
		r = op.receipt
		if r.State == "pending" && op.ctx.Err() != nil {
			r.State = "cancelled"
		}
	}
	c := s.db.Config
	c.Profiles = append([]Profile{}, c.Profiles...)
	c.Agents = append([]Agent{}, c.Agents...)
	return r, c, s.db.ConfigRevision
}
func (s *Store) ProfileSecretID(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.secretIDLocked(id)
}
func (s *Store) secretIDLocked(id string) string {
	if ref := s.db.SecretRefs[id]; ref != "" {
		return ref
	}
	return id
}
func (s *Store) SaveProfile(revision uint64, p Profile, c *Credentials, write func(string, Credentials) error, remove func(string) error) error {
	return s.SaveProfileContext(context.Background(), "", revision, p, c, write, remove)
}
func (s *Store) SaveProfileContext(ctx context.Context, id string, revision uint64, p Profile, c *Credentials, write func(string, Credentials) error, remove func(string) error) (err error) {
	if id != "" {
		if !ValidID(id) {
			return errors.New("неверный ID операции")
		}
		s.mu.Lock()
		if _, ok := s.db.ProfileCommits[id]; ok {
			s.mu.Unlock()
			return errors.New("операция уже завершена; проверьте её результат")
		}
		if s.profileOperations[id] != nil {
			s.mu.Unlock()
			return errors.New("операция уже принята; проверьте её результат")
		}
		if len(s.profileOperations) >= 128 {
			for key, op := range s.profileOperations {
				if op.receipt.State != "pending" {
					delete(s.profileOperations, key)
					break
				}
			}
		}
		s.profileOperations[id] = &profileOperation{receipt: ProfileReceipt{State: "pending", ProfileID: p.ID}, ctx: ctx}
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			op := s.profileOperations[id]
			if op == nil || op.receipt.State == "committed" {
				return
			}
			op.receipt.State = "failed"
			op.receipt.ErrorCode = "storage"
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				op.receipt.State = "cancelled"
				op.receipt.ErrorCode = "cancelled"
			} else if errors.Is(err, ErrConfigChanged) {
				op.receipt.ErrorCode = "conflict"
			}
		}()
	}
	select {
	case s.saveGate <- struct{}{}:
		defer func() { <-s.saveGate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	s.mu.Lock()
	config := s.db.Config
	config.Profiles = append([]Profile{}, config.Profiles...)
	if revision != s.db.ConfigRevision {
		s.mu.Unlock()
		return ErrConfigChanged
	}
	previousID := s.secretIDLocked(p.ID)
	oldRef, hadRef := s.db.SecretRefs[p.ID]
	index := -1
	for i, old := range config.Profiles {
		if old.ID == p.ID {
			index = i
			break
		}
	}
	if index >= 0 {
		if c == nil && config.Profiles[index].Endpoint != p.Endpoint {
			s.mu.Unlock()
			return errors.New("для нового адреса укажите реквизиты или явно отключите авторизацию")
		}
		config.Profiles[index] = p
	} else {
		config.Profiles = append(config.Profiles, p)
	}
	e := ValidateConfig(config)
	s.mu.Unlock()
	if e != nil {
		return e
	}
	if c != nil {
		// Existing profiles may explicitly revoke their secret. Such a profile
		// cannot launch until credentials are entered again; no fallback exists.
		revoking := index >= 0 && c.Username == "" && c.Password == "" && c.Options == ""
		if e = ValidateProfileCredentials(p.Endpoint, *c); e != nil && !revoking {
			return e
		}
	} else if index < 0 && isConnectionLink(p.Endpoint) {
		return errors.New("для нового подключения укажите реквизиты")
	}
	if e = ctx.Err(); e != nil {
		return e
	}
	newID := previousID
	if c != nil || index < 0 {
		newID = "secret-" + randomID()
	}
	rollback := func() {
		if newID != previousID {
			_ = remove(newID)
		}
	}
	// OS I/O is outside Store.mu. A late successful stage cannot commit after
	// cancellation or an intervening configuration mutation.
	if c != nil && (c.Username != "" || c.Password != "" || c.Options != "") {
		staged := *c
		staged.Endpoint = p.Endpoint
		if e = write(newID, staged); e != nil {
			rollback()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.New("профиль и реквизиты не сохранены: защищённое хранилище недоступно")
		}
	}
	s.mu.Lock()
	if e = ctx.Err(); e == nil && s.db.ConfigRevision != revision {
		e = ErrConfigChanged
	}
	if e != nil {
		s.mu.Unlock()
		rollback()
		return e
	}
	oldConfig := s.db.Config
	oldCommits := s.db.ProfileCommits
	commits := make(map[string]ProfileReceipt, len(oldCommits)+1)
	for key, value := range oldCommits {
		commits[key] = value
	}
	receipt := ProfileReceipt{State: "committed", ProfileID: p.ID, Revision: revision + 1}
	if id != "" {
		commits[id] = receipt
		if len(commits) > 128 {
			oldest := ""
			for key, r := range commits {
				if key != id && (oldest == "" || r.Revision < commits[oldest].Revision) {
					oldest = key
				}
			}
			delete(commits, oldest)
		}
	}
	s.db.Config = config
	s.db.SecretRefs[p.ID] = newID
	s.db.ConfigRevision++
	s.db.ProfileCommits = commits
	if e = s.saveLocked(); e != nil {
		s.db.Config = oldConfig
		s.db.ConfigRevision = revision
		s.db.ProfileCommits = oldCommits
		if hadRef {
			s.db.SecretRefs[p.ID] = oldRef
		} else {
			delete(s.db.SecretRefs, p.ID)
		}
		s.mu.Unlock()
		rollback()
		return errors.New("профиль и реквизиты не сохранены: запись настроек не выполнена")
	}
	if id != "" {
		s.profileOperations[id].receipt = receipt
	}
	s.mu.Unlock()
	if newID != previousID {
		_ = remove(previousID)
	}
	return nil
}
func (s *Store) ProfileCredentials(id string, read func(string) (Credentials, error)) (Credentials, error) {
	return s.ProfileCredentialsContext(context.Background(), id, read)
}
func (s *Store) ProfileCredentialsContext(ctx context.Context, id string, read func(string) (Credentials, error)) (Credentials, error) {
	for {
		if e := ctx.Err(); e != nil {
			return Credentials{}, e
		}
		s.mu.Lock()
		var p Profile
		for _, v := range s.db.Config.Profiles {
			if v.ID == id {
				p = v
				break
			}
		}
		ref := s.secretIDLocked(id)
		s.mu.Unlock()
		if p.ID == "" {
			return Credentials{}, errors.New("профиль не найден")
		}
		c, e := read(ref)
		s.mu.Lock()
		same := false
		for _, v := range s.db.Config.Profiles {
			if v == p {
				same = true
				break
			}
		}
		same = same && ref == s.secretIDLocked(id)
		s.mu.Unlock()
		if ce := ctx.Err(); ce != nil {
			return Credentials{}, ce
		}
		if !same {
			continue
		}
		return checkedCredentials(p, c, e)
	}
}
func checkedCredentials(p Profile, c Credentials, e error) (Credentials, error) {
	if e != nil {
		return Credentials{}, errors.New("защищённое хранилище недоступно")
	}
	if !CredentialsMatchEndpoint(c, p.Endpoint) {
		return Credentials{}, errors.New("учётные данные привязаны к другому адресу; обновите их в профиле")
	}
	return c, nil
}
func (s *Store) AgentCredentials(id string, read func(string) (Credentials, error)) (Agent, Profile, Credentials, error) {
	return s.AgentCredentialsContext(context.Background(), id, read)
}
func (s *Store) AgentCredentialsContext(ctx context.Context, id string, read func(string) (Credentials, error)) (Agent, Profile, Credentials, error) {
	for {
		if e := ctx.Err(); e != nil {
			return Agent{}, Profile{}, Credentials{}, e
		}
		s.mu.Lock()
		var a Agent
		var p Profile
		for _, v := range s.db.Config.Agents {
			if v.ID == id {
				a = v
				break
			}
		}
		for _, v := range s.db.Config.Profiles {
			if v.ID == a.ProfileID {
				p = v
				break
			}
		}
		ref := s.secretIDLocked(p.ID)
		s.mu.Unlock()
		if a.ID == "" {
			return a, p, Credentials{}, errors.New("неизвестный агент")
		}
		if p.ID == "" {
			return a, p, Credentials{}, errors.New("сначала выберите прокси-профиль")
		}
		c, e := read(ref)
		s.mu.Lock()
		sameA, sameP := false, false
		for _, v := range s.db.Config.Agents {
			if v == a {
				sameA = true
			}
		}
		for _, v := range s.db.Config.Profiles {
			if v == p {
				sameP = true
			}
		}
		same := sameA && sameP && ref == s.secretIDLocked(p.ID)
		s.mu.Unlock()
		if ce := ctx.Err(); ce != nil {
			return a, p, Credentials{}, ce
		}
		if !same {
			continue
		}
		c, e = checkedCredentials(p, c, e)
		return a, p, c, e
	}
}

// Delete only an orphan's resolved item. Reserve its profile ID under mu so a
// concurrent config set cannot reattach credentials during slow OS deletion.
// SaveProfile uses saveGate; unrelated config/status operations stay responsive.
func (s *Store) DeleteOrphanSecretContext(ctx context.Context, operationID, id string, remove func(string) error) error {
	if !ValidID(id) || operationID != "" && !ValidID(operationID) {
		return errors.New("неверный ID")
	}
	select {
	case s.saveGate <- struct{}{}:
		defer func() { <-s.saveGate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	s.mu.Lock()
	if operationID != "" {
		if _, ok := s.db.ProfileCommits[operationID]; ok {
			s.mu.Unlock()
			return errors.New("операция уже завершена; проверьте её результат")
		}
		if s.profileOperations[operationID] != nil {
			s.mu.Unlock()
			return errors.New("операция уже принята; проверьте её результат")
		}
	}
	for _, p := range s.db.Config.Profiles {
		if p.ID == id {
			s.mu.Unlock()
			return ErrConfigChanged
		}
	}
	ref := s.secretIDLocked(id)
	s.orphanDeletes[id] = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.orphanDeletes, id); s.mu.Unlock() }()
	if e := ctx.Err(); e != nil {
		return e
	}
	if e := remove(ref); e != nil {
		return errors.New("секрет не удалён: защищённое хранилище недоступно")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	oldRef, hadRef := s.db.SecretRefs[id]
	oldRevision := s.db.ConfigRevision
	oldCommits := s.db.ProfileCommits
	commits := make(map[string]ProfileReceipt, len(oldCommits)+1)
	for key, value := range oldCommits {
		commits[key] = value
	}
	delete(s.db.SecretRefs, id)
	s.db.ConfigRevision++
	if operationID != "" {
		commits[operationID] = ProfileReceipt{State: "committed", ProfileID: id, Revision: s.db.ConfigRevision}
		if len(commits) > 128 {
			oldest := ""
			for key, r := range commits {
				if key != operationID && (oldest == "" || r.Revision < commits[oldest].Revision) {
					oldest = key
				}
			}
			delete(commits, oldest)
		}
	}
	s.db.ProfileCommits = commits
	if e := s.saveLocked(); e != nil {
		if hadRef {
			s.db.SecretRefs[id] = oldRef
		}
		s.db.ConfigRevision = oldRevision
		s.db.ProfileCommits = oldCommits
		return errors.New("не удалось подтвердить удаление секрета; проверьте состояние")
	}
	return nil
}
