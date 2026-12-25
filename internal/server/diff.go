package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The endpoints of review mode. In review mode, the writes of a sandbox go
// to the upper layer of an overlay, and the host workspace gets them only
// when the user applies them:
//
//   - GET /v1/sandboxes/{id}/diff lists the changes (sandbox.Manager.Diff).
//   - GET /v1/sandboxes/{id}/diff/patch streams the changes as a patch in
//     the format of git diff (sandbox.Manager.Patch). POST does the same
//     with the options in the body, and can name the digests of the
//     changes that the client saw (expect).
//   - POST /v1/sandboxes/{id}/apply copies the selected changes to the
//     host, or discards them (sandbox.Manager.Apply).
//
// The calls use the request context, so a client that goes away stops the
// call. Apply then stops between two changes, and each file write is
// atomic. The paths, the link targets and the patch come from the guest,
// so they are untrusted data. The server sends them as data, and never
// logs them.

// maxApplyBody is the largest body of POST /v1/sandboxes/{id}/apply and
// POST /v1/sandboxes/{id}/diff/patch. A ReviewApply can name
// review.MaxApplyPaths paths and as many expect items, so it can be larger
// than maxJSONBody.
const maxApplyBody = 8 << 20

// patchContentType is the media type of a patch.
const patchContentType = "text/x-diff; charset=utf-8"

// bodyLimit returns the largest request body that the server reads into
// memory for r: maxApplyBody for POST /v1/sandboxes/{id}/apply and POST
// /v1/sandboxes/{id}/diff/patch, maxImportCheckBody for POST
// /v1/sandboxes/import/check (move.go), else maxJSONBody. The idempotency
// middleware uses it before the router, so it matches the escaped path,
// as the router does.
func bodyLimit(r *http.Request) int64 {
	if r.Method == http.MethodPost && isApplyPath(r.URL.EscapedPath()) {
		return maxApplyBody
	}
	if r.Method == http.MethodPost && r.URL.EscapedPath() == "/v1/sandboxes/import/check" {
		return maxImportCheckBody
	}
	return maxJSONBody
}

// isApplyPath tells if p is the escaped path /v1/sandboxes/{id}/apply or
// /v1/sandboxes/{id}/diff/patch.
func isApplyPath(p string) bool {
	rest, ok := strings.CutPrefix(p, "/v1/sandboxes/")
	if !ok {
		return false
	}
	id, tail, ok := strings.Cut(rest, "/")
	return ok && id != "" && (tail == "apply" || tail == "diff/patch")
}

// GetSandboxDiff implements api.ServerInterface.
func (s *server) GetSandboxDiff(w http.ResponseWriter, r *http.Request, id api.SandboxID, params api.GetSandboxDiffParams) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	stat := deref(params.Stat)
	d, err := m.Diff(r.Context(), id, sandbox.DiffOptions{
		Paths: deref(params.Path), Stat: stat, Git: deref(params.Git), Ignored: deref(params.Ignored),
	})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	name, workspace := s.reviewTarget(id)
	writeJSON(w, http.StatusOK, apiReviewDiff(name, workspace, d, stat))
}

// GetSandboxPatch implements api.ServerInterface. The manager finds the
// changes and reads the start of the patch before it returns, so most
// errors come as a normal error answer. When the patch fails after the
// status is sent, the server breaks the connection, so that the client
// does not take a cut patch for a complete one.
func (s *server) GetSandboxPatch(w http.ResponseWriter, r *http.Request, id api.SandboxID, params api.GetSandboxPatchParams) {
	s.writePatch(w, r, id, params.Context, sandbox.PatchOptions{
		Paths: deref(params.Path), Binary: deref(params.Binary), Git: deref(params.Git), Ignored: deref(params.Ignored),
	})
}

// PostSandboxPatch implements api.ServerInterface. It is GetSandboxPatch
// with the options in the body, and the expect items of the client: the
// manager then checks that the changes are the changes that the client
// saw (review.CheckSeen).
func (s *server) PostSandboxPatch(w http.ResponseWriter, r *http.Request, id api.SandboxID) {
	var body api.ReviewPatch
	if err := decodeJSONLimit(w, r, &body, maxApplyBody); err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writePatch(w, r, id, body.Context, sandbox.PatchOptions{
		Paths: deref(body.Paths), Binary: deref(body.Binary), Git: deref(body.Git), Ignored: deref(body.Ignored),
		Expect: expectList(body.Expect),
	})
}

// writePatch writes the patch with the options o and the context lines (nil
// means review.DefaultContext).
func (s *server) writePatch(w http.ResponseWriter, r *http.Request, id api.SandboxID, contextLines *int, o sandbox.PatchOptions) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	o.Context = review.DefaultContext
	if contextLines != nil {
		o.Context = *contextLines
		if o.Context < 0 || o.Context > review.MaxContext {
			s.writeError(w, r, invalid("context must be from 0 to %d, not %d", review.MaxContext, o.Context))
			return
		}
	}
	rc, err := m.Patch(r.Context(), id, o)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	defer rc.Close()
	h := w.Header()
	h.Set("Content-Type", patchContentType)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	dw := &deadlineWriter{w: w, rc: http.NewResponseController(w)}
	if _, err := io.Copy(dw, rc); err != nil {
		if dw.err == nil && r.Context().Err() == nil {
			// The error comes from the patch, not from the client. The
			// errors of the review engine never hold file content.
			s.log.Warn("the patch of a sandbox stopped", "sandbox", s.sandboxName(r.Context(), id),
				"error", toAPIError(err).Message)
		}
		panic(http.ErrAbortHandler)
	}
}

// deadlineWriter sets a write deadline before each write, so that a client
// that does not read cannot keep a review run open: the run of a stopped
// sandbox holds the operation lock of the sandbox until it ends. err keeps
// the first write error.
type deadlineWriter struct {
	w   io.Writer
	rc  *http.ResponseController
	err error
}

func (d *deadlineWriter) Write(p []byte) (int, error) {
	_ = d.rc.SetWriteDeadline(time.Now().Add(streamWriteTimeout))
	n, err := d.w.Write(p)
	if err != nil && d.err == nil {
		d.err = err
	}
	return n, err
}

// ApplySandboxChanges implements api.ServerInterface. The answer is 200
// also when changes are refused or in conflict. When an error stops the
// apply after it changed the host, the answer is the error, and its hint
// tells how many changes the apply did.
func (s *server) ApplySandboxChanges(w http.ResponseWriter, r *http.Request, id api.SandboxID, _ api.ApplySandboxChangesParams) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	var body api.ReviewApply
	if err := decodeJSONLimit(w, r, &body, maxApplyBody); err != nil {
		s.writeError(w, r, err)
		return
	}
	req := applyRequest(body)
	res, err := m.Apply(r.Context(), id, req)
	if err != nil {
		s.writeError(w, r, applyError(err, res, req.Discard, s.sandboxName(r.Context(), id)))
		return
	}
	if res == nil {
		s.writeError(w, r, newError(http.StatusInternalServerError, sandbox.CodeInternal, "the apply gave no result"))
		return
	}
	writeJSON(w, http.StatusOK, apiReviewApplyResult(res))
}

// applyError maps an error of Apply. When the apply did changes before the
// error, the hint tells how many, so that the user knows that the host
// changed.
func applyError(err error, res *review.ApplyResult, discard bool, name string) *apiError {
	e := toAPIError(err)
	if res == nil || res.DryRun || res.Applied == 0 {
		return e
	}
	did := fmt.Sprintf("copied %d changes to the host", res.Applied)
	if discard {
		did = fmt.Sprintf("discarded %d changes", res.Applied)
	}
	hint := "Before the error, the apply " + did + ". See the changes that are left with: sandpit diff " + name
	if e.Hint != "" {
		hint = strings.TrimSuffix(e.Hint, ".") + ". " + hint
	}
	out := *e
	out.Hint = hint
	return &out
}

// applyRequest converts the body of an apply request. The manager checks
// the paths, the digests and the limits (review.CheckApplyRequest).
func applyRequest(b api.ReviewApply) review.ApplyRequest {
	req := review.ApplyRequest{
		Paths:     slices.Clone(deref(b.Paths)),
		Discard:   deref(b.Discard),
		DryRun:    deref(b.DryRun),
		Overwrite: deref(b.Overwrite),

		Merge:           deref(b.Merge),
		ConflictMarkers: deref(b.ConflictMarkers),
		SkipConflicts:   deref(b.SkipConflicts),

		Ignored: deref(b.Ignored),
	}
	req.Expect = expectList(b.Expect)
	return req
}

// expectList converts the expect items of a request. The manager checks
// them (review.CheckApplyRequest).
func expectList(in *[]api.ReviewExpect) []review.Expect {
	if in == nil {
		return nil
	}
	out := make([]review.Expect, 0, len(*in))
	for _, e := range *in {
		out = append(out, review.Expect{Path: e.Path, OldDigest: deref(e.OldDigest), NewDigest: deref(e.NewDigest)})
	}
	return out
}

// reviewTarget returns the name and the host workspace of a sandbox for
// ReviewDiff. It uses Lookup, which does not call the guest. When the
// sandbox is gone, it returns key and no workspace.
func (s *server) reviewTarget(key string) (name, workspace string) {
	if s.mgr == nil {
		return key, ""
	}
	sb, err := s.mgr.Lookup(key)
	if err != nil || sb == nil {
		return key, ""
	}
	workspace = sb.Workspace
	if workspace == "" {
		for _, mt := range sb.Mounts {
			if mt.Review {
				workspace = mt.Source
				break
			}
		}
	}
	return sb.Name, workspace
}

// decodeJSONLimit is decodeJSON with another body limit.
func decodeJSONLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) error {
	if err := checkJSONType(r); err != nil {
		return err
	}
	body, err := readBody(w, r, limit)
	if err != nil {
		return err
	}
	defer clear(body)
	if len(bytes.TrimSpace(body)) == 0 {
		return invalid("the request needs a JSON body")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return invalid("bad JSON body: %s", jsonErrorText(err))
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return invalid("bad JSON body: there is data after the JSON value")
	}
	return nil
}
