package engine

import (
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
)

func TestCompatibleProtocolsTransmitThroughPinnedEngine(t *testing.T) {
	path := pinnedFixtureEngine(t)
	cert, key := syntheticCertificate(t)
	for _, scheme := range []string{"ss", "ss-2022", "vmess", "trojan", "hysteria2", "tuic"} {
		t.Run(scheme, func(t *testing.T) {
			var hits atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); fmt.Fprint(w, "COMPATIBLE-ENGINE") }))
			defer target.Close()
			udp := scheme == "hysteria2" || scheme == "tuic"
			port := 0
			address := ""
			waitAddress := ""
			if udp {
				l, e := net.ListenPacket("udp4", "127.0.0.1:0")
				if e != nil {
					t.Fatal(e)
				}
				port = l.LocalAddr().(*net.UDPAddr).Port
				address = net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
				l.Close()
			} else {
				l, e := net.Listen("tcp4", "127.0.0.1:0")
				if e != nil {
					t.Fatal(e)
				}
				port = l.Addr().(*net.TCPAddr).Port
				address = l.Addr().String()
				waitAddress = address
				l.Close()
			}
			in := map[string]any{"type": scheme, "listen": "127.0.0.1", "listen_port": port}
			link := ""
			needsTLS := scheme == "trojan" || udp
			switch scheme {
			case "ss", "ss-2022":
				in["type"] = "shadowsocks"
				method, password := "aes-128-gcm", "synthetic"
				if scheme == "ss-2022" {
					method = "2022-blake3-aes-128-gcm"
					password = base64.StdEncoding.EncodeToString([]byte("synthetic-key-16"))
				}
				in["method"] = method
				in["password"] = password
				link = "ss://" + base64.RawURLEncoding.EncodeToString([]byte(method+":"+password)) + "@" + address
			case "vmess":
				in["users"] = []any{map[string]any{"uuid": fixtureUUID, "alterId": 0}}
				link = "vmess://" + fixtureUUID + "@" + address
			case "trojan":
				in["users"] = []any{map[string]string{"password": "synthetic"}}
				link = "trojan://synthetic@" + address + "?sni=localhost"
			case "hysteria2":
				in["users"] = []any{map[string]string{"password": "synthetic"}}
				in["obfs"] = map[string]string{"type": "salamander", "password": "synthetic-obfs"}
				link = "hy2://synthetic@" + address + "?sni=localhost&obfs=salamander&obfs-password=synthetic-obfs"
			case "tuic":
				in["users"] = []any{map[string]string{"uuid": fixtureUUID, "password": "synthetic"}}
				in["congestion_control"] = "bbr"
				link = "tuic://" + fixtureUUID + ":synthetic@" + address + "?sni=localhost&alpn=h3&congestion_control=bbr"
			}
			if needsTLS {
				in["tls"] = map[string]any{"enabled": true, "certificate": []string{cert}, "key": []string{key}, "alpn": []string{"h3"}}
				if scheme == "trojan" {
					delete(in["tls"].(map[string]any), "alpn")
				}
			}
			stop := runFixtureEngine(t, path, map[string]any{"log": map[string]bool{"disabled": true}, "inbounds": []any{in}, "outbounds": []any{map[string]string{"type": "direct"}}}, waitAddress)
			p, e := ParseProxy(link)
			if e != nil {
				t.Fatal(e)
			}
			c := Credentials{Username: p.Username, Password: p.Password, Options: p.Options, Endpoint: p.Endpoint}
			var b *Broker
			if needsTLS {
				o, e := connectionOutbound(p.Endpoint, c, true)
				if e != nil {
					t.Fatal(e)
				}
				o["tls"].(map[string]any)["certificate"] = []string{cert}
				upstream, auth, closeEngine, e := launchConnectionEngine(path, o)
				if e != nil {
					t.Fatal(e)
				}
				defer closeEngine()
				b, e = NewBroker(upstream, auth)
				if e != nil {
					t.Fatal(e)
				}
			} else {
				b, e = NewBroker(p.Endpoint, c)
				if e != nil {
					t.Fatal(e)
				}
			}
			defer b.Close()
			client := connectionBrokerClient(b)
			resp, e := client.Get(target.URL)
			if e != nil {
				t.Fatal(e)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 || string(body) != "COMPATIBLE-ENGINE" || hits.Load() != 1 {
				t.Fatal("compatible protocol did not transmit")
			}
			stop()
			resp, e = client.Get(target.URL)
			if e == nil {
				resp.Body.Close()
				if resp.StatusCode != 502 {
					t.Fatal("stopped compatible server returned data")
				}
			}
			if hits.Load() != 1 {
				t.Fatal("compatible protocol direct fallback")
			}
		})
	}
}
