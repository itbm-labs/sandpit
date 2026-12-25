package clienttest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The builder sandboxes, and the export and the push of a template.
//
// As in the daemon, a create request with builder gives a builder sandbox
// with a name of the daemon. A builder with a cache key stays after its
// release, in the state stopped, and the next request with the same key and
// template gets it. The fake has no lease time: a builder stays until its
// release. With LoseBuilder, the next create that would get a kept builder
// fails with the reason builder_lost, and the builder goes. For a daemon of
// an earlier version, put "builder" in UnknownFields.

// BuilderRelease is one accepted release of a builder sandbox.
type BuilderRelease struct {
	// Sandbox is the name of the builder.
	Sandbox string
	Keep    bool
}

// Push is one accepted push of a template.
type Push struct{ Template, Destination string }

// builderState is the state of the builders and the pushes. The fields are
// guarded by Server.mu.
type builderState struct {
	leases   map[string]string // by sandbox ID
	renewals int
	releases []BuilderRelease
	pushes   []Push
}

// BuilderReleases returns the releases of builder sandboxes.
func (s *Server) BuilderReleases() []BuilderRelease {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.builders.releases)
}

// LeaseRenewals returns the number of accepted lease renewals.
func (s *Server) LeaseRenewals() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.builders.renewals
}

// Pushes returns the pushes of templates.
func (s *Server) Pushes() []Push {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.builders.pushes)
}

// builderLocked answers a create request with builder that a kept builder
// can serve, and returns true. Else it sets the builder part of the new
// sandbox sb. CreateSandbox calls it with s.mu held.
func (s *Server) builderLocked(w http.ResponseWriter, req *api.SandboxCreate, sb *api.Sandbox) bool {
	b := req.Builder
	if b == nil {
		return false
	}
	if req.Agent != "shell" || req.Name != nil || req.Workspace != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "a builder sandbox cannot have a name or a workspace", "")
		return true
	}
	if s.builders.leases == nil {
		s.builders.leases = map[string]string{}
	}
	cache := deref(b.Cache)
	for _, old := range s.Sandboxes {
		if cache == "" || old.Builder == nil || deref(old.Builder.Cache) != cache || old.Template.Ref != deref(req.Template) {
			continue
		}
		if old.Builder.InUse {
			cache = ""
			break
		}
		id := old.Id
		if s.LoseBuilder {
			s.LoseBuilder = false
			delete(s.Sandboxes, id)
			writeJSON(w, http.StatusAccepted, s.newOp(api.OperationKindSandboxCreate, id, func(op *api.Operation) {
				op.State = api.OperationStateFailed
				op.Error = &api.Error{Code: "conflict", Reason: ptr("builder_lost"), Message: "the builder sandbox of the build cache is not usable", Hint: ptr("Try again.")}
			}))
			return true
		}
		old.Builder = &api.SandboxBuilder{Cache: &cache, CacheLimitBytes: ptr(int64(BuildCacheLimit)), InUse: true, UsedAt: ptr(time.Now().UTC())}
		s.builders.leases[id] = b.LeaseId
		writeJSON(w, http.StatusAccepted, s.newOp(api.OperationKindSandboxCreate, id, func(op *api.Operation) {
			old.State = api.SandboxStateRunning
			c := *old
			op.Sandbox = &c
		}))
		return true
	}
	// A new builder never gets the ID of a builder that is gone.
	n := s.nextID("")
	sb.Name, sb.Id = "sandpit-build-"+n, "b0b0b0b0"+n[len(n)-4:]
	sb.Builder = &api.SandboxBuilder{InUse: true, UsedAt: ptr(time.Now().UTC())}
	if cache != "" {
		sb.Builder.Cache, sb.Builder.CacheLimitBytes = &cache, ptr(int64(BuildCacheLimit))
	}
	return false
}

// leased returns the builder id with the lease, or writes an error. The
// caller holds s.mu.
func (s *Server) leased(w http.ResponseWriter, id, lease string) *api.Sandbox {
	sb := s.find(id)
	if sb == nil {
		notFound(w, "sandbox", id)
		return nil
	}
	if sb.Builder == nil || !sb.Builder.InUse || s.builders.leases[sb.Id] != lease {
		writeError(w, http.StatusConflict, "conflict", fmt.Sprintf("the lease of the builder sandbox %s ended", sb.Name), "Start the build again.")
		return nil
	}
	return sb
}

// RenewLease implements api.ServerInterface.
func (s *Server) RenewLease(w http.ResponseWriter, r *http.Request, id string) {
	var req api.BuilderLease
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "bad body", "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.leased(w, id, req.LeaseId) == nil {
		return
	}
	s.builders.renewals++
	w.WriteHeader(http.StatusNoContent)
}

// ReleaseBuilder implements api.ServerInterface. The release takes effect at
// once: a client does not have to wait for the operation.
func (s *Server) ReleaseBuilder(w http.ResponseWriter, r *http.Request, id string) {
	var req api.BuilderRelease
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "bad body", "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.leased(w, id, req.LeaseId)
	if sb == nil {
		return
	}
	s.builders.releases = append(s.builders.releases, BuilderRelease{Sandbox: sb.Name, Keep: deref(req.Keep)})
	delete(s.builders.leases, sb.Id)
	switch {
	case deref(req.Keep):
		sb.Builder = nil
	case sb.Builder.Cache != nil:
		sb.Builder = &api.SandboxBuilder{Cache: sb.Builder.Cache, UsedAt: ptr(time.Now().UTC())}
		sb.State = api.SandboxStateStopped
	default:
		delete(s.Sandboxes, sb.Id)
	}
	writeJSON(w, http.StatusAccepted, s.newOp(api.OperationKindBuilderRelease, sb.Id, nil))
}

// ClearBuildCache implements api.ServerInterface. Each builder frees
// BuilderBytes.
func (s *Server) ClearBuildCache(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := api.BuildCacheClear{}
	for id, sb := range s.Sandboxes {
		switch {
		case sb.Builder == nil:
		case sb.Builder.InUse:
			out.InUse++
		default:
			out.Removed++
			out.FreedBytes += BuilderBytes
			delete(s.Sandboxes, id)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

const (
	// BuilderBytes is the size of each builder sandbox in the disk usage.
	BuilderBytes = 5 << 30
	// BuildCacheLimit is the size limit of the build cache.
	BuildCacheLimit = 20 << 30
)

// findTemplate returns the template with the ID, the digest or the
// reference, or writes an error. The caller holds s.mu.
func (s *Server) findTemplate(w http.ResponseWriter, id string) *api.Template {
	for i := range s.Templates {
		if t := &s.Templates[i]; t.Id == id || t.Ref == id || t.Digest == id {
			return t
		}
	}
	notFound(w, "template", id)
	return nil
}

// ExportTemplate implements api.ServerInterface. The archive is the text
// "archive of <template ID>". With FailExport, the answer is that error.
func (s *Server) ExportTemplate(w http.ResponseWriter, _ *http.Request, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.FailExport != nil {
		writeAPIError(w, s.FailExport)
		return
	}
	t := s.findTemplate(w, id)
	if t == nil {
		return
	}
	w.Header().Set("Content-Type", "application/x-tar")
	_, _ = fmt.Fprintf(w, "archive of %s", t.Id)
}

// PushTemplate implements api.ServerInterface.
func (s *Server) PushTemplate(w http.ResponseWriter, r *http.Request, _ api.PushTemplateParams) {
	var req api.TemplatePush
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Destination) == "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", "template and destination are required", "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.findTemplate(w, req.Template)
	if t == nil {
		return
	}
	c, fail := *t, s.FailExport
	s.builders.pushes = append(s.builders.pushes, Push{Template: req.Template, Destination: req.Destination})
	writeJSON(w, http.StatusAccepted, s.newOp(api.OperationKindTemplatePush, req.Destination, func(op *api.Operation) {
		if fail != nil {
			op.State, op.Error = api.OperationStateFailed, fail
			return
		}
		op.Template = &c
	}))
}

// LoseLeases ends the lease of each builder, as the daemon does when a
// client does not renew it.
func (s *Server) LoseLeases() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.builders.leases = map[string]string{}
}
