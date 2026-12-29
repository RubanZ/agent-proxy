package platform

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"agentproxy.dev/core/internal/engine"
)

type releaseRoundTrip func(*http.Request) (*http.Response, error)

func (f releaseRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func fixtureRelease(v string, payload []byte) (engineRelease, engineAsset) {
	h := sha256.Sum256(payload)
	a := engineAsset{ID: 1, Name: archiveName(v), Size: int64(len(payload)), Digest: "sha256:" + hex.EncodeToString(h[:]), URL: "https://github.com/SagerNet/sing-box/releases/download/v" + v + "/" + archiveName(v)}
	return engineRelease{ID: 1, Tag: "v" + v, URL: "https://github.com/SagerNet/sing-box/releases/tag/v" + v, Immutable: true, Assets: []engineAsset{a}}, a
}
func fixtureArchive(t *testing.T, v, name string, kind byte, data []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	g := gzip.NewWriter(&b)
	tr := tar.NewWriter(g)
	if name == "" {
		name = "sing-box-" + v + "-" + runtime.GOOS + "-" + runtime.GOARCH + "/" + managedEngineName()
	}
	h := &tar.Header{Name: name, Mode: 0500, Size: int64(len(data)), Typeflag: kind}
	if kind == tar.TypeSymlink {
		h.Size = 0
		h.Linkname = "/tmp/unsafe"
	}
	if e := tr.WriteHeader(h); e != nil {
		t.Fatal(e)
	}
	if kind == tar.TypeReg {
		tr.Write(data)
	}
	tr.Close()
	g.Close()
	return b.Bytes()
}
func fixtureClient(payload []byte) *http.Client {
	return &http.Client{Transport: releaseRoundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(payload)), Header: make(http.Header)}, nil
	})}
}
func TestOfficialEngineReleaseSelection(t *testing.T) {
	r, a := fixtureRelease("1.14.13", []byte("archive"))
	if got, ok := validRelease(r); !ok || got != a {
		t.Fatal("valid future release rejected")
	}
	for _, edit := range []func(*engineRelease){func(r *engineRelease) { r.Immutable = false }, func(r *engineRelease) { r.Prerelease = true }, func(r *engineRelease) { r.Draft = true }, func(r *engineRelease) { r.Tag = "v2.0.0" }, func(r *engineRelease) { r.Assets[0].Digest = "" }, func(r *engineRelease) { r.Assets[0].URL = "https://evil.invalid/a" }} {
		copy := r
		copy.Assets = append([]engineAsset{}, r.Assets...)
		edit(&copy)
		if _, ok := validRelease(copy); ok {
			t.Fatal("unsafe release accepted")
		}
	}
	for _, address := range []string{"http://github.com/file", "https://github.com.evil.invalid/file", "https://user@github.com/file", "https://release-assets.githubusercontent.com:8443/file"} {
		req, _ := http.NewRequest("GET", address, nil)
		if safeEngineURL(req.URL) {
			t.Fatal(address)
		}
	}
	client := engineHTTPClient()
	request, _ := http.NewRequest("GET", "https://evil.invalid/file", nil)
	if client.CheckRedirect(request, []*http.Request{{}}) == nil {
		t.Fatal("unsafe redirect accepted")
	}
	if supportedVersion("1.14.11") || supportedVersion("1.15.0-beta") || compareVersion("1.15.0", "1.14.99") <= 0 {
		t.Fatal("version policy")
	}
}
func TestPreviousOfficialReleaseBelowSupportedMinimum(t *testing.T) {
	// v1.14.11 is the stable predecessor of v1.14.12. The UI update
	// scenario must use controlled data, never weaken this production floor.
	if supportedVersion("1.14.11") || !supportedVersion("1.14.12") {
		t.Fatal("previous stable release must remain below the supported minimum")
	}
}

func TestEngineArchivesFailClosed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("tar platform fixture")
	}
	for _, tc := range []struct {
		name string
		kind byte
	}{{"../sing-box", tar.TypeReg}, {"/tmp/sing-box", tar.TypeReg}, {"", tar.TypeSymlink}} {
		payload := fixtureArchive(t, "1.14.13", tc.name, tc.kind, []byte("fixture"))
		_, a := fixtureRelease("1.14.13", payload)
		if _, e := extractEngine(payload, a, "1.14.13"); e == nil {
			t.Fatal("unsafe archive accepted")
		}
	}
	payload := fixtureArchive(t, "1.14.13", "", tar.TypeReg, []byte("fixture"))
	_, a := fixtureRelease("1.14.13", payload)
	a.Digest = "sha256:" + strings.Repeat("0", 64)
	if _, e := extractEngine(payload, a, "1.14.13"); e == nil {
		t.Fatal("hash mismatch accepted")
	}
}
func TestEngineTransactionalInstallUpdateAndFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("tar platform fixture")
	}
	dir := t.TempDir()
	os.Chmod(dir, 0700)
	progress := func(int, string) {}
	probeCalls := 0
	probe := func(path, v string) error { probeCalls++; return engine.VerifyConnectionEngineFile(path) }
	install := func(v string, probe func(string, string) error) error {
		payload := fixtureArchive(t, v, "", tar.TypeReg, []byte("controlled-engine-"+v))
		r, a := fixtureRelease(v, payload)
		return installReleaseWithProbe(dir, r, a, fixtureClient(payload), progress, probe)
	}
	if e := install("1.14.13", probe); e != nil {
		t.Fatal(e)
	}
	old, e := ManagedConnectionEngine(dir)
	if e != nil {
		t.Fatal(e)
	}
	held, e := os.Open(old)
	if e != nil {
		t.Fatal(e)
	}
	defer held.Close()
	pointer := filepath.Join(filepath.Dir(filepath.Dir(old)), "current.json")
	before, _ := os.ReadFile(pointer)
	if e = install("1.14.14", func(string, string) error { return errors.New("controlled incompatibility") }); e == nil {
		t.Fatal("incompatible release installed")
	}
	after, _ := os.ReadFile(pointer)
	if !bytes.Equal(before, after) {
		t.Fatal("failed update changed selection")
	}
	if e = install("1.14.14", probe); e != nil {
		t.Fatal(e)
	}
	updated, e := ManagedConnectionEngine(dir)
	if e != nil || updated == old {
		t.Fatal("update did not switch")
	}
	data, _ := io.ReadAll(held)
	if string(data) != "controlled-engine-1.14.13" {
		t.Fatal("active previous executable changed")
	}
	if _, e = os.Stat(old); e != nil {
		t.Fatal("previous version removed")
	}
	if e = install("1.14.13", probe); e == nil {
		t.Fatal("downgrade allowed")
	}
	if probeCalls != 2 {
		t.Fatal("unexpected compatibility probes")
	}
	// Every subsequent launch resolves and hashes the executable again.
	os.Chmod(updated, 0700)
	os.WriteFile(updated, []byte("tampered"), 0500)
	if _, e = ManagedConnectionEngine(dir); e == nil {
		t.Fatal("tampering accepted")
	}
}
func TestEngineNetworkAndHashFailureKeepPrevious(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("tar fixture")
	}
	dir := t.TempDir()
	os.Chmod(dir, 0700)
	payload := fixtureArchive(t, "1.14.13", "", tar.TypeReg, []byte("controlled-engine"))
	r, a := fixtureRelease("1.14.13", payload)
	progress := func(int, string) {}
	probe := func(string, string) error { return nil }
	if e := installReleaseWithProbe(dir, r, a, fixtureClient(payload), progress, probe); e != nil {
		t.Fatal(e)
	}
	old, _ := ManagedConnectionEngine(dir)
	future := fixtureArchive(t, "1.14.14", "", tar.TypeReg, []byte("next"))
	rr, aa := fixtureRelease("1.14.14", future)
	for _, client := range []*http.Client{{Transport: releaseRoundTrip(func(*http.Request) (*http.Response, error) { return nil, errors.New("offline") })}, fixtureClient([]byte("wrong hash"))} {
		if e := installReleaseWithProbe(dir, rr, aa, client, progress, probe); e == nil {
			t.Fatal("failed download installed")
		}
		current, e := ManagedConnectionEngine(dir)
		if e != nil || current != old {
			t.Fatal("previous lost")
		}
	}
	// Cache avoids another network check; it never triggers installation.
	u := updateFor(dir)
	u.Checked = time.Now()
	u.Release = r
	u.Asset = a
	status := StartConnectionEngineUpdate(dir, "check", "")
	if status.UpdateState == "checking" || status.CanInstall {
		t.Fatal("cached current release should not reinstall")
	}
	_, _, e := fetchRelease(context.Background(), fixtureClient([]byte(`[]`)))
	if e == nil {
		t.Fatal("empty release list accepted")
	}
}

func TestEngineWindowsZIPBoundaries(t *testing.T) {
	for _, name := range []string{"sing-box-1.14.13-windows-amd64/sing-box.exe", "../sing-box.exe"} {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		f, _ := z.Create(name)
		f.Write([]byte("controlled"))
		z.Close()
		_, a := fixtureRelease("1.14.13", b.Bytes())
		data, e := extractEngineForPlatform(b.Bytes(), a, "1.14.13", "windows", "amd64")
		if name[0] == '.' && e == nil {
			t.Fatal("ZIP traversal accepted")
		}
		if name[0] != '.' && (e != nil || string(data) != "controlled") {
			t.Fatal("valid ZIP rejected", e)
		}
	}
}
