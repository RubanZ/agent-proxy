package engine

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Endpoint string `json:"endpoint,omitempty"`
	Options  string `json:"options,omitempty"`
}
type SecretReader func(string) (Credentials, error)
type Broker struct {
	bypass      bypassPolicy
	listener    net.Listener
	server      *http.Server
	transport   *http.Transport
	endpoint    *url.URL
	credentials Credentials
	token       string
	mu          sync.Mutex
	connections map[net.Conn]bool
	closed      bool
	failures    int
	onMetrics   func([]byte) error
	onAddons    http.Handler
	engineClose func()
}

func randomID() string {
	b := make([]byte, 24)
	if _, e := rand.Read(b); e != nil {
		panic(e)
	}
	return hex.EncodeToString(b)
}
func NewBroker(endpoint string, credentials Credentials) (*Broker, error) {
	return NewBrokerWithEngineFile(endpoint, credentials, "")
}
func NewBrokerWithEngineFile(endpoint string, credentials Credentials, engineFile string) (*Broker, error) {
	return NewBrokerForLaunch(endpoint, credentials, engineFile, Bypass{})
}

func NewBrokerForLaunch(endpoint string, credentials Credentials, engineFile string, bypass Bypass) (*Broker, error) {
	policy, err := bypass.compile()
	if err != nil {
		return nil, err
	}
	return newBroker(endpoint, credentials, engineFile, policy)
}

func newBroker(endpoint string, credentials Credentials, engineFile string, policy bypassPolicy) (*Broker, error) {
	if isConnectionLink(endpoint) {
		upstream, auth, closeEngine, err := startConnectionEngineFile(endpoint, credentials, engineFile)
		if err != nil {
			return nil, err
		}
		b, err := newBroker(upstream, auth, "", policy)
		if err != nil {
			closeEngine()
			return nil, err
		}
		b.engineClose = closeEngine
		return b, nil
	}
	u, e := url.Parse(endpoint)
	if e != nil {
		return nil, e
	}
	if u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5" {
		return nil, errors.New("неподдерживаемый тип прокси")
	}
	l, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		return nil, e
	}
	b := &Broker{bypass: policy, listener: l, endpoint: u, credentials: credentials, token: randomID(), connections: map[net.Conn]bool{}}
	// HTTP and CONNECT share the same route decision. Neither path retries on the other route.
	b.transport = &http.Transport{DialContext: b.dial, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}, MaxIdleConns: 16, IdleConnTimeout: 30 * time.Second, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 30 * time.Second, DisableKeepAlives: true}
	b.server = &http.Server{Handler: b, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 32768}
	go b.server.Serve(l)
	return b, nil
}
func (b *Broker) URL() string {
	return "http://agentproxy:" + b.token + "@" + b.listener.Addr().String()
}
func (b *Broker) SetMetricsHandler(handler func([]byte) error) {
	b.mu.Lock()
	b.onMetrics = handler
	b.mu.Unlock()
}

// AddonPath is served on the launch port itself and never forwarded to a proxy.
const AddonPath = "/v1/addons/"

// SetAddonHandler installs the add-on endpoint. The handler checks its own token:
// the proxy token is inherited by every child process, so it must not open keys.
// Its transport follows the launch route; MCP answers may take longer than 30s.
func (b *Broker) SetAddonHandler(build func(http.RoundTripper) http.Handler) {
	transport := b.transport.Clone()
	transport.ResponseHeaderTimeout = 0
	handler := build(transport)
	b.mu.Lock()
	b.onAddons = handler
	b.mu.Unlock()
}
func (b *Broker) TelemetryToken() string { return b.token }
func (b *Broker) Port() int              { return b.listener.Addr().(*net.TCPAddr).Port }
func (b *Broker) Failures() int          { b.mu.Lock(); defer b.mu.Unlock(); return b.failures }
func (b *Broker) failure()               { b.mu.Lock(); b.failures++; b.mu.Unlock() }
func (b *Broker) track(c net.Conn) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		c.Close()
		return false
	}
	b.connections[c] = true
	return true
}
func (b *Broker) untrack(c net.Conn) { b.mu.Lock(); delete(b.connections, c); b.mu.Unlock(); c.Close() }
func (b *Broker) Close() {
	b.mu.Lock()
	b.closed = true
	for c := range b.connections {
		c.Close()
	}
	b.mu.Unlock()
	b.server.Close()
	b.transport.CloseIdleConnections()
	if b.engineClose != nil {
		b.engineClose()
	}
}
func (b *Broker) dial(ctx context.Context, network, target string) (net.Conn, error) {
	d := net.Dialer{Timeout: 8 * time.Second}
	return b.dialWith(ctx, target, d.DialContext)
}

func (b *Broker) dialWith(ctx context.Context, target string, dial func(context.Context, string, string) (net.Conn, error)) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if address, ok := b.bypass.direct(target); ok {
		c, e := dial(ctx, "tcp", address)
		if e != nil {
			return nil, errors.New("адрес из списка исключений недоступен")
		}
		return b.tracked(c)
	}
	c, e := dial(ctx, "tcp", b.endpoint.Host)
	if e != nil {
		return nil, errors.New("выбранный прокси недоступен")
	}
	if b.endpoint.Scheme == "https" {
		tc := tls.Client(c, &tls.Config{ServerName: b.endpoint.Hostname(), MinVersion: tls.VersionTLS12})
		if e = tc.HandshakeContext(ctx); e != nil {
			c.Close()
			return nil, errors.New("TLS прокси отклонён")
		}
		c = tc
	}
	c.SetDeadline(time.Now().Add(10 * time.Second))
	if b.endpoint.Scheme == "socks5" {
		e = socksConnect(c, target, b.credentials)
	} else {
		var tunnel net.Conn
		tunnel, e = httpConnect(c, target, b.credentials)
		if e == nil {
			c = tunnel
		}
	}
	if e != nil {
		c.Close()
		return nil, errors.New("прокси отклонил туннель")
	}
	c.SetDeadline(time.Time{})
	return b.tracked(c)
}
func (b *Broker) tracked(c net.Conn) (net.Conn, error) {
	if !b.track(c) {
		return nil, errors.New("маршрут остановлен")
	}
	return &trackedConn{Conn: c, close: func() { b.untrack(c) }}, nil
}

type trackedConn struct {
	net.Conn
	close func()
}

func (c *trackedConn) Close() error { c.close(); return nil }

// A server-first protocol (such as SSH) can send data in the same read as
// the last CONNECT header. Continue reading through that buffer.
type tunnelConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *tunnelConn) Read(p []byte) (int, error) { return c.reader.Read(p) }
func (c *tunnelConn) CloseWrite() error {
	if half, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return c.Close()
}

func httpConnect(c net.Conn, target string, cred Credentials) (net.Conn, error) {
	if strings.ContainsAny(target, "\r\n") {
		return nil, errors.New("invalid target")
	}
	req := &http.Request{Method: "CONNECT", URL: &url.URL{Opaque: target}, Host: target, Header: make(http.Header)}
	if cred.Username != "" || cred.Password != "" {
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(cred.Username+":"+cred.Password)))
	}
	if e := req.Write(c); e != nil {
		return nil, e
	}
	br := bufio.NewReader(c)
	resp, e := http.ReadResponse(br, req)
	if e != nil {
		return nil, e
	}
	if resp.StatusCode != 200 {
		return nil, errors.New("CONNECT rejected")
	}
	if br.Buffered() != 0 {
		return &tunnelConn{Conn: c, reader: br}, nil
	}
	return c, nil
}
func socksConnect(c net.Conn, target string, cred Credentials) error {
	methods := []byte{5, 1, 0}
	if cred.Username != "" || cred.Password != "" {
		methods = []byte{5, 1, 2}
	}
	if _, e := c.Write(methods); e != nil {
		return e
	}
	r := make([]byte, 2)
	if _, e := io.ReadFull(c, r); e != nil {
		return e
	}
	if r[0] != 5 {
		return errors.New("SOCKS version")
	}
	if r[1] == 2 {
		if len(cred.Username) > 255 || len(cred.Password) > 255 {
			return errors.New("SOCKS credentials too long")
		}
		msg := append([]byte{1, byte(len(cred.Username))}, []byte(cred.Username)...)
		msg = append(msg, byte(len(cred.Password)))
		msg = append(msg, []byte(cred.Password)...)
		if _, e := c.Write(msg); e != nil {
			return e
		}
		if _, e := io.ReadFull(c, r); e != nil {
			return e
		}
		if r[1] != 0 {
			return errors.New("SOCKS auth")
		}
	} else if r[1] != 0 || len(methods) == 3 && methods[2] == 2 {
		return errors.New("SOCKS authentication refused")
	}
	host, port, e := net.SplitHostPort(target)
	if e != nil {
		return e
	}
	p, e := strconv.Atoi(port)
	if e != nil || p < 1 || p > 65535 {
		return errors.New("port")
	}
	msg := []byte{5, 1, 0}
	ip := net.ParseIP(host)
	if ip4 := ip.To4(); ip4 != nil {
		msg = append(msg, 1)
		msg = append(msg, ip4...)
	} else if ip != nil {
		msg = append(msg, 4)
		msg = append(msg, ip.To16()...)
	} else {
		if len(host) > 255 {
			return errors.New("hostname too long")
		}
		msg = append(msg, 3, byte(len(host)))
		msg = append(msg, []byte(host)...)
	}
	msg = binary.BigEndian.AppendUint16(msg, uint16(p))
	if _, e = c.Write(msg); e != nil {
		return e
	}
	head := make([]byte, 4)
	if _, e = io.ReadFull(c, head); e != nil {
		return e
	}
	if head[0] != 5 || head[1] != 0 {
		return errors.New("SOCKS rejected")
	}
	n := 0
	switch head[3] {
	case 1:
		n = 4
	case 4:
		n = 16
	case 3:
		if _, e = io.ReadFull(c, r[:1]); e != nil {
			return e
		}
		n = int(r[0])
	default:
		return errors.New("SOCKS address")
	}
	_, e = io.CopyN(io.Discard, c, int64(n+2))
	return e
}
func stripHop(h http.Header) {
	for _, k := range strings.Split(h.Get("Connection"), ",") {
		h.Del(strings.TrimSpace(k))
	}
	for _, k := range []string{"Proxy-Authorization", "Proxy-Authenticate", "Connection", "Keep-Alive", "TE", "Trailer", "Transfer-Encoding", "Upgrade"} {
		h.Del(k)
	}
}
func (b *Broker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Clients that ignore a port-qualified NO_PROXY send our own address through us.
	if strings.HasPrefix(r.URL.Path, AddonPath) && r.Method != "CONNECT" && (!r.URL.IsAbs() || b.listener != nil && r.URL.Host == b.listener.Addr().String()) {
		b.mu.Lock()
		handler := b.onAddons
		b.mu.Unlock()
		if handler == nil {
			http.Error(w, "forbidden", 403)
			return
		}
		handler.ServeHTTP(w, r)
		return
	}
	// Some OTLP clients ignore a port-qualified NO_PROXY. Never forward our
	// own metrics (or the bearer token) to a profile when localhost is off.
	if r.URL.Path == "/v1/metrics" && r.Method == "POST" && (!r.URL.IsAbs() || b.listener != nil && r.URL.Host == b.listener.Addr().String()) {
		b.mu.Lock()
		handler := b.onMetrics
		b.mu.Unlock()
		expected := "Bearer " + b.token
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(expected)) != 1 || handler == nil {
			http.Error(w, "forbidden", 403)
			return
		}
		raw, e := io.ReadAll(io.LimitReader(r.Body, 2<<20))
		if e != nil || len(raw) >= 2<<20 {
			http.Error(w, "payload rejected", 413)
			return
		}
		if e = handler(raw); e != nil {
			http.Error(w, "metrics rejected", 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, "{}")
		return
	}

	expected := "Basic " + base64.StdEncoding.EncodeToString([]byte("agentproxy:"+b.token))
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Proxy-Authorization")), []byte(expected)) != 1 {
		w.Header().Set("Proxy-Authenticate", `Basic realm="AgentProxy Dev"`)
		http.Error(w, "proxy authentication required", 407)
		return
	}
	if r.Method == "CONNECT" {
		if _, _, e := net.SplitHostPort(r.Host); e != nil {
			http.Error(w, "invalid target", 400)
			return
		}
		upstream, e := b.dial(r.Context(), "tcp", r.Host)
		if e != nil {
			b.failure()
			http.Error(w, "selected route unavailable", 502)
			return
		}
		client, rw, e := w.(http.Hijacker).Hijack()
		if e != nil {
			upstream.Close()
			return
		}
		if !b.track(client) {
			upstream.Close()
			return
		}
		defer b.untrack(client)
		defer upstream.Close()
		fmt.Fprint(rw, "HTTP/1.1 200 Connection Established\r\n\r\n")
		rw.Flush()
		done := make(chan struct{})
		go func() { io.Copy(upstream, rw); upstream.Close(); close(done) }()
		io.Copy(client, upstream)
		client.Close()
		<-done
		return
	}
	if r.URL.Scheme != "http" || r.URL.Host == "" || r.URL.User != nil {
		http.Error(w, "HTTP proxy request required", 400)
		return
	}
	out := r.Clone(r.Context())
	out.RequestURI = ""
	stripHop(out.Header)
	resp, e := b.transport.RoundTrip(out)
	if e != nil {
		b.failure()
		http.Error(w, "selected route unavailable", 502)
		return
	}
	defer resp.Body.Close()
	stripHop(resp.Header)
	for k, v := range resp.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}
