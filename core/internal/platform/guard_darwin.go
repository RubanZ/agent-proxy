package platform

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
)

// Deny all network families except the per-launch loopback TCP broker port.
// This profile is inherited across exec/fork; no app/network/launchd settings are modified.
func GuardProfile(port int) string { return LaunchGuardProfile(port, false, false) }

// IP and DNS rules stay in the broker. The OS grants independent access
// to outbound loopback TCP and local Unix IPC. No IP listeners.
func LaunchGuardProfile(port int, localhost, unixSockets bool) string {
	ports := strconv.Itoa(port)
	if localhost {
		ports = "*"
	}
	var ipc string
	if unixSockets {
		// Permit filesystem Unix sockets in both roles. Reserve the control
		// path even while the service is down and nothing is bound to it.
		ipc = `(allow network-bind (local unix-socket (path-regex #"^/")))
(deny network-bind (local unix-socket (path-literal (param "AP_CONTROL"))))
(allow network-outbound (remote unix-socket (path-regex #"^/")))
(deny network-outbound (remote unix-socket (path-literal (param "AP_CONTROL"))))
`
	}
	return fmt.Sprintf(`(version 1)
(allow default)
(deny network*)
(allow network-outbound (remote tcp "localhost:%s"))
%s(deny process-exec (literal "/usr/bin/open") (literal "/bin/launchctl"))
`, ports, ipc)
}

// Keep the path out of the SBPL source, even for custom data directories.
func LaunchGuardCommand(port int, localhost, unixSockets bool, dir, path string, args []string) (*exec.Cmd, error) {
	profile := LaunchGuardProfile(port, localhost, unixSockets)
	if !unixSockets {
		return GuardCommand(profile, path, args)
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || !filepath.IsAbs(resolved) {
		return nil, errors.New("не удалось определить путь служебного сокета AgentProxy")
	}
	param := "AP_CONTROL=" + filepath.Join(resolved, "core.sock")
	return exec.Command("/usr/bin/sandbox-exec", append([]string{"-D", param, "-p", profile, path}, args...)...), nil
}

func GuardCommand(profile string, path string, args []string) (*exec.Cmd, error) {
	return exec.Command("/usr/bin/sandbox-exec", append([]string{"-p", profile, path}, args...)...), nil
}
func GuardAvailable() error {
	if e := exec.Command("/usr/bin/sandbox-exec", "-p", GuardProfile(1), "/usr/bin/true").Run(); e != nil {
		return errors.New("macOS Sandbox недоступен: защищённый запуск запрещён; API-режим выбирается только явно")
	}
	return nil
}
func StrictAvailable() error {
	return errors.New("строгий режим заблокирован: подписанный Network Extension и подтверждённая системная политика отсутствуют")
}

func ProtectionDescription() string {
	return "Guard: Sandbox дерева процессов; Strict/Network Extension не активен"
}
