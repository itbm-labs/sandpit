package mcpserve

import (
	"fmt"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

const reviewPatch = "diff --git a/a.txt b/a.txt\n--- a/a.txt\n+++ b/a.txt\n@@ -1 +1 @@\n-old\n+new\x1b[2J\n" +
	"diff --git a/b.txt b/b.txt\nnew file mode 100644\n--- /dev/null\n+++ b/b.txt\n@@ -0,0 +1 @@\n+b\n"

// reviewHarness is a harness with a running sandbox "rv" in review mode
// that changed a.txt and added b.txt.
func reviewHarness(t *testing.T, opts Options) *harness {
	t.Helper()
	h := newHarness(t, opts)
	h.fake.AddSandbox(api.Sandbox{Name: "rv", Agent: "shell", Mode: api.Review, Workspace: ptr("/home/u/proj"), Review: &api.ReviewInfo{}})
	h.fake.SetReview("rv", api.ReviewDiff{
		Changes: []api.ReviewChange{
			{Path: "a.txt", Kind: "modified", OldDigest: ptr("sha256:aa"), NewDigest: ptr("sha256:a2"), LinesAdded: ptr(1), LinesDeleted: ptr(1)},
			{Path: "b.txt\u202e", Kind: "added", OldDigest: ptr("absent"), NewDigest: ptr("sha256:bb"), Notes: &[]string{"host-code"}},
		},
		Totals: api.ReviewTotals{Files: 2, Added: 1, Modified: 1, LinesAdded: 2, LinesDeleted: 1},
	}, reviewPatch)
	return h
}

func TestReviewDiff(t *testing.T) {
	h := reviewHarness(t, Options{})
	var out reviewDiffOut
	h.call("review_diff", map[string]any{"name": "rv", "stat": true, "patch": true}, &out)
	if out.Sandbox != "rv" || out.Workspace != "/home/u/proj" || out.Totals.Files != 2 || len(out.Changes) != 2 {
		t.Fatalf("diff = %+v", out)
	}
	a, b := out.Changes[0], out.Changes[1]
	if a.Path != "a.txt" || a.Kind != "modified" || a.OldDigest != "sha256:aa" || a.NewDigest != "sha256:a2" {
		t.Errorf("change a = %+v", a)
	}
	if strings.ContainsRune(b.Path, '\u202e') || b.Kind != "added" || len(b.Notes) != 1 || b.Notes[0] != "host-code" {
		t.Errorf("change b = %+v", b)
	}
	if strings.Contains(out.Patch, "\x1b") || !strings.Contains(out.Patch, "+new\n") || !strings.Contains(out.Patch, "+b\n") || out.PatchTruncated {
		t.Errorf("patch = %q", out.Patch)
	}
	// Without patch, the result has no patch.
	h.call("review_diff", map[string]any{"name": "rv"}, &out)
	if out.Patch != "" {
		t.Errorf("patch without the patch argument: %q", out.Patch)
	}
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"name": "rv", "context": 101}, "context must be"},
		{map[string]any{"name": "gone"}, "not found"},
		{map[string]any{"name": ""}, "name is required"},
	} {
		if msg := h.callErr("review_diff", tc.args); !strings.Contains(msg, tc.want) {
			t.Errorf("review_diff %v: error %q, want %q", tc.args, msg, tc.want)
		}
	}
}

func TestReviewDiffClone(t *testing.T) {
	h := newHarness(t, Options{})
	h.fake.AddSandbox(api.Sandbox{Name: "cl", Agent: "shell", Mode: api.Clone, Workspace: ptr("/home/u/proj"),
		Clone: &api.CloneInfo{Remote: "sandpit-cl", Ready: true}, SharedWith: &[]string{"other\x1b"}})
	h.fake.SetReview("cl", api.ReviewDiff{
		Clone:   &api.CloneDiff{Base: "aa", Head: "bb", Branch: ptr("main\x1b[2J"), Commits: 2, Uncommitted: true},
		Changes: []api.ReviewChange{{Path: "a.txt", Kind: "modified"}},
	}, reviewPatch)
	var out reviewDiffOut
	h.call("review_diff", map[string]any{"name": "cl"}, &out)
	if c := out.Clone; c == nil || c.Base != "aa" || c.Head != "bb" || c.Commits != 2 || !c.Uncommitted || strings.Contains(c.Branch, "\x1b") {
		t.Errorf("clone = %+v", out.Clone)
	}
	if out.Git != nil || out.Ignored != nil || len(out.Changes) != 1 {
		t.Errorf("diff = %+v", out)
	}
	var sb sandboxDetail
	h.call("sandbox_get", map[string]any{"name": "cl"}, &sb)
	if len(sb.SharedWith) != 1 || strings.Contains(sb.SharedWith[0], "\x1b") {
		t.Errorf("shared with %q", sb.SharedWith)
	}
}

func TestReviewDiffLimits(t *testing.T) {
	h := newHarness(t, Options{})
	h.fake.AddSandbox(api.Sandbox{Name: "rv", Agent: "shell", Mode: api.Review, Workspace: ptr("/w"), Review: &api.ReviewInfo{}})
	var changes []api.ReviewChange
	for i := range maxChanges + 3 {
		changes = append(changes, api.ReviewChange{Path: fmt.Sprintf("dir/f%03d.txt", i), Kind: "added"})
	}
	patch := "diff --git a/big b/big\n+" + strings.Repeat("y", maxPatchBytes) + "\n"
	h.fake.SetReview("rv", api.ReviewDiff{Changes: changes, Totals: api.ReviewTotals{Files: len(changes), Added: len(changes)}}, patch)
	var out reviewDiffOut
	h.call("review_diff", map[string]any{"name": "rv", "patch": true}, &out)
	if len(out.Changes) != maxChanges || out.OmittedChanges != 3 {
		t.Errorf("got %d changes and %d omitted", len(out.Changes), out.OmittedChanges)
	}
	if !out.PatchTruncated || len(out.Patch) != maxPatchBytes {
		t.Errorf("patch truncated %v with %d bytes", out.PatchTruncated, len(out.Patch))
	}
}

// TestReviewDiffReadScope checks that a read server lists the changes, and
// refuses the patch before it asks the daemon: the patch needs the run
// scope.
func TestReviewDiffReadScope(t *testing.T) {
	h := reviewHarness(t, Options{Scope: ScopeRead})
	var out reviewDiffOut
	h.call("review_diff", map[string]any{"name": "rv", "stat": true}, &out)
	if len(out.Changes) != 2 || out.Patch != "" {
		t.Errorf("diff = %+v", out)
	}
	if msg := h.callErr("review_diff", map[string]any{"name": "rv", "patch": true}); !strings.Contains(msg, "needs the run scope") {
		t.Errorf("error = %q", msg)
	}
	h.fake.Lock()
	defer h.fake.Unlock()
	for _, r := range h.fake.Requests {
		if strings.HasSuffix(r.Path, "/patch") {
			t.Errorf("the fake got the patch request %s %s", r.Method, r.Path)
		}
	}
}

func TestReviewApply(t *testing.T) {
	h := reviewHarness(t, Options{})
	var out reviewApplyOut
	h.call("review_apply", map[string]any{"name": "rv", "paths": []string{"a.txt"}, "dry_run": true}, &out)
	if !out.DryRun || len(out.Items) != 1 || out.Items[0].Status != "planned" {
		t.Errorf("dry run = %+v", out)
	}
	// Digests that are not the digests of the change: a conflict, and
	// nothing is written.
	h.call("review_apply", map[string]any{"name": "rv", "paths": []string{"a.txt"}, "expect": []map[string]string{{"path": "a.txt", "old_digest": "sha256:aa", "new_digest": "sha256:other"}}}, &out)
	if out.Applied != 0 || out.Conflicts != 1 {
		t.Errorf("stale expect = %+v", out)
	}
	h.call("review_apply", map[string]any{"name": "rv", "paths": []string{"a.txt"}, "expect": []map[string]string{{"path": "a.txt", "old_digest": "sha256:aa", "new_digest": "sha256:a2"}}}, &out)
	if out.Applied != 1 || out.Conflicts != 0 || len(out.Items) != 1 || out.Items[0].Status != "applied" {
		t.Errorf("apply = %+v", out)
	}
	applies := h.fake.ReviewApplies("rv")
	if len(applies) != 3 {
		t.Fatalf("got %d applies, want 3", len(applies))
	}
	last := applies[2]
	if last.Expect == nil || len(*last.Expect) != 1 || deref((*last.Expect)[0].NewDigest) != "sha256:a2" || deref(last.Overwrite) {
		t.Errorf("apply request = %+v", last)
	}
	if !deref(applies[0].DryRun) {
		t.Errorf("the dry run request has no dry_run: %+v", applies[0])
	}
	if msg := h.callErr("review_apply", map[string]any{"name": "gone"}); !strings.Contains(msg, "not found") {
		t.Errorf("error = %q", msg)
	}
}

func TestReviewDiscard(t *testing.T) {
	h := reviewHarness(t, Options{})
	var out reviewApplyOut
	h.call("review_apply", map[string]any{"name": "rv", "discard": true}, &out)
	if len(out.Items) != 2 {
		t.Errorf("discard = %+v", out)
	}
	for _, it := range out.Items {
		if it.Action != "discard" {
			t.Errorf("item = %+v", it)
		}
	}
	applies := h.fake.ReviewApplies("rv")
	if len(applies) != 1 || !deref(applies[0].Discard) {
		t.Errorf("applies = %+v", applies)
	}
}

// TestReviewHiddenChanges checks the counts of the changes that are not in
// the list, and the arguments that show them.
func TestReviewHiddenChanges(t *testing.T) {
	h := reviewHarness(t, Options{})
	var out reviewDiffOut
	h.call("review_diff", map[string]any{"name": "rv"}, &out)
	if out.Git != nil || out.Ignored != nil {
		t.Errorf("counts of no changes: %+v, %+v", out.Git, out.Ignored)
	}
	h.fake.SetReview("rv", api.ReviewDiff{
		Changes: []api.ReviewChange{{Path: "a.txt", Kind: "added"}},
		Git:     &api.ReviewGitChanges{Changes: 9, Commits: 2, CommitsUnknown: true, Stash: true},
		Ignored: &api.ReviewIgnoredChanges{Changes: 7, Paths: []api.ReviewIgnoredPath{{Path: "out\u202e", Changes: 6}}, MorePaths: 1},
	}, reviewPatch)
	h.call("review_diff", map[string]any{"name": "rv"}, &out)
	if out.Git == nil || *out.Git != (reviewGit{Changes: 9, Commits: 2, CommitsUnknown: true, Stash: true}) {
		t.Errorf("git = %+v", out.Git)
	}
	if ig := out.Ignored; ig == nil || ig.Changes != 7 || ig.MorePaths != 1 || len(ig.Paths) != 1 ||
		!strings.HasPrefix(ig.Paths[0], "out") || strings.ContainsRune(ig.Paths[0], '\u202e') {
		t.Errorf("ignored = %+v", out.Ignored)
	}
	h.call("review_diff", map[string]any{"name": "rv", "git": true, "ignored": true, "patch": true}, &out)
	if n := len(h.fake.RequestsTo("GET", "/v1/sandboxes/rv/diff")); n != 3 {
		t.Fatalf("%d diff requests", n)
	}
	if q := h.fake.RequestsTo("GET", "/v1/sandboxes/rv/diff")[2].Query; !strings.Contains(q, "git=true") || !strings.Contains(q, "ignored=true") {
		t.Errorf("diff query %q", q)
	}
	if r := h.fake.RequestsTo("GET", "/v1/sandboxes/rv/diff/patch"); len(r) != 1 || !strings.Contains(r[0].Query, "ignored=true") {
		t.Errorf("patch requests %+v", r)
	}
	var res reviewApplyOut
	h.call("review_apply", map[string]any{"name": "rv", "dry_run": true}, &res)
	if res.Git == nil || res.Git.Commits != 2 || res.Ignored == nil || res.Ignored.Changes != 7 {
		t.Errorf("apply = %+v", res)
	}
	h.call("review_apply", map[string]any{"name": "rv", "dry_run": true, "ignored": true}, &res)
	if a := h.fake.ReviewApplies("rv"); len(a) != 2 || a[0].Ignored != nil || !deref(a[1].Ignored) {
		t.Errorf("applies = %+v", a)
	}
}

func TestReviewMerge(t *testing.T) {
	h := reviewHarness(t, Options{})
	h.fake.SetReview("rv", api.ReviewDiff{Changes: []api.ReviewChange{
		{Path: "a.txt", Kind: "modified", Conflict: ptr("the host file changed after the sandbox read it")},
		{Path: "b.bin", Kind: "modified", Conflict: ptr("the host file changed after the sandbox read it"), Binary: ptr(true)},
	}}, reviewPatch)
	var out reviewApplyOut
	h.call("review_apply", map[string]any{"name": "rv", "merge": true, "skip_conflicts": true}, &out)
	if out.Applied != 1 || out.Conflicts != 1 || len(out.Items) != 2 || out.Items[0].Action != "merge" || out.Items[0].Status != "applied" || out.Items[1].Status != "conflict" {
		t.Errorf("apply = %+v", out)
	}
	if a := h.fake.ReviewApplies("rv"); len(a) != 1 || !deref(a[0].Merge) || !deref(a[0].SkipConflicts) || a[0].ConflictMarkers != nil || a[0].Overwrite != nil {
		t.Errorf("applies = %+v", a)
	}
}
