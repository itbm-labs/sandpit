package server

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm/sandpit/internal/sandbox"
	"github.com/itbm/sandpit/internal/templates"
	"github.com/itbm/sandpit/pkg/api"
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
		{map[string]any{"agent": "claude", "mode": "clone"}, 501, "not_implemented"},
		{map[string]any{"agent": "claude", "mode": "review"}, 501, "not_implemented"},
		{map[string]any{"agent": "claude", "mode": "magic"}, 400, "invalid_argument"},
		{map[string]any{"agent": "claude", "workspace": "relative"}, 400, "invalid_argument"},
		{map[string]any{"agent": "claude", "resources": map[string]any{"cpus": -1}}, 400, "invalid_argument"},
		{map[string]any{"agent": "claude", "mounts": []map[string]any{{"source": "rel", "destination": "/x"}}}, 400, "invalid_argument"},
		{map[string]any{"agent": "claude", "mounts": []map[string]any{{"source": "/x", "destination": "rel"}}}, 400, "invalid_argument"},
		{map[string]any{"agent": "claude", "env": map[string]string{"A=B": "1"}}, 400, "invalid_argument"},
		{map[string]any{"agent": "claude", "colour": "blue"}, 400, "invalid_argument"},
	} {
		e := h.expectError(c.status, c.code, "POST", "/v1/sandboxes", c.body)
		if c.status == 501 && !strings.Contains(e.Message, "comes in phase") {
			t.Errorf("phase error %+v", e)
		}
	}
	if h.mgr.creates != 0 {
		t.Errorf("Create was called %d times", h.mgr.creates)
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

func TestPorts(t *testing.T) {
	h := newHarness(t)
	h.withFakeManager().add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box"})
	resp, body := h.do("GET", "/v1/sandboxes/box/ports", nil)
	if resp.StatusCode != 200 || strings.TrimSpace(string(body)) != "[]" {
		t.Errorf("ports %d %s", resp.StatusCode, body)
	}
	h.expectError(http.StatusNotFound, "not_found", "GET", "/v1/sandboxes/nope/ports", nil)
	for _, c := range []struct{ method, path string }{
		{"POST", "/v1/sandboxes/box/ports"},
		{"DELETE", "/v1/sandboxes/box/ports?host_port=8080"},
	} {
		e := h.expectError(http.StatusNotImplemented, "not_implemented", c.method, c.path, map[string]any{"host_port": 8080, "guest_port": 3000})
		if e.Message != "Port publishing comes in phase 2 of the Sandpit roadmap." || e.Hint == nil || *e.Hint != "Port publishing comes in phase 2." {
			t.Errorf("%s: %+v", c.method, e)
		}
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "DELETE", "/v1/sandboxes/box/ports", nil)
}

func TestTemplates(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	mgr.tmpls = []sandbox.TemplateInfo{{
		Template: &templates.Template{ID: "abcdef012345", Ref: "ghcr.io/sandpit/claude-code:1", Digest: "sha256:abcdef012345", SizeBytes: 42,
			PulledAt: time.Now().UTC(), Config: templates.ImageConfig{Workdir: "/home/agent", Labels: map[string]string{"io.sandpit.agent.name": "claude"}}},
		InUse: true, Agent: "claude",
	}}
	var list []api.Template
	h.expect(http.StatusOK, "GET", "/v1/templates", nil, &list)
	if len(list) != 1 || !list[0].InUse || list[0].Agent == nil || *list[0].Agent != "claude" || list[0].SizeBytes != 42 || list[0].Workdir == nil || list[0].Labels == nil {
		t.Errorf("templates %+v", list)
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
	time.Sleep(100 * time.Millisecond)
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
