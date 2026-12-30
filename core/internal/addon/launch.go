package addon

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"agentproxy.dev/core/internal/engine"
	"agentproxy.dev/core/internal/platform"
)

// Prefix is the add-on endpoint on the launch port, the only address that is
// reachable from Sandbox with every bypass turned off.
const Prefix = engine.AddonPath
const URLVariable = "AGENTPROXY_ADDON_URL"
const TokenVariable = "AGENTPROXY_ADDON_TOKEN"

// OnlyVariable names a built-in that is alone in the launch: its hooks then need no
// list of add-ons from the service.
const OnlyVariable = "AGENTPROXY_ADDON_ONLY"

// Launch is the set of add-ons frozen for one agent session.
type Launch struct {
	Agent    string   `json:"agent"`
	Project  string   `json:"project"`
	Token    string   `json:"token"`
	Addons   []Active `json:"addons"`
	Warnings []string `json:"warnings,omitempty"`
	manager  *Manager
}
type Active struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Version    string            `json:"version,omitempty"`
	Root       string            `json:"root"`
	Data       string            `json:"data"`
	Cache      string            `json:"cache"` // generated files, removed with this version
	Project    string            `json:"project"`
	Components Components        `json:"components"`
	Plain      []string          `json:"plain,omitempty"` // options that are not secret
	Keys       map[string]string `json:"keys,omitempty"`
	Builtin    bool              `json:"builtin,omitempty"` // answered by the service itself
	handler    http.Handler
}

// Public is the launch without keys: the CLI builds arguments from it.
func (l *Launch) Public() *Launch {
	if l == nil {
		return nil
	}
	c := *l
	c.Addons = slices.Clone(l.Addons)
	for i := range c.Addons {
		c.Addons[i].Keys = nil
	}
	return &c
}
func (l *Launch) pick(id, event string) []Active {
	out := []Active{}
	for _, a := range l.Addons {
		if id != "" && a.ID == id || id == "" && event != "" && (slices.ContainsFunc(a.Components.Hooks, func(h Hook) bool { return h.Event == event }) || event == "SessionStart" && len(a.Components.Skills) > 0) {
			out = append(out, a)
		}
	}
	return out
}
func (l *Launch) report(id, message string) {
	if l.manager != nil {
		l.manager.Report(id, message)
	}
}

// Handler serves the wrapper processes of this launch. Keys leave the service only
// here: to the wrapper that starts the add-on, or as headers of its remote server.
func (l *Launch) Handler(transport http.RoundTripper) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+l.Token)) != 1 {
			http.Error(w, "forbidden", 403)
			return
		}
		path := strings.TrimPrefix(r.URL.EscapedPath(), Prefix)
		if rest, ok := strings.CutPrefix(path, "mcp/"); ok {
			l.remote(w, r, rest, transport)
			return
		}
		if rest, ok := strings.CutPrefix(path, "builtin/"); ok {
			id, _, _ := strings.Cut(rest, "/")
			for _, a := range l.pick(id, "") {
				if a.Builtin {
					a.handler.ServeHTTP(w, r)
					return
				}
			}
			http.NotFound(w, r)
			return
		}
		var in struct{ ID, Event, Message string }
		if r.Method != "POST" || json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&in) != nil {
			http.Error(w, "bad request", 400)
			return
		}
		switch path {
		case "runtime":
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(l.pick(in.ID, in.Event))
		case "error":
			if len(l.pick(in.ID, "")) == 1 {
				l.report(in.ID, in.Message)
			}
		default:
			http.NotFound(w, r)
		}
	})
}

// remote forwards MCP over HTTP and adds the key itself, so neither the agent nor
// its arguments ever hold it. Redirects go back to the agent without the key.
func (l *Launch) remote(w http.ResponseWriter, r *http.Request, path string, transport http.RoundTripper) {
	id, name, _ := strings.Cut(path, "/")
	id, _ = url.PathUnescape(id)
	name, _ = url.PathUnescape(name)
	for _, a := range l.pick(id, "") {
		if a.Builtin {
			a.handler.ServeHTTP(w, r)
			return
		}
		for _, s := range a.Components.Servers {
			if s.Name != name || s.Type != "http" || !throughService(a, s) {
				continue
			}
			target, headers, e := a.remoteTarget(s)
			if e != nil {
				l.report(a.ID, "сервер MCP "+s.Name+": "+e.Error())
				http.Error(w, e.Error(), 502)
				return
			}
			proxy := &httputil.ReverseProxy{Transport: transport, FlushInterval: -1, Rewrite: func(p *httputil.ProxyRequest) {
				p.Out.URL, p.Out.Host = target, target.Host
				for _, k := range []string{"Authorization", "Proxy-Authorization", "Cookie"} {
					p.Out.Header.Del(k)
				}
				for k, v := range headers {
					p.Out.Header.Set(k, v)
				}
			}, ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
				l.report(a.ID, "сервер MCP "+s.Name+" недоступен через выбранный прокси")
				http.Error(w, "server unavailable", 502)
			}}
			proxy.ServeHTTP(w, r)
			return
		}
	}
	http.NotFound(w, r)
}
func (a Active) remoteTarget(s Server) (*url.URL, map[string]string, error) {
	expand := func(v string) (string, error) {
		if a.Components.Portable {
			return v, nil
		}
		return expandText(v, a.key)
	}
	address, e := expand(s.URL)
	if e != nil {
		return nil, nil, e
	}
	if checkURL(address) != nil {
		return nil, nil, errors.New("недопустимый адрес")
	}
	target, _ := url.Parse(address)
	headers := map[string]string{}
	for k, v := range s.Headers {
		if v, e = expand(v); e != nil {
			return nil, nil, e
		}
		if strings.ContainsAny(v, "\r\n\x00") {
			return nil, nil, errors.New("недопустимый заголовок")
		}
		headers[k] = v
	}
	return target, headers, nil
}
func (a Active) key(name string) (string, bool) {
	v, ok := a.Keys[strings.TrimPrefix(name, "user_config.")]
	return v, ok
}

// throughService: agents would expand ${...} themselves, from their own environment.
func throughService(a Active, s Server) bool {
	return s.Type == "http" && (a.Builtin || usesReferences(s))
}

// expandText resolves ${NAME} and ${NAME:-default}; a missing value is an error.
func expandText(v string, lookup func(string) (string, bool)) (string, error) {
	var missing []string
	out := reference.ReplaceAllStringFunc(v, func(m string) string {
		f := reference.FindStringSubmatch(m)
		if value, ok := lookup(f[1]); ok && (value != "" || f[2] == "") {
			return value
		}
		if f[2] == "" {
			missing = append(missing, strings.TrimPrefix(f[1], "user_config."))
		}
		return f[3]
	})
	if len(missing) > 0 {
		return "", errors.New("не задан ключ " + strings.Join(missing, ", "))
	}
	return out, nil
}

// HookTrust is one hook as Codex itself identifies it.
type HookTrust = platform.CodexHook

var ErrTrustUnavailable = platform.ErrCodexHooksUnsupported

type Options struct {
	Dir, Self, CLI, URL string
	Args                []string
	// Trust asks Codex for hook keys and hashes; the answer is cached.
	Trust func([]string) ([]HookTrust, error)
}

// Prepare connects a launch through arguments and two environment variables. It
// returns the user's arguments untouched for commands that do not run a session.
// Problems become warnings: an add-on must never keep the agent from starting.
func Prepare(l *Launch, o Options) ([]string, []string, []string) {
	if l == nil || len(l.Addons) == 0 {
		var warnings []string
		if l != nil {
			warnings = l.Warnings
		}
		return o.Args, nil, warnings
	}
	warnings := slices.Clone(l.Warnings)
	args := o.Args
	if l.Agent == "claude" {
		if len(args) > 0 && slices.Contains([]string{"mcp", "plugin", "plugins", "update", "upgrade", "doctor", "install", "auth", "login", "logout", "setup-token", "config", "auto-mode", "gateway", "project", "--version", "-v", "--help", "-h"}, args[0]) {
			return args, nil, nil
		}
		var extra []string
		for _, a := range l.Addons {
			view, e := claudeView(a, o.Self)
			if e != nil {
				warnings = append(warnings, "дополнение "+a.ID+" не подключено: "+e.Error())
				continue
			}
			extra = append(extra, "--plugin-dir", view)
		}
		args = append(extra, args...)
	} else {
		if !platform.CodexSession(args) {
			return args, nil, nil
		}
		var more []string
		args, more = codexArgs(l, o)
		warnings = append(warnings, more...)
	}
	env := []string{URLVariable + "=" + o.URL, TokenVariable + "=" + l.Token}
	if l.Agent == "codex" && len(l.Addons) == 1 && l.Addons[0].Builtin {
		env = append(env, OnlyVariable+"="+l.Addons[0].ID)
	}
	return args, env, warnings
}

func shellQuote(s string) string {
	if runtime.GOOS == "windows" {
		return `"` + filepath.ToSlash(s) + `"`
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
func shortHash(v ...any) string {
	h := sha256.New()
	json.NewEncoder(h).Encode(v)
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// generated builds a directory once per content and reuses it between launches.
func generated(parent, name string, build func(dir string) error) (string, error) {
	target := filepath.Join(parent, name)
	if _, e := os.Stat(target); e == nil {
		return target, nil
	}
	tmp, e := os.MkdirTemp(parent, ".new-")
	if e != nil {
		return "", e
	}
	defer os.RemoveAll(tmp)
	if e = build(tmp); e != nil {
		return "", e
	}
	if e = os.Rename(tmp, target); e != nil {
		if _, exists := os.Stat(target); exists != nil {
			return "", e
		}
	}
	return target, nil
}

// skillsView copies skills with plugin paths filled in: Codex does not expand them,
// and for Claude Code the generated plugin is not the add-on's own root.
func skillsView(a Active) (string, error) {
	return generated(a.Cache, "skills-"+shortHash(a.Root, a.Components.Skills), func(dir string) error { return copySkills(a, dir) })
}
func copySkills(a Active, dir string) error {
	for _, s := range a.Components.Skills {
		src, dst := filepath.Join(a.Root, filepath.FromSlash(s.Path)), filepath.Join(dir, s.Name)
		if e := copyTree(src, dst, 0); e != nil {
			return e
		}
		file := filepath.Join(dst, "SKILL.md")
		raw, e := os.ReadFile(file)
		if e != nil {
			return e
		}
		text := string(raw)
		for name, value := range a.places() {
			text = strings.ReplaceAll(text, "${"+name+"}", value)
		}
		if e = os.WriteFile(file, []byte(text), 0600); e != nil {
			return e
		}
	}
	return nil
}

// copyTree follows links: the download already proved that they stay in the add-on.
func copyTree(src, dst string, depth int) error {
	info, e := os.Stat(src)
	if e != nil {
		return e
	}
	if !info.IsDir() {
		raw, e := os.ReadFile(src)
		if e != nil {
			return e
		}
		return os.WriteFile(dst, raw, info.Mode().Perm()&0700|0600)
	}
	if depth > 16 {
		return errors.New("слишком глубокая вложенность навыка")
	}
	if e = os.MkdirAll(dst, 0700); e != nil {
		return e
	}
	entries, e := os.ReadDir(src)
	for _, entry := range entries {
		if e = errors.Join(e, copyTree(filepath.Join(src, entry.Name()), filepath.Join(dst, entry.Name()), depth+1)); e != nil {
			return e
		}
	}
	return e
}

// claudeView is a plugin that contains only what the user confirmed. Its commands
// call AgentProxy, which adds keys and starts the real command. A plugin directory
// is a repeatable flag, so the user's --settings and --mcp-config stay intact.
func claudeView(a Active, self string) (string, error) {
	return generated(a.Cache, "claude-"+shortHash(a.Root, a.Name, a.Version, a.Components, self), func(dir string) error {
		hooks := map[string][]any{}
		for i, h := range a.Components.Hooks {
			item := map[string]any{"type": "command", "command": fmt.Sprintf("%s _addon hook %s %d", shellQuote(self), a.ID, i)}
			if a.Builtin {
				item["command"] = fmt.Sprintf("%s _addon builtin %s %s", shellQuote(self), a.ID, h.Event)
			}
			for k, v := range h.Extra {
				item[k] = v
			}
			if h.Timeout > 0 {
				item["timeout"] = h.Timeout
			}
			group := map[string]any{"hooks": []any{item}}
			if h.Matcher != "" {
				group["matcher"] = h.Matcher
			}
			hooks[h.Event] = append(hooks[h.Event], group)
		}
		servers := map[string]any{}
		for _, s := range a.Components.Servers {
			token := map[string]string{URLVariable: "${" + URLVariable + "}", TokenVariable: "${" + TokenVariable + "}"}
			switch {
			case s.Type == "stdio":
				servers[s.Name] = map[string]any{"command": self, "args": []string{"_addon", "mcp", a.ID, s.Name}, "env": token}
			case throughService(a, s):
				servers[s.Name] = map[string]any{"type": "http", "url": token[URLVariable] + "/mcp/" + url.PathEscape(a.ID) + "/" + url.PathEscape(s.Name), "headers": map[string]string{"Authorization": "Bearer " + token[TokenVariable]}}
			default:
				servers[s.Name] = map[string]any{"type": s.Type, "url": s.URL, "headers": s.Headers}
			}
		}
		manifest := map[string]string{"name": a.Name, "description": "AgentProxy add-on"}
		if a.Version != "" {
			manifest["version"] = a.Version
		}
		return errors.Join(
			writeJSON(filepath.Join(dir, ".claude-plugin", "plugin.json"), manifest),
			writeJSON(filepath.Join(dir, "hooks", "hooks.json"), map[string]any{"hooks": hooks}),
			writeJSON(filepath.Join(dir, ".mcp.json"), map[string]any{"mcpServers": servers}),
			copySkills(a, filepath.Join(dir, "skills")))
	})
}

// JSON strings are valid TOML basic strings except for an unescaped DEL.
func toml(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.Encode(s)
	return strings.ReplaceAll(strings.TrimSpace(b.String()), "\x7f", `\u007f`)
}
func tomlList(items []string) string {
	out := make([]string, len(items))
	for i, s := range items {
		out[i] = toml(s)
	}
	return "[" + strings.Join(out, ",") + "]"
}

// Codex gives one budget to our whole command, so it must fit every add-on.
const contextLimit = 50000
const eventTimeout = 600

func codexHookValue(self, event string) (command, value string) {
	command = shellQuote(self) + " _addon event " + event
	timeout, limit := eventTimeout, ""
	if event == "SessionEnd" {
		timeout = 3 // the most Codex allows
	}
	if slices.Contains([]string{"SessionStart", "SubagentStart", "PreToolUse", "PostToolUse", "UserPromptSubmit"}, event) {
		limit = fmt.Sprintf(",additionalContextLimit=%d", contextLimit)
	}
	return command, fmt.Sprintf(`[{hooks=[{type="command",command=%s,timeout=%d%s}]}]`, toml(command), timeout, limit)
}

type override struct {
	index      int // position of the argument that holds the value
	prefix     string
	key, value string
}

// overrides finds the user's own -c values; everything after -- is prompt data.
func overrides(args []string) []override {
	var out []override
	for i := 0; i < len(args) && args[i] != "--"; i++ {
		o := override{index: i}
		switch arg := args[i]; {
		case (arg == "-c" || arg == "--config") && i+1 < len(args):
			i++
			o.index = i
		case strings.HasPrefix(arg, "--config="):
			o.prefix = "--config="
		case strings.HasPrefix(arg, "-c="):
			o.prefix = "-c="
		case strings.HasPrefix(arg, "-c") && !strings.HasPrefix(arg, "--"):
			o.prefix = "-c"
		default:
			continue
		}
		key, value, ok := strings.Cut(strings.TrimPrefix(args[o.index], o.prefix), "=")
		if ok {
			o.key, o.value = strings.NewReplacer(`"`, "", "'", "", " ", "").Replace(key), value
			out = append(out, o)
		}
	}
	return out
}

// join appends our entries to a user's inline array or table. Codex replaces the
// whole value on a repeated -c, so two separate arguments would lose one side.
func join(value, ours string) (string, bool) {
	v := strings.TrimSpace(value)
	if len(v) < 2 || v[0] != ours[0] || v[len(v)-1] != ours[len(ours)-1] || strings.Contains(v, "\n") {
		return "", false
	}
	inner := strings.TrimSuffix(strings.TrimSpace(v[1:len(v)-1]), ",")
	if inner != "" {
		inner += ","
	}
	return v[:1] + inner + ours[1:], true
}

func codexArgs(l *Launch, o Options) ([]string, []string) {
	args := slices.Clone(o.Args)
	user := overrides(args)
	var warnings, extra []string
	// set merges with the user's value for this key, or adds a separate argument.
	set := func(key, value string) bool {
		for i := len(user) - 1; i >= 0; i-- {
			if user[i].key != key {
				continue
			}
			merged, ok := join(user[i].value, value)
			if ok {
				raw := strings.TrimPrefix(args[user[i].index], user[i].prefix)
				name, _, _ := strings.Cut(raw, "=")
				args[user[i].index] = user[i].prefix + name + "=" + merged
			}
			return ok
		}
		extra = append(extra, "-c", key+"="+value)
		return true
	}
	wholeHooks := ""
	for _, u := range user {
		if u.key == "hooks" {
			wholeHooks = u.value
		}
	}
	var events []string
	for _, event := range codexEvents {
		if len(l.pick("", event)) > 0 {
			events = append(events, event)
		}
	}
	commands := map[string]bool{}
	var hookArgs []string
	before := slices.Clone(args)
	for _, event := range events {
		command, value := codexHookValue(o.Self, event)
		if strings.Contains(wholeHooks, event) || !set("hooks."+event, value) {
			warnings = append(warnings, "хуки дополнений для события "+event+" не подключены: их место занимает ваш параметр -c hooks")
			continue
		}
		commands[command] = true
	}
	if len(commands) > 0 {
		// Codex numbers hooks by position, so it has to see the user's hooks too.
		position := insertPosition(user)
		for _, u := range overrides(slices.Insert(slices.Clone(args), position, extra...)) {
			if u.key == "hooks" || strings.HasPrefix(u.key, "hooks.") && !strings.HasPrefix(u.key, "hooks.state") {
				hookArgs = append(hookArgs, "-c", u.key+"="+u.value)
			}
		}
		state, e := trust(o, hookArgs, commands)
		switch {
		case e != nil && !errors.Is(e, ErrTrustUnavailable):
			// Unknown settings would stop Codex itself, so leave the hooks out.
			args, extra = before, nil
			warnings = append(warnings, "хуки и навыки дополнений не подключены: Codex не принял их настройку")
		case e != nil || len(state) < len(commands):
			warnings = append(warnings, "Codex не отдал данные для подтверждения хуков AgentProxy: подтвердите их один раз командой /hooks")
			fallthrough
		default:
			if len(state) > 0 {
				var items []string
				for _, k := range sortedKeys(state) {
					items = append(items, toml(k)+"={trusted_hash="+toml(state[k])+"}")
				}
				if strings.Contains(wholeHooks, "state") || !set("hooks.state", "{"+strings.Join(items, ",")+"}") {
					warnings = append(warnings, "подтверждение хуков AgentProxy не передано из-за вашего параметра -c hooks: подтвердите их командой /hooks")
				}
			}
		}
	}
	names := map[string]bool{}
	for _, a := range l.Addons {
		if len(a.Components.Skills) > 0 {
			if _, e := skillsView(a); e != nil {
				warnings = append(warnings, "навыки дополнения "+a.ID+" не подключены: "+e.Error())
			}
		}
		for _, s := range a.Components.Servers {
			// The prefix keeps the user's own server with the same name working.
			id := clip(regexp.MustCompile(`[^A-Za-z0-9_-]`).ReplaceAllString("ap_"+a.ID+"_"+s.Name, "_"), 60)
			for names[id] {
				id += "_"
			}
			names[id] = true
			set("mcp_servers."+strings.TrimSuffix(id, "…"), codexServer(a, s, o))
		}
	}
	return slices.Insert(args, insertPosition(user), extra...), warnings
}

// insertPosition: after the user's last -c, because a later whole table such as
// `-c mcp_servers={}` would erase ours; otherwise before everything.
func insertPosition(user []override) int {
	if len(user) == 0 {
		return 0
	}
	return user[len(user)-1].index + 1
}

func codexServer(a Active, s Server, o Options) string {
	if throughService(a, s) {
		return fmt.Sprintf("{url=%s,bearer_token_env_var=%s}", toml(o.URL+"/mcp/"+url.PathEscape(a.ID)+"/"+url.PathEscape(s.Name)), toml(TokenVariable))
	}
	if s.Type == "http" {
		headers := []string{}
		for _, k := range sortedKeys(s.Headers) {
			headers = append(headers, toml(k)+"="+toml(s.Headers[k]))
		}
		if len(headers) == 0 {
			return "{url=" + toml(s.URL) + "}"
		}
		return "{url=" + toml(s.URL) + ",http_headers={" + strings.Join(headers, ",") + "}}"
	}
	// Codex passes only listed variables to MCP servers. These are names, not values.
	vars := []string{URLVariable, TokenVariable, "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy", "AGENTPROXY_DEV_MANAGED", "GIT_SSH"}
	add := func(name string) {
		if envName.MatchString(name) && !slices.Contains(vars, name) {
			vars = append(vars, name)
		}
	}
	for _, name := range s.EnvVars {
		add(name)
	}
	if !a.Components.Portable {
		texts := append([]string{s.Command, s.Cwd}, s.Args...)
		for _, k := range sortedKeys(s.Env) {
			texts = append(texts, s.Env[k])
		}
		for _, v := range texts {
			for _, m := range reference.FindAllStringSubmatch(v, -1) {
				add(m[1])
			}
		}
	}
	return fmt.Sprintf("{command=%s,args=%s,env_vars=%s}", toml(o.Self), tomlList([]string{"_addon", "mcp", a.ID, s.Name}), tomlList(vars))
}

var hookHash = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// trust returns key → hash for our own commands only. Asking Codex takes a process
// start, so the answer is cached until Codex or the hook arguments change.
func trust(o Options, hookArgs []string, commands map[string]bool) (map[string]string, error) {
	info, e := os.Stat(o.CLI)
	if e != nil {
		return nil, e
	}
	file := filepath.Join(base(o.Dir), "codex-trust.json")
	id := shortHash(o.CLI, info.Size(), info.ModTime().UnixNano(), hookArgs)
	cache := map[string]map[string]string{}
	if raw, e := os.ReadFile(file); e == nil {
		json.Unmarshal(raw, &cache)
	}
	valid := func(state map[string]string) bool {
		for k, h := range state {
			if !hookHash.MatchString(h) || !strings.Contains(k, "session-flags") {
				return false
			}
		}
		return len(state) == len(commands)
	}
	if state := cache[id]; valid(state) {
		return state, nil
	}
	hooks, e := o.Trust(hookArgs)
	if e != nil {
		return nil, e
	}
	state := map[string]string{}
	for _, h := range hooks {
		if commands[h.Command] && hookHash.MatchString(h.Hash) && strings.Contains(h.Key, "session-flags") {
			state[h.Key] = h.Hash
		}
	}
	if valid(state) {
		if len(cache) >= 32 || cache == nil {
			cache = map[string]map[string]string{}
		}
		cache[id] = state
		writeJSON(file, cache) // losing the cache only costs time
	}
	return state, nil
}

// InstalledInAgent only reads the agent's own plugin list, to warn about hooks and
// servers that would run twice.
func InstalledInAgent(agent, name string) bool {
	home, _ := os.UserHomeDir()
	same := func(id string) bool { n, _, _ := strings.Cut(id, "@"); return strings.EqualFold(n, name) }
	if agent == "claude" {
		dir := cmpOr(os.Getenv("CLAUDE_CONFIG_DIR"), filepath.Join(home, ".claude"))
		var installed struct {
			Plugins map[string]json.RawMessage `json:"plugins"`
		}
		var settings struct {
			Enabled map[string]any `json:"enabledPlugins"`
		}
		raw, _ := os.ReadFile(filepath.Join(dir, "plugins", "installed_plugins.json"))
		json.Unmarshal(raw, &installed)
		raw, _ = os.ReadFile(filepath.Join(dir, "settings.json"))
		json.Unmarshal(raw, &settings)
		for id := range installed.Plugins {
			if same(id) && settings.Enabled[id] != false {
				return true
			}
		}
		return false
	}
	raw, _ := os.ReadFile(filepath.Join(cmpOr(os.Getenv("CODEX_HOME"), filepath.Join(home, ".codex")), "config.toml"))
	section, found := false, false
	// ponytail: Codex writes these sections one per line; inline tables are not seen.
	header := regexp.MustCompile(`^\[plugins\."?([^"\]]+)"?\]`)
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			m := header.FindStringSubmatch(line)
			section = m != nil && same(m[1])
			found = found || section
		} else if key, value, ok := strings.Cut(line, "="); ok && section && strings.TrimSpace(key) == "enabled" && strings.HasPrefix(strings.TrimSpace(value), "false") {
			found, section = false, false
		}
	}
	return found
}
