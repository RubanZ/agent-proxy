//go:build !windows

package platform

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixtureCLI(t *testing.T, dir, name, body string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(body, "env node") {
		if err := os.WriteFile(filepath.Join(dir, "node"), []byte("\x7fELFfixture-runtime"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestInstalledCatalogAndWrapperShadowing(t *testing.T) {
	root := t.TempDir()
	wrappers := filepath.Join(root, "wrappers")
	real := filepath.Join(root, "real")
	fixtureCLI(t, wrappers, "codex", "#!/bin/sh\nexec agentproxy-dev run codex\n")
	original := fixtureCLI(t, real, "codex", "#!/usr/bin/env node\nthrow Error('must never execute')\n")
	paths := wrappers + string(os.PathListSeparator) + real
	found := DiscoverAgents(paths, "/missing/self", nil)
	canonical, _ := filepath.EvalSymlinks(original)
	if len(found) != 1 || found[0].ID != "codex" || found[0].Path != canonical || !found[0].Managed {
		t.Fatalf("%+v", found)
	}
	// A wrapper-only PATH must not produce an installed agent.
	if got := DiscoverAgents(wrappers, "/missing/self", nil); len(got) != 0 {
		t.Fatal(got)
	}
	os.Remove(original)
	if got := DiscoverAgents(paths, "/missing/self", nil); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestInstalledSymlinksAliasesAndUnsupportedCLI(t *testing.T) {
	root := t.TempDir()
	target := fixtureCLI(t, root, "codex", "#!/usr/bin/env node\n")
	if err := os.Symlink(target, filepath.Join(root, "claude")); err != nil {
		t.Fatal(err)
	}
	fixtureCLI(t, root, "gemini", "#!/bin/sh\nexit 99\n")
	fixtureCLI(t, root, "pi", "not an executable, despite its chmod\n")
	found := DiscoverAgents(root+":"+root, "/missing/self", nil)
	if len(found) != 2 {
		t.Fatalf("%+v", found)
	}
	for _, a := range found {
		if a.ID == "gemini" && (a.Managed || a.Reason == "") {
			t.Fatal(a)
		}
	}
	if len(AgentCatalog) != 46 {
		t.Fatal("catalog drift")
	}
}

func TestPinnedPathAndBadPinFailClosed(t *testing.T) {
	root := t.TempDir()
	pinned := fixtureCLI(t, root, "custom-cli", "#!/bin/sh\nexit 9\n")
	found := DiscoverAgents("", "/missing/self", map[string]string{"codex": pinned})
	if len(found) != 1 || !found[0].Managed {
		t.Fatalf("%+v", found)
	}
	fixtureCLI(t, root, "codex", "#!/usr/bin/env node\n")
	found = DiscoverAgents(root, "/missing/self", map[string]string{"codex": "/missing/pinned"})
	if len(found) != 1 || found[0].Managed {
		t.Fatalf("bad pin must not silently launch another CLI: %+v", found)
	}
}

func TestMissingRuntimeDoesNotOfferManagedLaunch(t *testing.T) {
	root := t.TempDir()
	fixtureCLI(t, root, "codex", "#!/usr/bin/env node\n")
	os.Remove(filepath.Join(root, "node"))
	found := DiscoverAgents(root, "/missing/self", nil)
	if len(found) != 1 || found[0].Managed {
		t.Fatalf("missing interpreter: %+v", found)
	}
}

func TestHardLinkedAliasesAreOneInstalledCLI(t *testing.T) {
	root := t.TempDir()
	p := fixtureCLI(t, root, "codex", "#!/usr/bin/env node\n")
	if err := os.Link(p, filepath.Join(root, "claude")); err != nil {
		t.Fatal(err)
	}
	if got := DiscoverAgents(root, "/missing/self", nil); len(got) != 1 {
		t.Fatal(got)
	}
}

func TestGUIPathIncludesCodexDesktopFallback(t *testing.T) {
	home := t.TempDir()
	paths := discoveryPathForHome("", home, func(string) string { return "" })
	want := filepath.Join(home, "Applications/Codex.app/Contents/Resources/codex-cli/bin")
	if !strings.Contains(paths, want) {
		t.Fatal("desktop CLI fallback missing")
	}
}

func TestRenamedNativeSelfCopyIsNotAnAgent(t *testing.T) {
	root := t.TempDir()
	self := fixtureCLI(t, root, "original-helper", "\x7fELFsynthetic-native-helper")
	fixtureCLI(t, root, "codex", "\x7fELFsynthetic-native-helper")
	if got := DiscoverAgents(root, self, nil); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestDedupUsesManagedResolutionAfterShellShim(t *testing.T) {
	root := t.TempDir()
	shims := filepath.Join(root, "shims")
	real := filepath.Join(root, "real")
	fixtureCLI(t, shims, "codex", "#!/bin/sh\nexit 99\n")
	original := fixtureCLI(t, real, "codex", "#!/usr/bin/env node\n")
	if err := os.Symlink(original, filepath.Join(real, "claude")); err != nil {
		t.Fatal(err)
	}
	if got := DiscoverAgents(shims+":"+real, "/missing/self", nil); len(got) != 1 {
		t.Fatalf("duplicate after runtime-safe fallback: %+v", got)
	}
}

func TestAgentProxyPathAndSymlinkAreExcluded(t *testing.T) {
	root := t.TempDir()
	appDir := filepath.Join(root, "Library/Application Support/AgentProxy-Dev/bin")
	original := fixtureCLI(t, appDir, "codex", "#!/usr/bin/env node\n")
	links := filepath.Join(root, "links")
	os.Mkdir(links, 0700)
	os.Symlink(original, filepath.Join(links, "codex"))
	if got := DiscoverAgents(links+":"+appDir, "/missing/self", nil); len(got) != 0 {
		t.Fatal(got)
	}
	if got := DiscoverAgents("", "/missing/self", map[string]string{"codex": original}); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestGUIPathFindsVersionManagersWithoutRunningShell(t *testing.T) {
	home := t.TempDir()
	old := filepath.Join(home, ".nvm/versions/node/v9.0.0/bin")
	latest := filepath.Join(home, ".nvm/versions/node/v24.1.0/bin")
	fixtureCLI(t, old, "codex", "#!/usr/bin/env node\n")
	desired := fixtureCLI(t, latest, "codex", "#!/usr/bin/env node\n")
	fixtureCLI(t, home, ".zshrc", "exit 99\n")
	paths := discoveryPathForHome("/usr/bin:/bin:relative:/bin", home, func(string) string { return "" })
	p, err := ResolveCLI("codex", "", paths, "/missing/self")
	canonical, _ := filepath.EvalSymlinks(desired)
	if err != nil || p != canonical {
		t.Fatal(p, err)
	}
	seen := map[string]bool{}
	for _, entry := range filepath.SplitList(paths) {
		if !filepath.IsAbs(entry) || seen[entry] {
			t.Fatal(paths)
		}
		seen[entry] = true
	}
}
