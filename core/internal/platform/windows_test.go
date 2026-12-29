//go:build windows

package platform

import (
	"agentproxy.dev/core/internal/engine"
	"context"
	"golang.org/x/sys/windows"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"
)

func TestWindowsPrivateStateAndLock(t *testing.T) {
	d := filepath.Join(t.TempDir(), "private")
	if e := CheckPrivateDir(d); e != nil {
		t.Fatal(e)
	}
	f, e := Lock(LockPath(d))
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	if g, e := Lock(LockPath(d)); e == nil {
		g.Close()
		t.Fatal("double lock")
	}
}
func TestWindowsDPAPI(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	c := engine.Credentials{Username: "synthetic", Password: "synthetic-test", Endpoint: "https://proxy.example:443"}
	if e := WriteSecret("test", c); e != nil {
		t.Fatal(e)
	}
	defer DeleteSecret("test")
	p, _ := secretPath("test")
	raw, _ := os.ReadFile(p)
	if string(raw) == c.Password {
		t.Fatal("plaintext stored")
	}
	got, e := ReadSecret("test")
	if e != nil || got != c {
		t.Fatal("DPAPI roundtrip failed")
	}
	if e = DeleteSecret("test"); e != nil {
		t.Fatal(e)
	}
}

func TestWindowsPrivateIPC(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	if e := CheckPrivateDir(dir); e != nil {
		t.Fatal(e)
	}
	if !strings.HasPrefix(pipePath(dir), `\\.\pipe\AgentProxy-Dev-`) {
		t.Fatal("invalid local named pipe namespace")
	}
	l, e := ListenIPC(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	done := make(chan error, 1)
	go func() {
		c, e := l.Accept()
		if e != nil {
			done <- e
			return
		}
		defer c.Close()
		buf := make([]byte, 4)
		_, e = io.ReadFull(c, buf)
		if e == nil {
			_, e = c.Write(buf)
		}
		done <- e
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, e := DialIPC(ctx, dir)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(2 * time.Second))
	c.Write([]byte("test"))
	buf := make([]byte, 4)
	if _, e = io.ReadFull(c, buf); e != nil || string(buf) != "test" {
		t.Fatal("private IPC roundtrip failed")
	}
	if e = <-done; e != nil {
		t.Fatal(e)
	}
}

func TestWindowsPrivateDirConcurrentCreation(t *testing.T) {
	for i := 0; i < 20; i++ {
		dir := filepath.Join(t.TempDir(), "concurrent")
		start := make(chan struct{})
		failures := make(chan error, 16)
		var wg sync.WaitGroup
		for n := 0; n < 16; n++ {
			wg.Add(1)
			go func() { defer wg.Done(); <-start; failures <- CheckPrivateDir(dir) }()
		}
		close(start)
		wg.Wait()
		close(failures)
		for err := range failures {
			if err != nil {
				t.Fatal(err)
			}
		}
	}
}
func TestWindowsPrivateDirRejectsExistingPublicACL(t *testing.T) {
	sid, e := userSID()
	if e != nil {
		t.Fatal(e)
	}
	sd, e := windows.SecurityDescriptorFromString("O:" + sid.String() + "D:P(A;OICI;FA;;;WD)")
	if e != nil {
		t.Fatal(e)
	}
	dir := filepath.Join(t.TempDir(), "public")
	p, _ := windows.UTF16PtrFromString(dir)
	sa := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	if e = windows.CreateDirectory(p, &sa); e != nil {
		t.Fatal(e)
	}
	if CheckPrivateDir(dir) == nil {
		t.Fatal("public directory accepted")
	}
	// Refusing an existing directory must not silently rewrite its ACL.
	actual, e := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if e != nil {
		t.Fatal(e)
	}
	acl, _, e := actual.DACL()
	if e != nil || acl == nil || acl.AceCount != 1 {
		t.Fatal("existing ACL changed")
	}
	var ace *windows.ACCESS_ALLOWED_ACE
	if e = windows.GetAce(acl, 0, &ace); e != nil {
		t.Fatal(e)
	}
	if (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String() != "S-1-1-0" {
		t.Fatal("existing ACL changed")
	}
}
