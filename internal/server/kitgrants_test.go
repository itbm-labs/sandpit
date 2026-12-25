package server

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/opencontainers/go-digest"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestKitGrantsHooks(t *testing.T) {
	rec := recordHooks(t)
	h := newHarness(t)
	// The answer of an unknown approval is as before.
	rec.expect(t, "answerKitApproval", func() {
		h.expectError(http.StatusNotFound, "not_found", "POST", "/v1/approvals/nope",
			map[string]any{"decision": "allow", "scope": "sandbox"})
	})
	rec.expect(t, "fillApprovalKit", func() {
		a := apiApproval(approvals.Pending{ID: "a1", Host: "example.com", Port: 443})
		if a.Kit != nil || a.Id != "a1" {
			t.Errorf("approval %+v", a)
		}
	})
}

// withGrantStore gives the server a grant store in a new folder.
func withGrantStore(store **kits.GrantStore) harnessOpt {
	return func(o *Options) {
		*store = kits.NewGrantStore(filepath.Join(o.Paths.ConfigDir, "kit-grants.json"))
		o.KitGrants = *store
	}
}

// testKitGrant returns a grant for ref with the surface s.
func testKitGrant(t *testing.T, ref string, s spec.Surface) kits.Grant {
	t.Helper()
	id, err := kits.IdentityOf([]string{ref})
	if err != nil {
		t.Fatal(err)
	}
	return kits.Grant{
		ID:         id.ID(),
		Identity:   id.String(),
		Kits:       []kits.GrantKit{{Reference: ref, Digest: digest.FromString(ref).String()}},
		Surface:    s,
		Rejected:   []string{"port@1"},
		ApprovedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
}

func TestKitGrantList(t *testing.T) {
	var store *kits.GrantStore
	h := newHarness(t, withGrantStore(&store))
	var list api.KitGrantList
	h.expect(http.StatusOK, "GET", "/v1/kits/grants", nil, &list)
	if list.Items == nil || len(list.Items) != 0 {
		t.Errorf("empty list %+v", list)
	}

	g := testKitGrant(t, "example.com/kits/agent:1", spec.Surface{NetworkRuntimeAllow: []string{"api.example.com"}, Privileged: true})
	if _, err := store.Put(g); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(testKitGrant(t, "example.com/kits/tools:1", spec.Surface{})); err != nil {
		t.Fatal(err)
	}
	h.expect(http.StatusOK, "GET", "/v1/kits/grants", nil, &list)
	if len(list.Items) != 2 {
		t.Fatalf("list %+v", list)
	}
	got := list.Items[0]
	if got.Id != g.ID || got.Identity != "example.com/kits/agent@"+g.Kits[0].Digest || !got.ApprovedAt.Equal(g.ApprovedAt) {
		t.Errorf("grant %+v", got)
	}
	if got.Rejected == nil || !slices.Equal(*got.Rejected, []string{"port@1"}) {
		t.Errorf("rejected %v", got.Rejected)
	}
	hosts, _ := got.Surface["networkRuntimeAllow"].([]any)
	if len(hosts) != 1 || hosts[0] != "api.example.com" || got.Surface["privileged"] != true {
		t.Errorf("surface %+v", got.Surface)
	}

	// A grant file that is not valid gives a conflict.
	if err := os.WriteFile(store.Path(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := h.expectError(http.StatusConflict, "conflict", "GET", "/v1/kits/grants", nil)
	if e.Hint == nil || !strings.Contains(*e.Hint, "Remove the kit grant file") {
		t.Errorf("error %+v", e)
	}
}

func TestKitGrantDelete(t *testing.T) {
	var store *kits.GrantStore
	h := newHarness(t, withGrantStore(&store))
	g := testKitGrant(t, "example.com/kits/agent:1", spec.Surface{})
	if _, err := store.Put(g); err != nil {
		t.Fatal(err)
	}
	h.expect(http.StatusNoContent, "DELETE", "/v1/kits/grants/"+g.ID, nil, nil)
	if list, _ := store.List(); len(list) != 0 {
		t.Errorf("store after delete %+v", list)
	}
	h.expectError(http.StatusNotFound, "not_found", "DELETE", "/v1/kits/grants/"+g.ID, nil)
	for _, id := range []string{"nope", "0123456789AB", "0123456789abc", "%2e%2e"} {
		h.expectError(http.StatusBadRequest, "invalid_argument", "DELETE", "/v1/kits/grants/"+id, nil)
	}
}

func TestKitGrantNoStore(t *testing.T) {
	h := newHarness(t)
	h.expectError(http.StatusServiceUnavailable, "unavailable", "GET", "/v1/kits/grants", nil)
	h.expectError(http.StatusServiceUnavailable, "unavailable", "DELETE", "/v1/kits/grants/0123456789ab", nil)
	// No manager: 503 as for the other manager endpoints.
	h.expectError(http.StatusServiceUnavailable, "unavailable", "PUT", "/v1/kits/grants",
		map[string]any{"kits": []any{map[string]any{"ref": "example.com/kits/agent:1"}}})
	// A manager without kit grants: 501.
	h.withFakeManager()
	h.expectError(http.StatusNotImplemented, "not_implemented", "PUT", "/v1/kits/grants",
		map[string]any{"kits": []any{map[string]any{"ref": "example.com/kits/agent:1"}}})
}

// grantManager is a fake manager that stores kit grants.
type grantManager struct {
	*fakeManager
	mu   sync.Mutex
	reqs []sandbox.KitGrantRequest
	err  error
}

func (g *grantManager) PutKitGrant(_ context.Context, req sandbox.KitGrantRequest) (*kits.Grant, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.reqs = append(g.reqs, req)
	if g.err != nil {
		return nil, g.err
	}
	refs := make([]string, len(req.Kits))
	for i, k := range req.Kits {
		refs[i] = k.Ref
	}
	id, err := kits.IdentityOf(refs)
	if err != nil {
		return nil, err
	}
	out := kits.Grant{ID: id.ID(), Identity: id.String(), Rejected: req.Reject, ApprovedAt: time.Unix(1700000000, 0).UTC()}
	for _, r := range refs {
		out.Kits = append(out.Kits, kits.GrantKit{Reference: r, Digest: digest.FromString(r).String()})
	}
	return &out, nil
}

func (g *grantManager) last() sandbox.KitGrantRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.reqs[len(g.reqs)-1]
}

func TestPutKitGrantHandler(t *testing.T) {
	h := newHarness(t)
	gm := &grantManager{fakeManager: newFakeManager()}
	h.srv.mgr = gm

	var g api.KitGrant
	h.expect(http.StatusOK, "PUT", "/v1/kits/grants", map[string]any{
		"kits": []any{
			map[string]any{"ref": "example.com/kits/agent:1", "args": map[string]any{"token": "s3cretvalue"}},
			map[string]any{"ref": "example.com/kits/tools:1"},
		},
		"reject_capabilities": []any{"port@1"},
		"accept":              []any{},
	}, &g)
	req := gm.last()
	if len(req.Kits) != 2 || req.Kits[0].Args["token"] != "s3cretvalue" || req.Kits[1].Args != nil {
		t.Errorf("kits %+v", req.Kits)
	}
	if !slices.Equal(req.Reject, []string{"port@1"}) || req.Accept == nil || len(req.Accept) != 0 {
		t.Errorf("request %+v", req)
	}
	if !strings.HasPrefix(g.Identity, "example.com/kits/agent@sha256:") || g.Rejected == nil || g.Surface == nil {
		t.Errorf("grant %+v", g)
	}
	if strings.Contains(h.logs.String(), "s3cretvalue") {
		t.Error("the log has an argument value")
	}

	// Without accept, the manager gets no check.
	h.expect(http.StatusOK, "PUT", "/v1/kits/grants", map[string]any{
		"kits": []any{map[string]any{"ref": "example.com/kits/agent:1"}},
	}, nil)
	if req := gm.last(); req.Accept != nil || req.Reject != nil {
		t.Errorf("request %+v", req)
	}

	many := make([]any, kits.MaxKits+1)
	for i := range many {
		many[i] = map[string]any{"ref": "example.com/kits/agent:1"}
	}
	for name, body := range map[string]any{
		"no kits":       map[string]any{"kits": []any{}},
		"too many kits": map[string]any{"kits": many},
		"too many rejects": map[string]any{"kits": []any{map[string]any{"ref": "example.com/kits/agent:1"}},
			"reject_capabilities": make([]string, kits.MaxRejects+1)},
	} {
		e := h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/kits/grants", body)
		if e.Reason == nil || *e.Reason != sandbox.ReasonKitInvalid {
			t.Errorf("%s: error %+v", name, e)
		}
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/kits/grants", map[string]any{"kit": "x"})

	// The errors of the manager keep their code and reason.
	gm.err = &sandbox.Error{Code: sandbox.CodeConflict, Message: "the kits need capability types that are not in the accept list: port@1"}
	e := h.expectError(http.StatusConflict, "conflict", "PUT", "/v1/kits/grants",
		map[string]any{"kits": []any{map[string]any{"ref": "example.com/kits/agent:1"}}, "accept": []any{"volume@1"}})
	if !strings.Contains(e.Message, "port@1") {
		t.Errorf("error %+v", e)
	}
	gm.err = &sandbox.Error{Code: sandbox.CodeInvalid, Reason: sandbox.ReasonKitInvalid, Message: "the kit reference is not valid"}
	e = h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/kits/grants",
		map[string]any{"kits": []any{map[string]any{"ref": "example.com/kits/agent:1"}}})
	if e.Reason == nil || *e.Reason != sandbox.ReasonKitInvalid {
		t.Errorf("error %+v", e)
	}
}

// askKit asks a kit approval for the sandbox sb1 through the approvals
// manager of the harness.
func (h *harness) askKit(ctx context.Context) chan kitAnswer {
	ch := make(chan kitAnswer, 1)
	go func() {
		a, err := h.appr.AskKit(ctx, approvals.Request{
			Sandbox: "sb1",
			Kit: &approvals.KitRequest{
				Identity:    "example.com/kits/agent@sha256:" + strings.Repeat("a", 64),
				DisplayName: "Agent\x1b[2J",
				Refs:        []string{"example.com/kits/agent:1"},
				Widenings: []approvals.KitWidening{
					{Kind: "network.runtime.allow", Type: "network-policy@2", Detail: "secret-host.example.com"},
					{Kind: "privileged", Type: "privileged@1", Detail: "requests privileged execution", Warning: "Privileged."},
				},
				Optional: []approvals.KitCapability{{Type: "port@1", Name: "http", Kit: "example.com/kits/agent:1"}},
				Retained: []approvals.KitVolume{{Name: "vol-1", Path: "/data\x1b[2J", UsedBytes: 5}, {Name: "vol-2", Path: "/cache", UsedBytes: -1}},
			},
		})
		ch <- kitAnswer{a, err}
	}()
	return ch
}

type kitAnswer struct {
	answer approvals.KitAnswer
	err    error
}

func recvKitAnswer(t *testing.T, ch chan kitAnswer) kitAnswer {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(30 * time.Second):
		t.Fatal("AskKit did not return")
		return kitAnswer{}
	}
}

func TestKitApprovals(t *testing.T) {
	h := newHarness(t)
	ch := h.askKit(context.Background())
	p := h.waitApprovals(1)[0]
	if p.Kind == nil || *p.Kind != api.ApprovalKindKit || p.Sandbox != "sb1" || p.Host != "" || p.Port != 0 || p.Kit == nil {
		t.Fatalf("approval %+v", p)
	}
	k := p.Kit
	if !strings.HasPrefix(k.Identity, "example.com/kits/agent@sha256:") || deref(k.DisplayName) != "Agent?[2J" {
		t.Errorf("kit %+v", k)
	}
	if k.Refs == nil || !slices.Equal(*k.Refs, []string{"example.com/kits/agent:1"}) || len(k.Widenings) != 2 {
		t.Errorf("kit %+v", k)
	}
	if w := k.Widenings[0]; w.Kind != "network.runtime.allow" || w.Type != "network-policy@2" || deref(w.Detail) != "secret-host.example.com" || w.Warning != nil {
		t.Errorf("widening %+v", w)
	}
	if deref(k.Widenings[1].Warning) != "Privileged." {
		t.Errorf("widening %+v", k.Widenings[1])
	}
	if k.Optional == nil || len(*k.Optional) != 1 {
		t.Fatalf("optional %+v", k.Optional)
	}
	if o := (*k.Optional)[0]; o.Type != "port@1" || deref(o.Name) != "http" || !o.Claimed || o.Optional == nil || !*o.Optional {
		t.Errorf("optional %+v", o)
	}
	if p.Warning == nil || !strings.Contains(*p.Warning, "more permissions") || !strings.Contains(*p.Warning, "kept volumes") {
		t.Errorf("warning %v", p.Warning)
	}
	if k.RetainedVolumes == nil || len(*k.RetainedVolumes) != 2 {
		t.Fatalf("kept volumes %+v", k.RetainedVolumes)
	}
	if v := (*k.RetainedVolumes)[0]; v.Name != "vol-1" || v.Path != "/data?[2J" || v.UsedBytes == nil || *v.UsedBytes != 5 {
		t.Errorf("kept volume %+v", v)
	}
	if v := (*k.RetainedVolumes)[1]; v.Name != "vol-2" || v.Path != "/cache" || v.UsedBytes != nil {
		t.Errorf("kept volume %+v", v)
	}

	path := "/v1/approvals/" + p.Id
	for _, tc := range []struct {
		body any
		want string
	}{
		{map[string]any{"decision": "allow", "scope": "sandbox"}, "takes the scope once or always"},
		{map[string]any{"decision": "maybe"}, "decision must be allow or deny"},
		{map[string]any{"decision": "allow", "scope": "never"}, "scope must be"},
		{map[string]any{"decision": "deny", "scope": "always"}, "scope must be once"},
		{map[string]any{"decision": "deny", "reject": []any{"port@1"}}, "only an allow"},
		{map[string]any{"decision": "allow", "reject": []any{"privileged@1"}}, "not the type of an optional capability"},
		{map[string]any{"decision": "allow", "reject": make([]string, approvals.MaxKitOptional+1)}, "limit"},
	} {
		e := h.expectError(http.StatusBadRequest, "invalid_argument", "POST", path, tc.body)
		if !strings.Contains(e.Message, tc.want) {
			t.Errorf("answer %v: error %q, want %q", tc.body, e.Message, tc.want)
		}
	}

	var answered api.Approval
	h.expect(http.StatusOK, "POST", path, map[string]any{"decision": "allow", "scope": "always", "reject": []any{"com.docker.sandbox/port@1"}}, &answered)
	if answered.State != api.ApprovalStateAllowed || answered.Kit == nil {
		t.Errorf("answered %+v", answered)
	}
	out := recvKitAnswer(t, ch)
	if out.err != nil || out.answer.Decision != policy.Allow || out.answer.Scope != approvals.ScopeAlways || !slices.Equal(out.answer.Reject, []string{"port@1"}) {
		t.Errorf("result %+v", out)
	}
	if strings.Contains(h.logs.String(), "secret-host") {
		t.Error("the log has a widening")
	}
	h.expectError(http.StatusNotFound, "not_found", "POST", path, map[string]any{"decision": "allow"})

	// A deny ends the request with a deny.
	ch = h.askKit(context.Background())
	p = h.waitApprovals(1)[0]
	h.expect(http.StatusOK, "POST", "/v1/approvals/"+p.Id, map[string]any{"decision": "deny"}, nil)
	if out := recvKitAnswer(t, ch); out.answer.Decision != policy.Deny || out.answer.Reject != nil {
		t.Errorf("result %+v", out)
	}
}

// A reject list is valid for a kit approval only.
func TestRejectOnOtherApprovals(t *testing.T) {
	h := newHarness(t)
	ch := h.askBrowser(context.Background(), "https://github.com/login/device?code=1", false)
	p := h.waitApprovals(1)[0]
	e := h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/approvals/"+p.Id,
		map[string]any{"decision": "allow", "reject": []any{"port@1"}})
	if !strings.Contains(e.Message, "only a kit approval") {
		t.Errorf("error %+v", e)
	}
	// An empty list changes nothing.
	h.expect(http.StatusOK, "POST", "/v1/approvals/"+p.Id, map[string]any{"decision": "allow", "reject": []any{}}, nil)
	if out := recvBrowserAnswer(t, ch); !out.allow {
		t.Errorf("result %+v", out)
	}
	// An unknown approval with a reject list is not found.
	h.expectError(http.StatusNotFound, "not_found", "POST", "/v1/approvals/nope",
		map[string]any{"decision": "allow", "reject": []any{"port@1"}})
}

func TestValidGrantID(t *testing.T) {
	for id, want := range map[string]bool{
		"0123456789ab":  true,
		"0123456789AB":  false,
		"0123456789a":   false,
		"0123456789abc": false,
		"0123456789ag":  false,
		"":              false,
	} {
		if got := validGrantID(id); got != want {
			t.Errorf("validGrantID(%q) = %v", id, got)
		}
	}
}
