package addon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	defaultHookTimeout = 60 * time.Second
	maxHookOutput      = 1 << 20
	maxEvent           = 32 << 20
)

// Runner starts add-on processes inside the agent's process tree, so Sandbox and
// the proxy settings of the session apply to them.
type Runner struct {
	Agent  string
	Fetch  func(id, event string) ([]Active, error)
	Report func(id, message string)
	// Builtin asks the service for the answer of a built-in hook; empty means none.
	Builtin func(ctx context.Context, id, event string, input []byte) []byte
	Only    string // the built-in that is alone in this launch
}

// builtinTimeout with the start of our own process stays under a second.
const builtinTimeout = 800 * time.Millisecond

// BuiltinHook never fails: without an answer the agent just continues.
func (r *Runner) BuiltinHook(ctx context.Context, id, event string, stdin io.Reader, stdout io.Writer) {
	ctx, cancel := context.WithTimeout(ctx, builtinTimeout)
	defer cancel()
	raw, e := io.ReadAll(io.LimitReader(stdin, maxEvent))
	if e == nil {
		stdout.Write(r.Builtin(ctx, id, event, raw))
	}
}

// NewRunner talks to the service through the launch port.
func NewRunner(agent string) (*Runner, error) {
	address, token := os.Getenv(URLVariable), os.Getenv(TokenVariable)
	if address == "" || token == "" {
		return nil, errors.New("дополнения работают только внутри запуска через AgentProxy")
	}
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}
	call := func(path string, in, out any) error {
		raw, _ := json.Marshal(in)
		r, e := http.NewRequest("POST", address+"/"+path, bytes.NewReader(raw))
		if e != nil {
			return errors.New("служба AgentProxy недоступна")
		}
		r.Header.Set("Authorization", "Bearer "+token)
		resp, e := client.Do(r)
		if e != nil {
			return errors.New("служба AgentProxy недоступна")
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return errors.New("служба AgentProxy отклонила запрос дополнения")
		}
		if out == nil {
			return nil
		}
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return &Runner{Agent: agent, Only: os.Getenv(OnlyVariable), Builtin: func(ctx context.Context, id, event string, input []byte) []byte {
		q, e := http.NewRequestWithContext(ctx, "POST", address+"/builtin/"+id+"/"+event, bytes.NewReader(input))
		if e != nil {
			return nil
		}
		q.Header.Set("Authorization", "Bearer "+token)
		resp, e := client.Do(q)
		if e != nil {
			return nil
		}
		defer resp.Body.Close()
		raw, e := io.ReadAll(io.LimitReader(resp.Body, maxHookOutput))
		if e != nil || resp.StatusCode != 200 {
			return nil
		}
		return raw
	}, Fetch: func(id, event string) ([]Active, error) {
		var out []Active
		e := call("runtime", map[string]string{"id": id, "event": event}, &out)
		return out, e
	}, Report: func(id, message string) {
		call("error", map[string]string{"id": id, "message": clip(message, 1000)}, nil)
	}}, nil
}

func (a Active) places() map[string]string {
	return map[string]string{"CLAUDE_PLUGIN_ROOT": a.Root, "PLUGIN_ROOT": a.Root, "CLAUDE_PLUGIN_DATA": a.Data, "PLUGIN_DATA": a.Data}
}

// environ drops the launch token and adds keys of this add-on only.
func (a Active) environ() []string {
	env := slices.DeleteFunc(os.Environ(), func(item string) bool {
		return strings.HasPrefix(item, URLVariable+"=") || strings.HasPrefix(item, TokenVariable+"=") || strings.HasPrefix(item, OnlyVariable+"=")
	})
	for k, v := range a.Keys {
		env = append(env, k+"="+v, "CLAUDE_PLUGIN_OPTION_"+strings.ToUpper(k)+"="+v)
	}
	if os.Getenv("CLAUDE_PROJECT_DIR") == "" {
		env = append(env, "CLAUDE_PROJECT_DIR="+a.Project)
	}
	for k, v := range a.places() {
		env = append(env, k+"="+v)
	}
	return env
}
func (a Active) lookup(name string) (string, bool) {
	if v, ok := a.places()[name]; ok {
		return v, true
	}
	if v, ok := a.key(name); ok {
		return v, true
	}
	if name == "CLAUDE_PROJECT_DIR" && os.Getenv(name) == "" {
		return a.Project, true
	}
	return os.LookupEnv(name)
}

// argument refuses keys: process arguments are visible to every local program.
func (a Active) argument(v string) (string, error) {
	if a.Components.Portable {
		return a.portableText(v), nil
	}
	for _, m := range reference.FindAllStringSubmatch(v, -1) {
		name := strings.TrimPrefix(m[1], "user_config.")
		if _, ok := a.lookup(m[1]); ok && !slices.Contains(a.Plain, name) && !slices.Contains(ambient, name) {
			return "", fmt.Errorf("ключ %s нельзя передать в аргументах процесса", name)
		}
	}
	return expandText(v, a.lookup)
}

// Agent Plugins expands exactly two names once and leaves other text alone.
func (a Active) portableText(v string) string {
	return strings.NewReplacer("${PLUGIN_ROOT}", a.Root, "${PLUGIN_DATA}", a.Data).Replace(v)
}
func (a Active) executable(command, cwd string) string {
	if a.Components.Portable && strings.HasPrefix(command, "./") {
		cwd = a.Root
	}
	if !filepath.IsAbs(command) && strings.ContainsAny(command, `/\`) {
		return filepath.Join(cwd, filepath.FromSlash(command))
	}
	return command
}

func (r *Runner) one(id string) (Active, error) {
	list, e := r.Fetch(id, "")
	if e != nil {
		return Active{}, e
	}
	if len(list) != 1 {
		return Active{}, errors.New("дополнение не подключено к этому запуску")
	}
	return list[0], nil
}

// Server runs one stdio MCP server until the agent closes it.
func (r *Runner) Server(ctx context.Context, id, name string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	a, e := r.one(id)
	if e != nil {
		return 1, e
	}
	i := slices.IndexFunc(a.Components.Servers, func(s Server) bool { return s.Name == name && s.Type == "stdio" })
	if i < 0 {
		return 1, errors.New("сервер MCP не найден")
	}
	c, e := a.serverCommand(ctx, a.Components.Servers[i])
	if e != nil {
		r.Report(id, "сервер MCP "+name+": "+e.Error())
		return 1, e
	}
	last := &tail{}
	c.Stdin, c.Stdout, c.Stderr = stdin, stdout, io.MultiWriter(stderr, last)
	started := time.Now()
	e = c.Run()
	code, failed := exitCode(c, e)
	// A stopped session also ends the server with a signal; that is not a failure.
	if failed != nil || ctx.Err() == nil && code > 0 && time.Since(started) < time.Minute {
		r.Report(id, fmt.Sprintf("сервер MCP %s завершился с кодом %d: %s", name, code, firstOf(last.String(), failed)))
	}
	return code, failed
}
func (a Active) serverCommand(ctx context.Context, s Server) (*exec.Cmd, error) {
	expand := func(v string) (string, error) { return expandText(v, a.lookup) }
	if a.Components.Portable {
		expand = func(v string) (string, error) { return a.portableText(v), nil }
	}
	cwd := "" // like the agents: Claude plugins start in the project
	if a.Components.Format != "claude" {
		cwd = a.Root
	}
	if s.Cwd != "" {
		dir, e := expand(s.Cwd)
		if e != nil {
			return nil, e
		}
		if cwd = dir; !filepath.IsAbs(dir) {
			cwd = filepath.Join(a.Root, filepath.FromSlash(dir))
		}
		if a.Components.Portable && !within(a.Root, cwd) && !within(a.Data, cwd) {
			return nil, errors.New("рабочий каталог выходит за пределы дополнения")
		}
	}
	command := s.Command
	var e error
	if !a.Components.Portable {
		if command, e = a.argument(command); e != nil {
			return nil, e
		}
	}
	args := []string{}
	for _, v := range s.Args {
		if v, e = a.argument(v); e != nil {
			return nil, e
		}
		args = append(args, v)
	}
	env := a.environ()
	for _, k := range sortedKeys(s.Env) {
		v, e := expand(s.Env[k])
		if e != nil {
			return nil, e
		}
		env = append(env, k+"="+v)
	}
	for k, v := range a.places() {
		if a.Components.Portable {
			env = append(env, k+"="+v)
		}
	}
	base := cwd
	if base == "" {
		base = a.Root
	}
	c := exec.CommandContext(ctx, a.executable(command, base), args...)
	c.Dir, c.Env = cwd, env
	softStop(c)
	return c, nil
}

// hookCommand builds the real process behind one confirmed hook.
func (a Active) hookCommand(ctx context.Context, h Hook) (*exec.Cmd, error) {
	var c *exec.Cmd
	if h.Args != nil {
		command, e := h.Command, error(nil)
		if !a.Components.Portable {
			if command, e = a.argument(command); e != nil {
				return nil, e
			}
		}
		args := []string{}
		for _, v := range h.Args {
			if v, e = a.argument(v); e != nil {
				return nil, e
			}
			args = append(args, v)
		}
		c = exec.CommandContext(ctx, a.executable(command, a.Root), args...)
	} else {
		script := substituteShell(h.Command, a.places())
		if shell := findBash(); shell != "" {
			c = exec.CommandContext(ctx, shell, "-c", script)
		} else if runtime.GOOS == "windows" {
			c = exec.CommandContext(ctx, "cmd", "/C", script)
		} else {
			c = exec.CommandContext(ctx, "/bin/sh", "-c", script)
		}
	}
	c.Env = a.environ()
	if a.Components.Portable {
		c.Dir = a.Root
	}
	return c, nil
}

// findBash skips the WSL launcher in System32: it is not a shell for Windows paths.
func findBash() string {
	if shell, e := exec.LookPath("bash"); e == nil && !strings.Contains(strings.ToLower(shell), `\system32\`) && !strings.Contains(strings.ToLower(shell), `\windowsapps\`) {
		return shell
	}
	if runtime.GOOS == "windows" {
		if shell := filepath.Join(os.Getenv("ProgramFiles"), "Git", "bin", "bash.exe"); exec.Command(shell, "--version").Run() == nil {
			return shell
		}
	}
	return ""
}

var option = regexp.MustCompile(`\$\{user_config\.([A-Za-z_][A-Za-z0-9_]*)\}`)

// substituteShell inserts plugin paths the way agents do, but quoted for their
// position: our data directory on Mac contains a space. Options become environment
// references, so a key never lands in the shell's arguments.
func substituteShell(script string, places map[string]string) string {
	script = option.ReplaceAllStringFunc(script, func(m string) string {
		return "${CLAUDE_PLUGIN_OPTION_" + strings.ToUpper(option.FindStringSubmatch(m)[1]) + "}"
	})
	var out strings.Builder
	quote := byte(0)
	for i := 0; i < len(script); i++ {
		ch := script[i]
		if ch == '$' && strings.HasPrefix(script[i:], "${") {
			if end := strings.IndexByte(script[i:], '}'); end > 0 {
				if value, ok := places[script[i+2:i+end]]; ok {
					switch quote {
					case '"':
						value = regexp.MustCompile("[\"$`\\\\]").ReplaceAllString(value, `\$0`)
					case '\'':
						value = strings.ReplaceAll(value, "'", `'\''`)
					default:
						value = "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
					}
					out.WriteString(value)
					i += end
					continue
				}
			}
		}
		out.WriteByte(ch)
		switch {
		case ch == '\\' && quote != '\'' && i+1 < len(script):
			i++
			out.WriteByte(script[i])
		case quote == 0 && (ch == '"' || ch == '\''):
			quote = ch
		case ch == quote:
			quote = 0
		}
	}
	return out.String()
}

type result struct {
	id       string
	stdout   []byte
	stderr   string
	code     int
	portable bool
}

// Hook runs one hook for Claude Code, which itself handles matchers, parallel runs
// and timeouts. Output and exit code pass through unchanged.
func (r *Runner) Hook(ctx context.Context, id string, index int, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	a, e := r.one(id)
	if e != nil {
		return 1, e
	}
	if index < 0 || index >= len(a.Components.Hooks) {
		return 1, errors.New("хук не найден")
	}
	h := a.Components.Hooks[index]
	if a.Components.Portable {
		raw, e := io.ReadAll(io.LimitReader(stdin, maxEvent))
		if e != nil {
			return 1, e
		}
		if res := r.run(ctx, a, h, raw); res != nil && len(res.stdout) > 0 {
			stdout.Write(res.stdout)
		}
		return 0, nil
	}
	c, e := a.hookCommand(ctx, h)
	if e != nil {
		r.Report(id, "хук "+h.Event+": "+e.Error())
		return 1, e
	}
	softStop(c)
	last := &tail{}
	c.Stdin, c.Stdout, c.Stderr = stdin, stdout, io.MultiWriter(stderr, last)
	code, failed := exitCode(c, c.Run())
	if failed != nil || ctx.Err() == nil && code != 0 && code != 2 {
		r.Report(id, fmt.Sprintf("хук %s завершился с кодом %d: %s", h.Event, code, firstOf(last.String(), failed)))
	}
	return code, failed
}

// Event is the one permanent Codex command of an event: it runs all matching hooks
// at once, each with its own time limit, and merges their answers.
func (r *Runner) Event(ctx context.Context, event string, stdin io.Reader, stdout io.Writer) error {
	raw, e := io.ReadAll(io.LimitReader(stdin, maxEvent))
	if e != nil {
		return e
	}
	if r.Only != "" {
		r.BuiltinHook(ctx, r.Only, event, bytes.NewReader(raw), stdout)
		return nil
	}
	addons, e := r.Fetch("", event)
	if e != nil {
		return e
	}
	var input map[string]any
	json.Unmarshal(raw, &input)
	results := make([][]*result, len(addons))
	var wg sync.WaitGroup
	for i, a := range addons {
		results[i] = make([]*result, len(a.Components.Hooks)+1)
		if event == "SessionStart" {
			if list := skillList(a); list != "" {
				results[i][len(a.Components.Hooks)] = &result{id: a.ID, stdout: []byte(list)}
			}
		}
		for j, h := range a.Components.Hooks {
			if h.Event != event || !matches(h.Matcher, event, input) {
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				results[i][j] = r.run(ctx, a, h, raw)
			}()
		}
	}
	wg.Wait()
	var flat []result
	for _, list := range results {
		for _, item := range list {
			if item != nil {
				flat = append(flat, *item)
			}
		}
	}
	if out := merge(event, flat, r.Report); out != nil {
		return json.NewEncoder(stdout).Encode(out)
	}
	return nil
}

func skillList(a Active) string {
	if len(a.Components.Skills) == 0 {
		return ""
	}
	dir, e := skillsView(a)
	if e != nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("Skills from the AgentProxy add-on " + a.ID + ". When a task matches a description, first read that SKILL.md in full and follow it. Relative paths inside a skill start at its own directory.\n")
	for _, s := range a.Components.Skills {
		fmt.Fprintf(&b, "- %s:%s: %s (file: %s)\n", a.ID, s.Name, s.Description, filepath.Join(dir, s.Name, "SKILL.md"))
	}
	return b.String()
}

// matches follows Claude and Codex: empty or * is everything, a plain list compares
// names, anything else is a regular expression. Codex edits files with apply_patch,
// which hooks written for Claude know as Edit and Write.
func matches(matcher, event string, input map[string]any) bool {
	if matcher == "" || matcher == "*" {
		return true
	}
	field := map[string]string{"SessionStart": "source", "SessionEnd": "reason", "PreCompact": "trigger", "PostCompact": "trigger", "SubagentStart": "agent_type", "SubagentStop": "agent_type",
		"PreToolUse": "tool_name", "PostToolUse": "tool_name", "PermissionRequest": "tool_name"}[event]
	value, _ := input[field].(string)
	if field == "" {
		return true
	}
	values := []string{value}
	if value == "apply_patch" {
		values = append(values, "Edit", "Write", "MultiEdit")
	}
	if regexp.MustCompile(`^[A-Za-z0-9_|, -]+$`).MatchString(matcher) {
		names := strings.FieldsFunc(matcher, func(r rune) bool { return r == '|' || r == ',' || r == ' ' })
		return slices.ContainsFunc(values, func(v string) bool { return slices.Contains(names, v) })
	}
	re, e := regexp.Compile(matcher)
	if e != nil {
		return true // a guard must not disappear because of its pattern
	}
	return slices.ContainsFunc(values, re.MatchString)
}

// run executes a hook with a time limit; nil means no result, already reported.
func (r *Runner) run(ctx context.Context, a Active, h Hook, input []byte) *result {
	limit := defaultHookTimeout
	if h.Timeout > 0 {
		limit = time.Duration(min(h.Timeout, eventTimeout-30) * float64(time.Second))
	}
	if h.Event == "SessionEnd" && r.Agent == "codex" {
		limit = min(limit, 2500*time.Millisecond)
	}
	if a.Components.Portable {
		if input = toPortable(h.Event, input); input == nil {
			return nil
		}
	}
	if a.Builtin {
		var out bytes.Buffer
		r.BuiltinHook(ctx, a.ID, h.Event, bytes.NewReader(input), &out)
		return &result{id: a.ID, stdout: out.Bytes()}
	}
	fail := func(format string, args ...any) *result {
		r.Report(a.ID, "хук "+h.Event+": "+fmt.Sprintf(format, args...))
		return nil
	}
	if h.Async && r.Agent == "codex" {
		// Codex has no background hooks. The detached wrapper keeps the time limit.
		if e := detach(a.ID, slices.IndexFunc(a.Components.Hooks, func(o Hook) bool { return o.Event == h.Event && o.Command == h.Command && o.Matcher == h.Matcher }), input); e != nil {
			return fail("не запущен: %v", e)
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	c, e := a.hookCommand(ctx, h)
	if e != nil {
		return fail("%v", e)
	}
	ownGroup(c)
	out, last := &capped{}, &tail{}
	c.Stdin, c.Stdout, c.Stderr = bytes.NewReader(input), out, last
	c.WaitDelay = 200 * time.Millisecond
	code, failed := exitCode(c, c.Run())
	switch {
	case ctx.Err() != nil:
		return fail("не уложился в %v", limit)
	case failed != nil:
		return fail("не запущен: %v", failed)
	case out.over:
		return fail("вывод больше 1 МиБ")
	}
	if a.Components.Portable {
		if code != 0 {
			return fail("завершился с кодом %d: %s", code, last)
		}
		translated, e := fromPortable(h.Event, out.Bytes())
		if e != nil {
			return fail("%v", e)
		}
		return &result{id: a.ID, stdout: translated, portable: true}
	}
	if code != 0 && code != 2 {
		return fail("завершился с кодом %d: %s", code, last)
	}
	return &result{id: a.ID, stdout: out.Bytes(), stderr: strings.TrimSpace(last.String()), code: code}
}

func detach(id string, index int, input []byte) error {
	self, e := os.Executable()
	if e != nil {
		return e
	}
	// A file, not a pipe: nobody is left to feed the pipe after we exit.
	f, e := os.CreateTemp("", "agentproxy-hook-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, e = f.Write(input); e != nil {
		return e
	}
	if _, e = f.Seek(0, io.SeekStart); e != nil {
		return e
	}
	c := exec.Command(self, "_addon", "background", id, fmt.Sprint(index))
	c.Stdin = f
	ownGroup(c)
	return c.Start()
}

// Background is the detached half of an asynchronous Codex hook.
func (r *Runner) Background(ctx context.Context, id string, index int, stdin io.Reader) error {
	a, e := r.one(id)
	if e != nil || index < 0 || index >= len(a.Components.Hooks) {
		return cmpErr(e, errors.New("хук не найден"))
	}
	raw, e := io.ReadAll(io.LimitReader(stdin, maxEvent))
	if e != nil {
		return e
	}
	h := a.Components.Hooks[index]
	h.Async = false
	r.run(ctx, a, h, raw)
	return nil
}

// merge combines answers under the rules Codex enforces: it rejects the whole
// output for fields it does not support, so those are dropped here.
func merge(event string, results []result, report func(id, message string)) map[string]any {
	var contexts, blocks, messages []string
	out, specific := map[string]any{}, map[string]any{}
	var updated any
	updatedBy := ""
	behavior, denial := "", ""
	for _, r := range results {
		if r.code == 2 {
			blocks = append(blocks, cmpOr(r.stderr, "Заблокировано дополнением "+r.id))
			continue
		}
		body := bytes.TrimSpace(r.stdout)
		if len(body) == 0 {
			continue
		}
		var m map[string]any
		if json.Unmarshal(body, &m) != nil || m == nil {
			if event == "SessionStart" || event == "UserPromptSubmit" || event == "SubagentStart" {
				contexts = append(contexts, string(body))
			}
			continue
		}
		if v, _ := m["systemMessage"].(string); v != "" {
			messages = append(messages, v)
		}
		if m["continue"] == false && event != "PreToolUse" && event != "PermissionRequest" {
			out["continue"] = false
			if v, _ := m["stopReason"].(string); v != "" {
				out["stopReason"] = v
			}
		}
		if m["decision"] == "block" {
			reason, _ := m["reason"].(string)
			blocks = append(blocks, cmpOr(reason, "Заблокировано дополнением "+r.id))
		}
		h, _ := m["hookSpecificOutput"].(map[string]any)
		if v, _ := h["additionalContext"].(string); v != "" {
			contexts = append(contexts, v)
		}
		switch h["permissionDecision"] {
		case "deny":
			reason, _ := h["permissionDecisionReason"].(string)
			blocks = append(blocks, cmpOr(reason, "Заблокировано дополнением "+r.id))
		case "ask":
			report(r.id, "хук "+event+": Codex не умеет запрашивать решение по ответу ask, вызов не остановлен")
		case "allow", nil:
			if v, ok := h["updatedInput"]; ok && v != nil && event == "PreToolUse" {
				if updated != nil {
					report(r.id, "хук "+event+": изменение вызова пропущено, его уже изменило дополнение "+updatedBy)
				} else {
					updated, updatedBy = v, r.id
				}
			}
		}
		if d, ok := h["decision"].(map[string]any); ok && event == "PermissionRequest" {
			message, _ := d["message"].(string)
			if d["behavior"] == "deny" {
				behavior = "deny"
				denial = cmpOr(denial, cmpOr(message, "Запрещено дополнением "+r.id))
			} else if d["behavior"] == "allow" && behavior == "" {
				behavior = "allow"
			}
		}
	}
	reason := strings.Join(blocks, "\n\n")
	switch {
	case event == "PreToolUse" && reason != "":
		specific["permissionDecision"], specific["permissionDecisionReason"] = "deny", reason
	case event == "PreToolUse" && updated != nil:
		specific["permissionDecision"], specific["updatedInput"] = "allow", updated
	case event == "PermissionRequest" && (reason != "" || behavior == "deny"):
		specific["decision"] = map[string]any{"behavior": "deny", "message": cmpOr(reason, denial)}
	case event == "PermissionRequest" && behavior == "allow":
		specific["decision"] = map[string]any{"behavior": "allow"}
	case reason != "" && slices.Contains([]string{"PostToolUse", "UserPromptSubmit", "Stop", "SubagentStop"}, event):
		out["decision"], out["reason"] = "block", reason
	}
	if len(contexts) > 0 && slices.Contains([]string{"SessionStart", "SubagentStart", "PreToolUse", "PostToolUse", "UserPromptSubmit"}, event) && !(event == "UserPromptSubmit" && reason != "") {
		specific["additionalContext"] = strings.Join(contexts, "\n\n")
	}
	if len(specific) > 0 {
		specific["hookEventName"] = event
		out["hookSpecificOutput"] = specific
	}
	if len(messages) > 0 {
		out["systemMessage"] = strings.Join(messages, "\n")
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// exitCode separates "ran and failed" from "could not run".
func exitCode(c *exec.Cmd, e error) (int, error) {
	var exit *exec.ExitError
	if e == nil || errors.Is(e, exec.ErrWaitDelay) {
		return 0, nil
	}
	if errors.As(e, &exit) {
		return exit.ExitCode(), nil
	}
	return 1, e
}
func firstOf(s string, e error) string {
	if e != nil {
		return e.Error()
	}
	return s
}

// tail keeps the end of stderr for the error list.
type tail struct{ data []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.data = append(t.data, p...)
	if n := len(t.data); n > 2048 {
		t.data = append([]byte(nil), t.data[n-1024:]...)
	}
	return len(p), nil
}
func (t *tail) String() string {
	return strings.ToValidUTF8(string(t.data[max(0, len(t.data)-1024):]), "")
}

type capped struct {
	bytes.Buffer
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	if c.Len()+len(p) > maxHookOutput {
		c.over = true
		return len(p), nil
	}
	return c.Buffer.Write(p)
}
