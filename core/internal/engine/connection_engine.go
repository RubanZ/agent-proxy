package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"
)

var ErrConnectionEngine = errors.New("ядро sing-box отсутствует или не прошло проверку; установите проверенный выпуск в разделе «Прокси»; прямой выход запрещён")

const ConnectionEngineVersion = "1.14.12"

func IsConnectionEndpoint(endpoint string) bool { return isConnectionLink(endpoint) }

// Checking a profile never chooses a public probe target on the user's behalf.
// Readiness is distinct from authentication/data transfer, which needs a target.
func CheckConnectionProfile(endpoint string, c Credentials) (string, error) {
	return CheckConnectionProfileWithEngineFile(endpoint, c, "")
}
func CheckConnectionProfileWithEngineFile(endpoint string, c Credentials, path string) (string, error) {
	_, _, closeEngine, err := startConnectionEngineFile(endpoint, c, path)
	if err != nil {
		return "", err
	}
	defer closeEngine()
	u, _ := url.Parse(endpoint)
	if u.Scheme == "hysteria2" || u.Scheme == "tuic" {
		return "параметры и проверенное ядро sing-box готовы; UDP-сервер, TLS и авторизация проверяются при передаче данных", nil
	}
	conn, err := net.DialTimeout("tcp", u.Host, 3*time.Second)
	if err != nil {
		return "", errors.New("сервер подключения недоступен; прямой выход запрещён")
	}
	conn.Close()
	return "ядро sing-box и TCP-сервер доступны; TLS, авторизация и транспорт проверяются при передаче данных", nil
}

// Every runtime executable must match a reviewed official release binary.
// No executable discovery, shell, mutable checksum file or version-only trust.
func verifiedConnectionEngine() (string, error) {
	path := os.Getenv("AGENTPROXY_ENGINE_PATH")
	if path == "" {
		exe, e := os.Executable()
		if e != nil {
			return "", ErrConnectionEngine
		}
		name := "sing-box"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		path = filepath.Join(filepath.Dir(exe), "engine", runtime.GOOS+"-"+runtime.GOARCH, name)
	}
	if err := VerifyConnectionEngineFile(path); err != nil {
		return "", err
	}
	return path, nil
}

// Verify only; never execute a selected file before its digest is trusted.
func VerifyConnectionEngineFile(path string) error {
	if !filepath.IsAbs(path) {
		return ErrConnectionEngine
	}
	info, e := os.Lstat(path)
	if e != nil || !info.Mode().IsRegular() || info.Size() > 256<<20 || info.Mode()&os.ModeSymlink != 0 || runtime.GOOS != "windows" && (info.Mode().Perm()&0022 != 0 || info.Mode().Perm()&0111 == 0) {
		return ErrConnectionEngine
	}
	f, e := os.Open(path)
	if e != nil {
		return ErrConnectionEngine
	}
	h := sha256.New()
	_, e = io.Copy(h, f)
	f.Close()
	actual := hex.EncodeToString(h.Sum(nil))
	trusted, authorized := authorizedConnectionEngines.Load(path)
	if e != nil || actual != connectionEngineHashes[runtime.GOOS+"-"+runtime.GOARCH] && (!authorized || trusted != actual) {
		return ErrConnectionEngine
	}
	return nil
}

// Only the platform's immutable-release verifier authorizes a future binary.
// This in-memory approval never skips the executable hash check on each launch.
var authorizedConnectionEngines sync.Map

func AuthorizeConnectionEngine(path, digest string) { authorizedConnectionEngines.Store(path, digest) }
func CheckConnectionEngineCompatibility(ctx context.Context, path string) error {
	if e := VerifyConnectionEngineFile(path); e != nil {
		return e
	}
	home, e := os.MkdirTemp("", "ap-engine-schema-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(home)
	for _, raw := range []string{
		"vless://00000000-0000-4000-8000-000000000001@127.0.0.1:443?security=tls&type=tcp&flow=xtls-rprx-vision",
		"vless://00000000-0000-4000-8000-000000000001@127.0.0.1:443?security=reality&sni=example.invalid&pbk=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"vless://00000000-0000-4000-8000-000000000001@127.0.0.1:443?type=ws&path=%2F",
		"vless://00000000-0000-4000-8000-000000000001@127.0.0.1:443?type=grpc&serviceName=tunnel",
		"trojan://synthetic@127.0.0.1:443", "ss://aes-128-gcm:synthetic@127.0.0.1:443",
		"vmess://00000000-0000-4000-8000-000000000001@127.0.0.1:443?security=tls",
		"hy2://synthetic@127.0.0.1:443?obfs=salamander&obfs-password=synthetic",
		"tuic://00000000-0000-4000-8000-000000000001:synthetic@127.0.0.1:443?congestion_control=bbr&alpn=h3",
	} {
		p, e := ParseProxy(raw)
		if e != nil {
			return e
		}
		o, e := connectionOutbound(p.Endpoint, Credentials{Username: p.Username, Password: p.Password, Options: p.Options}, true)
		if e != nil {
			return e
		}
		data, _ := json.Marshal(map[string]any{"log": map[string]bool{"disabled": true}, "outbounds": []any{o}, "route": map[string]string{"final": "selected"}})
		cmd := exec.CommandContext(ctx, path, "check", "-c", "stdin")
		cmd.Env = []string{"HOME=" + home, "TMPDIR=" + home, "SYSTEMROOT=" + os.Getenv("SYSTEMROOT")}
		cmd.Dir = home
		cmd.Stdin = bytes.NewReader(data)
		cmd.Stdout = io.Discard
		cmd.Stderr = io.Discard
		if cmd.Run() != nil {
			return errors.New("выпуск несовместим с настройками AgentProxy. Прежнее ядро сохранено")
		}
	}
	return nil
}

func ConnectionEngineDigestMatches(digest string) bool {
	return digest == connectionEngineHashes[runtime.GOOS+"-"+runtime.GOARCH] && digest != ""
}

func startConnectionEngine(endpoint string, c Credentials) (string, Credentials, func(), error) {
	return startConnectionEngineFile(endpoint, c, "")
}
func startConnectionEngineFile(endpoint string, c Credentials, path string) (string, Credentials, func(), error) {
	if !CredentialsMatchEndpoint(c, endpoint) {
		return "", Credentials{}, nil, errors.New("реквизиты привязаны к другому адресу")
	}
	outbound, e := connectionOutbound(endpoint, c, true)
	if e != nil {
		return "", Credentials{}, nil, e
	}
	if path == "" {
		path, e = verifiedConnectionEngine()
	} else {
		e = VerifyConnectionEngineFile(path)
	}
	if e != nil {
		return "", Credentials{}, nil, e
	}
	return launchConnectionEngine(path, outbound)
}

func launchConnectionEngine(path string, outbound map[string]any) (string, Credentials, func(), error) {
	// Reserve an ephemeral IPv4 port. The private SOCKS capability prevents a
	// competing listener from being used if another process wins the bind race.
	l, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		return "", Credentials{}, nil, errors.New("локальный порт ядра sing-box недоступен")
	}
	port := l.Addr().(*net.TCPAddr).Port
	auth := Credentials{Username: randomID(), Password: randomID()}
	config := map[string]any{
		"log":       map[string]any{"disabled": true},
		"inbounds":  []any{map[string]any{"type": "socks", "listen": "127.0.0.1", "listen_port": port, "users": []any{map[string]string{"username": auth.Username, "password": auth.Password}}}},
		"outbounds": []any{outbound},
		"route":     map[string]any{"final": "selected"},
	}
	data, _ := json.Marshal(config)
	cmd := exec.Command(path, "run", "-c", "stdin")
	cmd.Stdin = bytes.NewReader(data)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	// No inherited proxy, TLS key-log, credentials or user sing-box settings.
	cmd.Env = []string{"SYSTEMROOT=" + os.Getenv("SYSTEMROOT")}
	cmd.Dir = os.TempDir()
	l.Close()
	if cmd.Start() != nil {
		return "", Credentials{}, nil, errors.New("не удалось запустить проверенное ядро sing-box")
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	var once sync.Once
	closeEngine := func() { once.Do(func() { _ = cmd.Process.Kill(); <-done }) }
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-done:
			closeEngine()
			return "", Credentials{}, nil, errors.New("ядро sing-box отклонило параметры подключения; прямой выход запрещён")
		default:
		}
		probe, e := net.DialTimeout("tcp4", address, 50*time.Millisecond)
		if e == nil {
			probe.Close()
			return "socks5://" + address, auth, closeEngine, nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	closeEngine()
	return "", Credentials{}, nil, errors.New("ядро sing-box не открыло защищённый маршрут; прямой выход запрещён")
}
