package main

import (
	"agentproxy.dev/core/internal/engine"
	"agentproxy.dev/core/internal/platform"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

var version = "0.2.0-dev"
var displayName = "AgentProxy Dev"

func main() {
	if e := mainCommand(os.Args[1:]); e != nil {
		if exit, ok := e.(*addonExit); ok {
			os.Exit(max(exit.code, 1))
		}
		fmt.Fprintln(os.Stderr, displayName+":", e)
		code := 1
		if e, ok := e.(*commandExit); ok && e.code > 0 {
			code = e.code
		}
		os.Exit(code)
	}
}

type commandExit struct{ code int }

func (e *commandExit) Error() string {
	return fmt.Sprintf("CLI завершился с кодом %d; маршрут закрыт", e.code)
}
func dataDir() string {
	if p := os.Getenv("AGENTPROXY_DEV_HOME"); p != "" {
		return p
	}
	h, _ := os.UserHomeDir()
	if runtime.GOOS == "darwin" {
		return filepath.Join(h, "Library", "Application Support", "AgentProxy-Dev")
	}
	d, e := os.UserConfigDir()
	if e != nil {
		return filepath.Join(h, ".config", "AgentProxy-Dev")
	}
	return filepath.Join(d, "AgentProxy-Dev")
}
func output(v any) error { return json.NewEncoder(os.Stdout).Encode(v) }
func mainCommand(args []string) error {
	if runtime.GOOS == "darwin" && filepath.Base(os.Args[0]) == "ssh" {
		return managedSSH(args)
	}
	dir := dataDir()
	if len(args) >= 2 && args[0] == "--data-dir" {
		dir = args[1]
		args = args[2:]
	}
	if len(args) == 0 {
		args = []string{"help"}
	}
	switch args[0] {
	case "version", "--version":
		return output(map[string]string{"version": version, "os": runtime.GOOS, "arch": runtime.GOARCH})
	case "diagnostic-lease":
		if os.Getenv("AGENTPROXY_DEV_SMOKE") != "1" || !strings.Contains(dir, "smoke") {
			return errors.New("доступно только в изолированном smoke-стенде")
		}
		if len(args) < 2 {
			return errors.New("неверный запрос smoke")
		}
		if args[1] == "create" && len(args) == 3 {
			raw, _ := json.Marshal(map[string]string{"agent": args[2]})
			var out any
			if e := request(dir, "POST", "/lease", bytes.NewReader(raw), &out); e != nil {
				return e
			}
			return output(out)
		}
		if args[1] == "delete" {
			return request(dir, "DELETE", "/lease", os.Stdin, nil)
		}
		return errors.New("неверный запрос smoke")
	case "help", "--help":
		command := "agentproxy"
		if displayName == "AgentProxy Dev" {
			command = "agentproxy-dev"
		}
		fmt.Printf(`%s — изолированный CLI

Запуск через назначенный прокси
  %[2]s codex
  %[2]s claude
  %[2]s agy
  %[2]s run <codex|claude|agy> [--usage-stream] -- <аргументы CLI>

Управление
  start | stop | status | doctor | discover
  discover-agents [--path-only]   установленные CLI, JSON путей из stdin (необязательно)
  config                    JSON настроек (без секретов)
  config set                прочитать JSON настроек из stdin
  bypass | bypass set       исключения прокси, JSON {localhost,privateNetworks,unixSockets,rules}
  profile-save              JSON {operationVersion:2,operationID?,expectedRevision,profile,credentials?} из stdin
  profile-save-result <id>   проверить результат и состояние без повторной записи
  secret set <profile-id>   JSON {username,password,endpoint} из stdin → защищённое хранилище ОС
  secret delete <profile-id>
  check <agent>             TCP/TLS доступность выбранного прокси, без API-запроса
  usage import <codex|claude|agy>   JSONL из stdin (только счётчики)
  addon                     дополнения: MCP, хуки и навыки из Git (addon help)
  memory                    общие заметки Claude Code и Codex (memory help)
  diagnose-guard [--localhost] [--unix-sockets]   проверить Sandbox и выбранные исключения
Глобально: --data-dir /absolute/path или AGENTPROXY_DEV_HOME.
Режимы: guarded (Sandbox только macOS, иначе запрет), api (proxy env без изоляции потомков), strict (заблокирован до подтверждённой системной защиты).
`, displayName, command)
		return nil
	case "serve":
		return serve(dir)
	case "start":
		return start(dir)
	case "stop":
		return request(dir, "POST", "/stop", nil, nil)
	case "status":
		var v any
		if e := request(dir, "GET", "/status", nil, &v); e != nil {
			return e
		}
		return output(v)
	case "doctor":
		e := platform.GuardAvailable()
		message := "доступен"
		if e != nil {
			message = e.Error()
		}
		return output(map[string]any{"sandbox": message, "strictAvailable": false, "strictReason": platform.StrictAvailable().Error(), "dataDir": dir, "systemSettingsChanged": false})
	case "discover":
		self, _ := os.Executable()
		found := map[string]string{}
		for _, a := range []string{"codex", "claude", "agy"} {
			p, e := platform.ResolveCLI(a, "", platform.DiscoveryPath(os.Getenv("PATH")), self)
			if e != nil {
				found[a] = "не найден; задайте исходный CLI"
			} else {
				found[a] = p
			}
		}
		return output(found)
	case "discover-agents":
		pinned := map[string]string{}
		if e := json.NewDecoder(io.LimitReader(os.Stdin, 1<<20)).Decode(&pinned); e != nil && e != io.EOF {
			return e
		}
		self, _ := os.Executable()
		pathEnv := platform.DiscoveryPath(os.Getenv("PATH"))
		// A bounded PATH-only scan is also useful for diagnostics and isolated UI tests.
		if len(args) == 2 && args[1] == "--path-only" {
			pathEnv = os.Getenv("PATH")
		}
		return output(platform.DiscoverAgents(pathEnv, self, pinned))
	case "bypass":
		return bypassCommand(dir, args[1:])
	case "config":
		if len(args) > 1 && args[1] == "set" {
			raw, e := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
			if e != nil {
				return e
			}
			var c engine.Config
			if e = json.Unmarshal(raw, &c); e != nil {
				return errors.New("неверный JSON")
			}
			return request(dir, "POST", "/config", bytes.NewReader(raw), nil)
		}
		var v struct {
			Config engine.Config `json:"config"`
		}
		if e := request(dir, "GET", "/status", nil, &v); e != nil {
			return e
		}
		return output(v.Config)
	case "proxy-parse":
		raw, e := io.ReadAll(io.LimitReader(os.Stdin, 4097))
		if e != nil {
			return errors.New("не удалось прочитать адрес")
		}
		p, e := engine.ParseProxy(string(raw))
		if e != nil {
			return e
		}
		return output(p)
	case "proxy-validate":
		var req struct {
			Endpoint    string             `json:"endpoint"`
			Credentials engine.Credentials `json:"credentials"`
		}
		data, e := io.ReadAll(io.LimitReader(os.Stdin, 16385))
		if e != nil || len(data) > 16384 || json.Unmarshal(data, &req) != nil {
			return errors.New("неверный запрос проверки подключения")
		}
		p, e := engine.ParseProxy(req.Endpoint)
		if e != nil || p.Endpoint != req.Endpoint {
			return errors.New("нужен адрес без реквизитов и параметров")
		}
		if e = engine.ValidateProfileCredentials(req.Endpoint, req.Credentials); e != nil {
			return e
		}
		return output(map[string]bool{"valid": true})
	case "engine":
		if len(args) == 2 && (args[1] == "updates" || args[1] == "refresh" || args[1] == "install") {
			var capability struct {
				Version int `json:"engineUpdateVersion"`
			}
			if e := request(dir, "GET", "/status", nil, &capability); e != nil {
				return e
			}
			if capability.Version != 1 {
				return errors.New("обновления ядра требуют новой службы AgentProxy. Завершите свои сессии и перезапустите AgentProxy вручную")
			}
			req := map[string]string{"action": "check"}
			if args[1] == "refresh" {
				req["action"] = "refresh"
			}
			if args[1] == "install" {
				var input struct {
					Version string `json:"version"`
				}
				if json.NewDecoder(io.LimitReader(os.Stdin, 4096)).Decode(&input) != nil {
					return errors.New("нужна целевая версия ядра")
				}
				req["action"] = "install"
				req["version"] = input.Version
			}
			raw, _ := json.Marshal(req)
			var status platform.ConnectionEngineStatus
			if e := request(dir, "POST", "/connection-engine/update", bytes.NewReader(raw), &status); e != nil {
				return e
			}
			return output(status)
		}

		if len(args) == 2 && args[1] == "status" {
			var status platform.ConnectionEngineStatus
			if e := request(dir, "GET", "/connection-engine", nil, &status); e != nil {
				return e
			}
			return output(status)
		}
		if len(args) == 2 && args[1] == "add" {
			data, e := io.ReadAll(io.LimitReader(os.Stdin, 16385))
			if e != nil || len(data) > 16384 {
				return errors.New("неверный запрос добавления ядра sing-box")
			}
			var status platform.ConnectionEngineStatus
			if e = request(dir, "POST", "/connection-engine", bytes.NewReader(data), &status); e != nil {
				return e
			}
			return output(status)
		}
		return errors.New("engine status | updates | refresh | install (JSON version) | add (JSON source)")
	case "profile-save":
		return saveProfileCommand(dir, os.Stdin)
	case "profile-save-result":
		if len(args) != 2 {
			return errors.New("profile-save-result <operation-id>")
		}
		return profileResultCommand(dir, args[1])
	case "secret":
		return secretCommand(dir, args[1:], os.Stdin)
	case "check":
		if len(args) != 2 {
			return errors.New("check <agent>")
		}
		var v struct {
			Config engine.Config `json:"config"`
		}
		if e := request(dir, "GET", "/status", nil, &v); e != nil {
			return e
		}
		for _, a := range v.Config.Agents {
			if a.ID == args[1] {
				for _, p := range v.Config.Profiles {
					if p.ID == a.ProfileID && engine.IsConnectionEndpoint(p.Endpoint) {
						var cred engine.Credentials
						req, _ := json.Marshal(secretRequest{Operation: "get", ID: p.ID})
						if e := request(dir, "POST", "/secret", bytes.NewReader(req), &cred); e != nil {
							return e
						}
						path, e := platform.ManagedConnectionEngine(dir)
						if e != nil {
							return engine.ErrConnectionEngine
						}
						scope, e := engine.CheckConnectionProfileWithEngineFile(p.Endpoint, cred, path)
						if e != nil {
							return e
						}
						return output(map[string]any{"reachable": true, "scope": scope, "agent": args[1]})
					}
				}
			}
		}
		return check(v.Config, args[1])
	case "codex", "claude", "agy":
		return run(dir, args[0], args[1:])
	case "run":
		if len(args) < 2 {
			return errors.New("run <agent> -- <arguments>")
		}
		return run(dir, args[1], args[2:])
	case "usage":
		if len(args) != 3 || args[1] != "import" {
			return errors.New("usage import <agent>")
		}
		return importUsage(dir, args[2], os.Stdin)
	case "addon":
		return addonCommand(dir, args[1:], os.Stdin, os.Stdout)
	case "memory":
		return memoryCommand(dir, args[1:], os.Stdin, os.Stdout)
	case "_addon":
		return addonProcess(args[1:])
	case "diagnose-guard":
		var local, sockets bool
		for _, flag := range args[1:] {
			switch flag {
			case "--localhost":
				local = true
			case "--unix-sockets":
				sockets = true
			default:
				return errors.New("используйте diagnose-guard [--localhost] [--unix-sockets]")
			}
		}
		result, e := diagnoseGuard(local, sockets)
		if e != nil {
			return e
		}
		return output(result)
	case "_ssh-connect":
		return sshConnect()
	case "_guard-probe":
		return guardProbe(args[1:])
	case "_child-probe":
		if len(args) != 4 {
			return errors.New("probe")
		}
		result, err := probeAccess(args[1], args[2], args[3])
		if err != nil {
			return err
		}
		return output(result)
	default:
		return errors.New("неизвестная команда; используйте help")
	}
}
func start(dir string) error {
	if request(dir, "GET", "/status", nil, nil) == nil {
		return nil
	}
	self, e := os.Executable()
	if e != nil {
		return e
	}
	if e = platform.CheckPrivateDir(dir); e != nil {
		return e
	}
	c := exec.Command(self, "--data-dir", dir, "serve")
	c.Stdin = nil
	c.Stdout = nil
	c.Stderr = nil
	platform.ConfigureDaemon(c)
	if e = c.Start(); e != nil {
		return e
	}
	go c.Wait()
	for i := 0; i < 50; i++ {
		if request(dir, "GET", "/status", nil, nil) == nil {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return errors.New("ядро не запустилось; выполните serve для диагностики")
}
func run(dir, agent string, args []string) error {
	stream, plain := false, false
	for len(args) > 0 && (args[0] == "--usage-stream" || args[0] == "--no-addons") {
		stream, plain = stream || args[0] == "--usage-stream", plain || args[0] == "--no-addons"
		args = args[1:]
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if e := start(dir); e != nil {
		return e
	}
	var v struct {
		Config          engine.Config `json:"config"`
		Bypass          engine.Bypass `json:"bypass"`
		ProtocolVersion int           `json:"protocolVersion"`
		AddonVersion    int           `json:"addonVersion"`
		MemoryVersion   int           `json:"memoryVersion"`
		MemoryEnabled   bool          `json:"memoryEnabled"`
	}
	if e := request(dir, "GET", "/status", nil, &v); e != nil {
		return e
	}
	if v.ProtocolVersion < 2 {
		return errors.New("работает старое ядро; завершите свои сессии и перезапустите ядро вручную")
	}
	var a engine.Agent
	for _, candidate := range v.Config.Agents {
		if candidate.ID == agent {
			a = candidate
		}
	}
	if a.ID == "" {
		return errors.New("неизвестный агент")
	}
	if a.Mode == "strict" {
		return platform.StrictAvailable()
	}
	if a.Mode == "guarded" {
		if _, e := diagnoseGuard(v.Bypass.Localhost, v.Bypass.UnixSockets); e != nil {
			return e
		}
	}
	self, _ := os.Executable()
	path, e := platform.ResolveCLI(agent, a.Executable, platform.DiscoveryPath(os.Getenv("PATH")), self)
	if e != nil {
		return e
	}
	args = platform.PrepareAgentArgs(agent, a.Mode, path, args)
	var l Lease
	leased := launchReply{Lease: &l}
	req := map[string]any{"agent": agent}
	if v.AddonVersion == addonVersion && !plain {
		folder := addonProject(agent, args)
		req["project"] = folder
		if v.MemoryVersion == memoryVersion && v.MemoryEnabled && agent != "agy" {
			if p := memoryProject(folder); p != nil {
				p.Custom = customProvider(args, p.Folder, p.Root)
				req["memory"] = p
			}
		}
	}
	raw, _ := json.Marshal(req)
	if e = request(dir, "POST", "/lease", bytes.NewReader(raw), &leased); e != nil {
		return e
	}
	id, _ := json.Marshal(map[string]string{"id": l.ID})
	defer request(dir, "DELETE", "/lease", bytes.NewReader(id), nil)
	if l.Mode != a.Mode || l.Localhost != v.Bypass.Localhost || l.UnixSockets != v.Bypass.UnixSockets {
		return errors.New("правила запуска изменились, повторите запуск")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if request(dir, "POST", "/heartbeat", bytes.NewReader(id), nil) != nil {
					return
				}
			}
		}
	}()
	args, addonEnv := connectAddons(dir, self, path, l.Port, leased.Addons, args)
	c := exec.Command(path, args...)
	if a.Mode == "guarded" {
		c, e = platform.LaunchGuardCommand(l.Port, l.Localhost, l.UnixSockets, dir, path, args)
		if e != nil {
			return e
		}
	}
	// Replace both cases of proxy env and all bypass lists; never inherit a host proxy or recursion marker.
	env := []string{}
	for _, item := range os.Environ() {
		key := strings.ToUpper(strings.SplitN(item, "=", 2)[0])
		if runtime.GOOS == "darwin" && key == "PATH" {
			continue
		}
		if strings.Contains(key, "PROXY") || strings.HasPrefix(key, "OTEL_") || key == "CLAUDE_CODE_ENABLE_TELEMETRY" {
			continue
		}
		env = append(env, item)
	}
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		env = append(env, key+"="+l.URL)
	}
	if runtime.GOOS == "darwin" {
		env = append(env, "PATH="+platform.DiscoveryPath(os.Getenv("PATH")))
	}
	local := noProxy(l)
	env = append(env, "NO_PROXY="+local, "no_proxy="+local, "AGENTPROXY_DEV_MANAGED=1")
	if agent == "claude" {
		env = append(env, "CLAUDE_CODE_ENABLE_TELEMETRY=1", "OTEL_METRICS_EXPORTER=otlp", "OTEL_LOGS_EXPORTER=none", "OTEL_TRACES_EXPORTER=none", "OTEL_EXPORTER_OTLP_PROTOCOL=http/json", fmt.Sprintf("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT=http://127.0.0.1:%d/v1/metrics", l.Port), "OTEL_EXPORTER_OTLP_METRICS_HEADERS=Authorization=Bearer%20"+l.TelemetryToken, "OTEL_EXPORTER_OTLP_METRICS_TEMPORALITY_PREFERENCE=cumulative", "OTEL_METRIC_EXPORT_INTERVAL=10000", "OTEL_LOG_USER_PROMPTS=false", "OTEL_LOG_TOOL_DETAILS=false")
	}
	if runtime.GOOS == "darwin" && a.Mode == "guarded" {
		var cleanup func()
		env, cleanup, e = sshEnvironment(env, self)
		if e != nil {
			return errors.New("не удалось подготовить SSH для Sandbox")
		}
		defer cleanup()
	}
	c.Env = append(env, addonEnv...)
	c.Stdin = os.Stdin
	c.Stderr = os.Stderr
	c.Stdout = os.Stdout
	var pipeR *io.PipeReader
	var pipeW *io.PipeWriter
	var usageDone chan struct{}
	if stream {
		pipeR, pipeW = io.Pipe()
		usageDone = make(chan struct{})
		c.Stdout = io.MultiWriter(os.Stdout, pipeW)
		go func() {
			defer close(usageDone)
			if importUsage(dir, agent, pipeR) != nil {
				fmt.Fprintln(os.Stderr, displayName+": usage недоступен; счётчики неполные")
				io.Copy(io.Discard, pipeR)
			}
		}()
	}
	if e = c.Start(); e != nil {
		if pipeW != nil {
			pipeW.Close()
			<-usageDone
		}
		return errors.New("не удалось запустить CLI")
	}
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case sig := <-signals:
				c.Process.Signal(sig)
			}
		}
	}()
	e = c.Wait()
	if pipeW != nil {
		pipeW.Close()
		<-usageDone
	}
	if e != nil {
		if exit, ok := e.(*exec.ExitError); ok {
			return &commandExit{code: exit.ExitCode()}
		}
		return errors.New("CLI завершился с ошибкой; маршрут закрыт")
	}
	return nil
}
func importUsage(dir, agent string, r io.Reader) error {
	scan := bufio.NewScanner(r)
	scan.Buffer(make([]byte, 4096), 2<<20)
	stream := &engine.UsageStream{}
	for scan.Scan() {
		line := scan.Bytes()
		if !json.Valid(line) {
			continue
		}
		var err error
		line, err = stream.Event(agent, line)
		if err != nil {
			return err
		}
		if len(line) == 0 {
			continue
		}
		raw, _ := json.Marshal(map[string]any{"agent": agent, "event": json.RawMessage(line)})
		if e := request(dir, "POST", "/usage", bytes.NewReader(raw), nil); e != nil {
			return e
		}
	}
	return scan.Err()
}
