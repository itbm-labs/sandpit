package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// fakeSandboxKitManager adds KitState and Recreate to the fake manager.
type fakeSandboxKitManager struct {
	*fakeManager

	kmu       sync.Mutex
	states    map[string]*kits.KitState
	recreates []sandbox.RecreateRequest
	kitErr    error
	retained  []sandbox.RetainedVolume
	keptErr   error
}

func (h *harness) withSandboxKitManager() *fakeSandboxKitManager {
	m := &fakeSandboxKitManager{fakeManager: newFakeManager(), states: map[string]*kits.KitState{}}
	h.mgr = m.fakeManager
	h.srv.mgr = m
	return m
}

func (m *fakeSandboxKitManager) KitState(key string) (*kits.KitState, error) {
	m.kmu.Lock()
	defer m.kmu.Unlock()
	if m.kitErr != nil {
		return nil, m.kitErr
	}
	st := m.states[key]
	if st == nil {
		return nil, &sandbox.Error{Code: sandbox.CodeNotFound, Message: "sandbox " + key + " has no kits"}
	}
	return st, nil
}

func (m *fakeSandboxKitManager) RetainedVolumes(string) ([]sandbox.RetainedVolume, error) {
	m.kmu.Lock()
	defer m.kmu.Unlock()
	return m.retained, m.keptErr
}

func (m *fakeSandboxKitManager) Recreate(_ context.Context, key string, req sandbox.RecreateRequest) (*sandbox.Operation, error) {
	m.kmu.Lock()
	m.recreates = append(m.recreates, req)
	m.kmu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.newOp(sandbox.OpRecreate, key, m.findLocked(key)), nil
}

// TestSandboxKitNoStore checks the answer of a daemon whose manager has no
// kit methods.
func TestSandboxKitNoStore(t *testing.T) {
	h := newHarness(t)
	h.withFakeManager().add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box"})
	for _, rt := range []stubRoute{{"GET", "/v1/sandboxes/box/kit", nil}, {"POST", "/v1/sandboxes/box/recreate", map[string]any{}}} {
		e := h.expectError(http.StatusNotImplemented, "not_implemented", rt.method, rt.path, rt.body)
		if e.Message != "this daemon has no kit store" {
			t.Errorf("%s %s: %+v", rt.method, rt.path, e)
		}
	}
}

func TestGetSandboxKit(t *testing.T) {
	h := newHarness(t)
	m := h.withSandboxKitManager()
	m.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box"})
	m.states["box"] = &kits.KitState{
		Version:  kits.StateVersion,
		Refs:     []kits.RefArgs{{Ref: "docker.io/acme/kit:1", Args: map[string]string{"token": sandbox.RedactedValue}}, {Ref: "docker.io/acme/mixin:2"}},
		LockJSON: json.RawMessage(`{"version":1}`),
		Selections: []kits.Selection{{
			Reference: "docker.io/acme/kit:1",
			Selected:  []spec.SelectionRecord{{Path: "capabilities[0]", Members: []string{"a"}}},
			Skipped:   []spec.SelectionRecord{{Path: "capabilities[1]", Members: []string{"b", "c", "d"}}},
			Types:     map[string]string{"b": "volume@1", "c": "port@1", "d": "volume@1"},
		}},
		Phase: kits.PhaseRuntime,
	}
	var out api.SandboxKit
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/box/kit", nil, &out)
	if out.Lock != `{"version":1}` || deref(out.Phase) != api.KitPhase(kits.PhaseRuntime) || len(out.Refs) != 2 {
		t.Fatalf("kit %+v", out)
	}
	if out.Refs[0].Ref != "docker.io/acme/kit:1" || out.Refs[0].Args == nil || (*out.Refs[0].Args)["token"] != sandbox.RedactedValue || out.Refs[1].Args != nil {
		t.Errorf("refs %+v", out.Refs)
	}
	if out.Selection == nil || out.Selection.Selected == nil || out.Selection.Skipped == nil {
		t.Fatalf("selection %+v", out.Selection)
	}
	sel, skip := (*out.Selection.Selected)[0], (*out.Selection.Skipped)[0]
	if sel["kit"] != "docker.io/acme/kit:1" || sel["path"] != "capabilities[0]" || skip["path"] != "capabilities[1]" {
		t.Errorf("selection %v %v", sel, skip)
	}
	// The types of the members, each one time. A state of an older daemon
	// has none.
	if types, ok := sel["types"]; ok {
		t.Errorf("types %v", types)
	}
	if got := fmt.Sprint(skip["types"]); got != "[volume@1 port@1]" {
		t.Errorf("types %s", got)
	}
	if out.Surface == nil {
		t.Error("no surface")
	}
	if out.RetainedVolumes != nil {
		t.Errorf("kept volumes %+v", out.RetainedVolumes)
	}

	// The kept volumes that the sandbox got again.
	m.retained = []sandbox.RetainedVolume{{Name: "v1", Path: "/data", UsedBytes: 7}, {Name: "v2", Path: "/cache", UsedBytes: -1}}
	out = api.SandboxKit{}
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/box/kit", nil, &out)
	if out.RetainedVolumes == nil || len(*out.RetainedVolumes) != 2 {
		t.Fatalf("kept volumes %+v", out.RetainedVolumes)
	}
	if v := (*out.RetainedVolumes)[0]; v.Name != "v1" || v.Path != "/data" || v.UsedBytes == nil || *v.UsedBytes != 7 {
		t.Errorf("kept volume %+v", v)
	}
	if v := (*out.RetainedVolumes)[1]; v.UsedBytes != nil {
		t.Errorf("kept volume %+v", v)
	}
	m.keptErr = &sandbox.Error{Code: sandbox.CodeConflict, Message: "the kit state of sandbox box is missing or not valid"}
	h.expectError(http.StatusConflict, "conflict", "GET", "/v1/sandboxes/box/kit", nil)
	m.keptErr = nil

	// A sandbox with no kits, and an error of the manager.
	h.expectError(http.StatusNotFound, "not_found", "GET", "/v1/sandboxes/other/kit", nil)
	m.kitErr = &sandbox.Error{Code: sandbox.CodeConflict, Message: "the kit state of sandbox box is missing or not valid"}
	h.expectError(http.StatusConflict, "conflict", "GET", "/v1/sandboxes/box/kit", nil)
}

func TestRecreateSandbox(t *testing.T) {
	h := newHarness(t)
	m := h.withSandboxKitManager()
	m.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box"})
	var op api.Operation
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes/box/recreate", map[string]any{}, &op)
	if op.Kind != api.OperationKindSandboxRecreate {
		t.Errorf("operation %+v", op)
	}
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes/box/recreate", map[string]any{
		"kits":                []any{map[string]any{"ref": "docker.io/acme/kit:2", "args": map[string]string{"a": "b"}}},
		"reject_capabilities": []string{},
		"kit_options":         map[string]any{"open_url_budget": 5, "skills_host_mode": "off", "clipboard_isolated": false},
	}, nil)
	if len(m.recreates) != 2 {
		t.Fatalf("%d recreates", len(m.recreates))
	}
	first, second := m.recreates[0], m.recreates[1]
	if first.Kits != nil || first.RejectCapabilities != nil || first.KitOptions != nil {
		t.Errorf("an empty request gave %+v", first)
	}
	if len(second.Kits) != 1 || second.Kits[0].Ref != "docker.io/acme/kit:2" || second.Kits[0].Args["a"] != "b" {
		t.Errorf("kits %+v", second.Kits)
	}
	// An empty list is not nil: it turns the types on again.
	if second.RejectCapabilities == nil || len(second.RejectCapabilities) != 0 {
		t.Errorf("reject %#v", second.RejectCapabilities)
	}
	if o := second.KitOptions; o == nil || o.OpenURLBudget != 5 || o.SkillsHostMode != "off" || o.ClipboardIsolated == nil || *o.ClipboardIsolated {
		t.Errorf("options %+v", second.KitOptions)
	}

	// Bad requests.
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/sandboxes/box/recreate", map[string]any{"kits": []any{}})
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/sandboxes/box/recreate", map[string]any{"kits": []any{map[string]any{"ref": " "}}})
	long := strings.Repeat("v", maxKitArgValue+1)
	e := h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/sandboxes/box/recreate",
		map[string]any{"kits": []any{map[string]any{"ref": "docker.io/acme/kit:1", "args": map[string]string{"a": long}}}})
	if strings.Contains(e.Message, long) {
		t.Error("the error repeats the argument value")
	}
	if len(m.recreates) != 2 {
		t.Errorf("a bad request reached the manager: %d recreates", len(m.recreates))
	}

	// A run token: no oci-layout kit, and no host path in kit_options.
	for _, body := range []map[string]any{
		{"kits": []any{map[string]any{"ref": "oci-layout:/srv/kit"}}},
		{"kit_options": map[string]any{"ssh_known_hosts": "/home/u/.ssh/known_hosts"}},
		{"kit_options": map[string]any{"docker_auth_config": "/home/u/.docker/config.json"}},
	} {
		w, r := scoped("run", "POST", "/v1/sandboxes/box/recreate", body)
		h.srv.RecreateSandbox(w, r, "box", api.RecreateSandboxParams{})
		if w.Code != http.StatusForbidden {
			t.Fatalf("%v: status %d, body %s", body, w.Code, w.Body)
		}
		if e := decodeAPIError(t, w); deref(e.Reason) != reasonInsufficientScope {
			t.Errorf("%v: error %+v", body, e)
		}
	}
	w, r := scoped("run", "POST", "/v1/sandboxes/box/recreate", map[string]any{"kit_options": map[string]any{"git_identity_config": "off"}})
	h.srv.RecreateSandbox(w, r, "box", api.RecreateSandboxParams{})
	if w.Code != http.StatusAccepted {
		t.Errorf("git_identity_config off: status %d, body %s", w.Code, w.Body)
	}
}

func TestSandboxKitHooks(t *testing.T) {
	rec := recordHooks(t)
	h := newHarness(t)
	mgr := h.withFakeManager()
	lastReq := func() sandbox.CreateRequest {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		return mgr.lastReq
	}
	rec.expect(t, "createKitOptions", func() {
		h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", map[string]any{"agent": "claude", "workspace": "/home/u/proj"}, nil)
	})
	if req := lastReq(); req.Kits != nil || req.RejectCapabilities != nil || req.KitOptions != nil {
		t.Errorf("a create with no kits gave %+v", req)
	}
	// The kits go to the manager.
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", map[string]any{
		"agent": "shell",
		"kits": []map[string]any{
			{"ref": "ghcr.io/example/kit:1", "args": map[string]string{"name": "value"}},
			{"ref": "ghcr.io/example/mixin:1"},
		},
		"reject_capabilities": []string{"ssh-agent@1"},
		"kit_options":         map[string]any{"git_identity_config": "off", "open_url_isolated": true},
	}, nil)
	req := lastReq()
	if len(req.Kits) != 2 || req.Kits[0].Ref != "ghcr.io/example/kit:1" || req.Kits[0].Args["name"] != "value" || req.Kits[1].Ref != "ghcr.io/example/mixin:1" {
		t.Errorf("kits %+v", req.Kits)
	}
	if !slices.Equal(req.RejectCapabilities, []string{"ssh-agent@1"}) {
		t.Errorf("reject %v", req.RejectCapabilities)
	}
	if o := req.KitOptions; o == nil || o.GitIdentityConfig != "off" || !o.OpenURLIsolated {
		t.Errorf("options %+v", req.KitOptions)
	}
	// An empty kit list is the same as no kits.
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", map[string]any{"agent": "claude", "workspace": "/home/u/proj", "kits": []any{}}, nil)
	if req := lastReq(); req.Kits != nil {
		t.Errorf("an empty kit list gave %+v", req.Kits)
	}
	// Too many kits.
	many := make([]map[string]any, kits.MaxKits+1)
	for i := range many {
		many[i] = map[string]any{"ref": "ghcr.io/example/kit:1"}
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/sandboxes", map[string]any{"agent": "shell", "kits": many})

	// The hook checks the scope again: a run principal cannot give a host
	// path in kit_options or an oci-layout kit.
	path := "/srv/skills"
	for _, body := range []api.SandboxCreate{
		{Agent: "shell", Kits: &[]api.KitRefArgs{{Ref: "ghcr.io/example/kit:1"}}, KitOptions: &api.KitOptions{SkillsHostStore: &path}},
		{Agent: "shell", Kits: &[]api.KitRefArgs{{Ref: "oci-layout:/srv/kit"}}},
	} {
		r := requestAs(runPrincipal())
		var out sandbox.CreateRequest
		e := h.srv.createKitOptions(r, &body, &out)
		if e == nil || e.Status != http.StatusForbidden || e.Reason != reasonInsufficientScope {
			t.Errorf("run principal: %+v", e)
		}
	}
	r := requestAs(principal{scope: "admin", token: true})
	body := api.SandboxCreate{Agent: "shell", Kits: &[]api.KitRefArgs{{Ref: "oci-layout:/srv/kit"}}, KitOptions: &api.KitOptions{SkillsHostStore: &path}}
	var out sandbox.CreateRequest
	if e := h.srv.createKitOptions(r, &body, &out); e != nil || out.KitOptions == nil || out.KitOptions.SkillsHostStore != path {
		t.Errorf("admin principal: %+v, %+v", e, out.KitOptions)
	}

	rec.expect(t, "fillSandboxKit", func() {
		out := apiSandbox(&sandbox.Sandbox{ID: "0123456789ab", Name: "box"})
		if out.Kit != nil || out.Name != "box" {
			t.Errorf("sandbox %+v", out)
		}
	})
	out2 := apiSandbox(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", Kit: &sandbox.KitSummary{
		Refs: []string{"docker.io/acme/kit:1"}, Phase: kits.PhaseInstall, Options: &sandbox.KitOptions{SkillsHostStore: path},
	}})
	if out2.Kit == nil || !slices.Equal(out2.Kit.Refs, []string{"docker.io/acme/kit:1"}) || deref(out2.Kit.Phase) != api.KitPhase(kits.PhaseInstall) {
		t.Errorf("kit summary %+v", out2.Kit)
	}
	rec.expect(t, "fillSystemInfoKits", func() {
		var info api.SystemInfo
		h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
		if info.KitCapabilities == nil || !slices.Equal(*info.KitCapabilities, kits.Claimed()) || deref(info.KitSpecVersion) != kits.SpecVersion {
			t.Errorf("system info kit fields %v %v", info.KitCapabilities, info.KitSpecVersion)
		}
	})
}
