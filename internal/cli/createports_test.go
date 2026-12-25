package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestRunPublish(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("app")
	h.mustRun(0, "run", "shell", ws, "-d", "-p", "3000", "--publish", "localhost:8080:80", "-p", "0.0.0.0:9000-9001:90-91")
	reqs := h.srv.RequestsTo("POST", "/v1/sandboxes")
	if len(reqs) != 1 {
		t.Fatalf("%d create requests", len(reqs))
	}
	var req api.SandboxCreate
	if err := json.Unmarshal(reqs[0].Body, &req); err != nil {
		t.Fatal(err)
	}
	if req.Ports == nil || len(*req.Ports) != 4 || (*req.Ports)[0].HostPort != 0 || (*req.Ports)[0].GuestPort != 3000 ||
		str((*req.Ports)[1].HostIp) != "127.0.0.1" || (*req.Ports)[3].HostPort != 9001 || (*req.Ports)[3].GuestPort != 91 {
		t.Fatalf("the ports of the request: %s", reqs[0].Body)
	}
	for _, want := range []string{
		"Published 127.0.0.1:3000 -> 3000/tcp\n",
		"Published 127.0.0.1:8080 -> 80/tcp\n",
		"Published 0.0.0.0:9001 -> 91/tcp\n",
		"Warning: 0.0.0.0:9001 listens on all addresses of this host.",
	} {
		if !strings.Contains(h.errs(), want) {
			t.Errorf("stderr = %q, want %q", h.errs(), want)
		}
	}

	// The sandbox exists: run publishes the ports, with no warning that the
	// flag has no effect.
	h.mustRun(0, "run", "shell", ws, "-d", "-p", "3000", "-p", "3001")
	if strings.Contains(h.errs(), "no effect") || !strings.Contains(h.errs(), "Published 127.0.0.1:3001 -> 3001/tcp\n") {
		t.Errorf("stderr = %q", h.errs())
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 1 {
		t.Errorf("%d create requests", n)
	}

	// The create refuses a port of another sandbox.
	h.mustRun(125, "run", "shell", h.workspace("other"), "-d", "-p", "8080:80")
	if !strings.Contains(h.errs(), "Error: the host address 127.0.0.1:8080 is published by sandbox shell-app") {
		t.Errorf("stderr = %q", h.errs())
	}
	// A run of a sandbox that exists stops before it attaches.
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell"})
	h.mustRun(125, "run", "shell", "--name", "box", "-p", "8080:80")
	if !strings.Contains(h.errs(), "Error: the host address 127.0.0.1:8080 is published by sandbox shell-app") {
		t.Errorf("stderr = %q", h.errs())
	}

	// A spec that is not correct stops before the first API call.
	n := len(h.srv.Requests)
	h.mustRun(125, "run", "shell", ws, "-p", "x")
	h.mustRun(125, "create", "shell", ws, "-p", "1-20", "-p", "21-40")
	if !strings.Contains(h.errs(), "--publish gives 40 ports, more than 32") {
		t.Errorf("stderr = %q", h.errs())
	}
	if m := len(h.srv.Requests); m != n {
		t.Errorf("a bad spec sent %d requests", m-n)
	}
}

func TestCreatePublish(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "create", "shell", h.workspace("app"), "-p", "3000")
	if !strings.Contains(h.errs(), "Published 127.0.0.1:3000 -> 3000/tcp\n") || !strings.Contains(h.out(), "is ready") {
		t.Errorf("stdout = %q, stderr = %q", h.out(), h.errs())
	}
	h.mustRun(0, "create", "shell", h.workspace("two"), "-p", "3000", "--format", "json")
	var sb api.Sandbox
	if err := json.Unmarshal([]byte(h.out()), &sb); err != nil || sb.Ports == nil || len(*sb.Ports) != 1 || (*sb.Ports)[0].HostPort == 3000 {
		t.Fatalf("json: %v %q", err, h.out())
	}
}

// TestCreatePublishOldDaemon checks the error for a daemon that does not
// know the field ports of a create request.
func TestCreatePublishOldDaemon(t *testing.T) {
	h := newHarness(t)
	h.srv.Lock()
	h.srv.UnknownFields = []string{"ports"}
	h.srv.Unlock()
	for _, c := range []string{"create", "run"} {
		h.mustRun(125, c, "shell", h.workspace("app"), "-p", "3000")
		if !strings.Contains(h.errs(), "Error: the daemon is an earlier version of Sandpit and does not support --publish") ||
			!strings.Contains(h.errs(), "run sandpit daemon stop, then sandpit daemon start") {
			t.Errorf("%s: stderr = %q", c, h.errs())
		}
	}
	h.mustRun(0, "create", "shell", h.workspace("app"))
}
