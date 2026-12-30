//go:build windows

package addon

import "os/exec"

// ponytail: a time limit stops only the hook process itself; use a job object if
// leftover children become a problem.
func ownGroup(*exec.Cmd) {}

// Windows has no signal to forward: a stopped server is terminated.
func softStop(*exec.Cmd) {}
