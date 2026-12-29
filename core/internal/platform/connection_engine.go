package platform

import (
	"agentproxy.dev/core/internal/engine"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
)

type ConnectionEngineStatus struct {
	State            string `json:"state"`
	Version          string `json:"version"`
	Message          string `json:"message"`
	InstalledVersion string `json:"installedVersion"`
	AvailableVersion string `json:"availableVersion"`
	ReleaseURL       string `json:"releaseURL"`
	UpdateState      string `json:"updateState"`
	UpdateMessage    string `json:"updateMessage"`
	Progress         int    `json:"progress"`
	CanInstall       bool   `json:"canInstall"`
}

var errEngineMissing = errors.New("engine missing")

func engineDirectory(dataDir string, create bool) (string, error) {
	if !filepath.IsAbs(dataDir) {
		return "", engine.ErrConnectionEngine
	}
	// Validate each owned descendant before creating its child. No symlink or
	// insecure pre-existing directory is repaired or followed.
	current := dataDir
	for _, part := range []string{"", "engines", runtime.GOOS + "-" + runtime.GOARCH, engine.ConnectionEngineVersion} {
		if part != "" {
			current = filepath.Join(current, part)
		}
		if _, e := os.Lstat(current); os.IsNotExist(e) && !create {
			return "", errEngineMissing
		}
		if e := CheckPrivateDir(current); e != nil {
			return "", engine.ErrConnectionEngine
		}
	}
	return current, nil
}
func managedEngineName() string {
	if runtime.GOOS == "windows" {
		return "sing-box.exe"
	}
	return "sing-box"
}
func ManagedConnectionEngine(dataDir string) (string, error) {
	if path, _, handled, e := selectedEngine(dataDir); handled {
		return path, e
	}
	dir, e := engineDirectory(dataDir, false)
	if e != nil {
		return "", engine.ErrConnectionEngine
	}
	path := filepath.Join(dir, managedEngineName())
	if !connectionEnginePrivateFile(path) || engine.VerifyConnectionEngineFile(path) != nil {
		return "", engine.ErrConnectionEngine
	}
	return path, nil
}
func connectionEngineState(dataDir string) ConnectionEngineStatus {
	if _, v, handled, e := selectedEngine(dataDir); handled {
		if e != nil {
			return ConnectionEngineStatus{State: "invalid", Message: "Ядро не прошло проверку целостности. Запуск заблокирован."}
		}
		return ConnectionEngineStatus{Version: v, State: "ready", Message: "Ядро sing-box " + v + " проверено и готово."}
	}
	s := ConnectionEngineStatus{Version: engine.ConnectionEngineVersion, State: "missing", Message: "Ядро sing-box не добавлено."}
	dir, e := engineDirectory(dataDir, false)
	if errors.Is(e, errEngineMissing) {
		return s
	}
	if e != nil {
		s.State = "invalid"
		s.Message = "Каталог ядра sing-box не прошёл проверку безопасности. Прямой выход запрещён."
		return s
	}
	if _, e = os.Lstat(filepath.Join(dir, managedEngineName())); os.IsNotExist(e) {
		return s
	}
	if _, e = ManagedConnectionEngine(dataDir); e != nil {
		s.State = "invalid"
		s.Message = "Ядро sing-box не прошло проверку SHA-256, владельца или прав. Добавьте проверенный файл заново; запуск заблокирован."
		return s
	}
	s.State = "ready"
	s.Message = "Ядро sing-box 1.14.12 проверено и готово."
	return s
}

func AddConnectionEngine(dataDir, source string) (ConnectionEngineStatus, error) {
	if _, v, handled, err := selectedEngine(dataDir); handled && (err != nil || compareVersion(v, engine.ConnectionEngineVersion) > 0) {
		return ConnectionEngineState(dataDir), errors.New("локальный файл не может заменить более новую или непроверенную установку")
	}
	fail := func() (ConnectionEngineStatus, error) {
		return ConnectionEngineState(dataDir), errors.New("файл ядра sing-box не добавлен: нужен официальный sing-box 1.14.12 для этой платформы; SHA-256, тип файла и каталог должны пройти проверку")
	}
	if !filepath.IsAbs(source) {
		return fail()
	}
	before, e := os.Lstat(source)
	if e != nil || !before.Mode().IsRegular() || before.Mode()&os.ModeSymlink != 0 || before.Size() > 256<<20 {
		return fail()
	}
	input, e := os.Open(source)
	if e != nil {
		return fail()
	}
	defer input.Close()
	opened, e := input.Stat()
	if e != nil || !os.SameFile(before, opened) {
		return fail()
	}
	dir, e := engineDirectory(dataDir, true)
	if e != nil {
		return fail()
	}
	lock, e := Lock(filepath.Join(dir, "add.lock"))
	if e != nil {
		return fail()
	}
	defer lock.Close()
	// The selected source is data, never executed. Copy/hash the opened fd, then
	// verify the private staged executable and publish by atomic rename.
	stage, e := os.CreateTemp(dir, ".engine-*")
	if e != nil {
		return fail()
	}
	temp := stage.Name()
	defer os.Remove(temp)
	h := sha256.New()
	_, e = io.Copy(io.MultiWriter(stage, h), io.LimitReader(input, (256<<20)+1))
	if e != nil || !engine.ConnectionEngineDigestMatches(hex.EncodeToString(h.Sum(nil))) {
		stage.Close()
		return fail()
	}
	mode := os.FileMode(0500)
	if runtime.GOOS == "windows" {
		mode = 0600
	}
	if stage.Chmod(mode) != nil || stage.Sync() != nil {
		stage.Close()
		return fail()
	}
	if stage.Close() != nil {
		return fail()
	}
	if !connectionEnginePrivateFile(temp) || engine.VerifyConnectionEngineFile(temp) != nil {
		return fail()
	}
	dest := filepath.Join(dir, managedEngineName())
	if _, e := ManagedConnectionEngine(dataDir); e == nil {
		return ConnectionEngineState(dataDir), nil
	}
	if e := os.Rename(temp, dest); e != nil {
		return fail()
	}
	if _, e := ManagedConnectionEngine(dataDir); e != nil {
		return fail()
	}
	return ConnectionEngineState(dataDir), nil
}
