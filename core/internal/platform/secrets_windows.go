//go:build windows

package platform

import (
	"agentproxy.dev/core/internal/engine"
	"encoding/json"
	"errors"
	"golang.org/x/sys/windows"
	"os"
	"path/filepath"
	"unsafe"
)

func secretPath(id string) (string, error) {
	if !engine.ValidID(id) {
		return "", errors.New("неверный ID")
	}
	dir, e := os.UserConfigDir()
	if e != nil {
		return "", e
	}
	dir = filepath.Join(dir, "AgentProxy-Dev-secrets")
	if e = CheckPrivateDir(dir); e != nil {
		return "", e
	}
	return filepath.Join(dir, id+".dpapi"), nil
}
func protect(data []byte, id string, decrypt bool) ([]byte, error) {
	blob := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	entropy := []byte("dev.agentproxy.proxy/" + id)
	extra := windows.DataBlob{Size: uint32(len(entropy)), Data: &entropy[0]}
	var out windows.DataBlob
	var e error
	if decrypt {
		e = windows.CryptUnprotectData(&blob, nil, &extra, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		e = windows.CryptProtectData(&blob, nil, &extra, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if e != nil {
		return nil, errors.New("DPAPI недоступен; секрет не расшифрован")
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return append([]byte{}, unsafe.Slice(out.Data, int(out.Size))...), nil
}
func ReadSecret(id string) (engine.Credentials, error) {
	p, e := secretPath(id)
	if e != nil {
		return engine.Credentials{}, e
	}
	raw, e := os.ReadFile(p)
	if os.IsNotExist(e) {
		return engine.Credentials{}, nil
	}
	if e != nil {
		return engine.Credentials{}, errors.New("не удалось прочитать DPAPI")
	}
	raw, e = protect(raw, id, true)
	if e != nil {
		return engine.Credentials{}, e
	}
	var c engine.Credentials
	e = json.Unmarshal(raw, &c)
	return c, e
}
func WriteSecret(id string, c engine.Credentials) error {
	p, e := secretPath(id)
	if e != nil {
		return e
	}
	raw, e := json.Marshal(c)
	if e != nil {
		return e
	}
	raw, e = protect(raw, id, false)
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(p), ".secret-")
	if e != nil {
		return e
	}
	name := f.Name()
	defer os.Remove(name)
	_, e = f.Write(raw)
	f.Close()
	if e != nil {
		return e
	}
	return os.Rename(name, p)
}
func DeleteSecret(id string) error {
	p, e := secretPath(id)
	if e != nil {
		return e
	}
	e = os.Remove(p)
	if os.IsNotExist(e) {
		return nil
	}
	return e
}
