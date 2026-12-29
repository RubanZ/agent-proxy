package platform

import (
	"agentproxy.dev/core/internal/engine"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func TestImportedVLESSUnderActualMacGuard(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("actual macOS Guard required")
	}
	path := os.Getenv("AGENTPROXY_ENGINE_PATH")
	if path == "" {
		t.Skip("pinned local engine required")
	}
	// NewBroker verifies the executable before it is used for the fixture too.
	id := "00112233-4455-6677-8899-aabbccddeeff"
	var hits atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); fmt.Fprint(w, "GUARDED-VLESS") }))
	defer origin.Close()
	l, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	port := l.Addr().(*net.TCPAddr).Port
	address := l.Addr().String()
	l.Close()
	endpoint := "vless://" + address
	b, e := engine.NewBroker(endpoint, engine.Credentials{Username: id, Endpoint: endpoint})
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	data, _ := json.Marshal(map[string]any{"log": map[string]bool{"disabled": true}, "inbounds": []any{map[string]any{"type": "vless", "listen": "127.0.0.1", "listen_port": port, "users": []any{map[string]string{"uuid": id}}}}, "outbounds": []any{map[string]string{"type": "direct"}}})
	cmd := exec.Command(path, "run", "-c", "stdin")
	cmd.Stdin = bytes.NewReader(data)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if e := cmd.Start(); e != nil {
		t.Fatal(e)
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	defer func() { cmd.Process.Kill(); <-done }()
	for i := 0; i < 100; i++ {
		c, e := net.DialTimeout("tcp4", address, 20*time.Millisecond)
		if e == nil {
			c.Close()
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	run := func(proxy string) ([]byte, error) {
		command, e := GuardCommand(GuardProfile(b.Port()), "/usr/bin/curl", []string{"--fail", "--silent", "--show-error", "--max-time", "5", "--noproxy", "", origin.URL})
		if e != nil {
			t.Fatal(e)
		}
		command.Env = []string{"http_proxy=" + proxy, "HOME=" + t.TempDir()}
		return command.CombinedOutput()
	}
	if out, e := run(b.URL()); e != nil || string(out) != "GUARDED-VLESS" || hits.Load() != 1 {
		t.Fatal("guarded VLESS bytes failed")
	}
	// Guard must deny a directly addressed origin and the upstream engine's port.
	if _, e := run(""); e == nil {
		t.Fatal("Guard allowed direct origin")
	}
	if _, e := run("http://127.0.0.1:" + strconv.Itoa(port)); e == nil {
		t.Fatal("Guard allowed upstream server")
	}
	cmd.Process.Kill()
	<-done
	if _, e := run(b.URL()); e == nil {
		t.Fatal("stopped engine returned successful bytes")
	}
	if hits.Load() != 1 {
		t.Fatal("direct fallback under Guard")
	}
}
