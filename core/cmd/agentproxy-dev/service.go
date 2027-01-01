package main

import (
	"agentproxy.dev/core/internal/addon"
	"agentproxy.dev/core/internal/engine"
	"agentproxy.dev/core/internal/memory"
	"agentproxy.dev/core/internal/platform"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type Lease struct {
	Localhost      bool   `json:"localhost,omitempty"`
	UnixSockets    bool   `json:"unixSockets,omitempty"`
	ID             string `json:"id"`
	Agent          string `json:"agent"`
	Profile        string `json:"profile"`
	Mode           string `json:"mode"`
	Started        string `json:"started"`
	URL            string `json:"url,omitempty"`
	Port           int    `json:"port,omitempty"`
	TelemetryToken string `json:"telemetryToken,omitempty"`
	Failures       int    `json:"failures"`
	broker         *engine.Broker
	heartbeat      time.Time
	addons         *addon.Launch
	memory         *memory.Session
}

// launchReply adds the add-ons without their keys. /status never includes them.
type launchReply struct {
	*Lease
	Addons *addon.Launch `json:"addons,omitempty"`
}
type Service struct {
	mu          sync.Mutex
	store       *engine.Store
	leases      map[string]*Lease
	stop        chan struct{}
	secretStore profileSecretStore
	addonsOnce  sync.Once
	addonStore  *addon.Manager
	memoryOnce  sync.Once
	memoryStore *memory.Manager
}

// addons opens the registry on first use; a service without add-ons creates nothing.
func (s *Service) addons() *addon.Manager {
	s.addonsOnce.Do(func() { s.addonStore = addon.OpenManager(s.store.Directory(), s.profileSecrets()) })
	return s.addonStore
}

// closeLease expects s.mu to be held.
func (s *Service) closeLease(id string) {
	if l := s.leases[id]; l != nil {
		l.broker.Close()
		if l.addons != nil {
			s.addons().Release(l.addons)
		}
		if l.memory != nil {
			go l.memory.Finish()
		}
		delete(s.leases, id)
	}
}

const addonVersion = 1

func serve(dir string) error {
	if e := platform.CheckPrivateDir(dir); e != nil {
		return e
	}
	lock, e := platform.Lock(platform.LockPath(dir))
	if e != nil {
		return e
	}
	defer lock.Close()
	store, e := engine.OpenStore(dir)
	if e != nil {
		return e
	}
	s := &Service{store: store, leases: map[string]*Lease{}, stop: make(chan struct{}, 1)}
	l, e := platform.ListenIPC(dir)
	if e != nil {
		return e
	}
	defer platform.CleanupIPC(dir)
	s.memory() // sessions may wait for the separate agent since the last start
	server := &http.Server{Handler: http.HandlerFunc(s.handle), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}
	done := make(chan os.Signal, 1)
	signal.Notify(done, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(done)
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				s.expire()
			case <-s.stop:
				server.Close()
				return
			case <-done:
				server.Close()
				return
			}
		}
	}()
	e = server.Serve(l)
	s.mu.Lock()
	for _, lease := range s.leases {
		lease.broker.Close()
	}
	s.mu.Unlock()
	s.memory().Close()
	if e == http.ErrServerClosed {
		return nil
	}
	return e
}
func (s *Service) expire() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, l := range s.leases {
		if time.Since(l.heartbeat) > 30*time.Second {
			s.closeLease(id)
		}
	}
}
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}
func readJSON(r *http.Request, v any) error {
	defer r.Body.Close()
	return json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(v)
}
func fail(w http.ResponseWriter, e error) { http.Error(w, e.Error(), 400) }
func (s *Service) handle(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == "GET" && r.URL.Path == "/status":
		leases := []Lease{}
		s.mu.Lock()
		for _, l := range s.leases {
			copy := *l
			copy.URL = ""
			copy.Port = 0
			copy.TelemetryToken = ""
			copy.Failures = l.broker.Failures()
			leases = append(leases, copy)
		}
		s.mu.Unlock()
		slices.SortFunc(leases, func(a, b Lease) int {
			return cmp.Or(strings.Compare(a.Started, b.Started), strings.Compare(a.ID, b.ID))
		})
		config, revision := s.store.ConfigSnapshot()
		writeJSON(w, map[string]any{"protocolVersion": 2, "engineUpdateVersion": 1, "addonVersion": addonVersion, "memoryVersion": memoryVersion, "memoryTeamVersion": memoryTeamVersion, "memoryEnabled": s.memory().Wanted(), "profileSaveVersion": profileSaveVersion, "configRevision": revision, "coreVersion": version, "running": true, "config": config, "bypass": s.store.Bypass(), "sessions": leases, "usage": s.store.Usage(), "strictAvailable": false, "protection": platform.ProtectionDescription()})
	case r.Method == "POST" && r.URL.Path == "/profile-save":
		s.saveProfile(w, r)
	case r.Method == "POST" && r.URL.Path == "/secret":
		s.secret(w, r)
	case r.Method == "POST" && r.URL.Path == "/connection-engine/update":
		var req struct {
			Action  string `json:"action"`
			Version string `json:"version"`
		}
		if readJSON(r, &req) != nil {
			fail(w, errors.New("неверный запрос обновления ядра"))
			return
		}
		writeJSON(w, platform.StartConnectionEngineUpdate(s.store.Directory(), req.Action, req.Version))
	case r.Method == "GET" && r.URL.Path == "/connection-engine":
		writeJSON(w, platform.ConnectionEngineState(s.store.Directory()))
	case r.Method == "POST" && r.URL.Path == "/connection-engine":
		var req struct {
			Source string `json:"source"`
		}
		if readJSON(r, &req) != nil {
			fail(w, errors.New("неверный запрос добавления ядра sing-box"))
			return
		}
		status, err := platform.AddConnectionEngine(s.store.Directory(), req.Source)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, status)
	case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/profile-save-result/"):
		s.profileResult(w, r, strings.TrimPrefix(r.URL.Path, "/profile-save-result/"))
	case r.Method == "GET" && r.URL.Path == "/bypass":
		writeJSON(w, s.store.Bypass())
	case r.Method == "POST" && r.URL.Path == "/bypass":
		s.saveBypass(w, r)
	case r.Method == "POST" && r.URL.Path == "/config":
		var c engine.Config
		if e := readJSON(r, &c); e != nil {
			fail(w, errors.New("неверный JSON настроек"))
			return
		}
		if e := s.store.SetConfig(c); e != nil {
			fail(w, e)
			return
		}
		writeJSON(w, c)
	case r.URL.Path == "/addons":
		s.handleAddons(w, r)
	case r.URL.Path == "/memory":
		s.handleMemory(w, r)
	case r.Method == "POST" && r.URL.Path == "/lease":
		var req struct {
			Agent string `json:"agent"`
			// Project is sent only by launches that can connect add-ons.
			Project string `json:"project"`
			// Memory is sent only while memory is on.
			Memory *memory.Project `json:"memory"`
		}
		if readJSON(r, &req) != nil {
			fail(w, errors.New("неверный запрос"))
			return
		}
		a, p, cred, e := s.store.AgentCredentialsContext(r.Context(), req.Agent, s.profileSecrets().ReadSecret)
		if e != nil {
			fail(w, e)
			return
		}
		if a.Mode == "strict" {
			fail(w, platform.StrictAvailable())
			return
		}
		engineFile := ""
		if engine.IsConnectionEndpoint(p.Endpoint) {
			engineFile, e = platform.ManagedConnectionEngine(s.store.Directory())
			if e != nil {
				fail(w, engine.ErrConnectionEngine)
				return
			}
		}
		bypass := s.store.Bypass()
		b, e := engine.NewBrokerForLaunch(p.Endpoint, cred, engineFile, bypass)
		if e != nil {
			if errors.Is(e, engine.ErrConnectionEngine) {
				fail(w, engine.ErrConnectionEngine)
			} else {
				fail(w, errors.New("не удалось открыть локальный маршрут; проверьте параметры подключения и ядро sing-box"))
			}
			return
		}
		if a.ID == "claude" {
			b.SetMetricsHandler(func(raw []byte) error { _, e := s.store.ImportEvent("claude", raw); return e })
		}
		sum := sha256.Sum256([]byte(b.TelemetryToken()))
		id := fmt.Sprintf("%x", sum)
		l := &Lease{Localhost: bypass.Localhost, UnixSockets: bypass.UnixSockets, ID: id, Agent: a.ID, Profile: p.Name, Mode: a.Mode, Started: time.Now().UTC().Format(time.RFC3339), URL: b.URL(), Port: b.Port(), TelemetryToken: b.TelemetryToken(), broker: b, heartbeat: time.Now()}
		s.mu.Lock()
		if len(s.leases) >= 32 {
			s.mu.Unlock()
			b.Close()
			fail(w, errors.New("слишком много запусков"))
			return
		}
		s.leases[id] = l
		s.mu.Unlock()
		if req.Project == "" {
			writeJSON(w, l)
			return
		}
		// Reading keys may wait for the system storage, so it happens outside the lock.
		builtins, session := s.memoryAddon(a.ID, req.Memory)
		launch := s.addons().Launch(a.ID, req.Project, builtins...)
		if launch != nil {
			b.SetAddonHandler(launch.Handler)
			s.mu.Lock()
			if s.leases[id] == l {
				l.addons, l.memory = launch, session
			} else {
				defer s.addons().Release(launch)
			}
			s.mu.Unlock()
		}
		writeJSON(w, launchReply{l, launch.Public()})
	case r.Method == "POST" && r.URL.Path == "/heartbeat":
		var req struct {
			ID string `json:"id"`
		}
		readJSON(r, &req)
		s.mu.Lock()
		l := s.leases[req.ID]
		if l != nil {
			l.heartbeat = time.Now()
		}
		s.mu.Unlock()
		if l == nil {
			fail(w, errors.New("маршрут остановлен"))
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	case r.Method == "DELETE" && r.URL.Path == "/lease":
		var req struct {
			ID string `json:"id"`
		}
		readJSON(r, &req)
		s.mu.Lock()
		s.closeLease(req.ID)
		s.mu.Unlock()
		writeJSON(w, map[string]bool{"ok": true})
	case r.Method == "POST" && r.URL.Path == "/usage":
		var req struct {
			Agent string          `json:"agent"`
			Event json.RawMessage `json:"event"`
		}
		if readJSON(r, &req) != nil {
			fail(w, errors.New("неверное usage-событие"))
			return
		}
		ok, e := s.store.ImportEvent(req.Agent, req.Event)
		if e != nil {
			fail(w, e)
			return
		}
		writeJSON(w, map[string]bool{"accepted": ok})
	case r.Method == "POST" && r.URL.Path == "/stop":
		writeJSON(w, map[string]bool{"ok": true})
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		select {
		case s.stop <- struct{}{}:
		default:
		}
	default:
		http.NotFound(w, r)
	}
}
func client(dir string) *http.Client {
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return platform.DialIPC(ctx, dir)
	}}}
}
func request(dir, method, path string, body io.Reader, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return requestContext(ctx, dir, method, path, body, out, false)
}

var errNoCore = errors.New("ядро недоступно; выполните start или откройте приложение")

type profileNotSent struct{}

func (profileNotSent) Error() string {
	return "PROFILE_SAVE_NOT_SENT: запрос не отправлен; ядро недоступно"
}

type uncertainProfileResult struct{}

func (uncertainProfileResult) Error() string {
	return "PROFILE_RESULT_UNKNOWN: результат операции неизвестен; проверьте статус перед повтором"
}
func requestContext(ctx context.Context, dir, method, path string, body io.Reader, out any, mutation bool) error {
	if e := platform.CheckPrivateDir(dir); e != nil {
		if mutation {
			return profileNotSent{}
		}
		return e
	}
	var connected atomic.Bool
	if mutation {
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }})
	}
	req, e := http.NewRequestWithContext(ctx, method, "http://localhost"+path, body)
	if e != nil {
		if mutation {
			return profileNotSent{}
		}
		return e
	}
	req.Header.Set("Content-Type", "application/json")
	c := client(dir)
	c.Timeout = 0
	resp, e := c.Do(req)
	if e != nil {
		if mutation {
			// Once connected, any partial transmission is conservatively uncertain.
			if !connected.Load() {
				return profileNotSent{}
			}
			return uncertainProfileResult{}
		}
		return errNoCore
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("%s", b)
	}
	if out == nil {
		io.Copy(io.Discard, resp.Body)
		return nil
	}
	if e = json.NewDecoder(resp.Body).Decode(out); e != nil && mutation {
		return uncertainProfileResult{}
	}
	return e
}
