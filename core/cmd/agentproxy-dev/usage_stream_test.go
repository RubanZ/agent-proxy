//go:build !windows

package main

import (
	"agentproxy.dev/core/internal/engine"
	"agentproxy.dev/core/internal/platform"
	"net/http"
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestExecUsageThroughRealIPCStream(t *testing.T) {
	base := ""
	if runtime.GOOS == "darwin" {
		base = "/private/tmp"
	}
	dir, err := os.MkdirTemp(base, "ap-usage-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	os.Chmod(dir, 0700)
	store, e := engine.OpenStore(dir)
	if e != nil {
		t.Fatal(e)
	}
	l, e := platform.ListenIPC(dir)
	if e != nil {
		t.Fatal(e)
	}
	srv := &http.Server{Handler: http.HandlerFunc((&Service{store: store}).handle)}
	go srv.Serve(l)
	defer srv.Close()
	defer platform.CleanupIPC(dir)
	stream := "{\"type\":\"thread.started\",\"thread_id\":\"fixture\"}\n{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":9879,\"cached_input_tokens\":6656,\"output_tokens\":5}}\n"
	for i := 0; i < 2; i++ {
		if e := importUsage(dir, "codex", strings.NewReader(stream)); e != nil {
			t.Fatal(e)
		}
	}
	rows := store.Usage()
	if len(rows) != 1 || rows[0].Counts != (engine.Counts{Input: 9879, Cached: 6656, Output: 5}) {
		t.Fatal("--usage-stream IPC lost or duplicated exec counters")
	}
}
