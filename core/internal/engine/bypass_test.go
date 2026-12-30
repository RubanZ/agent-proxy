package engine

import (
	"context"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestBypassLocalDefaults(t *testing.T) {
	policy, err := DefaultBypass().compile()
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"127.0.0.1", "127.255.0.1", "::1", "LOCALHOST.", "localhost", "10.9.8.7", "172.16.0.0", "172.31.255.255", "192.168.10.1", "::ffff:192.168.0.1", "fc00::", "fdff::42"} {
		if _, ok := policy.direct(net.JoinHostPort(host, "8080")); !ok {
			t.Errorf("%s should be direct", host)
		}
	}
	for _, host := range []string{"172.15.255.255", "172.32.0.0", "192.169.0.1", "169.254.169.254", "fe80::1%lo0", "100.64.1.1", "::", "8.8.8.8", "example.org", "localhost.example", "cdn.localhost", "10.0.0.1.example", "127.1"} {
		if _, ok := policy.direct(net.JoinHostPort(host, "443")); ok {
			t.Errorf("%s leaked", host)
		}
	}
	for _, target := range []string{"[::1]:https", "127.0.0.1:0", "localhost:65536", "10.1.1.1", "127.0.0.1:81\r\n"} {
		if _, ok := policy.direct(target); ok {
			t.Errorf("accepted %q", target)
		}
	}
}

func TestBypassCustomRules(t *testing.T) {
	p, err := (Bypass{Rules: []string{" 203.0.113.8 ", "2001:db8::/48", "192.0.2.1 - 192.0.2.9", "2001:db9::1-2001:db9::3", "198.51.100.128/25"}}).compile()
	if err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]bool{"localhost": false, "127.0.0.1": false, "::1": false, "10.0.0.1": false, "192.0.2.1": true, "192.0.2.9": true, "192.0.2.10": false, "::ffff:203.0.113.8": true, "203.0.113.9": false, "198.51.100.127": false, "198.51.100.255": true, "2001:db8:1::1": false, "2001:db8::1": true, "2001:db9::2": true, "2001:db9::4": false} {
		if _, ok := p.direct(net.JoinHostPort(host, "80")); ok != want {
			t.Errorf("wrong route %s", host)
		}
	}
	for _, bad := range []string{"*", "0.0.0.0/0", "::/0", "10.0.0.1/8", "10.1.2.3/33", "hostname", "1.2.3.4:80", "::1%foo", "::2-::1", "::1-10.0.0.1", "10.0.0.1/24-10.0.0.2", "", "10.0.0.1\n*"} {
		if _, err := (Bypass{Rules: []string{bad}}).compile(); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestBypassPersistence(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// Upgrade an old database without a bypass field.
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{"configRevision":9}`), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Bypass(); !reflect.DeepEqual(got, DefaultBypass()) {
		t.Fatal(got)
	}
	before, rev := s.ConfigSnapshot()
	rules := Bypass{Rules: []string{" 192.0.2.1 ", "192.0.2.1", "2001:0db8::/32"}}
	if err = s.SetBypass(rules); err != nil {
		t.Fatal(err)
	}
	rules.Rules[0] = "10.0.0.0/8"
	snapshot := s.Bypass()
	snapshot.Rules[0] = "::1"
	if err = s.SetBypass(Bypass{Rules: []string{"*"}}); err == nil {
		t.Fatal("invalid update")
	}
	want := Bypass{Rules: []string{"192.0.2.1", "2001:db8::/32"}}
	if !reflect.DeepEqual(s.Bypass(), want) {
		t.Fatal(s.Bypass())
	}
	reopened, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.Bypass(); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	if c, r := reopened.ConfigSnapshot(); !reflect.DeepEqual(c, before) || r != rev {
		t.Fatal("profile state changed")
	}
}

func TestBypassNoFallback(t *testing.T) {
	upstream, _ := url.Parse("http://proxy.invalid:8080")
	policy, _ := DefaultBypass().compile()
	b := Broker{endpoint: upstream, bypass: policy}
	for target, want := range map[string]string{"localhost:37777": "127.0.0.1:37777", "10.0.0.1:443": "10.0.0.1:443", "[::1]:8080": "[::1]:8080", "api.example.org:443": upstream.Host, "203.0.113.2:443": upstream.Host} {
		attempts := 0
		_, err := b.dialWith(context.Background(), target, func(ctx context.Context, network, addr string) (net.Conn, error) {
			attempts++
			if network != "tcp" || addr != want {
				t.Errorf("%s dialed %s", target, addr)
			}
			return nil, errors.New("offline")
		})
		if err == nil || attempts != 1 {
			t.Errorf("%s attempts %d", target, attempts)
		}
	}
}

func TestBypassDomains(t *testing.T) {
	b := Bypass{Rules: []string{" *.Example.Org. ", "host-name.example", "example.net", "*.example.org", "10.0.0.0/8", "xn--e1afmkfd.xn--p1ai"}}
	p, err := b.compile()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"*.example.org", "host-name.example", "example.net", "10.0.0.0/8", "xn--e1afmkfd.xn--p1ai"}
	if !reflect.DeepEqual(p.settings.Rules, want) {
		t.Fatalf("%v", p.settings.Rules)
	}
	for _, name := range []string{"API.example.org", "internal.api.EXAMPLE.org.", "host-name.example", "example.net", "xn--e1afmkfd.xn--p1ai", "10.0.0.1"} {
		if addr, ok := p.direct(name + ":8443"); !ok || !strings.EqualFold(addr, name+":8443") {
			t.Errorf("%s matched as %q", name, addr)
		}
	}
	for _, name := range []string{"example.org", "badexample.org", "x.example.org.evil", "x.example.net", "a.host-name.example", "a..example.org", "*.example.org", "-x.example.org", "x.example.org..", "x.example.org@evil", "x/example.org", "[api.example.org]", "127.0.0.1"} {
		if _, ok := p.direct(name + ":443"); ok {
			t.Errorf("wrong direct route for %q", name)
		}
	}
	for _, rule := range []string{"*", "*.*", "*.org", "api.*.example.org", "*example.org", "bad..example.org", ".example.org", "-api.example.org", "x-.example.org", "*.127.0.0.1", "127.0.0.999", "127.1", "https://example.org", "example.org:443", "user@example.org", "example.org/path", "example.org?x", strings.Repeat("a", 64) + ".example.org", strings.Repeat("a.", 127) + "org"} {
		if _, err := (Bypass{Rules: []string{rule}}).compile(); err == nil {
			t.Errorf("accepted %q", rule)
		}
	}
}

func TestBypassDomainDialFailureStaysOnChosenRoute(t *testing.T) {
	upstream, _ := url.Parse("http://proxy.invalid:8080")
	p, err := (Bypass{Localhost: true, PrivateNetworks: true, Rules: []string{"*.example.org", "internal.example"}}).compile()
	if err != nil {
		t.Fatal(err)
	}
	b := Broker{endpoint: upstream, bypass: p}
	for target, want := range map[string]string{"a.b.example.org:443": "a.b.example.org:443", "internal.example:80": "internal.example:80", "example.org:443": upstream.Host, "unrelated.example:80": upstream.Host} {
		calls := 0
		_, err := b.dialWith(context.Background(), target, func(_ context.Context, network, addr string) (net.Conn, error) {
			calls++
			if network != "tcp" || addr != want {
				t.Errorf("%s dialed %s", target, addr)
			}
			return nil, errors.New("offline")
		})
		if err == nil || calls != 1 {
			t.Errorf("%s fallback, attempts %d", target, calls)
		}
	}
}

func TestBypassUpgradeAndUnixOptOut(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{"bypass":{"localhost":false,"privateNetworks":true,"rules":["192.0.2.1"]}}`), 0600); err != nil {
		t.Fatal(err)
	}
	open := func() *Store {
		t.Helper()
		s, err := OpenStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	want := Bypass{PrivateNetworks: true, UnixSockets: runtime.GOOS == "darwin", Rules: []string{"192.0.2.1"}}
	if !reflect.DeepEqual(s.Bypass(), want) {
		t.Fatal(s.Bypass())
	}
	want.UnixSockets = false
	want.Rules = append(want.Rules, "*.example.org")
	if err := s.SetBypass(want); err != nil {
		t.Fatal(err)
	}
	if got := open().Bypass(); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}
