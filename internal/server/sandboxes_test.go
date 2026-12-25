package server

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/waittest"
	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestSandboxLifecycle(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()

	var op api.Operation
	resp := h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", map[string]any{
		"agent": "claude", "name": "claude-app", "workspace": "/home/me/src/app/", "start": false,
		"resources": map[string]any{"cpus": 2, "memory_bytes": 1 << 30},
		"mounts":    []map[string]any{{"source": "/data", "destination": "/data", "read_only": true}},
		"env":       map[string]string{"A": "1"},
	}, &op)
	if op.Kind != "sandbox.create" || op.State != "running" || op.Sandbox == nil || op.Sandbox.Name != "claude-app" {
		t.Errorf("operation %+v", op)
	}
	if resp.Header.Get("Location") != "/v1/operations/"+op.Id {
		t.Errorf("Location %q", resp.Header.Get("Location"))
	}
	req := mgr.lastReq
	if req.Workspace != "/home/me/src/app" || req.Start || req.Resources.CPUs != 2 || req.Resources.MemoryBytes != 1<<30 ||
		len(req.Mounts) != 1 || !req.Mounts[0].ReadOnly || req.Env["A"] != "1" {
		t.Errorf("create request %+v", req)
	}
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", map[string]any{"agent": "shell"}, &op)
	if !mgr.lastReq.Start {
		t.Error("start is not true by default")
	}

	var got api.Operation
	h.expect(http.StatusOK, "GET", "/v1/operations/"+op.Id, nil, &got)
	if got.Id != op.Id || got.FinishedAt != nil {
		t.Errorf("operation %+v", got)
	}
	h.expectError(http.StatusNotFound, "not_found", "GET", "/v1/operations/nope", nil)

	var list []api.Sandbox
	h.expect(http.StatusOK, "GET", "/v1/sandboxes", nil, &list)
	if len(list) != 2 {
		t.Fatalf("list %+v", list)
	}
	h.expect(http.StatusOK, "GET", "/v1/sandboxes?agent=shell", nil, &list)
	if len(list) != 1 || list[0].Agent != "shell" {
		t.Errorf("filtered list %+v", list)
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/sandboxes?workspace=rel/path", nil)

	var sb api.Sandbox
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/claude-app", nil, &sb)
	if sb.Name != "claude-app" || sb.Mounts == nil || sb.StartedAt != nil {
		t.Errorf("sandbox %+v", sb)
	}
	e := h.expectError(http.StatusNotFound, "not_found", "GET", "/v1/sandboxes/nope", nil)
	if e.Hint == nil {
		t.Error("the hint of the sandbox.Error is lost")
	}

	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes/claude-app/start", nil, &op)
	if op.Kind != "sandbox.start" {
		t.Errorf("start %+v", op)
	}
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes/claude-app/stop?timeout=3", nil, &op)
	if op.Kind != "sandbox.stop" || mgr.stopT != 3*time.Second {
		t.Errorf("stop %+v, timeout %v", op, mgr.stopT)
	}
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes/claude-app/stop", nil, &op)
	if mgr.stopT != 10*time.Second {
		t.Errorf("default stop timeout %v", mgr.stopT)
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/sandboxes/claude-app/stop?timeout=-1", nil)
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/sandboxes/claude-app/stop?timeout=soon", nil)
	h.expect(http.StatusAccepted, "DELETE", "/v1/sandboxes/claude-app?force=true", nil, &op)
	if op.Kind != "sandbox.remove" || !mgr.force {
		t.Errorf("remove %+v", op)
	}
	h.expectError(http.StatusNotFound, "not_found", "DELETE", "/v1/sandboxes/nope", nil)
}

func TestCreateValidation(t *testing.T) {
	h := newHarness(t)
	h.withFakeManager()
	for _, c := range []struct {
		body   map[string]any
		status int
		code   string
	}{
		{map[string]any{}, 400, "invalid_argument"},
		{map[string]any{"agent": " "}, 400, "invalid_argument"},
		{map[string]any{"agent": "claude", "mode": "magic"}, 400, "invalid_argument"},
		{map[string]any{"agent": "claude", "workspace": "relative"}, 400, "invalid_argument"},
		{map[string]any{"agent": "claude", "resources": map[string]any{"cpus": -1}}, 400, "invalid_argument"},
		{map[string]any{"agent": "claude", "mounts": []map[string]any{{"source": "rel", "destination": "/x"}}}, 400, "invalid_argument"},
		{map[string]any{"agent": "claude", "mounts": []map[string]any{{"source": "/x", "destination": "rel"}}}, 400, "invalid_argument"},
		{map[string]any{"agent": "claude", "env": map[string]string{"A=B": "1"}}, 400, "invalid_argument"},
		{map[string]any{"agent": "claude", "colour": "blue"}, 400, "invalid_argument"},
		{map[string]any{"agent": "claude", "ports": []map[string]any{{"host_port": 8080}}}, 400, "invalid_argument"},
		{map[string]any{"agent": "claude", "ports": []map[string]any{{"host_port": 1, "guest_port": 1, "host_ip": "example.com"}}}, 400, "invalid_argument"},
		{map[string]any{"agent": "claude", "ports": slices.Repeat([]map[string]any{{"host_port": 0, "guest_port": 1}}, 33)}, 400, "invalid_argument"},
	} {
		h.expectError(c.status, c.code, "POST", "/v1/sandboxes", c.body)
	}
	if h.mgr.creates != 0 {
		t.Errorf("Create was called %d times", h.mgr.creates)
	}
}

func TestCreatePorts(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", map[string]any{"agent": "claude", "ports": []map[string]any{
		{"host_port": 0, "guest_port": 3000},
		{"host_ip": "::1", "host_port": 8080, "guest_port": 80, "protocol": "tcp"},
	}}, nil)
	want := []portfwd.Mapping{
		{HostIP: portfwd.DefaultHostIP(), GuestPort: 3000, Protocol: "tcp"},
		{HostIP: netip.IPv6Loopback(), HostPort: 8080, GuestPort: 80, Protocol: "tcp"},
	}
	if !slices.Equal(mgr.lastReq.Ports, want) {
		t.Errorf("the ports of the request: %+v, want %+v", mgr.lastReq.Ports, want)
	}
	e := h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/sandboxes",
		map[string]any{"agent": "claude", "ports": []map[string]any{{"host_port": 1, "guest_port": 1}, {"host_port": 1, "guest_port": 0}}})
	if e.Message != "ports[1]: guest_port must be from 1 to 65535, not 0" || e.Hint == nil {
		t.Errorf("the error: %+v", e)
	}
}

func TestCreateOptions(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", map[string]any{"agent": "claude", "workdir": "packages/api", "pull": "always",
		"allow_network": []string{"a.example"}, "deny_network": []string{"b.example", "c.example:22"}}, nil)
	r := mgr.lastReq
	if r.Workdir != "packages/api" || r.Pull != sandbox.PullAlways || !slices.Equal(r.AllowNetwork, []string{"a.example"}) ||
		!slices.Equal(r.DenyNetwork, []string{"b.example", "c.example:22"}) {
		t.Errorf("the request: %+v", r)
	}
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", map[string]any{"agent": "claude"}, nil)
	if r := mgr.lastReq; r.Workdir != "" || r.Pull != "" || r.AllowNetwork != nil || r.DenyNetwork != nil {
		t.Errorf("the request with no options: %+v", r)
	}

	// The API gives the folder where the agent starts.
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", State: sandbox.StateStopped, Workdir: "/ws", StartDir: "/ws/sub"})
	var sb api.Sandbox
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/box", nil, &sb)
	if sb.Workdir == nil || *sb.Workdir != "/ws/sub" {
		t.Errorf("the workdir %v", sb.Workdir)
	}
}

func TestManagerErrorCodes(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	for code, status := range map[string]int{
		sandbox.CodeInvalid: 400, sandbox.CodeForbidden: 403, sandbox.CodeNotFound: 404, sandbox.CodeConflict: 409,
		sandbox.CodeNotImplemented: 501, sandbox.CodeUnavailable: 503, sandbox.CodeInternal: 500,
	} {
		mgr.mu.Lock()
		mgr.errs["Create"] = &sandbox.Error{Code: code, Message: "failed: " + code, Hint: "try again"}
		mgr.mu.Unlock()
		e := h.expectError(status, code, "POST", "/v1/sandboxes", map[string]any{"agent": "claude"})
		if e.Message != "failed: "+code || e.Hint == nil || *e.Hint != "try again" {
			t.Errorf("%s: %+v", code, e)
		}
	}
}

func TestOperationError(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	now := time.Now().UTC()
	mgr.ops["op1"] = &sandbox.Operation{ID: "op1", Kind: sandbox.OpTemplatePull, Target: "ubuntu", State: sandbox.OpFailed,
		Err: &sandbox.Error{Code: sandbox.CodeUnavailable, Message: "registry down"}, CreatedAt: now, FinishedAt: now,
		Template: &templates.Template{ID: "abcdef012345", Ref: "docker.io/library/ubuntu:latest", Digest: "sha256:abc", Config: templates.ImageConfig{Labels: map[string]string{templates.LabelAgentName: "shell"}}}}
	var op api.Operation
	h.expect(http.StatusOK, "GET", "/v1/operations/op1", nil, &op)
	if op.State != "failed" || op.Error == nil || op.Error.Code != "unavailable" || op.FinishedAt == nil || op.Template == nil ||
		op.Template.Agent == nil || *op.Template.Agent != "shell" || op.Target == nil {
		t.Errorf("operation %+v", op)
	}
}

func TestExecs(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box"})

	var x api.Exec
	h.expect(http.StatusCreated, "POST", "/v1/sandboxes/box/exec", map[string]any{"cmd": []string{"ls", "-l"}, "tty": true, "cols": 80, "rows": 24, "workdir": "/w", "user": "root", "env": map[string]string{"X": "y"}}, &x)
	if x.SandboxId != "0123456789ab" || len(x.Cmd) != 2 || !x.Tty {
		t.Errorf("exec %+v", x)
	}
	if r := mgr.lastExec; r.Cols != 80 || r.Rows != 24 || r.Workdir != "/w" || r.User != "root" || r.Env["X"] != "y" {
		t.Errorf("exec request %+v", r)
	}
	var got api.Exec
	h.expect(http.StatusOK, "GET", "/v1/execs/"+x.Id, nil, &got)
	if got.Id != x.Id || got.Cmd == nil {
		t.Errorf("get exec %+v", got)
	}
	h.expect(http.StatusCreated, "POST", "/v1/sandboxes/box/exec", map[string]any{"agent": true}, &x)
	if x.Id != "0123456789ab.agent" || x.Cmd == nil {
		t.Errorf("agent exec %+v", x)
	}
	h.expectError(http.StatusNotFound, "not_found", "GET", "/v1/execs/nope", nil)
	h.expectError(http.StatusNotFound, "not_found", "POST", "/v1/sandboxes/nope/exec", map[string]any{"cmd": []string{"ls"}})
	for _, body := range []map[string]any{
		{},
		{"cmd": []string{""}},
		{"cmd": []string{"ls"}, "cols": -1},
		{"cmd": []string{"ls"}, "rows": 70000},
		{"cmd": []string{"ls"}, "workdir": "rel"},
		{"cmd": []string{"ls"}, "env": map[string]string{"": "x"}},
	} {
		h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/sandboxes/box/exec", body)
	}
}

// TestTerminalHeader checks that the terminal of the client gets to the
// manager, and that a bad header is never an error.
func TestTerminalHeader(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box"})
	requests := map[string]any{
		"/v1/sandboxes":           map[string]any{"agent": "claude"},
		"/v1/sandboxes/box/start": nil,
		"/v1/sandboxes/box/exec":  map[string]any{"agent": true},
	}
	for _, tc := range []struct {
		header string
		want   map[string]string
	}{
		{"COLORTERM=truecolor; TERM_PROGRAM=iTerm.app", map[string]string{"COLORTERM": "truecolor", "TERM_PROGRAM": "iTerm.app"}},
		{"", nil},
		{"none", map[string]string{}},
		{"LD_PRELOAD=/x.so; COLORTERM=$(id)", nil},
		{strings.Repeat("COLORTERM=truecolor;", 100), nil},
	} {
		for path, body := range requests {
			var hdr []string
			if tc.header != "" {
				hdr = []string{"Sandpit-Terminal", tc.header}
			}
			if resp, b := h.do("POST", path, body, hdr...); resp.StatusCode/100 != 2 {
				t.Fatalf("%s with %.40q: status %d: %s", path, tc.header, resp.StatusCode, b)
			}
			mgr.mu.Lock()
			got := mgr.terminal
			mgr.mu.Unlock()
			if !maps.Equal(got, tc.want) || (got == nil) != (tc.want == nil) {
				t.Errorf("%s with %.40q: terminal %v, want %v", path, tc.header, got, tc.want)
			}
		}
	}
}

func makeTar(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestFiles(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box"})
	data := makeTar(t, map[string]string{"notes.txt": strings.Repeat("hello ", 50000)})
	mgr.files["/work/notes.txt"] = data

	resp, body := h.do("GET", "/v1/sandboxes/box/files?path=/work/notes.txt&follow_links=true", nil)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/x-tar" || !bytes.Equal(body, data) {
		t.Fatalf("GET files: %d %q, %d bytes", resp.StatusCode, resp.Header.Get("Content-Type"), len(body))
	}
	h.expectError(http.StatusNotFound, "not_found", "GET", "/v1/sandboxes/box/files?path=/missing", nil)
	h.expectError(http.StatusNotFound, "not_found", "GET", "/v1/sandboxes/nope/files?path=/work/notes.txt", nil)
	h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/sandboxes/box/files?path=relative", nil)
	h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/sandboxes/box/files", nil)

	up := makeTar(t, map[string]string{"a.txt": "A"})
	h.expect(http.StatusNoContent, "PUT", "/v1/sandboxes/box/files?path=/work", up, nil, "Content-Type", "application/x-tar")
	if len(mgr.puts) != 1 || mgr.puts[0].path != "/work" || !bytes.Equal(mgr.puts[0].tar, up) {
		t.Errorf("puts %+v", mgr.puts)
	}
	h.expectError(http.StatusUnsupportedMediaType, "invalid_argument", "PUT", "/v1/sandboxes/box/files?path=/work", up, "Content-Type", "application/json")
	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/sandboxes/box/files?path=work", up)
	h.expectError(http.StatusNotFound, "not_found", "PUT", "/v1/sandboxes/nope/files?path=/work", up)
}

// cutReader fails after some bytes, like a guest that goes away.
type cutReader struct{ n int }

func (r *cutReader) Read(p []byte) (int, error) {
	if r.n <= 0 {
		return 0, io.ErrUnexpectedEOF
	}
	if len(p) > r.n {
		p = p[:r.n]
	}
	for i := range p {
		p[i] = 'x'
	}
	r.n -= len(p)
	return len(p), nil
}

func (r *cutReader) Close() error { return nil }

func TestFilesCutStream(t *testing.T) {
	h := newHarness(t)
	h.srv.mgr = cutManager{h.withFakeManager()}
	h.mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box"})
	resp, err := h.ts.Client().Get(h.ts.URL + "/v1/sandboxes/box/files?path=/x")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, err := io.ReadAll(resp.Body); err == nil {
		t.Error("a cut tar stream reads as complete")
	}
}

type cutManager struct{ *fakeManager }

func (cutManager) CopyFrom(context.Context, string, string, bool) (io.ReadCloser, error) {
	return &cutReader{n: 100000}, nil
}

// The port calls of the fake manager keep the ports in Sandbox.Ports, with
// the rules of the manager that the API shows: a clash with a port of
// another sandbox, or with another guest port on the same host address, is
// a conflict; the same publish again returns the stored port; a remove
// without a host address removes the ports on all host addresses. The
// errors of Mapping.Validate pass unchanged, so the tests also check the
// mapping of the errors of package portfwd.

// fakePortStatus returns the status of a port of sb: listening when sb
// runs, else stopped.
func fakePortStatus(sb *sandbox.Sandbox, p portfwd.Mapping) sandbox.PortStatus {
	st := sandbox.PortStatus{Mapping: p, Sandbox: sb.Name, State: portfwd.StateStopped}
	if sb.State == sandbox.StateRunning {
		st.State = portfwd.StateListening
	}
	return st
}

// setPortStatusLocked fills sb.PortStatus, as Get of the manager does.
func setPortStatusLocked(sb *sandbox.Sandbox) {
	sb.PortStatus = nil
	for _, p := range sb.Ports {
		sb.PortStatus = append(sb.PortStatus, fakePortStatus(sb, p))
	}
}

func (m *fakeManager) Ports(_ context.Context, key string) ([]sandbox.PortStatus, error) {
	if err := m.check("Ports"); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	sb := m.findLocked(key)
	if sb == nil {
		return nil, notFoundErr("sandbox", key)
	}
	out := []sandbox.PortStatus{}
	for _, p := range sb.Ports {
		out = append(out, fakePortStatus(sb, p))
	}
	return out, nil
}

func (m *fakeManager) PublishPort(_ context.Context, key string, p portfwd.Mapping) (sandbox.PortStatus, error) {
	if err := m.check("PublishPort"); err != nil {
		return sandbox.PortStatus{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	sb := m.findLocked(key)
	if sb == nil {
		return sandbox.PortStatus{}, notFoundErr("sandbox", key)
	}
	if p.HostPort == 0 {
		// The manager selects a free host port.
		p.HostPort = 49152
	}
	p, err := p.Validate()
	if err != nil {
		return sandbox.PortStatus{}, err
	}
	for _, q := range sb.Ports {
		if q.SameAs(p) {
			return fakePortStatus(sb, q), nil
		}
	}
	for _, o := range m.sandboxes {
		for _, q := range o.Ports {
			if q.Overlaps(p) {
				return sandbox.PortStatus{}, &sandbox.Error{Code: sandbox.CodeConflict,
					Message: fmt.Sprintf("the host address %s is published for sandbox %s", q.HostAddr(), o.Name),
					Hint:    fmt.Sprintf("Remove it first: sandpit port rm %s %s", o.Name, q.HostAddr())}
			}
		}
	}
	p.CreatedAt = time.Now().UTC()
	sb.Ports = append(sb.Ports, p)
	setPortStatusLocked(sb)
	return fakePortStatus(sb, p), nil
}

func (m *fakeManager) UnpublishPort(_ context.Context, key string, hostIP *netip.Addr, hostPort uint16) (int, error) {
	if err := m.check("UnpublishPort"); err != nil {
		return 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	sb := m.findLocked(key)
	if sb == nil {
		return 0, notFoundErr("sandbox", key)
	}
	var keep []portfwd.Mapping
	for _, p := range sb.Ports {
		if p.HostPort != hostPort || hostIP != nil && p.HostAddr().Addr() != *hostIP {
			keep = append(keep, p)
		}
	}
	n := len(sb.Ports) - len(keep)
	if n == 0 {
		return 0, &sandbox.Error{Code: sandbox.CodeNotFound,
			Message: fmt.Sprintf("sandbox %s has no published port on host port %d", sb.Name, hostPort),
			Hint:    "List the published ports with: sandpit port ls " + sb.Name}
	}
	sb.Ports = keep
	setPortStatusLocked(sb)
	return n, nil
}

// setErr makes a method of the fake manager return err. Nil removes the
// error.
func (m *fakeManager) setErr(method string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err == nil {
		delete(m.errs, method)
		return
	}
	m.errs[method] = err
}

// portList returns the answer of GET /v1/sandboxes/{name}/ports.
func (h *harness) portList(name string) []api.Port {
	h.t.Helper()
	var list []api.Port
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/"+name+"/ports", nil, &list)
	return list
}

// portKey returns "host_ip:host_port->guest_port" of an API port.
func portKey(p api.Port) string {
	return fmt.Sprintf("%s:%d->%d", deref(p.HostIp), p.HostPort, p.GuestPort)
}

// The sandbox answer has the ports that programs listen on.
func TestListeningPorts(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", State: sandbox.StateRunning, Listening: []sandbox.ListeningPort{
		{GuestPort: 3000, Process: "node"}, {GuestPort: 8080, Published: true}, {GuestPort: 54545, Process: "claude", Agent: true},
	}})
	mgr.add(&sandbox.Sandbox{ID: "0123456789cd", Name: "other", State: sandbox.StateStopped})
	want := []api.ListeningPort{
		{GuestPort: 3000, Process: ptr("node")}, {GuestPort: 8080, Published: true}, {GuestPort: 54545, Process: ptr("claude"), Agent: ptr(true)},
	}
	var sb, other api.Sandbox
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/box", nil, &sb)
	if sb.ListeningPorts == nil || !reflect.DeepEqual(*sb.ListeningPorts, want) {
		t.Errorf("listening ports %+v", sb.ListeningPorts)
	}
	var list []api.Sandbox
	h.expect(http.StatusOK, "GET", "/v1/sandboxes", nil, &list)
	for _, s := range list {
		if (s.ListeningPorts != nil) != (s.Name == "box") {
			t.Errorf("sandbox %s has the listening ports %+v", s.Name, s.ListeningPorts)
		}
	}
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/other", nil, &other)
	if other.ListeningPorts != nil {
		t.Errorf("listening ports of a stopped sandbox: %+v", *other.ListeningPorts)
	}
	// A port that the daemon published itself has auto.
	p := apiPort(sandbox.PortStatus{Mapping: portfwd.Mapping{HostPort: 3000, GuestPort: 3000, Auto: true}, Sandbox: "box", State: portfwd.StateListening})
	if !deref(p.Auto) {
		t.Errorf("auto port %+v", p)
	}
}

func TestPorts(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", State: sandbox.StateRunning})
	mgr.add(&sandbox.Sandbox{ID: "0123456789cd", Name: "other", State: sandbox.StateStopped})
	const ports = "/v1/sandboxes/box/ports"

	resp, body := h.do("GET", ports, nil)
	if resp.StatusCode != 200 || strings.TrimSpace(string(body)) != "[]" {
		t.Errorf("ports %d %s", resp.StatusCode, body)
	}
	h.expectError(http.StatusNotFound, "not_found", "GET", "/v1/sandboxes/nope/ports", nil)

	// 201 with the defaults and the live state.
	var p api.Port
	h.expect(http.StatusCreated, "POST", ports, map[string]any{"host_port": 8080, "guest_port": 3000}, &p)
	if deref(p.HostIp) != "127.0.0.1" || p.HostPort != 8080 || p.GuestPort != 3000 || deref(p.Protocol) != api.PortProtocolTcp ||
		deref(p.Sandbox) != "box" || deref(p.State) != api.PortStateListening || p.CreatedAt == nil ||
		p.Connections == nil || *p.Connections != 0 || p.Error != nil {
		t.Fatalf("publish %+v", p)
	}
	// An identical publish gives 201 and the same record. The daemon
	// ignores the read-only fields of the request. An IPv4-mapped address
	// is the IPv4 address.
	for _, b := range []map[string]any{
		{"host_ip": "127.0.0.1", "host_port": 8080, "guest_port": 3000, "protocol": "tcp",
			"state": "failed", "sandbox": "other", "connections": 9, "created_at": "2020-01-02T03:04:05Z", "error": "x"},
		{"host_ip": "::ffff:127.0.0.1", "host_port": 8080, "guest_port": 3000},
		{"host_ip": "", "host_port": 8080, "guest_port": 3000, "protocol": "TCP"},
	} {
		var again api.Port
		h.expect(http.StatusCreated, "POST", ports, b, &again)
		if portKey(again) != portKey(p) || !again.CreatedAt.Equal(*p.CreatedAt) || deref(again.Sandbox) != "box" ||
			deref(again.State) != api.PortStateListening {
			t.Errorf("publish again %v: %+v, want %+v", b, again, p)
		}
	}
	// ::1 is another host address.
	var p6 api.Port
	h.expect(http.StatusCreated, "POST", ports, map[string]any{"host_ip": "::1", "host_port": 8080, "guest_port": 3000}, &p6)
	if deref(p6.HostIp) != "::1" {
		t.Errorf("IPv6 publish %+v", p6)
	}

	// 409: another guest port on the same host address, and a clash with
	// another sandbox.
	e := h.expectError(http.StatusConflict, "conflict", "POST", ports, map[string]any{"host_port": 8080, "guest_port": 4000})
	if !strings.Contains(e.Message, "127.0.0.1:8080") {
		t.Errorf("conflict %+v", e)
	}
	e = h.expectError(http.StatusConflict, "conflict", "POST", "/v1/sandboxes/other/ports",
		map[string]any{"host_ip": "0.0.0.0", "host_port": 8080, "guest_port": 3000})
	if e.Hint == nil || !strings.Contains(*e.Hint, "sandpit port rm box") {
		t.Errorf("conflict with another sandbox %+v", e)
	}

	// 400 for a body that is not correct.
	for _, c := range []struct {
		body any
		want string
	}{
		{map[string]any{"host_port": 70000, "guest_port": 3000}, "host_port must be from 0 to 65535"},
		{map[string]any{"host_port": -1, "guest_port": 3000}, "host_port must be from 0 to 65535"},
		{map[string]any{"host_port": 0, "guest_port": 3000, "protocol": "udp"}, "UDP ports are not supported"},
		{map[string]any{"host_port": 8081}, "guest_port must be from 1 to 65535, not 0"},
		{map[string]any{"host_port": 8081, "guest_port": 65536}, "guest_port must be from 1 to 65535"},
		{map[string]any{"host_port": 8081, "guest_port": 3000, "protocol": "udp"}, "UDP ports are not supported"},
		{map[string]any{"host_port": 8081, "guest_port": 3000, "protocol": "sctp"}, "not supported"},
		{map[string]any{"host_ip": "[::1]", "host_port": 8081, "guest_port": 3000}, "is not an IP address"},
		{map[string]any{"host_ip": "example.com", "host_port": 8081, "guest_port": 3000}, "is not an IP address"},
		{map[string]any{"host_ip": "fe80::1%eth0", "host_port": 8081, "guest_port": 3000}, "zone"},
		{map[string]any{"host_ip": "fe80::1", "host_port": 8081, "guest_port": 3000}, "link-local"},
		{map[string]any{"host_ip": "224.0.0.1", "host_port": 8081, "guest_port": 3000}, "multicast"},
		{map[string]any{"host_port": "8081", "guest_port": 3000}, "bad JSON body"},
		{map[string]any{"host_port": 8081, "guest_port": 3000, "host": "x"}, "bad JSON body"},
		{"", "needs a JSON body"},
	} {
		e := h.expectError(http.StatusBadRequest, "invalid_argument", "POST", ports, c.body)
		if !strings.Contains(e.Message, c.want) {
			t.Errorf("body %v: message %q, want %q", c.body, e.Message, c.want)
		}
	}
	e = h.expectError(http.StatusBadRequest, "invalid_argument", "POST", ports, map[string]any{"host_ip": "example.com", "host_port": 8081, "guest_port": 3000})
	if e.Hint == nil || !strings.Contains(*e.Hint, "127.0.0.1") {
		t.Errorf("host name hint %+v", e)
	}

	// localhost is 127.0.0.1. The manager gets the host port 0 and selects
	// a free host port.
	var free api.Port
	h.expect(http.StatusCreated, "POST", ports, map[string]any{"host_ip": "localhost", "host_port": 0, "guest_port": 3100}, &free)
	if deref(free.HostIp) != "127.0.0.1" || free.HostPort != 49152 || free.GuestPort != 3100 {
		t.Errorf("the port with a free host port: %+v", free)
	}
	h.expect(http.StatusNoContent, "DELETE", ports+"?host_port=49152", nil, nil)
	h.expectError(http.StatusNotFound, "not_found", "POST", "/v1/sandboxes/nope/ports", map[string]any{"host_port": 8081, "guest_port": 3000})

	// The errors of the manager and of package portfwd.
	for _, c := range []struct {
		err    error
		status int
		code   string
		hint   string
	}{
		{&portfwd.Error{Kind: portfwd.ErrForbidden, Err: syscall.EACCES, Message: "the daemon cannot listen on 127.0.0.1:80: a port below 1024 needs privileges",
			Hint: "Use a host port from 1024 to 65535."}, http.StatusForbidden, "forbidden", "Use a host port from 1024 to 65535."},
		{&portfwd.Error{Kind: portfwd.ErrConflict, Err: syscall.EADDRINUSE, Message: "the host address 127.0.0.1:8081 is in use by another program",
			Hint: "Stop the program that uses the address, or use another host port."}, http.StatusConflict, "conflict", "Stop the program that uses the address, or use another host port."},
		{fmt.Errorf("open: %w", &portfwd.Error{Kind: portfwd.ErrInvalid, Err: syscall.EADDRNOTAVAIL, Message: "the host has no address 192.0.2.9",
			Hint: "Use an address of this host, for example 127.0.0.1."}), http.StatusBadRequest, "invalid_argument", "Use an address of this host, for example 127.0.0.1."},
		{fmt.Errorf("cannot listen on 127.0.0.1:8081: %w", syscall.ENOBUFS), http.StatusInternalServerError, "internal", ""},
		{portfwd.ErrClosed, http.StatusInternalServerError, "internal", "The sandbox stops. Try again when it runs or is stopped."},
		{&sandbox.Error{Code: sandbox.CodeForbidden, Message: "manager says no", Hint: "h"}, http.StatusForbidden, "forbidden", "h"},
		{&sandbox.Error{Code: sandbox.CodeConflict, Message: "sandbox box is being removed"}, http.StatusConflict, "conflict", ""},
	} {
		mgr.setErr("PublishPort", c.err)
		e := h.expectError(c.status, c.code, "POST", ports, map[string]any{"host_port": 8081, "guest_port": 3000})
		if deref(e.Hint) != c.hint {
			t.Errorf("%v: hint %q, want %q", c.err, deref(e.Hint), c.hint)
		}
	}
	mgr.setErr("PublishPort", nil)

	// GET lists the ports, and the sandbox has them.
	list := h.portList("box")
	if len(list) != 2 || portKey(list[0]) != "127.0.0.1:8080->3000" || portKey(list[1]) != "::1:8080->3000" {
		t.Fatalf("list %+v", list)
	}
	var sb api.Sandbox
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/box", nil, &sb)
	if sb.Ports == nil || len(*sb.Ports) != 2 || deref((*sb.Ports)[0].State) != api.PortStateListening {
		t.Errorf("sandbox ports %+v", sb.Ports)
	}
	var other api.Sandbox
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/other", nil, &other)
	if other.Ports != nil {
		t.Errorf("other sandbox ports %+v", *other.Ports)
	}

	// DELETE with host_ip removes one record.
	h.expect(http.StatusNoContent, "DELETE", ports+"?host_port=8080&host_ip="+url.QueryEscape("::1"), nil, nil)
	if list := h.portList("box"); len(list) != 1 || portKey(list[0]) != "127.0.0.1:8080->3000" {
		t.Fatalf("after DELETE with host_ip: %+v", list)
	}
	h.expectError(http.StatusNotFound, "not_found", "DELETE", ports+"?host_port=8080&host_ip=::1", nil)
	// DELETE with localhost removes the record on 127.0.0.1 only.
	h.expect(http.StatusCreated, "POST", ports, map[string]any{"host_ip": "::1", "host_port": 8080, "guest_port": 3000}, nil)
	h.expect(http.StatusNoContent, "DELETE", ports+"?host_port=8080&host_ip=localhost", nil, nil)
	if list := h.portList("box"); len(list) != 1 || portKey(list[0]) != "::1:8080->3000" {
		t.Fatalf("after DELETE with localhost: %+v", list)
	}
	h.expect(http.StatusCreated, "POST", ports, map[string]any{"host_port": 8080, "guest_port": 3000}, nil)
	h.expect(http.StatusNoContent, "DELETE", ports+"?host_port=8080&host_ip=::1", nil, nil)
	// DELETE without host_ip removes the records on all host addresses.
	h.expect(http.StatusCreated, "POST", ports, map[string]any{"host_ip": "::1", "host_port": 8080, "guest_port": 3000}, nil)
	h.expect(http.StatusNoContent, "DELETE", ports+"?host_port=8080", nil, nil)
	if list := h.portList("box"); len(list) != 0 {
		t.Fatalf("after DELETE without host_ip: %+v", list)
	}
	e = h.expectError(http.StatusNotFound, "not_found", "DELETE", ports+"?host_port=8080", nil)
	if e.Hint == nil || !strings.Contains(*e.Hint, "sandpit port ls box") {
		t.Errorf("DELETE miss %+v", e)
	}
	for _, q := range []string{"", "?host_port=0", "?host_port=65536", "?host_port=abc", "?host_port=8080&host_ip=",
		"?host_port=8080&host_ip=localhost.", "?host_port=8080&host_ip=nonsense", "?host_port=8080&host_ip=fe80::1%25eth0"} {
		h.expectError(http.StatusBadRequest, "invalid_argument", "DELETE", ports+q, nil)
	}
	h.expectError(http.StatusNotFound, "not_found", "DELETE", "/v1/sandboxes/nope/ports?host_port=8080", nil)

	// Idempotency-Key: the same key gives the first answer again, and
	// the manager does not publish again.
	var first, replay api.Port
	h.expect(http.StatusCreated, "POST", ports, map[string]any{"host_port": 9090, "guest_port": 3000}, &first, "Idempotency-Key", "port-key-1")
	h.expect(http.StatusNoContent, "DELETE", ports+"?host_port=9090", nil, nil)
	resp = h.expect(http.StatusCreated, "POST", ports, map[string]any{"host_port": 9090, "guest_port": 3000}, &replay, "Idempotency-Key", "port-key-1")
	if resp.Header.Get("Idempotent-Replayed") != "true" || portKey(replay) != portKey(first) || !replay.CreatedAt.Equal(*first.CreatedAt) {
		t.Errorf("replay %q %+v, want %+v", resp.Header.Get("Idempotent-Replayed"), replay, first)
	}
	if list := h.portList("box"); len(list) != 0 {
		t.Fatalf("the replay published again: %+v", list)
	}
	h.expectError(http.StatusConflict, "conflict", "POST", ports, map[string]any{"host_port": 9091, "guest_port": 3000}, "Idempotency-Key", "port-key-1")
	// A 5xx answer is not kept: the same key runs again.
	mgr.setErr("PublishPort", portfwd.ErrClosed)
	h.expectError(http.StatusInternalServerError, "internal", "POST", ports, map[string]any{"host_port": 9092, "guest_port": 3000}, "Idempotency-Key", "port-key-2")
	mgr.setErr("PublishPort", nil)
	resp = h.expect(http.StatusCreated, "POST", ports, map[string]any{"host_port": 9092, "guest_port": 3000}, nil, "Idempotency-Key", "port-key-2")
	if resp.Header.Get("Idempotent-Replayed") != "" {
		t.Error("a 5xx answer was replayed")
	}
	if list := h.portList("box"); len(list) != 1 || list[0].HostPort != 9092 {
		t.Fatalf("after the second try: %+v", list)
	}
}

// TestPortsRealManager runs the port calls with a real sandbox manager. The
// fake guest agent of pipeDriver cannot forward ports, so a running
// sandbox gives its ports the state failed with the hint of the manager.
func TestPortsRealManager(t *testing.T) {
	e := newRealEnv(t)
	var op api.Operation
	e.expect(http.StatusAccepted, http.MethodPost, "/v1/sandboxes", map[string]any{"agent": "claude", "name": "box", "start": false}, &op)
	e.waitOp(op)
	e.expect(http.StatusAccepted, http.MethodPost, "/v1/sandboxes", map[string]any{"agent": "claude", "name": "other", "workspace": t.TempDir(), "start": false}, &op)
	e.waitOp(op)
	const ports = "/v1/sandboxes/box/ports"
	port := freePort(t)

	// A stopped sandbox keeps the record. The port opens at the start.
	var p api.Port
	e.expect(http.StatusCreated, http.MethodPost, ports, map[string]any{"host_port": port, "guest_port": 3000}, &p)
	if deref(p.State) != api.PortStateStopped || deref(p.HostIp) != "127.0.0.1" || deref(p.Sandbox) != "box" || p.CreatedAt == nil {
		t.Fatalf("publish %+v", p)
	}
	var again api.Port
	e.expect(http.StatusCreated, http.MethodPost, ports, map[string]any{"host_ip": "127.0.0.1", "host_port": port, "guest_port": 3000}, &again)
	if !again.CreatedAt.Equal(*p.CreatedAt) {
		t.Errorf("publish again %+v, want %+v", again, p)
	}
	e.expectError(http.StatusConflict, "conflict", http.MethodPost, ports, map[string]any{"host_port": port, "guest_port": 4000})
	ce := e.expectError(http.StatusConflict, "conflict", http.MethodPost, "/v1/sandboxes/other/ports",
		map[string]any{"host_ip": "0.0.0.0", "host_port": port, "guest_port": 3000})
	if ce.Hint == nil || !strings.Contains(*ce.Hint, "sandpit port rm box") {
		t.Errorf("conflict with another sandbox %+v", ce)
	}
	e.expectError(http.StatusBadRequest, "invalid_argument", http.MethodPost, ports, map[string]any{"host_port": port, "guest_port": 3000, "protocol": "udp"})

	// The start opens the port. The fake guest agent cannot forward
	// ports, so the state is failed, and error has the hint.
	e.expect(http.StatusAccepted, http.MethodPost, "/v1/sandboxes/box/start", nil, &op)
	e.waitOp(op)
	list := e.portList("box")
	if len(list) != 1 || deref(list[0].State) != api.PortStateFailed || !strings.Contains(deref(list[0].Error), "Restart the sandbox") {
		t.Fatalf("ports after the start %+v", list)
	}
	var sb api.Sandbox
	e.expect(http.StatusOK, http.MethodGet, "/v1/sandboxes/box", nil, &sb)
	if sb.Ports == nil || len(*sb.Ports) != 1 || (*sb.Ports)[0].HostPort != port {
		t.Errorf("sandbox ports %+v", sb.Ports)
	}

	// DELETE with host_ip, then without.
	e.expectError(http.StatusNotFound, "not_found", http.MethodDelete, fmt.Sprintf("%s?host_port=%d&host_ip=::1", ports, port), nil)
	e.expect(http.StatusNoContent, http.MethodDelete, fmt.Sprintf("%s?host_port=%d&host_ip=127.0.0.1", ports, port), nil, nil)
	e.expect(http.StatusCreated, http.MethodPost, ports, map[string]any{"host_port": port, "guest_port": 3000}, nil)
	e.expect(http.StatusNoContent, http.MethodDelete, fmt.Sprintf("%s?host_port=%d", ports, port), nil, nil)
	if list := e.portList("box"); len(list) != 0 {
		t.Fatalf("ports after DELETE %+v", list)
	}
	e.expectError(http.StatusNotFound, "not_found", http.MethodDelete, fmt.Sprintf("%s?host_port=%d", ports, port), nil)
	// The other sandbox can now publish the address.
	e.expect(http.StatusCreated, http.MethodPost, "/v1/sandboxes/other/ports", map[string]any{"host_ip": "0.0.0.0", "host_port": port, "guest_port": 3000}, nil)
}

// freePort returns a TCP port that no program uses on 127.0.0.1 now.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestTemplates(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	mgr.tmpls = []sandbox.TemplateInfo{{
		Template: &templates.Template{ID: "abcdef012345", Ref: "sandpit.invalid/claude-code:0123456789ab", Digest: "sha256:abcdef012345", SizeBytes: 42,
			Refs:     []string{"sandpit.invalid/claude-code:0123456789ab", "docker.io/library/mine:1"},
			PulledAt: time.Now().UTC(), Config: templates.ImageConfig{Workdir: "/home/agent", Labels: map[string]string{"io.sandpit.agent.name": "claude"}}},
		InUse: true, Agent: "claude",
	}}
	var list []api.Template
	h.expect(http.StatusOK, "GET", "/v1/templates", nil, &list)
	if len(list) != 1 || !list[0].InUse || list[0].Agent == nil || *list[0].Agent != "claude" || list[0].SizeBytes != 42 || list[0].Workdir == nil || list[0].Labels == nil {
		t.Errorf("templates %+v", list)
	}
	if refs := list[0].Refs; refs == nil || !slices.Equal(*refs, []string{list[0].Ref, "docker.io/library/mine:1"}) {
		t.Errorf("the names of the template: %v", refs)
	}
	var op api.Operation
	h.expect(http.StatusAccepted, "POST", "/v1/templates/pull", map[string]any{"ref": "ubuntu:24.04"}, &op)
	if op.Kind != "template.pull" || op.Target == nil || *op.Target != "ubuntu:24.04" {
		t.Errorf("pull %+v", op)
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/templates/pull", map[string]any{"ref": ""})
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/templates/pull", map[string]any{"ref": "UPPER CASE!!"})

	h.expect(http.StatusNoContent, "DELETE", "/v1/templates/abcdef012345", nil, nil)
	mgr.errs["RemoveTemplate"] = fmt.Errorf("remove: %w", templates.ErrInUse)
	h.expectError(http.StatusConflict, "conflict", "DELETE", "/v1/templates/abcdef012345", nil)
	mgr.errs["RemoveTemplate"] = templates.ErrNotFound
	h.expectError(http.StatusNotFound, "not_found", "DELETE", "/v1/templates/nope", nil)
}

func TestIdempotency(t *testing.T) {
	h := newHarness(t)
	var r1, r2 api.PolicyRule
	body := map[string]any{"decision": "allow", "kind": "network", "hosts": []string{"api.stripe.com"}}
	resp := h.expect(http.StatusCreated, "POST", "/v1/policy/rules", body, &r1, "Idempotency-Key", "k1")
	if resp.Header.Get("Idempotent-Replayed") != "" {
		t.Error("the first answer is marked as replayed")
	}
	resp = h.expect(http.StatusCreated, "POST", "/v1/policy/rules", body, &r2, "Idempotency-Key", "k1")
	if r1.Id != r2.Id || resp.Header.Get("Idempotent-Replayed") != "true" || resp.Header.Get("Content-Type") != "application/json" {
		t.Errorf("replay %+v vs %+v, header %v", r1, r2, resp.Header)
	}
	if n := len(h.pol.Rules("", false)); n != 1 {
		t.Errorf("%d rules, want 1", n)
	}
	// Same key, other body: conflict.
	h.expectError(http.StatusConflict, "conflict", "POST", "/v1/policy/rules", map[string]any{"decision": "allow", "kind": "network", "hosts": []string{"other.com"}}, "Idempotency-Key", "k1")
	// Same key on another path is another request.
	h.expect(http.StatusOK, "POST", "/v1/policy/check", map[string]any{"host": "api.stripe.com"}, nil, "Idempotency-Key", "k1")
	// An error answer is kept too.
	e1 := h.expectError(http.StatusConflict, "conflict", "POST", "/v1/policy/rules", map[string]any{"decision": "deny", "kind": "network", "hosts": []string{"api.stripe.com"}}, "Idempotency-Key", "k2")
	h.expect(http.StatusNoContent, "DELETE", "/v1/policy/rules", nil, nil)
	e2 := h.expectError(http.StatusConflict, "conflict", "POST", "/v1/policy/rules", map[string]any{"decision": "deny", "kind": "network", "hosts": []string{"api.stripe.com"}}, "Idempotency-Key", "k2")
	if e1.Message != e2.Message {
		t.Errorf("error replay %q vs %q", e1.Message, e2.Message)
	}
	// Bad keys.
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/policy/rules", body, "Idempotency-Key", strings.Repeat("k", 256))
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/policy/rules", body, "Idempotency-Key", "a b")
}

func TestIdempotencyConcurrent(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	gate := make(chan struct{})
	mgr.createGate = gate
	var wg sync.WaitGroup
	ops := make([]api.Operation, 2)
	for i := range ops {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", map[string]any{"agent": "claude"}, &ops[i], "Idempotency-Key", "same")
		}()
	}
	// One request runs in the manager, and the other one waits for it.
	waittest.Blocked(t, 1, "server.(*fakeManager).Create")
	waittest.Blocked(t, 1, "server.(*idemEntry).wait")
	close(gate)
	wg.Wait()
	if ops[0].Id == "" || ops[0].Id != ops[1].Id || mgr.creates != 1 {
		t.Errorf("ops %s and %s, %d creates", ops[0].Id, ops[1].Id, mgr.creates)
	}
}

func TestIdempotencyNotForServerErrors(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	mgr.errs["Create"] = &sandbox.Error{Code: sandbox.CodeUnavailable, Message: "busy"}
	h.expectError(http.StatusServiceUnavailable, "unavailable", "POST", "/v1/sandboxes", map[string]any{"agent": "claude"}, "Idempotency-Key", "k")
	delete(mgr.errs, "Create")
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", map[string]any{"agent": "claude"}, nil, "Idempotency-Key", "k")
	if mgr.creates != 1 {
		t.Errorf("%d creates", mgr.creates)
	}
}

func TestIdemCacheLimits(t *testing.T) {
	now := time.Unix(1000, 0)
	c := newIdemCache(func() time.Time { return now })
	fp := [32]byte{1}
	for i := 0; i < idemMaxEntries+10; i++ {
		e, owner := c.begin(fmt.Sprint("k", i), fp)
		if !owner {
			t.Fatal("not owner of a new key")
		}
		c.finish(e, true, 200, nil, []byte("x"))
	}
	if n := c.len(); n != idemMaxEntries {
		t.Errorf("%d entries, want %d", n, idemMaxEntries)
	}
	if _, owner := c.begin("k0", fp); !owner {
		t.Error("the oldest entry is not evicted")
	}
	e, owner := c.begin("k20", fp)
	if owner || !e.stored {
		t.Error("a new entry is lost")
	}
	// Size limit.
	big := make([]byte, idemMaxBody)
	for i := 0; i < idemMaxBytes/idemMaxBody+5; i++ {
		e, _ := c.begin(fmt.Sprint("big", i), fp)
		c.finish(e, true, 200, nil, big)
	}
	c.mu.Lock()
	b := c.bytes
	c.mu.Unlock()
	if b > idemMaxBytes {
		t.Errorf("%d bytes kept", b)
	}
	// TTL.
	now = now.Add(idemTTL + time.Second)
	if _, owner := c.begin("k20", fp); !owner {
		t.Error("an expired entry is replayed")
	}
}

// TestGetOperationWait checks the parameters wait and revision, and the
// field revision of the answer.
func TestGetOperationWait(t *testing.T) {
	h := newHarness(t)
	h.withFakeManager()
	h.mgr.mu.Lock()
	h.mgr.ops["op-1"] = &sandbox.Operation{ID: "op-1", Kind: sandbox.OpStart, State: sandbox.OpRunning, Revision: 7}
	h.mgr.mu.Unlock()
	last := func() operationWait {
		h.mgr.mu.Lock()
		defer h.mgr.mu.Unlock()
		return h.mgr.lastWait
	}
	var op api.Operation
	h.expect(http.StatusOK, http.MethodGet, "/v1/operations/op-1", nil, &op)
	if deref(op.Revision) != 7 {
		t.Errorf("revision %v, want 7", op.Revision)
	}
	if got := last(); got != (operationWait{}) {
		t.Errorf("with no parameters: %+v, want no wait", got)
	}
	h.expect(http.StatusOK, http.MethodGet, "/v1/operations/op-1?wait=30&revision=7", nil, &op)
	if got, want := last(), (operationWait{7, 30 * time.Second}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	for _, q := range []string{"wait=-1", "wait=61", "wait=x", "wait=1&revision=-1", "wait=1&revision=x"} {
		h.expectError(http.StatusBadRequest, "invalid_argument", http.MethodGet, "/v1/operations/op-1?"+q, nil)
	}
	h.expectError(http.StatusNotFound, "not_found", http.MethodGet, "/v1/operations/op-2?wait=30", nil)
}

// The base template of a sandbox is in the API only when it is known.
func TestAPISandboxTemplateBase(t *testing.T) {
	sb := &sandbox.Sandbox{ID: "0123456789ab", Name: "box", Template: sandbox.TemplateRef{Ref: "ghcr.io/itbm-labs/sandpit/base:1-docker", Digest: "sha256:abc", Base: "docker"}}
	if out := apiSandbox(sb).Template; deref(out.Base) != "docker" || deref(out.Digest) != "sha256:abc" || out.Ref != sb.Template.Ref {
		t.Errorf("template %+v", out)
	}
	sb.Template.Base = ""
	if out := apiSandbox(sb).Template; out.Base != nil {
		t.Errorf("base %q", *out.Base)
	}
}

// The answer for a sandbox names the operation that works on it, so that a
// client can show its progress. A sandbox that runs has none.
func TestSandboxOperation(t *testing.T) {
	h := newHarness(t)
	m := h.withFakeManager()
	m.working = map[string]string{"id1": "op-1", "id2": "op-2"}
	m.add(&sandbox.Sandbox{ID: "id1", Name: "one", State: sandbox.StateCreating})
	m.add(&sandbox.Sandbox{ID: "id2", Name: "two", State: sandbox.StateRunning})
	for key, want := range map[string]*string{"one": ptr("op-1"), "two": nil} {
		var sb api.Sandbox
		h.expect(http.StatusOK, "GET", "/v1/sandboxes/"+key, nil, &sb)
		if deref(sb.Operation) != deref(want) {
			t.Errorf("%s: operation %v", key, deref(sb.Operation))
		}
	}
}
