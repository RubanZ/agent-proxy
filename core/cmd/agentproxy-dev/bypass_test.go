package main

import (
	"agentproxy.dev/core/internal/engine"
	"encoding/json"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestBypassService(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := engine.OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{store: store}
	call := func(method, path, body string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		s.handle(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		if w.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	check := func(want engine.Bypass) {
		t.Helper()
		var state struct {
			Bypass engine.Bypass `json:"bypass"`
		}
		if err := json.Unmarshal([]byte(call("GET", "/status", "", 200)), &state); err != nil || !reflect.DeepEqual(state.Bypass, want) {
			t.Fatalf("status: %v %v", state, err)
		}
		var got engine.Bypass
		if err := json.Unmarshal([]byte(call("GET", "/bypass", "", 200)), &got); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("bypass: %v %v", got, err)
		}
	}
	check(engine.DefaultBypass())
	old, _ := json.Marshal(store.Config())
	call("POST", "/bypass", `{"localhost":false,"privateNetworks":true,"rules":[" 192.0.2.1 ","192.0.2.1"]}`, 200)
	want := engine.Bypass{PrivateNetworks: true, UnixSockets: engine.DefaultBypass().UnixSockets, Rules: []string{"192.0.2.1"}}
	check(want)
	for _, bad := range []string{`{}`, `{"localhost":true,"rules":[]}`, `{"localhost":true,"privateNetworks":true,"rules":null}`, `{"localhost":true,"privateNetworks":true,"rules":[],"unknown":true}`, `{"localhost":true,"privateNetworks":true,"rules":[]} {}`} {
		call("POST", "/bypass", bad, 400)
	}
	message := call("POST", "/bypass", `{"localhost":true,"privateNetworks":false,"rules":["::1","invalid-private-input"]}`, 400)
	if !strings.Contains(message, "строка 2") || strings.Contains(message, "private-input") {
		t.Fatalf("unexpected validation: %s", message)
	}
	call("POST", "/config", string(old), 200)
	check(want)
	call("POST", "/bypass", `{"localhost":false,"privateNetworks":false,"rules":[]}`, 200)
	check(engine.Bypass{UnixSockets: engine.DefaultBypass().UnixSockets, Rules: []string{}})
	for _, bad := range []string{"null", "1", `"true"`} {
		call("POST", "/bypass", `{"localhost":false,"privateNetworks":false,"rules":[],"unixSockets":`+bad+"}", 400)
	}
	call("POST", "/bypass", `{"localhost":false,"privateNetworks":false,"rules":["*.ExAmple.Org"],"unixSockets":false}`, 200)
	check(engine.Bypass{Rules: []string{"*.example.org"}})
	call("POST", "/bypass", `{"localhost":true,"privateNetworks":false,"rules":[]}`, 200)
	check(engine.Bypass{Localhost: true, Rules: []string{}})
	call("POST", "/bypass", `{"localhost":false,"privateNetworks":false,"rules":[],"unixSockets":true}`, 200)
	check(engine.Bypass{UnixSockets: true, Rules: []string{}})
}

func TestBypassEnvironment(t *testing.T) {
	if got := noProxy(Lease{Port: 4567}); got != "127.0.0.1:4567" {
		t.Fatal(got)
	}
	if got := noProxy(Lease{Port: 4567, Localhost: true}); got != "localhost,127.0.0.1,::1" {
		t.Fatal(got)
	}
}
