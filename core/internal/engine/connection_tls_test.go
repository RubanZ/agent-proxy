package engine

import (
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func syntheticCertificate(t *testing.T) (string, string) {
	t.Helper()
	key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(497), Subject: pkix.Name{CommonName: "localhost"}, DNSNames: []string{"localhost"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IsCA: true, BasicConstraintsValid: true}
	der, e := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if e != nil {
		t.Fatal(e)
	}
	pk, e := x509.MarshalPKCS8PrivateKey(key)
	if e != nil {
		t.Fatal(e)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pk}))
}
func TestVLESSTLSRealityAndVision(t *testing.T) {
	path := pinnedFixtureEngine(t)
	cert, key := syntheticCertificate(t)
	pair, e := tls.X509KeyPair([]byte(cert), []byte(key))
	if e != nil {
		t.Fatal(e)
	}
	handshake := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "HANDSHAKE") }))
	handshake.TLS = &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS13}
	handshake.StartTLS()
	defer handshake.Close()
	handshakePort := handshake.Listener.Addr().(*net.TCPAddr).Port
	for _, mode := range []string{"tls", "tls-vision", "reality", "reality-vision"} {
		t.Run(mode, func(t *testing.T) {
			var hits atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); fmt.Fprint(w, "TLS-ENGINE-BYTES") }))
			defer target.Close()
			l, e := net.Listen("tcp4", "127.0.0.1:0")
			if e != nil {
				t.Fatal(e)
			}
			port := l.Addr().(*net.TCPAddr).Port
			address := l.Addr().String()
			l.Close()
			user := map[string]any{"uuid": fixtureUUID}
			options := "security=tls&sni=localhost"
			serverTLS := map[string]any{"enabled": true, "certificate": []string{cert}, "key": []string{key}}
			reality := strings.HasPrefix(mode, "reality")
			if reality {
				private, e := ecdh.X25519().GenerateKey(rand.Reader)
				if e != nil {
					t.Fatal(e)
				}
				serverTLS = map[string]any{"enabled": true, "server_name": "localhost", "reality": map[string]any{"enabled": true, "handshake": map[string]any{"server": "127.0.0.1", "server_port": handshakePort}, "private_key": base64.RawURLEncoding.EncodeToString(private.Bytes()), "short_id": []string{"0123"}}}
				options = "security=reality&sni=localhost&fp=chrome&sid=0123&pbk=" + base64.RawURLEncoding.EncodeToString(private.PublicKey().Bytes())
			}
			if strings.HasSuffix(mode, "vision") {
				user["flow"] = "xtls-rprx-vision"
				options += "&flow=xtls-rprx-vision"
			}
			stop := runFixtureEngine(t, path, map[string]any{"log": map[string]bool{"disabled": true}, "inbounds": []any{map[string]any{"type": "vless", "listen": "127.0.0.1", "listen_port": port, "users": []any{user}, "tls": serverTLS}}, "outbounds": []any{map[string]string{"type": "direct"}}}, address)
			p, e := ParseProxy("vless://" + fixtureUUID + "@" + address + "?" + options)
			if e != nil {
				t.Fatal(e)
			}
			c := Credentials{Username: p.Username, Options: p.Options, Endpoint: p.Endpoint}
			var b *Broker
			if reality {
				b, e = NewBroker(p.Endpoint, c)
			} else {
				// The actual imported TLS route must reject this untrusted local cert.
				denied, e := NewBroker(p.Endpoint, c)
				if e != nil {
					t.Fatal(e)
				}
				resp, e := connectionBrokerClient(denied).Get(target.URL)
				if e == nil {
					resp.Body.Close()
					if resp.StatusCode != 502 {
						t.Fatal("untrusted TLS accepted")
					}
				}
				denied.Close()
				if hits.Load() != 0 {
					t.Fatal("TLS rejection leaked target bytes")
				}
				// Test-only trust injection is in memory, never a production parser option
				// or a modification of system trust / Keychain.
				outbound, e := connectionOutbound(p.Endpoint, c, true)
				if e != nil {
					t.Fatal(e)
				}
				outbound["tls"].(map[string]any)["certificate"] = []string{cert}
				upstream, auth, closeEngine, e := launchConnectionEngine(path, outbound)
				if e != nil {
					t.Fatal(e)
				}
				defer closeEngine()
				b, e = NewBroker(upstream, auth)
				if e != nil {
					t.Fatal(e)
				}
			}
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
			if resp.StatusCode != 200 || string(body) != "TLS-ENGINE-BYTES" || hits.Load() != 1 {
				t.Fatal("TLS/REALITY/Vision did not transmit bytes")
			}
			stop()
			resp, e = client.Get(target.URL)
			if e == nil {
				resp.Body.Close()
				if resp.StatusCode != 502 {
					t.Fatal("stopped TLS server accepted")
				}
			}
			if hits.Load() != 1 {
				t.Fatal("TLS direct fallback")
			}
		})
	}
}
