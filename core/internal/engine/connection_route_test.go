package engine

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func pinnedFixtureEngine(t *testing.T) string {
	t.Helper()
	if os.Getenv("AGENTPROXY_ENGINE_PATH") == "" {
		t.Skip("set absolute path to the pinned test engine")
	}
	path, e := verifiedConnectionEngine()
	if e != nil {
		t.Fatal(e)
	}
	return path
}
func connectionBrokerClient(b *Broker) *http.Client {
	u, _ := url.Parse(b.URL())
	return &http.Client{Timeout: 8 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(u), DisableKeepAlives: true}}
}

// An independent minimal VLESS TCP server returns a different body from the
// requested origin. This proves actual bytes and UUID reached the engine's
// selected upstream, even though a directly reachable destination exists.
func TestImportedVLESSBytesPersistenceAndNoFallback(t *testing.T) {
	pinnedFixtureEngine(t)
	var direct, via atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { direct.Add(1); fmt.Fprint(w, "DIRECT-MUST-NOT-HAPPEN") }))
	defer target.Close()
	l, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	received := make(chan bool, 2)
	go func() {
		for {
			conn, e := l.Accept()
			if e != nil {
				return
			}
			go func() {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(5 * time.Second))
				h := make([]byte, 18)
				if _, e := io.ReadFull(conn, h); e != nil {
					return
				}
				id, _ := hex.DecodeString(strings.ReplaceAll(fixtureUUID, "-", ""))
				if h[0] != 0 || !bytes.Equal(h[1:17], id) {
					received <- false
					return
				}
				if _, e := io.CopyN(io.Discard, conn, int64(h[17])); e != nil {
					received <- false
					return
				}
				cmd := make([]byte, 4)
				if _, e := io.ReadFull(conn, cmd); e != nil || cmd[0] != 1 {
					received <- false
					return
				}
				n := 0
				switch cmd[3] {
				case 1:
					n = 4
				case 2:
					one := make([]byte, 1)
					io.ReadFull(conn, one)
					n = int(one[0])
				case 3:
					n = 16
				default:
					received <- false
					return
				}
				if _, e := io.CopyN(io.Discard, conn, int64(n)); e != nil {
					return
				}
				if _, e := http.ReadRequest(bufio.NewReader(conn)); e != nil {
					return
				}
				via.Add(1)
				received <- true
				conn.Write([]byte{0, 0})
				fmt.Fprint(conn, "HTTP/1.1 200 OK\r\nContent-Length: 12\r\nConnection: close\r\n\r\nENGINE-BYTES")
			}()
		}
	}()
	parsed, e := ParseProxy("vless://" + fixtureUUID + "@" + l.Addr().String() + "?type=tcp&security=none#synthetic")
	if e != nil {
		t.Fatal(e)
	}
	creds := Credentials{Username: parsed.Username, Password: parsed.Password, Options: parsed.Options}
	dir := t.TempDir()
	os.Chmod(dir, 0700)
	store, e := OpenStore(dir)
	if e != nil {
		t.Fatal(e)
	}
	secrets := map[string]Credentials{}
	write := func(id string, c Credentials) error { secrets[id] = c; return nil }
	remove := func(id string) error { delete(secrets, id); return nil }
	read := func(id string) (Credentials, error) { return secrets[id], nil }
	p := Profile{ID: "synthetic-link", Name: "Synthetic VLESS", Endpoint: parsed.Endpoint}
	_, revision := store.ConfigSnapshot()
	if e := store.SaveProfile(revision, p, &creds, write, remove); e != nil {
		t.Fatal(e)
	}
	state, e := os.ReadFile(filepath.Join(dir, "state.json"))
	if e != nil {
		t.Fatal(e)
	}
	for _, secret := range []string{fixtureUUID, "type=tcp", "security=none", "vless://" + fixtureUUID} {
		if bytes.Contains(state, []byte(secret)) {
			t.Fatal("state leaked imported secret")
		}
	}
	reopened, e := OpenStore(dir)
	if e != nil {
		t.Fatal(e)
	}
	loaded, e := reopened.ProfileCredentials(p.ID, read)
	if e != nil || loaded.Username != fixtureUUID || loaded.Options != creds.Options {
		t.Fatal("reopened profile differs")
	}
	b, e := NewBroker(p.Endpoint, loaded)
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	client := connectionBrokerClient(b)
	resp, e := client.Get(target.URL)
	if e != nil {
		t.Fatal(e)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "ENGINE-BYTES" || via.Load() != 1 || direct.Load() != 0 || !<-received {
		t.Fatal("VLESS route did not carry bytes")
	}
	l.Close()
	resp, e = client.Get(target.URL)
	if e == nil {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 502 {
			t.Fatal("failed upstream did not fail closed")
		}
	}
	if direct.Load() != 0 {
		t.Fatal("direct fallback reached destination")
	}
	b.Close()
	if _, e = client.Get(target.URL); e == nil {
		t.Fatal("closed broker remains usable")
	}
}

func runFixtureEngine(t *testing.T, path string, config map[string]any, port string) func() {
	t.Helper()
	data, _ := json.Marshal(config)
	cmd := exec.Command(path, "run", "-c", "stdin")
	cmd.Stdin = bytes.NewReader(data)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if e := cmd.Start(); e != nil {
		t.Fatal(e)
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	var stopped atomic.Bool
	stop := func() {
		if stopped.CompareAndSwap(false, true) {
			cmd.Process.Kill()
			<-done
		}
	}
	t.Cleanup(stop)
	if port == "" {
		time.Sleep(100 * time.Millisecond)
		select {
		case <-done:
			t.Fatal("UDP fixture engine failed")
		default:
		}
		return stop
	}
	for i := 0; i < 100; i++ {
		select {
		case <-done:
			t.Fatal("fixture engine failed")
		default:
		}
		c, e := net.DialTimeout("tcp4", port, 30*time.Millisecond)
		if e == nil {
			c.Close()
			return stop
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("fixture engine timeout")
	return stop
}
func TestVLESSWebSocketAndGRPCDataAndFailure(t *testing.T) {
	path := pinnedFixtureEngine(t)
	for _, transport := range []string{"ws", "grpc"} {
		t.Run(transport, func(t *testing.T) {
			var hits atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); fmt.Fprint(w, "TRANSPORT-BYTES") }))
			defer target.Close()
			l, e := net.Listen("tcp4", "127.0.0.1:0")
			if e != nil {
				t.Fatal(e)
			}
			port := l.Addr().(*net.TCPAddr).Port
			address := l.Addr().String()
			l.Close()
			tr := map[string]any{"type": transport}
			options := "type=" + transport
			if transport == "ws" {
				tr["path"] = "/synthetic"
				options += "&path=%2Fsynthetic"
			} else {
				tr["service_name"] = "synthetic"
				options += "&serviceName=synthetic"
			}
			stop := runFixtureEngine(t, path, map[string]any{"log": map[string]bool{"disabled": true}, "inbounds": []any{map[string]any{"type": "vless", "listen": "127.0.0.1", "listen_port": port, "users": []any{map[string]string{"uuid": fixtureUUID}}, "transport": tr}}, "outbounds": []any{map[string]string{"type": "direct"}}}, address)
			p, e := ParseProxy("vless://" + fixtureUUID + "@" + address + "?" + options)
			if e != nil {
				t.Fatal(e)
			}
			b, e := NewBroker(p.Endpoint, Credentials{Username: p.Username, Options: p.Options, Endpoint: p.Endpoint})
			if e != nil {
				t.Fatal(e)
			}
			defer b.Close()
			client := connectionBrokerClient(b)
			resp, e := client.Get(target.URL)
			if e != nil {
				t.Fatal(e)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if string(body) != "TRANSPORT-BYTES" || resp.StatusCode != 200 || hits.Load() != 1 {
				t.Fatal("transport bytes missing")
			}
			stop()
			resp, e = client.Get(target.URL)
			if e == nil {
				resp.Body.Close()
				if resp.StatusCode != 502 {
					t.Fatal("upstream failure accepted")
				}
			}
			if hits.Load() != 1 {
				t.Fatal("direct fallback after transport failure")
			}
		})
	}
}
