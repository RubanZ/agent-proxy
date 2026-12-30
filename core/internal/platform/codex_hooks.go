package platform

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"
)

// CodexHook identifies a hook the way Codex records its confirmation.
type CodexHook struct {
	Key     string `json:"key"`
	Hash    string `json:"currentHash"`
	Command string `json:"command"`
}

// ErrCodexHooksUnsupported: Codex accepts the settings but cannot list hooks, so the
// user has to confirm them with /hooks.
var ErrCodexHooksUnsupported = errors.New("эта версия Codex не отдаёт список хуков")

// CodexSession reports whether the arguments start an agent session, as opposed to
// a management command, help or a remote server.
func CodexSession(args []string) bool {
	command := ""
	for i := 0; i < len(args) && args[i] != "--"; i++ {
		key, _, inline := strings.Cut(args[i], "=")
		if slices.Contains([]string{"--remote", "--cloud", "--help", "-h", "--version", "-V"}, key) {
			return false
		}
		if !strings.HasPrefix(key, "-") {
			if command == "" {
				command = args[i]
			}
			continue
		}
		if (key == "-i" || key == "--image") && !inline {
			for i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
			}
		} else if codexValueFlags[key] && !inline {
			i++
		}
	}
	return !codexCommands[command] || slices.Contains([]string{"exec", "e", "review"}, command)
}

// CodexHooks asks `codex app-server` for keys and hashes of the hooks in args. Like
// the compatibility probe it never sees the user's profile, project or credentials.
func CodexHooks(path string, args []string) ([]CodexHook, error) {
	home, e := os.MkdirTemp("", "agentproxy-codex-hooks-")
	if e != nil {
		return nil, e
	}
	defer os.RemoveAll(home)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	args = append(slices.Clone(args), "app-server")
	c := exec.CommandContext(ctx, path, args...)
	if runtime.GOOS == "darwin" {
		guarded, e := GuardCommand(GuardProfile(1), path, args)
		if e != nil {
			return nil, e
		}
		c = exec.CommandContext(ctx, guarded.Path, guarded.Args[1:]...)
	}
	c.WaitDelay = 250 * time.Millisecond
	c.Dir = home
	c.Env = []string{"PATH=" + DiscoveryPath(os.Getenv("PATH")), "HOME=" + home, "USERPROFILE=" + home, "CODEX_HOME=" + home, "TMPDIR=" + home, "TEMP=" + home, "TMP=" + home, "SYSTEMROOT=" + os.Getenv("SYSTEMROOT"), "LANG=C", "NO_UPDATE_NOTIFIER=1", "DISABLE_AUTOUPDATER=1"}
	// Without Sandbox a closed port keeps the probe from reaching the network directly.
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		c.Env = append(c.Env, key+"=http://127.0.0.1:1")
	}
	c.Stderr = io.Discard
	in, e := c.StdinPipe()
	if e != nil {
		return nil, e
	}
	out, e := c.StdoutPipe()
	if e != nil {
		return nil, e
	}
	if e = c.Start(); e != nil {
		return nil, e
	}
	defer func() { cancel(); c.Wait() }()
	enc, dec := json.NewEncoder(in), json.NewDecoder(io.LimitReader(out, 8<<20))
	type reply struct {
		ID     int             `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	wait := func(id int) (reply, error) {
		for {
			var r reply
			if e := dec.Decode(&r); e != nil {
				return r, errors.New("Codex не принял настройку хуков")
			}
			if r.ID == id && (r.Result != nil || r.Error != nil) {
				return r, nil
			}
		}
	}
	enc.Encode(map[string]any{"id": 1, "method": "initialize", "params": map[string]any{"clientInfo": map[string]string{"name": "agentproxy", "version": "1"}}})
	if _, e = wait(1); e != nil {
		return nil, e
	}
	enc.Encode(map[string]any{"method": "initialized"})
	enc.Encode(map[string]any{"id": 2, "method": "hooks/list", "params": map[string]any{"cwds": []string{home}}})
	r, e := wait(2)
	if e != nil {
		return nil, e
	}
	var list struct {
		Data []struct {
			Hooks []CodexHook `json:"hooks"`
		} `json:"data"`
	}
	if r.Error != nil || json.Unmarshal(r.Result, &list) != nil {
		return nil, ErrCodexHooksUnsupported
	}
	var hooks []CodexHook
	for _, d := range list.Data {
		hooks = append(hooks, d.Hooks...)
	}
	return hooks, nil
}
