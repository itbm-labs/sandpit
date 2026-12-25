package clienttest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/templates/imageref"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// Template save.
//
// POST /v1/templates/save checks the request as the daemon does, in short:
//
//   - sandbox and ref are required, and the sandbox must exist (404);
//   - ref must be a registry reference with no digest, and not the name of
//     an official template (400);
//   - exclude has at most 64 paths, each absolute or "~/..." (400);
//   - include_workspace needs a sandbox in mountless or clone mode (400);
//   - a running sandbox without stop gives 409, with the hint "Stop it
//     first, or use --stop.".
//
// Saves records each request that the fake accepts. The operation of the
// kind template.save ends as the other operations do (OpPolls). When it
// ends, Templates gets a new template with the normalised reference, and
// the operation shows it. With FailSave, the operation fails with that
// error instead, and Templates does not change. CancelOperation cancels a
// save that has not ended.

// officialRegistry is the registry host of the official template names
// (package templates, Registry).
const officialRegistry = "sandpit.invalid"

// maxSaveExcludes is the largest number of paths in TemplateSave.exclude.
const maxSaveExcludes = 64

// SaveTemplate implements api.ServerInterface.
func (s *Server) SaveTemplate(w http.ResponseWriter, r *http.Request, _ api.SaveTemplateParams) {
	var req api.TemplateSave
	// As in the daemon: at most 1 MiB, and no unknown fields.
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "the request body is not valid JSON", "")
		return
	}
	req.Sandbox, req.Ref = strings.TrimSpace(req.Sandbox), strings.TrimSpace(req.Ref)
	switch {
	case req.Sandbox == "":
		writeError(w, http.StatusBadRequest, "invalid_argument", "sandbox is required", "")
		return
	case req.Ref == "":
		writeError(w, http.StatusBadRequest, "invalid_argument", "ref is required", "")
		return
	}
	ref, msg := saveRef(req.Ref)
	if msg != "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", msg, "Give a template name such as my-template:1.")
		return
	}
	if req.Exclude != nil {
		if len(*req.Exclude) > maxSaveExcludes {
			writeError(w, http.StatusBadRequest, "invalid_argument",
				fmt.Sprintf("too many paths to exclude: %d (the limit is %d)", len(*req.Exclude), maxSaveExcludes), "")
			return
		}
		for _, p := range *req.Exclude {
			if !validSavePath(p) {
				writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("bad path to exclude %q", p),
					`Give absolute guest paths, or paths that start with "~/", for example ~/.cache.`)
				return
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.find(req.Sandbox)
	if sb == nil {
		notFound(w, "sandbox", req.Sandbox)
		return
	}
	stop := req.Stop != nil && *req.Stop
	switch {
	case req.IncludeWorkspace != nil && *req.IncludeWorkspace && sb.Mode != api.Mountless && sb.Mode != api.Clone:
		writeError(w, http.StatusBadRequest, "invalid_argument",
			fmt.Sprintf("sandbox %s is in %s mode, so a save cannot include its workspace", sb.Name, sb.Mode),
			"Only a sandbox in mountless or clone mode has its workspace on the sandbox disk.")
		return
	case !stop && (sb.State == api.SandboxStateRunning || sb.State == api.SandboxStateStarting || sb.State == api.SandboxStateStopping):
		writeError(w, http.StatusConflict, "conflict", fmt.Sprintf("sandbox %s is running", sb.Name), "Stop it first, or use --stop.")
		return
	}
	s.Saves = append(s.Saves, req)
	fail := s.FailSave
	base := sb.Template
	op := s.newOp(api.OperationKindTemplateSave, ref, func(op *api.Operation) {
		if fail != nil {
			op.State = api.OperationStateFailed
			op.Error = fail
			return
		}
		labels := map[string]string{"org.opencontainers.image.base.name": base.Ref}
		if base.Digest != nil {
			labels["org.opencontainers.image.base.digest"] = *base.Digest
		}
		tpl := api.Template{
			Id:        fmt.Sprintf("%012d", len(s.Templates)+1),
			Ref:       ref,
			Digest:    "sha256:" + strings.Repeat("cd", 32),
			SizeBytes: 2 << 20,
			PulledAt:  time.Now().UTC(),
			Labels:    &labels,
		}
		s.Templates = append(s.Templates, tpl)
		op.Template = &tpl
		op.Sandbox = opSandbox(sb)
	})
	writeJSON(w, http.StatusAccepted, op)
}

// saveRef checks the reference of a saved template as the daemon does. It
// returns the normalised reference, or a message for a reference that the
// daemon refuses.
func saveRef(ref string) (string, string) {
	if strings.HasPrefix(ref, "oci-layout:") || strings.HasPrefix(ref, "docker-archive:") {
		return "", fmt.Sprintf("a saved template needs a registry reference, not %q", ref)
	}
	n, err := imageref.Normalise(ref)
	switch {
	case err != nil:
		return "", fmt.Sprintf("bad template reference %q", ref)
	case strings.Contains(n, "@"):
		return "", fmt.Sprintf("the reference of a saved template must not have a digest: %q", ref)
	case strings.HasPrefix(n, officialRegistry+"/"):
		return "", fmt.Sprintf("%q is the name of an official template", ref)
	}
	return n, ""
}

// validSavePath accepts a path to exclude as the daemon does: a clean
// absolute path that is not "/", or "~/" and a clean relative path.
func validSavePath(p string) bool {
	if p == "" || len(p) > 4096 || strings.IndexByte(p, 0) >= 0 {
		return false
	}
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return rest != "" && rest != "." && rest != ".." && !strings.HasPrefix(rest, "../") &&
			!path.IsAbs(rest) && path.Clean(rest) == rest
	}
	return path.IsAbs(p) && p != "/" && path.Clean(p) == p
}
