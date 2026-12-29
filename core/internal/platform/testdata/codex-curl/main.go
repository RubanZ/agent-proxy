// Native synthetic Codex for scripts/integration.py; never a provider client.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
)

func main() {
	args := os.Args[1:]
	if slices.Equal(args, []string{"--help"}) {
		fmt.Println("  --no-daemon  Synthetic foreground Codex")
		return
	}
	count := 0
	for _, arg := range args {
		if arg == "--no-daemon" {
			count++
		}
	}
	if count != 1 || args[0] != "--no-daemon" {
		fail("synthetic Codex requires exactly one leading --no-daemon")
	}
	curl, audit := os.Getenv("SYNTHETIC_CODEX_CURL"), os.Getenv("SYNTHETIC_CODEX_AUDIT")
	if !filepath.IsAbs(curl) || !filepath.IsAbs(audit) {
		fail("synthetic Codex requires explicit test paths")
	}
	file, err := os.OpenFile(audit, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		fail("synthetic Codex input audit unavailable")
	}
	_, writeErr := file.WriteString(strconv.Itoa(count) + "\n")
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		fail("synthetic Codex input audit failed")
	}
	command := exec.Command(curl, args[1:]...)
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := command.Run(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			os.Exit(exit.ExitCode())
		}
		fail("synthetic curl child failed")
	}
}

func fail(message string) {
	fmt.Fprintln(os.Stderr, message)
	os.Exit(2)
}
