// Package addon connects third-party MCP servers, hooks and skills to agents at
// launch, without touching the agents' own settings. Add-on content is untrusted:
// nothing from it runs before the user confirms a pinned commit.
package addon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Spec is what the user confirms. Launches use the confirmed copy, not the files.
type Spec struct {
	Name        string     `json:"name"`
	Version     string     `json:"version,omitempty"`
	Description string     `json:"description,omitempty"`
	License     string     `json:"license,omitempty"`
	Claude      Components `json:"claude"`
	Codex       Components `json:"codex"`
	Keys        []Key      `json:"keys,omitempty"`
	Warnings    []string   `json:"warnings,omitempty"`
}
type Components struct {
	Format string `json:"format"`
	// Portable components follow Agent Plugins: other hook payloads, no ${VAR} expansion.
	Portable bool     `json:"portable,omitempty"`
	Hooks    []Hook   `json:"hooks,omitempty"`
	Servers  []Server `json:"servers,omitempty"`
	Skills   []Skill  `json:"skills,omitempty"`
}
type Hook struct {
	Event   string   `json:"event"`
	Matcher string   `json:"matcher,omitempty"`
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"` // non-nil: run without a shell
	Timeout float64  `json:"timeout,omitempty"`
	Async   bool     `json:"async,omitempty"`
	// Claude-only handler fields that keep their meaning around our wrapper.
	Extra map[string]json.RawMessage `json:"extra,omitempty"`
}
type Server struct {
	Name    string            `json:"name"`
	Type    string            `json:"type"` // stdio, http, sse
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	EnvVars []string          `json:"envVars,omitempty"`
	Cwd     string            `json:"cwd,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Path        string `json:"path"` // directory relative to the add-on root
}
type Key struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required"`
	Secret      bool   `json:"secret"`
}

const schemaBase = "https://agent-plugins.org/schemas/"
const schemaVersion = "1.1.0"
const maxDocument = 1 << 20
const unpinnedMark = "⚠ скачивает код в обход закреплённого коммита"

var nativeName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
var portableName = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,62}[a-z0-9])?$`)
var eventName = regexp.MustCompile(`^[A-Za-z]{1,40}$`)
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
var reference = regexp.MustCompile(`\$\{((?:user_config\.)?[A-Za-z_][A-Za-z0-9_]*)(:-([^}]*))?\}`)
var unpinned = regexp.MustCompile(`(?i)(^|[\s"'/;&|(])(npx|bunx|uvx|pipx|pnpx|(npm|pnpm|yarn) (exec|dlx|x|install|i)|bun x|uv (tool )?run|pip3? install|deno run|go (run|install)|docker (run|pull)|podman (run|pull)|curl|wget)(\.cmd|\.exe)?($|[\s"';&|)])`)

// Codex rejects its whole configuration on an unknown event name.
var codexEvents = []string{"SessionStart", "SessionEnd", "SubagentStart", "SubagentStop", "PreToolUse", "PostToolUse", "PermissionRequest", "UserPromptSubmit", "PreCompact", "PostCompact", "Stop"}
var portableEvents = []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "Stop"}

// Always present in a user session, so a reference to them is not a missing key.
var ambient = []string{"HOME", "PATH", "USER", "SHELL", "TMPDIR", "TEMP", "TMP", "LANG", "PWD", "USERPROFILE", "APPDATA", "LOCALAPPDATA",
	"CLAUDE_PROJECT_DIR", "CLAUDE_PLUGIN_ROOT", "CLAUDE_PLUGIN_DATA", "PLUGIN_ROOT", "PLUGIN_DATA"}

type parser struct {
	root string
	spec Spec
}

func (p *parser) warn(format string, args ...any) {
	if text := clean(fmt.Sprintf(format, args...)); !slices.Contains(p.spec.Warnings, text) {
		p.spec.Warnings = append(p.spec.Warnings, text)
	}
}

// Parse reads the manifests without running anything. Each agent prefers its own
// manifest, then the open standard, then the other agent's manifest.
func Parse(root string) (Spec, error) {
	root, e := filepath.EvalSymlinks(root)
	if e != nil {
		return Spec{}, e
	}
	p := &parser{root: root}
	claude, claudeErr := p.manifest(".claude-plugin/plugin.json")
	codex, codexErr := p.manifest(".codex-plugin/plugin.json")
	portable, portableErr := p.manifest("plugin.json")
	if portable != nil && !strings.HasPrefix(text(portable["$schema"]), schemaBase) {
		portable = nil // an unrelated plugin.json
	}
	for _, e := range []error{claudeErr, codexErr} {
		if e != nil {
			return Spec{}, e
		}
	}
	var open *Components
	if portableErr == nil && portable != nil {
		c, e := p.portable(portable)
		if e != nil {
			if claude == nil && codex == nil {
				return Spec{}, e
			}
			p.warn("plugin.json: %v", e)
		} else {
			open = &c
		}
	} else if portableErr != nil && claude == nil && codex == nil {
		return Spec{}, portableErr
	}
	if claude == nil && codex == nil && open == nil {
		return Spec{}, errors.New("нет манифеста дополнения: нужен .claude-plugin/plugin.json, .codex-plugin/plugin.json или plugin.json стандарта Agent Plugins; для каталога внутри репозитория укажите --path")
	}
	names := []map[string]json.RawMessage{claude, codex}
	if open != nil {
		names = []map[string]json.RawMessage{claude, portable, codex}
	}
	for _, m := range names {
		if m == nil {
			continue
		}
		if p.spec.Name == "" {
			p.spec.Name = text(m["name"])
		}
		if p.spec.Version == "" {
			p.spec.Version = clip(text(m["version"]), 64)
		}
		if p.spec.Description == "" {
			p.spec.Description = clip(text(m["description"]), 1024)
		}
		if p.spec.License == "" {
			p.spec.License = clip(text(m["license"]), 64)
		}
	}
	if !nativeName.MatchString(p.spec.Name) || strings.Contains(p.spec.Name, "..") {
		return Spec{}, errors.New("недопустимое имя дополнения: до 64 латинских букв, цифр, точек, дефисов и подчёркиваний")
	}
	native := func(own, other map[string]json.RawMessage, ownCodex bool) Components {
		switch {
		case own != nil:
			return p.native(own, ownCodex)
		case open != nil:
			return *open
		default:
			return p.native(other, !ownCodex)
		}
	}
	p.spec.Claude = native(claude, codex, false)
	p.spec.Codex = native(codex, claude, true)
	p.spec.Codex.Hooks = slices.DeleteFunc(slices.Clone(p.spec.Codex.Hooks), func(h Hook) bool {
		if slices.Contains(codexEvents, h.Event) {
			return false
		}
		p.warn("Codex не поддерживает событие %s, хук для него не подключается", h.Event)
		return true
	})
	p.spec.Codex.Servers = slices.DeleteFunc(slices.Clone(p.spec.Codex.Servers), func(s Server) bool {
		if s.Type == "sse" {
			p.warn("Codex не поддерживает серверы MCP типа sse: %s", s.Name)
		}
		return s.Type == "sse"
	})
	p.unsupported(claude)
	p.keys(claude)
	return p.spec, nil
}

// inside resolves a package path, following links, and keeps it within the root.
func (p *parser) inside(rel string) (string, error) {
	local := filepath.FromSlash(rel)
	if rel == "" || strings.ContainsAny(rel, "\\\x00") || filepath.IsAbs(local) || strings.HasPrefix(rel, "/") {
		return "", errors.New("нужен относительный путь внутри дополнения")
	}
	path, e := filepath.EvalSymlinks(filepath.Join(p.root, local))
	if e != nil {
		return "", e
	}
	if !within(p.root, path) {
		return "", errors.New("путь выходит за пределы дополнения")
	}
	return path, nil
}
func within(root, path string) bool {
	rel, e := filepath.Rel(root, path)
	return e == nil && (rel == "." || filepath.IsLocal(rel))
}
func (p *parser) read(rel string) ([]byte, error) {
	path, e := p.inside(rel)
	if e != nil {
		return nil, e
	}
	info, e := os.Stat(path)
	if e != nil {
		return nil, e
	}
	if !info.Mode().IsRegular() || info.Size() > maxDocument {
		return nil, errors.New("нужен обычный файл до 1 МиБ")
	}
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxDocument))
}
func (p *parser) object(rel string) (map[string]json.RawMessage, error) {
	raw, e := p.read(rel)
	if e != nil {
		return nil, e
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(bytes.TrimPrefix(raw, []byte("\ufeff")), &m) != nil || m == nil {
		return nil, errors.New("нужен объект JSON")
	}
	return m, nil
}
func (p *parser) manifest(rel string) (map[string]json.RawMessage, error) {
	m, e := p.object(rel)
	if os.IsNotExist(e) {
		return nil, nil
	}
	if e != nil {
		return nil, fmt.Errorf("%s: %w", rel, e)
	}
	return m, nil
}

// sources expands a manifest field: a path, an inline object or a list of both.
func sources(raw json.RawMessage) []json.RawMessage {
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) == nil && list != nil {
		return list
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return []json.RawMessage{raw}
}

// documents returns the objects behind a field plus the default file. Claude adds
// the field to the default location, Codex replaces the default with it.
func (p *parser) documents(m map[string]json.RawMessage, field, fallback string, codex bool) []map[string]json.RawMessage {
	raw, set := m[field]
	var out []map[string]json.RawMessage
	seen := map[string]bool{}
	load := func(rel string, explicit bool) {
		path, e := p.inside(rel)
		if e == nil && seen[path] {
			return
		}
		seen[path] = true
		doc, e := p.object(rel)
		if e == nil {
			out = append(out, doc)
		} else if explicit || !os.IsNotExist(e) {
			p.warn("%s: файл %s не прочитан: %v", field, rel, e)
		}
	}
	if !set || !codex {
		load(fallback, false)
	}
	for _, item := range sources(raw) {
		var path string
		var inline map[string]json.RawMessage
		if json.Unmarshal(item, &path) == nil {
			load(path, true)
		} else if json.Unmarshal(item, &inline) == nil && inline != nil {
			out = append(out, inline)
		} else {
			p.warn("поле %s имеет неверный формат", field)
		}
	}
	return out
}

func (p *parser) native(m map[string]json.RawMessage, codex bool) Components {
	c := Components{Format: "claude"}
	if codex {
		c.Format = "codex"
	}
	for _, doc := range p.documents(m, "hooks", "hooks/hooks.json", codex) {
		if wrapped, ok := doc["hooks"]; ok {
			doc = nil
			if json.Unmarshal(wrapped, &doc) != nil {
				p.warn("hooks: неверный формат")
			}
		}
		for _, event := range sortedKeys(doc) {
			if event == "description" || event == "$schema" {
				continue
			}
			c.Hooks = append(c.Hooks, p.nativeHooks(event, doc[event])...)
		}
	}
	names := map[string]bool{}
	for _, doc := range p.documents(m, "mcpServers", ".mcp.json", codex) {
		for _, key := range []string{"mcpServers", "mcp_servers"} {
			if wrapped, ok := doc[key]; ok {
				doc = nil
				if json.Unmarshal(wrapped, &doc) != nil {
					p.warn("mcpServers: неверный формат")
				}
			}
		}
		for _, name := range sortedKeys(doc) {
			if names[name] {
				continue
			}
			names[name] = true
			if s, e := p.nativeServer(name, doc[name]); e != nil {
				p.warn("сервер MCP %s не подключается: %v", name, e)
			} else {
				c.Servers = append(c.Servers, s)
			}
		}
	}
	dirs := []string{}
	raw, set := m["skills"]
	if !set || !codex {
		dirs = append(dirs, "skills")
	}
	for _, item := range sources(raw) {
		var path string
		if json.Unmarshal(item, &path) != nil {
			p.warn("поле skills имеет неверный формат")
			continue
		}
		dirs = append(dirs, path)
	}
	c.Skills = p.skills(dirs, set)
	return c
}

func (p *parser) nativeHooks(event string, raw json.RawMessage) []Hook {
	var groups []struct {
		Matcher string                       `json:"matcher"`
		Hooks   []map[string]json.RawMessage `json:"hooks"`
	}
	if !eventName.MatchString(event) || json.Unmarshal(raw, &groups) != nil {
		p.warn("хуки события %s имеют неверный формат", event)
		return nil
	}
	var out []Hook
	for _, g := range groups {
		if _, e := regexp.Compile(g.Matcher); g.Matcher != "" && g.Matcher != "*" && e != nil {
			p.warn("условие хука %s не разобрано, в Codex он будет запускаться на каждое событие: %s", event, g.Matcher)
		}
		for _, item := range g.Hooks {
			h := Hook{Event: event, Matcher: g.Matcher, Command: text(item["command"])}
			if kind := text(item["type"]); kind != "command" || h.Command == "" {
				p.warn("хук %s типа «%s» не подключается: поддерживаются только команды", event, kind)
				continue
			}
			if raw, ok := item["args"]; ok && json.Unmarshal(raw, &h.Args) != nil {
				p.warn("хук %s не подключается: неверные аргументы", event)
				continue
			}
			json.Unmarshal(item["timeout"], &h.Timeout)
			json.Unmarshal(item["async"], &h.Async)
			for _, key := range []string{"async", "asyncRewake", "if", "once", "statusMessage"} {
				if v, ok := item[key]; ok {
					if h.Extra == nil {
						h.Extra = map[string]json.RawMessage{}
					}
					h.Extra[key] = v
				}
			}
			out = append(out, h)
		}
	}
	return out
}

func (p *parser) nativeServer(name string, raw json.RawMessage) (Server, error) {
	var in struct {
		Type        string            `json:"type"`
		Command     string            `json:"command"`
		Args        []string          `json:"args"`
		Env         map[string]string `json:"env"`
		EnvVars     []string          `json:"env_vars"`
		Cwd         string            `json:"cwd"`
		URL         string            `json:"url"`
		Headers     map[string]string `json:"headers"`
		HTTPHeaders map[string]string `json:"http_headers"`
		EnvHeaders  map[string]string `json:"env_http_headers"`
		Bearer      string            `json:"bearer_token_env_var"`
		Helper      string            `json:"headersHelper"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return Server{}, errors.New("неверный формат")
	}
	s := Server{Name: name, Type: in.Type, Command: in.Command, Args: in.Args, Env: in.Env, EnvVars: in.EnvVars, Cwd: in.Cwd, URL: in.URL, Headers: map[string]string{}}
	for _, headers := range []map[string]string{in.Headers, in.HTTPHeaders} {
		for k, v := range headers {
			s.Headers[k] = v
		}
	}
	for k, v := range in.EnvHeaders {
		s.Headers[k] = "${" + v + "}"
	}
	if in.Bearer != "" {
		s.Headers["Authorization"] = "Bearer ${" + in.Bearer + "}"
	}
	for _, v := range append(append([]string{}, in.EnvVars...), sortedKeys(in.Env)...) {
		if !envName.MatchString(v) {
			return s, errors.New("недопустимое имя переменной окружения")
		}
	}
	if s.Type == "" {
		s.Type = "stdio"
		if s.URL != "" {
			s.Type = "http"
		}
	}
	if s.Type == "streamable-http" || s.Type == "streamable_http" {
		s.Type = "http"
	}
	if in.Helper != "" {
		return s, errors.New("headersHelper не поддерживается")
	}
	return s, checkServer(s)
}

func checkServer(s Server) error {
	if strings.TrimSpace(s.Name) == "" || len(s.Name) > 64 || strings.IndexFunc(s.Name, unicode.IsControl) >= 0 {
		return errors.New("недопустимое имя")
	}
	switch s.Type {
	case "stdio":
		if s.Command == "" {
			return errors.New("нет команды")
		}
	case "http", "sse":
		if s.URL == "" {
			return errors.New("нет адреса")
		}
		// A reference in the address is resolved and checked again at launch.
		if !strings.Contains(s.URL, "${") {
			if e := checkURL(s.URL); e != nil {
				return e
			}
		}
		if s.Type == "sse" && usesReferences(s) {
			return errors.New("ключи для серверов типа sse не поддерживаются")
		}
		for k, v := range s.Headers {
			if !headerName.MatchString(k) || strings.ContainsAny(v, "\r\n\x00") {
				return errors.New("недопустимый заголовок")
			}
		}
	default:
		return fmt.Errorf("тип «%s» не поддерживается", s.Type)
	}
	return nil
}

var headerName = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")

func checkURL(raw string) error {
	u, e := url.Parse(raw)
	if e != nil || u.Host == "" || u.User != nil || u.Fragment != "" || u.Scheme != "https" && u.Scheme != "http" {
		return errors.New("нужен адрес HTTPS без логина и пароля")
	}
	addr, e := netip.ParseAddr(u.Hostname())
	if u.Scheme == "http" && u.Hostname() != "localhost" && (e != nil || !addr.IsLoopback()) {
		return errors.New("адрес HTTP допустим только для этого компьютера")
	}
	return nil
}
func usesReferences(s Server) bool {
	if strings.Contains(s.URL, "${") {
		return true
	}
	for _, v := range s.Headers {
		if strings.Contains(v, "${") {
			return true
		}
	}
	return false
}

// skills reads the direct children of each directory, or the directory itself.
func (p *parser) skills(dirs []string, explicit bool) []Skill {
	var out []Skill
	seen := map[string]bool{}
	add := func(rel string) bool {
		raw, e := p.read(rel + "/SKILL.md")
		if e != nil {
			if !os.IsNotExist(e) {
				p.warn("навык %s не подключается: %v", rel, e)
			}
			return false
		}
		path, e := p.inside(rel)
		if e != nil || seen[path] {
			return true
		}
		seen[path] = true
		rel, _ = filepath.Rel(p.root, path)
		name := filepath.Base(path)
		meta, body := frontmatter(string(raw))
		if !nativeName.MatchString(name) || path == p.root || meta["description"] == "" {
			p.warn("навык %s не подключается: нужны допустимое имя каталога и описание", rel)
			return true
		}
		if _, ok := meta["hooks"]; ok || strings.Contains(body, "!`") {
			p.warn("навык %s сам запускает команды в Claude Code, когда агент его открывает", name)
		}
		if meta["allowed-tools"] != "" {
			p.warn("навык %s разрешает себе инструменты без запроса: %s", name, clip(meta["allowed-tools"], 200))
		}
		out = append(out, Skill{Name: name, Description: clip(clean(meta["description"]), 1024), Path: filepath.ToSlash(rel)})
		return true
	}
	for _, dir := range dirs {
		path, e := p.inside(dir)
		if e != nil {
			if explicit || !os.IsNotExist(e) {
				p.warn("каталог навыков %s не прочитан: %v", dir, e)
			}
			continue
		}
		if add(dir) {
			continue
		}
		entries, e := os.ReadDir(path)
		if e != nil {
			p.warn("каталог навыков %s не прочитан", dir)
			continue
		}
		for _, entry := range entries {
			if !strings.HasPrefix(entry.Name(), ".") {
				add(strings.TrimSuffix(filepath.ToSlash(dir), "/") + "/" + entry.Name())
			}
		}
	}
	return out
}

// ponytail: reads only top-level "key: value" and block scalars, which is all
// SKILL.md needs; use a YAML parser if nested values ever matter.
func frontmatter(doc string) (map[string]string, string) {
	doc = strings.ReplaceAll(strings.TrimPrefix(doc, "\ufeff"), "\r\n", "\n")
	meta := map[string]string{}
	if !strings.HasPrefix(doc, "---\n") {
		return meta, doc
	}
	head, body, ok := strings.Cut(doc[4:], "\n---")
	if !ok {
		return meta, doc
	}
	key := ""
	for _, line := range strings.Split(head, "\n") {
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "- ") {
			if key != "" {
				meta[key] = strings.TrimSpace(meta[key] + " " + strings.TrimSpace(line))
			}
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok || strings.HasPrefix(line, "#") {
			key = ""
			continue
		}
		key, value = strings.TrimSpace(name), strings.TrimSpace(value)
		if strings.HasPrefix(value, "|") || strings.HasPrefix(value, ">") {
			value = ""
		}
		if len(value) > 1 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		meta[key] = value
	}
	return meta, body
}

func closed(m map[string]json.RawMessage, allowed ...string) string {
	for _, k := range sortedKeys(m) {
		if !slices.Contains(allowed, k) {
			return k
		}
	}
	return ""
}

// portable implements the Agent Plugins 1.1.0 failure boundaries: a bad manifest
// rejects the add-on, a bad entry only disables itself.
func (p *parser) portable(m map[string]json.RawMessage) (Components, error) {
	c := Components{Format: "agent-plugins", Portable: true}
	if text(m["$schema"]) != schemaBase+schemaVersion+"/plugin.schema.json" {
		return c, errors.New("поддерживается только Agent Plugins " + schemaVersion)
	}
	name := text(m["name"])
	if !portableName.MatchString(name) || strings.Contains(name, "--") || strings.Contains(name, "..") {
		return c, errors.New("недопустимое имя по стандарту Agent Plugins")
	}
	for _, key := range sortedKeys(m) {
		var s string
		var list []string
		var object map[string]json.RawMessage
		var e error
		switch key {
		case "$schema", "name", "displayName", "version", "description", "homepage", "repository", "license", "privacyPolicyUrl", "termsOfServiceUrl":
			e = strict(m[key], &s)
		case "keywords":
			e = strict(m[key], &list)
		case "extensions":
			e = strict(m[key], &object)
			for _, v := range object {
				var inner map[string]json.RawMessage
				e = errors.Join(e, strict(v, &inner))
			}
		case "author":
			if e = strict(m[key], &object); e == nil && closed(object, "name", "email", "url") != "" {
				e = errors.New("лишнее поле")
			}
			for _, v := range object {
				e = errors.Join(e, strict(v, &s))
			}
		default:
			p.warn("plugin.json: неизвестное поле %s пропущено", key)
		}
		if e != nil {
			return c, fmt.Errorf("поле %s имеет неверный формат", key)
		}
	}
	if servers := p.component("mcp.json", "mcp.schema.json", "mcpServers"); servers != nil {
		for _, name := range sortedKeys(servers) {
			s, e := p.portableServer(name, servers[name])
			if e != nil {
				p.warn("сервер MCP %s не подключается: %v", name, e)
				continue
			}
			c.Servers = append(c.Servers, s)
		}
	}
	if hooks := p.component("hooks.json", "hooks.schema.json", "hooks"); hooks != nil {
		for _, event := range sortedKeys(hooks) {
			var handlers []map[string]json.RawMessage
			if !slices.Contains(portableEvents, event) || json.Unmarshal(hooks[event], &handlers) != nil || len(handlers) == 0 {
				p.warn("хуки события %s пропущены: неизвестное событие или пустой список", event)
				continue
			}
			for _, item := range handlers {
				h := Hook{Event: event, Command: text(item["command"]), Args: []string{}}
				bad := closed(item, "command", "args", "extensions") != "" || badExtensions(item)
				if raw, ok := item["args"]; ok && strict(raw, &h.Args) != nil {
					bad = true
				}
				if e := p.token(h.Command); bad || e != nil {
					p.warn("хук %s не подключается: неверный формат или путь команды", event)
					continue
				}
				c.Hooks = append(c.Hooks, h)
			}
		}
	}
	c.Skills = p.skills([]string{"skills"}, false)
	return c, nil
}
func badExtensions(m map[string]json.RawMessage) bool {
	raw, ok := m["extensions"]
	var object map[string]json.RawMessage
	return ok && strict(raw, &object) != nil
}
func (p *parser) component(file, schema, field string) map[string]json.RawMessage {
	doc, e := p.object(file)
	if os.IsNotExist(e) {
		return nil
	}
	var out map[string]json.RawMessage
	if e != nil || closed(doc, "$schema", field) != "" || text(doc["$schema"]) != schemaBase+schemaVersion+"/"+schema || strict(doc[field], &out) != nil {
		p.warn("%s пропущен: файл не соответствует Agent Plugins %s", file, schemaVersion)
		return nil
	}
	return out
}

// token accepts one executable: a bare name or "./path" inside the add-on.
func (p *parser) token(command string) error {
	if strings.HasPrefix(command, "./") {
		_, e := p.inside(command)
		return e
	}
	if command == "" || strings.ContainsAny(command, "/\\\x00") {
		return errors.New("команда должна быть именем или путём с ./ внутри дополнения")
	}
	return nil
}
func (p *parser) portableServer(name string, raw json.RawMessage) (Server, error) {
	var m map[string]json.RawMessage
	s := Server{Name: name}
	if strict(raw, &m) != nil || badExtensions(m) {
		return s, errors.New("неверный формат")
	}
	s.Type = text(m["type"])
	fields := []string{"type", "extensions", "command", "args", "env", "cwd"}
	if s.Type != "stdio" {
		fields = []string{"type", "extensions", "url", "headers"}
	}
	if k := closed(m, fields...); k != "" {
		return s, fmt.Errorf("лишнее поле %s", k)
	}
	for key, target := range map[string]any{"command": &s.Command, "args": &s.Args, "env": &s.Env, "cwd": &s.Cwd, "url": &s.URL, "headers": &s.Headers} {
		if raw, ok := m[key]; ok && strict(raw, target) != nil {
			return s, fmt.Errorf("неверное поле %s", key)
		}
	}
	if s.Type == "streamable-http" {
		s.Type = "http"
	} else if s.Type == "http" {
		return s, errors.New("тип «http» не поддерживается")
	}
	if s.Type == "stdio" {
		if e := p.token(s.Command); e != nil {
			return s, e
		}
		for k := range s.Env {
			if k == "PLUGIN_ROOT" || k == "PLUGIN_DATA" || !envName.MatchString(k) {
				return s, errors.New("недопустимая переменная окружения " + k)
			}
		}
		if _, ok := m["cwd"]; ok {
			root := s.Cwd == "${PLUGIN_ROOT}" || strings.HasPrefix(s.Cwd, "${PLUGIN_ROOT}/")
			data := s.Cwd == "${PLUGIN_DATA}" || strings.HasPrefix(s.Cwd, "${PLUGIN_DATA}/")
			if !strings.HasPrefix(s.Cwd, "./") && !root && !data {
				return s, errors.New("неверный cwd")
			}
			if !data {
				if _, e := p.inside("./" + strings.TrimPrefix(strings.TrimPrefix(s.Cwd, "${PLUGIN_ROOT}"), "/")); e != nil {
					return s, errors.New("неверный cwd")
				}
			} else if !filepath.IsLocal("x"+strings.TrimPrefix(s.Cwd, "${PLUGIN_DATA}")) || strings.Contains(s.Cwd, "..") {
				return s, errors.New("неверный cwd")
			}
		}
	}
	lower := map[string]bool{}
	for k := range s.Headers {
		if lower[strings.ToLower(k)] {
			return s, errors.New("повторяющийся заголовок")
		}
		lower[strings.ToLower(k)] = true
	}
	return s, checkServer(s)
}

// Parts of Claude plugins that AgentProxy does not connect are named, not dropped silently.
func (p *parser) unsupported(m map[string]json.RawMessage) {
	if m == nil {
		return
	}
	var found []string
	for _, item := range [][2]string{{"commands", "commands"}, {"agents", "agents"}, {"lspServers", ".lsp.json"}, {"outputStyles", "output-styles"}, {"monitors", "monitors"}, {"channels", ""}, {"", "bin"}, {"", "workflows"}, {"", "settings.json"}} {
		_, set := m[item[0]]
		_, e := os.Lstat(filepath.Join(p.root, item[1]))
		if set || item[1] != "" && e == nil {
			found = append(found, cmpOr(item[0], item[1]))
		}
	}
	if len(found) > 0 {
		p.warn("AgentProxy не подключает эти части дополнения: %s", strings.Join(found, ", "))
	}
}
func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// keys lists the values the user has to provide: declared options and ${VAR} references.
func (p *parser) keys(claude map[string]json.RawMessage) {
	found := map[string]Key{}
	var config map[string]struct {
		Description string `json:"description"`
		Title       string `json:"title"`
		Sensitive   bool   `json:"sensitive"`
		Required    bool   `json:"required"`
	}
	json.Unmarshal(claude["userConfig"], &config)
	for name, item := range config {
		if envName.MatchString(name) {
			found[name] = Key{Name: name, Description: clip(clean(cmpOr(item.Description, item.Title)), 200), Required: item.Required, Secret: item.Sensitive}
		}
	}
	add := func(name string, required bool) {
		name = strings.TrimPrefix(name, "user_config.")
		if k, ok := found[name]; ok {
			k.Required = k.Required || required
			found[name] = k
		} else if envName.MatchString(name) && !slices.Contains(ambient, name) {
			found[name] = Key{Name: name, Required: required, Secret: true}
		}
	}
	for _, c := range []Components{p.spec.Claude, p.spec.Codex} {
		if c.Portable {
			continue
		}
		for _, s := range c.Servers {
			texts := append([]string{s.URL, s.Command, s.Cwd}, s.Args...)
			for _, m := range []map[string]string{s.Env, s.Headers} {
				for _, v := range m {
					texts = append(texts, v)
				}
			}
			for _, v := range texts {
				for _, match := range reference.FindAllStringSubmatch(v, -1) {
					add(match[1], match[2] == "")
				}
			}
			for _, v := range s.EnvVars {
				add(v, false)
			}
			for _, v := range append([]string{s.Command}, s.Args...) {
				for _, match := range reference.FindAllStringSubmatch(v, -1) {
					if name := strings.TrimPrefix(match[1], "user_config."); found[name].Secret {
						p.warn("сервер MCP %s не запустится с ключом %s: он передаёт его в аргументах процесса, где ключ видят другие программы", s.Name, name)
					}
				}
			}
		}
	}
	for _, name := range sortedKeys(found) {
		p.spec.Keys = append(p.spec.Keys, found[name])
	}
}

// Component is one thing the add-on would run or load, for interfaces that lay
// it out themselves. Fact is the same thing as one line of Facts.
type Component struct {
	Kind     string   `json:"kind"` // hook, mcp, skill
	Title    string   `json:"title"`
	Detail   string   `json:"detail,omitempty"`
	Agents   []string `json:"agents"`
	Unpinned bool     `json:"unpinned,omitempty"` // runs code that the commit does not pin
	Fact     string   `json:"fact"`
}

func (s Spec) Components() []Component {
	out := []Component{}
	label := map[string]string{"hook": "хук ", "mcp": "сервер MCP ", "skill": "навык "}
	for _, side := range []struct {
		agent string
		c     Components
	}{{"claude", s.Claude}, {"codex", s.Codex}} {
		add := func(kind, title, detail, executed string) {
			c := Component{Kind: kind, Title: clean(title), Detail: clean(detail), Unpinned: unpinned.MatchString(executed)}
			c.Fact = label[kind] + c.Title + ": " + c.Detail
			if c.Unpinned {
				c.Fact += " — " + unpinnedMark
			}
			i := slices.IndexFunc(out, func(o Component) bool { return o.Kind == kind && o.Fact == c.Fact })
			if i < 0 {
				i, out = len(out), append(out, c)
			}
			if !slices.Contains(out[i].Agents, side.agent) {
				out[i].Agents = append(out[i].Agents, side.agent)
			}
		}
		for _, h := range side.c.Hooks {
			command := strings.Join(append([]string{h.Command}, h.Args...), " ")
			title := h.Event
			if h.Matcher != "" {
				title += " [" + h.Matcher + "]"
			}
			add("hook", title, command, command)
		}
		for _, m := range side.c.Servers {
			if m.Type == "stdio" {
				command := strings.Join(append([]string{m.Command}, m.Args...), " ")
				line := command
				for _, k := range sortedKeys(m.Env) {
					line += " " + k + "=" + m.Env[k]
				}
				if m.Cwd != "" {
					line += " (каталог " + m.Cwd + ")"
				}
				add("mcp", m.Name, line, command)
				continue
			}
			line := m.URL
			for _, k := range sortedKeys(m.Headers) {
				line += " " + k + ": " + m.Headers[k]
			}
			add("mcp", m.Name, line, "")
		}
		for _, k := range side.c.Skills {
			add("skill", k.Name, k.Description, "")
		}
	}
	for i := range out {
		out[i].Fact = "[" + strings.Join(out[i].Agents, ", ") + "] " + out[i].Fact
	}
	return out
}

// Facts lists everything the add-on would run, one line each, safe for a terminal.
func (s Spec) Facts() []string {
	var out []string
	for _, c := range s.Components() {
		out = append(out, c.Fact)
	}
	return out
}

func strict(raw json.RawMessage, v any) error {
	if len(raw) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return errors.New("нет значения")
	}
	return json.Unmarshal(raw, v)
}
func text(raw json.RawMessage) string {
	var s string
	json.Unmarshal(raw, &s)
	return s
}
func clip(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// clean keeps untrusted text from driving the terminal or hiding what it says.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || r == '\r' {
			return ' '
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == unicode.ReplacementChar {
			return '�'
		}
		return r
	}, s)
}
func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
