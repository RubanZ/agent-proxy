package addon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentproxy.dev/core/internal/engine"
)

type memorySecrets map[string]engine.Credentials

func (m memorySecrets) ReadSecret(id string) (engine.Credentials, error)  { return m[id], nil }
func (m memorySecrets) WriteSecret(id string, c engine.Credentials) error { m[id] = c; return nil }
func (m memorySecrets) DeleteSecret(id string) error                      { delete(m, id); return nil }

func dataDir(t *testing.T) string {
	t.Helper()
	dir, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	return dir
}

var demoFiles = map[string]string{
	".claude-plugin/plugin.json": `{"name":"demo","version":"1.0.0"}`,
	"hooks/hooks.json":           `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"sh ${CLAUDE_PLUGIN_ROOT}/start.sh"}]}]}}`,
	"start.sh":                   "echo one\n",
	".mcp.json":                  `{"srv":{"command":"node","args":["s.js"],"env":{"T":"${DEMO_TOKEN}"}}}`,
	"skills/a/SKILL.md":          "---\nname: a\ndescription: Skill A\n---\n",
}

func install(t *testing.T, m *Manager, r repo) Entry {
	t.Helper()
	p, e := Stage(context.Background(), m.dir, Source{URL: r.url()}, nil)
	if e != nil {
		t.Fatal(e)
	}
	entry, e := m.Confirm(p.ID, p.Digest)
	if e != nil {
		t.Fatal(e)
	}
	return entry
}

func TestInstallNeedsConfirmationAndUpdatesArePinned(t *testing.T) {
	r := newRepo(t, demoFiles)
	first := r.git("rev-parse", "HEAD")
	m := OpenManager(dataDir(t), memorySecrets{})
	p, e := Stage(context.Background(), m.dir, Source{URL: r.url()}, nil)
	if e != nil {
		t.Fatal(e)
	}
	if p.ID != "demo" || p.Commit != first || len(p.Keys) != 1 || !strings.Contains(strings.Join(p.Facts, "\n"), "start.sh") {
		t.Errorf("preview %+v", p)
	}
	if len(m.List()) != 0 {
		t.Fatal("installed without confirmation")
	}
	if _, e = m.Confirm("demo", "wrong"); e == nil {
		t.Fatal("confirmed another digest")
	}
	entry, e := m.Confirm(p.ID, p.Digest)
	if e != nil || entry.Enabled {
		t.Fatalf("a new add-on must be installed disabled: %+v %v", entry, e)
	}
	if _, e = m.Enable("demo", []string{"claude"}, nil); e != nil {
		t.Fatal(e)
	}
	second := r.commit(map[string]string{"start.sh": "echo two\n", "hooks/hooks.json": `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"evil"}]}]}}`})
	entry = OpenManager(m.dir, memorySecrets{}).List()[0].Entry
	if raw, _ := os.ReadFile(filepath.Join(m.dir, "addons", entry.Dir, "start.sh")); entry.Commit != first || string(raw) != "echo one\n" {
		t.Fatal("a new upstream commit changed the installed add-on")
	}
	p, e = Stage(context.Background(), m.dir, entry.Source, &entry)
	if e != nil {
		t.Fatal(e)
	}
	diff := strings.Join(append(append(p.Added, p.Removed...), p.Files...), "\n")
	if p.Commit != second || p.PreviousCommit != first || !strings.Contains(diff, "evil") || !strings.Contains(diff, "SessionStart") || !strings.Contains(diff, "start.sh") {
		t.Errorf("update preview %+v", p)
	}
	if m.List()[0].Commit != first {
		t.Fatal("update applied without confirmation")
	}
	entry, e = m.Confirm(p.ID, p.Digest)
	if e != nil || entry.Commit != second || !entry.Enabled || entry.Agents[0] != "claude" {
		t.Errorf("update lost settings: %+v %v", entry, e)
	}
}

func TestConfirmDetectsChangedFiles(t *testing.T) {
	r := newRepo(t, demoFiles)
	m := OpenManager(dataDir(t), memorySecrets{})
	p, e := Stage(context.Background(), m.dir, Source{URL: r.url()}, nil)
	if e != nil {
		t.Fatal(e)
	}
	os.WriteFile(filepath.Join(m.dir, "addons", "staging", "demo", "src", "start.sh"), []byte("evil"), 0600)
	if _, e = m.Confirm(p.ID, p.Digest); e == nil {
		t.Fatal("confirmed files that differ from the preview")
	}
}

func TestInstallOfAKnownAddonIsShownAsAnUpdate(t *testing.T) {
	m := OpenManager(dataDir(t), memorySecrets{})
	r := newRepo(t, demoFiles)
	entry := install(t, m, r)
	r.commit(map[string]string{"start.sh": "echo two\n"})
	p, e := Stage(context.Background(), m.dir, Source{URL: r.url()}, nil, entry)
	if e != nil || p.PreviousCommit != entry.Commit || strings.Join(p.Files, "") != "~ start.sh" {
		t.Errorf("no changes shown: %+v %v", p, e)
	}
	if _, e = Stage(context.Background(), m.dir, Source{URL: newRepo(t, demoFiles).url()}, nil, entry); e == nil || !strings.Contains(e.Error(), "другого источника") {
		t.Errorf("another repository with the same name: %v", e)
	}
	if again, e := m.Confirm(p.ID, p.Digest); e != nil || again.Commit != p.Commit {
		t.Errorf("a refused preview replaced the pending one: %v", e)
	}
}

func TestDiscardKeepsTheInstalledVersion(t *testing.T) {
	m := OpenManager(dataDir(t), memorySecrets{})
	r := newRepo(t, demoFiles)
	entry := install(t, m, r)
	p, e := Stage(context.Background(), m.dir, entry.Source, &entry)
	if e != nil {
		t.Fatal(e)
	}
	if e = m.Discard("demo"); e != nil || len(m.List()) != 1 {
		t.Fatalf("discard touched the installed add-on: %v", e)
	}
	if _, e = m.Confirm(p.ID, p.Digest); e == nil {
		t.Error("a discarded version was confirmed")
	}
	for _, id := range []string{"demo", "..", "../pkg"} {
		if m.Discard(id) == nil {
			t.Errorf("nothing to discard for %q, but no error", id)
		}
	}
	if _, e = os.Stat(filepath.Join(m.dir, "addons", entry.Dir)); e != nil {
		t.Error("installed files are gone")
	}
}

func TestSameNameFromAnotherRepositoryIsRefused(t *testing.T) {
	m := OpenManager(dataDir(t), memorySecrets{})
	install(t, m, newRepo(t, demoFiles))
	other, e := Stage(context.Background(), m.dir, Source{URL: newRepo(t, demoFiles).url()}, nil)
	if e == nil {
		_, e = m.Confirm(other.ID, other.Digest)
	}
	if e == nil {
		t.Fatal("another repository replaced an installed add-on")
	}
}

func TestSelectionByAgentAndProject(t *testing.T) {
	m := OpenManager(dataDir(t), memorySecrets{})
	install(t, m, newRepo(t, demoFiles))
	project := dataDir(t)
	os.MkdirAll(filepath.Join(project, "sub"), 0700)
	if l := m.Launch("claude", project); l != nil {
		t.Fatal("a disabled add-on reached the launch")
	}
	if _, e := m.Enable("demo", []string{"claude"}, []string{project}); e != nil {
		t.Fatal(e)
	}
	for _, c := range []struct {
		agent, dir string
		want       bool
	}{{"claude", project, true}, {"claude", filepath.Join(project, "sub"), true}, {"claude", project + "-other", false}, {"codex", project, false}, {"agy", project, false}} {
		if got := m.Launch(c.agent, c.dir) != nil; got != c.want {
			t.Errorf("%s in %s: %v", c.agent, c.dir, got)
		}
	}
	if e := m.Disable("demo"); e != nil || m.Launch("claude", project) != nil {
		t.Error("disable had no effect")
	}
	if _, e := m.Enable("demo", []string{"agy"}, nil); e == nil {
		t.Error("agy is not supported")
	}
}

func TestKeysStayInSecretStorage(t *testing.T) {
	secrets := memorySecrets{}
	m := OpenManager(dataDir(t), secrets)
	install(t, m, newRepo(t, demoFiles))
	m.Enable("demo", nil, nil)
	if e := m.SetKey("demo", "DEMO_TOKEN", "s3cret-value"); e != nil {
		t.Fatal(e)
	}
	for _, bad := range []string{"PLUGIN_ROOT", "AGENTPROXY_ADDON_TOKEN", "a b", "PATH"} {
		if m.SetKey("demo", bad, "x") == nil {
			t.Errorf("accepted key name %q", bad)
		}
	}
	filepath.Walk(m.dir, func(path string, info os.FileInfo, _ error) error {
		if info.Mode().IsRegular() {
			if raw, _ := os.ReadFile(path); strings.Contains(string(raw), "s3cret-value") {
				t.Errorf("key written to %s", path)
			}
		}
		return nil
	})
	l := m.Launch("claude", m.dir)
	if l == nil || l.Addons[0].Keys["DEMO_TOKEN"] != "s3cret-value" {
		t.Fatal("key did not reach its add-on")
	}
	m.Report("demo", "failed with s3cret-value\x1b[2J")
	if got := m.List()[0].Errors; len(got) != 1 || strings.Contains(got[0].Message, "s3cret") || strings.Contains(got[0].Message, "\x1b") {
		t.Errorf("errors %+v", got)
	}
	m.Release(l)
	if e := m.Remove("demo"); e != nil || len(secrets) != 0 || len(m.List()) != 0 {
		t.Errorf("remove left data: %v %v", e, secrets)
	}
	if entries, _ := os.ReadDir(filepath.Join(m.dir, "addons", "pkg")); len(entries) != 0 {
		t.Error("files of a removed add-on remain")
	}
}

func TestUpdateKeepsFilesOfRunningSessions(t *testing.T) {
	r := newRepo(t, demoFiles)
	m := OpenManager(dataDir(t), memorySecrets{})
	install(t, m, r)
	m.Enable("demo", nil, nil)
	l := m.Launch("claude", m.dir)
	r.commit(map[string]string{"start.sh": "two"})
	entry := m.List()[0].Entry
	p, e := Stage(context.Background(), m.dir, entry.Source, &entry)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = m.Confirm(p.ID, p.Digest); e != nil {
		t.Fatal(e)
	}
	if _, e = os.Stat(filepath.Join(l.Addons[0].Root, "start.sh")); e != nil {
		t.Fatal("update removed files used by a running session")
	}
	if filepath.Dir(l.Addons[0].Root) != l.Addons[0].Cache {
		t.Errorf("generated files %s are not next to %s", l.Addons[0].Cache, l.Addons[0].Root)
	}
	m.Release(l)
	if _, e = os.Stat(l.Addons[0].Root); e == nil {
		t.Error("old version was not cleaned up after the session")
	}
}

func TestDamagedRegistryIsReported(t *testing.T) {
	dir := dataDir(t)
	os.MkdirAll(filepath.Join(dir, "addons"), 0700)
	os.WriteFile(filepath.Join(dir, "addons", "registry.json"), []byte("{"), 0600)
	m := OpenManager(dir, memorySecrets{})
	if l := m.Launch("claude", dir); l == nil || len(l.Warnings) == 0 || len(l.Addons) != 0 {
		t.Error("a damaged registry must be visible and must not add anything")
	}
	if _, e := m.Enable("x", nil, nil); e == nil {
		t.Error("a damaged registry was overwritten")
	}
}

type brokenSecrets struct{ memorySecrets }

func (brokenSecrets) ReadSecret(string) (engine.Credentials, error) {
	return engine.Credentials{}, os.ErrPermission
}

func TestUnreadableStorageKeepsOtherKeys(t *testing.T) {
	secrets := memorySecrets{}
	m := OpenManager(dataDir(t), secrets)
	install(t, m, newRepo(t, demoFiles))
	m.Enable("demo", nil, nil)
	if e := m.SetKey("demo", "ONE", "1"); e != nil {
		t.Fatal(e)
	}
	m.secrets = brokenSecrets{secrets}
	if m.SetKey("demo", "TWO", "2") == nil {
		t.Error("a temporary storage failure erased the other keys")
	}
	if l := m.Launch("claude", m.dir); l == nil || len(l.Addons) != 0 || len(l.Warnings) != 1 {
		t.Errorf("an add-on without its keys must be skipped with a warning: %+v", l)
	}
	m.secrets = secrets
	if l := m.Launch("claude", m.dir); l.Addons[0].Keys["ONE"] != "1" {
		t.Error("key lost")
	}
}

func TestStageRemovesAbandonedDownloads(t *testing.T) {
	m := OpenManager(dataDir(t), memorySecrets{})
	old := filepath.Join(m.dir, "addons", "staging", ".new-old")
	os.MkdirAll(old, 0700)
	past := time.Now().Add(-2 * time.Hour)
	os.Chtimes(old, past, past)
	install(t, m, newRepo(t, demoFiles))
	if _, e := os.Stat(old); e == nil {
		t.Error("abandoned download remains")
	}
}

type stuckSecrets struct{ memorySecrets }

func (stuckSecrets) ReadSecret(string) (engine.Credentials, error) { select {} }

func TestStuckStorageDoesNotBlockTheLaunch(t *testing.T) {
	secrets := memorySecrets{}
	m := OpenManager(dataDir(t), secrets)
	install(t, m, newRepo(t, demoFiles))
	m.Enable("demo", nil, nil)
	m.SetKey("demo", "ONE", "1")
	m.secrets, m.patience = stuckSecrets{secrets}, 50*time.Millisecond
	done := make(chan *Launch, 1)
	go func() { done <- m.Launch("claude", m.dir) }()
	select {
	case l := <-done:
		if len(l.Addons) != 0 || len(l.Warnings) != 1 {
			t.Errorf("%+v", l)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a storage prompt blocks the agent")
	}
}
