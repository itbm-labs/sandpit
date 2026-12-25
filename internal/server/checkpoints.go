package server

import (
	"context"
	"net/http"
	"path/filepath"

	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The endpoints of checkpoints and forks. A checkpoint is a copy of the
// state of a sandbox (package sandbox, checkpoint.go), and a fork is a new
// sandbox that starts from such a state (fork.go):
//
//   - GET and POST /v1/sandboxes/{id}/checkpoints list the checkpoints and
//     make one. GET and DELETE .../checkpoints/{checkpoint} give and remove
//     one.
//   - POST .../checkpoints/{checkpoint}/restore puts a state back.
//   - GET .../checkpoints/{checkpoint}/diff compares two states. The paths
//     and the patch come from the sandbox, so they are untrusted data. The
//     server sends them as data, and never logs them.
//   - POST /v1/sandboxes/{id}/fork makes a fork.
//
// Each change needs the run scope, as exec does: a token that can run a
// command in a sandbox can change its disk and its workspace. A new folder
// on the host for a fork must be in the roots of the token.

// checkpointManager holds the manager methods of checkpoints and forks
// (sandbox.Manager). The handlers answer 501 when the manager does not have
// them.
type checkpointManager interface {
	Checkpoints(key string) ([]*sandbox.Checkpoint, error)
	Checkpoint(key, cp string) (*sandbox.Checkpoint, error)
	CreateCheckpoint(ctx context.Context, req sandbox.CheckpointRequest) (*sandbox.Operation, error)
	RestoreCheckpoint(ctx context.Context, req sandbox.RestoreRequest) (*sandbox.Operation, error)
	RemoveCheckpoint(ctx context.Context, key, cp string) (*sandbox.Checkpoint, error)
	DiffCheckpoint(ctx context.Context, req sandbox.CheckpointDiffRequest) (*sandbox.CheckpointDiff, error)
	Fork(ctx context.Context, req sandbox.ForkRequest) (*sandbox.Operation, error)
}

var _ checkpointManager = (*sandbox.Manager)(nil)

// checkpointManager returns the checkpoint methods of the manager, or
// writes an error and returns false.
func (s *server) checkpointManager(w http.ResponseWriter, r *http.Request) (checkpointManager, bool) {
	m, ok := s.manager(w, r)
	if !ok {
		return nil, false
	}
	cm, ok := m.(checkpointManager)
	if !ok {
		s.writeError(w, r, newError(http.StatusNotImplemented, sandbox.CodeNotImplemented, "this daemon has no checkpoints"))
		return nil, false
	}
	return cm, true
}

// checkpointParts converts the parts of a request. No parts give nil.
func checkpointParts(parts *[]api.CheckpointPart) ([]sandbox.CheckpointPart, *apiError) {
	var out []sandbox.CheckpointPart
	for _, p := range deref(parts) {
		if !p.Valid() {
			return nil, invalid("a part must be disk or workspace, not %q", cleanParam(string(p)))
		}
		out = append(out, sandbox.CheckpointPart(p))
	}
	return out, nil
}

// ListCheckpoints implements api.ServerInterface.
func (s *server) ListCheckpoints(w http.ResponseWriter, r *http.Request, id api.SandboxID) {
	m, ok := s.checkpointManager(w, r)
	if !ok {
		return
	}
	list, err := m.Checkpoints(id)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := api.CheckpointList{Items: make([]api.Checkpoint, 0, len(list))}
	for _, cp := range list {
		out.Items = append(out.Items, *apiCheckpoint(cp))
	}
	writeJSON(w, http.StatusOK, out)
}

// CreateCheckpoint implements api.ServerInterface.
func (s *server) CreateCheckpoint(w http.ResponseWriter, r *http.Request, id api.SandboxID, _ api.CreateCheckpointParams) {
	m, ok := s.checkpointManager(w, r)
	if !ok {
		return
	}
	var body api.CheckpointCreate
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	parts, e := checkpointParts(body.Parts)
	if e != nil {
		s.writeError(w, r, e)
		return
	}
	op, err := m.CreateCheckpoint(background(r), sandbox.CheckpointRequest{Sandbox: id, Name: deref(body.Name), Parts: parts})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeOperation(w, op)
}

// GetCheckpoint implements api.ServerInterface.
func (s *server) GetCheckpoint(w http.ResponseWriter, r *http.Request, id api.SandboxID, checkpoint api.CheckpointID) {
	m, ok := s.checkpointManager(w, r)
	if !ok {
		return
	}
	cp, err := m.Checkpoint(id, checkpoint)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, apiCheckpoint(cp))
}

// DeleteCheckpoint implements api.ServerInterface.
func (s *server) DeleteCheckpoint(w http.ResponseWriter, r *http.Request, id api.SandboxID, checkpoint api.CheckpointID) {
	m, ok := s.checkpointManager(w, r)
	if !ok {
		return
	}
	cp, err := m.RemoveCheckpoint(background(r), id, checkpoint)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, apiCheckpoint(cp))
}

// RestoreCheckpoint implements api.ServerInterface.
func (s *server) RestoreCheckpoint(w http.ResponseWriter, r *http.Request, id api.SandboxID, checkpoint api.CheckpointID, _ api.RestoreCheckpointParams) {
	m, ok := s.checkpointManager(w, r)
	if !ok {
		return
	}
	var body api.CheckpointRestore
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	parts, e := checkpointParts(body.Parts)
	if e != nil {
		s.writeError(w, r, e)
		return
	}
	op, err := m.RestoreCheckpoint(background(r), sandbox.RestoreRequest{Sandbox: id, Checkpoint: checkpoint, Parts: parts})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeOperation(w, op)
}

// DiffCheckpoint implements api.ServerInterface. It uses the request
// context, so a client that goes away stops the comparison.
func (s *server) DiffCheckpoint(w http.ResponseWriter, r *http.Request, id api.SandboxID, checkpoint api.CheckpointID, params api.DiffCheckpointParams) {
	m, ok := s.checkpointManager(w, r)
	if !ok {
		return
	}
	parts, e := checkpointParts(params.Parts)
	if e != nil {
		s.writeError(w, r, e)
		return
	}
	d, err := m.DiffCheckpoint(r.Context(), sandbox.CheckpointDiffRequest{
		Sandbox: id,
		From:    checkpoint,
		To:      deref(params.To),
		Parts:   parts,
		Patch:   deref(params.Patch),
	})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, apiCheckpointDiff(d))
}

// ForkSandbox implements api.ServerInterface.
func (s *server) ForkSandbox(w http.ResponseWriter, r *http.Request, id api.SandboxID, _ api.ForkSandboxParams) {
	m, ok := s.checkpointManager(w, r)
	if !ok {
		return
	}
	var body api.SandboxFork
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	req := sandbox.ForkRequest{
		Sandbox:    id,
		Name:       deref(body.Name),
		Checkpoint: deref(body.Checkpoint),
		Workspace:  deref(body.Workspace),
		Worktree:   deref(body.Worktree),
		Start:      deref(body.Start),
	}
	if req.Workspace != "" {
		if !filepath.IsAbs(req.Workspace) {
			s.writeError(w, r, invalid("workspace must be an absolute host path"))
			return
		}
		req.Workspace = filepath.Clean(req.Workspace)
	}
	if e := s.authorizeFork(r, id, req); e != nil {
		s.writeError(w, r, e)
		return
	}
	if req.Worktree != "" {
		req.WorktreeAllowed = worktreeCheck(r)
	}
	req.MCPServers = s.ownMCPServers(id)
	op, err := m.Fork(background(r), req)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeOperation(w, op)
}

// ownMCPServers returns the names of the MCP servers that only this sandbox
// has. A fork only warns about them, so an error gives none.
func (s *server) ownMCPServers(id string) []string {
	if s.opts.MCP == nil {
		return nil
	}
	sb, err := s.mgr.Lookup(id)
	if err != nil || sb == nil {
		return nil
	}
	list, err := s.opts.MCP.List(sb.Name, "")
	if err != nil {
		s.log.Warn("cannot list the MCP servers of the source of a fork", "sandbox", sb.Name, "error", err)
		return nil
	}
	var names []string
	for _, srv := range list {
		names = append(names, srv.Name)
	}
	return names
}

// authorizeFork checks the new folder of a fork: below the admin scope, it
// must be in the roots of the token. The other settings of the fork come
// from its source. A token that can fork the source can also run commands in
// it, so these settings give the token nothing new.
func (s *server) authorizeFork(r *http.Request, id string, req sandbox.ForkRequest) *apiError {
	if isAdmin(r) {
		return nil
	}
	if req.Workspace != "" && !rootsAllow(r, req.Workspace) {
		return errOutsideRoots(r, "the workspace")
	}
	if req.Worktree != "" {
		_, ws := s.reviewTarget(id)
		if p, _ := principalOf(r); ws != "" && !worktreeInRoots(p.roots, ws, req.Worktree) {
			return errWorktreeRoots()
		}
	}
	return nil
}

// apiCheckpoint converts a checkpoint to the API model.
func apiCheckpoint(cp *sandbox.Checkpoint) *api.Checkpoint {
	if cp == nil {
		return nil
	}
	out := &api.Checkpoint{
		Id:        cp.ID,
		Name:      ptrIf(cp.Name),
		SandboxId: cp.SandboxID,
		Sandbox:   cp.Sandbox,
		CreatedAt: cp.CreatedAt,
		Reason:    api.CheckpointReason(cp.Reason),
		Warnings:  slicePtr(cp.Warnings),
	}
	if d := cp.Disk; d != nil {
		out.Disk = &api.CheckpointDisk{Bytes: d.Bytes, Shared: ptrIf(d.Shared), PausedMs: ptrIf(d.PausedMS)}
	}
	if ws := cp.Workspace; ws != nil {
		out.Workspace = &api.CheckpointWorkspace{
			Path:    ws.Path,
			Files:   ws.Files,
			Bytes:   ws.Bytes,
			Head:    ptrIf(ws.Head),
			Branch:  ptrIf(ws.Branch),
			Skipped: ptrIf(ws.Skipped),
		}
	}
	return out
}

// apiCheckpointDiff converts the difference between two states.
func apiCheckpointDiff(d *sandbox.CheckpointDiff) api.CheckpointDiff {
	return api.CheckpointDiff{
		From:           d.From,
		To:             d.To,
		Disk:           apiCheckpointChanges(d.Disk),
		Review:         apiCheckpointChanges(d.Review),
		Workspace:      apiCheckpointChanges(d.Workspace),
		Patch:          ptrIf(d.Patch),
		PatchTruncated: ptrIf(d.PatchMore),
		Notes:          slicePtr(d.Notes),
	}
}

func apiCheckpointChanges(c *sandbox.CheckpointChanges) *api.CheckpointChanges {
	if c == nil {
		return nil
	}
	out := &api.CheckpointChanges{Changes: make([]api.CheckpointChange, 0, len(c.Changes)), Truncated: ptrIf(c.More)}
	size := func(n int64) *int64 {
		if n < 0 {
			return nil
		}
		return &n
	}
	for _, ch := range c.Changes {
		var oldMode, newMode *int
		if m := ch.Mode; m != nil {
			oldMode, newMode = ptr(int(m.Old)), ptr(int(m.New))
		}
		out.Changes = append(out.Changes, api.CheckpointChange{
			Path:         ch.Path,
			Kind:         api.CheckpointChangeKind(ch.Status),
			Dir:          ptrIf(ch.Folder),
			OldSize:      size(ch.OldSize),
			NewSize:      size(ch.NewSize),
			Binary:       ptrIf(ch.Binary),
			LinesAdded:   ptrIf(ch.Added),
			LinesDeleted: ptrIf(ch.Deleted),
			OldMode:      oldMode,
			NewMode:      newMode,
		})
	}
	return out
}
