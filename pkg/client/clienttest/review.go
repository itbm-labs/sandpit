package clienttest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// Review mode.
//
// SetReview gives a sandbox the changes of review mode: a ReviewDiff and
// the patch text. The fake answers the three endpoints of review mode with
// the rules of the daemon:
//
//   - A sandbox that does not exist gives 404 not_found. A sandbox that is
//     not in review mode gives 400 invalid_argument.
//   - A sandbox in clone mode gives the diff and the patch of SetReview, with
//     ReviewDiff.Clone, also when it is stopped.
//   - A stopped sandbox of a backend other than gvisor gives 409 conflict
//     with the hint to start it, because the microVM backends cannot read
//     the changes of a stopped sandbox. A sandbox in another state that
//     does not run (for example starting) gives 409 conflict too.
//   - GET diff selects the changes at the paths of the request (a path, a
//     folder, "." for all, or an absolute path in the workspace), and
//     counts the totals again. A path out of the workspace, or a relative
//     path with an empty name, a name "." or "..", or a backslash, gives
//     400 invalid_argument, as for patch and apply. Without stat, the changes have no line
//     counts. A diff of all changes sets Sandbox.review (pending, files
//     and checked_at).
//   - ReviewDiff.Git and Ignored of SetReview are the counts of the diff and
//     of the result of apply. The parameter git or ignored makes them 0: the
//     fake has no list of these changes.
//   - GET diff/patch gives the sections of the patch whose "diff --git"
//     line names a selected path, or all of the patch with no paths.
//     POST diff/patch takes the paths and the context in the body. With
//     expect items, each selected change must have an item with the same
//     digests, and each item must name a selected change; else the fake
//     gives 409 conflict and no patch, as the daemon does.
//   - POST apply plans each selected change as the daemon does: refused
//     changes are refused, conflicts and expect digests that are not the
//     digests of the change block all writes unless overwrite is true,
//     and dry_run plans only. With merge, a change in conflict that is not
//     binary is a merge. When its conflict text has the words "same lines",
//     the merge needs conflict_markers, and has one conflict. With
//     skip_conflicts, the other changes are done. An apply or a discard that is not a dry run
//     and that is not blocked removes the done changes from the diff,
//     sets Sandbox.review (pending, files and applied_at), and sends a
//     review event. A path that selects no change gives 400 invalid_argument.
//     A body larger than 8 MiB gives 413 invalid_argument.
//
// ReviewApplies returns the decoded apply requests of a sandbox.
// RequestsTo gives the raw requests.

// The limits of the daemon for review requests.
const (
	// maxReviewPaths is the largest number of paths and of expect items
	// of a request.
	maxReviewPaths = 100000
	// maxReviewContext is the largest number of context lines.
	maxReviewContext = 100
	// maxApplyBody is the largest body of an apply request.
	maxApplyBody = 8 << 20
)

// The reasons of the apply items, as the daemon writes them.
const (
	reasonSkipped      = "another change is in conflict, so apply writes nothing"
	reasonOverwrite    = "overwrite of a conflict: "
	reasonMerged       = "the host version has the changes of the host and of the sandbox"
	reasonMarkers      = "the file has 1 conflict with conflict markers; correct the file on the host"
	noMergeBinary      = "; no merge: the file is not a text file"
	noMergeLines       = "; no merge: the host and the sandbox changed the same lines (1 conflict)"
	conflictNewChanged = "the sandbox entry is not the entry of the diff that you saw"
	conflictOldChanged = "the host entry is not the entry of the diff that you saw"
	conflictGone       = "the change is not in the diff now"
)

// reviewData is the review mode data of one sandbox.
type reviewData struct {
	diff    api.ReviewDiff
	patch   string
	applies []api.ReviewApply
}

// SetReview sets the changes of a sandbox in review mode: the answer of
// GET /v1/sandboxes/{id}/diff and the patch of GET
// /v1/sandboxes/{id}/diff/patch. sandbox is a name or an ID. The fake
// fills d.Sandbox and d.Workspace from the sandbox when they are empty.
// SetReview does not change the sandbox: add it with the mode review. A
// sandbox in review mode with no SetReview has no changes.
func (s *Server) SetReview(sandbox string, d api.ReviewDiff, patch string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reviews == nil {
		s.reviews = map[string]*reviewData{}
	}
	key := sandbox
	if sb := s.find(sandbox); sb != nil {
		key = sb.Id
		if rd := s.reviewOf(sb); rd != nil && s.reviews[sb.Name] == rd {
			// SetReview before AddSandbox kept the data by name.
			delete(s.reviews, sb.Name)
			s.reviews[key] = rd
		}
	}
	rd := s.reviews[key]
	if rd == nil {
		rd = &reviewData{}
		s.reviews[key] = rd
	}
	rd.diff = copyDiff(d)
	rd.patch = patch
}

// ReviewApplies returns the bodies of the apply requests of a sandbox (a
// name or an ID) that passed the checks of the request, in order.
func (s *Server) ReviewApplies(sandbox string) []api.ReviewApply {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.find(sandbox)
	if sb == nil {
		if rd := s.reviews[sandbox]; rd != nil {
			return slices.Clone(rd.applies)
		}
		return nil
	}
	if rd := s.reviewOf(sb); rd != nil {
		return slices.Clone(rd.applies)
	}
	return nil
}

// reviewOf returns the review data of a sandbox, or nil. The caller holds
// s.mu.
func (s *Server) reviewOf(sb *api.Sandbox) *reviewData {
	if rd := s.reviews[sb.Id]; rd != nil {
		return rd
	}
	if sb.Name != "" {
		return s.reviews[sb.Name]
	}
	return nil
}

// diffSandbox finds a sandbox for a diff or a patch: a sandbox in clone mode,
// also stopped, or a sandbox of reviewSandbox. The caller holds s.mu.
func (s *Server) diffSandbox(w http.ResponseWriter, id string) *api.Sandbox {
	if sb := s.find(id); sb != nil && sb.Mode == api.Clone {
		return sb
	}
	return s.reviewSandbox(w, id)
}

// reviewSandbox finds a sandbox for a review call and checks its mode and
// state. It writes the error and returns nil when the call cannot run.
// The caller holds s.mu.
func (s *Server) reviewSandbox(w http.ResponseWriter, id string) *api.Sandbox {
	sb := s.find(id)
	switch {
	case sb == nil:
		notFound(w, "sandbox", id)
		return nil
	case sb.Mode != api.Review:
		writeError(w, http.StatusBadRequest, "invalid_argument",
			fmt.Sprintf("sandbox %s is not in review mode", sb.Name),
			"Make a sandbox with --mode review to see and apply its changes.")
		return nil
	case sb.State == api.SandboxStateRunning:
		return sb
	case sb.State != api.SandboxStateStopped && sb.State != api.SandboxStateError:
		writeError(w, http.StatusConflict, "conflict", fmt.Sprintf("sandbox %s is %s", sb.Name, sb.State),
			"Wait for the operation of the sandbox, then try again.")
		return nil
	case sb.Backend != "gvisor":
		writeError(w, http.StatusConflict, "conflict",
			fmt.Sprintf("sandbox %s is not running, and the %s backend cannot read the changes of a stopped sandbox", sb.Name, sb.Backend),
			"Start the sandbox: sandpit start "+sb.Name)
		return nil
	}
	return sb
}

// reviewPaths converts the paths of a request to paths relative to the
// workspace, as the daemon does. An empty result selects all changes. It
// writes the error and returns false for a bad path.
func reviewPaths(w http.ResponseWriter, sb *api.Sandbox, in []string) ([]string, bool) {
	if len(in) > maxReviewPaths {
		writeError(w, http.StatusBadRequest, "invalid_argument",
			fmt.Sprintf("too many paths: %d (the limit is %d)", len(in), maxReviewPaths), "Name fewer paths.")
		return nil, false
	}
	var bases []string
	if sb.Workspace != nil && *sb.Workspace != "" {
		bases = append(bases, path.Clean(*sb.Workspace))
	}
	for _, m := range sb.Mounts {
		if m.Review != nil && *m.Review {
			bases = append(bases, path.Clean(m.Destination), path.Clean(m.Source))
		}
	}
	var out []string
	for i, p := range in {
		if p == "" || strings.IndexByte(p, 0) >= 0 {
			writeError(w, http.StatusBadRequest, "invalid_argument",
				fmt.Sprintf("path %d is empty or has a NUL byte", i+1), "")
			return nil, false
		}
		if path.IsAbs(p) {
			c, rel := path.Clean(p), ""
			for _, b := range bases {
				if c == b {
					rel = "."
					break
				}
				if r, ok := strings.CutPrefix(c, b+"/"); ok {
					rel = r
					break
				}
			}
			if rel == "" {
				writeError(w, http.StatusBadRequest, "invalid_argument",
					fmt.Sprintf("the path %q is not in the workspace", p), "")
				return nil, false
			}
			p = rel
		}
		p = strings.TrimRight(p, "/")
		if p == "." || p == "" {
			return nil, true
		}
		if _, err := guestproto.CleanReviewPath(p); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("path %d: %s", i+1, err.Error()),
				"Give a path relative to the workspace, or an absolute path in the workspace.")
			return nil, false
		}
		out = append(out, p)
	}
	return out, true
}

// selectedBy returns the path of paths that selects p: p itself or a
// parent folder of p. With no paths, all paths are selected.
func selectedBy(p string, paths []string) (string, bool) {
	if len(paths) == 0 {
		return "", true
	}
	for _, q := range paths {
		if p == q || strings.HasPrefix(p, q+"/") {
			return q, true
		}
	}
	return "", false
}

// GetSandboxDiff implements api.ServerInterface.
func (s *Server) GetSandboxDiff(w http.ResponseWriter, _ *http.Request, id api.SandboxID, params api.GetSandboxDiffParams) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.diffSandbox(w, id)
	if sb == nil {
		return
	}
	var in []string
	if params.Path != nil {
		in = *params.Path
	}
	paths, ok := reviewPaths(w, sb, in)
	if !ok {
		return
	}
	stat := params.Stat != nil && *params.Stat
	out := api.ReviewDiff{Changes: []api.ReviewChange{}}
	if rd := s.reviewOf(sb); rd != nil {
		out = copyDiff(rd.diff)
		out.Changes = out.Changes[:0]
		for _, c := range rd.diff.Changes {
			if _, ok := selectedBy(c.Path, paths); !ok {
				continue
			}
			c = copyChange(c)
			if !stat {
				c.LinesAdded, c.LinesDeleted = nil, nil
			}
			out.Changes = append(out.Changes, c)
		}
	}
	if out.Sandbox == "" {
		out.Sandbox = sb.Name
	}
	if out.Workspace == "" && sb.Workspace != nil {
		out.Workspace = *sb.Workspace
	}
	out.Totals = reviewTotals(out.Changes)
	if sb.Mode != api.Clone {
		out.Git, out.Ignored = hiddenChanges(out, params.Git, params.Ignored)
	}
	if len(paths) == 0 && sb.Mode == api.Review {
		info := reviewInfo(sb)
		info.Pending, info.Files = len(out.Changes), reviewFiles(out.Changes)
		info.CheckedAt = ptr(time.Now().UTC())
		sb.Review = &info
	}
	writeJSON(w, http.StatusOK, out)
}

// hiddenChanges gives the counts of the changes that are not in the list of
// d: those of SetReview, or 0 when the request shows these changes.
func hiddenChanges(d api.ReviewDiff, showGit, showIgnored *bool) (*api.ReviewGitChanges, *api.ReviewIgnoredChanges) {
	g, ig := d.Git, d.Ignored
	if g == nil || showGit != nil && *showGit {
		g = &api.ReviewGitChanges{}
	}
	if ig == nil || showIgnored != nil && *showIgnored {
		ig = &api.ReviewIgnoredChanges{Paths: []api.ReviewIgnoredPath{}}
	}
	return g, ig
}

// GetSandboxPatch implements api.ServerInterface.
func (s *Server) GetSandboxPatch(w http.ResponseWriter, _ *http.Request, id api.SandboxID, params api.GetSandboxPatchParams) {
	s.writePatch(w, id, params.Path, params.Context, nil)
}

// PostSandboxPatch implements api.ServerInterface.
func (s *Server) PostSandboxPatch(w http.ResponseWriter, r *http.Request, id api.SandboxID) {
	var req api.ReviewPatch
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxApplyBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, "invalid_argument",
				fmt.Sprintf("the request body is larger than %d bytes", maxApplyBody), "")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_argument", "bad JSON body: "+err.Error(), "")
		return
	}
	var expect []api.ReviewExpect
	if req.Expect != nil {
		expect = *req.Expect
	}
	if len(expect) > maxReviewPaths {
		writeError(w, http.StatusBadRequest, "invalid_argument",
			fmt.Sprintf("the expect list is not valid: it has %d items, more than %d", len(expect), maxReviewPaths), "")
		return
	}
	s.writePatch(w, id, req.Paths, req.Context, expect)
}

// writePatch writes the patch of a GET or a POST diff/patch.
func (s *Server) writePatch(w http.ResponseWriter, id api.SandboxID, reqPaths *[]string, contextLines *int, expect []api.ReviewExpect) {
	if c := contextLines; c != nil && (*c < 0 || *c > maxReviewContext) {
		writeError(w, http.StatusBadRequest, "invalid_argument",
			fmt.Sprintf("context must be from 0 to %d, not %d", maxReviewContext, *c), "")
		return
	}
	s.mu.Lock()
	sb := s.diffSandbox(w, id)
	if sb == nil {
		s.mu.Unlock()
		return
	}
	var in []string
	if reqPaths != nil {
		in = *reqPaths
	}
	paths, ok := reviewPaths(w, sb, in)
	if !ok {
		s.mu.Unlock()
		return
	}
	var patch string
	var changes []api.ReviewChange
	if rd := s.reviewOf(sb); rd != nil {
		patch = filterPatch(rd.patch, paths)
		changes = rd.diff.Changes
	}
	name := sb.Name
	s.mu.Unlock()
	if msg := checkSeen(changes, paths, expect); msg != "" {
		writeError(w, http.StatusConflict, "conflict", msg,
			"The sandbox changed the files. Load the changes again: sandpit diff "+name)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/x-diff; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, patch)
}

// checkSeen checks the selected changes against the expect items, as
// review.CheckSeen does in the daemon. It returns the error message, or
// "" when the changes are the changes of expect. With no expect items, it
// checks nothing.
func checkSeen(changes []api.ReviewChange, paths []string, expect []api.ReviewExpect) string {
	if len(expect) == 0 {
		return ""
	}
	const prefix = "the changes are not the changes of the diff that you saw: "
	left := make(map[string]api.ReviewExpect, len(expect))
	for _, e := range expect {
		left[e.Path] = e
	}
	deref := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	for _, c := range changes {
		if _, ok := selectedBy(c.Path, paths); !ok {
			continue
		}
		e, ok := left[c.Path]
		if !ok {
			return prefix + fmt.Sprintf("the change %q is not in that diff", c.Path)
		}
		if deref(e.OldDigest) != deref(c.OldDigest) || deref(e.NewDigest) != deref(c.NewDigest) {
			return prefix + fmt.Sprintf("the change %q is not the same now", c.Path)
		}
		delete(left, c.Path)
	}
	for _, e := range expect {
		if _, ok := left[e.Path]; ok {
			return prefix + fmt.Sprintf("the change %q is not in the diff now", e.Path)
		}
	}
	return ""
}

// filterPatch returns the file sections of a patch whose "diff --git"
// line names a selected path. With no paths, it returns the whole patch.
func filterPatch(patch string, paths []string) string {
	if len(paths) == 0 {
		return patch
	}
	var b strings.Builder
	keep := false
	for _, line := range strings.SplitAfter(patch, "\n") {
		if rest, ok := strings.CutPrefix(line, "diff --git "); ok {
			p, ok := patchPath(strings.TrimRight(rest, "\n"))
			_, sel := selectedBy(p, paths)
			keep = ok && sel
		}
		if keep {
			b.WriteString(line)
		}
	}
	return b.String()
}

// patchPath returns the path of the rest of a "diff --git" line:
// "a/P b/P", or the quoted form "\"a/P\" \"b/P\"" of git.
func patchPath(rest string) (string, bool) {
	if strings.HasPrefix(rest, `"`) {
		q, err := strconv.QuotedPrefix(rest)
		if err != nil {
			return "", false
		}
		u, err := strconv.Unquote(q)
		if err != nil {
			return "", false
		}
		return strings.CutPrefix(u, "a/")
	}
	// The two names are the same, so the line is "a/" + P + " b/" + P.
	n := len(rest) - len("a/") - len(" b/")
	if n <= 0 || n%2 != 0 || !strings.HasPrefix(rest, "a/") {
		return "", false
	}
	p := rest[len("a/") : len("a/")+n/2]
	if rest[len("a/")+n/2:] != " b/"+p {
		return "", false
	}
	return p, true
}

// ApplySandboxChanges implements api.ServerInterface.
func (s *Server) ApplySandboxChanges(w http.ResponseWriter, r *http.Request, id api.SandboxID, _ api.ApplySandboxChangesParams) {
	var req api.ReviewApply
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxApplyBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, "invalid_argument",
				fmt.Sprintf("the request body is larger than %d bytes", maxApplyBody), "")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_argument", "bad JSON body: "+err.Error(), "")
		return
	}
	var reqPaths []string
	if req.Paths != nil {
		reqPaths = *req.Paths
	}
	var expect []api.ReviewExpect
	if req.Expect != nil {
		expect = *req.Expect
	}
	if len(expect) > maxReviewPaths {
		writeError(w, http.StatusBadRequest, "invalid_argument",
			fmt.Sprintf("the apply request is not valid: it has %d expect items, more than %d", len(expect), maxReviewPaths), "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.reviewSandbox(w, id)
	if sb == nil {
		return
	}
	paths, ok := reviewPaths(w, sb, reqPaths)
	if !ok {
		return
	}
	rd := s.reviewOf(sb)
	if rd == nil {
		if s.reviews == nil {
			s.reviews = map[string]*reviewData{}
		}
		rd = &reviewData{diff: api.ReviewDiff{Changes: []api.ReviewChange{}}}
		s.reviews[sb.Id] = rd
	}
	res, done, err := planApply(sb.Name, rd.diff, paths, expect, req)
	if err != nil {
		var ae *applyError
		if !errors.As(err, &ae) {
			ae = &applyError{msg: err.Error()}
		}
		writeError(w, http.StatusBadRequest, "invalid_argument", ae.msg, ae.hint)
		return
	}
	res.Git, res.Ignored = hiddenChanges(rd.diff, nil, req.Ignored)
	rd.applies = append(rd.applies, copyApply(req))
	dryRun := req.DryRun != nil && *req.DryRun
	discard := req.Discard != nil && *req.Discard
	if !dryRun && !discard && len(done) > 0 && s.checkpoints.apply && hostFiles(sb) {
		cp := s.newCheckpointLocked(sb, "", api.CheckpointReasonApply, []api.CheckpointPart{api.CheckpointPartWorkspace})
		s.setCheckpointsLocked(sb, append(s.checkpoints.lists[sb.Id], cp))
		res.Checkpoint = &cp.Id
	}
	if !dryRun && len(done) > 0 {
		kept := rd.diff.Changes[:0]
		for _, c := range rd.diff.Changes {
			if !done[c.Path] {
				kept = append(kept, c)
			}
		}
		rd.diff.Changes = kept
		info := reviewInfo(sb)
		info.Pending, info.Files = len(kept), reviewFiles(kept)
		info.AppliedAt = ptr(time.Now().UTC())
		sb.Review = &info
	}
	if !dryRun {
		ev := map[string]any{"sandbox": sb.Name, "action": "apply", "applied": res.Applied, "discarded": 0,
			"refused": res.Refused, "conflicts": res.Conflicts}
		if discard {
			ev["action"], ev["applied"], ev["discarded"] = "discard", 0, res.Applied
		}
		s.publish("review", sb.Name, ev)
	}
	writeJSON(w, http.StatusOK, res)
}

// applyError is an error of a request that planApply refuses.
type applyError struct{ msg, hint string }

func (e *applyError) Error() string { return e.msg }

// planApply plans an apply of the changes of d of the sandbox name, as the
// daemon does. It returns the result, and the paths of the changes that an
// apply that is not a dry run does.
func planApply(name string, d api.ReviewDiff, paths []string, expect []api.ReviewExpect, req api.ReviewApply) (api.ReviewApplyResult, map[string]bool, error) {
	discard := req.Discard != nil && *req.Discard
	dryRun := req.DryRun != nil && *req.DryRun
	overwrite := req.Overwrite != nil && *req.Overwrite
	merge, markers, skip := deref(req.Merge), deref(req.ConflictMarkers), deref(req.SkipConflicts)
	res := api.ReviewApplyResult{Items: []api.ReviewApplyItem{}, DryRun: dryRun}
	if discard && (merge || markers || skip) || overwrite && (merge || skip) || markers && !merge {
		return res, nil, &applyError{"the apply request is not valid: the options for conflicts do not work together", ""}
	}
	if len(paths) == 0 && d.Truncated != nil && *d.Truncated {
		return res, nil, &applyError{"the list of changes is not complete, so apply needs the paths of the changes", "Name the paths to apply."}
	}
	exp := map[string]api.ReviewExpect{}
	for _, e := range expect {
		if _, dup := exp[e.Path]; dup {
			return res, nil, &applyError{fmt.Sprintf("the apply request is not valid: the path %q is in expect two times", e.Path), ""}
		}
		exp[e.Path] = e
	}
	type item struct {
		api.ReviewApplyItem
		hard bool
	}
	var items []*item
	inDiff := map[string]bool{}
	matched := map[string]bool{}
	for _, c := range d.Changes {
		inDiff[c.Path] = true
		q, ok := selectedBy(c.Path, paths)
		if !ok {
			continue
		}
		matched[q] = true
		it := &item{ReviewApplyItem: api.ReviewApplyItem{Path: c.Path, Action: applyAction(c), Status: api.ReviewApplyItemStatusPlanned}}
		e, hasExpect := exp[c.Path]
		newChanged := hasExpect && e.NewDigest != nil && *e.NewDigest != "" && *e.NewDigest != deref(c.NewDigest)
		oldChanged := hasExpect && e.OldDigest != nil && *e.OldDigest != "" && *e.OldDigest != deref(c.OldDigest)
		switch {
		case discard:
			it.Action = api.ReviewApplyItemActionDiscard
			if newChanged {
				it.Status, it.Reason, it.hard = api.ReviewApplyItemStatusConflict, ptr(conflictNewChanged), true
			}
		case deref(c.Refused) != "":
			it.Status, it.Reason = api.ReviewApplyItemStatusRefused, ptr(*c.Refused)
		case newChanged:
			it.Status, it.Reason, it.hard = api.ReviewApplyItemStatusConflict, ptr(conflictNewChanged), true
		case deref(c.Conflict) != "":
			it.Status, it.Reason = api.ReviewApplyItemStatusConflict, ptr(*c.Conflict)
		case oldChanged:
			it.Status, it.Reason = api.ReviewApplyItemStatusConflict, ptr(conflictOldChanged)
		}
		if merge && it.Status == api.ReviewApplyItemStatusConflict && !it.hard {
			sameLines := strings.Contains(*it.Reason, "same lines")
			switch {
			case deref(c.Binary):
				it.Reason = ptr(*it.Reason + noMergeBinary)
			case sameLines && !markers:
				it.Reason = ptr(*it.Reason + noMergeLines)
			case sameLines:
				it.Action, it.Status, it.Reason, it.MergeConflicts = api.ReviewApplyItemActionMerge, api.ReviewApplyItemStatusPlanned, ptr(reasonMarkers), ptr(1)
			default:
				it.Action, it.Status, it.Reason = api.ReviewApplyItemActionMerge, api.ReviewApplyItemStatusPlanned, ptr(reasonMerged)
			}
		}
		items = append(items, it)
	}
	for _, p := range paths {
		if !matched[p] {
			return res, nil, &applyError{fmt.Sprintf("no change matches the path %q", p), "See the changes with: sandpit diff " + name}
		}
	}
	for _, e := range expect {
		if inDiff[e.Path] {
			continue
		}
		if _, ok := selectedBy(e.Path, paths); !ok {
			continue
		}
		action := api.ReviewApplyItemActionWrite
		switch {
		case discard:
			action = api.ReviewApplyItemActionDiscard
		case deref(e.NewDigest) == "absent":
			action = api.ReviewApplyItemActionDelete
		case deref(e.NewDigest) == "dir":
			action = api.ReviewApplyItemActionMkdir
		}
		items = append(items, &item{ReviewApplyItem: api.ReviewApplyItem{Path: e.Path, Action: action,
			Status: api.ReviewApplyItemStatusConflict, Reason: ptr(conflictGone)}, hard: true})
	}
	slices.SortFunc(items, func(x, y *item) int { return strings.Compare(x.Path, y.Path) })
	blocked := slices.ContainsFunc(items, func(it *item) bool { return it.Status == api.ReviewApplyItemStatusConflict })
	done := map[string]bool{}
	for _, it := range items {
		switch {
		case it.Status == api.ReviewApplyItemStatusConflict && overwrite && !it.hard:
			it.Status, it.Reason = api.ReviewApplyItemStatusPlanned, ptr(reasonOverwrite+deref(it.Reason))
		case it.Status == api.ReviewApplyItemStatusPlanned && blocked && !overwrite && !skip:
			it.MergeConflicts = nil
			it.Status, it.Reason = api.ReviewApplyItemStatusSkipped, ptr(reasonSkipped)
		}
		if it.Status == api.ReviewApplyItemStatusPlanned && !dryRun {
			it.Status = api.ReviewApplyItemStatusApplied
			done[it.Path] = true
		}
		switch it.Status {
		case api.ReviewApplyItemStatusApplied, api.ReviewApplyItemStatusPlanned:
			res.Applied++
		case api.ReviewApplyItemStatusRefused:
			res.Refused++
		case api.ReviewApplyItemStatusConflict:
			res.Conflicts++
		}
		res.Items = append(res.Items, it.ReviewApplyItem)
	}
	return res, done, nil
}

// applyAction returns the action of an apply of the change c, as the
// daemon does.
func applyAction(c api.ReviewChange) api.ReviewApplyItemAction {
	switch {
	case c.New == nil || c.Kind == api.ReviewChangeKindDeleted:
		return api.ReviewApplyItemActionDelete
	case c.New.Type == api.ReviewSideTypeSymlink:
		return api.ReviewApplyItemActionSymlink
	case c.New.Type == api.ReviewSideTypeDir:
		if c.Old != nil && c.Old.Type == api.ReviewSideTypeDir {
			return api.ReviewApplyItemActionChmod
		}
		return api.ReviewApplyItemActionMkdir
	case c.Old != nil && c.Old.Type == api.ReviewSideTypeFile && c.OldDigest != nil && c.NewDigest != nil &&
		*c.OldDigest != "" && *c.OldDigest == *c.NewDigest:
		return api.ReviewApplyItemActionChmod
	}
	return api.ReviewApplyItemActionWrite
}

// reviewTotals counts the changes.
func reviewTotals(changes []api.ReviewChange) api.ReviewTotals {
	var t api.ReviewTotals
	for _, c := range changes {
		t.Files++
		switch c.Kind {
		case api.ReviewChangeKindAdded:
			t.Added++
		case api.ReviewChangeKindModified:
			t.Modified++
		case api.ReviewChangeKindDeleted:
			t.Deleted++
		case api.ReviewChangeKindTypeChanged:
			t.TypeChanged++
		}
		if deref(c.Conflict) != "" {
			t.Conflicts++
		}
		if deref(c.Refused) != "" {
			t.Refused++
		}
		t.LinesAdded += deref(c.LinesAdded)
		t.LinesDeleted += deref(c.LinesDeleted)
	}
	return t
}

// reviewInfo returns a copy of the review summary of a sandbox.
func reviewInfo(sb *api.Sandbox) api.ReviewInfo {
	if sb.Review == nil {
		return api.ReviewInfo{Files: ptr(0)}
	}
	return *sb.Review
}

// reviewFiles returns the number of the changes without the folders that
// only hold other changes.
func reviewFiles(changes []api.ReviewChange) *int {
	holds := make(map[string]bool)
	for _, c := range changes {
		for p := path.Dir(c.Path); p != "." && p != "/"; p = path.Dir(p) {
			holds[p] = true
		}
	}
	folder := func(s *api.ReviewSide) bool { return s == nil || s.Type == api.ReviewSideTypeDir }
	n := 0
	for _, c := range changes {
		if !holds[c.Path] || !folder(c.Old) || !folder(c.New) {
			n++
		}
	}
	return &n
}

// copyDiff returns a deep copy of d, so that a test can change its value
// after SetReview.
func copyDiff(d api.ReviewDiff) api.ReviewDiff {
	b, err := json.Marshal(d)
	if err != nil {
		panic(err)
	}
	var out api.ReviewDiff
	if err := json.Unmarshal(b, &out); err != nil {
		panic(err)
	}
	if out.Changes == nil {
		out.Changes = []api.ReviewChange{}
	}
	return out
}

// copyChange returns a copy of c with its own line counts.
func copyChange(c api.ReviewChange) api.ReviewChange {
	if c.LinesAdded != nil {
		c.LinesAdded = ptr(*c.LinesAdded)
	}
	if c.LinesDeleted != nil {
		c.LinesDeleted = ptr(*c.LinesDeleted)
	}
	return c
}

// copyApply returns a deep copy of an apply request.
func copyApply(r api.ReviewApply) api.ReviewApply {
	b, _ := json.Marshal(r)
	var out api.ReviewApply
	_ = json.NewDecoder(bytes.NewReader(b)).Decode(&out)
	return out
}
