package main

import (
	"agentproxy.dev/core/internal/engine"
	"agentproxy.dev/core/internal/platform"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"time"
)

type GuardResult struct {
	Allowed    bool `json:"brokerAllowed"`
	Direct     bool `json:"directConnected"`
	IPv6       bool `json:"ipv6Connected"`
	UDP        bool `json:"udpSent"`
	Child      bool `json:"childConnected"`
	IPv6Tested bool `json:"ipv6Tested"`
}

func acceptAndClose(l net.Listener) {
	for {
		c, e := l.Accept()
		if e != nil {
			return
		}
		c.Close()
	}
}
func diagnoseGuard(localhost bool) (GuardResult, error) {
	if err := platform.GuardAvailable(); err != nil {
		return GuardResult{}, err
	}
	// Always test the restrictive base policy as a negative control.
	result, err := probeGuard(false)
	if err != nil || !localhost {
		return result, err
	}
	return probeGuard(true)
}
func probeGuard(localhost bool) (GuardResult, error) {
	var r GuardResult
	allowed, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		return r, e
	}
	defer allowed.Close()
	go acceptAndClose(allowed)
	denied, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		return r, e
	}
	defer denied.Close()
	go acceptAndClose(denied)
	v6, e := net.Listen("tcp6", "[::1]:0")
	v6addr := "unavailable"
	if e == nil {
		defer v6.Close()
		go acceptAndClose(v6)
		v6addr = v6.Addr().String()
	}
	udp, e := net.ListenPacket("udp4", "127.0.0.1:0")
	if e != nil {
		return r, e
	}
	defer udp.Close()
	self, _ := os.Executable()
	port := allowed.Addr().(*net.TCPAddr).Port
	c, e := platform.GuardCommand(platform.LaunchGuardProfile(port, localhost), self, []string{"_guard-probe", allowed.Addr().String(), denied.Addr().String(), v6addr, udp.LocalAddr().String()})
	if e != nil {
		return r, e
	}
	raw, e := c.Output()
	if e != nil {
		return r, errors.New("Sandbox-проверка не запустилась; управляемый запуск запрещён")
	}
	if json.Unmarshal(raw, &r) != nil {
		return r, errors.New("неверный результат Sandbox")
	}
	if !r.Allowed || r.Direct != localhost || r.IPv6 != (localhost && r.IPv6Tested) || r.UDP || r.Child != localhost {
		return r, errors.New("Sandbox не подтвердил правила; управляемый запуск запрещён")
	}
	return r, nil
}
func guardProbe(args []string) error {
	if len(args) != 4 {
		return errors.New("probe arguments")
	}
	try := func(network, target string) bool {
		c, e := net.DialTimeout(network, target, 500*time.Millisecond)
		if e != nil {
			return false
		}
		defer c.Close()
		if network == "udp" {
			_, e = c.Write([]byte("isolated-test"))
			return e == nil
		}
		return true
	}
	r := GuardResult{Allowed: try("tcp", args[0]), Direct: try("tcp", args[1]), IPv6Tested: args[2] != "unavailable", UDP: try("udp", args[3])}
	if r.IPv6Tested {
		r.IPv6 = try("tcp", args[2])
	}
	self, _ := os.Executable()
	r.Child = exec.Command(self, "_direct-probe", args[1]).Run() == nil
	return output(r)
}
func check(c engine.Config, agent string) error {
	endpoint := ""
	for _, a := range c.Agents {
		if a.ID == agent {
			for _, p := range c.Profiles {
				if p.ID == a.ProfileID {
					endpoint = p.Endpoint
				}
			}
		}
	}
	if endpoint == "" {
		return errors.New("нет выбранного профиля")
	}
	u, e := url.Parse(endpoint)
	if e != nil {
		return errors.New("неверный endpoint")
	}
	conn, e := net.DialTimeout("tcp", u.Host, 3*time.Second)
	if e != nil {
		return errors.New("прокси недоступен; прямой выход не включён")
	}
	defer conn.Close()
	if u.Scheme == "https" {
		tc := tls.Client(conn, &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12})
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		if e = tc.Handshake(); e != nil {
			return errors.New("TLS прокси отклонён")
		}
	}
	return output(map[string]any{"reachable": true, "scope": "TCP/TLS соединение с прокси; доступность API и авторизация не проверялись", "port": func() int { p, _ := strconv.Atoi(u.Port()); return p }(), "agent": fmt.Sprint(agent)})
}
