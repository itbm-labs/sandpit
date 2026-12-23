package clienttest

import (
	"context"
	"errors"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"weak"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// wantKitLibErr checks that err is a *client.Error with the status, the
// code and the reason ("" for no reason).
func wantKitLibErr(t *testing.T, err error, status int, code, reason string) *client.Error {
	t.Helper()
	var e *client.Error
	if !errors.As(err, &e) {
		t.Fatalf("err = %v (%T), want a *client.Error", err, err)
	}
	if e.Status != status || e.Code != code || e.Reason != reason {
		t.Fatalf("error = %d %s %q (%s), want %d %s %q", e.Status, e.Code, e.Reason, e.Message, status, code, reason)
	}
	return e
}

func TestKitPullListRemove(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	list, err := c.ListKits(ctx)
	if err != nil || len(list) != 0 {
		t.Fatalf("ListKits of a new fake = %v, %v", list, err)
	}

	op, err := c.PullKit(ctx, "acme/kit:1")
	if err != nil {
		t.Fatal(err)
	}
	if op.Kind != api.OperationKindKitPull || op.Target == nil || *op.Target != "docker.io/acme/kit:1" {
		t.Errorf("operation = %+v, want kit.pull of docker.io/acme/kit:1", op)
	}
	if _, err := c.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	list, err = c.ListKits(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListKits after a pull = %v, %v", list, err)
	}
	k := list[0]
	if k.Ref != "docker.io/acme/kit:1" || !strings.HasPrefix(k.Digest, "sha256:") || k.Id == "" ||
		k.Kind != api.KitKindWorkload || k.Capabilities == nil || k.InUse == nil || *k.InUse || k.PulledAt.IsZero() {
		t.Errorf("kit = %+v", k)
	}
	if got := srv.KitPulls(); !slices.Equal(got, []string{"acme/kit:1"}) {
		t.Errorf("KitPulls = %v", got)
	}

	// A second pull of the same reference keeps one kit.
	op, err = c.PullKit(ctx, "docker.io/acme/kit:1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	if got := srv.Kits(); len(got) != 1 || got[0].Id != k.Id {
		t.Errorf("Kits after a second pull = %+v", got)
	}

	// A pull by digest keeps the digest of the reference.
	digest := "sha256:" + strings.Repeat("ab", 32)
	op, err = c.PullKit(ctx, "ghcr.io/acme/kit@"+digest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	if got := srv.Kits(); len(got) != 2 || got[1].Digest != digest || got[1].Id != strings.Repeat("ab", 6) {
		t.Errorf("Kits after a pull by digest = %+v", got)
	}

	// Remove by ID, by digest and by short reference.
	if err := c.RemoveKit(ctx, k.Id); err != nil {
		t.Fatalf("RemoveKit by ID = %v", err)
	}
	if err := c.RemoveKit(ctx, digest); err != nil {
		t.Fatalf("RemoveKit by digest = %v", err)
	}
	srv.AddKit(api.Kit{Ref: "docker.io/acme/other:2"})
	if err := c.RemoveKit(ctx, "acme/other:2"); err != nil {
		t.Fatalf("RemoveKit by short reference = %v", err)
	}
	e := wantKitLibErr(t, c.RemoveKit(ctx, "acme/other:2"), http.StatusNotFound, client.CodeNotFound, "")
	if e.Hint != "List the kits with: sandpit kit ls" {
		t.Errorf("hint = %q", e.Hint)
	}
	if got := srv.Kits(); len(got) != 0 {
		t.Errorf("Kits after the removals = %+v", got)
	}
}

func TestKitPullErrors(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	_, err := c.PullKit(ctx, " ")
	wantKitLibErr(t, err, http.StatusBadRequest, client.CodeInvalid, "")
	_, err = c.PullKit(ctx, "./my-kit")
	e := wantKitLibErr(t, err, http.StatusBadRequest, client.CodeInvalid, client.ReasonKitInvalid)
	if e.Hint != "Build the kit first with: sandpit kit build ./my-kit" {
		t.Errorf("hint = %q", e.Hint)
	}
	_, err = c.PullKit(ctx, "docker-archive:/tmp/kit.tar")
	wantKitLibErr(t, err, http.StatusBadRequest, client.CodeInvalid, client.ReasonKitInvalid)
	_, err = c.PullKit(ctx, "oci-layout:relative/kit")
	wantKitLibErr(t, err, http.StatusBadRequest, client.CodeInvalid, client.ReasonKitInvalid)
	_, err = c.PullKit(ctx, "Bad Ref!")
	wantKitLibErr(t, err, http.StatusBadRequest, client.CodeInvalid, client.ReasonKitInvalid)
	if got := srv.KitPulls(); len(got) != 0 {
		t.Errorf("KitPulls after refused pulls = %v", got)
	}

	// An OCI layout on the host is accepted as it is.
	op, err := c.PullKit(ctx, "oci-layout:/srv/kits/kit:v1")
	if err != nil {
		t.Fatal(err)
	}
	if op.Target == nil || *op.Target != "oci-layout:/srv/kits/kit:v1" {
		t.Errorf("target = %v", op.Target)
	}
	if _, err := c.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}

	// A set error makes the operation fail and adds no kit.
	srv.SetFailKitPull(&api.Error{Code: "invalid_argument", Message: "the kit is too large", Reason: ptr("kit_too_large")})
	op, err = c.PullKit(ctx, "docker.io/acme/huge:1")
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Wait(ctx, op.Id)
	wantKitLibErr(t, err, http.StatusBadRequest, client.CodeInvalid, client.ReasonKitTooLarge)
	if got := srv.Kits(); len(got) != 1 {
		t.Errorf("Kits after a failed pull = %+v", got)
	}
	srv.SetFailKitPull(nil)

	// A pull that has not ended can be cancelled.
	srv.Lock()
	srv.OpPolls = 1000
	srv.Unlock()
	op, err = c.PullKit(ctx, "docker.io/acme/slow:1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CancelOperation(ctx, op.Id); err != nil {
		t.Fatalf("CancelOperation = %v", err)
	}
	got, err := c.GetOperation(ctx, op.Id)
	if err != nil || got.State != api.OperationStateFailed {
		t.Errorf("operation after cancel = %+v, %v", got, err)
	}
	if len(srv.Kits()) != 1 {
		t.Error("a cancelled pull added a kit")
	}
}

func TestKitInspect(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	srv.AddKit(api.Kit{Ref: "docker.io/acme/kit:1", Capabilities: []string{"network-policy@2", "sbx@1"}})
	srv.AddKit(api.Kit{Ref: "docker.io/acme/mixin:1", Kind: api.KitKindMixin})

	ins, err := c.InspectKit(ctx, api.KitInspectRequest{Kits: []api.KitRefArgs{{Ref: "acme/kit:1"}, {Ref: "docker.io/acme/mixin:1"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(ins.Kits) != 2 || len(ins.Capabilities) != 2 || ins.Surface == nil || ins.Widenings == nil {
		t.Fatalf("inspection = %+v", ins)
	}
	if ins.Unsupported == nil || !slices.Equal(*ins.Unsupported, []string{"network-policy@2", "sbx@1"}) {
		t.Errorf("unsupported = %v", ins.Unsupported)
	}
	for _, cp := range ins.Capabilities {
		if cp.Claimed || cp.Decision != nil || cp.Kit == nil || *cp.Kit != "docker.io/acme/kit:1" {
			t.Errorf("capability = %+v", cp)
		}
	}

	// A type that reject_capabilities names is not unsupported.
	ins, err = c.InspectKit(ctx, api.KitInspectRequest{Kits: []api.KitRefArgs{{Ref: "acme/kit:1"}},
		RejectCapabilities: &[]string{"network-policy@2"}})
	if err != nil {
		t.Fatal(err)
	}
	if ins.Unsupported == nil || !slices.Equal(*ins.Unsupported, []string{"sbx@1"}) {
		t.Errorf("unsupported with a rejected type = %v", ins.Unsupported)
	}

	// A kit with no capabilities has no unsupported types.
	ins, err = c.InspectKit(ctx, api.KitInspectRequest{Kits: []api.KitRefArgs{{Ref: "acme/mixin:1"}}})
	if err != nil || ins.Unsupported != nil || len(ins.Capabilities) != 0 {
		t.Errorf("inspection of a kit with no capabilities = %+v, %v", ins, err)
	}

	// A set inspection is the answer.
	srv.SetKitInspection(&api.KitInspection{
		Kits:      []api.Kit{{Id: "k1", Ref: "docker.io/acme/kit:1"}},
		Surface:   map[string]any{"networkRuntimeAllow": []any{"example.com"}},
		Widenings: []api.KitWidening{{Kind: "network", Type: "network-policy@2"}},
	})
	ins, err = c.InspectKit(ctx, api.KitInspectRequest{Kits: []api.KitRefArgs{{Ref: "docker.io/acme/unknown:1"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(ins.Widenings) != 1 || ins.Surface["networkRuntimeAllow"] == nil || ins.Capabilities == nil {
		t.Errorf("set inspection = %+v", ins)
	}
	srv.SetKitInspection(nil)

	// A kit that is not in the fake gives 404.
	_, err = c.InspectKit(ctx, api.KitInspectRequest{Kits: []api.KitRefArgs{{Ref: "docker.io/acme/unknown:1"}}})
	e := wantKitLibErr(t, err, http.StatusNotFound, client.CodeNotFound, "")
	if e.Hint != "Pull the kit first: sandpit kit pull docker.io/acme/unknown:1" {
		t.Errorf("hint = %q", e.Hint)
	}

	// The limits of a request.
	many := make([]api.KitRefArgs, 33)
	for i := range many {
		many[i] = api.KitRefArgs{Ref: "docker.io/acme/kit:1"}
	}
	rejects := make([]string, 129)
	args := map[string]string{}
	for i := range 129 {
		args["A"+strings.Repeat("x", i)] = "v"
	}
	secret := strings.Repeat("s", 4097)
	for _, req := range []api.KitInspectRequest{
		{},
		{Kits: many},
		{Kits: []api.KitRefArgs{{Ref: " "}}},
		{Kits: []api.KitRefArgs{{Ref: "docker.io/acme/kit:1"}}, RejectCapabilities: &rejects},
		{Kits: []api.KitRefArgs{{Ref: "docker.io/acme/kit:1", Args: &args}}},
		{Kits: []api.KitRefArgs{{Ref: "docker.io/acme/kit:1", Args: &map[string]string{"TOKEN": secret}}}},
	} {
		_, err := c.InspectKit(ctx, req)
		e := wantKitLibErr(t, err, http.StatusBadRequest, client.CodeInvalid, "")
		if strings.Contains(e.Message, secret) {
			t.Error("the message has the value of an argument")
		}
	}
}

func TestKitRemoveInUse(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	byDigest := srv.AddKit(api.Kit{Ref: "docker.io/acme/kit:1"})
	srv.AddSandbox(api.Sandbox{Name: "box", Template: api.TemplateRef{Ref: "sandpit.invalid/kit-compose:x", Digest: ptr(byDigest.Digest)}})
	byRef := srv.AddKit(api.Kit{Ref: "docker.io/acme/mixin:1", Kind: api.KitKindMixin})
	srv.AddSandbox(api.Sandbox{Name: "mixed", Kit: &api.SandboxKitSummary{Refs: []string{"docker.io/acme/kit:1", byRef.Ref}}})
	marked := srv.AddKit(api.Kit{Ref: "docker.io/acme/marked:1", InUse: ptr(true)})

	list, err := c.ListKits(ctx)
	if err != nil || len(list) != 3 {
		t.Fatalf("ListKits = %v, %v", list, err)
	}
	for _, k := range list {
		if k.InUse == nil || !*k.InUse {
			t.Errorf("kit %s is not in use", k.Ref)
		}
	}

	e := wantKitLibErr(t, c.RemoveKit(ctx, byDigest.Id), http.StatusConflict, client.CodeConflict, "")
	if e.Hint != "Remove the sandboxes that use it first: sandpit rm box mixed" {
		t.Errorf("hint = %q", e.Hint)
	}
	e = wantKitLibErr(t, c.RemoveKit(ctx, byRef.Ref), http.StatusConflict, client.CodeConflict, "")
	if e.Hint != "Remove the sandboxes that use it first: sandpit rm mixed" {
		t.Errorf("hint = %q", e.Hint)
	}
	e = wantKitLibErr(t, c.RemoveKit(ctx, marked.Digest), http.StatusConflict, client.CodeConflict, "")
	if e.Hint != "Remove the sandboxes that use it first." {
		t.Errorf("hint = %q", e.Hint)
	}
	if len(srv.Kits()) != 3 {
		t.Error("a refused removal removed a kit")
	}
}

// TestKitDataCleanup checks that the kit data of a fake that is not
// reachable leaves the table.
func TestKitDataCleanup(t *testing.T) {
	s := &Server{}
	s.AddKit(api.Kit{Ref: "docker.io/acme/kit:1"})
	key := weak.Make(s)
	kitTable.mu.Lock()
	_, ok := kitTable.data[key]
	kitTable.mu.Unlock()
	if !ok {
		t.Fatal("no kit data after AddKit")
	}
	runtime.KeepAlive(s)
	s = nil
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		kitTable.mu.Lock()
		_, ok = kitTable.data[key]
		kitTable.mu.Unlock()
		if !ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("the kit data of an unreachable fake is still in the table")
}
