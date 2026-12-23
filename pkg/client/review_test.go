package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// reviewFake returns a client and a fake daemon with the sandbox "box" in
// review mode and four changes.
func reviewFake(t *testing.T) (*Client, *clienttest.Server) {
	t.Helper()
	c, srv := newTestClient(t)
	ws := "/home/u/proj"
	srv.AddSandbox(api.Sandbox{Id: "0123456789ab", Name: "box", Agent: "claude", Mode: api.Review, Workspace: &ws,
		Mounts: []api.Mount{{Source: ws, Destination: ws, ReadOnly: ptr(true), Review: ptr(true)}}})
	two, one := 2, 1
	srv.SetReview("box", api.ReviewDiff{Changes: []api.ReviewChange{
		{Path: "a.go", Kind: api.ReviewChangeKindAdded, New: &api.ReviewSide{Type: api.ReviewSideTypeFile},
			LinesAdded: &two, OldDigest: ptr("absent"), NewDigest: ptr("sha256:" + strings.Repeat("1", 64))},
		{Path: "docs/b.md", Kind: api.ReviewChangeKindModified, Old: &api.ReviewSide{Type: api.ReviewSideTypeFile},
			New: &api.ReviewSide{Type: api.ReviewSideTypeFile}, LinesAdded: &one, LinesDeleted: &one,
			OldDigest: ptr("sha256:" + strings.Repeat("2", 64)), NewDigest: ptr("sha256:" + strings.Repeat("3", 64))},
		{Path: "docs/old.md", Kind: api.ReviewChangeKindDeleted, Old: &api.ReviewSide{Type: api.ReviewSideTypeFile},
			Conflict: ptr("the host file changed after the sandbox read it")},
		{Path: "out", Kind: api.ReviewChangeKindAdded, New: &api.ReviewSide{Type: api.ReviewSideTypeSymlink, Link: ptr("/etc")},
			Refused: ptr("the link points out of the workspace")},
	}}, "diff --git a/a.go b/a.go\n+package a\ndiff --git \"a/docs/\\tb.md\" \"b/docs/\\tb.md\"\n+tab\ndiff --git a/docs/b.md b/docs/b.md\n-x\n+y\n")
	return c, srv
}

func TestSandboxDiff(t *testing.T) {
	c, srv := reviewFake(t)
	ctx := context.Background()
	d, err := c.SandboxDiff(ctx, "box", &DiffOptions{Paths: []string{"docs", "/home/u/proj/a.go"}, Stat: true})
	if err != nil {
		t.Fatal(err)
	}
	reqs := srv.RequestsTo("GET", "/v1/sandboxes/box/diff")
	q, _ := url.ParseQuery(reqs[0].Query)
	if !reflect.DeepEqual(q["path"], []string{"docs", "/home/u/proj/a.go"}) || q.Get("stat") != "true" {
		t.Errorf("query %q", reqs[0].Query)
	}
	if d.Sandbox != "box" || d.Workspace != "/home/u/proj" || len(d.Changes) != 3 {
		t.Fatalf("diff %+v", d)
	}
	want := api.ReviewTotals{Files: 3, Added: 1, Modified: 1, Deleted: 1, Conflicts: 1, LinesAdded: 3, LinesDeleted: 1}
	if d.Totals != want {
		t.Errorf("totals %+v, want %+v", d.Totals, want)
	}

	// With no options: all changes, no line counts and no query. A diff of
	// all changes sets the review summary of the sandbox.
	d, err = c.SandboxDiff(ctx, "0123456789ab", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Changes) != 4 || d.Changes[0].LinesAdded != nil || d.Totals.LinesAdded != 0 || d.Totals.Refused != 1 {
		t.Errorf("diff %+v", d)
	}
	if reqs := srv.RequestsTo("GET", "/v1/sandboxes/0123456789ab/diff"); reqs[0].Query != "" {
		t.Errorf("query %q", reqs[0].Query)
	}
	sb, err := c.GetSandbox(ctx, "box")
	if err != nil {
		t.Fatal(err)
	}
	if sb.Review == nil || sb.Review.Pending != 4 || sb.Review.CheckedAt == nil {
		t.Errorf("review %+v", sb.Review)
	}
	// SandboxDiff copies the paths, so the caller can change them.
	paths := []string{"docs"}
	if _, err := c.SandboxDiff(ctx, "box", &DiffOptions{Paths: paths}); err != nil {
		t.Fatal(err)
	}
}

func TestSandboxPatch(t *testing.T) {
	c, srv := reviewFake(t)
	ctx := context.Background()
	rc, err := c.SandboxPatch(ctx, "box", nil)
	if err != nil {
		t.Fatal(err)
	}
	all, _ := io.ReadAll(rc)
	rc.Close()
	if !strings.HasPrefix(string(all), "diff --git a/a.go b/a.go\n") || strings.Count(string(all), "diff --git") != 3 {
		t.Errorf("patch %q", all)
	}
	n := 0
	rc, err = c.SandboxPatch(ctx, "box", &PatchOptions{Paths: []string{"docs/\tb.md"}, Context: &n})
	if err != nil {
		t.Fatal(err)
	}
	one, _ := io.ReadAll(rc)
	rc.Close()
	if string(one) != "diff --git \"a/docs/\\tb.md\" \"b/docs/\\tb.md\"\n+tab\n" {
		t.Errorf("patch of one path %q", one)
	}
	reqs := srv.RequestsTo("GET", "/v1/sandboxes/box/diff/patch")
	if reqs[0].Query != "" {
		t.Errorf("query %q", reqs[0].Query)
	}
	if q, _ := url.ParseQuery(reqs[1].Query); q.Get("context") != "0" || q.Get("path") != "docs/\tb.md" {
		t.Errorf("query %q", reqs[1].Query)
	}
	bad := 101
	rc, err = c.SandboxPatch(ctx, "box", &PatchOptions{Context: &bad})
	var e *Error
	if rc != nil || !errors.As(err, &e) || e.Code != CodeInvalid {
		t.Errorf("patch with 101 lines: %v", err)
	}
}

// TestSandboxPatchExpect checks that a patch with expect items uses POST
// with the items, and that the daemon refuses a patch of changes that are
// not the changes of the items.
func TestSandboxPatchExpect(t *testing.T) {
	c, srv := reviewFake(t)
	ctx := context.Background()
	d, err := c.SandboxDiff(ctx, "box", &DiffOptions{Paths: []string{"a.go"}})
	if err != nil {
		t.Fatal(err)
	}
	ch := d.Changes[0]
	seen := []api.ReviewExpect{{Path: ch.Path, OldDigest: ch.OldDigest, NewDigest: ch.NewDigest}}
	rc, err := c.SandboxPatch(ctx, "box", &PatchOptions{Paths: []string{"a.go"}, Expect: seen})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "diff --git a/a.go b/a.go\n+package a\n" {
		t.Errorf("patch %q", got)
	}
	if n := len(srv.RequestsTo("GET", "/v1/sandboxes/box/diff/patch")); n != 0 {
		t.Errorf("%d GET requests, want none", n)
	}
	reqs := srv.RequestsTo("POST", "/v1/sandboxes/box/diff/patch")
	if len(reqs) != 1 {
		t.Fatalf("%d POST requests, want 1", len(reqs))
	}
	var body api.ReviewPatch
	if err := json.Unmarshal(reqs[0].Body, &body); err != nil {
		t.Fatal(err)
	}
	if body.Paths == nil || !reflect.DeepEqual(*body.Paths, []string{"a.go"}) || body.Expect == nil || !reflect.DeepEqual(*body.Expect, seen) {
		t.Errorf("body %s", reqs[0].Body)
	}

	// The sandbox changed the file after the diff.
	seen[0].NewDigest = ptr("sha256:" + strings.Repeat("9", 64))
	rc, err = c.SandboxPatch(ctx, "box", &PatchOptions{Paths: []string{"a.go"}, Expect: seen})
	var e *Error
	if rc != nil || !errors.As(err, &e) || e.Code != CodeConflict {
		t.Errorf("patch of a changed file: %v", err)
	}
}

func TestApplySandboxChanges(t *testing.T) {
	c, srv := reviewFake(t)
	ctx := context.Background()
	events, err := c.Events(ctx, EventFilter{Types: []string{"review"}})
	if err != nil {
		t.Fatal(err)
	}
	defer events.Close()

	// A conflict blocks all writes.
	res, err := c.ApplySandboxChanges(ctx, "box", api.ReviewApply{})
	if err != nil {
		t.Fatal(err)
	}
	statuses := func(r *api.ReviewApplyResult) string {
		var b strings.Builder
		for _, it := range r.Items {
			b.WriteString(it.Path + "=" + string(it.Action) + ":" + string(it.Status) + " ")
		}
		return strings.TrimSpace(b.String())
	}
	if got := statuses(res); got != "a.go=write:skipped docs/b.md=write:skipped docs/old.md=delete:conflict out=symlink:refused" ||
		res.Applied != 0 || res.Conflicts != 1 || res.Refused != 1 {
		t.Errorf("apply all: %s, %+v", got, res)
	}
	req := srv.RequestsTo("POST", "/v1/sandboxes/box/apply")[0]
	if req.Header.Get("Idempotency-Key") == "" {
		t.Error("the apply has no Idempotency-Key")
	}

	// A dry run with overwrite plans the conflict too.
	res, err = c.ApplySandboxChanges(ctx, "box", api.ReviewApply{DryRun: ptr(true), Overwrite: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	if got := statuses(res); got != "a.go=write:planned docs/b.md=write:planned docs/old.md=delete:planned out=symlink:refused" ||
		!res.DryRun || res.Applied != 3 || !strings.HasPrefix(*res.Items[2].Reason, "overwrite of a conflict: ") {
		t.Errorf("dry run: %s, %+v", got, res)
	}

	// An expect digest that is not the digest of the change is a conflict.
	res, err = c.ApplySandboxChanges(ctx, "box", api.ReviewApply{Paths: &[]string{"a.go"},
		Expect: &[]api.ReviewExpect{{Path: "a.go", NewDigest: ptr("sha256:" + strings.Repeat("9", 64))}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := statuses(res); got != "a.go=write:conflict" {
		t.Errorf("expect mismatch: %s", got)
	}

	// An apply of a folder takes the changes in it.
	res, err = c.ApplySandboxChanges(ctx, "box", api.ReviewApply{Paths: &[]string{"a.go", "docs/b.md"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := statuses(res); got != "a.go=write:applied docs/b.md=write:applied" || res.Applied != 2 {
		t.Errorf("apply: %s", got)
	}
	d, err := c.SandboxDiff(ctx, "box", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Changes) != 2 || d.Changes[0].Path != "docs/old.md" {
		t.Errorf("diff after the apply %+v", d.Changes)
	}
	sb, _ := c.GetSandbox(ctx, "box")
	if sb.Review == nil || sb.Review.Pending != 2 || sb.Review.AppliedAt == nil {
		t.Errorf("review %+v", sb.Review)
	}

	// A discard of the folder with the conflict.
	res, err = c.ApplySandboxChanges(ctx, "box", api.ReviewApply{Paths: &[]string{"docs/"}, Discard: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	if got := statuses(res); got != "docs/old.md=discard:applied" {
		t.Errorf("discard: %s", got)
	}

	// A path that selects no change. The fake does not record a refused
	// request.
	_, err = c.ApplySandboxChanges(ctx, "box", api.ReviewApply{Paths: &[]string{"a.go"}})
	var e *Error
	if !errors.As(err, &e) || e.Status != http.StatusBadRequest || e.Code != CodeInvalid || e.Hint != "See the changes with: sandpit diff box" {
		t.Errorf("apply of no change: %#v", err)
	}

	applies := srv.ReviewApplies("0123456789ab")
	if len(applies) != 5 || !*applies[4].Discard || (*applies[3].Paths)[1] != "docs/b.md" {
		t.Errorf("recorded applies %d: %+v", len(applies), applies)
	}

	// Each apply and discard that is not a dry run sends an event.
	want := []string{"apply:0:0", "apply:0:0", "apply:2:0", "discard:0:1"}
	for i, w := range want {
		ev, err := events.Next()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(ev.Data)
		var data struct {
			Action             string
			Applied, Discarded int
		}
		_ = json.Unmarshal(b, &data)
		if got := data.Action + ":" + strconv.Itoa(data.Applied) + ":" + strconv.Itoa(data.Discarded); got != w || deref(ev.Sandbox) != "box" {
			t.Errorf("event %d: %s, want %s", i, got, w)
		}
	}
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func TestReviewFakeRules(t *testing.T) {
	c, srv := newTestClient(t)
	ctx := context.Background()
	srv.AddSandbox(api.Sandbox{Name: "plain", Agent: "claude", Mode: api.Direct})
	srv.AddSandbox(api.Sandbox{Name: "vm", Agent: "claude", Mode: api.Review, Backend: "libkrun", State: api.SandboxStateStopped})
	srv.AddSandbox(api.Sandbox{Name: "gv", Agent: "claude", Mode: api.Review, State: api.SandboxStateStopped})
	srv.AddSandbox(api.Sandbox{Name: "busy", Agent: "claude", Mode: api.Review, State: api.SandboxStateStarting})
	check := func(name, code, hint string) {
		t.Helper()
		_, err := c.SandboxDiff(ctx, name, nil)
		var e *Error
		if !errors.As(err, &e) || e.Code != code || !strings.Contains(e.Hint, hint) {
			t.Errorf("diff of %s: %#v, want %s", name, err, code)
		}
		_, err = c.ApplySandboxChanges(ctx, name, api.ReviewApply{})
		if !errors.As(err, &e) || e.Code != code {
			t.Errorf("apply of %s: %#v, want %s", name, err, code)
		}
	}
	check("nope", CodeNotFound, "")
	check("plain", CodeInvalid, "--mode review")
	check("vm", CodeConflict, "sandpit start vm")
	check("busy", CodeConflict, "Wait")
	// A stopped gVisor sandbox works, and a sandbox with no SetReview has
	// no changes.
	d, err := c.SandboxDiff(ctx, "gv", nil)
	if err != nil || len(d.Changes) != 0 || d.Sandbox != "gv" {
		t.Errorf("diff of a stopped gVisor sandbox %+v, %v", d, err)
	}
	res, err := c.ApplySandboxChanges(ctx, "gv", api.ReviewApply{DryRun: ptr(true)})
	if err != nil || len(res.Items) != 0 || !res.DryRun {
		t.Errorf("apply %+v, %v", res, err)
	}
	// A truncated diff needs paths.
	srv.SetReview("gv", api.ReviewDiff{Truncated: ptr(true), Changes: []api.ReviewChange{{Path: "a", Kind: api.ReviewChangeKindAdded}}}, "")
	_, err = c.ApplySandboxChanges(ctx, "gv", api.ReviewApply{})
	var e *Error
	if !errors.As(err, &e) || e.Code != CodeInvalid || e.Hint != "Name the paths to apply." {
		t.Errorf("apply all of a truncated diff: %#v", err)
	}
	if _, err := c.ApplySandboxChanges(ctx, "gv", api.ReviewApply{Paths: &[]string{"/elsewhere/a"}}); !errors.As(err, &e) || e.Code != CodeInvalid {
		t.Errorf("apply of a path out of the workspace: %#v", err)
	}
	// A relative path must pass the path rules of the daemon.
	for _, p := range []string{"../a", "a//b", "./a", `a\b`} {
		if _, err := c.SandboxDiff(ctx, "gv", &DiffOptions{Paths: []string{p}}); !errors.As(err, &e) || e.Code != CodeInvalid {
			t.Errorf("diff of the path %q: %#v", p, err)
		}
		if rc, err := c.SandboxPatch(ctx, "gv", &PatchOptions{Paths: []string{p}}); !errors.As(err, &e) || e.Code != CodeInvalid {
			if rc != nil {
				rc.Close()
			}
			t.Errorf("patch of the path %q: %#v", p, err)
		}
	}
	if _, err := c.SandboxDiff(ctx, "gv", &DiffOptions{Paths: []string{"a/"}}); err != nil {
		t.Errorf("diff of a folder path with a slash at the end: %v", err)
	}

	// A sandbox made in review mode has a review summary, its first mount
	// is the workspace as the review layer, and a create request cannot
	// set the review flag of a mount.
	ws, mode := "/home/u/rev", api.Review
	op, err := c.CreateSandbox(ctx, api.SandboxCreate{Agent: "claude", Name: ptr("made"), Workspace: &ws, Mode: &mode,
		Mounts: &[]api.Mount{{Source: "/data", Destination: "/data", ReadOnly: ptr(true), Review: ptr(true)}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	sb, err := c.GetSandbox(ctx, "made")
	if err != nil {
		t.Fatal(err)
	}
	if sb.Review == nil || sb.Review.Pending != 0 || len(sb.Mounts) != 2 || sb.Mounts[0].Source != filepath.FromSlash(ws) || sb.Mounts[0].Review == nil || !*sb.Mounts[0].Review ||
		sb.Mounts[1].Source != filepath.FromSlash("/data") || sb.Mounts[1].Review != nil {
		t.Errorf("sandbox made in review mode: review %+v, mounts %+v", sb.Review, sb.Mounts)
	}
}

// The fake reads an apply body of more than 1 MiB, as the daemon does, and
// refuses a body of more than 8 MiB.
func TestApplySandboxChangesLargeBody(t *testing.T) {
	c, srv := reviewFake(t)
	ctx := context.Background()
	expect := func(n int) *[]api.ReviewExpect {
		out := make([]api.ReviewExpect, n)
		for i := range out {
			out[i] = api.ReviewExpect{Path: "other/" + strings.Repeat("x", 80) + "/" + strconv.Itoa(i)}
		}
		return &out
	}
	// The expect items are not in the selected paths, so apply ignores
	// them.
	res, err := c.ApplySandboxChanges(ctx, "box", api.ReviewApply{Paths: &[]string{"a.go"}, DryRun: ptr(true), Expect: expect(20000)})
	if err != nil || res.Applied != 1 || len(res.Items) != 1 {
		t.Fatalf("apply with a body of about 2 MiB: %+v, %v", res, err)
	}
	if applies := srv.ReviewApplies("box"); len(applies) != 1 || len(*applies[0].Expect) != 20000 {
		t.Errorf("recorded applies %d", len(applies))
	}
	_, err = c.ApplySandboxChanges(ctx, "box", api.ReviewApply{Paths: &[]string{"a.go"}, DryRun: ptr(true), Expect: expect(90000)})
	var e *Error
	if !errors.As(err, &e) || e.Status != http.StatusRequestEntityTooLarge || e.Code != CodeInvalid {
		t.Errorf("apply with a body of about 9 MiB: %#v", err)
	}
}
