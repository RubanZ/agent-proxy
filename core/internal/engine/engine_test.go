package engine

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func fakeProxy(t *testing.T, marker string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "CONNECT" {
			http.Error(w, "CONNECT only", 405)
			return
		}
		c, rw, e := w.(http.Hijacker).Hijack()
		if e != nil {
			return
		}
		defer c.Close()
		fmt.Fprint(rw, "HTTP/1.1 200 Connection Established\r\n\r\n")
		rw.Flush()
		_, e = http.ReadRequest(rw.Reader)
		if e != nil {
			return
		}
		fmt.Fprintf(rw, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(marker), marker)
		rw.Flush()
	}))
}
func brokerClient(t *testing.T, b *Broker) *http.Client {
	t.Helper()
	u, _ := url.Parse(b.URL())
	tr := &http.Transport{Proxy: http.ProxyURL(u)}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: 3 * time.Second}
}
func TestIndependentRoutesAndNoDirectFallback(t *testing.T) {
	var direct atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { direct.Add(1); fmt.Fprint(w, "DIRECT") }))
	defer origin.Close()
	var wg sync.WaitGroup
	for _, agent := range []string{"codex", "claude", "agy"} {
		agent := agent
		p := fakeProxy(t, agent)
		defer p.Close()
		b, e := NewBroker(p.URL, Credentials{})
		if e != nil {
			t.Fatal(e)
		}
		defer b.Close()
		client := brokerClient(t, b)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 5; i++ {
				r, e := client.Get(origin.URL)
				if e != nil {
					t.Error(e)
					return
				}
				body, _ := io.ReadAll(r.Body)
				r.Body.Close()
				if string(body) != agent {
					t.Errorf("route mixed: %s", body)
				}
			}
		}()
	}
	wg.Wait()
	if direct.Load() != 0 {
		t.Fatal("origin reached directly")
	}
	p := fakeProxy(t, "healthy")
	b, e := NewBroker(p.URL, Credentials{})
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	client := brokerClient(t, b)
	p.Close()
	r, e := client.Get(origin.URL)
	if e != nil {
		t.Fatal(e)
	}
	defer r.Body.Close()
	if r.StatusCode != 502 || direct.Load() != 0 || b.Failures() != 1 {
		t.Fatal("proxy failure did not fail closed")
	}
}
func TestBrokerAuthAndTelemetryPrivacy(t *testing.T) {
	p := fakeProxy(t, "ok")
	defer p.Close()
	b, e := NewBroker(p.URL, Credentials{})
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	r, e := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", b.Port()))
	if e != nil {
		t.Fatal(e)
	}
	r.Body.Close()
	if r.StatusCode != 407 {
		t.Fatal("unauthenticated proxy")
	}
	s, e := OpenStore(privateDir(t))
	if e != nil {
		t.Fatal(e)
	}
	b.SetMetricsHandler(func(raw []byte) error { _, e := s.ImportEvent("claude", raw); return e })
	req, _ := http.NewRequest("POST", fmt.Sprintf("http://127.0.0.1:%d/v1/metrics", b.Port()), strings.NewReader(`{}`))
	r, e = http.DefaultClient.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	r.Body.Close()
	if r.StatusCode != 403 {
		t.Fatal("unauthenticated collector")
	}
	req, _ = http.NewRequest("POST", fmt.Sprintf("http://127.0.0.1:%d/v1/metrics", b.Port()), strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+b.TelemetryToken())
	r, e = http.DefaultClient.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	r.Body.Close()
	if r.StatusCode != 200 {
		t.Fatal("authorized metrics rejected")
	}
}
func TestConnectAndCloseActiveTunnel(t *testing.T) {
	upstream, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer upstream.Close()
	go func() {
		c, e := upstream.Accept()
		if e != nil {
			return
		}
		defer c.Close()
		br := bufio.NewReader(c)
		http.ReadRequest(br)
		fmt.Fprint(c, "HTTP/1.1 200 OK\r\n\r\n")
		io.Copy(c, br)
	}()
	b, e := NewBroker("http://"+upstream.Addr().String(), Credentials{})
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	client, e := net.Dial("tcp", b.listener.Addr().String())
	if e != nil {
		t.Fatal(e)
	}
	defer client.Close()
	client.SetDeadline(time.Now().Add(2 * time.Second))
	u, _ := url.Parse(b.URL())
	req := &http.Request{Method: "CONNECT", URL: &url.URL{Opaque: "target.test:443"}, Host: "target.test:443", Header: make(http.Header)}
	password, _ := u.User.Password()
	req.Header.Set("Proxy-Authorization", "Basic "+basic("agentproxy", password))
	req.Write(client)
	br := bufio.NewReader(client)
	resp, e := http.ReadResponse(br, req)
	if e != nil || resp.StatusCode != 200 {
		t.Fatalf("CONNECT: %v", e)
	}
	client.Write([]byte("ping"))
	buf := make([]byte, 4)
	if _, e = io.ReadFull(br, buf); e != nil || string(buf) != "ping" {
		t.Fatal("tunnel not forwarding")
	}
	b.Close()
	if _, e = br.ReadByte(); e == nil {
		t.Fatal("stopped tunnel remained open")
	}
}
func TestSOCKSRemoteDNSAndCredentials(t *testing.T) {
	l, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	observed := make(chan string, 1)
	go func() {
		c, e := l.Accept()
		if e != nil {
			return
		}
		defer c.Close()
		read := func(n int) []byte { b := make([]byte, n); io.ReadFull(c, b); return b }
		g := read(3)
		if string(g) != string([]byte{5, 1, 2}) {
			observed <- "bad-auth-method"
			return
		}
		c.Write([]byte{5, 2})
		h := read(2)
		user := read(int(h[1]))
		n := read(1)
		pass := read(int(n[0]))
		if string(user) != "user" || string(pass) != "pass" {
			observed <- "bad-credentials"
			return
		}
		c.Write([]byte{1, 0})
		head := read(5)
		if head[3] != 3 {
			observed <- "not-remote-dns"
			return
		}
		host := read(int(head[4]))
		read(2)
		observed <- string(host)
		c.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 1})
		http.ReadRequest(bufio.NewReader(c))
		fmt.Fprint(c, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok")
	}()
	b, e := NewBroker("socks5://"+l.Addr().String(), Credentials{Username: "user", Password: "pass"})
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	r, e := brokerClient(t, b).Get("http://does-not-resolve.invalid/")
	if e != nil {
		t.Fatal(e)
	}
	r.Body.Close()
	if host := <-observed; host != "does-not-resolve.invalid" {
		t.Fatal(host)
	}
}
func TestUsageDedupePersistenceAndNoContent(t *testing.T) {
	dir := privateDir(t)
	s, e := OpenStore(dir)
	if e != nil {
		t.Fatal(e)
	}
	event := func(input int) []byte {
		return []byte(fmt.Sprintf(`{"method":"thread/tokenUsage/updated","params":{"threadId":"PRIVATE-THREAD","model":"test-model","tokenUsage":{"total":{"inputTokens":%d,"outputTokens":3,"cachedInputTokens":2}},"prompt":"PRIVATE-PROMPT","apiKey":"PRIVATE-KEY"}}`, input))
	}
	for _, n := range []int{10, 10, 8, 15} {
		if _, e = s.ImportEvent("codex", event(n)); e != nil {
			t.Fatal(e)
		}
	}
	if len(s.Usage()) != 1 || s.Usage()[0].Counts.Input != 15 {
		t.Fatal("cumulative duplicated")
	}
	s, e = OpenStore(dir)
	if e != nil {
		t.Fatal(e)
	}
	s.ImportEvent("codex", event(15))
	if s.Usage()[0].Counts.Input != 15 {
		t.Fatal("restart duplicated")
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "state.json"))
	for _, secret := range []string{"PRIVATE-THREAD", "PRIVATE-PROMPT", "PRIVATE-KEY"} {
		if strings.Contains(string(raw), secret) {
			t.Fatal("persisted private content")
		}
	}
	agy := []byte(`{"event":"result","result":{"conversation_id":"test-conversation","response":"PRIVATE-RESPONSE","usage":{"input_tokens":12,"output_tokens":4,"thinking_tokens":2,"cache_read_tokens":3}}}`)
	s.ImportEvent("agy", agy)
	s.ImportEvent("agy", agy)
	rows := s.Usage()
	if len(rows) != 2 || rows[1].Counts.Input != 12 || rows[1].Model != "unknown" {
		t.Fatal("agy parsing")
	}
	if _, e = s.ImportEvent("codex", event(-10)); e == nil {
		t.Fatal("negative counts accepted")
	}
}
func TestOTELCumulativeAndDelta(t *testing.T) {
	s, e := OpenStore(privateDir(t))
	if e != nil {
		t.Fatal(e)
	}
	event := func(temporality int, start, at string, n int) []byte {
		return []byte(fmt.Sprintf(`{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{"name":"claude_code.token.usage","sum":{"aggregationTemporality":%d,"dataPoints":[{"startTimeUnixNano":"%s","timeUnixNano":"%s","asInt":"%d","attributes":[{"key":"session.id","value":{"stringValue":"session"}},{"key":"model","value":{"stringValue":"claude-test"}},{"key":"type","value":{"stringValue":"input"}}]}]}}]}]}]}`, temporality, start, at, n))
	}
	for _, v := range [][]byte{event(2, "1", "2", 10), event(2, "1", "2", 10), event(2, "1", "3", 20), event(2, "4", "5", 5), event(1, "6", "7", 3), event(1, "6", "7", 3)} {
		ok, e := s.ImportEvent("claude", v)
		if e != nil || !ok {
			t.Fatalf("OTEL %v", e)
		}
	}
	if got := s.Usage()[0].Counts.Input; got != 28 {
		t.Fatalf("usage=%d", got)
	}
}
func TestConfigValidationAndAtomicPreservation(t *testing.T) {
	s, e := OpenStore(privateDir(t))
	if e != nil {
		t.Fatal(e)
	}
	c := DefaultConfig()
	c.Profiles = []Profile{{ID: "test", Name: "test", Endpoint: "http://user:secret@localhost:1234"}}
	if e = s.SetConfig(c); e == nil {
		t.Fatal("URL secrets accepted")
	}
	if len(s.Config().Profiles) != 0 {
		t.Fatal("failed save changed config")
	}
	c.Profiles[0].Endpoint = "socks5://127.0.0.1:1234"
	c.Agents[0].ProfileID = "test"
	if e = s.SetConfig(c); e != nil {
		t.Fatal(e)
	}
}

func basic(u, p string) string { return base64.StdEncoding.EncodeToString([]byte(u + ":" + p)) }

func privateDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "private")
	if e := os.Mkdir(dir, 0700); e != nil {
		t.Fatal(e)
	}
	return dir
}

func TestCumulativeModelSwitchDoesNotDoubleCount(t *testing.T) {
	s, e := OpenStore(privateDir(t))
	if e != nil {
		t.Fatal(e)
	}
	s.Record("codex", "first", "codex-app-server", "thread", "", Counts{Input: 10}, true, "input")
	s.Record("codex", "second", "codex-app-server", "thread", "", Counts{Input: 15}, true, "input")
	rows := s.Usage()
	if len(rows) != 2 || rows[0].Counts.Input != 10 || rows[1].Counts.Input != 5 {
		t.Fatal("model switch duplicated thread totals")
	}
	if len(rows[0].Available) != 1 || rows[0].Available[0] != "input" {
		t.Fatal("unknown fields marked known")
	}
}

func TestTLSRemainsEndToEndAndUpstreamTLSIsVerified(t *testing.T) {
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "" {
			t.Error("proxy auth reached target")
		}
		fmt.Fprint(w, "end-to-end")
	}))
	defer target.Close()
	var tunnels atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "Basic "+basic("upstream-user", "upstream-password") {
			http.Error(w, "auth", 407)
			return
		}
		c, e := net.Dial("tcp", r.Host)
		if e != nil {
			http.Error(w, "target", 502)
			return
		}
		defer c.Close()
		client, rw, e := w.(http.Hijacker).Hijack()
		if e != nil {
			return
		}
		defer client.Close()
		tunnels.Add(1)
		fmt.Fprint(rw, "HTTP/1.1 200 OK\r\n\r\n")
		rw.Flush()
		done := make(chan struct{})
		go func() { io.Copy(c, rw); c.Close(); close(done) }()
		io.Copy(client, c)
		client.Close()
		<-done
	}))
	defer upstream.Close()
	b, e := NewBroker(upstream.URL, Credentials{Username: "upstream-user", Password: "upstream-password"})
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	client := brokerClient(t, b)
	roots := x509.NewCertPool()
	roots.AddCert(target.Certificate())
	client.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	response, e := client.Get(target.URL)
	if e != nil {
		t.Fatal(e)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if string(body) != "end-to-end" || tunnels.Load() != 1 {
		t.Fatal("TLS was not tunneled")
	}
	client.Transport.(*http.Transport).CloseIdleConnections()
	untrusted := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("untrusted proxy accepted") }))
	defer untrusted.Close()
	rejected, e := NewBroker(untrusted.URL, Credentials{})
	if e != nil {
		t.Fatal(e)
	}
	defer rejected.Close()
	response, e = brokerClient(t, rejected).Get("http://unused.invalid/")
	if e != nil {
		t.Fatal(e)
	}
	response.Body.Close()
	if response.StatusCode != 502 {
		t.Fatal("untrusted upstream certificate did not fail closed")
	}
}
func TestStateSymlinkIsRejected(t *testing.T) {
	dir := privateDir(t)
	other := filepath.Join(t.TempDir(), "other")
	os.WriteFile(other, []byte("PRIVATE"), 0600)
	os.Symlink(other, filepath.Join(dir, "state.json"))
	if _, e := OpenStore(dir); e == nil {
		t.Fatal("state symlink accepted")
	}
}
