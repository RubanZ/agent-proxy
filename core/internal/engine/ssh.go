package engine

import (
	"encoding/hex"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// OpenSSHTunnel connects only to the per-launch loopback broker. All DNS
// and bypass decisions stay in Broker.dial, including on an upstream error.
func OpenSSHTunnel(proxy, target string) (net.Conn, error) {
	addr, token, err := sshBroker(proxy)
	if err != nil {
		return nil, err
	}
	if !validSSHTarget(target) {
		return nil, errors.New("SSH: неверный адрес или порт")
	}
	c, err := net.DialTimeout("tcp4", addr, 3*time.Second)
	if err != nil {
		return nil, errors.New("SSH: локальный прокси AgentProxy недоступен")
	}
	c.SetDeadline(time.Now().Add(25 * time.Second))
	tunnel, err := httpConnect(c, target, Credentials{Username: "agentproxy", Password: token})
	if err != nil {
		c.Close()
		return nil, errors.New("SSH: AgentProxy не смог открыть туннель. Проверьте исключения и доступность порта через выбранный прокси")
	}
	c.SetDeadline(time.Time{})
	return tunnel, nil
}

// Accept exactly the shape emitted by Broker.URL. Never send the session
// token to a remote proxy, include it in argv or return it in diagnostics.
func sshBroker(proxy string) (string, string, error) {
	raw, prefix := strings.CutPrefix(proxy, "http://agentproxy:")
	token, port, ok := strings.Cut(raw, "@127.0.0.1:")
	if prefix && ok && len(token) == 48 && validPort(port) {
		if _, err := hex.DecodeString(token); err == nil {
			return "127.0.0.1:" + port, token, nil
		}
	}
	return "", "", errors.New("SSH: нет адреса локального прокси этой сессии AgentProxy")
}

func validPort(s string) bool {
	n, err := strconv.ParseUint(s, 10, 16)
	return err == nil && n != 0 && strconv.FormatUint(n, 10) == s
}

func validSSHTarget(target string) bool {
	host, port, err := net.SplitHostPort(target)
	if err != nil || !validPort(port) || host == "" || len(host) > 254 {
		return false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Zone() == "" && net.JoinHostPort(host, port) == target
	}
	if strings.HasPrefix(target, "[") {
		return false
	}
	for _, part := range strings.Split(strings.TrimSuffix(host, "."), ".") {
		if part == "" || len(part) > 63 || part[0] == '-' || part[len(part)-1] == '-' {
			return false
		}
		for _, c := range part {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return false
			}
		}
	}
	return true
}
