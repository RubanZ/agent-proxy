package main

import (
	"agentproxy.dev/core/internal/addon"
	"agentproxy.dev/core/internal/memory"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const memoryHelp = `Память — общие заметки Claude Code и Codex на этом компьютере. По умолчанию выключена.

  memory status                     состояние, хранилища, папки и последние ошибки
  memory enable | disable           включить или выключить; заметки остаются на диске
  memory store add <имя>            создать хранилище
  memory store default <имя>        хранилище для непривязанных папок
  memory store remove <имя> [--force]
                                    удалить; --force — вместе с заметками, навсегда
  memory folder bind <папка> <имя>  привязать папку к хранилищу
  memory folder unbind <папка>
  memory list [--all] [--limit <число>] [--offset <число>]
                                    новые сверху; --all — и заменённые, и удалённые
  memory search <запрос> [--limit <число>]
  memory show <ID>
  memory add --title <заголовок> [--keywords <слово,слово>] [--replaces <ID>]
                                    текст заметки — из stdin
  memory remove <ID>                стереть текст заметки навсегда

  memory writer on --agent claude|codex --sessions own|all [--model <модель>] [--limit <число>] [--store <имя>]
                                    заметки пишет отдельный агент после сессии;
                                    --limit — запусков в день, по умолчанию 30.
                                    Без --sessions — рассказать, куда уйдёт переписка
  memory writer off [--store <имя>] заметки пишет рабочий агент
  memory writer reset --store <имя> вернуть хранилище к общим настройкам

list, search и add работают с проектом текущей папки. Другой проект — --project <папка>,
всё хранилище — --store <имя> (для list и search). Вывод — JSON.
Включение действует со следующего запуска агента, выключение — сразу.`

const memoryVersion = 1

type memoryRequest struct {
	Action  string                 `json:"action"`
	Store   string                 `json:"store,omitempty"`
	Folder  string                 `json:"folder,omitempty"`
	Project memory.Project         `json:"project"`
	ID      string                 `json:"id,omitempty"`
	Query   string                 `json:"query,omitempty"`
	Note    memory.Note            `json:"note"`
	Limit   int                    `json:"limit,omitempty"`
	Offset  int                    `json:"offset,omitempty"`
	All     bool                   `json:"all,omitempty"`
	Force   bool                   `json:"force,omitempty"`
	Writer  *memory.WriterSettings `json:"writer,omitempty"`
}
type memoryStatus struct {
	memory.Status
	Errors []addon.Failure `json:"errors"`
}

// memory reads the settings on first use; a service without memory creates nothing.
func (s *Service) memory() *memory.Manager {
	s.memoryOnce.Do(func() {
		s.memoryStore = memory.Open(s.store.Directory())
		s.memoryStore.Report = func(text string) { s.addons().Report(addon.MemoryID, text) }
		s.memoryStore.StartWriter(s.runWriter)
	})
	return s.memoryStore
}

// memoryAddon connects memory to a launch as a built-in add-on.
func (s *Service) memoryAddon(agent string, p *memory.Project) ([]addon.Builtin, *memory.Session) {
	if p == nil || agent != "claude" && agent != "codex" {
		return nil, nil
	}
	b := addon.Builtin{ID: addon.MemoryID, Hooks: []string{"SessionStart", "UserPromptSubmit"}}
	session, e := s.memory().Session(agent, *p)
	if e != nil {
		b.Failure = e.Error()
	} else if session == nil {
		return nil, nil
	} else {
		b.Handler = session
	}
	return []addon.Builtin{b}, session
}

func (s *Service) handleMemory(w http.ResponseWriter, r *http.Request) {
	var req memoryRequest
	if r.Method != "POST" || readJSON(r, &req) != nil {
		fail(w, errors.New("неверный запрос памяти"))
		return
	}
	m, ctx := s.memory(), r.Context()
	var out any = map[string]bool{"ok": true}
	var e error
	switch req.Action {
	case "status":
	case "enable":
		e = m.Enable()
	case "disable":
		e = m.Disable()
	case "store-add":
		e = m.AddStore(req.Store)
	case "store-default":
		e = m.SetDefault(req.Store)
	case "store-remove":
		e = m.RemoveStore(req.Store, req.Force)
	case "folder-bind":
		e = m.Bind(req.Folder, req.Store)
	case "folder-unbind":
		e = m.Unbind(req.Folder)
	case "writer-on", "writer-off", "writer-reset":
		e = m.SetWriter(req.Store, req.Writer)
	case "list":
		out, e = m.List(ctx, req.Store, req.Project, req.All, min(max(req.Limit, 1), 500), max(req.Offset, 0))
	case "search":
		out, e = m.Search(ctx, req.Store, req.Project, req.Query, min(max(req.Limit, 1), 50))
	case "show":
		out, e = m.Show(ctx, req.Store, req.ID)
	case "add":
		out, e = m.Add(ctx, req.Store, req.Project, req.Note)
	case "remove":
		e = m.Delete(ctx, req.Store, req.ID)
	default:
		e = errors.New("неизвестное действие с памятью")
	}
	if e != nil {
		fail(w, e)
		return
	}
	switch req.Action {
	case "status", "enable", "disable", "store-add", "store-default", "store-remove", "folder-bind", "folder-unbind", "writer-on", "writer-off", "writer-reset":
		out = memoryStatus{m.Status(ctx), append([]addon.Failure{}, s.addons().Failures(addon.MemoryID)...)}
	}
	writeJSON(w, out)
}

func memoryCommand(dir string, args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" {
		fmt.Fprintln(out, memoryHelp)
		return nil
	}
	req := memoryRequest{Action: args[0]}
	args = args[1:]
	if (req.Action == "store" || req.Action == "folder" || req.Action == "writer") && len(args) > 0 {
		req.Action += "-" + args[0]
		args = args[1:]
	}
	scope := []string{"--project", "--store"}
	allowed := map[string][]string{"list": append(scope, "--limit", "--offset"), "search": append(scope, "--limit"),
		"add": append(scope, "--title", "--keywords", "--replaces"), "show": {"--store"}, "remove": {"--store"},
		"writer-on": {"--store", "--agent", "--model", "--limit", "--sessions"}, "writer-off": {"--store"}, "writer-reset": {"--store"}}[req.Action]
	var plain []string
	for _, a := range args { // switches without a value
		switch {
		case a == "--all" && req.Action == "list":
			req.All = true
		case a == "--force" && req.Action == "store-remove":
			req.Force = true
		default:
			plain = append(plain, a)
		}
	}
	rest, flags, e := addonFlags(plain, allowed...)
	if e != nil {
		return e
	}
	last := func(name string) string {
		if v := flags[name]; len(v) > 0 {
			return v[len(v)-1]
		}
		return ""
	}
	want := map[string]int{"status": 0, "enable": 0, "disable": 0, "store-add": 1, "store-default": 1, "store-remove": 1, "folder-bind": 2, "folder-unbind": 1, "list": 0, "search": 1, "show": 1, "add": 0, "remove": 1, "writer-on": 0, "writer-off": 0, "writer-reset": 0}
	if n, ok := want[req.Action]; !ok || n != len(rest) {
		return errors.New("неверная команда; выполните memory help")
	}
	req.Store = last("--store")
	number := func(name string, initial int) (int, error) {
		if last(name) == "" {
			return initial, nil
		}
		n, e := strconv.Atoi(last(name))
		if e != nil || n < 0 {
			return 0, fmt.Errorf("параметру %s нужно число", name)
		}
		return n, nil
	}
	var e2 error
	usual := 50
	if req.Action == "writer-on" {
		usual = 30
	}
	req.Limit, e = number("--limit", usual)
	req.Offset, e2 = number("--offset", 0)
	if e = errors.Join(e, e2); e != nil {
		return e
	}
	switch req.Action {
	case "writer-on", "writer-off":
		if req.Writer, e = writerFlags(req.Action, last, req.Limit); e != nil {
			return e
		}
	case "writer-reset":
		if req.Store == "" {
			return errors.New("укажите хранилище: --store <имя>")
		}
	case "store-add", "store-default", "store-remove":
		req.Store = rest[0]
	case "folder-bind", "folder-unbind":
		if req.Folder, e = filepath.Abs(rest[0]); e != nil {
			return e
		}
		// A deleted folder can still be unbound by the path it had.
		if real, e := filepath.EvalSymlinks(req.Folder); e == nil {
			req.Folder = real
		} else if req.Action == "folder-bind" {
			return errors.New("папка не найдена")
		}
		if len(rest) == 2 {
			req.Store = rest[1]
		}
	case "search":
		req.Query = rest[0]
	case "show", "remove":
		req.ID = rest[0]
	case "add":
		raw, e := io.ReadAll(io.LimitReader(in, 256<<10))
		if e != nil {
			return e
		}
		req.Note = memory.Note{Title: last("--title"), Text: string(raw), Supersedes: last("--replaces"), Agent: "user"}
		if v := last("--keywords"); v != "" {
			req.Note.Keywords = strings.Split(v, ",")
		}
	}
	if req.Action == "add" || (req.Action == "list" || req.Action == "search") && (req.Store == "" || last("--project") != "") {
		folder := last("--project")
		if folder == "" {
			folder = "."
		}
		if req.Project, e = memory.Identify(context.Background(), folder); e != nil {
			return e
		}
		if req.Action == "add" {
			req.Note.Commit = memory.Head(req.Project.Folder)
		}
	}
	if e = start(dir); e != nil {
		return e
	}
	var v struct {
		MemoryVersion int `json:"memoryVersion"`
	}
	if e = request(dir, "GET", "/status", nil, &v); e != nil {
		return e
	}
	if v.MemoryVersion != memoryVersion {
		return errors.New("работает старое ядро без памяти; завершите свои сессии и перезапустите ядро вручную")
	}
	raw, _ := json.Marshal(req)
	var reply json.RawMessage
	if e = request(dir, "POST", "/memory", bytes.NewReader(raw), &reply); e != nil {
		return e
	}
	_, e = fmt.Fprintf(out, "%s\n", reply)
	return e
}

// memoryProject is sent with a launch only while memory is on. A failure here must
// not stop the agent.
func memoryProject(folder string) *memory.Project {
	p, e := memory.Identify(context.Background(), folder)
	if e != nil {
		fmt.Fprintln(os.Stderr, displayName+": память не подключена: "+e.Error())
		return nil
	}
	return &p
}
