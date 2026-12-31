//go:build !windows

package platform

import (
	"os/exec"
	"syscall"
	"time"
)

// OwnTree lets the context stop a program with everything it started. Call the
// returned function after Wait.
func OwnTree(c *exec.Cmd) func() {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGTERM) }
	c.WaitDelay = 3 * time.Second
	return func() {
		if c.Process != nil {
			syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
		}
	}
}
