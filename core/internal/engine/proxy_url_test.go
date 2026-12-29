package engine

import (
	"strings"
	"testing"
)

func TestProxyURLContract(t *testing.T) {
	cases := []struct {
		url, endpoint, user, password string
		auth                          bool
	}{
		{"socks5://user:pass@proxy.example:1080", "socks5://proxy.example:1080", "user", "pass", true},
		{"https://u%40x:p%3A%40%2F%2525@proxy.example:443", "https://proxy.example:443", "u@x", "p:@/%25", true},
		{"SOCKS5://u%2540:p%252F@[2001:db8::1]:01080/", "socks5://[2001:db8::1]:1080", "u%40", "p%2F", true},
		{"https://u%C3%BCser%2540:p%3A%40%252F%F0%9F%94%90@proxy.example:443", "https://proxy.example:443", "uüser%40", "p:@%2F🔐", true},
		{"https://proxy.example:443", "https://proxy.example:443", "", "", false},
		{"socks5://:password@localhost:1080", "socks5://localhost:1080", "", "password", true},
		{"https://u:p@ss@proxy.example:443", "https://proxy.example:443", "u", "p@ss", true},
	}
	for _, c := range cases {
		p, e := ParseProxy(c.url)
		if e != nil {
			t.Fatal(e)
		}
		if p.Endpoint != c.endpoint || p.Username != c.user || p.Password != c.password || p.HasCredentials != c.auth {
			t.Fatal("parsed fields differ")
		}
		if strings.Contains(p.Endpoint, "@") {
			t.Fatal("credentials in endpoint")
		}
		again, e := ParseProxy(p.Endpoint)
		if e != nil || again.HasCredentials || again.Username != "" || again.Password != "" {
			t.Fatal("sanitized reopen retained credentials")
		}
	}
	for _, u := range []string{"", "proxy.example:123", "ftp://u:SECRET@h:1", "https://u:SECRET@host", "https://u:SECRET@host:0", "https://u:SECRET@host:65536", "https://u:%zz@h:1", "socks5://u:%00@h:1", "https://u:%FF@h:1", "https://%C0%AF:p@h:1", "socks5://::1:1080", "https://host:44/path", "https://host:44?token=SECRET", "https://host:+12", "https://u:SECRET@h:12\ntrailer"} {
		if _, e := ParseProxy(u); e == nil {
			t.Fatal("invalid URL accepted")
		} else if strings.Contains(e.Error(), "SECRET") || strings.Contains(e.Error(), u) && u != "" {
			t.Fatal("input leaked in error")
		}
	}
}
func TestCredentialBinding(t *testing.T) {
	c := Credentials{Username: "u", Password: "p", Endpoint: "https://first.example:443"}
	if !CredentialsMatchEndpoint(c, c.Endpoint) || CredentialsMatchEndpoint(c, "https://other.example:443") {
		t.Fatal("credentials migrated to another server")
	}
	c.Endpoint = ""
	if CredentialsMatchEndpoint(c, "https://first.example:443") {
		t.Fatal("unbound legacy credentials silently accepted")
	}
	if !CredentialsMatchEndpoint(Credentials{}, "https://any.example:443") {
		t.Fatal("anonymous route denied")
	}
}
