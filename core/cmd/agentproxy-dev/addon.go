package main

import (
	"agentproxy.dev/core/internal/addon"
	"agentproxy.dev/core/internal/platform"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

const addonHelp = `Дополнения подключают MCP, хуки и навыки к Claude Code и Codex при запуске через AgentProxy.

  addon install <адрес Git> [--ref <ветка|тег|коммит>] [--path <каталог>]
                              скачать и показать, ничего не запуская;
                              «-» вместо адреса — прочитать его из stdin
  addon confirm <имя> <код>   установить показанную версию
  addon update <имя> [--ref <версия>]
                              скачать новую версию и показать изменения
  addon discard <имя>         удалить скачанную, но не подтверждённую версию
  addon enable <имя> [--agent claude,codex] [--project <каталог>]...
                              включить; без параметров — для всех агентов и проектов
  addon disable <имя>
  addon list | show <имя>     состояние, команды и последние ошибки
  addon remove <имя>          удалить вместе с ключами и данными
  addon key set <имя> <КЛЮЧ>  прочитать значение из stdin в защищённое хранилище ОС
  addon key delete <имя> <КЛЮЧ>

Вывод — JSON. Дополнение выполняет чужой код с правами вашего пользователя.
Sandbox на Mac ограничивает только сеть, но не доступ к файлам.`

const addonRisk = "Дополнение выполняет чужой код с правами вашего пользователя и может читать ваши файлы. Sandbox на Mac ограничивает только сеть, на Windows и Linux его нет."

type addonRequest struct {
	Action   string   `json:"action"`
	ID       string   `json:"id"`
	Digest   string   `json:"digest,omitempty"`
	Agents   []string `json:"agents,omitempty"`
	Projects []string `json:"projects,omitempty"`
	Name     string   `json:"name,omitempty"`
	Value    string   `json:"value,omitempty"`
}

func (s *Service) handleAddons(w http.ResponseWriter, r *http.Request) {
	m := s.addons()
	if r.Method == "GET" {
		reply := map[string]any{"addons": m.List()}
		if e := m.Damaged(); e != nil {
			reply["error"] = e.Error()
		}
		writeJSON(w, reply)
		return
	}
	var req addonRequest
	if r.Method != "POST" || readJSON(r, &req) != nil {
		fail(w, errors.New("неверный запрос дополнений"))
		return
	}
	var e error
	switch req.Action {
	case "confirm":
		_, e = m.Confirm(req.ID, req.Digest)
	case "enable":
		_, e = m.Enable(req.ID, req.Agents, req.Projects)
	case "disable":
		e = m.Disable(req.ID)
	case "discard":
		e = m.Discard(req.ID)
	case "remove":
		e = m.Remove(req.ID)
	case "key-set":
		if req.Value == "" {
			e = errors.New("пустое значение ключа")
		} else {
			e = m.SetKey(req.ID, req.Name, req.Value)
		}
	case "key-delete":
		e = m.SetKey(req.ID, req.Name, "")
	default:
		e = errors.New("неизвестное действие с дополнением")
	}
	if e != nil {
		fail(w, e)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

type addonView struct {
	addon.Status
	Components []addon.Component `json:"components"`
	Duplicates []string          `json:"duplicates,omitempty"` // agents that have the same plugin
	Warnings   []string          `json:"warnings,omitempty"`
}

func addonList(dir string) ([]addonView, error) {
	var reply struct {
		Addons []addon.Status `json:"addons"`
		Error  string         `json:"error"`
	}
	if e := request(dir, "GET", "/addons", nil, &reply); e != nil {
		return nil, e
	}
	if reply.Error != "" {
		return nil, errors.New(reply.Error)
	}
	views := []addonView{}
	for _, s := range reply.Addons {
		v := addonView{Status: s, Components: s.Spec.Components()}
		for _, agent := range s.Agents {
			if addon.InstalledInAgent(agent, s.Spec.Name) {
				v.Duplicates = append(v.Duplicates, agent)
				v.Warnings = append(v.Warnings, duplicateWarning(agent, s.ID))
			}
		}
		for _, k := range s.MissingKeys {
			v.Warnings = append(v.Warnings, fmt.Sprintf("не задан ключ %s: addon key set %s %s", k, s.ID, k))
		}
		views = append(views, v)
	}
	return views, nil
}
func duplicateWarning(agent, id string) string {
	name := map[string]string{"claude": "Claude Code", "codex": "Codex"}[agent]
	return fmt.Sprintf("плагин %s уже установлен в %s: его хуки и серверы MCP запустятся дважды. Отключите его в агенте или в AgentProxy", id, name)
}
func findAddon(dir, id string) (addonView, error) {
	list, e := addonList(dir)
	if e != nil {
		return addonView{}, e
	}
	for _, v := range list {
		if v.ID == strings.ToLower(id) {
			return v, nil
		}
	}
	return addonView{}, errors.New("дополнение не установлено: проверьте addon list")
}

// addonFlags splits positional arguments from repeatable --name value flags.
func addonFlags(args []string, allowed ...string) ([]string, map[string][]string, error) {
	var rest []string
	flags := map[string][]string{}
	for i := 0; i < len(args); i++ {
		name, value, inline := strings.Cut(args[i], "=")
		if !strings.HasPrefix(name, "--") {
			rest = append(rest, args[i])
			continue
		}
		if !slices.Contains(allowed, name) {
			return nil, nil, fmt.Errorf("неизвестный параметр %s", name)
		}
		if !inline {
			if i++; i >= len(args) {
				return nil, nil, fmt.Errorf("параметру %s нужно значение", name)
			}
			value = args[i]
		}
		flags[name] = append(flags[name], value)
	}
	return rest, flags, nil
}

func addonCommand(dir string, args []string, in *os.File, out io.Writer) error {
	usage := errors.New("неверная команда; выполните addon help")
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" {
		fmt.Fprintln(out, addonHelp)
		return nil
	}
	rest, flags, e := addonFlags(args[1:], map[string][]string{"install": {"--ref", "--path"}, "update": {"--ref"}, "enable": {"--agent", "--project"}}[args[0]]...)
	if e != nil {
		return e
	}
	last := func(name string) string {
		if v := flags[name]; len(v) > 0 {
			return v[len(v)-1]
		}
		return ""
	}
	if e = start(dir); e != nil {
		return e
	}
	var v struct {
		AddonVersion int `json:"addonVersion"`
	}
	if e = request(dir, "GET", "/status", nil, &v); e != nil {
		return e
	}
	if v.AddonVersion != addonVersion {
		return errors.New("работает старое ядро без дополнений; завершите свои сессии и перезапустите ядро вручную")
	}
	post := func(req addonRequest) error {
		req.ID = strings.ToLower(req.ID)
		raw, _ := json.Marshal(req)
		return request(dir, "POST", "/addons", bytes.NewReader(raw), nil)
	}
	show := func(id string) error {
		v, e := findAddon(dir, id)
		if e != nil {
			return e
		}
		return json.NewEncoder(out).Encode(v)
	}
	stage := func(source addon.Source, installed *addon.Entry, known ...addon.Entry) error {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		p, e := addon.Stage(ctx, dir, source, installed, known...)
		if e != nil {
			return e
		}
		self, _ := os.Executable()
		return json.NewEncoder(out).Encode(struct {
			addon.Preview
			Installed bool   `json:"installed"`
			Risk      string `json:"risk"`
			Next      string `json:"next"`
		}{p, false, addonRisk, fmt.Sprintf("Проверьте команды выше. Чтобы установить именно эту версию: %s addon confirm %s %s", filepath.Base(self), p.ID, p.Digest)})
	}
	switch {
	case args[0] == "list" && len(rest) == 0:
		list, e := addonList(dir)
		if e != nil {
			return e
		}
		return json.NewEncoder(out).Encode(list)
	case args[0] == "show" && len(rest) == 1:
		return show(rest[0])
	case args[0] == "install" && len(rest) == 1:
		address := rest[0]
		if address == "-" { // a pasted address may hold a password: keep it out of the process list
			raw, e := io.ReadAll(io.LimitReader(in, 16<<10))
			if e != nil {
				return e
			}
			address = strings.TrimSpace(string(raw))
		}
		list, e := addonList(dir)
		if e != nil {
			return e
		}
		var known []addon.Entry
		for _, v := range list {
			known = append(known, v.Entry)
		}
		return stage(addon.Source{URL: address, Ref: last("--ref"), Path: strings.Trim(last("--path"), "/")}, nil, known...)
	case args[0] == "update" && len(rest) == 1:
		current, e := findAddon(dir, rest[0])
		if e != nil {
			return e
		}
		source := current.Source
		if ref := last("--ref"); ref != "" {
			source.Ref = ref
		}
		return stage(source, &current.Entry)
	case args[0] == "confirm" && len(rest) == 2:
		if e = post(addonRequest{Action: "confirm", ID: rest[0], Digest: rest[1]}); e != nil {
			return e
		}
		return show(rest[0])
	case args[0] == "enable" && len(rest) == 1:
		var agents, projects []string
		for _, v := range flags["--agent"] {
			agents = append(agents, strings.Split(v, ",")...)
		}
		for _, v := range flags["--project"] {
			path, e := filepath.Abs(v)
			if e != nil {
				return e
			}
			projects = append(projects, path)
		}
		if e = post(addonRequest{Action: "enable", ID: rest[0], Agents: agents, Projects: projects}); e != nil {
			return e
		}
		return show(rest[0])
	case args[0] == "disable" && len(rest) == 1:
		if e = post(addonRequest{Action: "disable", ID: rest[0]}); e != nil {
			return e
		}
		return show(rest[0])
	case args[0] == "discard" && len(rest) == 1:
		return post(addonRequest{Action: "discard", ID: rest[0]})
	case args[0] == "remove" && len(rest) == 1:
		return post(addonRequest{Action: "remove", ID: rest[0]})
	case args[0] == "key" && len(rest) == 3 && rest[0] == "set":
		value, e := readKey(in)
		if e != nil {
			return e
		}
		return post(addonRequest{Action: "key-set", ID: rest[1], Name: rest[2], Value: value})
	case args[0] == "key" && len(rest) == 3 && rest[0] == "delete":
		return post(addonRequest{Action: "key-delete", ID: rest[1], Name: rest[2]})
	}
	return usage
}

// readKey takes the value from stdin only: arguments stay in the shell history.
func readKey(in *os.File) (string, error) {
	info, e := in.Stat()
	if e == nil && info.Mode()&os.ModeCharDevice != 0 && runtime.GOOS != "windows" {
		echo := func(mode string) error { c := exec.Command("stty", mode); c.Stdin = in; return c.Run() }
		if echo("-echo") == nil {
			fmt.Fprint(os.Stderr, "Значение ключа: ")
			defer func() { echo("echo"); fmt.Fprintln(os.Stderr) }()
			var line []byte
			for b := make([]byte, 1); len(line) <= 8192; {
				if n, e := in.Read(b); n == 0 || e != nil || b[0] == '\n' {
					break
				}
				line = append(line, b[0])
			}
			return strings.TrimSpace(string(line)), nil
		}
	}
	raw, e := io.ReadAll(io.LimitReader(in, 16<<10))
	return strings.TrimRight(string(raw), "\r\n"), e
}

// addonProject is the directory the agent will work in.
func addonProject(agent string, args []string) string {
	dir, e := os.Getwd()
	if e != nil {
		dir = string(filepath.Separator)
	}
	if agent != "codex" {
		return dir
	}
	for i := 0; i < len(args) && args[i] != "--"; i++ {
		name, value, inline := strings.Cut(args[i], "=")
		if name != "-C" && name != "--cd" {
			continue
		}
		if !inline && i+1 < len(args) {
			value = args[i+1]
		}
		if filepath.IsAbs(value) {
			return value
		}
		return filepath.Join(dir, value)
	}
	return dir
}

func connectAddons(dir, self, path string, port int, launch *addon.Launch, args []string) ([]string, []string) {
	if launch == nil {
		return args, nil
	}
	out, env, warnings := addon.Prepare(launch, addon.Options{Dir: dir, Self: self, CLI: path, Args: args,
		URL:   fmt.Sprintf("http://127.0.0.1:%d%s", port, strings.TrimSuffix(addon.Prefix, "/")),
		Trust: func(hooks []string) ([]addon.HookTrust, error) { return platform.CodexHooks(path, hooks) }})
	if env != nil {
		for _, a := range launch.Addons {
			if addon.InstalledInAgent(launch.Agent, a.Name) {
				warnings = append(warnings, duplicateWarning(launch.Agent, a.ID))
			}
		}
	}
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, displayName+": "+w)
	}
	return out, env
}

// addonProcess is started by the agents, never by the user.
func addonProcess(args []string) error {
	agent := "claude"
	if len(args) > 0 && (args[0] == "event" || args[0] == "background") {
		agent = "codex"
	}
	runner, e := addon.NewRunner(agent)
	if e != nil {
		return e
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	index := func(i int) int {
		n, e := strconv.Atoi(args[i])
		if e != nil {
			return -1
		}
		return n
	}
	code := 0
	switch {
	case len(args) == 3 && args[0] == "builtin":
		runner.BuiltinHook(ctx, args[1], args[2], os.Stdin, os.Stdout)
		return nil
	case len(args) == 2 && args[0] == "event":
		return runner.Event(ctx, args[1], os.Stdin, os.Stdout)
	case len(args) == 3 && args[0] == "hook":
		code, e = runner.Hook(ctx, args[1], index(2), os.Stdin, os.Stdout, os.Stderr)
	case len(args) == 3 && args[0] == "background":
		return runner.Background(ctx, args[1], index(2), os.Stdin)
	case len(args) == 3 && args[0] == "mcp":
		code, e = runner.Server(ctx, args[1], args[2], os.Stdin, os.Stdout, os.Stderr)
	default:
		return errors.New("неизвестная команда дополнения")
	}
	if e != nil {
		return e
	}
	if code != 0 {
		return &addonExit{code}
	}
	return nil
}

// addonExit passes the code on silently: hook stderr is read by the agent.
type addonExit struct{ code int }

func (e *addonExit) Error() string { return "" }
