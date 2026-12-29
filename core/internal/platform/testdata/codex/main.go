// A synthetic Codex process contract, never a real Codex installation.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func fail(message string) {
	fmt.Fprintln(os.Stderr, message)
	os.Exit(2)
}

func main() {
	// Probe behavior is selected by a sibling fixture, since the real probe
	// deliberately does not inherit arbitrary environment variables.
	fixture, err := os.ReadFile(os.Args[0] + ".fixture")
	if err != nil {
		fail("missing synthetic fixture")
	}
	if string(fixture) == "echo-args" {
		json.NewEncoder(os.Stdout).Encode(os.Args[1:])
		return
	}
	if string(fixture) == "exit-seven" {
		os.Exit(7)
	}
	if slices.Equal(os.Args[1:], []string{"--help"}) {
		home := os.Getenv("HOME")
		if home == "" || home != os.Getenv("CODEX_HOME") || home != os.Getenv("TMPDIR") ||
			os.Getenv("OPENAI_API_KEY") != "" || os.Getenv("HTTPS_PROXY") != "" {
			fail("probe inherited ambient settings")
		}
		cwd, err := os.Getwd()
		if err != nil {
			fail("probe working directory unavailable")
		}
		resolvedHome, _ := filepath.EvalSymlinks(home)
		resolvedCwd, _ := filepath.EvalSymlinks(cwd)
		if resolvedHome != resolvedCwd {
			fail("probe inherited caller working directory")
		}
		if err := os.WriteFile(os.Args[0]+".probe-home", []byte(home), 0600); err != nil {
			fail("cannot record synthetic probe home")
		}
		if err := os.WriteFile(filepath.Join(home, "synthetic-probe"), nil, 0600); err != nil {
			fail("probe home not writable")
		}
		switch string(fixture) {
		case "supported", "busy":
			fmt.Println("  --no-daemon  Run without shared background server")
		case "hang":
			time.Sleep(time.Minute)
		case "failed":
			fmt.Println("  --no-daemon  Run without shared background server")
			os.Exit(1)
		case "misleading":
			fmt.Println("See --no-daemon in another version")
		case "stderr":
			fmt.Fprintln(os.Stderr, "  --no-daemon  Not a help option")
		case "flood":
			fmt.Print(strings.Repeat("synthetic help output\n", 10000))
			fmt.Println("  --no-daemon  Outside captured help")
		case "network":
			address, err := os.ReadFile(os.Args[0] + ".denied-address")
			if err != nil {
				fail("missing synthetic network fixture")
			}
			host, _, err := net.SplitHostPort(string(address))
			if err != nil || !net.ParseIP(host).IsLoopback() {
				fail("non-loopback network fixture")
			}
			connection, err := net.DialTimeout("tcp", string(address), 250*time.Millisecond)
			if err == nil {
				connection.Close()
				fail("compatibility probe network was not guarded")
			}
			fmt.Println("  --no-daemon  Run without shared background server")
		default:
			fmt.Println("synthetic old version: no foreground option")
		}
		return
	}
	command, foreground := launch(os.Args[1:])
	if foreground && string(fixture) != "supported" && string(fixture) != "busy" {
		fail("unsupported option --no-daemon; compatible Codex required")
	}
	if foreground && command == "resume" && string(fixture) == "busy" {
		fail("synthetic session already open in shared server")
	}
	// Without the flag the client reuses a server whose route predates this
	// launch; with it the process must use its own inherited proxy route.
	endpoint := os.Getenv("SYNTHETIC_CODEX_DAEMON")
	transport := &http.Transport{Proxy: nil}
	if foreground || command == "exec" || command == "e" || command == "review" {
		proxy, err := loopbackURL(os.Getenv("HTTPS_PROXY"))
		if err != nil {
			fail("synthetic loopback proxy required")
		}
		transport.Proxy = http.ProxyURL(proxy)
		endpoint = os.Getenv("SYNTHETIC_CODEX_TARGET")
	}
	if _, err := loopbackURL(endpoint); err != nil {
		fail("synthetic loopback target required")
	}
	client := &http.Client{Transport: transport, Timeout: time.Second}
	defer transport.CloseIdleConnections()
	response, err := client.Get(endpoint)
	if err != nil {
		fail("synthetic request failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		fail("synthetic request rejected")
	}
	io.Copy(os.Stdout, io.LimitReader(response.Body, 1024))
}

// Model only the CLI grammar exercised by the synthetic routing tests. This is
// independent of AgentProxy's parser: agents/resume/fork use the shared server
// by default, exec/review use their own environment, and image values are greedy.
func launch(args []string) (command string, foreground bool) {
	level := 0
	counts := [2]int{}
	positionalSeen := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		key, _, inline := strings.Cut(arg, "=")
		switch key {
		case "--no-daemon":
			if inline {
				fail("synthetic boolean flag does not accept a value")
			}
			counts[level]++
			if counts[level] > 1 {
				fail("synthetic duplicate --no-daemon")
			}
			foreground = true
		case "-C", "--cd", "-c", "--config", "-m", "--model", "-p", "--profile":
			if !inline && i+1 < len(args) {
				i++
			}
		case "-i", "--image":
			if !inline {
				for i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
					i++
				}
			}
		default:
			if !positionalSeen && !strings.HasPrefix(arg, "-") {
				positionalSeen = true
				switch arg {
				case "agents", "resume", "fork", "exec", "e", "review":
					command, level = arg, 1
				}
			}
		}
	}
	return command, foreground
}

func loopbackURL(value string) (*url.URL, error) {
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "http" || !net.ParseIP(u.Hostname()).IsLoopback() || strings.Contains(u.Host, "@") {
		return nil, fmt.Errorf("not loopback http")
	}
	return u, nil
}
