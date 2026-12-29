package platform

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	zipbinary "encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentproxy.dev/core/internal/engine"
)

const releaseAPI = "https://api.github.com/repos/SagerNet/sing-box/releases?per_page=10"
const maxArchive = 128 << 20
const maxExecutable = 256 << 20

type engineAsset struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	Digest string `json:"digest"`
	URL    string `json:"browser_download_url"`
}
type engineRelease struct {
	ID         int64         `json:"id"`
	Tag        string        `json:"tag_name"`
	URL        string        `json:"html_url"`
	Draft      bool          `json:"draft"`
	Prerelease bool          `json:"prerelease"`
	Immutable  bool          `json:"immutable"`
	Assets     []engineAsset `json:"assets"`
}
type engineReceipt struct {
	Version string        `json:"version"`
	Digest  string        `json:"executableSHA256"`
	Release engineRelease `json:"release"`
	Asset   engineAsset   `json:"asset"`
}
type engineUpdate struct {
	BlockedDigest  string
	mu             sync.Mutex
	Busy           bool
	State, Message string
	Progress       int
	Checked        time.Time
	Release        engineRelease
	Asset          engineAsset
}

var errEngineIncompatible = errors.New("выпуск несовместим с AgentProxy")
var engineUpdates sync.Map

func updateFor(dir string) *engineUpdate {
	value, _ := engineUpdates.LoadOrStore(dir, &engineUpdate{})
	return value.(*engineUpdate)
}

func stableVersion(v string) ([3]int, bool) {
	var result [3]int
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return result, false
	}
	for i, p := range parts {
		if p == "" || len(p) > 4 || len(p) > 1 && p[0] == '0' {
			return result, false
		}
		for _, c := range p {
			if c < '0' || c > '9' {
				return result, false
			}
		}
		n, e := strconv.Atoi(p)
		if e != nil {
			return result, false
		}
		result[i] = n
	}
	return result, true
}
func compareVersion(a, b string) int {
	aa, ok := stableVersion(a)
	bb, ok2 := stableVersion(b)
	if !ok || !ok2 {
		return -1
	}
	for i := range aa {
		if aa[i] < bb[i] {
			return -1
		}
		if aa[i] > bb[i] {
			return 1
		}
	}
	return 0
}
func supportedVersion(v string) bool {
	n, ok := stableVersion(v)
	return ok && n[0] == 1 && compareVersion(v, engine.ConnectionEngineVersion) >= 0
}
func archiveName(v string) string {
	ext := ".tar.gz"
	if runtime.GOOS == "windows" {
		ext = ".zip"
	}
	return "sing-box-" + v + "-" + runtime.GOOS + "-" + runtime.GOARCH + ext
}
func validRelease(r engineRelease) (engineAsset, bool) {
	v := strings.TrimPrefix(r.Tag, "v")
	if r.Tag != "v"+v || !supportedVersion(v) || r.ID <= 0 || r.Draft || r.Prerelease || !r.Immutable || r.URL != "https://github.com/SagerNet/sing-box/releases/tag/"+r.Tag {
		return engineAsset{}, false
	}
	var found engineAsset
	count := 0
	for _, a := range r.Assets {
		if a.Name != archiveName(v) {
			continue
		}
		count++
		digest, e := hex.DecodeString(strings.TrimPrefix(a.Digest, "sha256:"))
		if a.ID <= 0 || a.Size <= 0 || a.Size > maxArchive || !strings.HasPrefix(a.Digest, "sha256:") || len(digest) != 32 || e != nil || a.URL != "https://github.com/SagerNet/sing-box/releases/download/"+r.Tag+"/"+a.Name {
			return engineAsset{}, false
		}
		found = a
	}
	return found, count == 1
}
func safeEngineURL(u *url.URL) bool {
	return u.Scheme == "https" && u.User == nil && u.Fragment == "" && (u.Port() == "" || u.Port() == "443") && (u.Hostname() == "api.github.com" || u.Hostname() == "github.com" || u.Hostname() == "release-assets.githubusercontent.com")
}
func engineHTTPClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	return &http.Client{Transport: tr, Timeout: 3 * time.Minute, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 3 || !safeEngineURL(r.URL) || len(via) > 0 && (via[0].URL.Hostname() != "github.com" || r.URL.Hostname() != "release-assets.githubusercontent.com" && (r.URL.Hostname() != "github.com" || r.URL.Path != via[0].URL.Path)) {
			return errors.New("небезопасное перенаправление выпуска")
		}
		return nil
	}}
}
func readOfficial(ctx context.Context, client *http.Client, address string, limit int64, progress func(int64)) ([]byte, error) {
	u, e := url.Parse(address)
	if e != nil || !safeEngineURL(u) {
		return nil, errors.New("недопустимый адрес выпуска")
	}
	req, e := http.NewRequestWithContext(ctx, "GET", address, nil)
	if e != nil {
		return nil, e
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "AgentProxy")
	res, e := client.Do(req)
	if e != nil {
		return nil, errors.New("GitHub недоступен. Проверьте сеть и повторите")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("GitHub вернул HTTP %d. Повторите проверку позже", res.StatusCode)
	}
	var b bytes.Buffer
	buf := make([]byte, 64<<10)
	for {
		n, err := res.Body.Read(buf)
		if int64(b.Len()+n) > limit {
			return nil, errors.New("файл выпуска превышает допустимый размер")
		}
		b.Write(buf[:n])
		if progress != nil {
			progress(int64(b.Len()))
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errors.New("загрузка прервана. Повторите попытку")
		}
	}
	return b.Bytes(), nil
}
func fetchRelease(ctx context.Context, client *http.Client) (engineRelease, engineAsset, error) {
	raw, e := readOfficial(ctx, client, releaseAPI, 4<<20, nil)
	if e != nil {
		return engineRelease{}, engineAsset{}, e
	}
	var releases []engineRelease
	if json.Unmarshal(raw, &releases) != nil {
		return engineRelease{}, engineAsset{}, errors.New("не удалось прочитать список выпусков")
	}
	var best engineRelease
	var asset engineAsset
	for _, r := range releases {
		a, ok := validRelease(r)
		if ok && (best.Tag == "" || compareVersion(strings.TrimPrefix(r.Tag, "v"), strings.TrimPrefix(best.Tag, "v")) > 0) {
			best = r
			asset = a
		}
	}
	if best.Tag == "" {
		return best, asset, errors.New("нет совместимого стабильного выпуска с подтверждённым SHA-256")
	}
	return best, asset, nil
}

// Never extract paths from an archive. Only the exact regular executable is read.
func extractEngine(payload []byte, a engineAsset, v string) ([]byte, error) {
	return extractEngineForPlatform(payload, a, v, runtime.GOOS, runtime.GOARCH)
}
func extractEngineForPlatform(payload []byte, a engineAsset, v, goos, goarch string) ([]byte, error) {
	h := sha256.Sum256(payload)
	if int64(len(payload)) != a.Size || "sha256:"+hex.EncodeToString(h[:]) != a.Digest {
		return nil, errors.New("SHA-256 архива не совпадает. Установка отменена")
	}
	binary := "sing-box"
	if goos == "windows" {
		binary += ".exe"
	}
	expected := "sing-box-" + v + "-" + goos + "-" + goarch + "/" + binary
	var result []byte
	count := 0
	var total int64
	accept := func(name string, size int64, regular bool, rd io.Reader) error {
		if filepath.IsAbs(name) || strings.Contains(name, "\\") || strings.Contains(name, ":") {
			return errors.New("опасный путь в архиве")
		}
		for _, p := range strings.Split(name, "/") {
			if p == ".." {
				return errors.New("опасный путь в архиве")
			}
		}
		if size < 0 || size > maxExecutable {
			return errors.New("слишком большой файл в архиве")
		}
		total += size
		if total > 512<<20 {
			return errors.New("распакованный архив слишком велик")
		}
		if name == expected {
			if !regular || count != 0 {
				return errors.New("небезопасный исполняемый файл в архиве")
			}
			count++
			var e error
			result, e = io.ReadAll(io.LimitReader(rd, maxExecutable+1))
			if e != nil || len(result) == 0 || int64(len(result)) != size {
				return errors.New("неполный исполняемый файл")
			}
		}
		return nil
	}
	if goos == "windows" {
		// Bound the central directory before the standard reader allocates entries.
		end := -1
		for i := len(payload) - 22; i >= 0 && i >= len(payload)-65557; i-- {
			if bytes.Equal(payload[i:i+4], []byte{'P', 'K', 5, 6}) && i+22+int(zipbinary.LittleEndian.Uint16(payload[i+20:i+22])) == len(payload) {
				end = i
				break
			}
		}
		if end < 0 {
			return nil, errors.New("неверный ZIP-каталог")
		}
		eocd := payload[end:]
		count := zipbinary.LittleEndian.Uint16(eocd[10:12])
		size := zipbinary.LittleEndian.Uint32(eocd[12:16])
		offset := zipbinary.LittleEndian.Uint32(eocd[16:20])
		if zipbinary.LittleEndian.Uint32(eocd[4:8]) != 0 || zipbinary.LittleEndian.Uint16(eocd[8:10]) != count || count > 128 || size > 1<<20 || uint64(offset)+uint64(size) > uint64(end) {
			return nil, errors.New("ZIP-каталог превышает ограничения")
		}
		z, e := zip.NewReader(bytes.NewReader(payload), int64(len(payload)))
		if e != nil || len(z.File) > 128 {
			return nil, errors.New("неверный ZIP-архив")
		}
		for _, f := range z.File {
			if f.Mode()&os.ModeSymlink != 0 {
				return nil, errors.New("симлинк в архиве")
			}
			rd, e := f.Open()
			if e != nil {
				return nil, e
			}
			e = accept(f.Name, int64(f.UncompressedSize64), f.Mode().IsRegular(), rd)
			rd.Close()
			if e != nil {
				return nil, e
			}
		}
	} else {
		gz, e := gzip.NewReader(bytes.NewReader(payload))
		if e != nil {
			return nil, errors.New("неверный gzip-архив")
		}
		defer gz.Close()
		tr := tar.NewReader(io.LimitReader(gz, 512<<20+1))
		for entries := 0; ; entries++ {
			f, e := tr.Next()
			if e == io.EOF {
				break
			}
			if e != nil || entries >= 128 {
				return nil, errors.New("неверный tar-архив")
			}
			if f.Typeflag != tar.TypeReg && f.Typeflag != tar.TypeDir {
				return nil, errors.New("небезопасный тип файла в архиве")
			}
			if e = accept(f.Name, f.Size, f.Typeflag == tar.TypeReg, tr); e != nil {
				return nil, e
			}
		}
	}
	if count != 1 {
		return nil, errors.New("исполняемый файл не найден в архиве")
	}
	return result, nil
}
func engineRoot(dir string) (string, error) {
	root := dir
	for _, p := range []string{"", "engines", runtime.GOOS + "-" + runtime.GOARCH} {
		if p != "" {
			root = filepath.Join(root, p)
		}
		if e := CheckPrivateDir(root); e != nil {
			return "", e
		}
	}
	return root, nil
}
func privateJSON(path string, value any) error {
	raw, e := json.Marshal(value)
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".receipt-")
	if e != nil {
		return e
	}
	temp := f.Name()
	defer os.Remove(temp)
	if f.Chmod(0600) != nil {
		f.Close()
		return errors.New("не удалось защитить файл")
	}
	_, e = f.Write(raw)
	if e == nil {
		e = f.Sync()
	}
	closeErr := f.Close()
	if e != nil {
		return e
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(temp, path)
}
func selectedEngine(dir string) (string, string, bool, error) {
	root := filepath.Join(dir, "engines", runtime.GOOS+"-"+runtime.GOARCH)
	pointer := filepath.Join(root, "current.json")
	if _, e := os.Lstat(pointer); os.IsNotExist(e) {
		return "", "", false, nil
	}
	fail := func() (string, string, bool, error) { return "", "", true, engine.ErrConnectionEngine }
	if _, e := engineRoot(dir); e != nil || !connectionEnginePrivateFile(pointer) {
		return fail()
	}
	info, statErr := os.Lstat(pointer)
	if statErr != nil || info.Size() > 4096 {
		return fail()
	}
	raw, e := os.ReadFile(pointer)
	if e != nil || len(raw) > 4096 {
		return fail()
	}
	var current struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(raw, &current) != nil || !supportedVersion(current.Version) {
		return fail()
	}
	folder := filepath.Join(root, current.Version)
	if CheckPrivateDir(folder) != nil {
		return fail()
	}
	receiptPath := filepath.Join(folder, "release.json")
	if !connectionEnginePrivateFile(receiptPath) {
		return fail()
	}
	info, statErr = os.Lstat(receiptPath)
	if statErr != nil || info.Size() > 65536 {
		return fail()
	}
	raw, e = os.ReadFile(receiptPath)
	if e != nil || len(raw) > 65536 {
		return fail()
	}
	var receipt engineReceipt
	if json.Unmarshal(raw, &receipt) != nil || receipt.Version != current.Version {
		return fail()
	}
	asset, ok := validRelease(receipt.Release)
	if !ok || asset != receipt.Asset {
		return fail()
	}
	digest, e := hex.DecodeString(receipt.Digest)
	if e != nil || len(digest) != 32 {
		return fail()
	}
	path := filepath.Join(folder, managedEngineName())
	if !connectionEnginePrivateFile(path) {
		return fail()
	}
	if current.Version == engine.ConnectionEngineVersion {
		if engine.VerifyConnectionEngineFile(path) != nil {
			return fail()
		}
	} else {
		engine.AuthorizeConnectionEngine(path, receipt.Digest)
		if engine.VerifyConnectionEngineFile(path) != nil {
			return fail()
		}
	}
	return path, current.Version, true, nil
}

type engineVersionOutput struct{ bytes.Buffer }

func (b *engineVersionOutput) Write(p []byte) (int, error) {
	if b.Len()+len(p) > 16384 {
		return 0, errors.New("слишком большой ответ ядра")
	}
	return b.Buffer.Write(p)
}
func engineCompatibility(path, version string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	home, e := os.MkdirTemp("", "ap-engine-check-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(home)
	run := func(args []string, input []byte) ([]byte, error) {
		cmd := exec.CommandContext(ctx, path, args...)
		cmd.Env = []string{"HOME=" + home, "TMPDIR=" + home, "SYSTEMROOT=" + os.Getenv("SYSTEMROOT")}
		cmd.Dir = home
		cmd.Stdin = bytes.NewReader(input)
		var out engineVersionOutput
		cmd.Stdout = &out
		cmd.Stderr = io.Discard
		e := cmd.Run()
		if out.Len() > 16384 {
			return nil, errors.New("неверный ответ ядра")
		}
		return out.Bytes(), e
	}
	raw, e := run([]string{"version"}, nil)
	if e != nil || !strings.HasPrefix(string(raw), "sing-box version "+version+"\n") {
		return errors.New("версия исполняемого файла не соответствует выпуску")
	}
	return engine.CheckConnectionEngineCompatibility(ctx, path)
}
func installRelease(dir string, r engineRelease, a engineAsset, client *http.Client, progress func(int, string)) error {
	return installReleaseWithProbe(dir, r, a, client, progress, engineCompatibility)
}
func installReleaseWithProbe(dir string, r engineRelease, a engineAsset, client *http.Client, progress func(int, string), probe func(string, string) error) error {
	v := strings.TrimPrefix(r.Tag, "v")
	valid, ok := validRelease(r)
	if !ok || valid != a {
		return errors.New("выпуск не подтверждён")
	}
	root, e := engineRoot(dir)
	if e != nil {
		return e
	}
	lock, e := Lock(filepath.Join(root, "update.lock"))
	if e != nil {
		return e
	}
	defer lock.Close()
	if _, _, handled, err := selectedEngine(dir); handled && err != nil {
		return errors.New("текущая установка не прошла проверку. Предыдущее ядро сохранено")
	}
	old := connectionEngineState(dir)
	if old.State == "ready" && compareVersion(v, old.Version) < 0 {
		return errors.New("установка более старой версии запрещена")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	progress(5, "Загрузка официального архива")
	payload, e := readOfficial(ctx, client, a.URL, a.Size, func(n int64) { progress(5+int(n*65/a.Size), "Загрузка официального архива") })
	if e != nil {
		return e
	}
	progress(75, "Проверка SHA-256 и архива")
	data, e := extractEngine(payload, a, v)
	if e != nil {
		return e
	}
	h := sha256.Sum256(data)
	digest := hex.EncodeToString(h[:])
	if v == engine.ConnectionEngineVersion && !engine.ConnectionEngineDigestMatches(digest) {
		return errors.New("исполняемый файл не совпадает с закреплённым SHA-256")
	}
	stage, e := os.MkdirTemp(root, ".update-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(stage)
	path := filepath.Join(stage, managedEngineName())
	mode := os.FileMode(0500)
	if runtime.GOOS == "windows" {
		mode = 0600
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if !connectionEnginePrivateFile(path) {
		return errors.New("не удалось защитить файл ядра")
	}
	// This digest comes only from the verified immutable official archive.
	if v != engine.ConnectionEngineVersion {
		engine.AuthorizeConnectionEngine(path, digest)
	}
	if e = engine.VerifyConnectionEngineFile(path); e != nil {
		return e
	}
	progress(85, "Проверка совместимости")
	if e = probe(path, v); e != nil {
		return fmt.Errorf("%w. Прежнее ядро сохранено: %v", errEngineIncompatible, e)
	}
	r.Assets = []engineAsset{a}
	if e = privateJSON(filepath.Join(stage, "release.json"), engineReceipt{v, digest, r, a}); e != nil {
		return e
	}
	progress(95, "Сохранение проверенной версии")
	dest := filepath.Join(root, v)
	if _, e = os.Lstat(dest); e == nil { // Never replace a directory that an active lease may be using.
		existing := filepath.Join(dest, managedEngineName())
		info, statErr := os.Lstat(existing)
		if statErr != nil || info.Size() > maxExecutable || !connectionEnginePrivateFile(existing) {
			return errors.New("существующий файл версии не прошёл проверку")
		}
		raw, readErr := os.ReadFile(existing)
		sum := sha256.Sum256(raw)
		if readErr != nil || hex.EncodeToString(sum[:]) != digest {
			return errors.New("версия уже существует с другим содержимым; прежнее ядро сохранено")
		}
		if !connectionEnginePrivateFile(filepath.Join(dest, managedEngineName())) || CheckPrivateDir(dest) != nil {
			return errors.New("каталог установленной версии небезопасен")
		}
		if e = privateJSON(filepath.Join(dest, "release.json"), engineReceipt{v, digest, r, a}); e != nil {
			return e
		}
	} else if os.IsNotExist(e) {
		if e = os.Rename(stage, dest); e != nil {
			return e
		}
	} else {
		return e
	}
	if CheckPrivateDir(dest) != nil || !connectionEnginePrivateFile(filepath.Join(dest, "release.json")) {
		return errors.New("не удалось проверить сохранённую версию")
	}
	finalPath := filepath.Join(dest, managedEngineName())
	if v != engine.ConnectionEngineVersion {
		engine.AuthorizeConnectionEngine(finalPath, digest)
	}
	if e = engine.VerifyConnectionEngineFile(finalPath); e != nil {
		return e
	}
	// Only this small pointer changes. Existing processes retain their executable.
	return privateJSON(filepath.Join(root, "current.json"), map[string]string{"version": v})
}
func StartConnectionEngineUpdate(dir, action, target string) ConnectionEngineStatus {
	u := updateFor(dir)
	u.mu.Lock()
	if u.Busy || action == "check" && !u.Checked.IsZero() && time.Since(u.Checked) < 30*time.Minute {
		u.mu.Unlock()
		return ConnectionEngineState(dir)
	}
	if action != "check" && action != "refresh" && action != "install" {
		u.mu.Unlock()
		return ConnectionEngineState(dir)
	}
	if action == "install" && u.BlockedDigest != "" && u.BlockedDigest == u.Asset.Digest {
		u.State = "error"
		u.Message = "Этот выпуск несовместим с AgentProxy"
		u.mu.Unlock()
		return ConnectionEngineState(dir)
	}
	if action == "install" && (!supportedVersion(target) || "v"+target != u.Release.Tag) {
		u.State = "error"
		u.Message = "Сначала проверьте доступный выпуск"
		u.mu.Unlock()
		return ConnectionEngineState(dir)
	}
	u.Busy = true
	u.State = "checking"
	u.Message = "Проверка официальных выпусков"
	u.Progress = 0
	u.mu.Unlock()
	go func() {
		client := engineHTTPClient()
		defer client.CloseIdleConnections()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		r, a, e := fetchRelease(ctx, client)
		if e == nil && action == "install" && r.Tag != "v"+target {
			e = errors.New("доступный выпуск изменился. Проверьте обновления ещё раз")
		}
		if e == nil {
			u.mu.Lock()
			u.Release = r
			u.Asset = a
			u.Checked = time.Now()
			u.mu.Unlock()
		}
		if e == nil && action == "install" {
			u.mu.Lock()
			u.State = "installing"
			u.mu.Unlock()
			e = installRelease(dir, r, a, client, func(p int, m string) { u.mu.Lock(); u.Progress = p; u.Message = m; u.mu.Unlock() })
		}
		u.mu.Lock()
		defer u.mu.Unlock()
		u.Busy = false
		if e != nil {
			u.State = "error"
			u.Message = e.Error()
			if errors.Is(e, errEngineIncompatible) {
				u.BlockedDigest = a.Digest
			}
			return
		}
		u.State = "checked"
		u.Message = "Проверка завершена"
		if u.BlockedDigest == a.Digest {
			u.State = "error"
			u.Message = "Этот выпуск несовместим с AgentProxy. Прежнее ядро сохранено"
		}
		if action == "install" {
			u.Progress = 100
			u.Message = "Ядро установлено. Новые сессии используют эту версию"
		}
	}()
	return ConnectionEngineState(dir)
}
func ConnectionEngineState(dir string) ConnectionEngineStatus {
	s := connectionEngineState(dir)
	if s.State == "ready" {
		s.InstalledVersion = s.Version
	}
	u := updateFor(dir)
	u.mu.Lock()
	defer u.mu.Unlock()
	s.UpdateState = u.State
	s.UpdateMessage = u.Message
	s.Progress = u.Progress
	if u.Release.Tag != "" {
		s.AvailableVersion = strings.TrimPrefix(u.Release.Tag, "v")
		s.ReleaseURL = u.Release.URL
		s.CanInstall = !u.Busy && s.State != "invalid" && u.BlockedDigest != u.Asset.Digest && (s.State != "ready" || compareVersion(s.AvailableVersion, s.Version) > 0)
		if !u.Busy && s.State == "ready" && compareVersion(s.AvailableVersion, s.Version) <= 0 && u.State != "error" {
			s.UpdateMessage = "Установлена актуальная совместимая версия"
		}
	}
	return s
}
