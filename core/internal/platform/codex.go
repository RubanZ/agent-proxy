package platform

import (
	"context"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

var codexValueFlags = map[string]bool{"--config": true, "-c": true, "--cd": true, "-C": true, "--model": true, "-m": true, "--profile": true, "-p": true, "--sandbox": true, "-s": true, "--ask-for-approval": true, "-a": true, "--image": true, "-i": true, "--add-dir": true, "--enable": true, "--disable": true, "--env": true, "--local-provider": true}
var codexCommands = map[string]bool{"exec": true, "e": true, "review": true, "login": true, "logout": true, "mcp": true, "plugin": true, "app-server": true, "remote-control": true, "app": true, "completion": true, "update": true, "doctor": true, "sandbox": true, "debug": true, "queue": true, "archive": true, "delete": true, "migrate-rollouts": true, "migrate-nfs-db": true, "unarchive": true, "exec-server": true, "features": true, "help": true}

// CodexLaunchArgs keeps each managed interactive Codex on its own inherited
// route. A shared daemon can retain a previous launch's proxy environment.
// API-only requires the flag even when compatibility cannot be safely probed:
// unsupported CLIs must reject it rather than silently reuse a shared server.
// This does not provide API-only with process or system network isolation.
// Arguments after -- are literal prompt data, never flags or subcommands.
func CodexLaunchArgs(agent, mode string, args []string, supported bool) []string {
	out := append([]string(nil), args...)
	if agent != "codex" || mode != "guarded" && mode != "api" || mode == "guarded" && !supported {
		return out
	}
	commandSeen := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		key, _, inline := strings.Cut(arg, "=")
		switch key {
		case "--no-daemon", "--remote", "--remote-auth-token-env", "--help", "-h", "--version", "-V":
			return out
		}
		if !commandSeen && !strings.HasPrefix(arg, "-") {
			commandSeen = true
			if codexCommands[arg] {
				return out
			}
			// agents/resume/fork and a positional initial prompt are interactive.
		}
		// A separate -i/--image consumes all following file values, including
		// command-like names, up to another option or the literal -- boundary.
		if (key == "-i" || key == "--image") && !inline {
			for i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
			}
			continue
		}
		if codexValueFlags[key] && !inline && i+1 < len(args) {
			i++
		}
	}
	return append([]string{"--no-daemon"}, out...)
}

// Guarded compatibility is probed without the user's Codex home or credentials.
// Unsupported/failed probes retain the original guarded launch, never relax it.
// API-only never executes a compatibility probe: a protected probe is unavailable
// on Windows/Linux. Require --no-daemon and let the CLI reject unsupported versions;
// never retry without it. The intended API-only launch still has no OS isolation.
func PrepareAgentArgs(agent, mode, path string, args []string) []string {
	proposed := CodexLaunchArgs(agent, mode, args, true)
	if mode == "api" || slices.Equal(proposed, args) {
		return proposed
	}
	if !codexSupportsNoDaemon(path) {
		return append([]string(nil), args...)
	}
	return proposed
}

type helpBuffer struct{ data []byte }

func (b *helpBuffer) Write(p []byte) (int, error) {
	n := len(p)
	remaining := (128 << 10) - len(b.data)
	if remaining > 0 {
		b.data = append(b.data, p[:min(remaining, n)]...)
	}
	return n, nil
}
func codexSupportsNoDaemon(path string) bool {
	home, e := os.MkdirTemp("", "agentproxy-codex-help-")
	if e != nil {
		return false
	}
	defer os.RemoveAll(home)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	guarded, e := GuardCommand(GuardProfile(1), path, []string{"--help"})
	if e != nil {
		return false
	}
	c := exec.CommandContext(ctx, guarded.Path, guarded.Args[1:]...)
	c.WaitDelay = 250 * time.Millisecond
	c.Dir = home
	c.Env = []string{"PATH=" + DiscoveryPath(os.Getenv("PATH")), "HOME=" + home, "CODEX_HOME=" + home, "TMPDIR=" + home, "LANG=C", "NO_UPDATE_NOTIFIER=1", "DISABLE_AUTOUPDATER=1"}
	var output helpBuffer
	c.Stdout = &output
	c.Stderr = io.Discard
	if c.Run() != nil {
		return false
	}
	for _, line := range strings.Split(string(output.data), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && fields[0] == "--no-daemon" {
			return true
		}
	}
	return false
}
