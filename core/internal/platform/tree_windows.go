//go:build windows

package platform

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

// OwnTree lets the context stop a program with everything it started.
func OwnTree(c *exec.Cmd) func() {
	c.Cancel = func() error {
		return exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "taskkill.exe"), "/T", "/F", "/PID", strconv.Itoa(c.Process.Pid)).Run()
	}
	c.WaitDelay = 3 * time.Second
	return func() {}
}
