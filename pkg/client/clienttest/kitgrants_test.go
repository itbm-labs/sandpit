package clienttest

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// wantKitErr checks that err is a *client.Error with the status and the
// code, and with reason when it is set.
func wantKitErr(t *testing.T, err error, status int, code, reason string) *client.Error {
	t.Helper()
	var e *client.Error
	if !errors.As(err, &e) {
		t.Fatalf("error %v (%T), want a *client.Error", err, err)
	}
	if e.Status != status || e.Code != code || e.Reason != reason {
		t.Fatalf("error %+v, want %d %s reason %q", e, status, code, reason)
	}
	return e
}

func TestKitGrants(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	list, err := c.ListKitGrants(ctx)
	if err != nil || len(list) != 0 {
		t.Fatalf("ListKitGrants = %v, %v, want an empty list", list, err)
	}

	srv.SetKitCapabilities("docker.io/acme/kit:1", "network@1", "com.docker.sandbox/volume@1")
	g, err := c.PutKitGrant(ctx, api.KitGrantRequest{
		Kits:               []api.KitRefArgs{{Ref: "docker.io/acme/kit:1"}},
		Accept:             &[]string{"com.docker.sandbox/network@1"},
		RejectCapabilities: &[]string{"volume@1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !fakeGrantIDValid(g.Id) || !strings.HasPrefix(g.Identity, "docker.io/acme/kit@sha256:") ||
		g.Surface == nil || g.ApprovedAt.IsZero() || g.Rejected == nil || !slices.Equal(*g.Rejected, []string{"volume@1"}) {
		t.Fatalf("grant %+v", g)
	}

	// A new tag of the same repository replaces the grant.
	g2, err := c.PutKitGrant(ctx, api.KitGrantRequest{Kits: []api.KitRefArgs{{Ref: "docker.io/acme/kit:2"}}})
	if err != nil {
		t.Fatal(err)
	}
	if g2.Id != g.Id || g2.Identity == g.Identity || g2.Rejected != nil {
		t.Fatalf("grant %+v, want the ID %s with a new digest", g2, g.Id)
	}

	// Two kits give one grant, whatever their order.
	g3, err := c.PutKitGrant(ctx, api.KitGrantRequest{Kits: []api.KitRefArgs{{Ref: "docker.io/acme/kit:1"}, {Ref: "docker.io/acme/mixin@sha256:00"}}})
	if err != nil {
		t.Fatal(err)
	}
	g4, err := c.PutKitGrant(ctx, api.KitGrantRequest{Kits: []api.KitRefArgs{{Ref: "docker.io/acme/mixin"}, {Ref: "docker.io/acme/kit"}}})
	if err != nil {
		t.Fatal(err)
	}
	if g3.Id != g4.Id || g3.Id == g.Id || !strings.Contains(g3.Identity, " + ") {
		t.Fatalf("grants %+v and %+v", g3, g4)
	}

	list, err = c.ListKitGrants(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("ListKitGrants = %v, %v, want 2 grants", list, err)
	}
	if got := srv.KitGrants(); len(got) != 2 || got[0].Identity > got[1].Identity {
		t.Fatalf("KitGrants = %+v", got)
	}
	if puts := srv.KitGrantRequests(); len(puts) != 4 || puts[0].Accept == nil {
		t.Fatalf("KitGrantRequests = %+v", puts)
	}

	if err := c.DeleteKitGrant(ctx, g.Id); err != nil {
		t.Fatal(err)
	}
	e := wantKitErr(t, c.DeleteKitGrant(ctx, g.Id), http.StatusNotFound, client.CodeNotFound, "")
	if !strings.Contains(e.Message, g.Id) {
		t.Errorf("message %q", e.Message)
	}
	wantKitErr(t, c.DeleteKitGrant(ctx, "G-1"), http.StatusBadRequest, "invalid_argument", "")
	if got := srv.KitGrants(); len(got) != 1 || got[0].Id != g3.Id {
		t.Fatalf("KitGrants = %+v", got)
	}

	srv.SetKitGrants()
	if got := srv.KitGrants(); len(got) != 0 {
		t.Fatalf("KitGrants = %+v after SetKitGrants()", got)
	}
}

func TestKitGrantErrors(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	srv.SetKitCapabilities("acme/kit:1", "network@1", "volume@1")

	many := make([]api.KitRefArgs, 33)
	for i := range many {
		many[i].Ref = "acme/kit" + strings.Repeat("x", i)
	}
	rejects := make([]string, 129)
	for _, tc := range []struct {
		name   string
		req    api.KitGrantRequest
		status int
		code   string
		reason string
	}{
		{"no kit", api.KitGrantRequest{}, 400, "invalid_argument", "kit_invalid"},
		{"too many kits", api.KitGrantRequest{Kits: many}, 400, "invalid_argument", "kit_invalid"},
		{"bad ref", api.KitGrantRequest{Kits: []api.KitRefArgs{{Ref: "acme/\nkit"}}}, 400, "invalid_argument", "kit_invalid"},
		{"same repository", api.KitGrantRequest{Kits: []api.KitRefArgs{{Ref: "acme/kit:1"}, {Ref: "acme/kit:2"}}}, 400, "invalid_argument", "kit_invalid"},
		{"too many rejects", api.KitGrantRequest{Kits: []api.KitRefArgs{{Ref: "acme/kit:1"}}, RejectCapabilities: &rejects}, 400, "invalid_argument", "kit_invalid"},
		{"too many accepts", api.KitGrantRequest{Kits: []api.KitRefArgs{{Ref: "acme/kit:1"}}, Accept: &rejects}, 400, "invalid_argument", "kit_invalid"},
		{"accept misses a type", api.KitGrantRequest{Kits: []api.KitRefArgs{{Ref: "acme/kit:1"}}, Accept: &[]string{"network@1"}}, 409, "conflict", ""},
		{"empty accept", api.KitGrantRequest{Kits: []api.KitRefArgs{{Ref: "acme/kit:1"}}, Accept: &[]string{}}, 409, "conflict", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := c.PutKitGrant(ctx, tc.req)
			e := wantKitErr(t, err, tc.status, tc.code, tc.reason)
			if tc.code == "conflict" && (!strings.Contains(e.Message, "volume@1") || e.Hint == "") {
				t.Errorf("error %+v", e)
			}
		})
	}
	if got := srv.KitGrants(); len(got) != 0 {
		t.Fatalf("KitGrants = %+v after errors", got)
	}

	// A rejected type needs no accept.
	if _, err := c.PutKitGrant(ctx, api.KitGrantRequest{
		Kits:               []api.KitRefArgs{{Ref: "acme/kit:1"}},
		Accept:             &[]string{"network@1"},
		RejectCapabilities: &[]string{"com.docker.sandbox/volume@1"},
	}); err != nil {
		t.Fatal(err)
	}
}

// kitApproval returns a kit approval that waits.
func kitApproval(id string) api.Approval {
	now := time.Now().UTC()
	return api.Approval{
		Id: id, Sandbox: "box", State: "pending", Kind: ptr(api.ApprovalKindKit),
		CreatedAt: now, ExpiresAt: now.Add(time.Minute),
		Kit: &api.KitApproval{
			Identity:    "docker.io/acme/kit@sha256:00",
			DisplayName: ptr("Acme"),
			Refs:        &[]string{"docker.io/acme/kit:1"},
			Widenings:   []api.KitWidening{{Kind: "capability", Type: "volume@1"}},
			Optional:    &[]api.KitCapability{{Type: "com.docker.sandbox/volume@1", Claimed: true, Optional: ptr(true)}},
		},
	}
}

func TestKitApprovalAnswers(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	srv.Lock()
	srv.Approvals = []api.Approval{kitApproval("a1"), {Id: "n1", Sandbox: "box", Host: "example.com", Port: 443, State: "pending"}}
	srv.Unlock()

	for _, tc := range []struct {
		name string
		a    api.ApprovalAnswer
	}{
		{"bad decision", api.ApprovalAnswer{Decision: "maybe"}},
		{"sandbox scope", api.ApprovalAnswer{Decision: "allow", Scope: ptr(api.ApprovalAnswerScopeSandbox)}},
		{"bad scope", api.ApprovalAnswer{Decision: "allow", Scope: ptr(api.ApprovalAnswerScope("forever"))}},
		{"deny always", api.ApprovalAnswer{Decision: "deny", Scope: ptr(api.ApprovalAnswerScopeAlways)}},
		{"deny with reject", api.ApprovalAnswer{Decision: "deny", Reject: &[]string{"volume@1"}}},
		{"not optional", api.ApprovalAnswer{Decision: "allow", Reject: &[]string{"network@1"}}},
		{"too many rejects", api.ApprovalAnswer{Decision: "allow", Reject: ptr(make([]string, 129))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := c.AnswerApproval(ctx, "a1", tc.a)
			wantKitErr(t, err, http.StatusBadRequest, "invalid_argument", "")
		})
	}

	// A reject list on a network approval gives 400.
	_, err := c.AnswerApproval(ctx, "n1", api.ApprovalAnswer{Decision: "allow", Reject: &[]string{"volume@1"}})
	wantKitErr(t, err, http.StatusBadRequest, "invalid_argument", "")
	if pending, err := c.ListApprovals(ctx); err != nil || len(pending) != 2 {
		t.Fatalf("ListApprovals = %v, %v, want 2 approvals after errors", pending, err)
	}

	ap, err := c.AnswerApproval(ctx, "a1", api.ApprovalAnswer{
		Decision: "allow", Scope: ptr(api.ApprovalAnswerScopeAlways), Reject: &[]string{"volume@1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ap.State != api.ApprovalStateAllowed || ap.Kit == nil {
		t.Fatalf("approval %+v", ap)
	}
	grants := srv.KitGrants()
	if len(grants) != 1 || !strings.HasPrefix(grants[0].Identity, "docker.io/acme/kit@sha256:") ||
		grants[0].Rejected == nil || !slices.Equal(*grants[0].Rejected, []string{"volume@1"}) {
		t.Fatalf("KitGrants = %+v", grants)
	}

	// The network approval keeps its own answer.
	if ap, err := c.AnswerApproval(ctx, "n1", api.ApprovalAnswer{Decision: "deny"}); err != nil || ap.State != api.ApprovalStateDenied {
		t.Fatalf("AnswerApproval(n1) = %+v, %v", ap, err)
	}
	srv.Lock()
	answers := len(srv.Answers)
	srv.Unlock()
	if answers != 2 {
		t.Fatalf("%d answers, want 2", answers)
	}

	// A deny stores no grant, and an allow once stores no grant.
	srv.SetKitGrants()
	srv.Lock()
	srv.Approvals = []api.Approval{kitApproval("a2"), kitApproval("a3")}
	srv.Unlock()
	if ap, err := c.AnswerApproval(ctx, "a2", api.ApprovalAnswer{Decision: "deny"}); err != nil || ap.State != api.ApprovalStateDenied {
		t.Fatalf("AnswerApproval(a2) = %+v, %v", ap, err)
	}
	if ap, err := c.AnswerApproval(ctx, "a3", api.ApprovalAnswer{Decision: "allow"}); err != nil || ap.State != api.ApprovalStateAllowed {
		t.Fatalf("AnswerApproval(a3) = %+v, %v", ap, err)
	}
	if got := srv.KitGrants(); len(got) != 0 {
		t.Fatalf("KitGrants = %+v", got)
	}
	_, err = c.AnswerApproval(ctx, "a3", api.ApprovalAnswer{Decision: "allow"})
	wantKitErr(t, err, http.StatusNotFound, client.CodeNotFound, "")
}

func TestFakeKitIdentity(t *testing.T) {
	for ref, want := range map[string]string{
		"docker.io/acme/kit:1":          "docker.io/acme/kit",
		"docker.io/acme/kit@sha256:00":  "docker.io/acme/kit",
		"localhost:5000/kit":            "localhost:5000/kit",
		"localhost:5000/kit:2":          "localhost:5000/kit",
		"acme/kit:1@sha256:00":          "acme/kit",
		"oci-layout:/tmp/kit":           "oci-layout:/tmp/kit",
		"oci-layout:/tmp/kit:1":         "oci-layout:/tmp/kit",
		"oci-layout:/tmp/kit:1@sha256:": "oci-layout:/tmp/kit",
	} {
		if got := fakeKitIdentity(ref); got != want {
			t.Errorf("fakeKitIdentity(%q) = %q, want %q", ref, got, want)
		}
	}
}
