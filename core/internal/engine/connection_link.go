package engine

// Only single, bounded share links are accepted. This is deliberately not a
// sing-box config reader: no includes, files, URLs, commands or subscriptions.
import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var errLink = errors.New("неверная ссылка подключения или неподдерживаемые параметры; XHTTP, небезопасный TLS и подписки не поддерживаются")
var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func isConnectionLink(raw string) bool {
	s, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(raw)), ":")
	switch s {
	case "vless", "trojan", "ss", "vmess", "hy2", "hysteria2", "tuic":
		return true
	}
	return false
}
func cleanText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}
func decodeShare(s string) ([]byte, error) {
	for _, enc := range []*base64.Encoding{base64.RawURLEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.StdEncoding} {
		if b, e := enc.DecodeString(s); e == nil {
			return b, nil
		}
	}
	return nil, errLink
}
func parseConnectionLink(raw string) (ParsedProxy, error) {
	if len(raw) > 4096 || !cleanText(strings.TrimSpace(raw)) {
		return ParsedProxy{}, errLink
	}
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(strings.ToLower(raw), "vmess://") && !strings.ContainsAny(strings.TrimPrefix(strings.ToLower(raw), "vmess://"), "@.:[") {
		return parseVMess(raw)
	}
	u, e := url.Parse(raw)
	if e != nil || u.Opaque != "" {
		return ParsedProxy{}, errLink
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "hy2" {
		scheme = "hysteria2"
	}
	if u.Path != "" && u.Path != "/" {
		return ParsedProxy{}, errLink
	}
	// Reuse the established host/IPv6/port validator, without userinfo.
	base, e := ParseProxy("socks5://" + u.Host)
	if e != nil {
		return ParsedProxy{}, errLink
	}
	p := ParsedProxy{Scheme: scheme, Host: base.Host, Port: base.Port, Endpoint: scheme + strings.TrimPrefix(base.Endpoint, "socks5"), HasCredentials: u.User != nil}
	if u.User != nil {
		p.Username = u.User.Username()
		p.Password, _ = u.User.Password()
	}
	if scheme == "ss" && u.User != nil && p.Password == "" {
		b, e := decodeShare(p.Username)
		if e != nil {
			return ParsedProxy{}, errLink
		}
		var ok bool
		p.Username, p.Password, ok = strings.Cut(string(b), ":")
		if !ok {
			return ParsedProxy{}, errLink
		}
	}
	if scheme == "trojan" || scheme == "hysteria2" {
		// These protocols have one password/auth string, not HTTP-style
		// username and password. Preserve an explicit colon exactly once.
		if _, present := u.User.Password(); present {
			p.Password = p.Username + ":" + p.Password
		} else {
			p.Password = p.Username
		}
		p.Username = ""
	}
	q, e := url.ParseQuery(u.RawQuery)
	if e != nil {
		return ParsedProxy{}, errLink
	}
	for _, v := range q {
		if len(v) != 1 || !cleanText(v[0]) || len(v[0]) > 1024 {
			return ParsedProxy{}, errLink
		}
	}
	p.Options = q.Encode()
	if _, e = connectionOutbound(p.Endpoint, Credentials{Username: p.Username, Password: p.Password, Options: p.Options}, p.HasCredentials); e != nil {
		return ParsedProxy{}, e
	}
	return p, nil
}
func parseVMess(raw string) (ParsedProxy, error) {
	b, e := decodeShare(raw[len("vmess://"):])
	if e != nil {
		return ParsedProxy{}, errLink
	}
	v := map[string]json.RawMessage{}
	decoder := json.NewDecoder(strings.NewReader(string(b)))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return ParsedProxy{}, errLink
	}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return ParsedProxy{}, errLink
		}
		name, ok := token.(string)
		if !ok {
			return ParsedProxy{}, errLink
		}
		if _, duplicate := v[name]; duplicate {
			return ParsedProxy{}, errLink
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil || string(value) == "null" {
			return ParsedProxy{}, errLink
		}
		v[name] = value
	}
	end, err := decoder.Token()
	var extra any
	if err != nil || end != json.Delim('}') || decoder.Decode(&extra) != io.EOF {
		return ParsedProxy{}, errLink
	}
	allowed := strings.Fields("v ps add port id aid scy net type host path tls sni alpn fp")
	for k := range v {
		found := false
		for _, a := range allowed {
			if k == a {
				found = true
			}
		}
		if !found {
			return ParsedProxy{}, errLink
		}
		var value string
		if json.Unmarshal(v[k], &value) != nil {
			if k != "port" && k != "aid" && k != "v" {
				return ParsedProxy{}, errLink
			}
			var number json.Number
			if json.Unmarshal(v[k], &number) != nil {
				return ParsedProxy{}, errLink
			}
		}
	}
	get := func(k string) string {
		var s string
		if json.Unmarshal(v[k], &s) == nil {
			return s
		}
		var n json.Number
		if json.Unmarshal(v[k], &n) == nil {
			return n.String()
		}
		return ""
	}
	if get("v") != "2" || get("aid") != "" && get("aid") != "0" || get("type") != "" && get("type") != "none" {
		return ParsedProxy{}, errLink
	}
	host := get("add")
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	q := url.Values{}
	for _, pair := range [][2]string{{"type", "net"}, {"security", "tls"}, {"sni", "sni"}, {"host", "host"}, {"path", "path"}, {"alpn", "alpn"}, {"fp", "fp"}, {"encryption", "scy"}} {
		if s := get(pair[1]); s != "" {
			q.Set(pair[0], s)
		}
	}
	return parseConnectionLink("vmess://" + url.User(get("id")).String() + "@" + host + ":" + get("port") + "?" + q.Encode())
}

func ValidateProfileCredentials(endpoint string, c Credentials) error {
	if !isConnectionLink(endpoint) {
		if c.Options != "" {
			return errLink
		}
		return nil
	}
	_, e := connectionOutbound(endpoint, c, true)
	return e
}

func connectionOutbound(endpoint string, c Credentials, requireSecret bool) (map[string]any, error) {
	u, e := url.Parse(endpoint)
	if e != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" {
		return nil, errLink
	}
	base, e := ParseProxy("socks5://" + u.Host)
	if e != nil {
		return nil, errLink
	}
	if !cleanText(c.Username+c.Password+c.Options) || len(c.Options) > 4096 || len(c.Username) > 1024 || len(c.Password) > 2048 {
		return nil, errLink
	}
	q, e := url.ParseQuery(c.Options)
	if e != nil {
		return nil, errLink
	}
	s := u.Scheme
	allowed := ""
	switch s {
	case "vless":
		allowed = "type security sni alpn fp pbk sid flow encryption host path serviceName headerType"
	case "vmess":
		allowed = "type security sni alpn fp encryption host path serviceName headerType"
	case "trojan":
		allowed = "type security sni alpn fp host path serviceName headerType"
	case "ss":
		allowed = ""
	case "hysteria2":
		allowed = "sni alpn obfs obfs-password"
	case "tuic":
		allowed = "sni alpn congestion_control udp_relay_mode"
	default:
		return nil, errLink
	}
	for k, v := range q {
		if k == "" || len(v) != 1 || !cleanText(v[0]) || !strings.Contains(" "+allowed+" ", " "+k+" ") {
			return nil, errLink
		}
	}
	port, _ := strconv.Atoi(base.Port)
	o := map[string]any{"type": s, "tag": "selected", "server": base.Host, "server_port": port}
	transport := q.Get("type")
	if transport == "" {
		transport = "tcp"
	}
	if q.Has("headerType") && (q.Get("headerType") != "none" || transport != "tcp") {
		return nil, errLink
	}
	security := q.Get("security")
	if security == "" {
		if s == "trojan" || s == "hysteria2" || s == "tuic" {
			security = "tls"
		} else {
			security = "none"
		}
	}
	if security != "none" && security != "tls" && security != "reality" || security == "reality" && s != "vless" || (s == "trojan" || s == "hysteria2" || s == "tuic") && security == "none" {
		return nil, errLink
	}
	switch s {
	case "vless", "vmess":
		if requireSecret && !uuidPattern.MatchString(c.Username) || c.Password != "" {
			return nil, errLink
		}
		o["uuid"] = c.Username
		if s == "vless" {
			if q.Get("encryption") != "" && q.Get("encryption") != "none" {
				return nil, errLink
			}
			flow := q.Get("flow")
			if flow != "" && (flow != "xtls-rprx-vision" || security == "none" || transport != "tcp") {
				return nil, errLink
			}
			if flow != "" {
				o["flow"] = flow
			}
		} else {
			enc := q.Get("encryption")
			if enc == "" {
				enc = "auto"
			}
			if enc != "auto" && enc != "aes-128-gcm" && enc != "chacha20-poly1305" && enc != "none" && enc != "zero" {
				return nil, errLink
			}
			o["security"] = enc
		}
	case "trojan", "hysteria2":
		if requireSecret && c.Password == "" || c.Username != "" {
			return nil, errLink
		}
		o["password"] = c.Password
	case "ss":
		methods := map[string]bool{"aes-128-gcm": true, "aes-256-gcm": true, "chacha20-ietf-poly1305": true, "2022-blake3-aes-128-gcm": true, "2022-blake3-aes-256-gcm": true, "2022-blake3-chacha20-poly1305": true}
		if requireSecret && (!methods[c.Username] || c.Password == "") {
			return nil, errLink
		}
		if requireSecret && strings.HasPrefix(c.Username, "2022-") {
			n := 32
			if c.Username == "2022-blake3-aes-128-gcm" {
				n = 16
			}
			for _, part := range strings.Split(c.Password, ":") {
				key, err := base64.StdEncoding.DecodeString(part)
				if err != nil || len(key) != n {
					return nil, errLink
				}
			}
		}
		o["type"] = "shadowsocks"
		o["method"] = c.Username
		o["password"] = c.Password
	case "tuic":
		if requireSecret && (!uuidPattern.MatchString(c.Username) || c.Password == "") {
			return nil, errLink
		}
		o["uuid"] = c.Username
		o["password"] = c.Password
	}
	if security != "none" {
		tls := map[string]any{"enabled": true, "min_version": "1.2"}
		if sni := q.Get("sni"); sni != "" {
			if strings.ContainsAny(sni, " /\\@:#?") {
				return nil, errLink
			}
			tls["server_name"] = sni
		}
		if alpn := q.Get("alpn"); alpn != "" {
			tls["alpn"] = strings.Split(alpn, ",")
		}
		fp := q.Get("fp")
		if fp != "" {
			if !strings.Contains(" chrome firefox edge safari ios android random randomized ", " "+fp+" ") {
				return nil, errLink
			}
			tls["utls"] = map[string]any{"enabled": true, "fingerprint": fp}
		}
		if security == "reality" {
			key, e := base64.RawURLEncoding.DecodeString(q.Get("pbk"))
			sid, e2 := hex.DecodeString(q.Get("sid"))
			if e != nil || len(key) != 32 || e2 != nil || len(sid) > 8 || q.Get("sni") == "" {
				return nil, errLink
			}
			tls["reality"] = map[string]any{"enabled": true, "public_key": q.Get("pbk"), "short_id": q.Get("sid")}
			if fp == "" {
				tls["utls"] = map[string]any{"enabled": true, "fingerprint": "chrome"}
			}
		} else if q.Has("pbk") || q.Has("sid") {
			return nil, errLink
		}
		o["tls"] = tls
	} else if q.Has("sni") || q.Has("alpn") || q.Has("fp") || q.Has("pbk") || q.Has("sid") {
		return nil, errLink
	}
	switch transport {
	case "tcp":
		if q.Has("path") || q.Has("host") || q.Has("serviceName") {
			return nil, errLink
		}
	case "ws":
		if q.Has("serviceName") || s != "vless" && s != "vmess" && s != "trojan" {
			return nil, errLink
		}
		t := map[string]any{"type": "ws", "path": q.Get("path")}
		if q.Get("host") != "" {
			t["headers"] = map[string]string{"Host": q.Get("host")}
		}
		o["transport"] = t
	case "grpc":
		if q.Has("path") || q.Has("host") || s != "vless" && s != "vmess" && s != "trojan" {
			return nil, errLink
		}
		o["transport"] = map[string]any{"type": "grpc", "service_name": q.Get("serviceName")}
	default:
		return nil, errLink
	}
	if s == "hysteria2" {
		if q.Get("obfs") != "" {
			if q.Get("obfs") != "salamander" || q.Get("obfs-password") == "" {
				return nil, errLink
			}
			o["obfs"] = map[string]any{"type": "salamander", "password": q.Get("obfs-password")}
		} else if q.Has("obfs-password") {
			return nil, errLink
		}
	}
	if s == "tuic" {
		if v := q.Get("congestion_control"); v != "" {
			if v != "cubic" && v != "new_reno" && v != "bbr" {
				return nil, errLink
			}
			o["congestion_control"] = v
		}
		if v := q.Get("udp_relay_mode"); v != "" {
			if v != "native" && v != "quic" {
				return nil, errLink
			}
			o["udp_relay_mode"] = v
		}
	}
	return o, nil
}
