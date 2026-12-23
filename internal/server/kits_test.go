package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// fakeKitManager adds the kit methods to the fake manager.
type fakeKitManager struct {
	*fakeManager

	kmu       sync.Mutex
	kits      []sandbox.KitInfo
	pulls     []string
	inspects  []sandbox.KitInspectRequest
	removes   []string
	inspectOK *sandbox.KitInspection
	kitErrs   map[string]error
}

func (h *harness) withKitManager() *fakeKitManager {
	m := &fakeKitManager{fakeManager: newFakeManager(), kitErrs: map[string]error{}}
	h.mgr = m.fakeManager
	h.srv.mgr = m
	return m
}

func (m *fakeKitManager) Kits() []sandbox.KitInfo {
	m.kmu.Lock()
	defer m.kmu.Unlock()
	return append([]sandbox.KitInfo(nil), m.kits...)
}

func (m *fakeKitManager) PullKit(_ context.Context, ref string) (*sandbox.Operation, error) {
	m.kmu.Lock()
	m.pulls = append(m.pulls, ref)
	err := m.kitErrs["PullKit"]
	m.kmu.Unlock()
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.newOp(sandbox.OpKitPull, ref, nil), nil
}

func (m *fakeKitManager) InspectKit(_ context.Context, req sandbox.KitInspectRequest) (*sandbox.KitInspection, error) {
	m.kmu.Lock()
	defer m.kmu.Unlock()
	m.inspects = append(m.inspects, req)
	if err := m.kitErrs["InspectKit"]; err != nil {
		return nil, err
	}
	if m.inspectOK != nil {
		return m.inspectOK, nil
	}
	return &sandbox.KitInspection{}, nil
}

func (m *fakeKitManager) RemoveKit(key string) error {
	m.kmu.Lock()
	defer m.kmu.Unlock()
	m.removes = append(m.removes, key)
	return m.kitErrs["RemoveKit"]
}

func testKit() sandbox.KitInfo {
	return sandbox.KitInfo{
		Template: &templates.Template{
			ID:       "0123456789ab",
			Ref:      "ghcr.io/acme/kit:1",
			Refs:     []string{"ghcr.io/acme/kit:1", "ghcr.io/acme/kit:latest"},
			Digest:   "sha256:0123456789ab" + strings.Repeat("0", 52),
			PulledAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
			Kit: &templates.KitInfo{
				Kind: spec.KindWorkload, DisplayName: "Acme kit", Version: "1.2.0", Description: "A kit",
				Author: "Acme", SourceURL: "https://example.com/kit", Licenses: []string{"MIT"},
				Capabilities: []string{"network-policy@2", "volume@1"}, LayerBytes: 4096,
				Indexes: map[string]string{"ghcr.io/acme/kit:1": "sha256:" + strings.Repeat("a", 64)},
			},
		},
		InUse: true,
	}
}

// scoped calls a handler directly with a principal scope.
func scoped(scope, method, path string, body any) (*httptest.ResponseRecorder, *http.Request) {
	var rd *strings.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	} else {
		rd = strings.NewReader("")
	}
	r := httptest.NewRequest(method, path, rd)
	r.Header.Set("Content-Type", "application/json")
	r = r.WithContext(withPrincipalScope(context.Background(), scope))
	return httptest.NewRecorder(), r
}

func decodeAPIError(t *testing.T, w *httptest.ResponseRecorder) api.Error {
	t.Helper()
	var e api.Error
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
		t.Fatalf("decode %s: %v", w.Body.String(), err)
	}
	return e
}

func TestKitsNeedKitManager(t *testing.T) {
	h := newHarness(t)
	h.expectError(http.StatusServiceUnavailable, "unavailable", "GET", "/v1/kits", nil)
	h.withFakeManager()
	for _, rt := range []stubRoute{
		{"GET", "/v1/kits", nil},
		{"POST", "/v1/kits/pull", map[string]any{"ref": "ghcr.io/acme/kit:1"}},
		{"POST", "/v1/kits/inspect", map[string]any{"kits": []any{map[string]any{"ref": "ghcr.io/acme/kit:1"}}}},
		{"DELETE", "/v1/kits/0123456789ab", nil},
	} {
		e := h.expectError(http.StatusNotImplemented, "not_implemented", rt.method, rt.path, rt.body)
		if strings.Contains(e.Message, "phase") {
			t.Errorf("%s %s: message %q", rt.method, rt.path, e.Message)
		}
	}
}

func TestListKits(t *testing.T) {
	h := newHarness(t)
	m := h.withKitManager()
	var empty api.KitList
	h.expect(http.StatusOK, "GET", "/v1/kits", nil, &empty)
	if empty.Items == nil || len(empty.Items) != 0 {
		t.Errorf("empty list = %+v", empty)
	}
	m.kits = []sandbox.KitInfo{testKit()}
	var list api.KitList
	h.expect(http.StatusOK, "GET", "/v1/kits", nil, &list)
	if len(list.Items) != 1 {
		t.Fatalf("items = %+v", list.Items)
	}
	k := list.Items[0]
	if k.Id != "0123456789ab" || k.Ref != "ghcr.io/acme/kit:1" || k.Digest != "sha256:"+strings.Repeat("a", 64) ||
		k.Kind != api.KitKindWorkload || k.SizeBytes != 4096 || !deref(k.InUse) || deref(k.DisplayName) != "Acme kit" ||
		deref(k.Version) != "1.2.0" || deref(k.Author) != "Acme" || deref(k.SourceUrl) != "https://example.com/kit" ||
		deref(k.Description) != "A kit" || len(deref(k.Licenses)) != 1 || len(deref(k.Refs)) != 2 ||
		len(k.Capabilities) != 2 || !k.PulledAt.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Errorf("kit = %+v", k)
	}
}

func TestPullKit(t *testing.T) {
	h := newHarness(t)
	m := h.withKitManager()

	var op api.Operation
	h.expect(http.StatusAccepted, "POST", "/v1/kits/pull", map[string]any{"ref": " ghcr.io/acme/kit:1 "}, &op)
	if op.Kind != api.OperationKind(sandbox.OpKitPull) || deref(op.Target) != "ghcr.io/acme/kit:1" {
		t.Errorf("operation = %+v", op)
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/kits/pull", map[string]any{"ref": ""})
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/kits/pull", map[string]any{"ref": "x", "other": 1})

	// A local request with no token has the admin scope: a layout works.
	h.expect(http.StatusAccepted, "POST", "/v1/kits/pull", map[string]any{"ref": "oci-layout:/srv/kits/a:1"}, nil)

	// A run token can pull only registry references.
	for _, scope := range []string{"run", "read"} {
		w, r := scoped(scope, "POST", "/v1/kits/pull", map[string]any{"ref": "oci-layout:/srv/kits/a:1"})
		h.srv.PullKit(w, r, api.PullKitParams{})
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s: status %d, body %s", scope, w.Code, w.Body)
		}
		e := decodeAPIError(t, w)
		if deref(e.Reason) != "insufficient_scope" || e.Message != fmt.Sprintf("this request needs the admin scope; the token has the %s scope", scope) {
			t.Errorf("%s: error %+v", scope, e)
		}
	}
	w, r := scoped("run", "POST", "/v1/kits/pull", map[string]any{"ref": "ghcr.io/acme/kit:2"})
	h.srv.PullKit(w, r, api.PullKitParams{})
	if w.Code != http.StatusAccepted {
		t.Errorf("run token, registry reference: status %d, body %s", w.Code, w.Body)
	}
	if got := strings.Join(m.pulls, ","); got != "ghcr.io/acme/kit:1,oci-layout:/srv/kits/a:1,ghcr.io/acme/kit:2" {
		t.Errorf("pulls = %s", got)
	}

	// A manager error keeps its code and its reason.
	m.kitErrs["PullKit"] = &sandbox.Error{Code: sandbox.CodeInvalid, Message: "the kit is a folder", Reason: sandbox.ReasonKitInvalid}
	e := h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/kits/pull", map[string]any{"ref": "./kit"})
	if deref(e.Reason) != "kit_invalid" {
		t.Errorf("error = %+v", e)
	}
}

func TestInspectKit(t *testing.T) {
	h := newHarness(t)
	m := h.withKitManager()
	m.inspectOK = &sandbox.KitInspection{
		Kits: []sandbox.KitInfo{testKit()},
		Capabilities: []kits.PlanCapability{
			{Type: "network-policy@2", Name: "net", Kit: "ghcr.io/acme/kit:1", Claimed: true, Selected: true},
			{Type: "port@1", Kit: "ghcr.io/acme/kit:1", Optional: true, Group: "web", Message: "the user turned it off"},
		},
		Surface:   spec.Surface{NetworkRuntimeAllow: []string{"api.example.com:443"}},
		Widenings: []kits.Widening{{Kind: "network.runtime.allow", Type: "network-policy@2", Detail: "api.example.com:443", Warning: ""}},
		Warnings:  []string{"a warning"},
	}
	body := map[string]any{
		"kits":                []any{map[string]any{"ref": "ghcr.io/acme/kit:1", "args": map[string]string{"token": "abc"}}},
		"reject_capabilities": []string{"port@1"},
	}
	var ins api.KitInspection
	h.expect(http.StatusOK, "POST", "/v1/kits/inspect", body, &ins)
	if len(ins.Kits) != 1 || len(ins.Capabilities) != 2 || len(ins.Widenings) != 1 || ins.Unsupported != nil || len(deref(ins.Warnings)) != 1 {
		t.Fatalf("inspection = %+v", ins)
	}
	c0, c1 := ins.Capabilities[0], ins.Capabilities[1]
	if c0.Decision == nil || !c0.Decision.Accepted || deref(c0.Name) != "net" || !c0.Claimed {
		t.Errorf("capability 0 = %+v", c0)
	}
	if c1.Decision == nil || c1.Decision.Accepted || deref(c1.Decision.Message) != "the user turned it off" || !deref(c1.Optional) || deref(c1.Group) != "web" {
		t.Errorf("capability 1 = %+v", c1)
	}
	allow, _ := ins.Surface["networkRuntimeAllow"].([]any)
	if len(allow) != 1 || allow[0] != "api.example.com:443" {
		t.Errorf("surface = %v", ins.Surface)
	}
	req := m.inspects[0]
	if !req.Remote || len(req.Kits) != 1 || req.Kits[0].Args["token"] != "abc" || len(req.RejectCapabilities) != 1 {
		t.Errorf("request = %+v", req)
	}

	// An empty surface is an empty object.
	m.inspectOK = &sandbox.KitInspection{Unsupported: []string{"kvm@1"},
		Capabilities: []kits.PlanCapability{{Type: "kvm@1"}}}
	var raw map[string]any
	h.expect(http.StatusOK, "POST", "/v1/kits/inspect", body, &raw)
	if s, ok := raw["surface"].(map[string]any); !ok || len(s) != 0 {
		t.Errorf("surface = %v", raw["surface"])
	}
	if raw["widenings"] == nil || raw["kits"] == nil {
		t.Errorf("answer = %v", raw)
	}
	caps, _ := raw["capabilities"].([]any)
	if len(caps) != 1 || caps[0].(map[string]any)["decision"] != nil {
		t.Errorf("an inspection with unsupported types has decisions: %v", caps)
	}

	// The scope decides whether the daemon reads a kit from its registry.
	for scope, remote := range map[string]bool{"read": false, "run": true, "admin": true} {
		w, r := scoped(scope, "POST", "/v1/kits/inspect", body)
		h.srv.InspectKit(w, r, api.InspectKitParams{})
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d, body %s", scope, w.Code, w.Body)
		}
		if got := m.inspects[len(m.inspects)-1].Remote; got != remote {
			t.Errorf("%s: Remote = %v, want %v", scope, got, remote)
		}
	}
	layout := map[string]any{"kits": []any{map[string]any{"ref": "ghcr.io/acme/kit:1"}, map[string]any{"ref": "oci-layout:/srv/kit"}}}
	w, r := scoped("run", "POST", "/v1/kits/inspect", layout)
	h.srv.InspectKit(w, r, api.InspectKitParams{})
	if w.Code != http.StatusForbidden || deref(decodeAPIError(t, w).Reason) != "insufficient_scope" {
		t.Errorf("run token, layout: status %d, body %s", w.Code, w.Body)
	}
	n := len(m.inspects)
	h.expect(http.StatusOK, "POST", "/v1/kits/inspect", layout, nil)
	if len(m.inspects) != n+1 {
		t.Error("an admin inspection of a layout did not reach the manager")
	}

	// Bad bodies.
	tooMany := make([]any, kits.MaxKits+1)
	for i := range tooMany {
		tooMany[i] = map[string]any{"ref": fmt.Sprintf("ghcr.io/acme/kit%d:1", i)}
	}
	rejects := make([]string, maxInspectRejects+1)
	for i := range rejects {
		rejects[i] = "port@1"
	}
	args := map[string]string{}
	for i := range maxKitArgs + 1 {
		args[fmt.Sprintf("a%d", i)] = "v"
	}
	for name, b := range map[string]any{
		"no kits":     map[string]any{"kits": []any{}},
		"no field":    map[string]any{},
		"empty ref":   map[string]any{"kits": []any{map[string]any{"ref": " "}}},
		"many kits":   map[string]any{"kits": tooMany},
		"many reject": map[string]any{"kits": []any{map[string]any{"ref": "a/b:1"}}, "reject_capabilities": rejects},
		"many args":   map[string]any{"kits": []any{map[string]any{"ref": "a/b:1", "args": args}}},
	} {
		if e := h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/kits/inspect", b); e.Message == "" {
			t.Errorf("%s: no message", name)
		}
	}
	secret := strings.Repeat("s3cr3t", 700)
	e := h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/kits/inspect",
		map[string]any{"kits": []any{map[string]any{"ref": "a/b:1", "args": map[string]string{"token": secret}}}})
	if strings.Contains(e.Message, "s3cr3t") {
		t.Errorf("the error repeats an argument value: %s", e.Message)
	}

	// A manager error keeps its code and its reason.
	m.kitErrs["InspectKit"] = &sandbox.Error{Code: sandbox.CodeNotFound, Message: "the kit is not on the host", Hint: "Pull the kit first"}
	h.expectError(http.StatusNotFound, "not_found", "POST", "/v1/kits/inspect", body)
	m.kitErrs["InspectKit"] = &sandbox.Error{Code: sandbox.CodeInvalid, Message: "too large", Reason: sandbox.ReasonKitTooLarge}
	if e := h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/kits/inspect", body); deref(e.Reason) != "kit_too_large" {
		t.Errorf("error = %+v", e)
	}
}

func TestRemoveKit(t *testing.T) {
	h := newHarness(t)
	m := h.withKitManager()
	h.expect(http.StatusNoContent, "DELETE", "/v1/kits/0123456789ab", nil, nil)
	m.kitErrs["RemoveKit"] = &sandbox.Error{Code: sandbox.CodeConflict, Message: "the kit is in use", Hint: "sandpit rm box"}
	if e := h.expectError(http.StatusConflict, "conflict", "DELETE", "/v1/kits/0123456789ab", nil); deref(e.Hint) != "sandpit rm box" {
		t.Errorf("error = %+v", e)
	}
	m.kitErrs["RemoveKit"] = &sandbox.Error{Code: sandbox.CodeNotFound, Message: "no kit"}
	h.expectError(http.StatusNotFound, "not_found", "DELETE", "/v1/kits/nosuch", nil)
	m.kitErrs["RemoveKit"] = errors.New("disk error")
	h.expectError(http.StatusInternalServerError, "internal", "DELETE", "/v1/kits/x", nil)
	if strings.Join(m.removes, ",") != "0123456789ab,0123456789ab,nosuch,x" {
		t.Errorf("removes = %v", m.removes)
	}
}
