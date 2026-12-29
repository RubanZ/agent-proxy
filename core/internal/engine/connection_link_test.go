package engine

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const fixtureUUID = "00112233-4455-6677-8899-aabbccddeeff"

func fixtureLink(s string) string { return strings.ReplaceAll(s, "UUID", fixtureUUID) }
func TestConnectionLinksRoundTrip(t *testing.T) {
	vmess := base64.RawStdEncoding.EncodeToString([]byte(`{"v":"2","ps":"label","add":"example.invalid","port":"443","id":"` + fixtureUUID + `","aid":"0","net":"ws","type":"none","path":"/socket","host":"edge.invalid","tls":"tls"}`))
	cases := []string{
		"vless://UUID@example.invalid:443?security=tls&type=tcp&flow=xtls-rprx-vision#label",
		"vless://UUID@example.invalid:443?security=tls&type=tcp&headerType=none",
		"vless://UUID@[::1]:8443?security=reality&sni=example.invalid&pbk=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA&sid=0123&fp=chrome",
		"vless://UUID@example.invalid:443?security=tls&type=ws&path=%2Fa%3Fb%3D1&host=edge.invalid",
		"vless://UUID@example.invalid:443?security=tls&type=grpc&serviceName=tunnel",
		"trojan://synthetic%3Apass@example.invalid:443?sni=edge.invalid",
		"ss://" + base64.RawURLEncoding.EncodeToString([]byte("aes-128-gcm:synthetic:pass")) + "@example.invalid:443#label",
		"ss://chacha20-ietf-poly1305:synthetic@example.invalid:443",
		"vmess://" + vmess,
		"hy2://synthetic@example.invalid:443?obfs=salamander&obfs-password=synthetic&sni=edge.invalid",
		"hysteria2://synthetic@example.invalid:443",
		"hy2://synthetic:auth@example.invalid:443",
		"tuic://UUID:synthetic@example.invalid:443?congestion_control=bbr&udp_relay_mode=native&alpn=h3",
	}
	for _, raw := range cases {
		t.Run(strings.Split(raw, ":")[0], func(t *testing.T) {
			p, e := ParseProxy(fixtureLink(raw))
			if e != nil {
				t.Fatal(e)
			}
			c := Credentials{Username: p.Username, Password: p.Password, Options: p.Options, Endpoint: p.Endpoint}
			if e = ValidateProfileCredentials(p.Endpoint, c); e != nil {
				t.Fatal(e)
			}
			if strings.Contains(p.Endpoint, fixtureUUID) || strings.Contains(p.Endpoint, "synthetic") || strings.ContainsAny(p.Endpoint, "?#@") {
				t.Fatal("secret retained in public endpoint")
			}
			bare, e := ParseProxy(p.Endpoint)
			if e != nil || bare.HasCredentials || bare.Endpoint != p.Endpoint {
				t.Fatal("cannot reopen public endpoint")
			}
			if CredentialsMatchEndpoint(c, p.Endpoint+"0") {
				t.Fatal("secret moved to another address")
			}
		})
	}
}
func TestConnectionLinksRejectWithoutEcho(t *testing.T) {
	for _, raw := range []string{
		"vless://UUID@example.invalid:443?type=xhttp", "vless://UUID@example.invalid:443?type=kcp",
		"vless://UUID@example.invalid:443?security=tls&allowInsecure=1", "vless://UUID@example.invalid:443?security=tls&unknown=secret",
		"vless://UUID@example.invalid:443?type=ws&type=tcp", "vless://UUID@example.invalid:0",
		"vless://bad@example.invalid:443", "vless://UUID:secret@example.invalid:443", "vless://UUID@example.invalid:443?security=reality",
		"vless://UUID@example.invalid:443?type=ws&flow=xtls-rprx-vision&security=tls", "vless://UUID@example.invalid:443?security=none&sni=secret",
		"vless://UUID@example.invalid:443?type=tcp&path=secret", "vless://UUID@example.invalid:443?security=tls&fp=secret",
		"vless://UUID@example.invalid:443?type=ws&host=%0D%0Asecret", "trojan://secret@example.invalid:443?security=none",
		"ss://aes-128-gcm:secret@example.invalid:443?plugin=secret", "hy2://secret@example.invalid:443?insecure=1",
		"vmess://" + base64.StdEncoding.EncodeToString([]byte(`{"v":"2","add":"secret","port":443,"id":"bad","aid":64}`)),
		"tuic://bad:secret@example.invalid:443", "vless://UUID@example.invalid:443\nsecret", strings.Repeat("vless://", 600),
		"vless://UUID@example.invalid:443?headerType=http", "vless://UUID@example.invalid:443?type=ws&headerType=none",
	} {
		_, e := ParseProxy(fixtureLink(raw))
		if e == nil {
			t.Fatal("invalid fixture accepted")
		}
		if strings.Contains(e.Error(), "secret") || strings.Contains(e.Error(), fixtureUUID) {
			t.Fatal("error leaked input")
		}
	}
}

func TestVMessRejectsAmbiguousJSON(t *testing.T) {
	for _, raw := range []string{
		`{"v":"2","v":"2","add":"example.invalid","port":443,"id":"` + fixtureUUID + `"}`,
		`{"v":"2","add":"example.invalid","port":443,"id":"` + fixtureUUID + `","tls":true}`,
		`{"v":"2","add":"example.invalid","port":443,"id":"` + fixtureUUID + `","tls":null}`,
		`{"v":"2","add":"example.invalid","port":443,"id":"` + fixtureUUID + `"}{}`,
	} {
		if _, e := ParseProxy("vmess://" + base64.StdEncoding.EncodeToString([]byte(raw))); e == nil {
			t.Fatal("ambiguous VMess accepted")
		}
	}
}
func TestConnectionEngineMissingAndTampered(t *testing.T) {
	t.Setenv("AGENTPROXY_ENGINE_PATH", "relative/untrusted")
	if _, e := verifiedConnectionEngine(); e == nil {
		t.Fatal("relative path accepted")
	}
	path := t.TempDir() + "/sing-box"
	if e := os.WriteFile(path, []byte("untrusted"), 0700); e != nil {
		t.Fatal(e)
	}
	t.Setenv("AGENTPROXY_ENGINE_PATH", path)
	endpoint := "vless://example.invalid:443"
	if _, e := NewBroker(endpoint, Credentials{Username: fixtureUUID, Endpoint: endpoint}); !errors.Is(e, ErrConnectionEngine) {
		t.Fatal("untrusted engine accepted")
	}
	if _, e := verifiedConnectionEngine(); !errors.Is(e, ErrConnectionEngine) {
		t.Fatal("tampered engine not rejected by verifier")
	}
	t.Setenv("PATH", filepath.Dir(path)+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("AGENTPROXY_ENGINE_PATH", "")
	if _, e := NewBroker(endpoint, Credentials{Username: fixtureUUID, Endpoint: endpoint}); !errors.Is(e, ErrConnectionEngine) {
		t.Fatal("missing engine searched PATH")
	}
}

func TestLegacyProfileEndpointCompatibility(t *testing.T) {
	c := DefaultConfig()
	for _, endpoint := range []string{"http://EXAMPLE.invalid:080/", "https://example.invalid:443/", "socks5://example.invalid:01080"} {
		c.Profiles = []Profile{{ID: "legacy", Name: "Legacy", Endpoint: endpoint}}
		if ValidateConfig(c) != nil {
			t.Fatal("legacy endpoint compatibility changed")
		}
	}
	c.Profiles = []Profile{{ID: "link", Name: "Link", Endpoint: "vless://example.invalid:443?type=ws"}}
	if ValidateConfig(c) == nil {
		t.Fatal("secret transport parameters accepted in public config")
	}
}
func TestPinnedEngineAcceptsGeneratedOutbounds(t *testing.T) {
	if os.Getenv("AGENTPROXY_ENGINE_PATH") == "" {
		t.Skip("set absolute path to the pinned test engine")
	}
	path, e := verifiedConnectionEngine()
	if e != nil {
		t.Fatal(e)
	}
	for _, raw := range []string{
		"vless://UUID@127.0.0.1:443?security=tls&type=tcp&flow=xtls-rprx-vision",
		"vless://UUID@127.0.0.1:443?security=reality&sni=example.invalid&pbk=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"vless://UUID@127.0.0.1:443?type=ws&path=%2F", "vless://UUID@127.0.0.1:443?type=grpc&serviceName=tunnel",
		"trojan://synthetic@127.0.0.1:443", "ss://aes-128-gcm:synthetic@127.0.0.1:443",
		"vmess://UUID@127.0.0.1:443?security=tls", "hy2://synthetic@127.0.0.1:443?obfs=salamander&obfs-password=synthetic",
		"tuic://UUID:synthetic@127.0.0.1:443?congestion_control=bbr&alpn=h3",
	} {
		p, e := ParseProxy(fixtureLink(raw))
		if e != nil {
			t.Fatal(e)
		}
		o, e := connectionOutbound(p.Endpoint, Credentials{Username: p.Username, Password: p.Password, Options: p.Options}, true)
		if e != nil {
			t.Fatal(e)
		}
		data, _ := json.Marshal(map[string]any{"log": map[string]bool{"disabled": true}, "outbounds": []any{o}, "route": map[string]string{"final": "selected"}})
		cmd := exec.Command(path, "check", "-c", "stdin")
		cmd.Stdin = strings.NewReader(string(data))
		if _, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("pinned engine rejected %s outbound: %v", p.Scheme, e)
		}
	}
}
func TestConnectionOptionsRejectArbitraryConfig(t *testing.T) {
	for _, options := range []string{`{"outbounds":[]}`, "security=tls&certificate_path=/tmp/secret", "security=tls&insecure=true", "type=xhttp", "type=ws&path=%GG"} {
		if ValidateProfileCredentials("vless://example.invalid:443", Credentials{Username: fixtureUUID, Options: options}) == nil {
			t.Fatal("unsafe options accepted")
		}
	}
	// Options are secret-bound even if credentials are otherwise empty.
	if CredentialsMatchEndpoint(Credentials{Options: url.Values{"sni": []string{"example.invalid"}}.Encode(), Endpoint: "vless://one.invalid:443"}, "vless://two.invalid:443") {
		t.Fatal("options moved to another address")
	}
}
