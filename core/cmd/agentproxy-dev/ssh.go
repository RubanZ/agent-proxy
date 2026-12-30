package main

import (
	"agentproxy.dev/core/internal/engine"
	"bufio"
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// Only the guarded macOS child's environment sees this entry. No Git config,
// SSH config, shell startup file or system executable is modified.
func sshEnvironment(env []string, self string) ([]string, func(), error) {
	dir, err := os.MkdirTemp("/private/tmp", "ap-ssh-")
	if err != nil {
		return nil, nil, err
	}
	shim := filepath.Join(dir, "ssh")
	cleanup := func() { os.Remove(shim); os.Remove(dir) }
	if err = os.Symlink(self, shim); err != nil {
		cleanup()
		return nil, nil, err
	}
	custom := false
	for i, v := range env {
		if strings.HasPrefix(v, "PATH=") {
			env[i] = "PATH=" + dir + ":" + strings.TrimPrefix(v, "PATH=")
		}
		if strings.HasPrefix(v, "GIT_SSH=") || strings.HasPrefix(v, "GIT_SSH_COMMAND=") {
			custom = true
		}
	}
	// Preserve user overrides (including core.sshCommand). An absolute GIT_SSH
	// still works when an agent resets PATH before running Git.
	if !custom {
		env = append(env, "GIT_SSH="+shim)
	}
	return env, cleanup, nil
}

const systemSSH = "/usr/bin/ssh"

// Let OpenSSH parse its options, aliases and Include files. No user-controlled
// hostname, command argument or credential is substituted into a shell command.
func sshTarget(args []string) (string, error) {
	cmd := exec.Command(systemSSH, append([]string{"-G"}, args...)...)
	raw, err := cmd.Output()
	if err != nil {
		return "", errors.New("SSH: не удалось прочитать параметры OpenSSH. Проверьте ssh -G для этого хоста")
	}
	var host, port string
	bad := errors.New("SSH: не удалось определить адрес и порт")
	scan := bufio.NewScanner(bytes.NewReader(raw))
	for scan.Scan() {
		key, value, _ := strings.Cut(scan.Text(), " ")
		switch key {
		case "hostname":
			if host != "" {
				return "", bad
			}
			host = value
		case "port":
			if port != "" {
				return "", bad
			}
			port = value
		case "proxyjump", "proxycommand":
			return "", errors.New("SSH: для этого хоста уже настроен ProxyJump или ProxyCommand. AgentProxy не заменяет ваш маршрут")
		}
	}
	if scan.Err() != nil || host == "" || port == "" {
		return "", bad
	}
	return net.JoinHostPort(host, port), nil
}

func managedSSH(args []string) error {
	if os.Getenv("AGENTPROXY_DEV_MANAGED") != "1" {
		return errors.New("SSH: команда доступна только в сессии AgentProxy")
	}
	if len(args) == 0 || args[0] == "-V" || args[0] == "-Q" || args[0] == "-G" {
		return syscall.Exec(systemSSH, append([]string{"ssh"}, args...), os.Environ())
	}
	// Never reuse a multiplexed connection established outside the session.
	opts := []string{"-oControlPath=none", "-oControlMaster=no", "-oCanonicalizeHostname=no", "-oProxyUseFdpass=no"}
	args = append(opts, args...)
	target, err := sshTarget(args)
	if err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	self, err = filepath.EvalSymlinks(self)
	if err != nil {
		return err
	}
	// ProxyCommand is constant. The shell expands the quoted executable path once.
	// Unlike %h, an alias from an untrusted URL never becomes shell code.
	env := os.Environ()
	for i := len(env) - 1; i >= 0; i-- {
		if strings.HasPrefix(env[i], "AGENTPROXY_SSH_BIN=") || strings.HasPrefix(env[i], "AGENTPROXY_SSH_TARGET=") {
			env = append(env[:i], env[i+1:]...)
		}
	}
	env = append(env, "AGENTPROXY_SSH_BIN="+self, "AGENTPROXY_SSH_TARGET="+target)
	argv := append([]string{"ssh", "-oProxyCommand=\"$AGENTPROXY_SSH_BIN\" _ssh-connect"}, args...)
	return syscall.Exec(systemSSH, argv, env)
}

func sshConnect() error {
	if os.Getenv("AGENTPROXY_DEV_MANAGED") != "1" {
		return errors.New("SSH: отсутствует сессия AgentProxy")
	}
	conn, err := engine.OpenSSHTunnel(os.Getenv("HTTP_PROXY"), os.Getenv("AGENTPROXY_SSH_TARGET"))
	if err != nil {
		return err
	}
	defer conn.Close()
	// OpenSSH owns our pipes. On remote EOF return immediately, even when
	// stdin is still open; on local EOF allow the peer to drain its last bytes.
	go func() {
		_, err := io.Copy(conn, os.Stdin)
		if half, ok := conn.(interface{ CloseWrite() error }); ok && err == nil {
			half.CloseWrite()
		} else {
			conn.Close()
		}
	}()
	if _, err := io.Copy(os.Stdout, conn); err != nil {
		return errors.New("SSH: туннель закрыт с ошибкой")
	}
	return nil
}
