package platform

import (
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

type InstalledAgent struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Command string `json:"command"`
	Path    string `json:"path"`
	Managed bool   `json:"managed"`
	Reason  string `json:"reason"`
}

// Detection only reads files. It never runs CLI probes, login shells or shell startup files.
// pathEnv is already expanded by DiscoveryPath for the host, or injected by tests.
func DiscoverAgents(pathEnv, self string, explicit map[string]string) []InstalledAgent {
	found := []InstalledAgent{}
	seen := map[string]bool{}
	identities := []os.FileInfo{}
	for _, a := range AgentCatalog {
		pinned := explicit[a.ID]
		p, err := resolveExecutable(a.Command, pinned, pathEnv, self, false)
		if err != nil && pinned != "" {
			p, err = resolveExecutable(a.Command, "", pathEnv, self, false)
		}
		if err != nil {
			continue
		}
		item := InstalledAgent{ID: a.ID, Name: a.Name, Command: a.Command, Path: p, Reason: "Управляемый запуск пока не поддерживается"}
		if a.ID == "codex" || a.ID == "claude" || a.ID == "agy" {
			resolved, e := ResolveCLI(a.ID, pinned, pathEnv, self)
			item.Managed = e == nil
			if e == nil {
				item.Path = resolved
				item.Reason = ""
			} else {
				item.Reason = "Безопасный запуск недоступен: проверьте путь к исходному CLI"
			}
		}
		if a.ID == "rovo" {
			item.Reason = "Найден acli; наличие подкоманды Rovo не проверено. Управляемый запуск не поддерживается"
		}
		// Canonical path deduplication also catches aliases and version-manager symlinks.
		key := item.Path
		if runtime.GOOS == "windows" {
			key = strings.ToLower(key)
		}
		info, _ := os.Stat(item.Path)
		duplicate := seen[key]
		for _, prior := range identities {
			if info != nil && os.SameFile(info, prior) {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		seen[key] = true
		if info != nil {
			identities = append(identities, info)
		}
		found = append(found, item)
	}
	return found
}

// GUI applications on macOS inherit a short launchd PATH. Add known install
// locations without executing user-controlled shell configuration. Other OSes
// retain the existing PATH behavior and executable policy.
func DiscoveryPath(pathEnv string) string {
	if runtime.GOOS != "darwin" {
		return pathEnv
	}
	home, _ := os.UserHomeDir()
	return discoveryPathForHome(pathEnv, home, os.Getenv)
}

func discoveryPathForHome(pathEnv, home string, getenv func(string) string) string {
	dirs := filepath.SplitList(pathEnv)
	add := func(p string) {
		if filepath.IsAbs(p) {
			dirs = append(dirs, p)
		}
	}
	// Honor explicit manager locations, then deterministic defaults.
	nvm := getenv("NVM_DIR")
	if !filepath.IsAbs(nvm) {
		nvm = filepath.Join(home, ".nvm")
	}
	versions, _ := os.ReadDir(filepath.Join(nvm, "versions/node"))
	sort.Slice(versions, func(i, j int) bool { return versionGreater(versions[i].Name(), versions[j].Name()) })
	// Resolve bounded local alias chains, never shell expressions from alias files.
	alias, _ := os.ReadFile(filepath.Join(nvm, "alias/default"))
	token := strings.TrimSpace(string(alias))
	for hop := 0; hop < 10 && token != "" && filepath.Base(token) == token && token != "." && token != ".."; hop++ {
		next, err := os.ReadFile(filepath.Join(nvm, "alias", token))
		if err != nil {
			break
		}
		token = strings.TrimSpace(string(next))
	}
	if token != "" && strings.ContainsAny(token, "0123456789") && strings.Trim(token, "v0123456789.") == "" {
		prefix := "v" + strings.TrimPrefix(token, "v")
		for _, v := range versions {
			if v.Name() == prefix || strings.HasPrefix(v.Name(), prefix+".") {
				add(filepath.Join(nvm, "versions/node", v.Name(), "bin"))
				break
			}
		}
	}
	for _, v := range versions {
		add(filepath.Join(nvm, "versions/node", v.Name(), "bin"))
	}
	for _, base := range []string{getenv("FNM_DIR"), filepath.Join(home, ".fnm"), filepath.Join(home, ".local/share/fnm"), filepath.Join(home, "Library/Application Support/fnm")} {
		if filepath.IsAbs(base) {
			add(filepath.Join(base, "aliases/default/bin"))
		}
	}
	if xdg := getenv("XDG_DATA_HOME"); filepath.IsAbs(xdg) {
		add(filepath.Join(xdg, "fnm/aliases/default/bin"))
	}
	for _, suffix := range []string{".volta/bin", ".asdf/shims", ".local/share/mise/shims", ".local/bin", "Library/pnpm", ".yarn/bin", ".bun/bin", ".nix-profile/bin", ".opencode/bin", ".vite-plus/bin", ".grok/bin", ".minimax-code/bin"} {
		add(filepath.Join(home, suffix))
	}
	for _, p := range []string{"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin", "/opt/local/bin", "/nix/var/nix/profiles/default/bin"} {
		add(p)
	}
	// Orca also finds the real bundled Codex CLI when no shell installation exists.
	for _, sub := range []string{"Contents/Resources/codex-cli/bin", "Contents/Resources"} {
		for _, root := range []string{filepath.Join(home, "Applications"), "/Applications"} {
			for _, app := range []string{"ChatGPT.app", "Codex.app"} {
				add(filepath.Join(root, app, sub))
			}
		}
	}
	unique := []string{}
	seen := map[string]bool{}
	for _, d := range dirs {
		if filepath.IsAbs(d) {
			d = filepath.Clean(d)
			if !seen[d] {
				seen[d] = true
				unique = append(unique, d)
			}
		}
	}
	return strings.Join(unique, string(os.PathListSeparator))
}

func versionGreater(a, b string) bool {
	aa, bb := strings.Split(strings.TrimPrefix(a, "v"), "."), strings.Split(strings.TrimPrefix(b, "v"), ".")
	for i := 0; i < len(aa) && i < len(bb); i++ {
		x, _ := strconv.Atoi(aa[i])
		y, _ := strconv.Atoi(bb[i])
		if x != y {
			return x > y
		}
	}
	return a > b
}
