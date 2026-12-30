//go:build !darwin

package platform

import (
	"errors"
	"os/exec"
)

func GuardProfile(port int) string { return "" }
func LaunchGuardCommand(port int, localhost, unixSockets bool, dir, path string, args []string) (*exec.Cmd, error) {
	return nil, errors.New("защита не реализована на этой ОС")
}
func GuardCommand(profile, path string, args []string) (*exec.Cmd, error) {
	return nil, errors.New("защита не реализована на этой ОС")
}
func GuardAvailable() error {
	return errors.New("защита не реализована на этой ОС")
}
func StrictAvailable() error {
	return errors.New("строгий режим заблокирован: системная защита не реализована на этой ОС")
}

func ProtectionDescription() string {
	return "Guard и Strict не реализованы на этой ОС: обязательный защищённый запуск заблокирован; API-режим не изолирует потомков"
}
