package platform

import (
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"debug/macho"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Scripts are rejected unless explicitly pinned and inspected. Auto-discovery accepts binary CLIs,
// including node shebang scripts, but excludes known AgentProxy wrappers before following PATH.
func ResolveCLI(agent, explicit, pathEnv, self string) (string, error) {
	if agent != "codex" && agent != "claude" && agent != "agy" {
		return "", errors.New("неизвестный агент")
	}
	if os.Getenv("AGENTPROXY_DEV_MANAGED") == "1" {
		return "", errors.New("повторный управляемый запуск заблокирован")
	}
	return resolveExecutable(agent, explicit, pathEnv, self, true)
}

func resolveExecutable(agent, explicit, pathEnv, self string, managed bool) (string, error) {
	candidates := []string{explicit}
	if explicit == "" {
		candidates = nil
		for _, d := range filepath.SplitList(pathEnv) {
			if !filepath.IsAbs(d) {
				continue
			}
			candidates = append(candidates, filepath.Join(d, agent+func() string {
				if runtime.GOOS == "windows" {
					return ".exe"
				}
				return ""
			}()))
		}
	}
	for _, candidate := range candidates {
		if !filepath.IsAbs(candidate) {
			continue
		}
		resolved, e := filepath.EvalSymlinks(candidate)
		if e != nil {
			continue
		}
		info, e := os.Stat(resolved)
		if e != nil || !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode()&0111 == 0 {
			continue
		}
		resolvedSelf, _ := filepath.EvalSymlinks(self)
		if resolved == resolvedSelf || agentProxyPath(candidate) || agentProxyPath(resolved) || copiedSelf(resolved, self, info) {
			continue
		}
		f, e := os.Open(resolved)
		if e != nil {
			continue
		}
		head, readErr := io.ReadAll(io.LimitReader(f, 65536))
		f.Close()
		if readErr != nil || len(head) == 0 {
			continue
		}
		low := bytes.ToLower(head)
		// Also reject copied native helpers, not just shell wrappers and symlinks.
		if bytes.Contains(low, []byte("agentproxy.dev/core")) {
			continue
		}
		if bytes.HasPrefix(head, []byte("#!")) {
			if bytes.Contains(low, []byte("agent-proxy")) || bytes.Contains(low, []byte("agentproxy")) {
				continue
			}
			first := strings.SplitN(string(head), "\n", 2)[0]
			interpreter := strings.Fields(strings.TrimPrefix(first, "#!"))
			if managed && explicit == "" && !nodeShebang(interpreter) {
				continue
			}
			if managed && !shebangAvailable(interpreter, pathEnv, self) {
				continue
			}
		} else if !executableHeader(head) {
			continue
		} else if agentProxyBinary(resolved) {
			continue
		}
		return resolved, nil
	}
	return "", errors.New("безопасный CLI не найден: укажите абсолютный путь к исходному CLI, обёртки AgentProxy исключены")
}

func agentProxyBinary(path string) bool {
	const helper = "agentproxy.dev/core/cmd/agentproxy-dev"
	if build, err := buildinfo.ReadFile(path); err == nil {
		return build.Path == helper
	}
	// Universal Mach-O needs each embedded executable inspected separately. This
	// also excludes older or re-signed helpers whose bytes differ from our own.
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	fat, err := macho.NewFatFile(f)
	if err != nil {
		return false
	}
	for _, arch := range fat.Arches {
		if build, err := buildinfo.Read(io.NewSectionReader(f, int64(arch.Offset), int64(arch.Size))); err == nil && build.Path == helper {
			return true
		}
	}
	return false
}

// Go buildinfo does not support every universal Mach-O layout. Byte-identical
// copies of our own helper must also be rejected after renaming or hard-linking.
func copiedSelf(candidate, self string, info os.FileInfo) bool {
	other, err := os.Stat(self)
	if err != nil {
		return false
	}
	if os.SameFile(info, other) {
		return true
	}
	if info.Size() != other.Size() {
		return false
	}
	digest := func(path string) ([]byte, error) {
		f, e := os.Open(path)
		if e != nil {
			return nil, e
		}
		defer f.Close()
		h := sha256.New()
		_, e = io.Copy(h, f)
		return h.Sum(nil), e
	}
	a, e := digest(candidate)
	if e != nil {
		return false
	}
	b, e := digest(self)
	return e == nil && bytes.Equal(a, b)
}

func nodeShebang(fields []string) bool {
	if len(fields) == 0 {
		return false
	}
	name := filepath.Base(fields[0])
	if name == "env" && len(fields) > 1 {
		name = fields[1]
	}
	return name == "node" || name == "bun"
}

func shebangAvailable(fields []string, pathEnv, self string) bool {
	if len(fields) == 0 {
		return false
	}
	command := fields[0]
	if filepath.Base(command) == "env" {
		if len(fields) < 2 {
			return false
		}
		command = fields[1]
		if command == "-S" {
			if len(fields) < 3 {
				return false
			}
			command = fields[2]
		}
		_, err := resolveExecutable(command, "", pathEnv, self, false)
		return err == nil
	}
	info, err := os.Stat(command)
	return filepath.IsAbs(command) && err == nil && info.Mode().IsRegular() && info.Mode()&0111 != 0
}

func agentProxyPath(path string) bool {
	path = strings.ToLower(filepath.ToSlash(path))
	for _, part := range strings.Split(path, "/") {
		if part == "agentproxy" || strings.HasPrefix(part, "agentproxy-") || strings.HasPrefix(part, "agentproxy ") || part == "agentproxy.app" {
			return true
		}
	}
	return false
}

func executableHeader(b []byte) bool {
	if len(b) < 4 {
		return false
	}
	return bytes.HasPrefix(b, []byte("\x7fELF")) || bytes.HasPrefix(b, []byte("MZ")) ||
		bytes.Equal(b[:4], []byte{0xcf, 0xfa, 0xed, 0xfe}) || bytes.Equal(b[:4], []byte{0xfe, 0xed, 0xfa, 0xcf}) ||
		bytes.Equal(b[:4], []byte{0xce, 0xfa, 0xed, 0xfe}) || bytes.Equal(b[:4], []byte{0xfe, 0xed, 0xfa, 0xce}) ||
		bytes.Equal(b[:4], []byte{0xca, 0xfe, 0xba, 0xbe}) || bytes.Equal(b[:4], []byte{0xca, 0xfe, 0xba, 0xbf})
}
