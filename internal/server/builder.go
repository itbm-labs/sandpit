package server

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The builder sandboxes and their build cache (package sandbox, section
// Builder sandboxes), and the export and the push of a template.

// builderManager holds the manager methods of the builder sandboxes
// (sandbox.Manager). The handlers answer 501 when the manager does not have
// them.
type builderManager interface {
	RenewLease(key, lease string) error
	ReleaseBuilder(key, lease string, keep bool) (*sandbox.Operation, error)
	PruneBuildCache(ctx context.Context) (*sandbox.BuildCachePruned, error)
	BuildCacheUsage(ctx context.Context) int64
}

var _ builderManager = (*sandbox.Manager)(nil)

// builders returns the builder methods of the manager, or writes an error
// and returns false.
func (s *server) builders(w http.ResponseWriter, r *http.Request) (builderManager, bool) {
	m, ok := s.manager(w, r)
	if !ok {
		return nil, false
	}
	bm, ok := m.(builderManager)
	if !ok {
		s.writeError(w, r, newError(http.StatusNotImplemented, sandbox.CodeNotImplemented, "this daemon has no builder sandboxes"))
		return nil, false
	}
	return bm, true
}

// createBuilderOptions adds the builder part of a create request to req.
// CreateSandbox calls it. The manager checks the values.
func createBuilderOptions(body *api.SandboxCreate, req *sandbox.CreateRequest) {
	b := body.Builder
	if b == nil {
		return
	}
	// A larger number than the limit stays larger as a duration.
	secs := min(max(b.LeaseSeconds, 0), int(sandbox.MaxLease/time.Second)+1)
	req.Builder = &sandbox.BuilderRequest{
		Cache:       deref(b.Cache),
		Lease:       b.LeaseId,
		LeaseTime:   time.Duration(secs) * time.Second,
		LocalImages: deref(b.LocalImages),
	}
}

// fillSandboxBuilder sets the builder field of a builder sandbox. It never
// shows the lease. apiSandbox calls it.
func fillSandboxBuilder(out *api.Sandbox, sb *sandbox.Sandbox) {
	if sb == nil || sb.Builder == nil {
		return
	}
	out.Builder = &api.SandboxBuilder{Cache: ptrIf(sb.Builder.Cache), CacheLimitBytes: ptrIf(sb.Builder.CacheLimit),
		InUse: sb.Builder.InUse, UsedAt: timePtr(sb.Builder.UsedAt)}
}

// RenewLease implements api.ServerInterface.
func (s *server) RenewLease(w http.ResponseWriter, r *http.Request, id api.SandboxID) {
	m, ok := s.builders(w, r)
	if !ok {
		return
	}
	var body api.BuilderLease
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	if err := m.RenewLease(id, body.LeaseId); err != nil {
		s.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ReleaseBuilder implements api.ServerInterface.
func (s *server) ReleaseBuilder(w http.ResponseWriter, r *http.Request, id api.SandboxID) {
	m, ok := s.builders(w, r)
	if !ok {
		return
	}
	var body api.BuilderRelease
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	op, err := m.ReleaseBuilder(id, body.LeaseId, deref(body.Keep))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeOperation(w, op)
}

// ClearBuildCache implements api.ServerInterface.
func (s *server) ClearBuildCache(w http.ResponseWriter, r *http.Request) {
	m, ok := s.builders(w, r)
	if !ok {
		return
	}
	p, err := m.PruneBuildCache(r.Context())
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.log.Info("build cache removed", "builders", p.Removed, "bytes", p.FreedBytes, "in_use", p.InUse)
	writeJSON(w, http.StatusOK, api.BuildCacheClear{Removed: p.Removed, FreedBytes: p.FreedBytes, InUse: p.InUse})
}

// buildCacheBytes returns the size of the builder sandboxes for the disk
// usage, or nil when the daemon has none of them.
func (s *server) buildCacheBytes(ctx context.Context) *int64 {
	m, ok := s.mgr.(builderManager)
	if !ok {
		return nil
	}
	return ptr(m.BuildCacheUsage(ctx))
}

// templateExporter holds the manager methods that give a template to
// another host (sandbox.Manager).
type templateExporter interface {
	ExportTemplate(ctx context.Context, key string, w io.Writer) error
	PushTemplate(ctx context.Context, key, dest string) (*sandbox.Operation, error)
}

var _ templateExporter = (*sandbox.Manager)(nil)

// exporter returns the export methods of the manager, or writes an error
// and returns false.
func (s *server) exporter(w http.ResponseWriter, r *http.Request) (templateExporter, bool) {
	m, ok := s.manager(w, r)
	if !ok {
		return nil, false
	}
	te, ok := m.(templateExporter)
	if !ok {
		s.writeError(w, r, newError(http.StatusNotImplemented, sandbox.CodeNotImplemented, "this daemon cannot export a template"))
		return nil, false
	}
	return te, true
}

// ExportTemplate implements api.ServerInterface. An error after the first
// byte of the archive breaks the connection, as for ExportSandbox.
func (s *server) ExportTemplate(w http.ResponseWriter, r *http.Request, id string) {
	m, ok := s.exporter(w, r)
	if !ok {
		return
	}
	s.streamExport(w, r, "template", cleanParam(id), func(ew io.Writer) error { return m.ExportTemplate(r.Context(), id, ew) })
}

// PushTemplate implements api.ServerInterface.
func (s *server) PushTemplate(w http.ResponseWriter, r *http.Request, _ api.PushTemplateParams) {
	m, ok := s.exporter(w, r)
	if !ok {
		return
	}
	var body api.TemplatePush
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	body.Template, body.Destination = strings.TrimSpace(body.Template), strings.TrimSpace(body.Destination)
	if body.Template == "" || body.Destination == "" {
		s.writeError(w, r, invalid("template and destination are required").
			withHint(`For example {"template": "my-template:1", "destination": "ghcr.io/acme/my-template:1"}.`))
		return
	}
	op, err := m.PushTemplate(background(r), body.Template, body.Destination)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeOperation(w, op)
}
