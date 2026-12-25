package tui

import (
	"encoding/json"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// openPorts opens the Ports part of the first sandbox.
func (h *harness) openPorts() {
	h.t.Helper()
	h.waitReady()
	h.press("enter")
	h.waitText("[Info]")
	h.press("l", "l")
	h.waitText("[Ports]")
}

// published returns the bodies of the publish requests of claude-app.
func (h *harness) published() []api.Port {
	h.t.Helper()
	var out []api.Port
	for _, r := range h.srv.RequestsTo("POST", "/v1/sandboxes/claude-app/ports") {
		var p api.Port
		if err := json.Unmarshal(r.Body, &p); err != nil {
			h.t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

// TestPublishPort checks the publish of a port on loopback, and the remove
// of it after a question.
func TestPublishPort(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.start()
	h.openPorts()
	h.waitText("No published ports. Press p to publish one.")
	h.press("p")
	h.waitText("Publish a port of claude-app")
	h.goldenSub("form")
	h.typeText("80x")
	h.press("enter")
	h.waitFor("the problem", func(m *model) bool { f := detailOf(m).portForm; return f != nil && f.problem != "" })
	if n := len(h.published()); n != 0 {
		t.Fatalf("a bad port made %d requests", n)
	}
	h.press("backspace", "backspace", "backspace")
	h.typeText("8080:3000")
	h.press("enter")
	h.waitText("Published 127.0.0.1:8080 for the port 3000 of the sandbox.")
	h.waitText("> 127.0.0.1:8080")
	// With one number, the daemon selects the host port. It uses the same
	// number when that port is free.
	h.press("p")
	h.typeText("9090")
	h.press("enter")
	h.waitText("Published 127.0.0.1:9090 for the port 9090 of the sandbox.")
	// The new list comes after the message.
	h.waitFor("the port in the list", func(m *model) bool { return len(detailOf(m).ports) == 2 })
	h.goldenSub("list")
	for i, p := range h.published() {
		if p.HostIp != nil {
			t.Errorf("request %d has the host address %q, want none", i, *p.HostIp)
		}
	}

	h.press("down", "x")
	h.waitText("Remove the published port 127.0.0.1:9090?")
	h.press("n", "x", "y")
	h.waitText("Removed the published port 127.0.0.1:9090.")
	h.waitFor("the new list", func(m *model) bool { return len(detailOf(m).ports) == 1 })
	if n := len(h.srv.RequestsTo("DELETE", "/v1/sandboxes/claude-app/ports")); n != 1 {
		t.Errorf("%d DELETE requests, want 1", n)
	}
}

// TestPublishPortExposed checks that an address that is not loopback needs
// an answer.
func TestPublishPortExposed(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.start()
	h.openPorts()
	h.waitText("No published ports.")
	h.press("p")
	h.typeText("0.0.0.0:8080:3000")
	h.press("enter")
	h.waitText("Let other computers connect to 0.0.0.0:8080?")
	h.golden()
	h.press("n")
	h.waitText("No published ports.")
	if n := len(h.published()); n != 0 {
		t.Fatalf("%d publish requests after n", n)
	}
	h.press("p")
	h.typeText("0.0.0.0:8080:3000")
	h.press("enter")
	h.waitText("Let other computers connect to 0.0.0.0:8080?")
	h.press("y")
	h.waitText("Published 0.0.0.0:8080 for the port 3000 of the sandbox.")
	if p := h.published(); len(p) != 1 || p[0].HostIp == nil || *p[0].HostIp != "0.0.0.0" {
		t.Errorf("the requests = %+v", p)
	}
}

// TestPublishPortError checks the error of the daemon.
func TestPublishPortError(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.srv.FailPublish = &api.Error{Code: "conflict", Message: "the port 8080 is in use\x1b[2J"}
	h.start()
	h.openPorts()
	h.press("p")
	h.typeText("8080")
	h.press("enter")
	h.waitText("Cannot publish the port: the port 8080 is in use")
}
