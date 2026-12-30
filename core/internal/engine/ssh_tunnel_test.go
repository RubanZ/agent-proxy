package engine

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// An SSH server may send its version before the client sends any bytes.
// Deliver it in the same write as the HTTP response so ReadResponse reads ahead.
func TestSSHServerFirstThroughBroker(t *testing.T) {
	endpoint, _ := url.Parse("http://proxy.test:8080")
	policy, err := (Bypass{Rules: []string{"*.company.test", "192.0.2.0/24"}}).compile()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ target, route string }{
		{"git.company.test:22", "git.company.test:22"},
		{"git.sub.company.test:2222", "git.sub.company.test:2222"},
		{"192.0.2.4:2200", "192.0.2.4:2200"},
		{"company.test:22", endpoint.Host},
		{"git.company.test.evil.test:443", endpoint.Host},
		{"[2001:db8::1]:65535", endpoint.Host},
	} {
		t.Run(test.target, func(t *testing.T) {
			b := &Broker{endpoint: endpoint, bypass: policy, connections: map[net.Conn]bool{}}
			const banner = "SSH-2.0-Example\r\n"
			calls := 0
			c, err := b.dialWith(context.Background(), test.target, func(_ context.Context, network, addr string) (net.Conn, error) {
				calls++
				if network != "tcp" || addr != test.route {
					t.Fatalf("dial %s %s", network, addr)
				}
				local, remote := net.Pipe()
				remote.SetDeadline(time.Now().Add(3 * time.Second))
				go func() {
					defer remote.Close()
					head := ""
					if addr == endpoint.Host {
						req, err := http.ReadRequest(bufio.NewReader(remote))
						if err != nil || req.Method != "CONNECT" || req.Host != test.target || req.Header.Get("Proxy-Authorization") != "" {
							t.Error("wrong upstream request")
							return
						}
						head = "HTTP/1.1 200 Connection Established\r\n\r\n"
					}
					fmt.Fprint(remote, head+banner)
					io.CopyN(remote, remote, 4)
				}()
				return local, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(3 * time.Second))
			buf := make([]byte, len(banner))
			if _, err := io.ReadFull(c, buf); err != nil || string(buf) != banner {
				t.Fatalf("missing banner %q, err=%v", buf, err)
			}
			if _, err := io.WriteString(c, "ping"); err != nil {
				t.Fatal(err)
			}
			if _, err := io.ReadFull(c, buf[:4]); err != nil || string(buf[:4]) != "ping" || calls != 1 {
				t.Fatalf("relay failed: %v, dials=%d", err, calls)
			}
		})
	}
}

func TestSSHOnlyAcceptsSessionBroker(t *testing.T) {
	token := strings.Repeat("a", 48)
	valid := "http://agentproxy:" + token + "@127.0.0.1:12345"
	if addr, secret, err := sshBroker(valid); err != nil || addr != "127.0.0.1:12345" || secret != token {
		t.Fatal("valid broker rejected")
	}
	for _, bad := range []string{"", strings.Replace(valid, "127.0.0.1", "example.org", 1), strings.Replace(valid, "127.0.0.1", "localhost", 1), strings.Replace(valid, token, "short", 1), valid + "@127.0.0.1:443", valid + "/", valid + "?a", valid + "6", strings.Replace(valid, "12345", "0", 1)} {
		if _, _, err := sshBroker(bad); err == nil || strings.Contains(err.Error(), token) {
			t.Fatal("bad proxy accepted or secret disclosed")
		}
	}
	for _, host := range []string{"localhost:22", "git.test:22", "127.0.0.1:2222", "git.test.:443", "[::1]:65535"} {
		if !validSSHTarget(host) {
			t.Errorf("valid destination rejected: %s", host)
		}
	}
	for _, host := range []string{"git.test", "git.test:0", "git.test:65536", "x:22:23", "[git.test]:22", "-oArg:22", "a/b:22", "a;echo:22", "git.test:22\r\nHost:other", "foo bar:22", "user@host:22", "[fe80::1%en0]:22"} {
		if validSSHTarget(host) {
			t.Errorf("invalid destination accepted: %q", host)
		}
	}
}
