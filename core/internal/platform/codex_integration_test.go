package platform

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestCodexCurlFixtureContract(t *testing.T) {
	path := buildCodexExecutable(t, "codex-curl")
	child := buildCodexDouble(t)
	setCodexFixture(t, child, "echo-args")
	audit := filepath.Join(t.TempDir(), "foreground-counts")
	run := func(args []string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		command := exec.CommandContext(ctx, path, args...)
		command.Env = []string{"SYNTHETIC_CODEX_CURL=" + child, "SYNTHETIC_CODEX_AUDIT=" + audit}
		return command.CombinedOutput()
	}
	forwarded := []string{"--silent", "--max-time", "4", "http://127.0.0.1:1/"}
	for _, args := range [][]string{forwarded, append([]string{"--no-daemon", "--no-daemon"}, forwarded...)} {
		if out, err := run(args); err == nil {
			t.Errorf("fixture accepted missing/duplicate foreground flag: %q, output %s", args, out)
		}
	}
	if _, err := os.Stat(audit); !os.IsNotExist(err) {
		t.Error("invalid foreground args were recorded as a curl launch")
	}
	args := append([]string{"--no-daemon"}, forwarded...)
	out, err := run(args)
	if err != nil {
		t.Fatalf("valid foreground launch: %s, %v", out, err)
	}
	var got []string
	if err := json.Unmarshal(out, &got); err != nil || !reflect.DeepEqual(got, forwarded) {
		t.Errorf("curl received %q, want only %q (decode: %v)", got, forwarded, err)
	}
	setCodexFixture(t, child, "exit-seven")
	if _, err := run(args); err == nil {
		t.Error("fixture swallowed child failure")
	} else if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 7 {
		t.Errorf("fixture changed child exit status: %v", err)
	}
	if data, err := os.ReadFile(audit); err != nil || string(data) != "1\n1\n" {
		t.Errorf("foreground input audit: %q, %v", data, err)
	}
	// The protected compatibility probe strips fixture env, so help must be
	// served without invoking curl or needing an audit file.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, path, "--help")
	command.Env = []string{}
	if out, err := command.CombinedOutput(); err != nil || !strings.Contains(string(out), "  --no-daemon  ") {
		t.Errorf("self-contained synthetic help: %q, %v", out, err)
	}
}
