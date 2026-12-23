package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/resolve"
	"github.com/docker/sandbox-kit-spec/v3/spec"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/opencontainers/go-digest"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/templates"
)

const grantTestRef = "example.com/kits/agent:1"

// withKitGrants gives the manager a grant store in the config folder.
func withKitGrants(te *testEnv, o *Options) {
	o.KitGrants = kits.NewGrantStore(filepath.Join(te.paths.ConfigDir, "kit-grants.json"))
}

// writeGrantKitLayout writes an OCI layout with a workload kit that asks
// for no capability, under the tag "1.0". It returns the kit reference.
// Such a kit needs no claimed type.
func writeGrantKitLayout(t *testing.T) string {
	t.Helper()
	desc, err := json.Marshal(&spec.Descriptor{SchemaVersion: spec.SchemaVersion, Kind: spec.KindWorkload,
		DisplayName: "Grant test", Provides: []string{"agent@1.0.0"}})
	if err != nil {
		t.Fatal(err)
	}
	img, ok := mutate.Annotations(testImage(t, nil, "/"), map[string]string{spec.AnnotationDescriptor: string(desc)}).(v1.Image)
	if !ok {
		t.Fatal("the annotated image is not an image")
	}
	dir := filepath.Join(t.TempDir(), "grantkit")
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	if err := lp.AppendImage(img, layout.WithAnnotations(map[string]string{"org.opencontainers.image.ref.name": "1.0"})); err != nil {
		t.Fatal(err)
	}
	return kits.PrefixLayout + dir + ":1.0"
}

// wantSandboxError fails the test when err is not an *Error with the code
// and the reason.
func wantSandboxError(t *testing.T, err error, code, reason string) *Error {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("error %v (%T) is not an *Error", err, err)
	}
	if e.Code != code || e.Reason != reason {
		t.Fatalf("error %+v; want code %s and reason %q", e, code, reason)
	}
	return e
}

func TestPutKitGrant(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := writeGrantKitLayout(t)
	ctx := context.Background()

	g, err := te.m.PutKitGrant(ctx, KitGrantRequest{Kits: []kits.RefArgs{{Ref: ref}}, Accept: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	id, err := kits.IdentityOf([]string{ref})
	if err != nil {
		t.Fatal(err)
	}
	if g.ID != id.ID() || g.Identity != id.String() || len(g.Kits) != 1 || !strings.HasPrefix(g.Kits[0].Digest, "sha256:") {
		t.Errorf("grant %+v", g)
	}
	list, err := te.mi.kitGrants.List()
	if err != nil || len(list) != 1 || list[0].ID != g.ID {
		t.Fatalf("store = %+v, %v", list, err)
	}
	// The same kits again replace the grant.
	if _, err := te.m.PutKitGrant(ctx, KitGrantRequest{Kits: []kits.RefArgs{{Ref: ref}}, Reject: []string{"port@1"}}); err != nil {
		t.Fatal(err)
	}
	if list, _ := te.mi.kitGrants.List(); len(list) != 1 || !slices.Equal(list[0].Rejected, []string{"port@1"}) {
		t.Errorf("store after a second put %+v", list)
	}

	tests := []struct {
		name   string
		req    KitGrantRequest
		code   string
		reason string
		hint   string
	}{
		{"no kit", KitGrantRequest{}, CodeInvalid, ReasonKitInvalid, ""},
		{"bad reference", KitGrantRequest{Kits: []kits.RefArgs{{Ref: "Not Valid!"}}}, CodeInvalid, ReasonKitInvalid, ""},
		{"folder", KitGrantRequest{Kits: []kits.RefArgs{{Ref: "./kit"}}}, CodeInvalid, ReasonKitInvalid, ""},
		// The kit store (kitSource) gives the registry kits, and it does
		// not have this one.
		{"registry kit", KitGrantRequest{Kits: []kits.RefArgs{{Ref: grantTestRef}}}, CodeNotFound, "", "sandpit kit pull"},
		{"bad reject", KitGrantRequest{Kits: []kits.RefArgs{{Ref: ref}}, Reject: []string{"NOT A TYPE"}}, CodeInvalid, ReasonKitInvalid, ""},
		{"bad accept", KitGrantRequest{Kits: []kits.RefArgs{{Ref: ref}}, Accept: []string{"NOT A TYPE"}}, CodeInvalid, ReasonKitInvalid, ""},
		{"long accept", KitGrantRequest{Kits: []kits.RefArgs{{Ref: ref}}, Accept: make([]string, maxAcceptTypes+1)}, CodeInvalid, ReasonKitInvalid, ""},
		{"missing layout", KitGrantRequest{Kits: []kits.RefArgs{{Ref: kits.PrefixLayout + filepath.Join(t.TempDir(), "none")}}}, CodeInvalid, ReasonKitInvalid, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := te.m.PutKitGrant(ctx, tc.req)
			e := wantSandboxError(t, err, tc.code, tc.reason)
			if !strings.Contains(e.Hint, tc.hint) {
				t.Errorf("hint %q does not contain %q", e.Hint, tc.hint)
			}
		})
	}

	// A grant file that is not valid gives a conflict.
	if err := os.WriteFile(te.mi.kitGrants.Path(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = te.m.PutKitGrant(ctx, KitGrantRequest{Kits: []kits.RefArgs{{Ref: ref}}})
	wantSandboxError(t, err, CodeConflict, "")
}

// TestPutKitGrantKitEnv checks that a grant and an inspection expand the
// kit.env references of the runtime variables, as a create does. HOME is
// the home folder of the agent user when no kit asks for sbx@1.
func TestPutKitGrantKitEnv(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ctx := context.Background()
	lc, err := spec.CapabilityWithConfig(kitCap(t, "lifecycle@1", false),
		spec.Lifecycle{Files: []spec.File{{Path: "${{ kit.env.HOME }}/.config/kit-env", Content: "x"}}})
	if err != nil {
		t.Fatal(err)
	}
	desc, err := json.Marshal(&spec.Descriptor{SchemaVersion: spec.SchemaVersion, Kind: spec.KindWorkload,
		DisplayName: "Env test", Provides: []string{"agent@1.0.0"}, Capabilities: []spec.Capability{*lc}})
	if err != nil {
		t.Fatal(err)
	}
	ref := writeKitLayout(t, string(desc))
	if _, err := te.m.PutKitGrant(ctx, KitGrantRequest{Kits: []kits.RefArgs{{Ref: ref}}}); err != nil {
		t.Fatalf("grant: %v", err)
	}
	if _, err := te.m.InspectKit(ctx, KitInspectRequest{Kits: []kits.RefArgs{{Ref: ref}}, Remote: true}); err != nil {
		t.Fatalf("inspect: %v", err)
	}
	if got := kitPlanEnv(nil, kits.Workload{}); !maps.Equal(got, map[string]string{"HOME": agentHome}) {
		t.Errorf("plan environment with no sbx@1: %v", got)
	}
	sel, err := kits.NewSelector(nil)
	if err != nil {
		t.Fatal(err)
	}
	sel.Claimed[spec.CapabilitySbx] = true
	want := map[string]string{"IS_SANDBOX": "1", "SANDBOX_NAME": "", "SANDBOX_ID": "", "WORKSPACE_DIR": "/home/sbxagent/project"}
	if got := kitPlanEnv(sel, kits.Workload{Sbx: true, WorkingDir: "/home/sbxagent/project"}); !maps.Equal(got, want) {
		t.Errorf("plan environment with sbx@1: %v, want %v", got, want)
	}
}

func TestPutKitGrantNoStore(t *testing.T) {
	te := newTestEnv(t)
	_, err := te.m.PutKitGrant(context.Background(), KitGrantRequest{Kits: []kits.RefArgs{{Ref: grantTestRef}}})
	wantSandboxError(t, err, CodeUnavailable, "")
}

func TestMissingTypes(t *testing.T) {
	ws := []kits.Widening{{Type: "port@1"}, {Type: "network-policy@2"}, {Type: "port@1"}, {Type: ""}}
	accept, err := acceptTypes([]string{"com.docker.sandbox/network-policy@2", " volume@1 "})
	if err != nil {
		t.Fatal(err)
	}
	if got := missingTypes(ws, accept); !slices.Equal(got, []string{"port@1"}) {
		t.Errorf("missing %q", got)
	}
	if got := missingTypes(ws, map[string]bool{}); !slices.Equal(got, []string{"network-policy@2", "port@1"}) {
		t.Errorf("missing with an empty list %q", got)
	}
}

// grantComposition makes a composition of the kit grantTestRef by hand,
// with the surface s and the digest of version. It has no capability
// request, so its plan needs no claimed type.
func grantComposition(s spec.Surface, version string) *kits.Composition {
	desc := &spec.Descriptor{SchemaVersion: spec.SchemaVersion, Kind: spec.KindWorkload, DisplayName: "Agent \x1b[31mkit", Provides: []string{"agent@1.0.0"}}
	return &kits.Composition{
		Refs:       []kits.RefArgs{{Ref: grantTestRef}},
		Kits:       []*resolve.Unit{{Reference: grantTestRef, Digest: digest.FromString(version).String(), Descriptor: desc}},
		Descriptor: desc,
		Surface:    s,
	}
}

func grantSurface() spec.Surface {
	return spec.Surface{
		NetworkRuntimeAllow: []string{"api.example.com", "secret-host.example.com"},
		Ports:               []string{"8080/tcp"},
	}
}

// fakeKitAsker records the kit requests and gives fixed answers.
type fakeKitAsker struct {
	mu     sync.Mutex
	reqs   []approvals.Request
	answer approvals.KitAnswer
	err    error
}

func (f *fakeKitAsker) ask(_ context.Context, req approvals.Request) (approvals.KitAnswer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, req)
	return f.answer, f.err
}

func (f *fakeKitAsker) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

func enableApprovals(te *testEnv) {
	te.setSettings(func(s *config.Settings) { s.Approvals.Enabled = true })
}

func TestApproveKits(t *testing.T) {
	ctx := context.Background()
	c := grantComposition(grantSurface(), "v1")

	t.Run("approvals off", func(t *testing.T) {
		te := newTestEnv(t, withKitGrants)
		asker := &fakeKitAsker{answer: approvals.KitAnswer{Decision: policy.Allow, Scope: approvals.ScopeOnce}}
		te.mi.askKit = asker.ask
		_, err := te.mi.approveKits(ctx, "box", c, nil)
		e := wantSandboxError(t, err, CodeForbidden, ReasonKitApprovalRequired)
		if !strings.Contains(e.Hint, "sandpit kit grant "+grantTestRef) || !strings.Contains(e.Message, "3 permissions") {
			t.Errorf("error %+v", e)
		}
		if strings.Contains(e.Message+e.Hint, "secret-host") {
			t.Error("the error shows a widening")
		}
		if asker.count() != 0 {
			t.Error("the manager asks while approvals are off")
		}
	})

	t.Run("no asker", func(t *testing.T) {
		te := newTestEnv(t, withKitGrants)
		enableApprovals(te)
		_, err := te.mi.approveKits(ctx, "box", c, nil)
		wantSandboxError(t, err, CodeForbidden, ReasonKitApprovalRequired)
	})

	t.Run("organisation turns approvals off", func(t *testing.T) {
		for _, org := range []*policy.Org{
			{State: policy.OrgActive, Approvals: policy.OrgApprovalsOff},
			{State: policy.OrgExpired},
		} {
			te := newTestEnv(t, withKitGrants)
			enableApprovals(te)
			asker := &fakeKitAsker{answer: approvals.KitAnswer{Decision: policy.Allow, Scope: approvals.ScopeOnce}}
			te.mi.askKit = asker.ask
			if err := te.pol.SetOrg(org); err != nil {
				t.Fatal(err)
			}
			_, err := te.mi.approveKits(ctx, "box", c, nil)
			wantSandboxError(t, err, CodeForbidden, ReasonKitApprovalRequired)
			if asker.count() != 0 {
				t.Errorf("org %+v: the manager asks", org)
			}
		}
	})

	t.Run("allow once", func(t *testing.T) {
		te := newTestEnv(t, withKitGrants)
		enableApprovals(te)
		asker := &fakeKitAsker{answer: approvals.KitAnswer{Decision: policy.Allow, Scope: approvals.ScopeOnce}}
		te.mi.askKit = asker.ask
		got, err := te.mi.approveKits(ctx, "box", c, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !got.Asked || got.Grant != nil || got.Composition != c || len(got.Plan.Widenings) != 3 {
			t.Errorf("result %+v", got)
		}
		req := asker.reqs[0]
		if req.Kind != approvals.KindKit || req.Sandbox != "box" || req.Kit == nil {
			t.Fatalf("request %+v", req)
		}
		k := req.Kit
		if k.Identity != "example.com/kits/agent@"+c.Kits[0].Digest || !slices.Equal(k.Refs, []string{grantTestRef}) ||
			len(k.Widenings) != 3 || k.Optional != nil {
			t.Errorf("kit request %+v", k)
		}
		if strings.Contains(k.DisplayName, "\x1b") {
			t.Errorf("display name %q is not clean", k.DisplayName)
		}
		if list, _ := te.mi.kitGrants.List(); len(list) != 0 {
			t.Errorf("allow once stores a grant: %+v", list)
		}
	})

	t.Run("allow always", func(t *testing.T) {
		te := newTestEnv(t, withKitGrants)
		enableApprovals(te)
		asker := &fakeKitAsker{answer: approvals.KitAnswer{Decision: policy.Allow, Scope: approvals.ScopeAlways}}
		te.mi.askKit = asker.ask
		got, err := te.mi.approveKits(ctx, "box", c, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got.Grant == nil || got.Grant.Kits[0].Digest != c.Kits[0].Digest {
			t.Fatalf("result %+v", got)
		}
		// The grant covers the same surface, a narrower one and a new
		// digest with the same surface.
		narrow := grantSurface()
		narrow.Ports = nil
		for _, next := range []*kits.Composition{c, grantComposition(narrow, "v1"), grantComposition(grantSurface(), "v2")} {
			got, err := te.mi.approveKits(ctx, "box", next, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got.Asked || got.Grant == nil || got.Plan.NeedsApproval() {
				t.Errorf("result %+v", got)
			}
		}
		if asker.count() != 1 {
			t.Errorf("%d questions, want 1", asker.count())
		}
		// A new digest with a wider surface asks again, for the new host
		// only.
		wide := grantSurface()
		wide.NetworkRuntimeAllow = append(wide.NetworkRuntimeAllow, "new.example.com")
		asker.answer = approvals.KitAnswer{Decision: policy.Deny, Scope: approvals.ScopeOnce}
		_, err = te.mi.approveKits(ctx, "box", grantComposition(wide, "v3"), nil)
		e := wantSandboxError(t, err, CodeForbidden, ReasonKitApprovalRequired)
		if strings.Contains(e.Message, "new.example.com") {
			t.Error("the error shows a widening")
		}
		last := asker.reqs[len(asker.reqs)-1].Kit
		if len(last.Widenings) != 1 || last.Widenings[0].Detail != "new.example.com" {
			t.Errorf("widenings %+v", last.Widenings)
		}
	})

	t.Run("asker errors", func(t *testing.T) {
		te := newTestEnv(t, withKitGrants)
		enableApprovals(te)
		for _, tc := range []struct {
			err  error
			code string
		}{
			{approvals.ErrTooManyPending, CodeUnavailable},
			{context.Canceled, CodeUnavailable},
			{approvals.ErrInvalidKitRequest, CodeInternal},
		} {
			asker := &fakeKitAsker{answer: approvals.KitAnswer{Decision: policy.Deny}, err: tc.err}
			te.mi.askKit = asker.ask
			_, err := te.mi.approveKits(ctx, "box", c, nil)
			wantSandboxError(t, err, tc.code, "")
		}
	})

	t.Run("reject", func(t *testing.T) {
		te := newTestEnv(t, withKitGrants)
		enableApprovals(te)
		asker := &fakeKitAsker{answer: approvals.KitAnswer{Decision: policy.Allow, Scope: approvals.ScopeAlways, Reject: []string{"port@1"}}}
		te.mi.askKit = asker.ask
		narrow := grantSurface()
		narrow.Ports = nil
		var gotReject []string
		recompose := func(_ context.Context, reject []string) (*kits.Composition, error) {
			gotReject = reject
			next := grantComposition(narrow, "v1")
			next.Rejected = reject
			return next, nil
		}
		got, err := te.mi.approveKits(ctx, "box", c, recompose)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(gotReject, []string{"port@1"}) || got.Composition == c || len(got.Composition.Surface.Ports) != 0 {
			t.Errorf("result %+v, reject %q", got, gotReject)
		}
		if got.Grant == nil || len(got.Grant.Surface.Ports) != 0 || !slices.Equal(got.Grant.Rejected, []string{"port@1"}) {
			t.Errorf("grant %+v", got.Grant)
		}

		// A new composition that asks for more fails closed.
		wider := func(_ context.Context, _ []string) (*kits.Composition, error) {
			s := grantSurface()
			s.Privileged = true
			return grantComposition(s, "v1"), nil
		}
		other := grantComposition(spec.Surface{CredentialsRuntime: []string{"github"}}, "v9")
		other.Refs[0].Ref = "example.com/kits/other:1"
		other.Kits[0].Reference = "example.com/kits/other:1"
		_, err = te.mi.approveKits(ctx, "box", other, wider)
		wantSandboxError(t, err, CodeConflict, ReasonKitApprovalRequired)

		// A recompose that fails gives its error.
		failing := func(_ context.Context, _ []string) (*kits.Composition, error) {
			return nil, &kits.Error{Reason: kits.ReasonInvalid, Message: "the kit asks for nothing"}
		}
		_, err = te.mi.approveKits(ctx, "box", other, failing)
		wantSandboxError(t, err, CodeInvalid, ReasonKitInvalid)

		// Without recompose, a reject list cannot apply.
		_, err = te.mi.approveKits(ctx, "box", other, nil)
		wantSandboxError(t, err, CodeInternal, "")
	})

	t.Run("bad grant file", func(t *testing.T) {
		te := newTestEnv(t, withKitGrants)
		if err := os.WriteFile(te.mi.kitGrants.Path(), []byte(`{"version":9}`), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := te.mi.approveKits(ctx, "box", c, nil)
		wantSandboxError(t, err, CodeConflict, "")
	})

	t.Run("no store", func(t *testing.T) {
		te := newTestEnv(t)
		enableApprovals(te)
		asker := &fakeKitAsker{answer: approvals.KitAnswer{Decision: policy.Allow, Scope: approvals.ScopeAlways}}
		te.mi.askKit = asker.ask
		got, err := te.mi.approveKits(ctx, "box", c, nil)
		if err != nil || !got.Asked || got.Grant != nil {
			t.Errorf("result %+v, %v", got, err)
		}
	})

	t.Run("empty surface", func(t *testing.T) {
		te := newTestEnv(t)
		got, err := te.mi.approveKits(ctx, "box", grantComposition(spec.Surface{}, "v1"), nil)
		if err != nil || got.Asked || got.Plan.NeedsApproval() {
			t.Errorf("result %+v, %v", got, err)
		}
	})
}

// TestApproveKitsWithApprovals runs a kit approval through a real
// approvals manager: the request waits, and an answer with a reject list
// ends it.
func TestApproveKitsWithApprovals(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	enableApprovals(te)
	am := approvals.NewManager(approvals.Options{Bus: te.bus, Timeout: func() time.Duration { return time.Minute }})
	te.mi.askKit = am.AskKit

	c := grantComposition(grantSurface(), "v1")
	c.Descriptor.Capabilities = nil
	narrow := grantSurface()
	narrow.Ports = nil
	recompose := func(_ context.Context, reject []string) (*kits.Composition, error) {
		next := grantComposition(narrow, "v1")
		next.Rejected = reject
		return next, nil
	}
	// The plan of a composition without requests has no optional
	// capability, so the test offers one by hand through the request.
	plan, err := kits.NewPlan(kits.PlanInput{Composition: c})
	if err != nil {
		t.Fatal(err)
	}
	plan.Capabilities = []kits.PlanCapability{{Type: "port@1", Name: "http", Kit: grantTestRef, Optional: true, Selected: true, Claimed: true}}
	if req := kitApprovalRequest(plan, c, true); len(req.Optional) != 1 {
		t.Fatalf("optional %+v", req.Optional)
	}

	type result struct {
		a   *kitApproval
		err error
	}
	ch := make(chan result, 1)
	go func() {
		a, err := te.mi.approveKits(context.Background(), "box", c, recompose)
		ch <- result{a, err}
	}()
	var p approvals.Pending
	deadline := time.Now().Add(5 * time.Second)
	for {
		if list := am.List(); len(list) == 1 {
			p = list[0]
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no kit approval waits")
		}
		time.Sleep(time.Millisecond)
	}
	if p.Kind != approvals.KindKit || p.Sandbox != "box" || p.Kit == nil || len(p.Kit.Widenings) != 3 {
		t.Fatalf("pending %+v", p)
	}
	// The plan has no optional capability, so a reject list is refused.
	if _, err := am.AnswerKit(p.ID, approvals.KitAnswer{Decision: policy.Allow, Reject: []string{"port@1"}}); !errors.Is(err, approvals.ErrInvalidAnswer) {
		t.Fatalf("reject of a type that is not offered: %v", err)
	}
	if _, err := am.AnswerKit(p.ID, approvals.KitAnswer{Decision: policy.Allow, Scope: approvals.ScopeAlways}); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-ch:
		if r.err != nil || !r.a.Asked || r.a.Grant == nil {
			t.Fatalf("result %+v, %v", r.a, r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("approveKits did not return")
	}
	if g, err := te.mi.kitGrants.For(c); err != nil || g == nil {
		t.Errorf("stored grant %v, %v", g, err)
	}
}

func TestKitApprovalRequestOptional(t *testing.T) {
	c := grantComposition(grantSurface(), "v1")
	plan := &kits.Plan{
		Kits: []kits.PlanKit{
			{Reference: "example.com/kits/mixin:1", Kind: spec.KindMixin, DisplayName: "Mixin"},
			{Reference: grantTestRef, Kind: spec.KindWorkload, DisplayName: "Agent"},
		},
		Capabilities: []kits.PlanCapability{
			{Type: "port@1", Name: "http", Optional: true, Selected: true},
			{Type: "port@1", Name: "debug", Optional: true, Selected: true},
			{Type: "volume@1", Name: "cache", Optional: true, Selected: true},
			{Type: "volume@1", Name: "data", Optional: false, Selected: true},
			{Type: "clipboard@1", Optional: true, Selected: false},
			{Type: "", Optional: true, Selected: true},
			{Type: "git-identity@1", Group: "extras", Optional: true, Selected: true},
		},
		Widenings: []kits.Widening{{Kind: "ports", Type: "port@1", Detail: "8080/tcp"}},
	}
	req := kitApprovalRequest(plan, c, true)
	if req.DisplayName != "Agent" {
		t.Errorf("display name %q", req.DisplayName)
	}
	var got []string
	for _, o := range req.Optional {
		got = append(got, o.Type+" "+o.Name)
	}
	if want := []string{"port@1 http", "port@1 debug", "git-identity@1 "}; !slices.Equal(got, want) {
		t.Errorf("optional %q, want %q", got, want)
	}
	if req := kitApprovalRequest(plan, c, false); req.Optional != nil {
		t.Errorf("optional without recompose %+v", req.Optional)
	}
}

func TestGrantKitError(t *testing.T) {
	err := grantKitError(&kits.Error{Reason: kits.ReasonTooLarge, Message: "too \x1b big"})
	e := wantSandboxError(t, err, CodeInvalid, ReasonKitTooLarge)
	if strings.Contains(e.Message, "\x1b") {
		t.Errorf("message %q is not clean", e.Message)
	}
	wantSandboxError(t, grantKitError(kits.ErrGrantFile), CodeConflict, "")
	wantSandboxError(t, grantKitError(errors.New("boom")), CodeInternal, "")
	wantSandboxError(t, grantKitError(context.DeadlineExceeded), CodeUnavailable, "")
	// A kit that is not in the kit store or not on the host.
	for _, cause := range []error{templates.ErrNotFound, fs.ErrNotExist} {
		e := wantSandboxError(t, grantKitError(fmt.Errorf("kit example.com/kits/agent:1: %w", cause)), CodeNotFound, "")
		if !strings.Contains(e.Hint, "sandpit kit pull") {
			t.Errorf("hint %q", e.Hint)
		}
	}
}

// TestKitGrantSurface checks the grant surface that InspectKit
// (kitstore.go) compares with.
func TestKitGrantSurface(t *testing.T) {
	c := grantComposition(grantSurface(), "v1")
	if s, err := newTestEnv(t).mi.kitGrantSurface(c); err != nil || s != nil {
		t.Errorf("no store: %v, %v", s, err)
	}
	te := newTestEnv(t, withKitGrants)
	if s, err := te.mi.kitGrantSurface(c); err != nil || s != nil {
		t.Errorf("no grant: %v, %v", s, err)
	}
	g, err := kits.NewGrant(c, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := te.mi.kitGrants.Put(g); err != nil {
		t.Fatal(err)
	}
	// A new digest of the same repository has the same grant.
	s, err := te.mi.kitGrantSurface(grantComposition(spec.Surface{}, "v2"))
	if err != nil || s == nil || !slices.Equal(s.NetworkRuntimeAllow, grantSurface().NetworkRuntimeAllow) {
		t.Fatalf("grant surface %+v, %v", s, err)
	}
	// It is a copy.
	s.Ports[0] = "1/tcp"
	if again, _ := te.mi.kitGrantSurface(c); again.Ports[0] != "8080/tcp" {
		t.Error("the surface shares the lists of the store")
	}
	if err := os.WriteFile(te.mi.kitGrants.Path(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = te.mi.kitGrantSurface(c)
	wantSandboxError(t, err, CodeConflict, "")
}
