package platform

import (
	"errors"
	"fmt"
	"os/exec"
)

// Deny all network families except the per-launch loopback TCP broker port.
// This profile is inherited across exec/fork; no app/network/launchd settings are modified.
func GuardProfile(port int) string {
	return fmt.Sprintf(`(version 1)
(allow default)
(deny network*)
(allow network-outbound (remote tcp "localhost:%d"))
(deny process-exec (literal "/usr/bin/open") (literal "/bin/launchctl"))
`, port)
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
