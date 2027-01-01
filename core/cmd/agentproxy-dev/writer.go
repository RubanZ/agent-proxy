package main

import (
	"agentproxy.dev/core/internal/memory"
	"agentproxy.dev/core/internal/platform"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

// The separate agent of memory: one run without tools, add-ons and memory.

var writerSelf = os.Executable // tests run a built program instead

const maxWriterOutput = 4 << 20

var agentNames = map[string]string{"claude": "Claude Code", "codex": "Codex"}
var providers = map[string]string{"claude": "Anthropic", "codex": "OpenAI"}

func (s *Service) runWriter(ctx context.Context, task memory.WriterTask) (string, error) {
	name := agentNames[task.Agent]
	config, _ := s.store.ConfigSnapshot()
	for _, a := range config.Agents {
		// Other systems have no guarded mode; there the user has chosen "api" himself.
		if a.ID == task.Agent && runtime.GOOS == "darwin" && a.Mode != "guarded" {
			return "", fmt.Errorf("для %s выключен Sandbox, а отдельный агент работает только в нём", name)
		}
	}
	work, e := os.MkdirTemp("", "agentproxy-notes-") // empty: no project files and settings
	if e != nil {
		return "", errors.New("не удалось создать временную папку")
	}
	defer os.RemoveAll(work)
	if task.Agent == "claude" {
		args := []string{"-p", "--safe-mode", "--strict-mcp-config", "--disable-slash-commands", "--tools", "", "--no-session-persistence",
			"--output-format", "json", "--json-schema", memory.WriterSchema, "--system-prompt", task.Instructions}
		if task.Model != "" {
			args = append(args, "--model", task.Model)
		}
		out, e := s.writerProcess(ctx, task.Agent, work, args, task.Input)
		if e != nil {
			return "", e
		}
		return claudeAnswer(out)
	}
	args, e := codexDefaults()
	if e != nil {
		return "", e
	}
	features, e := s.writerProcess(ctx, task.Agent, work, []string{"features", "list"}, "")
	if e != nil {
		return "", e
	}
	schema := filepath.Join(work, "schema.json")
	if os.WriteFile(schema, []byte(memory.WriterSchema), 0600) != nil {
		return "", errors.New("не удалось создать временный файл")
	}
	args = append([]string{"exec", "--ephemeral", "--ignore-user-config", "--ignore-rules", "--skip-git-repo-check", "-s", "read-only", "--json", "--output-schema", schema}, args...)
	args = append(args, "-c", `approval_policy="never"`, "-c", `web_search="disabled"`, "-c", "agents.enabled=false", "-c", `model_reasoning_effort="low"`)
	args = append(args, codexToolsOff(features)...)
	if task.Model != "" {
		args = append(args, "-m", task.Model)
	}
	out, e := s.writerProcess(ctx, task.Agent, work, append(args, "-"), task.Instructions+"\n\nThe input:\n"+task.Input)
	if e != nil {
		return "", e
	}
	return codexAnswer(out)
}

// writerProcess goes through the usual launch, so the route and Sandbox are the same.
func (s *Service) writerProcess(ctx context.Context, agent, work string, args []string, input string) ([]byte, error) {
	self, e := writerSelf()
	if e != nil {
		return nil, e
	}
	c := exec.CommandContext(ctx, self, append([]string{"--data-dir", s.store.Directory(), "run", agent, "--no-addons", "--"}, args...)...)
	c.Dir, c.Env = work, writerEnvironment(os.Environ())
	c.Stdin = strings.NewReader(input)
	var out, errs limitedBuffer
	c.Stdout, c.Stderr = &out, &errs
	stop := platform.OwnTree(c)
	e = c.Run()
	stop()
	if e != nil {
		return nil, writerFailure(agent, append(out.Bytes(), errs.Bytes()...))
	}
	return out.Bytes(), nil
}

type limitedBuffer struct{ bytes.Buffer }

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.Buffer.Write(p[:min(len(p), maxWriterOutput-b.Len())])
	return len(p), nil
}

// customVariables choose another provider, account or profile.
var customVariables = regexp.MustCompile(`^(ANTHROPIC_|OPENAI_|CLAUDE_CODE_USE_|CLAUDE_CONFIG_DIR$|CODEX_HOME$)`)

// writerEnvironment leaves the default account of the agent: the service may have been
// started from a terminal with other keys.
func writerEnvironment(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(item string) bool {
		name, _, _ := strings.Cut(strings.ToUpper(item), "=")
		return customVariables.MatchString(name) || name == "CLAUDECODE" || strings.HasPrefix(name, "AGENTPROXY_ADDON")
	})
}

var customSettings = regexp.MustCompile(`(?i)model_provider|base_url|CLAUDE_CODE_USE_`)

// customProvider tells whether a session may use another provider than the agent does
// by default. Then the separate agent needs the same consent as for another agent.
func customProvider(args []string, folders ...string) bool {
	for _, item := range os.Environ() {
		name, value, _ := strings.Cut(item, "=")
		if value != "" && customVariables.MatchString(strings.ToUpper(name)) && !strings.Contains(strings.ToUpper(name), "MODEL") {
			return true
		}
	}
	for _, a := range args {
		if a == "--" {
			break
		}
		name, _, _ := strings.Cut(a, "=")
		if slices.Contains([]string{"--settings", "--oss", "--local-provider", "--profile"}, name) || customSettings.MatchString(a) {
			return true
		}
	}
	for _, folder := range folders {
		for _, file := range []string{".claude/settings.json", ".claude/settings.local.json", ".codex/config.toml"} {
			if raw, e := os.ReadFile(filepath.Join(folder, filepath.FromSlash(file))); folder != "" && e == nil && customSettings.Match(raw) {
				return true
			}
		}
	}
	return false
}

var (
	codexProvider = regexp.MustCompile(`(?m)^[ \t]*(model_provider|openai_base_url|chatgpt_base_url|profile)[ \t]*=`)
	codexLogin    = regexp.MustCompile(`(?m)^[ \t]*cli_auth_credentials_store[ \t]*=[ \t]*["'](\w+)["']`)
)

// codexDefaults looks at the settings that the run ignores: MCP servers and hooks must
// not start, but another provider must not be replaced with OpenAI silently.
func codexDefaults() ([]string, error) {
	home, _ := os.UserHomeDir()
	raw, _ := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	top, _, _ := strings.Cut("\n"+string(raw), "\n[")
	if codexProvider.MatchString(top) {
		return nil, errors.New("в настройках Codex выбран свой провайдер или профиль, отдельный агент с ними не работает")
	}
	if m := codexLogin.FindStringSubmatch(top); m != nil {
		return []string{"-c", `cli_auth_credentials_store="` + m[1] + `"`}, nil
	}
	return nil, nil
}

// codexTools are features that give tools or start something. Codex refuses names it
// does not know, so the list is checked against its own.
var codexTools = strings.Fields("shell_tool unified_exec unified_exec_tty apps plugins remote_plugin hooks memories multi_agent goals image_generation browser_use browser_use_external computer_use in_app_browser tool_suggest sleep_tool view_image code_mode_host")

func codexToolsOff(list []byte) []string {
	var out []string
	for _, line := range strings.Split(string(list), "\n") {
		f := strings.Fields(line)
		if len(f) > 1 && f[len(f)-1] == "true" && slices.Contains(codexTools, f[0]) {
			out = append(out, "--disable", f[0])
		}
	}
	return out
}

func claudeAnswer(out []byte) (string, error) {
	type result struct {
		Type    string          `json:"type"`
		Failed  bool            `json:"is_error"`
		Result  string          `json:"result"`
		Checked json.RawMessage `json:"structured_output"`
	}
	var r result
	var all []result // with "verbose" in the user's settings
	if json.Unmarshal(out, &all) == nil && len(all) > 0 {
		r = all[len(all)-1]
	} else if json.Unmarshal(out, &r) != nil {
		return "", errors.New("ответ Claude Code не разобран")
	}
	if r.Failed || r.Type != "result" {
		return "", writerFailure("claude", out)
	}
	if len(r.Checked) > 0 && string(r.Checked) != "null" {
		return string(r.Checked), nil
	}
	return r.Result, nil
}

// codexAnswer refuses the answer of an agent that used a tool: the conversation may
// have told it to.
func codexAnswer(out []byte) (string, error) {
	answer := ""
	for _, line := range bytes.Split(out, []byte("\n")) {
		var e struct {
			Type string `json:"type"`
			Item struct{ Type, Text string }
		}
		if json.Unmarshal(line, &e) != nil {
			continue
		}
		switch {
		case e.Type == "turn.failed":
			return "", writerFailure("codex", out)
		case !strings.HasPrefix(e.Type, "item."), e.Item.Type == "reasoning", e.Item.Type == "error":
		case e.Item.Type == "agent_message":
			answer = e.Item.Text
		default:
			return "", errors.New("отдельный агент попытался вызвать инструмент, его ответ отброшен")
		}
	}
	return answer, nil
}

// writerFailure names a known reason. The output itself is never shown: it may repeat
// the conversation.
func writerFailure(agent string, out []byte) error {
	name := agentNames[agent]
	text := strings.ToLower(string(out))
	for _, known := range []struct{ pattern, reason string }{
		{`not logged in|/login|codex login|\b401\b|unauthorized|invalid api key|authentication_error`, name + ": вход не выполнен"},
		{`usage limit|rate.?limit|hit your limit|limit reached|\b429\b|quota|credit balance`, name + ": исчерпан лимит провайдера"},
		{`unknown option|unexpected argument|unknown feature|unknown configuration field|unrecognized subcommand`, name + ": эта версия не умеет работать без инструментов, обновите её"},
		{`model.{0,80}(not found|not exist|not supported|no access|not have access)|invalid model`, name + ": модель недоступна"},
		{`connection refused|econnrefused|unable to connect|stream disconnected|timed out|маршрут`, name + ": нет связи с провайдером"},
	} {
		if regexp.MustCompile(known.pattern).MatchString(text) {
			return errors.New(known.reason)
		}
	}
	return errors.New(name + " завершился с ошибкой; проверьте, запускается ли он через AgentProxy")
}

// writerConsent is what the user must know before the first run.
func writerConsent(agent string) error {
	other := map[string]string{"claude": "codex", "codex": "claude"}[agent]
	return fmt.Errorf(`после каждой сессии её переписка (ваши сообщения и ответы агента) уйдёт в %[1]s, то есть провайдеру %[2]s. Найденные секреты скрываются, но распознаются не все. Запуски расходуют лимиты вашей подписки %[1]s.

Выберите, какие сессии он читает:
  --sessions own   только сессии %[1]s. Заметки о сессиях %[3]s пишет сам %[3]s
  --sessions all   и сессии %[3]s, и сессии со своим адресом провайдера. Вы соглашаетесь отправлять их переписку в %[2]s`, agentNames[agent], providers[agent], agentNames[other])
}

func writerFlags(action string, last func(string) string, limit int) (*memory.WriterSettings, error) {
	if action != "writer-on" {
		return &memory.WriterSettings{}, nil
	}
	w := &memory.WriterSettings{Agent: last("--agent"), Model: last("--model"), Limit: limit}
	if agentNames[w.Agent] == "" {
		return nil, errors.New("укажите агента: --agent claude или --agent codex")
	}
	switch last("--sessions") {
	case "own":
	case "all":
		w.OtherProviders = true
	default:
		return nil, writerConsent(w.Agent)
	}
	if w.Model == "" && w.Agent == "claude" {
		w.Model = "haiku" // enough for notes, and the cheapest
	}
	return w, nil
}
