//go:build !windows

package addon

import (
	"os/exec"
	"syscall"
	"time"
)

// ownGroup lets a time limit stop the hook together with everything it started.
func ownGroup(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if c.Cancel != nil {
		c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
	}
}

// softStop passes the agent's stop signal on, so a server can save its state.
func softStop(c *exec.Cmd) {
	c.Cancel = func() error { return c.Process.Signal(syscall.SIGTERM) }
	c.WaitDelay = 3 * time.Second
}
