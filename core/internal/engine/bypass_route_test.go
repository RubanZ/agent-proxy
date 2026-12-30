package engine

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

// Exercise the real transport without requiring permission to bind a TCP port.
func TestBypassActiveLaunch(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	launch := func() *Broker {
		policy, err := store.Bypass().compile()
		if err != nil {
			t.Fatal(err)
		}
		upstream, _ := url.Parse("http://proxy.invalid:8080")
		b := &Broker{endpoint: upstream, bypass: policy, connections: map[net.Conn]bool{}, token: "local-test"}
		b.transport = &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, network, target string) (net.Conn, error) {
			return b.dialWith(ctx, target, func(_ context.Context, _, addr string) (net.Conn, error) {
				c, server := net.Pipe()
				c.SetDeadline(time.Now().Add(3 * time.Second))
				go func() {
					defer server.Close()
					server.SetDeadline(time.Now().Add(3 * time.Second))
					reader := bufio.NewReader(server)
					r, err := http.ReadRequest(reader)
					if err != nil {
						return
					}
					if addr == upstream.Host {
						if r.Method != "CONNECT" || (r.Host != "192.168.10.8:80" && r.Host != "api.test.example:80") {
							return
						}
						fmt.Fprint(server, "HTTP/1.1 200 Connection Established\r\n\r\n")
						r, err = http.ReadRequest(reader)
						if err != nil {
							return
						}
					}
					if r.Method != "GET" || r.URL.Path != "/probe" || r.Header.Get("Proxy-Authorization") != "" {
						return
					}
					fmt.Fprintf(server, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(addr), addr)
				}()
				return c, nil
			})
		}}
		return b
	}
	check := func(b *Broker, host, want string) {
		t.Helper()
		req := httptest.NewRequest("GET", "http://"+host+"/probe", nil)
		req.SetBasicAuth("agentproxy", b.token)
		req.Header.Set("Proxy-Authorization", req.Header.Get("Authorization"))
		req.Header.Del("Authorization")
		w := httptest.NewRecorder()
		b.ServeHTTP(w, req)
		if w.Code != 200 || w.Body.String() != want {
			t.Fatalf("%d: %s", w.Code, w.Body.String())
		}
	}
	a := launch()
	if err := store.SetBypass(Bypass{}); err != nil {
		t.Fatal(err)
	}
	b := launch()
	if err := store.SetBypass(Bypass{Rules: []string{"192.168.10.7-192.168.10.9", "*.test.example"}}); err != nil {
		t.Fatal(err)
	}
	c := launch()
	check(a, "192.168.10.8", "192.168.10.8:80")
	check(b, "192.168.10.8", "proxy.invalid:8080")
	check(c, "192.168.10.8", "192.168.10.8:80")
	check(a, "api.test.example", "proxy.invalid:8080")
	check(b, "api.test.example", "proxy.invalid:8080")
	check(c, "api.test.example", "api.test.example:80")
}

type metricsListener struct{ net.Listener }

func (metricsListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 49200} }

func TestBypassOwnMetricsStayLocal(t *testing.T) {
	b := &Broker{token: "synthetic", listener: metricsListener{}}
	calls := 0
	b.SetMetricsHandler(func(raw []byte) error { calls++; return nil })
	for _, token := range []string{"synthetic", "wrong"} {
		req := httptest.NewRequest("POST", "http://127.0.0.1:49200/v1/metrics", strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		b.ServeHTTP(w, req)
		if token == "synthetic" && w.Code != 200 || token == "wrong" && w.Code != 403 {
			t.Fatalf("metrics status %d", w.Code)
		}
	}
	if calls != 1 {
		t.Fatalf("%d metrics delivered", calls)
	}
}

func TestBypassLoopbackHTTPAndCONNECT(t *testing.T) {
	upstream := fakeProxy(t, "VIA-PROXY")
	defer upstream.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "" {
			t.Error("proxy credentials leaked")
		}
		fmt.Fprint(w, "DIRECT")
	}))
	defer server.Close()
	b, err := NewBrokerForLaunch(upstream.URL, Credentials{}, "", DefaultBypass())
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	client := brokerClient(t, b)
	for _, target := range []string{server.URL, "http://example.invalid/"} {
		res, err := client.Get(target)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(res.Body)
		res.Body.Close()
		want := "DIRECT"
		if target != server.URL {
			want = "VIA-PROXY"
		}
		if err != nil || string(data) != want {
			t.Fatalf("unexpected response %q: %v", data, err)
		}
	}
	c, err := net.DialTimeout("tcp", b.listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(3 * time.Second))
	if c, err = httpConnect(c, server.Listener.Addr().String(), Credentials{Username: "agentproxy", Password: b.token}); err != nil {
		t.Fatal(err)
	}
	fmt.Fprint(c, "GET / HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n")
	data, err := io.ReadAll(c)
	if err != nil || !strings.HasSuffix(string(data), "DIRECT") {
		t.Fatalf("tunnel %q %v", data, err)
	}
}
