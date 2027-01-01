package main

import (
	"agentproxy.dev/core/internal/engine"
	"testing"
	"time"
)

// Windows redraw on a change of the status, so the same sessions must keep their order.
func TestSessionsKeepTheirOrder(t *testing.T) {
	dir, service, _ := mk(t, nil)
	defer func() { service.mu.Lock(); clear(service.leases); service.mu.Unlock() }()
	service.mu.Lock()
	for _, id := range []string{"e", "b", "d", "a", "c"} {
		started := "2027-01-01T10:00:00Z"
		if id == "d" {
			started = "2027-01-01T09:00:00Z"
		}
		service.leases[id] = &Lease{ID: id, Started: started, broker: &engine.Broker{}, heartbeat: time.Now()}
	}
	service.mu.Unlock()
	for range 5 {
		var status struct{ Sessions []Lease }
		if e := request(dir, "GET", "/status", nil, &status); e != nil {
			t.Fatal(e)
		}
		got := ""
		for _, l := range status.Sessions {
			got += l.ID
		}
		if got != "dabce" {
			t.Fatalf("sessions %q", got)
		}
	}
}
