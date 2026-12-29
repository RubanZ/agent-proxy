package main

import (
	"agentproxy.dev/core/internal/engine"
	"agentproxy.dev/core/internal/platform"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestProfileSaveRejectsUnsupportedVersionWithoutChangingConfig(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0700)
	store, err := engine.OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{store: store}
	w := httptest.NewRecorder()
	s.handle(w, httptest.NewRequest("POST", "/profile-save", strings.NewReader(`{"operationVersion":99,"expectedRevision":0,"profile":{"id":"test","name":"Synthetic","endpoint":"https://proxy.invalid:443"}}`)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("unsupported profile operation: got HTTP %d, want 400", w.Code)
	}
	if len(store.Config().Profiles) != 0 {
		t.Fatal("unsupported operation changed config")
	}
}

type syntheticProfileSecrets struct {
	items map[string]engine.Credentials
	fail  bool
}

func (f *syntheticProfileSecrets) ReadSecret(id string) (engine.Credentials, error) {
	return f.items[id], nil
}
func (f *syntheticProfileSecrets) WriteSecret(id string, c engine.Credentials) error {
	f.items[id] = c
	if f.fail {
		return errors.New("synthetic storage write failure")
	}
	return nil
}
func (f *syntheticProfileSecrets) DeleteSecret(id string) error { delete(f.items, id); return nil }

func TestProfileSaveAPIAndSecretCommandsUseCommittedReference(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0700)
	store, err := engine.OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	secrets := &syntheticProfileSecrets{items: map[string]engine.Credentials{}, fail: true}
	s := &Service{store: store, secretStore: secrets}
	post := func(path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		s.handle(w, httptest.NewRequest("POST", path, strings.NewReader(body)))
		return w
	}
	body := `{"operationVersion":2,"expectedRevision":0,"profile":{"id":"test","name":"Synthetic","endpoint":"socks5://proxy.invalid:1080"},"credentials":{"username":"fixture-user","password":"fixture-only"}}`
	w := post("/profile-save", body)
	if w.Code != 400 {
		t.Fatalf("failed secret write: HTTP %d", w.Code)
	}
	if len(store.Config().Profiles) != 0 || len(secrets.items) != 0 {
		t.Fatal("failed save left config or staged credentials")
	}
	secrets.fail = false
	w = post("/profile-save", body)
	if w.Code != 200 {
		t.Fatalf("retry: HTTP %d", w.Code)
	}
	var result struct {
		OperationVersion int
		ConfigRevision   uint64
	}
	if err = json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.OperationVersion != 2 || result.ConfigRevision != 1 {
		t.Fatal("save acknowledgement lacks committed operation/revision")
	}
	w = post("/secret", `{"operation":"get","id":"test"}`)
	var loaded engine.Credentials
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &loaded) != nil || loaded.Username != "fixture-user" || loaded.Password != "fixture-only" {
		t.Fatal("reopened profile did not select committed credentials")
	}
	if w = post("/profile-save", body); w.Code != 400 {
		t.Fatal("stale UI revision accepted")
	}
	if w = post("/secret", `{"operation":"set","id":"test","credentials":{"username":"fixture-other","endpoint":"https://wrong.invalid:443"}}`); w.Code != 400 {
		t.Fatal("legacy secret command moved credentials to wrong endpoint")
	}
	w = post("/secret", `{"operation":"delete","id":"test"}`)
	if w.Code != 200 {
		t.Fatal("explicit credential removal failed")
	}
	w = post("/secret", `{"operation":"get","id":"test"}`)
	if json.Unmarshal(w.Body.Bytes(), &loaded) != nil || loaded.Username != "" || loaded.Password != "" {
		t.Fatal("explicit credential removal retained authorization")
	}
	state, err := os.ReadFile(dir + "/state.json")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(state), "fixture-user") || strings.Contains(string(state), "fixture-only") {
		t.Fatal("state file contains credentials")
	}
}

func TestProfileSaveCommandRefusesOldCoreBeforeMutation(t *testing.T) {
	// Keep Unix socket paths below sockaddr_un's platform limit.
	root, err := os.MkdirTemp("", "ap-p-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	dir := filepath.Join(root, "data")
	if err = platform.CheckPrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	listener, err := platform.ListenIPC(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer platform.CleanupIPC(dir)
	var posts atomic.Int32
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			posts.Add(1)
		}
		writeJSON(w, map[string]any{"protocolVersion": 2, "configRevision": 0})
	})}
	go server.Serve(listener)
	defer server.Close()
	err = saveProfileCommand(dir, strings.NewReader(`{"operationVersion":2,"expectedRevision":0,"profile":{"id":"test","name":"Synthetic","endpoint":"https://proxy.invalid:443"}}`))
	if err == nil || !strings.Contains(err.Error(), "старое ядро") || posts.Load() != 0 {
		t.Fatal("old core was not rejected before mutation")
	}
}
