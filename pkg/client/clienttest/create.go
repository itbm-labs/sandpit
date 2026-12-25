package clienttest

import (
	"fmt"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/templates/imageref"
	"github.com/itbm-labs/sandpit/pkg/api"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The rules of StrictCreate.
//
// With StrictCreate, a create selects its template as the daemon does: the
// template of the agent file (AddAgentFile), or else the
// template of the request, the template of the agent in the settings, or the
// default template of the agent for the base image. Then:
//
//   - The name of an official agent template of another Sandpit version that
//     is not in Templates gives 404 at the create, with no sandbox, because
//     the daemon cannot make it. An older daemon, without the feature
//     api.FeatureOfficialTemplates, makes no official template at all. A
//     create that uses a sandbox that exists does not need the template.
//   - A create with no name uses the sandbox that has the same agent,
//     folder and mode. A create with a name uses the sandbox with this name,
//     or gives 409 when the sandbox is for another agent or folder.
//     The operation tells if the sandbox existed before (Reused). A sandbox
//     whose create did not end is made again, with the same ID and name.
//   - The operation of a create shows a download of pullBytes when the
//     template is not in Templates. For an official agent template, this is
//     the download of the base image, when that is not in Templates, and the
//     layer of the agent comes after it. The end of the create adds the
//     template. A create that fails (FailCreate) leaves no sandbox.
//
// A forced remove stops a create that has not ended, as in the daemon, also
// without StrictCreate.

// strictCreate sets the template of the new sandbox sb. template is the one
// of the request, or nil. It returns the official agent template that the
// daemon makes for the sandbox, or nil for another template. It returns the
// error of the daemon for an official agent template that the daemon cannot
// make, unless a sandbox exists for the request. The caller holds s.mu.
func (s *Server) strictCreate(sb *api.Sandbox, template *string, unnamed bool) (*officialtemplates.Template, *api.Error) {
	setting := ""
	if s.Settings.Agents != nil {
		setting = (*s.Settings.Agents)[sb.Agent]
	}
	base := officialtemplates.BaseImage("")
	if b := s.Settings.TemplatesBaseImage; b != nil {
		base = officialtemplates.BaseImage(*b)
	}
	ref, build := officialtemplates.Choose(sb.Agent, deref(template), setting, base)
	if deref(template) == "" {
		// An agent file can give another template.
		if info, ok := s.agentInfo(sb.Agent); ok && info.Source == api.AgentSourceUser {
			ref, build = deref(info.Template), nil
			if tmpl, _, ok := officialtemplates.ParseRef(ref); ok && officialtemplates.IsCurrent(ref, base) {
				if tp, ok := officialtemplates.Lookup(tmpl); ok {
					build = &tp
				}
			}
		}
	}
	sb.Template.Ref = ref
	var name *string
	if !unnamed {
		name = &sb.Name
		if old := s.find(sb.Name); old != nil && !sameWork(old, sb) {
			return nil, &api.Error{Code: "conflict", Message: fmt.Sprintf("the name %s is taken by a sandbox for another workspace or agent", sb.Name),
				Hint: ptr("Use another name, or remove the sandbox: sandpit rm " + sb.Name)}
		}
	}
	tmpl, _, official := officialtemplates.ParseRef(ref)
	same := s.sameSandbox(sb, name)
	if !official || s.hasTemplate(ref) || same != nil && !incompleteCreate(same) {
		return build, nil
	}
	if s.hasFeatureLocked(api.FeatureOfficialTemplates) {
		if build != nil {
			return build, nil
		}
		return nil, &api.Error{Code: "not_found",
			Message: fmt.Sprintf("the official template %s is not on this host; the name is not the one of this Sandpit version and base image", ref),
			Hint:    ptr("Remove the template reference, or get the template with sandpit template build --official " + tmpl)}
	}
	return nil, &api.Error{Code: "not_found",
		Message: fmt.Sprintf("the official template %s is not built on this host; the daemon does not build templates", ref),
		Hint:    ptr("Build it once with the CLI: sandpit template build --official " + tmpl)}
}

// sameWork tells if two sandboxes have the same agent, folder and mode.
func sameWork(a, b *api.Sandbox) bool {
	folder := func(sb *api.Sandbox) string {
		if sb.Workspace == nil {
			return ""
		}
		return *sb.Workspace
	}
	return a.Agent == b.Agent && a.Mode == b.Mode && folder(a) == folder(b)
}

// sameSandbox returns the sandbox that a create for sb uses, or nil. name is
// the name of the request, or nil. The caller holds s.mu.
func (s *Server) sameSandbox(sb *api.Sandbox, name *string) *api.Sandbox {
	if name != nil {
		return s.find(*name)
	}
	if sb.Workspace == nil {
		return nil
	}
	for _, old := range s.Sandboxes {
		if sameWork(old, sb) {
			return old
		}
	}
	return nil
}

// reuseOp returns the operation of a create that uses the sandbox sb. The
// caller holds s.mu.
func (s *Server) reuseOp(sb *api.Sandbox, start bool) *api.Operation {
	op := s.newOp(api.OperationKindSandboxCreate, sb.Id, func(op *api.Operation) {
		if start {
			sb.State = api.SandboxStateRunning
		}
		op.Sandbox = opSandbox(sb)
	})
	s.opReuses[op.Id] = true
	if !s.NoReused {
		op.Reused = ptr(true)
	}
	return op
}

// hasTemplate tells if Templates has the reference. The caller holds s.mu.
func (s *Server) hasTemplate(ref string) bool {
	want, err := imageref.Normalise(strings.TrimSpace(ref))
	if err != nil {
		return false
	}
	for _, t := range s.Templates {
		if n, err := imageref.Normalise(t.Ref); err == nil && n == want {
			return true
		}
	}
	return false
}

// missingTemplate returns a template for the reference when Templates does
// not have it, else nil. The caller holds s.mu.
func (s *Server) missingTemplate(ref string) *api.Template {
	if s.hasTemplate(ref) {
		return nil
	}
	return &api.Template{Id: fmt.Sprintf("%012d", len(s.Templates)+1), Ref: ref, Digest: "sha256:" + strings.Repeat("cd", 32),
		SizeBytes: pullBytes, PulledAt: time.Now().UTC()}
}

// showPull makes the operation op show the download of its template. For the
// official agent template build, the download is the one of the base image,
// and the layer of the agent comes after it. The caller holds s.mu.
func (s *Server) showPull(op *api.Operation, build *officialtemplates.Template) {
	s.opPulls[op.Id] = true
	if build == nil {
		return
	}
	s.opLayers[op.Id] = build.Name
	base := officialtemplates.BaseImage("")
	if b := s.Settings.TemplatesBaseImage; b != nil {
		base = officialtemplates.BaseImage(*b)
	}
	if s.hasTemplate(base) {
		delete(s.opPulls, op.Id)
	}
}

// stopCreate ends the create of a sandbox that has not ended, as a forced
// remove in the daemon does. The caller holds s.mu.
func (s *Server) stopCreate(id string) {
	for _, op := range s.Operations {
		if op.Kind == api.OperationKindSandboxCreate && op.Target != nil && *op.Target == id && op.FinishedAt == nil {
			now := time.Now().UTC()
			op.State = api.OperationStateFailed
			op.Error = &api.Error{Code: "unavailable", Message: "the pull of the template stopped: the sandbox is being removed"}
			op.FinishedAt = &now
			op.Download = nil
		}
	}
}
