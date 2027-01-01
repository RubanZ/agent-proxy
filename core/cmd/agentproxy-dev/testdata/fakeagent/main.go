// A synthetic agent, hook and MCP server for add-on tests, never a real CLI.
package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

type record struct {
	Args  []string          `json:"args"`
	Env   []string          `json:"env"`
	Hooks map[string]string `json:"hooks"`
	MCP   map[string]string `json:"mcp"`
	Files string            `json:"files"`
	Run   string            `json:"run"`
}

func check(e error) {
	if e != nil {
		fmt.Fprintln(os.Stderr, "fake:", e)
		os.Exit(9)
	}
}

func main() {
	args := os.Args[1:]
	switch {
	case len(args) > 0 && args[0] == "hook":
		// Runs as an add-on hook: shows what the add-on process can see.
		in, _ := io.ReadAll(os.Stdin)
		out, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{"hookEventName": "SessionStart",
			"additionalContext": fmt.Sprintf("hook args=%q token=%q launch=%q stdin=%s", os.Args[1:], os.Getenv("DEMO_TOKEN"), os.Getenv("AGENTPROXY_ADDON_TOKEN"), in)}})
		os.Stdout.Write(out)
	case len(args) == 2 && args[0] == "late":
		time.Sleep(time.Second)
		in, _ := io.ReadAll(os.Stdin)
		check(os.WriteFile(args[1], append(in, os.Getenv("DEMO_TOKEN")...), 0600))
	case len(args) > 0 && args[0] == "fail":
		fmt.Fprintln(os.Stderr, "synthetic failure")
		os.Exit(3)
	case len(args) > 0 && args[0] == "mcp":
		scan := bufio.NewScanner(os.Stdin)
		for scan.Scan() {
			fmt.Printf("args=%q token=%q launch=%q proxy=%v got=%s\n", os.Args[1:], os.Getenv("SERVER_TOKEN"), os.Getenv("AGENTPROXY_ADDON_TOKEN"), os.Getenv("HTTPS_PROXY") != "", scan.Text())
		}
	case slices.Contains(args, "features"):
		fmt.Println("shell_tool  stable  true\nhooks  stable  true\nmemories  stable  false")
	case slices.Contains(args, "--safe-mode") || slices.Contains(args, "--output-schema"):
		writer(args)
	case slices.Contains(args, "app-server"):
		appServer(args)
	default:
		agent(args)
	}
}

// writer is the separate agent of memory. FAKE_WRITER holds a file for every run.
func writer(args []string) {
	in, _ := io.ReadAll(os.Stdin)
	raw, _ := json.Marshal(map[string]any{"args": args, "env": os.Environ(), "input": string(in)})
	check(os.WriteFile(filepath.Join(os.Getenv("FAKE_WRITER"), fmt.Sprintf("%d.json", time.Now().UnixNano())), raw, 0600))
	switch os.Getenv("FAKE_WRITER_MODE") {
	case "login":
		fmt.Fprintln(os.Stderr, "Not logged in. Please run /login. SECRETOUTPUT")
		os.Exit(1)
	case "hang":
		time.Sleep(time.Minute)
	}
	answer := `{"notes":[{"title":"Заметка отдельного агента","text":"Нужен уникальный индекс.","keywords":["вебхук"]}]}`
	text, _ := json.Marshal(answer)
	if slices.Contains(args, "--safe-mode") {
		fmt.Printf(`{"type":"result","is_error":false,"result":"","structured_output":%s}`+"\n", answer)
		return
	}
	if os.Getenv("FAKE_WRITER_MODE") == "tool" {
		fmt.Println(`{"type":"item.completed","item":{"type":"command_execution","command":"id"}}`)
	}
	fmt.Printf(`{"type":"item.completed","item":{"type":"agent_message","text":%s}}`+"\n", text)
}

var codexHook = regexp.MustCompile(`hooks\.(\w+)=\[\{hooks=\[\{type="command",command=("(?:[^"\\]|\\.)*")`)

func codexHooks(args []string) map[string]string {
	out := map[string]string{}
	for _, a := range args {
		if m := codexHook.FindStringSubmatch(a); m != nil {
			var command string
			check(json.Unmarshal([]byte(m[2]), &command))
			out[m[1]] = command
		}
	}
	return out
}
func hash(event, command string) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(event+command)))
}
func appServer(args []string) {
	if os.Getenv("DEMO_TOKEN")+os.Getenv("OPENAI_API_KEY") != "" {
		check(fmt.Errorf("the probe inherited the user's environment"))
	}
	scan := bufio.NewScanner(os.Stdin)
	for scan.Scan() {
		var m struct {
			ID     int
			Method string
		}
		json.Unmarshal(scan.Bytes(), &m)
		switch m.Method {
		case "initialize":
			fmt.Println(`{"id":1,"result":{}}`)
		case "hooks/list":
			var hooks []map[string]string
			for event, command := range codexHooks(args) {
				hooks = append(hooks, map[string]string{"key": "/<session-flags>/config.toml:" + event + ":0:0", "command": command, "currentHash": hash(event, command)})
			}
			raw, _ := json.Marshal(map[string]any{"id": 2, "result": map[string]any{"data": []any{map[string]any{"hooks": hooks}}}})
			fmt.Println(string(raw))
		}
	}
}

// shell splits the quoted commands that AgentProxy generates.
func shell(command, stdin string) string {
	quote := command[:1]
	path, rest, _ := strings.Cut(command[1:], quote)
	c := exec.Command(filepath.FromSlash(path), strings.Fields(rest)...)
	return run(c, stdin)
}
func run(c *exec.Cmd, stdin string) string {
	c.Stdin = strings.NewReader(stdin)
	var errs bytes.Buffer
	c.Stderr = &errs
	out, e := c.Output()
	if e != nil {
		return fmt.Sprintf("%s [%v] %s", out, e, errs.String())
	}
	return string(out)
}
func remote(address, token string) string {
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{}}
	call := os.Getenv("FAKE_MCP")
	if call == "" {
		call = "ping"
	}
	r, e := http.NewRequest("POST", address, strings.NewReader(call))
	check(e)
	r.Header.Set("Authorization", "Bearer "+token)
	resp, e := client.Do(r)
	if e != nil {
		return e.Error()
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return fmt.Sprintf("%d %s", resp.StatusCode, raw)
}

func agent(args []string) {
	r := record{Args: args, Env: os.Environ(), Hooks: map[string]string{}, MCP: map[string]string{}}
	prompt, _ := json.Marshal(os.Getenv("FAKE_PROMPT"))
	journal, _ := json.Marshal(os.Getenv("FAKE_JOURNAL"))
	event := `{"hook_event_name":"SessionStart","session_id":"s` + os.Getenv("FAKE_SESSION") + `","transcript_path":` + string(journal) + `,"cwd":"/","source":"startup","prompt":` + string(prompt) + `}`
	for event1, command := range codexHooks(args) {
		joined := strings.Join(args, "\n")
		if !strings.Contains(joined, hash(event1, command)) {
			r.Hooks[event1] = "untrusted"
			continue
		}
		r.Hooks[event1] = shell(command, event)
	}
	server := regexp.MustCompile(`^mcp_servers\.([\w-]+)=\{command=("(?:[^"\\]|\\.)*"),args=(\[.*?\]),env_vars=(\[.*?\])\}$`)
	web := regexp.MustCompile(`^mcp_servers\.([\w-]+)=\{url="(.*?)",bearer_token_env_var="(.*?)"\}$`)
	for i, a := range args {
		if m := server.FindStringSubmatch(a); m != nil {
			var command string
			var list, vars []string
			check(json.Unmarshal([]byte(m[2]), &command))
			check(json.Unmarshal([]byte(m[3]), &list))
			check(json.Unmarshal([]byte(m[4]), &vars))
			c := exec.Command(command, list...)
			c.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "SYSTEMROOT=" + os.Getenv("SYSTEMROOT"), "TEMP=" + os.Getenv("TEMP")}
			for _, name := range vars {
				if v, ok := os.LookupEnv(name); ok {
					c.Env = append(c.Env, name+"="+v)
				}
			}
			r.MCP[m[1]] = run(c, "hello\n")
		}
		if m := web.FindStringSubmatch(a); m != nil {
			r.MCP[m[1]] = remote(m[2], os.Getenv(m[3]))
		}
		if a == "--plugin-dir" {
			claude(&r, args[i+1], event)
		}
	}
	// A command that the agent runs in its own shell.
	if raw := os.Getenv("FAKE_RUN"); raw != "" {
		var command []string
		check(json.Unmarshal([]byte(raw), &command))
		r.Run = run(exec.Command(command[0], command[1:]...), "")
	}
	// A background hook outlives the event, not the session.
	for i := 0; os.Getenv("FAKE_WAIT") != "" && i < 200; i++ {
		if info, e := os.Stat(os.Getenv("FAKE_WAIT")); e == nil && info.Size() > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	raw, e := json.Marshal(r)
	check(e)
	check(os.WriteFile(os.Getenv("FAKE_OUT"), raw, 0600))
	os.Exit(4) // the agent's own exit code must survive
}

func claude(r *record, dir, event string) {
	check(filepath.Walk(dir, func(path string, info os.FileInfo, e error) error {
		if e == nil && !info.IsDir() {
			raw, _ := os.ReadFile(path)
			r.Files += path + "\n" + string(raw) + "\n"
		}
		return e
	}))
	var hooks struct {
		Hooks map[string][]struct{ Hooks []struct{ Command string } }
	}
	raw, e := os.ReadFile(filepath.Join(dir, "hooks", "hooks.json"))
	check(e)
	check(json.Unmarshal(raw, &hooks))
	for name, groups := range hooks.Hooks {
		for _, g := range groups {
			for _, h := range g.Hooks {
				r.Hooks[name] += shell(h.Command, event)
			}
		}
	}
	var servers struct {
		MCPServers map[string]struct {
			Command, URL string
			Args         []string
			Env, Headers map[string]string
		} `json:"mcpServers"`
	}
	raw, e = os.ReadFile(filepath.Join(dir, ".mcp.json"))
	check(e)
	check(json.Unmarshal(raw, &servers))
	for name, s := range servers.MCPServers {
		if s.URL != "" {
			r.MCP[name] = remote(os.ExpandEnv(s.URL), strings.TrimPrefix(os.ExpandEnv(s.Headers["Authorization"]), "Bearer "))
			continue
		}
		c := exec.Command(s.Command, s.Args...)
		c.Env = os.Environ()
		for k, v := range s.Env {
			c.Env = append(c.Env, k+"="+os.ExpandEnv(v))
		}
		r.MCP[name] = run(c, "hello\n")
	}
}
