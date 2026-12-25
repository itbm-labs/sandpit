package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// fakeSaves holds the save requests that each fake manager accepted, by
// *fakeManager. The values are *[]sandbox.SaveRequest. The mutex of the
// fake manager guards them.
var fakeSaves sync.Map

// SaveTemplate records the request and starts an operation of the kind
// template.save. It checks only that the sandbox exists. The operation
// does not end.
func (m *fakeManager) SaveTemplate(_ context.Context, req sandbox.SaveRequest) (*sandbox.Operation, error) {
	if err := m.check("SaveTemplate"); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	sb := m.findLocked(req.Sandbox)
	if sb == nil {
		return nil, notFoundErr("sandbox", req.Sandbox)
	}
	v, _ := fakeSaves.LoadOrStore(m, &[]sandbox.SaveRequest{})
	reqs := v.(*[]sandbox.SaveRequest)
	*reqs = append(*reqs, req)
	return m.newOp(sandbox.OpTemplateSave, req.Ref, sb), nil
}

// saves returns the save requests that m accepted.
func (m *fakeManager) saves() []sandbox.SaveRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := fakeSaves.Load(m)
	if !ok {
		return nil
	}
	return slices.Clone(*v.(*[]sandbox.SaveRequest))
}

// newSaveHarness returns a harness with a fake manager that has the
// stopped sandbox "box".
func newSaveHarness(t *testing.T) (*harness, *fakeManager) {
	t.Helper()
	h := newHarness(t)
	m := h.withFakeManager()
	t.Cleanup(func() { fakeSaves.Delete(m) })
	m.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", Agent: "claude", State: sandbox.StateStopped,
		Mode: sandbox.ModeMountless, Backend: "gvisor", CreatedAt: time.Now().UTC()})
	return h, m
}

// TestSaveTemplate checks POST /v1/templates/save against the fake
// manager: the conversion of the request, the operation and the errors.
func TestSaveTemplate(t *testing.T) {
	h, m := newSaveHarness(t)

	// A full request. The server removes the spaces around the names.
	var op api.Operation
	resp := h.expect(http.StatusAccepted, http.MethodPost, "/v1/templates/save", map[string]any{
		"sandbox": " box ", "ref": " my-template:1 ", "stop": true, "include_workspace": true,
		"exclude": []string{"~/.cache", "/opt/big"},
	}, &op, "Idempotency-Key", "save-1")
	if resp.Header.Get("Location") != "/v1/operations/"+op.Id {
		t.Errorf("Location %q, want /v1/operations/%s", resp.Header.Get("Location"), op.Id)
	}
	if op.Kind != api.OperationKindTemplateSave || op.Target == nil || *op.Target != "my-template:1" ||
		op.Sandbox == nil || op.Sandbox.Name != "box" || op.State != api.OperationStateRunning {
		t.Errorf("operation %+v", op)
	}
	want := []sandbox.SaveRequest{{Sandbox: "box", Ref: "my-template:1", Stop: true, IncludeWorkspace: true,
		Exclude: []string{"~/.cache", "/opt/big"}}}
	if got := m.saves(); !reflect.DeepEqual(got, want) {
		t.Errorf("save requests %+v, want %+v", got, want)
	}

	// The defaults: no stop, no workspace and no paths to exclude.
	h.expect(http.StatusAccepted, http.MethodPost, "/v1/templates/save",
		map[string]any{"sandbox": "0123456789ab", "ref": "my-template:2"}, &op, "Idempotency-Key", "save-2")
	want = append(want, sandbox.SaveRequest{Sandbox: "0123456789ab", Ref: "my-template:2"})
	if got := m.saves(); !reflect.DeepEqual(got, want) {
		t.Errorf("save requests %+v, want %+v", got, want)
	}

	// The operation shows in GET /v1/operations/{id}.
	var again api.Operation
	h.expect(http.StatusOK, http.MethodGet, "/v1/operations/"+op.Id, nil, &again)
	if again.Id != op.Id || again.Kind != api.OperationKindTemplateSave || again.Target == nil || *again.Target != "my-template:2" {
		t.Errorf("GET operation %+v", again)
	}

	// Bad requests do not get to the manager.
	paths := make([]string, maxSaveExcludes+1)
	for i := range paths {
		paths[i] = fmt.Sprintf("/opt/p%d", i)
	}
	for i, tc := range []struct {
		name string
		body any
		msg  string
	}{
		{"no sandbox", map[string]any{"ref": "my-template:1"}, "sandbox is required"},
		{"blank sandbox", map[string]any{"sandbox": "  ", "ref": "my-template:1"}, "sandbox is required"},
		{"no ref", map[string]any{"sandbox": "box"}, "ref is required"},
		{"blank ref", map[string]any{"sandbox": "box", "ref": "\t"}, "ref is required"},
		{"too many paths", map[string]any{"sandbox": "box", "ref": "my-template:1", "exclude": paths},
			"too many paths to exclude: 65 (the limit is 64)"},
		{"unknown field", map[string]any{"sandbox": "box", "ref": "my-template:1", "squash": true}, "bad JSON body"},
		{"not JSON", "{", "bad JSON body"},
		{"no body", "", "the request needs a JSON body"},
	} {
		e := h.expectError(http.StatusBadRequest, "invalid_argument", http.MethodPost, "/v1/templates/save", tc.body,
			"Idempotency-Key", fmt.Sprintf("bad-%d", i))
		if !strings.Contains(e.Message, tc.msg) {
			t.Errorf("%s: message %q, want %q", tc.name, e.Message, tc.msg)
		}
	}
	if got := m.saves(); len(got) != len(want) {
		t.Errorf("%d save requests after bad requests, want %d", len(got), len(want))
	}

	// An unknown sandbox gives 404.
	h.expectError(http.StatusNotFound, "not_found", http.MethodPost, "/v1/templates/save",
		map[string]any{"sandbox": "nosuch", "ref": "my-template:1"}, "Idempotency-Key", "unknown")

	// The errors of the manager keep their code, message and hint.
	for i, tc := range []struct {
		err    *sandbox.Error
		status int
		code   string
	}{
		{&sandbox.Error{Code: sandbox.CodeConflict, Message: "sandbox box is running", Hint: "Stop it first, or use --stop."},
			http.StatusConflict, "conflict"},
		{&sandbox.Error{Code: sandbox.CodeNotImplemented, Message: "the krun backend cannot save a sandbox as a template",
			Hint: "Save a sandbox of the gvisor backend."}, http.StatusNotImplemented, "not_implemented"},
		{&sandbox.Error{Code: sandbox.CodeInvalid, Message: `"sandpit.invalid/claude:1" is the name of an official template`,
			Hint: "Give another name, such as my-template:1."}, http.StatusBadRequest, "invalid_argument"},
		{&sandbox.Error{Code: sandbox.CodeUnavailable, Message: "the template store is not available"},
			http.StatusServiceUnavailable, "unavailable"},
	} {
		m.mu.Lock()
		m.errs["SaveTemplate"] = tc.err
		m.mu.Unlock()
		e := h.expectError(tc.status, tc.code, http.MethodPost, "/v1/templates/save",
			map[string]any{"sandbox": "box", "ref": "my-template:1"}, "Idempotency-Key", fmt.Sprintf("err-%d", i))
		if e.Message != tc.err.Message || deref(e.Hint) != tc.err.Hint {
			t.Errorf("error %+v, want message %q and hint %q", e, tc.err.Message, tc.err.Hint)
		}
	}
}

// TestSaveTemplateRealManager checks the endpoint with the real manager.
// The pipe driver of the test cannot export the changes of a sandbox, so a
// save that passes the checks gives not_implemented.
func TestSaveTemplateRealManager(t *testing.T) {
	e := newRealEnv(t)
	var op api.Operation
	e.expect(http.StatusAccepted, http.MethodPost, "/v1/sandboxes", map[string]any{"agent": "claude"}, &op,
		"Idempotency-Key", "real-save-create")
	op = e.waitOp(op)
	name := op.Sandbox.Name

	// A running sandbox needs stop.
	x := e.expectError(http.StatusConflict, "conflict", http.MethodPost, "/v1/templates/save",
		map[string]any{"sandbox": name, "ref": "my-template:1"}, "Idempotency-Key", "real-save-1")
	if deref(x.Hint) != "Stop it first, or use --stop." {
		t.Errorf("running sandbox: error %+v", x)
	}

	// The name of an official template and a digest are refused.
	official, err := officialtemplates.RefFor("claude-code", officialtemplates.DefaultBaseImage())
	if err != nil {
		t.Fatal(err)
	}
	for i, ref := range []string{official, "my-template@sha256:" + strings.Repeat("ab", 32), "oci-layout:/tmp/x:y"} {
		e.expectError(http.StatusBadRequest, "invalid_argument", http.MethodPost, "/v1/templates/save",
			map[string]any{"sandbox": name, "ref": ref, "stop": true}, "Idempotency-Key", fmt.Sprintf("real-save-ref-%d", i))
	}
	// A bad path to exclude is refused.
	e.expectError(http.StatusBadRequest, "invalid_argument", http.MethodPost, "/v1/templates/save",
		map[string]any{"sandbox": name, "ref": "my-template:1", "stop": true, "exclude": []string{"relative/path"}},
		"Idempotency-Key", "real-save-path")

	// The pipe driver cannot export the changes.
	x = e.expectError(http.StatusNotImplemented, "not_implemented", http.MethodPost, "/v1/templates/save",
		map[string]any{"sandbox": name, "ref": "my-template:1", "stop": true}, "Idempotency-Key", "real-save-2")
	if x.Message != "the gvisor backend cannot save a sandbox as a template" {
		t.Errorf("not implemented: error %+v", x)
	}

	// An unknown sandbox gives 404.
	e.expectError(http.StatusNotFound, "not_found", http.MethodPost, "/v1/templates/save",
		map[string]any{"sandbox": "nosuch", "ref": "my-template:1"}, "Idempotency-Key", "real-save-3")
}

// TestSaveTemplateSDK checks SaveTemplate of the SDK against the server
// and against the fake daemon.
func TestSaveTemplateSDK(t *testing.T) {
	h, m := newSaveHarness(t)
	fake := clienttest.New(t)
	fake.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Mode: api.Mountless, State: api.SandboxStateStopped})
	fc, err := client.New(fake.Host(), client.WithPollInterval(time.Millisecond, 5*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i, c := range []*client.Client{serveLocal(t, h), fc} {
		op, err := c.SaveTemplate(ctx, api.TemplateSave{Sandbox: "box", Ref: "my-template:1", Stop: ptr(true),
			Exclude: &[]string{"~/.cache"}})
		if err != nil {
			t.Fatalf("client %d: SaveTemplate: %v", i, err)
		}
		if op.Kind != api.OperationKindTemplateSave || op.Target == nil || !strings.HasSuffix(*op.Target, "my-template:1") {
			t.Errorf("client %d: operation %+v", i, op)
		}
		got, err := c.GetOperation(ctx, op.Id)
		if err != nil || got.Kind != api.OperationKindTemplateSave {
			t.Errorf("client %d: GetOperation = %+v, %v", i, got, err)
		}

		// A request without a reference gives a *client.Error with 400.
		_, err = c.SaveTemplate(ctx, api.TemplateSave{Sandbox: "box"})
		var e *client.Error
		if !errors.As(err, &e) || e.Status != http.StatusBadRequest || e.Code != client.CodeInvalid || e.Message != "ref is required" {
			t.Errorf("client %d: SaveTemplate without ref: %#v", i, err)
		}
		// An unknown sandbox gives a *client.Error with 404.
		_, err = c.SaveTemplate(ctx, api.TemplateSave{Sandbox: "nosuch", Ref: "my-template:1"})
		if !errors.As(err, &e) || e.Status != http.StatusNotFound || e.Code != client.CodeNotFound {
			t.Errorf("client %d: SaveTemplate of an unknown sandbox: %#v", i, err)
		}
	}
	want := []sandbox.SaveRequest{{Sandbox: "box", Ref: "my-template:1", Stop: true, Exclude: []string{"~/.cache"}}}
	if got := m.saves(); !reflect.DeepEqual(got, want) {
		t.Errorf("save requests %+v, want %+v", got, want)
	}
	fake.Lock()
	saves := len(fake.Saves)
	fake.Unlock()
	if saves != 1 {
		t.Errorf("the fake daemon has %d saves, want 1", saves)
	}
}

// TestSaveTemplateFake checks the rules of the fake daemon: its checks,
// the template at the end, FailSave and the cancel of a save.
func TestSaveTemplateFake(t *testing.T) {
	fake := clienttest.New(t)
	digest := "sha256:" + strings.Repeat("ab", 32)
	fake.AddSandbox(api.Sandbox{Name: "run", Agent: "claude", Mode: api.Mountless, State: api.SandboxStateRunning,
		Template: api.TemplateRef{Ref: "ghcr.io/acme/base:1", Digest: &digest}})
	fake.AddSandbox(api.Sandbox{Name: "direct", Agent: "claude", Mode: api.Direct, State: api.SandboxStateStopped})
	c, err := client.New(fake.Host(), client.WithPollInterval(time.Millisecond, 5*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	code := func(err error) (int, string, string) {
		var e *client.Error
		if !errors.As(err, &e) {
			return 0, "", ""
		}
		return e.Status, e.Code, e.Hint
	}

	// A running sandbox needs stop.
	_, err = c.SaveTemplate(ctx, api.TemplateSave{Sandbox: "run", Ref: "my-template:1"})
	if s, cd, hint := code(err); s != http.StatusConflict || cd != client.CodeConflict || hint != "Stop it first, or use --stop." {
		t.Errorf("running sandbox: %v", err)
	}

	// Bad requests.
	official, err := officialtemplates.RefFor("claude-code", officialtemplates.DefaultBaseImage())
	if err != nil {
		t.Fatal(err)
	}
	many := make([]string, 65)
	for i := range many {
		many[i] = fmt.Sprintf("/opt/p%d", i)
	}
	for _, req := range []api.TemplateSave{
		{Sandbox: "run", Ref: official, Stop: ptr(true)},
		{Sandbox: "run", Ref: "my-template@" + digest, Stop: ptr(true)},
		{Sandbox: "run", Ref: "oci-layout:/tmp/x:y", Stop: ptr(true)},
		{Sandbox: "run", Ref: "my-template:1", Stop: ptr(true), Exclude: &many},
		{Sandbox: "run", Ref: "my-template:1", Stop: ptr(true), Exclude: &[]string{"relative"}},
		{Sandbox: "run", Ref: "my-template:1", Stop: ptr(true), Exclude: &[]string{"~/../etc"}},
		{Sandbox: "run", Ref: "my-template:1", Stop: ptr(true), Exclude: &[]string{"/"}},
		{Sandbox: "direct", Ref: "my-template:1", IncludeWorkspace: ptr(true)},
	} {
		if _, err := c.SaveTemplate(ctx, req); func() bool { s, cd, _ := code(err); return s != http.StatusBadRequest || cd != client.CodeInvalid }() {
			t.Errorf("SaveTemplate(%+v) = %v, want invalid_argument", req, err)
		}
	}

	// A save that ends adds a template with the normalised reference and
	// the labels of the base.
	op, err := c.SaveTemplate(ctx, api.TemplateSave{Sandbox: "run", Ref: "my-template:1", Stop: ptr(true),
		Exclude: &[]string{"~/.cache", "/opt/big"}})
	if err != nil {
		t.Fatal(err)
	}
	if op.Target == nil || *op.Target != "docker.io/library/my-template:1" {
		t.Errorf("target %v, want the normalised reference", op.Target)
	}
	done, err := c.Wait(ctx, op.Id)
	if err != nil {
		t.Fatal(err)
	}
	if done.Template == nil || done.Template.Ref != "docker.io/library/my-template:1" || done.Template.Labels == nil ||
		(*done.Template.Labels)["org.opencontainers.image.base.digest"] != digest ||
		(*done.Template.Labels)["org.opencontainers.image.base.name"] != "ghcr.io/acme/base:1" ||
		done.Sandbox == nil || done.Sandbox.Name != "run" {
		t.Errorf("operation %+v", done)
	}
	list, err := c.ListTemplates(ctx)
	if err != nil || len(list) != 1 || list[0].Ref != "docker.io/library/my-template:1" {
		t.Errorf("ListTemplates = %+v, %v", list, err)
	}

	// With FailSave, the operation fails and no template is added.
	fake.Lock()
	fake.FailSave = &api.Error{Code: "conflict", Message: "the disk of sandbox run has secret material in 1 file"}
	fake.Unlock()
	op, err = c.SaveTemplate(ctx, api.TemplateSave{Sandbox: "run", Ref: "my-template:2", Stop: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Wait(ctx, op.Id); func() bool { s, cd, _ := code(err); return s != http.StatusConflict || cd != client.CodeConflict }() {
		t.Errorf("Wait with FailSave = %v", err)
	}

	// A save can be cancelled once.
	fake.Lock()
	fake.FailSave = nil
	fake.Unlock()
	op, err = c.SaveTemplate(ctx, api.TemplateSave{Sandbox: "run", Ref: "my-template:3", Stop: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CancelOperation(ctx, op.Id); err != nil {
		t.Fatalf("CancelOperation: %v", err)
	}
	if _, err := c.CancelOperation(ctx, op.Id); func() bool { s, _, _ := code(err); return s != http.StatusConflict }() {
		t.Errorf("second CancelOperation = %v, want conflict", err)
	}
	got, err := c.GetOperation(ctx, op.Id)
	if err != nil || got.State != api.OperationStateFailed || got.Error == nil || got.Error.Message != "the operation was cancelled" {
		t.Errorf("cancelled operation %+v, %v", got, err)
	}

	list, err = c.ListTemplates(ctx)
	if err != nil || len(list) != 1 {
		t.Errorf("ListTemplates = %d templates, %v; want 1", len(list), err)
	}
	fake.Lock()
	saves := len(fake.Saves)
	fake.Unlock()
	if saves != 3 {
		t.Errorf("the fake daemon has %d saves, want 3", saves)
	}
}
