package server

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"mime"
	"net/http"
	"time"

	"github.com/itbm-labs/sandpit/internal/move"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The move of a sandbox from one daemon to another daemon.
//
// A client (client.Move) calls the four endpoints in this order:
//
//  1. GET /v1/sandboxes/{id}/export/manifest on the source gives the
//     manifest of the sandbox (move.Manifest, the schema
//     SandboxBundleManifest). The answer is the JSON text that the export
//     puts first in the bundle.
//  2. POST /v1/sandboxes/import/check on the target checks the manifest
//     and gives the import plan. It changes nothing.
//  3. GET /v1/sandboxes/{id}/export on the source streams the bundle
//     (application/x-tar). The sandbox must be stopped.
//  4. POST /v1/sandboxes/import on the target reads the bundle from the
//     request body and answers 202 with the operation of the kind
//     sandbox.import.
//
// The limits:
//
//   - The body of the check has at most maxImportCheckBody bytes: a
//     manifest of move.MaxManifest bytes and the other fields. The
//     handler gives the manifest to move.ParseManifest as the client sent
//     it. ParseManifest ignores a field that it does not know, and it
//     records an extension that it does not know, which stops the import.
//   - The body of the import has at most maxMoveBody bytes (413 over it).
//     This is the largest bundle that the move format allows. The manager
//     applies the real limit of each part of the bundle, and it checks the
//     free disk space before and during the read. The read stops when no
//     data comes for importIdleTimeout.
//   - The export stops when the client reads no data for
//     exportIdleTimeout, because the export holds the operation lock of
//     the sandbox. An error after the first byte of the bundle breaks the
//     connection, so that the client sees a stream that is not complete.
//
// The server never logs a manifest, a bundle or a request body. The
// manifest has the names of secrets, never their values.

// Limits of the move endpoints. Tests change them.
var (
	// maxImportCheckBody is the largest body of POST
	// /v1/sandboxes/import/check.
	maxImportCheckBody int64 = move.MaxManifest + 64<<10
	// maxMoveBody is the largest body of POST /v1/sandboxes/import.
	maxMoveBody = moveBodyLimit(move.DefaultLimits())
	// exportIdleTimeout stops an export when the client reads no data for
	// this time.
	exportIdleTimeout = 5 * time.Minute
)

// Tar sizes for moveBodyLimit.
const (
	// tarBlock is the size of a tar header and the unit of the padding.
	tarBlock = 512
	// tarMember is the space of the header and the largest padding of a
	// tar member.
	tarMember = 2 * tarBlock
	// layerEntryOverhead is the space of one layer entry around its data:
	// a PAX header member with the name, the link target and an extended
	// attribute, and the header of the entry, each with its padding.
	layerEntryOverhead = 2*tarMember + 2*move.MaxPath
	// templateMetaBytes is the space of index.json and oci-layout, which
	// do not count towards Limits.MaxTemplateBytes.
	templateMetaBytes = 2<<20 + 2*tarMember
	// bundleTail is the space of the end member and of the end of the tar
	// stream.
	bundleTail = 64 << 10
)

// moveBodyLimit returns the largest bundle that a move.Reader with the
// limits l accepts: the manifest, the template, the larger of the layer
// and the disk image, the end member, and the tar headers and padding of
// each member. The sum stops at math.MaxInt64.
func moveBodyLimit(l move.Limits) int64 {
	disk := satAdd(l.MaxDiskBytes, satMul(l.MaxDiskBytes/move.ExtentAlign, tarBlock))
	layer := satAdd(l.MaxLayerBytes, satMul(l.MaxLayerEntries, layerEntryOverhead))
	return satAdd(
		l.MaxManifest, tarMember,
		l.MaxTemplateBytes, satMul(int64(l.MaxTemplateFiles), tarMember), templateMetaBytes,
		max(disk, layer),
		bundleTail,
	)
}

// satAdd adds numbers that are not negative. The sum stops at
// math.MaxInt64.
func satAdd(n ...int64) int64 {
	var sum int64
	for _, v := range n {
		if v < 0 || sum > math.MaxInt64-v {
			return math.MaxInt64
		}
		sum += v
	}
	return sum
}

// satMul multiplies two numbers that are not negative. The product stops
// at math.MaxInt64.
func satMul(a, b int64) int64 {
	if a < 0 || b < 0 || (a != 0 && b > math.MaxInt64/a) {
		return math.MaxInt64
	}
	return a * b
}

// sandboxMover holds the manager methods of a move (sandbox.Manager). The
// handlers answer 501 when the manager does not have them.
type sandboxMover interface {
	ExportManifest(ctx context.Context, key string) (*move.Manifest, error)
	Export(ctx context.Context, key string, o sandbox.ExportOptions, w io.Writer) error
	CheckImport(ctx context.Context, man *move.Manifest, o sandbox.ImportOptions) (*sandbox.ImportPlan, error)
	Import(ctx context.Context, r io.Reader, o sandbox.ImportOptions) (*sandbox.Operation, error)
}

// The manager of the daemon has the move methods. Without them, each move
// endpoint answers 501.
var _ sandboxMover = (*sandbox.Manager)(nil)

// mover returns the move methods of the manager, or writes an error and
// returns false.
func (s *server) mover(w http.ResponseWriter, r *http.Request) (sandboxMover, bool) {
	m, ok := s.manager(w, r)
	if !ok {
		return nil, false
	}
	mv, ok := m.(sandboxMover)
	if !ok {
		s.writeError(w, r, newError(http.StatusNotImplemented, sandbox.CodeNotImplemented, "this daemon cannot move a sandbox"))
		return nil, false
	}
	return mv, true
}

// GetSandboxExportManifest implements api.ServerInterface. The answer is
// the manifest as the export writes it.
func (s *server) GetSandboxExportManifest(w http.ResponseWriter, r *http.Request, id api.SandboxID) {
	mv, ok := s.mover(w, r)
	if !ok {
		return
	}
	man, err := mv.ExportManifest(r.Context(), id)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if man == nil {
		s.writeError(w, r, newError(http.StatusInternalServerError, sandbox.CodeInternal, "the export gave no manifest"))
		return
	}
	data, err := move.EncodeManifest(man)
	if err != nil {
		s.writeError(w, r, newError(http.StatusInternalServerError, sandbox.CodeInternal, "cannot encode the manifest: %s", err.Error()))
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(append(data, '\n'))
}

// ExportSandbox implements api.ServerInterface.
func (s *server) ExportSandbox(w http.ResponseWriter, r *http.Request, id api.SandboxID, params api.ExportSandboxParams) {
	mv, ok := s.mover(w, r)
	if !ok {
		return
	}
	var o sandbox.ExportOptions
	if params.Template != nil && !*params.Template {
		o.NoTemplate = true
	}
	if params.Disk != nil {
		if !params.Disk.Valid() {
			s.writeError(w, r, invalid("disk must be rootfs-layer or disk-image, not %q", cleanParam(string(*params.Disk))))
			return
		}
		o.Disk = string(*params.Disk)
	}
	s.streamExport(w, r, "sandbox", s.sandboxName(r.Context(), id), func(ew io.Writer) error { return mv.Export(r.Context(), id, o, ew) })
}

// streamExport answers with the tar stream that export writes. An error
// before the first byte gives a JSON error answer. An error after it breaks
// the connection. what and name name the exported object for the log.
func (s *server) streamExport(w http.ResponseWriter, r *http.Request, what, name string, export func(io.Writer) error) {
	ew := &exportWriter{w: w, rc: http.NewResponseController(w)}
	err := export(ew)
	if !ew.started {
		if err == nil {
			err = newError(http.StatusInternalServerError, sandbox.CodeInternal, "the export wrote no data")
		}
		s.writeError(w, r, err)
		return
	}
	if err != nil {
		if ew.err == nil && r.Context().Err() == nil {
			// The error comes from the export, not from the client.
			s.log.Warn("the export of a "+what+" stopped", what, name, "error", toAPIError(err).Message)
		}
		// Break the connection, so that the client does not get the end
		// of a complete answer.
		panic(http.ErrAbortHandler)
	}
	// Send the data that the response writer holds, with the same limit
	// as each write.
	_ = ew.rc.SetWriteDeadline(time.Now().Add(exportIdleTimeout))
	_ = ew.rc.Flush()
	_ = ew.rc.SetWriteDeadline(time.Time{})
}

// exportWriter is the response writer of an export. The first write of
// data sends the status 200 and the headers of a tar stream, so that an
// error before it can still be a JSON error answer. Before each write, it
// moves the write deadline of the connection. err keeps the first write
// error.
type exportWriter struct {
	w       http.ResponseWriter
	rc      *http.ResponseController
	started bool
	err     error
}

func (e *exportWriter) Write(p []byte) (int, error) {
	if e.err != nil {
		return 0, e.err
	}
	if len(p) == 0 {
		return 0, nil
	}
	if !e.started {
		e.started = true
		h := e.w.Header()
		h.Set("Content-Type", "application/x-tar")
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		e.w.WriteHeader(http.StatusOK)
	}
	_ = e.rc.SetWriteDeadline(time.Now().Add(exportIdleTimeout))
	n, err := e.w.Write(p)
	if err != nil {
		e.err = err
	}
	return n, err
}

// importCheckRequest is the body of POST /v1/sandboxes/import/check (the
// schema SandboxImportCheck). The manifest stays as JSON text for
// move.ParseManifest.
type importCheckRequest struct {
	Manifest   json.RawMessage `json:"manifest"`
	Name       *string         `json:"name,omitempty"`
	Workspace  *string         `json:"workspace,omitempty"`
	DropMounts *bool           `json:"drop_mounts,omitempty"`
	// AllowSensitiveFolders accepts the home folder and the folders with
	// keys.
	AllowSensitiveFolders *bool   `json:"allow_sensitive_folders,omitempty"`
	Backend               *string `json:"backend,omitempty"`
}

// CheckSandboxImport implements api.ServerInterface.
func (s *server) CheckSandboxImport(w http.ResponseWriter, r *http.Request, _ api.CheckSandboxImportParams) {
	mv, ok := s.mover(w, r)
	if !ok {
		return
	}
	var req importCheckRequest
	if err := decodeJSONLimit(w, r, &req, maxImportCheckBody); err != nil {
		s.writeError(w, r, err)
		return
	}
	if len(req.Manifest) == 0 || string(req.Manifest) == "null" {
		s.writeError(w, r, invalid("the request needs the manifest of the sandbox").
			withHint("Get the manifest from the source daemon with GET /v1/sandboxes/{id}/export/manifest."))
		return
	}
	man, err := move.ParseManifest(req.Manifest)
	if err != nil {
		s.writeError(w, r, invalid("the manifest is not valid: %s", err.Error()).
			withHint("Get the manifest again from the source daemon."))
		return
	}
	plan, err := mv.CheckImport(r.Context(), man, sandbox.ImportOptions{
		Name:       deref(req.Name),
		Workspace:  deref(req.Workspace),
		DropMounts: deref(req.DropMounts),
		Backend:    deref(req.Backend),

		AllowSensitive: deref(req.AllowSensitiveFolders),
	})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if plan == nil {
		s.writeError(w, r, newError(http.StatusInternalServerError, sandbox.CodeInternal, "the check gave no plan"))
		return
	}
	writeJSON(w, http.StatusOK, apiImportPlan(plan))
}

// apiImportPlan converts an import plan. The lists are never null.
func apiImportPlan(p *sandbox.ImportPlan) api.SandboxImportPlan {
	out := api.SandboxImportPlan{
		Ok:            p.OK,
		Name:          p.Name,
		Backend:       p.Backend,
		Mode:          api.WorkspaceMode(p.Mode),
		NeedsTemplate: ptr(p.NeedsTemplate),
		Problems:      make([]api.ImportProblem, 0, len(p.Problems)),
	}
	if p.DiskFormat != "" {
		out.DiskFormat = ptr(p.DiskFormat)
	}
	for _, pr := range p.Problems {
		ap := api.ImportProblem{Code: pr.Code, Message: pr.Message}
		if pr.Hint != "" {
			ap.Hint = ptr(pr.Hint)
		}
		out.Problems = append(out.Problems, ap)
	}
	warnings := append([]string{}, p.Warnings...)
	out.Warnings = &warnings
	return out
}

// ImportSandbox implements api.ServerInterface.
func (s *server) ImportSandbox(w http.ResponseWriter, r *http.Request, params api.ImportSandboxParams) {
	mv, ok := s.mover(w, r)
	if !ok {
		return
	}
	if ct := r.Header.Get("Content-Type"); ct != "" {
		mt, _, err := mime.ParseMediaType(ct)
		if err != nil || (mt != "application/x-tar" && mt != "application/octet-stream") {
			s.writeError(w, r, newError(http.StatusUnsupportedMediaType, sandbox.CodeInvalid,
				"the request body must be a tar stream (Content-Type: application/x-tar)"))
			return
		}
	}
	if r.Body == nil || r.Body == http.NoBody {
		s.writeError(w, r, invalid("the request body is empty; send the move bundle as a tar stream"))
		return
	}
	body := &importBody{r: http.MaxBytesReader(w, r.Body, maxMoveBody), rc: http.NewResponseController(w)}
	defer body.done()
	op, err := mv.Import(r.Context(), body, sandbox.ImportOptions{
		Name:       deref(params.Name),
		Workspace:  deref(params.Workspace),
		DropMounts: deref(params.DropMounts),
		Backend:    deref(params.Backend),
		Start:      deref(params.Start),

		AllowSensitive: deref(params.AllowSensitiveFolders),
	})
	if err != nil {
		if body.tooLarge {
			s.writeError(w, r, newError(http.StatusRequestEntityTooLarge, sandbox.CodeInvalid,
				"the move bundle is larger than %d bytes", maxMoveBody).withHint("Export the sandbox again, and send only that bundle."))
			return
		}
		s.writeError(w, r, err)
		return
	}
	if op == nil {
		s.writeError(w, r, newError(http.StatusInternalServerError, sandbox.CodeInternal, "the import gave no operation"))
		return
	}
	s.log.Info("sandbox import started", "op", op.ID, "sandbox", op.Target)
	s.writeOperation(w, op)
}
