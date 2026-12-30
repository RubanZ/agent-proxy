package main

import (
	"agentproxy.dev/core/internal/engine"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
)

// Require both switches on writes so older or incomplete clients cannot
// accidentally enable or disable a group of direct routes.
func (s *Service) saveBypass(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Localhost       *bool           `json:"localhost"`
		PrivateNetworks *bool           `json:"privateNetworks"`
		UnixSockets     json.RawMessage `json:"unixSockets"`
		Rules           *[]string       `json:"rules"`
	}
	defer r.Body.Close()
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&req) != nil || decoder.Decode(new(any)) != io.EOF || req.Localhost == nil || req.PrivateNetworks == nil || req.Rules == nil {
		fail(w, errors.New("Исключения: проверьте формат настроек и размер списка"))
		return
	}
	b := engine.Bypass{Localhost: *req.Localhost, PrivateNetworks: *req.PrivateNetworks, Rules: *req.Rules}
	var err error
	switch string(req.UnixSockets) {
	case "":
		err = s.store.SetNetworkBypass(b)
	case "true", "false":
		b.UnixSockets = string(req.UnixSockets) == "true"
		err = s.store.SetBypass(b)
	default:
		err = errors.New("Исключения: unixSockets должен быть true или false")
	}
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, s.store.Bypass())
}

func bypassCommand(dir string, args []string) error {
	var b engine.Bypass
	switch {
	case len(args) == 0:
		if err := request(dir, "GET", "/bypass", nil, &b); err != nil {
			return err
		}
	case len(args) == 1 && args[0] == "set":
		raw, err := io.ReadAll(io.LimitReader(os.Stdin, 65537))
		if err != nil || len(raw) > 65536 {
			return errors.New("Исключения: слишком большой список")
		}
		if err = request(dir, "POST", "/bypass", bytes.NewReader(raw), &b); err != nil {
			return err
		}
	default:
		return errors.New("используйте bypass или bypass set")
	}
	return output(b)
}

// Domain patterns and IP rules stay in the broker: clients disagree on
// NO_PROXY syntax. Unix socket access is independent of TCP.
func noProxy(l Lease) string {
	if l.Localhost {
		return "localhost,127.0.0.1,::1"
	}
	return fmt.Sprintf("127.0.0.1:%d", l.Port)
}
