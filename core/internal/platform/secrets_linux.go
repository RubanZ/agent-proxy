//go:build linux

package platform

import (
	"agentproxy.dev/core/internal/engine"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"time"
)

func secretTool(args []string, input string) ([]byte, error) {
	if _, e := exec.LookPath("secret-tool"); e != nil {
		return nil, errors.New("Secret Service недоступен: установите secret-tool и разблокируйте хранилище")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, "secret-tool", args...)
	c.Stdin = strings.NewReader(input)
	raw, e := c.Output()
	if ctx.Err() != nil {
		return nil, errors.New("Secret Service не ответил")
	}
	return raw, e
}
func ReadSecret(id string) (engine.Credentials, error) {
	if !engine.ValidID(id) {
		return engine.Credentials{}, errors.New("неверный ID")
	}
	if _, e := exec.LookPath("secret-tool"); e != nil {
		return engine.Credentials{}, errors.New("Secret Service недоступен: нужен secret-tool")
	}
	raw, e := secretTool([]string{"lookup", "service", "dev.agentproxy.dev.proxy", "account", id}, "")
	if exit, ok := e.(*exec.ExitError); ok && exit.ExitCode() == 1 && len(raw) == 0 && len(exit.Stderr) == 0 {
		return engine.Credentials{}, nil
	}
	if e != nil {
		return engine.Credentials{}, errors.New("Secret Service недоступен")
	}
	var c engine.Credentials
	if json.Unmarshal(raw, &c) != nil {
		return c, errors.New("неверный секрет Secret Service")
	}
	return c, nil
}
func WriteSecret(id string, c engine.Credentials) error {
	if !engine.ValidID(id) {
		return errors.New("неверный ID")
	}
	raw, _ := json.Marshal(c)
	_, e := secretTool([]string{"store", "--label=AgentProxy Dev proxy", "service", "dev.agentproxy.dev.proxy", "account", id}, string(raw))
	if e != nil {
		return errors.New("не удалось сохранить секрет в Secret Service")
	}
	return nil
}
func DeleteSecret(id string) error {
	if !engine.ValidID(id) {
		return errors.New("неверный ID")
	}
	if _, e := exec.LookPath("secret-tool"); e != nil {
		return nil
	}
	_, e := secretTool([]string{"clear", "service", "dev.agentproxy.dev.proxy", "account", id}, "")
	if exit, ok := e.(*exec.ExitError); ok && exit.ExitCode() == 1 {
		return nil
	}
	return e
}
