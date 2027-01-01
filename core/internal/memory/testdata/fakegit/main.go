// This program plays git or ssh, by its own name, so that a test can step in between two
// commands of a publication on every system. The real Git still does all the work.
package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

func main() {
	if strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") == "ssh" {
		os.Exit(playSSH(os.Args[1:]))
	}
	os.Exit(playGit(os.Args[1:]))
}
func runReal(stdin io.Reader, args ...string) int {
	c := exec.Command(os.Getenv("TEST_GIT"), args...)
	c.Stdin, c.Stdout, c.Stderr = stdin, os.Stdout, os.Stderr
	if c.Run() != nil {
		return max(c.ProcessState.ExitCode(), 1)
	}
	return 0
}
func playGit(args []string) int {
	check := slices.Contains(args, "--dry-run") // the question before the first push, not a push
	at := func(name string) bool {
		return !check && os.Getenv(name) != "" && slices.Contains(args, os.Getenv(name))
	}
	if gone := os.Getenv("TEST_REPOSITORY"); check && os.Getenv("TEST_CHECK") == "gone" {
		if e := os.Rename(gone, gone+".gone"); e != nil {
			panic(e)
		}
	}
	change := func() {
		raw, e := os.ReadFile(os.Getenv("TEST_SETTINGS"))
		if e == nil {
			e = os.WriteFile(os.Getenv("GIT_CONFIG_GLOBAL"), raw, 0600)
		}
		if e != nil {
			panic(e)
		}
	}
	if at("TEST_BEFORE") {
		change()
	}
	var in io.Reader = os.Stdin
	pushes, _ := os.ReadFile(os.Getenv("TEST_PUSHES"))
	if at("TEST_EXTRA_FILE") && len(pushes) == 0 {
		raw, _ := io.ReadAll(in)
		first, _, _ := strings.Cut(string(raw), "\t")
		in = strings.NewReader(string(raw) + first + "\textra\x00")
	}
	code := 0
	if len(pushes) > 0 && !check && slices.Contains(args, "push") {
		if e := os.WriteFile(os.Getenv("TEST_PUSHES"), pushes[1:], 0600); e != nil {
			panic(e)
		}
		code = playPush(rune(pushes[0]), args)
	} else {
		code = runReal(in, args...)
	}
	if at("TEST_AFTER") {
		change()
	}
	return code
}

// playPush is one push that does not go as usual.
func playPush(what rune, args []string) int {
	repository := os.Getenv("TEST_REPOSITORY")
	commit := func(message, tree string) {
		c := exec.Command(os.Getenv("TEST_GIT"), "--git-dir="+repository, "commit-tree", "-p", "main", "-m", message, tree)
		out, e := c.Output()
		if e == nil {
			e = exec.Command(os.Getenv("TEST_GIT"), "--git-dir="+repository, "update-ref", "refs/heads/main", strings.TrimSpace(string(out))).Run()
		}
		if e != nil {
			panic(e)
		}
	}
	if what == 'r' { // a rival is first
		commit("rival", "main^{tree}")
		return runReal(os.Stdin, args...)
	}
	if what != 'd' { // dropped on the way to the server
		c := exec.Command(os.Getenv("TEST_GIT"), args...)
		if out, e := c.CombinedOutput(); e != nil {
			panic(string(out))
		}
	}
	switch what {
	case 'u': // a colleague undoes it at once
		commit("undo", "main~1^{tree}")
	case 'g': // the repository is gone
		if e := os.Rename(repository, repository+".gone"); e != nil {
			panic(e)
		}
	}
	// In all these cases the answer is lost, whatever the text for the person looks like.
	if report := os.Getenv("TEST_REPORT"); report != "" {
		fmt.Printf("To x\n!\t%s\t%s\nDone\n", args[len(args)-1], report)
	}
	fmt.Fprintln(os.Stderr, " ! [rejected] main -> main (fetch first)\nerror: the connection is lost")
	return 1
}

// playSSH is a server with one repository, and maybe with another one behind port 2222. It
// also answers what a name from the settings stands for.
func playSSH(args []string) int {
	if slices.Contains(args, "-G") {
		if slices.Contains(args, "-silent") {
			return 0
		}
		user, host, port := "local", args[len(args)-1], "22"
		if name, rest, ok := strings.Cut(host, "@"); ok {
			user, host = name, rest
		} else if strings.HasSuffix(host, "-alice") {
			user = "alice"
		}
		if i := slices.Index(args, "-p"); i >= 0 {
			port = args[i+1]
		} else if strings.HasSuffix(host, "-port") {
			port = "2222"
		}
		for _, end := range []string{"-work", "-alice", "-port"} {
			host = strings.TrimSuffix(host, end)
		}
		fmt.Printf("user %s\nhostname %s\nport %s\n", user, host, port)
		return 0
	}
	command, path, _ := strings.Cut(strings.TrimPrefix(args[len(args)-1], "git-"), " ")
	if strings.Trim(path, "'/") != "Team/Notes.git" {
		return 1
	}
	if os.Getenv("TEST_SSH_READ_ONLY") != "" && command == "receive-pack" {
		fmt.Fprintln(os.Stderr, "ERROR: Permission to Team/Notes.git denied to reader")
		return 1
	}
	repository := os.Getenv("TEST_SSH_REPOSITORY")
	if other := os.Getenv("TEST_SSH_PORT_2222"); other != "" && slices.Contains(args, "2222") {
		repository = other
	}
	return runReal(os.Stdin, command, repository)
}
