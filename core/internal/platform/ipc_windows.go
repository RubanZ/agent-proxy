//go:build windows

package platform

import (
	"context"
	"crypto/sha256"
	"fmt"
	winio "github.com/Microsoft/go-winio"
	"net"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func LockPath(dir string) string { return filepath.Join(dir, "core.lock") }
func pipePath(dir string) string {
	sid, e := userSID()
	if e != nil {
		return ""
	}
	hash := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(dir)) + sid.String()))
	return fmt.Sprintf(`\\.\pipe\AgentProxy-Dev-%x`, hash[:16])
}
func ListenIPC(dir string) (net.Listener, error) {
	sid, e := userSID()
	if e != nil {
		return nil, e
	}
	return winio.ListenPipe(pipePath(dir), &winio.PipeConfig{SecurityDescriptor: "D:P(D;;GA;;;NU)(A;;GA;;;" + sid.String() + ")(A;;GA;;;SY)", InputBufferSize: 65536, OutputBufferSize: 65536})
}
func DialIPC(ctx context.Context, dir string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return winio.DialPipeContext(ctx, pipePath(dir))
}
func CleanupIPC(dir string) {}
func ConfigureDaemon(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x00000008 | 0x08000000, HideWindow: true}
}
