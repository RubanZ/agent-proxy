//go:build !windows

package platform

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

func LockPath(dir string) string { return filepath.Join(dir, "core.lock") }
func ListenIPC(dir string) (net.Listener, error) {
	p := filepath.Join(dir, "core.sock")
	if i, e := os.Lstat(p); e == nil {
		if i.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("путь IPC занят")
		}
		os.Remove(p)
	}
	l, e := net.Listen("unix", p)
	if e != nil {
		return nil, e
	}
	if e = os.Chmod(p, 0600); e != nil {
		l.Close()
		return nil, e
	}
	return l, nil
}
func DialIPC(ctx context.Context, dir string) (net.Conn, error) {
	d := net.Dialer{Timeout: 2 * time.Second}
	return d.DialContext(ctx, "unix", filepath.Join(dir, "core.sock"))
}
func CleanupIPC(dir string)       { os.Remove(filepath.Join(dir, "core.sock")) }
func ConfigureDaemon(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
