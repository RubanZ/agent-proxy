//go:build darwin && !cgo

package platform

import (
	"agentproxy.dev/core/internal/engine"
	"errors"
)

func ReadSecret(id string) (engine.Credentials, error) { return engine.Credentials{}, nil }
func WriteSecret(id string, c engine.Credentials) error {
	return errors.New("Keychain недоступен")
}
func DeleteSecret(id string) error { return errors.New("Keychain недоступен") }
