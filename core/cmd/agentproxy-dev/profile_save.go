package main

import (
	"agentproxy.dev/core/internal/engine"
	"agentproxy.dev/core/internal/platform"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

const profileSaveVersion = 2

// Preflight + POST share 45s; one read-only recovery has 5s. Both fit
// inside the UI's 60s budget. A server operation gets at most 35s.
const profileActionBudget = 45 * time.Second
const profileRecoveryBudget = 5 * time.Second
const profileServerBudget = 35 * time.Second

type profileSaveRequest struct {
	OperationVersion int                 `json:"operationVersion"`
	ExpectedRevision *uint64             `json:"expectedRevision"`
	Profile          engine.Profile      `json:"profile"`
	Credentials      *engine.Credentials `json:"credentials,omitempty"`
	OperationID      string              `json:"operationID,omitempty"`
}
type profileSecretStore interface {
	ReadSecret(string) (engine.Credentials, error)
	WriteSecret(string, engine.Credentials) error
	DeleteSecret(string) error
}
type nativeProfileSecrets struct{}

func (nativeProfileSecrets) ReadSecret(id string) (engine.Credentials, error) {
	return platform.ReadSecret(id)
}
func (nativeProfileSecrets) WriteSecret(id string, c engine.Credentials) error {
	return platform.WriteSecret(id, c)
}
func (nativeProfileSecrets) DeleteSecret(id string) error { return platform.DeleteSecret(id) }
func (s *Service) profileSecrets() profileSecretStore {
	if s.secretStore != nil {
		return s.secretStore
	}
	return nativeProfileSecrets{}
}
func requireProfileSave(ctx context.Context, dir string) error {
	var status struct {
		ProtocolVersion    int `json:"protocolVersion"`
		ProfileSaveVersion int `json:"profileSaveVersion"`
	}
	if e := requestContext(ctx, dir, "GET", "/status", nil, &status, false); e != nil {
		return e
	}
	if status.ProtocolVersion < 2 || status.ProfileSaveVersion != profileSaveVersion {
		return errors.New("работает старое ядро: сохранение профиля недоступно; завершите свои сессии и перезапустите ядро вручную")
	}
	return nil
}
func saveProfileCommand(dir string, input io.Reader) error {
	ctx, cancel := context.WithTimeout(context.Background(), profileActionBudget)
	defer cancel()
	var req profileSaveRequest
	rawInput, e := io.ReadAll(io.LimitReader(input, (16<<10)+1))
	if e != nil || len(rawInput) > 16<<10 || json.Unmarshal(rawInput, &req) != nil {
		return errors.New("PROFILE_SAVE_NOT_SENT: неверный запрос сохранения профиля (лимит 16 КиБ)")
	}
	if req.OperationVersion != profileSaveVersion || req.ExpectedRevision == nil {
		return errors.New("PROFILE_SAVE_NOT_SENT: неподдерживаемая версия операции сохранения профиля")
	}
	if req.OperationID != "" && !engine.ValidID(req.OperationID) {
		return errors.New("PROFILE_SAVE_NOT_SENT: неверный ID операции")
	}
	if e := requireProfileSave(ctx, dir); e != nil {
		return fmt.Errorf("PROFILE_SAVE_NOT_SENT: %w", e)
	}
	if req.OperationID == "" {
		req.OperationID = rand.Text()
	}
	raw, _ := json.Marshal(req)
	var result any
	if e := requestContext(ctx, dir, "POST", "/profile-save", bytes.NewReader(raw), &result, true); e != nil {
		var notSent profileNotSent
		if errors.As(e, &notSent) {
			return e
		}
		var unknown uncertainProfileResult
		if !errors.As(e, &unknown) {
			return fmt.Errorf("PROFILE_SAVE_REJECTED: %w", e)
		}
		if recovered, e := lookupProfileResult(dir, req.OperationID); e == nil {
			return outputCommittedProfile(recovered)
		}
		return fmt.Errorf("%w (ID %s)", unknown, req.OperationID)
	}
	return outputCommittedProfile(result)
}

// Mutation success is reserved for an atomic commit, never a successful lookup.
func outputCommittedProfile(result any) error {
	if m, ok := result.(map[string]any); ok {
		switch m["operationState"] {
		case "committed":
			return output(result)
		case "failed", "cancelled":
			return errors.New("PROFILE_SAVE_REJECTED: операция завершена без сохранения")
		}
	}
	return uncertainProfileResult{}
}
func (s *Service) saveProfile(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), profileServerBudget)
	defer cancel()
	var req profileSaveRequest
	if readJSON(r, &req) != nil || req.OperationVersion != profileSaveVersion || req.ExpectedRevision == nil {
		fail(w, errors.New("неподдерживаемая версия операции сохранения профиля"))
		return
	}
	secrets := s.profileSecrets()
	if req.OperationID == "" {
		req.OperationID = rand.Text()
	}
	if e := s.store.SaveProfileContext(ctx, req.OperationID, *req.ExpectedRevision, req.Profile, req.Credentials, secrets.WriteSecret, secrets.DeleteSecret); e != nil {
		fail(w, e)
		return
	}
	s.profileResult(w, r, req.OperationID)
}

func (s *Service) profileResult(w http.ResponseWriter, _ *http.Request, id string) {
	if !engine.ValidID(id) {
		fail(w, errors.New("неверный ID операции"))
		return
	}
	r, c, revision := s.store.ProfileResult(id)
	writeJSON(w, map[string]any{"operationVersion": profileSaveVersion, "operationID": id, "operationState": r.State, "operationRevision": r.Revision, "errorCode": r.ErrorCode, "config": c, "configRevision": revision})
}
func lookupProfileResult(dir, id string) (any, error) {
	if !engine.ValidID(id) {
		return nil, errors.New("неверный ID операции")
	}
	ctx, cancel := context.WithTimeout(context.Background(), profileRecoveryBudget)
	defer cancel()
	var result any
	e := requestContext(ctx, dir, "GET", "/profile-save-result/"+id, nil, &result, false)
	return result, e
}
func profileResultCommand(dir, id string) error {
	result, e := lookupProfileResult(dir, id)
	if e != nil {
		return uncertainProfileResult{}
	}
	return output(result)
}

type secretRequest struct {
	Operation   string             `json:"operation"`
	ID          string             `json:"id"`
	Credentials engine.Credentials `json:"credentials"`
	OperationID string             `json:"operationID,omitempty"`
}

func secretCommand(dir string, args []string, input io.Reader) error {
	ctx, cancel := context.WithTimeout(context.Background(), profileActionBudget)
	defer cancel()
	if len(args) != 2 || !engine.ValidID(args[1]) {
		return errors.New("secret set|get|delete <profile-id>")
	}
	req := secretRequest{Operation: args[0], ID: args[1]}
	if req.Operation == "set" && json.NewDecoder(io.LimitReader(input, 8192)).Decode(&req.Credentials) != nil {
		return errors.New("нужен JSON секрета в stdin")
	}
	if req.Operation != "set" && req.Operation != "get" && req.Operation != "delete" {
		return errors.New("неверная secret-команда")
	}
	if e := requireProfileSave(ctx, dir); e != nil {
		return e
	}
	req.OperationID = rand.Text()
	raw, _ := json.Marshal(req)
	var result any
	if e := requestContext(ctx, dir, "POST", "/secret", bytes.NewReader(raw), &result, req.Operation != "get"); e != nil {
		var unknown uncertainProfileResult
		if !errors.As(e, &unknown) {
			return e
		}
		recovered, re := lookupProfileResult(dir, req.OperationID)
		if re == nil {
			if m, ok := recovered.(map[string]any); ok && m["operationState"] == "committed" {
				return nil
			}
		}
		return fmt.Errorf("%w (ID %s)", unknown, req.OperationID)
	}
	if req.Operation == "get" {
		return output(result)
	}
	return nil
}
func (s *Service) secret(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), profileServerBudget)
	defer cancel()
	var req secretRequest
	if readJSON(r, &req) != nil || !engine.ValidID(req.ID) {
		fail(w, errors.New("неверный запрос секрета"))
		return
	}
	secrets := s.profileSecrets()
	if req.Operation == "get" {
		c, e := s.store.ProfileCredentialsContext(ctx, req.ID, secrets.ReadSecret)
		if e != nil {
			fail(w, e)
			return
		}
		writeJSON(w, c)
		return
	}
	config, revision := s.store.ConfigSnapshot()
	for _, profile := range config.Profiles {
		if profile.ID != req.ID {
			continue
		}
		if req.Operation == "set" {
			if req.Credentials.Endpoint == "" || req.Credentials.Endpoint != profile.Endpoint {
				fail(w, errors.New("адрес профиля изменился или не указан; секрет не сохранён"))
				return
			}
		} else if req.Operation == "delete" {
			req.Credentials = engine.Credentials{}
		} else {
			fail(w, errors.New("неверная secret-команда"))
			return
		}
		if req.OperationID == "" {
			req.OperationID = rand.Text()
		}
		if e := s.store.SaveProfileContext(ctx, req.OperationID, revision, profile, &req.Credentials, secrets.WriteSecret, secrets.DeleteSecret); e != nil {
			fail(w, e)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
		return
	}
	if req.Operation == "delete" {
		if e := s.store.DeleteOrphanSecretContext(ctx, req.OperationID, req.ID, secrets.DeleteSecret); e != nil {
			fail(w, e)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
		return
	}
	fail(w, errors.New("профиль не найден"))
}
