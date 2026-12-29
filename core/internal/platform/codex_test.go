package platform

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func TestCodexLaunchArgs(t *testing.T) {
	cases := []struct {
		name, agent, mode string
		supported         bool
		in, want          []string
	}{
		{"new", "codex", "guarded", true, nil, []string{"--no-daemon"}},
		{"resume", "codex", "guarded", true, []string{"resume", "--last"}, []string{"--no-daemon", "resume", "--last"}},
		{"fork", "codex", "guarded", true, []string{"-C", "/work space", "fork", "session-id"}, []string{"--no-daemon", "-C", "/work space", "fork", "session-id"}},
		{"value resembles command", "codex", "guarded", true, []string{"-m", "exec", "resume"}, []string{"--no-daemon", "-m", "exec", "resume"}},
		{"value resembles foreground flag", "codex", "guarded", true, []string{"--model", "--no-daemon", "resume"}, []string{"--no-daemon", "--model", "--no-daemon", "resume"}},
		{"value resembles remote flag", "codex", "guarded", true, []string{"--profile", "--remote", "fork"}, []string{"--no-daemon", "--profile", "--remote", "fork"}},
		{"inline config", "codex", "guarded", true, []string{"--config=model=\"exec\"", "resume", "--last"}, []string{"--no-daemon", "--config=model=\"exec\"", "resume", "--last"}},
		{"multiple short images", "codex", "guarded", true, []string{"-i", "a.png", "exec", "--", "hi"}, []string{"--no-daemon", "-i", "a.png", "exec", "--", "hi"}},
		{"multiple long images", "codex", "guarded", true, []string{"--image", "a.png", "review", "--", "agents"}, []string{"--no-daemon", "--image", "a.png", "review", "--", "agents"}},
		{"repeated multiple images", "codex", "guarded", true, []string{"-i", "a.png", "exec", "--image", "b.png", "help", "--", "hi"}, []string{"--no-daemon", "-i", "a.png", "exec", "--image", "b.png", "help", "--", "hi"}},
		{"images end at option before exec", "codex", "guarded", true, []string{"-i", "a.png", "--model=synthetic", "exec", "--", "hi"}, []string{"-i", "a.png", "--model=synthetic", "exec", "--", "hi"}},
		{"images end at explicit flag", "codex", "guarded", true, []string{"--image", "a.png", "exec", "--no-daemon", "agents"}, []string{"--image", "a.png", "exec", "--no-daemon", "agents"}},
		{"resume images", "codex", "guarded", true, []string{"resume", "-i", "a.png", "exec", "--", "hi"}, []string{"--no-daemon", "resume", "-i", "a.png", "exec", "--", "hi"}},
		{"explicit before", "codex", "guarded", true, []string{"--no-daemon", "resume"}, []string{"--no-daemon", "resume"}},
		{"explicit after", "codex", "guarded", true, []string{"fork", "--no-daemon", "--last"}, []string{"fork", "--no-daemon", "--last"}},
		{"literal flag prompt", "codex", "guarded", true, []string{"--", "--no-daemon"}, []string{"--no-daemon", "--", "--no-daemon"}},
		{"literal command prompt", "codex", "guarded", true, []string{"--", "exec", "--remote=ws://synthetic"}, []string{"--no-daemon", "--", "exec", "--remote=ws://synthetic"}},
		{"resume literal prompt", "codex", "guarded", true, []string{"resume", "session-id", "--", "--help"}, []string{"--no-daemon", "resume", "session-id", "--", "--help"}},
		{"explicit after prompt", "codex", "guarded", true, []string{"prompt", "--no-daemon"}, []string{"prompt", "--no-daemon"}},
		{"prompt", "codex", "guarded", true, []string{"a prompt with spaces"}, []string{"--no-daemon", "a prompt with spaces"}},
		{"exec", "codex", "guarded", true, []string{"exec", "--json", "text"}, []string{"exec", "--json", "text"}},
		{"app server", "codex", "guarded", true, []string{"app-server"}, []string{"app-server"}},
		{"remote", "codex", "guarded", true, []string{"--remote=unix://test", "resume"}, []string{"--remote=unix://test", "resume"}},
		{"remote after fork", "codex", "guarded", true, []string{"fork", "--remote", "ws://127.0.0.1:1"}, []string{"fork", "--remote", "ws://127.0.0.1:1"}},
		{"remote token", "codex", "guarded", true, []string{"--remote-auth-token-env", "SYNTHETIC_TOKEN", "resume"}, []string{"--remote-auth-token-env", "SYNTHETIC_TOKEN", "resume"}},
		{"noninteractive after model", "codex", "guarded", true, []string{"--model=synthetic", "exec", "resume"}, []string{"--model=synthetic", "exec", "resume"}},
		{"agents", "codex", "guarded", true, []string{"agents"}, []string{"--no-daemon", "agents"}},
		{"agents cwd", "codex", "guarded", true, []string{"-C", "/work space", "agents"}, []string{"--no-daemon", "-C", "/work space", "agents"}},
		{"agents explicit before", "codex", "guarded", true, []string{"--no-daemon", "agents"}, []string{"--no-daemon", "agents"}},
		{"agents explicit after", "codex", "guarded", true, []string{"agents", "--no-daemon"}, []string{"agents", "--no-daemon"}},
		{"invalid duplicate flags preserved", "codex", "guarded", true, []string{"--no-daemon", "--no-daemon", "agents"}, []string{"--no-daemon", "--no-daemon", "agents"}},
		{"help", "codex", "guarded", true, []string{"resume", "--help"}, []string{"resume", "--help"}},
		{"version", "codex", "guarded", true, []string{"--version"}, []string{"--version"}},
		{"unsupported", "codex", "guarded", false, []string{"resume"}, []string{"resume"}},
		{"API mode", "codex", "api", true, []string{"resume"}, []string{"--no-daemon", "resume"}},
		{"API requires foreground even without probe support", "codex", "api", false, []string{"fork", "--last"}, []string{"--no-daemon", "fork", "--last"}},
		{"Claude", "claude", "guarded", true, []string{"resume"}, []string{"resume"}},
		{"agy", "agy", "guarded", true, []string{"fork"}, []string{"fork"}},
	}
	for _, tc := range cases {
		modes := []string{tc.mode}
		if tc.agent == "codex" && tc.mode == "guarded" && tc.supported {
			modes = append(modes, "api")
		}
		for _, mode := range modes {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				before := append([]string(nil), tc.in...)
				got := CodexLaunchArgs(tc.agent, mode, tc.in, tc.supported)
				if !reflect.DeepEqual(got, tc.want) {
					t.Fatalf("got %q want %q", got, tc.want)
				}
				if again := CodexLaunchArgs(tc.agent, mode, got, tc.supported); !reflect.DeepEqual(again, got) {
					t.Fatalf("added duplicate on second preparation: %q", again)
				}
				if len(got) > 0 {
					got[0] = "mutate owned result"
				}
				if !reflect.DeepEqual(before, tc.in) {
					t.Fatal("mutated or aliased caller arguments")
				}
			})
		}
	}
}
func TestCodexCompatibilityProbe(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS guarded compatibility probe")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "codex")
	// The help probe must get a temporary HOME and no inherited credentials.
	script := "#!/bin/sh\nif [ -n \"$OPENAI_API_KEY\" ] || [ \"$HOME\" != \"$CODEX_HOME\" ]; then exit 1; fi\nprintf '  --no-daemon  Run without shared server\\n'\n"
	if e := os.WriteFile(path, []byte(script), 0700); e != nil {
		t.Fatal(e)
	}
	t.Setenv("OPENAI_API_KEY", "synthetic-test-secret")
	got := PrepareAgentArgs("codex", "guarded", path, []string{"resume"})
	if !reflect.DeepEqual(got, []string{"--no-daemon", "resume"}) {
		t.Fatal(got)
	}
	os.WriteFile(path, []byte("#!/bin/sh\necho unsupported\n"), 0700)
	if got = PrepareAgentArgs("codex", "guarded", path, []string{"fork"}); !reflect.DeepEqual(got, []string{"fork"}) {
		t.Fatal(got)
	}
}
