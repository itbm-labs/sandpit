package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/overlay"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// fakeReview is the review mode data of fakeManager.
type fakeReview struct {
	// diff is the answer of Diff. Nil gives no changes.
	diff *review.Diff
	// patch is the stream of Patch. patchErr, when set, is the error of
	// the Read after the patch.
	patch    []byte
	patchErr error
	// result and applyErr are the answer of Apply.
	result   *review.ApplyResult
	applyErr error
	// The calls.
	diffs   []sandbox.DiffOptions
	patches []sandbox.PatchOptions
	applies []review.ApplyRequest
}

func (m *fakeManager) Diff(_ context.Context, key string, o sandbox.DiffOptions) (*review.Diff, error) {
	if err := m.check("Diff"); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.findLocked(key) == nil {
		return nil, notFoundErr("sandbox", key)
	}
	m.review.diffs = append(m.review.diffs, o)
	if m.review.diff == nil {
		return &review.Diff{}, nil
	}
	d := *m.review.diff
	return &d, nil
}

func (m *fakeManager) Patch(_ context.Context, key string, o sandbox.PatchOptions) (io.ReadCloser, error) {
	if err := m.check("Patch"); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.findLocked(key) == nil {
		return nil, notFoundErr("sandbox", key)
	}
	m.review.patches = append(m.review.patches, o)
	var r io.Reader = bytes.NewReader(m.review.patch)
	if err := m.review.patchErr; err != nil {
		r = io.MultiReader(r, errReader{err})
	}
	return io.NopCloser(r), nil
}

func (m *fakeManager) Apply(_ context.Context, key string, req review.ApplyRequest) (*review.ApplyResult, error) {
	if err := m.check("Apply"); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.findLocked(key) == nil {
		return nil, notFoundErr("sandbox", key)
	}
	m.review.applies = append(m.review.applies, req)
	res := m.review.result
	if res == nil {
		res = &review.ApplyResult{Items: []review.ApplyItem{}}
	}
	c := *res
	c.Items = append([]review.ApplyItem(nil), res.Items...)
	return &c, m.review.applyErr
}

// errReader is a reader that fails.
type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

// reviewBox adds a sandbox in review mode to the fake manager.
func reviewBox(m *fakeManager) *sandbox.Sandbox {
	sb := &sandbox.Sandbox{
		ID: "0123456789ab", Name: "box", Agent: "claude", Mode: sandbox.ModeReview, State: sandbox.StateRunning,
		Backend: "gvisor", Workspace: "/home/u/proj", CreatedAt: time.Now().UTC(),
		Mounts: []backend.Mount{{Source: "/home/u/proj", Destination: "/home/u/proj", ReadOnly: true, Review: true}},
		Review: &review.State{Pending: 4, Folders: 1, CheckedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)},
	}
	m.add(sb)
	return sb
}

// sampleDiff is a diff with one change of each kind.
func sampleDiff() *review.Diff {
	sum := strings.Repeat("ab", 32)
	return &review.Diff{
		Changes: []review.Change{
			{Path: "a.go", Kind: review.KindAdded, New: &review.Side{Type: review.TypeFile, Mode: 0o755, Size: 12, SHA256: sum},
				LinesAdded: 3, Notes: []string{review.NoteExecutable}, OldDigest: review.DigestAbsent, NewDigest: "sha256:" + sum},
			{Path: "bin/tool", Kind: review.KindModified, Binary: true,
				Old: &review.Side{Type: review.TypeFile, Mode: 0o644, Size: 9}, New: &review.Side{Type: review.TypeFile, Mode: 0o644, Size: 10},
				Conflict: "the host file changed after the sandbox read it"},
			{Path: "docs", Kind: review.KindModified, Old: &review.Side{Type: review.TypeDir, Mode: 0o755},
				New: &review.Side{Type: review.TypeDir, Mode: 0o700}, Notes: []string{review.NoteMode}, OldDigest: "dir", NewDigest: "dir"},
			{Path: "gone.txt", Kind: review.KindDeleted, Old: &review.Side{Type: review.TypeFile, Mode: 0o644, Size: 0},
				LinesDeleted: 2, NewDigest: review.DigestAbsent},
			{Path: "out", Kind: review.KindTypeChanged, Old: &review.Side{Type: review.TypeDir, Mode: 0o755},
				New: &review.Side{Type: review.TypeSymlink, Link: "/etc"}, Refused: "the link points out of the workspace"},
		},
		Truncated: true,
		Hidden:    7,
		Warnings:  []string{"the sandbox has a FIFO at \"p\""},
	}
}

func TestReviewDiff(t *testing.T) {
	h := newHarness(t)
	m := h.withFakeManager()
	reviewBox(m)
	m.review.diff = sampleDiff()

	var d api.ReviewDiff
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/box/diff?path=a.go&path=%2Fhome%2Fu%2Fproj%2Fdocs&stat=true&git=true&ignored=true", nil, &d)
	if want := (sandbox.DiffOptions{Paths: []string{"a.go", "/home/u/proj/docs"}, Stat: true, Git: true, Ignored: true}); !reflect.DeepEqual(m.review.diffs[0], want) {
		t.Errorf("Diff options %+v, want %+v", m.review.diffs[0], want)
	}
	if d.Sandbox != "box" || d.Workspace != "/home/u/proj" || len(d.Changes) != 5 {
		t.Fatalf("diff %+v", d)
	}
	wantTotals := api.ReviewTotals{Files: 5, Added: 1, Modified: 2, Deleted: 1, TypeChanged: 1, Conflicts: 1, Refused: 1, LinesAdded: 3, LinesDeleted: 2}
	if d.Totals != wantTotals {
		t.Errorf("totals %+v, want %+v", d.Totals, wantTotals)
	}
	if deref(d.Truncated) != true || deref(d.Hidden) != 7 || d.Warnings == nil || (*d.Warnings)[0] != `the sandbox has a FIFO at "p"` {
		t.Errorf("truncated %v, hidden %v, warnings %v", d.Truncated, d.Hidden, d.Warnings)
	}
	a := d.Changes[0]
	if a.Path != "a.go" || a.Kind != api.ReviewChangeKindAdded || a.Old != nil || a.New == nil ||
		a.New.Type != api.ReviewSideTypeFile || deref(a.New.Mode) != 0o755 || deref(a.New.Size) != 12 ||
		deref(a.New.Sha256) != strings.Repeat("ab", 32) || a.New.Link != nil ||
		deref(a.OldDigest) != "absent" || deref(a.NewDigest) != "sha256:"+strings.Repeat("ab", 32) ||
		deref(a.LinesAdded) != 3 || a.LinesDeleted == nil || deref(a.LinesDeleted) != 0 ||
		a.Notes == nil || (*a.Notes)[0] != "executable" || a.Binary != nil || a.Conflict != nil || a.Refused != nil {
		t.Errorf("added change %+v", a)
	}
	bin := d.Changes[1]
	if deref(bin.Binary) != true || bin.LinesAdded != nil || bin.LinesDeleted != nil ||
		deref(bin.Conflict) != "the host file changed after the sandbox read it" || deref(bin.Old.Size) != 9 {
		t.Errorf("binary change %+v", bin)
	}
	dir := d.Changes[2]
	if dir.New.Type != api.ReviewSideTypeDir || deref(dir.New.Mode) != 0o700 || dir.New.Size != nil || deref(dir.OldDigest) != "dir" {
		t.Errorf("folder change %+v", dir)
	}
	del := d.Changes[3]
	if del.Kind != api.ReviewChangeKindDeleted || del.New != nil || deref(del.Old.Size) != 0 || del.Old.Size == nil || deref(del.LinesDeleted) != 2 {
		t.Errorf("deleted change %+v", del)
	}
	lk := d.Changes[4]
	if lk.Kind != api.ReviewChangeKindTypeChanged || lk.New.Type != api.ReviewSideTypeSymlink || deref(lk.New.Link) != "/etc" ||
		lk.New.Mode != nil || lk.New.Size != nil || deref(lk.Refused) != "the link points out of the workspace" {
		t.Errorf("link change %+v", lk)
	}

	// Without stat, no change has line counts.
	var plain api.ReviewDiff
	_, body := h.do("GET", "/v1/sandboxes/0123456789ab/diff", nil)
	if err := json.Unmarshal(body, &plain); err != nil {
		t.Fatal(err)
	}
	for _, c := range plain.Changes {
		if c.LinesAdded != nil || c.LinesDeleted != nil {
			t.Errorf("change %s of a diff without stat has line counts", c.Path)
		}
	}
	if !bytes.Contains(body, []byte(`"mode":493`)) {
		t.Errorf("diff has no mode 0755 as a number: %s", body)
	}
	if want := (sandbox.DiffOptions{}); !reflect.DeepEqual(m.review.diffs[1], want) {
		t.Errorf("Diff options %+v, want %+v", m.review.diffs[1], want)
	}

	// No changes give an empty list, not null.
	m.review.diff = nil
	_, body = h.do("GET", "/v1/sandboxes/box/diff", nil)
	if !bytes.Contains(body, []byte(`"changes":[]`)) {
		t.Errorf("empty diff %s", body)
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/sandboxes/box/diff?stat=maybe", nil)
	h.expectError(http.StatusNotFound, "not_found", "GET", "/v1/sandboxes/nope/diff", nil)
}

func TestReviewNoManager(t *testing.T) {
	h := newHarness(t)
	h.expectError(http.StatusServiceUnavailable, "unavailable", "GET", "/v1/sandboxes/box/diff", nil)
	h.expectError(http.StatusServiceUnavailable, "unavailable", "GET", "/v1/sandboxes/box/diff/patch", nil)
	h.expectError(http.StatusServiceUnavailable, "unavailable", "POST", "/v1/sandboxes/box/apply", map[string]any{})
}

func TestReviewErrors(t *testing.T) {
	h := newHarness(t)
	m := h.withFakeManager()
	reviewBox(m)
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{&sandbox.Error{Code: sandbox.CodeInvalid, Message: "sandbox box is not in review mode", Hint: "Make a sandbox with --mode review."}, 400, "invalid_argument"},
		{&sandbox.Error{Code: sandbox.CodeConflict, Message: "sandbox box is not running", Hint: "Start the sandbox: sandpit start box"}, 409, "conflict"},
		{&sandbox.Error{Code: sandbox.CodeUnavailable, Message: "the guest agent cannot read the changes"}, 503, "unavailable"},
		{&sandbox.Error{Code: sandbox.CodeForbidden, Message: "the workspace is now a symbolic link"}, 403, "forbidden"},
	} {
		m.mu.Lock()
		m.errs["Diff"], m.errs["Patch"], m.errs["Apply"] = c.err, c.err, c.err
		m.mu.Unlock()
		var se *sandbox.Error
		errors.As(c.err, &se)
		for _, r := range []struct{ method, path string }{
			{"GET", "/v1/sandboxes/box/diff"},
			{"GET", "/v1/sandboxes/box/diff/patch"},
			{"POST", "/v1/sandboxes/box/apply"},
		} {
			var body any
			if r.method == "POST" {
				body = map[string]any{}
			}
			e := h.expectError(c.status, c.code, r.method, r.path, body)
			if e.Message != se.Message || deref(e.Hint) != se.Hint {
				t.Errorf("%s %s: error %+v, want %+v", r.method, r.path, e, se)
			}
		}
	}
}

func TestReviewPatch(t *testing.T) {
	h := newHarness(t)
	m := h.withFakeManager()
	reviewBox(m)
	m.review.patch = []byte("diff --git a/a.go b/a.go\nnew file mode 100644\n--- /dev/null\n+++ b/a.go\n@@ -0,0 +1 @@\n+package a\n")
	resp, body := h.do("GET", "/v1/sandboxes/box/diff/patch?path=a.go&context=0", nil)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, m.review.patch) {
		t.Fatalf("patch %d %q", resp.StatusCode, body)
	}
	for k, v := range map[string]string{"Content-Type": "text/x-diff; charset=utf-8", "Cache-Control": "no-store", "X-Content-Type-Options": "nosniff"} {
		if got := resp.Header.Get(k); got != v {
			t.Errorf("header %s %q, want %q", k, got, v)
		}
	}
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/box/diff/patch?binary=true&git=true&ignored=true", nil, nil)
	want := []sandbox.PatchOptions{{Paths: []string{"a.go"}, Context: 0}, {Context: review.DefaultContext, Binary: true, Git: true, Ignored: true}}
	if !reflect.DeepEqual(m.review.patches, want) {
		t.Errorf("Patch options %+v, want %+v", m.review.patches, want)
	}
	for _, q := range []string{"context=-1", "context=101", "context=many"} {
		h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/sandboxes/box/diff/patch?"+q, nil)
	}
	if len(m.review.patches) != 2 {
		t.Errorf("Patch called %d times, want 2", len(m.review.patches))
	}
	h.expectError(http.StatusNotFound, "not_found", "GET", "/v1/sandboxes/nope/diff/patch", nil)
}

// POST diff/patch takes the options in the body, and gives the expect
// items to the manager.
func TestReviewPatchPost(t *testing.T) {
	h := newHarness(t)
	m := h.withFakeManager()
	reviewBox(m)
	m.review.patch = []byte("diff --git a/a.go b/a.go\n")
	body := map[string]any{
		"paths":   []string{"a.go"},
		"context": 1,
		"binary":  true,
		"git":     true,
		"ignored": true,
		"expect":  []map[string]any{{"path": "a.go", "old_digest": "absent", "new_digest": "sha256:" + strings.Repeat("ab", 32)}},
	}
	resp, got := h.do("POST", "/v1/sandboxes/box/diff/patch", body)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(got, m.review.patch) {
		t.Fatalf("patch %d %q", resp.StatusCode, got)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/x-diff; charset=utf-8" {
		t.Errorf("Content-Type %q", ct)
	}
	h.expect(http.StatusOK, "POST", "/v1/sandboxes/box/diff/patch", map[string]any{}, nil)
	want := []sandbox.PatchOptions{
		{Paths: []string{"a.go"}, Context: 1, Binary: true, Git: true, Ignored: true, Expect: []review.Expect{{Path: "a.go", OldDigest: "absent", NewDigest: "sha256:" + strings.Repeat("ab", 32)}}},
		{Context: review.DefaultContext},
	}
	if !reflect.DeepEqual(m.review.patches, want) {
		t.Errorf("Patch options %+v, want %+v", m.review.patches, want)
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/sandboxes/box/diff/patch", map[string]any{"context": 101})
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/sandboxes/box/diff/patch", map[string]any{"other": 1})
	m.mu.Lock()
	m.errs["Patch"] = &sandbox.Error{Code: sandbox.CodeConflict, Message: "the changes are not the changes of the diff that you saw"}
	m.mu.Unlock()
	h.expectError(http.StatusConflict, "conflict", "POST", "/v1/sandboxes/box/diff/patch", body)
	if len(m.review.patches) != 2 {
		t.Errorf("Patch called %d times, want 2", len(m.review.patches))
	}
}

// A patch that fails after the status breaks the connection, so the
// client never takes a cut patch for a complete one. The log tells the
// error, and never the patch content.
func TestReviewPatchFailsAfterStatus(t *testing.T) {
	h := newHarness(t)
	m := h.withFakeManager()
	reviewBox(m)
	// The patch is larger than the buffer of the HTTP server, so the
	// status goes out before the error.
	m.review.patch = []byte("diff --git a/a.go b/a.go\n" + strings.Repeat("+secret-content-line\n", 10000))
	m.review.patchErr = &sandbox.Error{Code: sandbox.CodeInvalid, Message: "the patch of sandbox box is larger than 256 MiB"}
	resp, err := h.ts.Client().Get(h.ts.URL + "/v1/sandboxes/box/diff/patch")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if _, err := io.ReadAll(resp.Body); err == nil {
		t.Fatal("the read of a cut patch did not fail")
	}
	logs := waitLog(t, h, "the patch of a sandbox stopped")
	if !strings.Contains(logs, "larger than 256 MiB") || strings.Contains(logs, "secret-content-line") {
		t.Errorf("logs %s", logs)
	}

	// The SDK gives the error from the read of the stream.
	c := serveLocal(t, h)
	rc, err := c.SandboxPatch(context.Background(), "box", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if _, err := io.ReadAll(rc); err == nil {
		t.Fatal("the SDK read of a cut patch did not fail")
	}

	// A small patch fails before the status goes out: the client gets no
	// answer at all.
	m.mu.Lock()
	m.review.patch = []byte("diff --git a/a.go b/a.go\n")
	m.mu.Unlock()
	if rc, err := c.SandboxPatch(context.Background(), "box", nil); err == nil {
		_, err = io.ReadAll(rc)
		rc.Close()
		if err == nil {
			t.Fatal("a cut small patch gave no error")
		}
	}
}

// waitLog waits until the server log has text, and returns the log.
func waitLog(t *testing.T, h *harness, text string) string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		logs := h.logs.String()
		if strings.Contains(logs, text) {
			return logs
		}
		if time.Now().After(deadline) {
			t.Fatalf("the log has no %q: %s", text, logs)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestReviewApply(t *testing.T) {
	h := newHarness(t)
	m := h.withFakeManager()
	reviewBox(m)
	m.review.result = &review.ApplyResult{
		Items: []review.ApplyItem{
			{Path: "a.go", Action: review.ActionWrite, Status: review.StatusPlanned},
			{Path: "out", Action: review.ActionSymlink, Status: review.StatusRefused, Reason: "the link points out of the workspace"},
			{Path: "x", Action: review.ActionDelete, Status: review.StatusConflict, Reason: "the host entry is not the entry of the diff that you saw"},
			{Path: "y", Action: review.ActionMerge, Status: review.StatusPlanned, Reason: "markers", MergeConflicts: 2},
		},
		DryRun: true, Applied: 1, Refused: 1, Conflicts: 1,
		Git:     review.GitChanges{Changes: 4, Commits: 2, Stash: true},
		Ignored: review.IgnoredChanges{Changes: 3, Paths: []review.IgnoredPath{{Path: "dist", Changes: 2}}, MorePaths: 1},
	}
	sum := "sha256:" + strings.Repeat("0f", 32)
	body := map[string]any{
		"paths":     []string{"a.go", "out/"},
		"dry_run":   true,
		"overwrite": true,
		"ignored":   true,
		"expect":    []map[string]any{{"path": "a.go", "old_digest": "absent", "new_digest": sum}, {"path": "x"}},
	}
	var res api.ReviewApplyResult
	h.expect(http.StatusOK, "POST", "/v1/sandboxes/box/apply", body, &res)
	wantReq := review.ApplyRequest{
		Paths: []string{"a.go", "out/"}, DryRun: true, Overwrite: true, Ignored: true,
		Expect: []review.Expect{{Path: "a.go", OldDigest: "absent", NewDigest: sum}, {Path: "x"}},
	}
	if !reflect.DeepEqual(m.review.applies[0], wantReq) {
		t.Errorf("Apply request %+v, want %+v", m.review.applies[0], wantReq)
	}
	wantRes := api.ReviewApplyResult{
		Items: []api.ReviewApplyItem{
			{Path: "a.go", Action: api.ReviewApplyItemActionWrite, Status: api.ReviewApplyItemStatusPlanned},
			{Path: "out", Action: api.ReviewApplyItemActionSymlink, Status: api.ReviewApplyItemStatusRefused, Reason: ptr("the link points out of the workspace")},
			{Path: "x", Action: api.ReviewApplyItemActionDelete, Status: api.ReviewApplyItemStatusConflict, Reason: ptr("the host entry is not the entry of the diff that you saw")},
			{Path: "y", Action: api.ReviewApplyItemActionMerge, Status: api.ReviewApplyItemStatusPlanned, Reason: ptr("markers"), MergeConflicts: ptr(2)},
		},
		DryRun: true, Applied: 1, Refused: 1, Conflicts: 1,
		Git:     &api.ReviewGitChanges{Changes: 4, Commits: 2, Stash: true},
		Ignored: &api.ReviewIgnoredChanges{Changes: 3, Paths: []api.ReviewIgnoredPath{{Path: "dist", Changes: 2}}, MorePaths: 1},
	}
	if !reflect.DeepEqual(res, wantRes) {
		t.Errorf("result %+v, want %+v", res, wantRes)
	}

	h.expect(http.StatusOK, "POST", "/v1/sandboxes/box/apply", map[string]any{"merge": true, "conflict_markers": true, "skip_conflicts": true}, nil)
	if got, want := m.review.applies[1], (review.ApplyRequest{Merge: true, ConflictMarkers: true, SkipConflicts: true}); !reflect.DeepEqual(got, want) {
		t.Errorf("Apply request %+v, want %+v", got, want)
	}
	m.review.applies = m.review.applies[:1]

	// An empty body object applies all changes. A result with no items
	// has an empty list.
	m.review.result = &review.ApplyResult{}
	_, raw := h.do("POST", "/v1/sandboxes/box/apply", map[string]any{"discard": true})
	if !bytes.Contains(raw, []byte(`"items":[]`)) {
		t.Errorf("answer %s", raw)
	}
	if got := m.review.applies[1]; !got.Discard || got.Paths != nil || got.Expect != nil {
		t.Errorf("Apply request %+v", got)
	}

	// Bad bodies.
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/sandboxes/box/apply", nil)
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/sandboxes/box/apply", map[string]any{"colour": "blue"})
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/sandboxes/box/apply", `{"paths": "a.go"}`)
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/sandboxes/box/apply", `{} {}`)
	h.expectError(http.StatusUnsupportedMediaType, "invalid_argument", "POST", "/v1/sandboxes/box/apply", []byte("{}"),
		"Content-Type", "text/plain")
	h.expectError(http.StatusNotFound, "not_found", "POST", "/v1/sandboxes/nope/apply", map[string]any{})
	if len(m.review.applies) != 2 {
		t.Errorf("Apply called %d times, want 2", len(m.review.applies))
	}
}

// When an error stops an apply that changed the host, the answer is the
// error, and its hint tells how many changes the apply did.
func TestReviewApplyErrorAfterChanges(t *testing.T) {
	h := newHarness(t)
	m := h.withFakeManager()
	reviewBox(m)
	m.review.result = &review.ApplyResult{Applied: 2, Items: []review.ApplyItem{
		{Path: "a", Action: review.ActionWrite, Status: review.StatusApplied},
		{Path: "b", Action: review.ActionWrite, Status: review.StatusApplied},
		{Path: "c", Action: review.ActionWrite, Status: review.StatusSkipped, Reason: "an error stopped the apply at this change"},
	}}
	m.review.applyErr = &sandbox.Error{Code: sandbox.CodeInternal, Message: "cannot apply the changes of sandbox box: no space left on device",
		Hint: "Try again. The agent can change files while Sandpit reads them."}
	e := h.expectError(http.StatusInternalServerError, "internal", "POST", "/v1/sandboxes/0123456789ab/apply", map[string]any{}, "Idempotency-Key", "k-err")
	want := "Try again. The agent can change files while Sandpit reads them. Before the error, the apply copied 2 changes to the host. See the changes that are left with: sandpit diff box"
	if e.Message != "cannot apply the changes of sandbox box: no space left on device" || deref(e.Hint) != want {
		t.Errorf("error %+v, hint %q", e, deref(e.Hint))
	}
	// A 5xx answer is not kept: the same key runs the apply again.
	h.expectError(http.StatusInternalServerError, "internal", "POST", "/v1/sandboxes/0123456789ab/apply", map[string]any{}, "Idempotency-Key", "k-err")
	if len(m.review.applies) != 2 {
		t.Errorf("Apply called %d times, want 2", len(m.review.applies))
	}
	// A discard tells the discarded changes.
	m.review.applyErr = &sandbox.Error{Code: sandbox.CodeUnavailable, Message: "the request was cancelled"}
	e = h.expectError(http.StatusServiceUnavailable, "unavailable", "POST", "/v1/sandboxes/box/apply", map[string]any{"discard": true})
	if want := "Before the error, the apply discarded 2 changes. See the changes that are left with: sandpit diff box"; deref(e.Hint) != want {
		t.Errorf("hint %q, want %q", deref(e.Hint), want)
	}
	// With no change done, the error stays as it is.
	m.review.result = &review.ApplyResult{}
	e = h.expectError(http.StatusServiceUnavailable, "unavailable", "POST", "/v1/sandboxes/box/apply", map[string]any{})
	if e.Hint != nil {
		t.Errorf("hint %q", *e.Hint)
	}
	m.review.result = nil
	m.mu.Lock()
	m.errs["Apply"] = &sandbox.Error{Code: sandbox.CodeInvalid, Message: "no change matches the path \"x\"", Hint: "See the changes with: sandpit diff box"}
	m.mu.Unlock()
	e = h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/sandboxes/box/apply", map[string]any{"paths": []string{"x"}})
	if deref(e.Hint) != "See the changes with: sandpit diff box" {
		t.Errorf("hint %q", deref(e.Hint))
	}
}

// bigApply returns an apply body with n paths of about 100 bytes each.
func bigApply(n int) []byte {
	paths := make([]string, n)
	for i := range paths {
		paths[i] = fmt.Sprintf("src/%s/file-%06d.go", strings.Repeat("d", 80), i)
	}
	b, err := json.Marshal(map[string]any{"paths": paths, "dry_run": true})
	if err != nil {
		panic(err)
	}
	return b
}

// The body of an apply can be up to 8 MiB, with and without an
// Idempotency-Key. Other requests keep the limit of 1 MiB.
func TestReviewApplyBodyLimit(t *testing.T) {
	h := newHarness(t)
	m := h.withFakeManager()
	reviewBox(m)
	big := bigApply(30000) // about 3 MiB
	if len(big) <= maxJSONBody || len(big) > maxApplyBody {
		t.Fatalf("body of %d bytes", len(big))
	}
	for i, hdr := range [][]string{{"Content-Type", "application/json"}, {"Content-Type", "application/json", "Idempotency-Key", "big-1"}} {
		h.expect(http.StatusOK, "POST", "/v1/sandboxes/box/apply", big, nil, hdr...)
		if got := len(m.review.applies[i].Paths); got != 30000 {
			t.Errorf("request %d: Apply got %d paths", i, got)
		}
	}
	tooBig := bigApply(90000) // about 9 MiB
	if len(tooBig) <= maxApplyBody {
		t.Fatalf("body of %d bytes", len(tooBig))
	}
	for _, hdr := range [][]string{{"Content-Type", "application/json"}, {"Content-Type", "application/json", "Idempotency-Key", "big-2"}} {
		h.expectError(http.StatusRequestEntityTooLarge, "invalid_argument", "POST", "/v1/sandboxes/box/apply", tooBig, hdr...)
	}
	if len(m.review.applies) != 2 {
		t.Errorf("Apply called %d times, want 2", len(m.review.applies))
	}
	// Another POST with a key keeps the limit of 1 MiB.
	rule := []byte(`{"host": "` + strings.Repeat("a", 2<<20) + `", "decision": "allow"}`)
	h.expectError(http.StatusRequestEntityTooLarge, "invalid_argument", "POST", "/v1/policy/rules", rule,
		"Content-Type", "application/json", "Idempotency-Key", "rule-1")
}

func TestBodyLimit(t *testing.T) {
	for _, c := range []struct {
		method, target string
		want           int64
	}{
		{"POST", "/v1/sandboxes/box/apply", maxApplyBody},
		{"POST", "/v1/sandboxes/0123456789ab/apply?x=1", maxApplyBody},
		{"POST", "/v1/sandboxes/a%2Fb/apply", maxApplyBody},
		{"GET", "/v1/sandboxes/box/apply", maxJSONBody},
		{"POST", "/v1/sandboxes//apply", maxJSONBody},
		{"POST", "/v1/sandboxes/box/apply/x", maxJSONBody},
		{"POST", "/v1/sandboxes/box/exec", maxJSONBody},
		{"POST", "/v1/sandboxes/apply", maxJSONBody},
		{"POST", "/v2/sandboxes/box/apply", maxJSONBody},
		{"POST", "/v1/sandboxes/box/diff/patch", maxApplyBody},
		{"GET", "/v1/sandboxes/box/diff/patch", maxJSONBody},
		{"POST", "/v1/sandboxes/box/diff", maxJSONBody},
	} {
		r, err := http.NewRequest(c.method, "http://sandpitd"+c.target, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := bodyLimit(r); got != c.want {
			t.Errorf("%s %s: limit %d, want %d", c.method, c.target, got, c.want)
		}
	}
}

// A repeated apply with the same Idempotency-Key gets the first answer
// again, and the manager applies only once.
func TestReviewApplyIdempotency(t *testing.T) {
	h := newHarness(t)
	m := h.withFakeManager()
	reviewBox(m)
	m.review.result = &review.ApplyResult{Applied: 1, Items: []review.ApplyItem{{Path: "a.go", Action: review.ActionWrite, Status: review.StatusApplied}}}
	body := map[string]any{"paths": []string{"a.go"}}
	_, first := h.do("POST", "/v1/sandboxes/box/apply", body, "Idempotency-Key", "apply-1")
	m.review.result = &review.ApplyResult{Applied: 0, Items: []review.ApplyItem{}}
	resp, again := h.do("POST", "/v1/sandboxes/box/apply", body, "Idempotency-Key", "apply-1")
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Idempotent-Replayed") != "true" || !bytes.Equal(first, again) {
		t.Fatalf("replay %d %v: %s, want %s", resp.StatusCode, resp.Header, again, first)
	}
	if len(m.review.applies) != 1 {
		t.Fatalf("Apply called %d times, want 1", len(m.review.applies))
	}
	// The same key with another body is a conflict.
	h.expectError(http.StatusConflict, "conflict", "POST", "/v1/sandboxes/box/apply", map[string]any{"paths": []string{"b.go"}},
		"Idempotency-Key", "apply-1")
	// A large body replays too.
	big := bigApply(20000)
	h.expect(http.StatusOK, "POST", "/v1/sandboxes/box/apply", big, nil, "Content-Type", "application/json", "Idempotency-Key", "apply-big")
	resp = h.expect(http.StatusOK, "POST", "/v1/sandboxes/box/apply", big, nil, "Content-Type", "application/json", "Idempotency-Key", "apply-big")
	if resp.Header.Get("Idempotent-Replayed") != "true" || len(m.review.applies) != 2 {
		t.Errorf("large replay: header %q, %d calls", resp.Header.Get("Idempotent-Replayed"), len(m.review.applies))
	}

	// The SDK sends a key, and a repeated call with the key of the
	// context gets the first answer.
	c := serveLocal(t, h)
	ctx := client.WithIdempotencyKey(context.Background(), "sdk-apply-1")
	m.review.result = &review.ApplyResult{Applied: 1, Items: []review.ApplyItem{{Path: "a.go", Action: review.ActionWrite, Status: review.StatusApplied}}}
	r1, err := c.ApplySandboxChanges(ctx, "box", api.ReviewApply{Paths: &[]string{"a.go"}})
	if err != nil {
		t.Fatal(err)
	}
	m.review.result = &review.ApplyResult{Items: []review.ApplyItem{}}
	r2, err := c.ApplySandboxChanges(ctx, "box", api.ReviewApply{Paths: &[]string{"a.go"}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r1, r2) || r1.Applied != 1 || len(m.review.applies) != 3 {
		t.Errorf("SDK replay %+v, %+v, %d calls", r1, r2, len(m.review.applies))
	}
}

// The SDK against the server with the fake manager.
func TestReviewSDK(t *testing.T) {
	h := newHarness(t)
	m := h.withFakeManager()
	reviewBox(m)
	m.review.diff = sampleDiff()
	m.review.patch = []byte("diff --git a/a.go b/a.go\n")
	c := serveLocal(t, h)
	ctx := context.Background()

	d, err := c.SandboxDiff(ctx, "box", &client.DiffOptions{Paths: []string{"a.go", "docs/"}, Stat: true, Git: true, Ignored: true})
	if err != nil {
		t.Fatal(err)
	}
	if d.Sandbox != "box" || len(d.Changes) != 5 || d.Totals.LinesAdded != 3 {
		t.Errorf("diff %+v", d)
	}
	if want := (sandbox.DiffOptions{Paths: []string{"a.go", "docs/"}, Stat: true, Git: true, Ignored: true}); !reflect.DeepEqual(m.review.diffs[0], want) {
		t.Errorf("Diff options %+v, want %+v", m.review.diffs[0], want)
	}
	if _, err := c.SandboxDiff(ctx, "box", nil); err != nil {
		t.Fatal(err)
	}

	n := 7
	rc, err := c.SandboxPatch(ctx, "box", &client.PatchOptions{Paths: []string{"a.go"}, Context: &n, Binary: true, Git: true, Ignored: true})
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || !bytes.Equal(got, m.review.patch) {
		t.Errorf("patch %q, %v", got, err)
	}
	if want := (sandbox.PatchOptions{Paths: []string{"a.go"}, Context: 7, Binary: true, Git: true, Ignored: true}); !reflect.DeepEqual(m.review.patches[0], want) {
		t.Errorf("Patch options %+v, want %+v", m.review.patches[0], want)
	}

	m.review.result = &review.ApplyResult{Applied: 1, Items: []review.ApplyItem{{Path: "a.go", Action: review.ActionDiscard, Status: review.StatusApplied}}}
	res, err := c.ApplySandboxChanges(ctx, "box", api.ReviewApply{Paths: &[]string{"a.go"}, Discard: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 1 || res.Items[0].Action != api.ReviewApplyItemActionDiscard || !m.review.applies[0].Discard {
		t.Errorf("result %+v, request %+v", res, m.review.applies[0])
	}

	// Errors are *client.Error values, also for the patch.
	m.mu.Lock()
	m.errs["Patch"] = &sandbox.Error{Code: sandbox.CodeConflict, Message: "sandbox box is not running", Hint: "Start the sandbox: sandpit start box"}
	m.mu.Unlock()
	rc, err = c.SandboxPatch(ctx, "box", nil)
	var ce *client.Error
	if rc != nil || !errors.As(err, &ce) || ce.Status != http.StatusConflict || ce.Code != client.CodeConflict || ce.Hint != "Start the sandbox: sandpit start box" {
		t.Errorf("patch error %#v, stream %v", err, rc)
	}
	_, err = c.SandboxDiff(ctx, "nope", nil)
	if !errors.As(err, &ce) || ce.Code != client.CodeNotFound {
		t.Errorf("diff error %#v", err)
	}
	_, err = c.ApplySandboxChanges(ctx, "nope", api.ReviewApply{})
	if !errors.As(err, &ce) || ce.Code != client.CodeNotFound {
		t.Errorf("apply error %#v", err)
	}
}

// Create accepts review mode, and the API shows the review state and the
// review mount.
func TestReviewModeSandbox(t *testing.T) {
	h := newHarness(t)
	m := h.withFakeManager()
	var op api.Operation
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes",
		map[string]any{"agent": "claude", "workspace": "/home/u/proj", "mode": "review"}, &op)
	if m.lastReq.Mode != sandbox.ModeReview || m.lastReq.Workspace != "/home/u/proj" {
		t.Errorf("create request %+v", m.lastReq)
	}
	e := h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/sandboxes", map[string]any{"agent": "claude", "mode": "magic"})
	if !strings.Contains(e.Message, "clone or review") {
		t.Errorf("message %q", e.Message)
	}
	// A client cannot set the review flag of a mount.
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", map[string]any{"agent": "claude",
		"mounts": []map[string]any{{"source": "/data", "destination": "/data", "read_only": true, "review": true}}}, nil)
	if len(m.lastReq.Mounts) != 1 || m.lastReq.Mounts[0].Review {
		t.Errorf("mounts %+v", m.lastReq.Mounts)
	}

	sb := reviewBox(m)
	sb.Review.AppliedAt = time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	sb.Review.Unchecked = true
	var got api.Sandbox
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/box", nil, &got)
	if got.Review == nil || got.Review.Pending != 4 || got.Review.Files == nil || *got.Review.Files != 3 || !deref(got.Review.CheckedAt).Equal(sb.Review.CheckedAt) ||
		!deref(got.Review.AppliedAt).Equal(sb.Review.AppliedAt) || !deref(got.Review.Unchecked) {
		t.Errorf("review %+v", got.Review)
	}
	if len(got.Mounts) != 1 || !deref(got.Mounts[0].Review) || !deref(got.Mounts[0].ReadOnly) {
		t.Errorf("mounts %+v", got.Mounts)
	}
	// A sandbox in review mode with no summary has 0 pending changes. A
	// sandbox in another mode has no review state, and its mounts no
	// review flag.
	m.add(&sandbox.Sandbox{ID: "fedcba987654", Name: "fresh", Mode: sandbox.ModeReview, State: sandbox.StateStopped})
	m.add(&sandbox.Sandbox{ID: "aaaaaaaaaaaa", Name: "plain", Mode: sandbox.ModeDirect, State: sandbox.StateStopped,
		Mounts: []backend.Mount{{Source: "/w", Destination: "/w"}}})
	_, raw := h.do("GET", "/v1/sandboxes/fresh", nil)
	if !bytes.Contains(raw, []byte(`"review":{"files":0,"pending":0}`)) {
		t.Errorf("fresh sandbox %s", raw)
	}
	_, raw = h.do("GET", "/v1/sandboxes/plain", nil)
	if bytes.Contains(raw, []byte(`"review"`)) {
		t.Errorf("direct sandbox %s", raw)
	}
}

// A review mode test of the full stack: the API, a real sandbox.Manager,
// the review engine, and a fake guest agent that reads a plain folder as
// the upper layer with the overlay package.

// reviewDriver is pipeDriver with a guest agent that serves review mode.
type reviewDriver struct {
	*pipeDriver
	upper string
}

func (d *reviewDriver) DialGuest(_ context.Context, id string) (net.Conn, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	b := d.boxes[id]
	if b == nil || !b.running {
		return nil, backend.ErrNotRunning
	}
	c1, c2 := net.Pipe()
	b.conns = append(b.conns, c2)
	g := &reviewGuest{pipeGuest: b.guest, upper: d.upper}
	go func() {
		_ = guestproto.Serve(c2, g)
		c2.Close()
	}()
	return c1, nil
}

// reviewGuest serves the hello with guestproto.FeatureReview and the two
// review calls. pipeGuest serves the other calls.
type reviewGuest struct {
	*pipeGuest
	upper string
}

func (g *reviewGuest) Serve(req guestproto.Request, st net.Conn) {
	ctx := context.Background()
	switch req.Op {
	case guestproto.OpHello, guestproto.OpHealth:
		defer st.Close()
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Version: guestproto.Version, Agent: "fake",
			Features: []string{guestproto.FeatureReview}})
	case guestproto.OpReviewList:
		defer st.Close()
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
		var entries []guestproto.ReviewEntry
		truncated, err := overlay.ReviewList(ctx, g.upper, overlay.ReviewOptions{}, func(e guestproto.ReviewEntry) error {
			entries = append(entries, e)
			return nil
		})
		if err != nil {
			return
		}
		for rest := entries; ; {
			n, err := guestproto.WriteReviewBatch(st, rest, true, truncated)
			if err != nil {
				return
			}
			if rest = rest[n:]; len(rest) == 0 {
				return
			}
		}
	case guestproto.OpReviewGet:
		defer st.Close()
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
		_ = overlay.ReviewTar(ctx, g.upper, req.Paths, false, st)
	default:
		g.pipeGuest.Serve(req, st)
	}
}

// newReviewEnv is newRealEnv with reviewDriver.
func newReviewEnv(t *testing.T, upper string) *realEnv {
	t.Helper()
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	lay := pipeLayout(t)
	drv := &reviewDriver{pipeDriver: newPipeDriver(), upper: upper}
	env := &realEnv{drv: drv.pipeDriver}
	h := newHarness(t, func(o *Options) {
		tpl, err := templates.Open(o.Paths.TemplatesDir(), drv)
		if err != nil {
			t.Fatal(err)
		}
		live := o.Settings
		m, err := sandbox.NewManager(context.Background(), sandbox.Options{
			Paths: o.Paths,
			Settings: func() config.Settings {
				s := live.Get()
				s.Agents = map[string]config.Agent{"claude": {Template: "oci-layout:" + lay + ":claude"}}
				s.Resources = config.Resources{CPUs: 1, Memory: 512 << 20, Disk: 1 << 30}
				return s
			},
			Drivers:   map[string]backend.Driver{"gvisor": drv},
			Templates: tpl,
			Policy:    o.Policy,
			Secrets:   o.Secrets,
			Bus:       o.Bus,
			CACertPEM: []byte("-----BEGIN CERTIFICATE-----\nfake\n-----END CERTIFICATE-----\n"),
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { m.Close() })
		env.mgr = m
		o.Manager = m
		o.Drivers = map[string]backend.Driver{"gvisor": drv}
	})
	env.harness = h
	return env
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, data := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func findChange(d api.ReviewDiff, p string) *api.ReviewChange {
	for i := range d.Changes {
		if d.Changes[i].Path == p {
			return &d.Changes[i]
		}
	}
	return nil
}

func TestReviewRealManager(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the fake guest reads the upper layer with the overlay package, which needs Linux")
	}
	ws := t.TempDir()
	writeFiles(t, ws, map[string]string{"keep.txt": "same\n", "mod.txt": "old line\n", "host-only.txt": "host\n"})
	// The sandbox starts after the change of the host files, so the host
	// files did not change after the sandbox read them: no conflict. The
	// manager allows 50 ms for the clock of the file times.
	time.Sleep(60 * time.Millisecond)
	upper := t.TempDir()
	writeFiles(t, upper, map[string]string{"keep.txt": "same\n", "mod.txt": "new line\n", "add.txt": "added\n", ".git/config": "[core]\n"})
	if err := os.Symlink("../../etc/passwd", filepath.Join(upper, "out")); err != nil {
		t.Fatal(err)
	}
	e := newReviewEnv(t, upper)

	var op api.Operation
	e.expect(http.StatusAccepted, http.MethodPost, "/v1/sandboxes", map[string]any{"agent": "claude", "workspace": ws, "mode": "review"}, &op)
	op = e.waitOp(op)
	if op.Sandbox == nil || op.Sandbox.Mode != api.Review || op.Sandbox.State != api.SandboxStateRunning {
		t.Fatalf("operation %+v", op)
	}
	id, name := op.Sandbox.Id, op.Sandbox.Name
	if op.Sandbox.Review == nil || len(op.Sandbox.Mounts) == 0 || !deref(op.Sandbox.Mounts[0].Review) {
		t.Errorf("sandbox %+v", op.Sandbox)
	}

	// The diff.
	var d api.ReviewDiff
	e.expect(http.StatusOK, http.MethodGet, "/v1/sandboxes/"+name+"/diff?stat=true", nil, &d)
	if d.Sandbox != name || d.Workspace != ws || d.Totals.Files != len(d.Changes) || deref(d.Hidden) != 1 {
		t.Fatalf("diff %+v", d)
	}
	add, mod, out, git := findChange(d, "add.txt"), findChange(d, "mod.txt"), findChange(d, "out"), findChange(d, ".git/config")
	switch {
	case add == nil || add.Kind != api.ReviewChangeKindAdded || deref(add.LinesAdded) != 1 || add.Refused != nil:
		t.Errorf("add.txt %+v", add)
	case mod == nil || mod.Kind != api.ReviewChangeKindModified || deref(mod.LinesAdded) != 1 || deref(mod.LinesDeleted) != 1 || mod.Conflict != nil:
		t.Errorf("mod.txt %+v", mod)
	case out == nil || out.Refused == nil || deref(out.New.Link) != "../../etc/passwd":
		t.Errorf("out %+v", out)
	case git != nil || d.Git == nil || d.Git.Changes != 2 || d.Git.Commits != 0:
		t.Errorf(".git/config %+v, Git %+v", git, d.Git)
	case d.Ignored == nil || d.Ignored.Changes != 0 || d.Ignored.Paths == nil:
		t.Errorf("ignored %+v", d.Ignored)
	case findChange(d, "keep.txt") != nil || findChange(d, "host-only.txt") != nil:
		t.Errorf("diff has files that did not change: %+v", d.Changes)
	}
	if t.Failed() {
		t.FailNow()
	}
	var withGit api.ReviewDiff
	e.expect(http.StatusOK, http.MethodGet, "/v1/sandboxes/"+name+"/diff?git=true", nil, &withGit)
	if git := findChange(withGit, ".git/config"); git == nil || git.Refused == nil || withGit.Git.Changes != 0 {
		t.Errorf(".git/config %+v, Git %+v", git, withGit.Git)
	}

	// The patch.
	resp, body := e.do(http.MethodGet, "/v1/sandboxes/"+id+"/diff/patch?path=mod.txt", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "diff --git a/mod.txt b/mod.txt") ||
		!strings.Contains(string(body), "-old line\n+new line\n") || strings.Contains(string(body), "add.txt") {
		t.Errorf("patch %d %s", resp.StatusCode, body)
	}

	// A dry run writes nothing.
	var res api.ReviewApplyResult
	e.expect(http.StatusOK, http.MethodPost, "/v1/sandboxes/"+name+"/apply",
		map[string]any{"paths": []string{"add.txt", "mod.txt"}, "dry_run": true}, &res)
	if !res.DryRun || res.Applied != 2 || len(res.Items) != 2 || res.Items[0].Status != api.ReviewApplyItemStatusPlanned {
		t.Errorf("dry run %+v", res)
	}
	if _, err := os.Lstat(filepath.Join(ws, "add.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the dry run wrote add.txt: %v", err)
	}

	// The apply, with the digests of the diff and a key.
	ch, unsub := e.bus.Subscribe(events.Filter{Types: []string{events.TypeReview}})
	defer unsub()
	body2 := map[string]any{
		"paths":  []string{"add.txt", "mod.txt"},
		"expect": []map[string]any{{"path": "mod.txt", "old_digest": deref(mod.OldDigest), "new_digest": deref(mod.NewDigest)}},
	}
	resp, first := e.do(http.MethodPost, "/v1/sandboxes/"+name+"/apply", body2, "Idempotency-Key", "real-apply-1")
	if err := json.Unmarshal(first, &res); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("apply %d %s", resp.StatusCode, first)
	}
	if res.DryRun || res.Applied != 2 || res.Conflicts != 0 {
		t.Errorf("apply %+v", res)
	}
	for n, want := range map[string]string{"add.txt": "added\n", "mod.txt": "new line\n", "keep.txt": "same\n", "host-only.txt": "host\n"} {
		if b, err := os.ReadFile(filepath.Join(ws, n)); err != nil || string(b) != want {
			t.Errorf("host %s: %q, %v; want %q", n, b, err, want)
		}
	}
	for _, n := range []string{".git", "out"} {
		if _, err := os.Lstat(filepath.Join(ws, n)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the apply wrote the refused %s: %v", n, err)
		}
	}
	select {
	case ev := <-ch:
		if r, ok := ev.Data.(events.Review); !ok || r.Sandbox != name || r.Action != events.ReviewActionApply || r.Applied != 2 {
			t.Errorf("event %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Error("no review event")
	}
	// The same key gives the first answer again.
	resp, again := e.do(http.MethodPost, "/v1/sandboxes/"+name+"/apply", body2, "Idempotency-Key", "real-apply-1")
	if resp.Header.Get("Idempotent-Replayed") != "true" || !bytes.Equal(first, again) {
		t.Errorf("replay %v %s", resp.Header, again)
	}

	// The sandbox shows the review state.
	var sb api.Sandbox
	e.expect(http.StatusOK, http.MethodGet, "/v1/sandboxes/"+name, nil, &sb)
	if sb.Review == nil || sb.Review.AppliedAt == nil || sb.Review.CheckedAt == nil || sb.Review.Pending != len(d.Changes)-2 {
		t.Errorf("review %+v, want %d pending", sb.Review, len(d.Changes)-2)
	}

	// The SDK against the same server.
	c := serveLocal(t, e.harness)
	ctx := context.Background()
	d2, err := c.SandboxDiff(ctx, name, nil)
	if err != nil {
		t.Fatal(err)
	}
	if findChange(*d2, "add.txt") != nil || findChange(*d2, "mod.txt") != nil || findChange(*d2, "out") == nil {
		t.Errorf("diff after the apply %+v", d2.Changes)
	}
	rc, err := c.SandboxPatch(ctx, name, &client.PatchOptions{Paths: []string{"add.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	p, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || len(p) != 0 {
		t.Errorf("patch of an applied path %q, %v", p, err)
	}
	_, err = c.ApplySandboxChanges(ctx, name, api.ReviewApply{Paths: &[]string{"add.txt"}})
	var ce *client.Error
	if !errors.As(err, &ce) || ce.Code != client.CodeInvalid || !strings.Contains(ce.Hint, "sandpit diff "+name) {
		t.Errorf("apply of an applied path: %#v", err)
	}
	// A discard of the refused link takes it out of the diff.
	res2, err := c.ApplySandboxChanges(ctx, name, api.ReviewApply{Paths: &[]string{"out"}, Discard: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	if res2.Applied != 1 || len(res2.Items) != 1 || res2.Items[0].Action != api.ReviewApplyItemActionDiscard {
		t.Errorf("discard %+v", res2)
	}
	if d3, err := c.SandboxDiff(ctx, name, nil); err != nil || findChange(*d3, "out") != nil {
		t.Errorf("diff after the discard %+v, %v", d3, err)
	}
	// Another mode gives invalid_argument.
	e.expect(http.StatusAccepted, http.MethodPost, "/v1/sandboxes", map[string]any{"agent": "claude", "name": "plain"}, &op)
	e.waitOp(op)
	_, err = c.SandboxDiff(ctx, "plain", nil)
	if !errors.As(err, &ce) || ce.Code != client.CodeInvalid {
		t.Errorf("diff of a sandbox in mountless mode: %#v", err)
	}
}
