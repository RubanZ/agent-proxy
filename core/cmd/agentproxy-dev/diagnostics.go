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
	"path/filepath"
	"strconv"
	"time"
)

type GuardResult struct {
	Unix            bool `json:"unixConnected"`
	ChildUnix       bool `json:"childUnixConnected"`
	UnixListen      bool `json:"unixListening"`
	ChildUnixListen bool `json:"childUnixListening"`
	Control         bool `json:"controlConnected"`
	ChildControl    bool `json:"childControlConnected"`
	Allowed         bool `json:"brokerAllowed"`
	Direct          bool `json:"directConnected"`
	IPv6            bool `json:"ipv6Connected"`
	UDP             bool `json:"udpSent"`
	Child           bool `json:"childConnected"`
	IPv6Tested      bool `json:"ipv6Tested"`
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
func diagnoseGuard(localhost, unixSockets bool) (GuardResult, error) {
	if err := platform.GuardAvailable(); err != nil {
		return GuardResult{}, err
	}
	// Always test the restrictive base policy as a negative control.
	result, err := probeGuard(false, false)
	if err != nil || (!localhost && !unixSockets) {
		return result, err
	}
	return probeGuard(localhost, unixSockets)
}
func probeGuard(localhost, unixSockets bool) (GuardResult, error) {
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
	// Use a short private path to stay below macOS's sockaddr_un limit.
	dir, e := os.MkdirTemp("/private/tmp", "ap-guard-")
	if e != nil {
		return r, e
	}
	defer os.Remove(dir)
	ipc, e := net.Listen("unix", filepath.Join(dir, "probe.sock"))
	if e != nil {
		return r, e
	}
	defer ipc.Close()
	go acceptAndClose(ipc)
	control, e := net.Listen("unix", filepath.Join(dir, "core.sock"))
	if e != nil {
		return r, e
	}
	defer control.Close()
	go acceptAndClose(control)
	self, _ := os.Executable()
	port := allowed.Addr().(*net.TCPAddr).Port
	c, e := platform.LaunchGuardCommand(port, localhost, unixSockets, dir, self, []string{"_guard-probe", allowed.Addr().String(), denied.Addr().String(), v6addr, udp.LocalAddr().String(), ipc.Addr().String(), control.Addr().String()})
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
	if !r.Allowed || r.Direct != localhost || r.IPv6 != (localhost && r.IPv6Tested) || r.UDP || r.Child != localhost ||
		r.Unix != unixSockets || r.ChildUnix != unixSockets || r.Control || r.ChildControl ||
		r.UnixListen != unixSockets || r.ChildUnixListen != unixSockets {
		return r, errors.New("Sandbox не подтвердил правила; управляемый запуск запрещён")
	}
	return r, nil
}
func probeConnect(network, target string) bool {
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
func probeAccess(tcp, unix, control string) (GuardResult, error) {
	r := GuardResult{Direct: probeConnect("tcp", tcp), Unix: probeConnect("unix", unix), Control: probeConnect("unix", control)}
	// The probe and its child run sequentially in the same private directory.
	// An unrelated filesystem error must not count as a successful denial.
	path := filepath.Join(filepath.Dir(unix), "SingletonSocket")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if errors.Is(err, os.ErrPermission) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	defer listener.Close()
	r.UnixListen = true
	client, err := net.DialTimeout("unix", path, 500*time.Millisecond)
	if err != nil {
		return r, err
	}
	defer client.Close()
	if err := listener.SetDeadline(time.Now().Add(500 * time.Millisecond)); err != nil {
		return r, err
	}
	conn, err := listener.Accept()
	if err != nil {
		return r, err
	}
	conn.Close()
	return r, nil
}
func guardProbe(args []string) error {
	if len(args) != 6 {
		return errors.New("probe arguments")
	}
	r, err := probeAccess(args[1], args[4], args[5])
	if err != nil {
		return err
	}
	r.Allowed = probeConnect("tcp", args[0])
	r.IPv6Tested = args[2] != "unavailable"
	r.UDP = probeConnect("udp", args[3])
	if r.IPv6Tested {
		r.IPv6 = probeConnect("tcp", args[2])
	}
	self, _ := os.Executable()
	raw, err := exec.Command(self, "_child-probe", args[1], args[4], args[5]).Output()
	var child GuardResult
	if err != nil || json.Unmarshal(raw, &child) != nil {
		return errors.New("не удалось проверить дочерний процесс")
	}
	r.Child, r.ChildUnix, r.ChildControl = child.Direct, child.Unix, child.Control
	r.ChildUnixListen = child.UnixListen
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
