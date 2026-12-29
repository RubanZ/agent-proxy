package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

func TestReleaseHelpKeepsTechnicalNames(t *testing.T) {
	previousName, previousStdout := displayName, os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer func() { displayName, os.Stdout = previousName, previousStdout }()
	displayName, os.Stdout = "AgentProxy", w
	err = mainCommand([]string{"help"})
	w.Close()
	output, readErr := io.ReadAll(r)
	if err != nil || readErr != nil {
		t.Fatal(err, readErr)
	}
	text := string(output)
	if !strings.HasPrefix(text, "AgentProxy —") || strings.Contains(text, "AgentProxy Dev") {
		t.Fatal("Release help uses the development display name")
	}
	for _, id := range []string{"codex", "claude", "agy"} {
		if !strings.Contains(text, "agentproxy "+id+"\n") {
			t.Errorf("missing release example for %s", id)
		}
	}
	if !strings.Contains(text, "AGENTPROXY_DEV_HOME") {
		t.Fatal("technical environment name changed")
	}
}
