package engine

import (
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type ParsedProxy struct {
	Scheme         string `json:"scheme"`
	Host           string `json:"host"`
	Port           string `json:"port"`
	Endpoint       string `json:"endpoint"`
	Username       string `json:"username"`
	Password       string `json:"password"`
	HasCredentials bool   `json:"hasCredentials"`
	Options        string `json:"options"`
}

func ParseProxy(raw string) (ParsedProxy, error) {
	if isConnectionLink(raw) {
		return parseConnectionLink(raw)
	}
	fail := func() (ParsedProxy, error) {
		return ParsedProxy{}, errors.New("неверный адрес прокси: проверьте схему, сервер и порт")
	}
	if len(raw) > 4096 {
		return fail()
	}
	if !utf8.ValidString(raw) {
		return fail()
	}
	raw = strings.TrimSpace(raw)
	for _, c := range raw {
		if unicode.IsControl(c) {
			return fail()
		}
	}
	u, e := url.Parse(raw)
	if e != nil {
		return fail()
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" && scheme != "socks5" {
		return fail()
	}
	if u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return fail()
	}
	host, port, e := net.SplitHostPort(u.Host)
	if e != nil || host == "" || len(host) > 253 {
		return fail()
	}
	host = strings.ToLower(host)
	if strings.ContainsAny(host, "% /\\@?#") {
		return fail()
	}
	if strings.Contains(host, ":") {
		if net.ParseIP(host) == nil {
			return fail()
		}
	} else {
		for _, c := range host {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == '_') {
				return fail()
			}
		}
	}
	if port == "" {
		return fail()
	}
	for _, c := range port {
		if c < '0' || c > '9' {
			return fail()
		}
	}
	n, e := strconv.Atoi(port)
	if e != nil || n < 1 || n > 65535 {
		return fail()
	}
	p := ParsedProxy{Scheme: scheme, Host: host, Port: strconv.Itoa(n), Endpoint: scheme + "://" + net.JoinHostPort(host, strconv.Itoa(n)), HasCredentials: u.User != nil}
	if u.User != nil {
		p.Username = u.User.Username()
		p.Password, _ = u.User.Password()
		if !utf8.ValidString(p.Username) || !utf8.ValidString(p.Password) {
			return fail()
		}
		for _, c := range p.Username + p.Password {
			if unicode.IsControl(c) {
				return fail()
			}
		}
	}
	return p, nil
}
func CredentialsMatchEndpoint(c Credentials, endpoint string) bool {
	return (c.Username == "" && c.Password == "" && c.Options == "") || c.Endpoint == endpoint
}
