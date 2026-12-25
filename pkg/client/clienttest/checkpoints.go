package clienttest

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// Checkpoints and forks.
//
// The fake keeps the description of each checkpoint, and no data:
//
//   - A create makes a checkpoint with the parts of the request, or with
//     each part that the sandbox has. A name that another checkpoint of the
//     sandbox has gives 409.
//   - A restore adds a checkpoint with the reason restore. A part that the
//     checkpoint does not have gives 400.
//   - A comparison gives the answer of SetCheckpointDiff, with the IDs of
//     the two states.
//   - A fork adds a sandbox with the settings of its source. It gets the new
//     workspace of the request, and it has the state stopped when start is
//     not true.
//
// With SetApplyCheckpoints, an apply that writes changes makes a checkpoint
// with the reason apply. With SetFailCheckpoint, the operations of the three
// kinds fail at their end. CancelOperation cancels one that has not ended.

// checkpointState is the checkpoint state of a fake. Server.mu guards it.
type checkpointState struct {
	// lists holds the checkpoints by sandbox ID, the oldest first.
	lists map[string][]api.Checkpoint
	diff  api.CheckpointDiff
	fail  *api.Error
	// apply tells that an apply makes a checkpoint first.
	apply bool
}

// SetCheckpoints sets the checkpoints of the sandbox with the name or the ID
// key, the oldest first. An empty ID, sandbox, reason or time gets a value.
func (s *Server) SetCheckpoints(key string, list ...api.Checkpoint) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.find(key)
	if sb == nil {
		return
	}
	var out []api.Checkpoint
	for _, cp := range list {
		out = append(out, s.fillCheckpointLocked(sb, cp))
	}
	s.setCheckpointsLocked(sb, out)
}

// CheckpointList returns the checkpoints of a sandbox.
func (s *Server) CheckpointList(key string) []api.Checkpoint {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sb := s.find(key); sb != nil {
		return slices.Clone(s.checkpoints.lists[sb.Id])
	}
	return nil
}

// SetCheckpointDiff sets the answer of the comparisons.
func (s *Server) SetCheckpointDiff(d api.CheckpointDiff) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checkpoints.diff = d
}

// SetFailCheckpoint makes the checkpoint, restore and fork operations fail
// with e at their end. nil makes them succeed again.
func (s *Server) SetFailCheckpoint(e *api.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checkpoints.fail = e
}

// SetApplyCheckpoints sets if an apply in review mode first makes a
// checkpoint of the workspace, as the setting checkpoints.before_apply does.
func (s *Server) SetApplyCheckpoints(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checkpoints.apply = on
}

func (s *Server) setCheckpointsLocked(sb *api.Sandbox, list []api.Checkpoint) {
	if s.checkpoints.lists == nil {
		s.checkpoints.lists = map[string][]api.Checkpoint{}
	}
	s.checkpoints.lists[sb.Id] = list
	sb.Checkpoints = nil
	if len(list) > 0 {
		sb.Checkpoints = ptr(len(list))
	}
}

func (s *Server) fillCheckpointLocked(sb *api.Sandbox, cp api.Checkpoint) api.Checkpoint {
	if cp.Id == "" {
		s.idSeq++
		cp.Id = fmt.Sprintf("cp-%08x", s.idSeq)
	}
	cp.SandboxId, cp.Sandbox = sb.Id, sb.Name
	if cp.Reason == "" {
		cp.Reason = api.CheckpointReasonManual
	}
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = time.Now().UTC()
	}
	return cp
}

// newCheckpointLocked makes a checkpoint of sb with the parts.
func (s *Server) newCheckpointLocked(sb *api.Sandbox, name string, reason api.CheckpointReason, parts []api.CheckpointPart) api.Checkpoint {
	cp := api.Checkpoint{Reason: reason}
	if name != "" {
		cp.Name = &name
	}
	if len(parts) == 0 {
		parts = []api.CheckpointPart{api.CheckpointPartDisk}
		if hostFiles(sb) {
			parts = append(parts, api.CheckpointPartWorkspace)
		}
	}
	if slices.Contains(parts, api.CheckpointPartDisk) {
		cp.Disk = &api.CheckpointDisk{Bytes: 1 << 20}
		if sb.State == api.SandboxStateRunning {
			cp.Disk.PausedMs = ptr(int64(12))
		}
	}
	if slices.Contains(parts, api.CheckpointPartWorkspace) {
		cp.Workspace = &api.CheckpointWorkspace{Path: *sb.Workspace, Files: 3, Bytes: 4 << 10}
	}
	return s.fillCheckpointLocked(sb, cp)
}

// hostFiles tells if a sandbox shows the files of a host workspace.
func hostFiles(sb *api.Sandbox) bool {
	return (sb.Mode == api.Direct || sb.Mode == api.Review) && sb.Workspace != nil && *sb.Workspace != ""
}

// findCheckpointLocked returns the sandbox and the checkpoint of a request,
// or writes an error. An empty key finds only the sandbox.
func (s *Server) findCheckpointLocked(w http.ResponseWriter, id, key string) (*api.Sandbox, *api.Checkpoint) {
	sb := s.find(id)
	if sb == nil {
		notFound(w, "sandbox", id)
		return nil, nil
	}
	if key == "" {
		return sb, nil
	}
	list := s.checkpoints.lists[sb.Id]
	i := slices.IndexFunc(list, func(cp api.Checkpoint) bool { return cp.Id == key || cp.Name != nil && *cp.Name == key })
	if key == "latest" {
		i = len(list) - 1
	}
	if i < 0 {
		writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("sandbox %s has no checkpoint %q", sb.Name, key), "sandpit checkpoint ls "+sb.Name)
		return nil, nil
	}
	return sb, &list[i]
}

// checkParts checks the parts of a request for the sandbox sb.
func checkParts(sb *api.Sandbox, parts []api.CheckpointPart) string {
	for _, p := range parts {
		switch {
		case !p.Valid():
			return fmt.Sprintf("a part must be disk or workspace, not %q", p)
		case p == api.CheckpointPartWorkspace && !hostFiles(sb):
			return fmt.Sprintf("sandbox %s is in %s mode, so it has no workspace on the host", sb.Name, sb.Mode)
		}
	}
	return ""
}

func partsOf(p *[]api.CheckpointPart) []api.CheckpointPart {
	if p == nil {
		return nil
	}
	return *p
}

// checkpointOpLocked makes an operation whose end is done, or the error of
// SetFailCheckpoint.
func (s *Server) checkpointOpLocked(kind api.OperationKind, target string, done func(*api.Operation)) *api.Operation {
	return s.newOp(kind, target, func(op *api.Operation) {
		if e := s.checkpoints.fail; e != nil {
			op.State, op.Error = api.OperationStateFailed, e
			return
		}
		done(op)
	})
}

// ListCheckpoints implements api.ServerInterface.
func (s *Server) ListCheckpoints(w http.ResponseWriter, _ *http.Request, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb, _ := s.findCheckpointLocked(w, id, "")
	if sb == nil {
		return
	}
	writeJSON(w, http.StatusOK, api.CheckpointList{Items: append([]api.Checkpoint{}, s.checkpoints.lists[sb.Id]...)})
}

// CreateCheckpoint implements api.ServerInterface.
func (s *Server) CreateCheckpoint(w http.ResponseWriter, r *http.Request, id string, _ api.CreateCheckpointParams) {
	var req api.CheckpointCreate
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "bad body: "+err.Error(), "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sb, _ := s.findCheckpointLocked(w, id, "")
	if sb == nil {
		return
	}
	if msg := checkParts(sb, partsOf(req.Parts)); msg != "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", msg, "")
		return
	}
	name := ""
	if req.Name != nil {
		name = *req.Name
	}
	if name != "" && slices.ContainsFunc(s.checkpoints.lists[sb.Id], func(cp api.Checkpoint) bool { return cp.Name != nil && *cp.Name == name }) {
		writeError(w, http.StatusConflict, "conflict", fmt.Sprintf("sandbox %s has a checkpoint with the name %s", sb.Name, name), "")
		return
	}
	op := s.checkpointOpLocked(api.OperationKindCheckpointCreate, sb.Id, func(op *api.Operation) {
		cp := s.newCheckpointLocked(sb, name, api.CheckpointReasonManual, partsOf(req.Parts))
		s.setCheckpointsLocked(sb, append(s.checkpoints.lists[sb.Id], cp))
		c := *sb
		op.Sandbox, op.Checkpoint = &c, &cp
	})
	writeJSON(w, http.StatusAccepted, op)
}

// GetCheckpoint implements api.ServerInterface.
func (s *Server) GetCheckpoint(w http.ResponseWriter, _ *http.Request, id, checkpoint string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, cp := s.findCheckpointLocked(w, id, checkpoint); cp != nil {
		writeJSON(w, http.StatusOK, cp)
	}
}

// DeleteCheckpoint implements api.ServerInterface.
func (s *Server) DeleteCheckpoint(w http.ResponseWriter, _ *http.Request, id, checkpoint string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb, cp := s.findCheckpointLocked(w, id, checkpoint)
	if cp == nil {
		return
	}
	gone := *cp
	s.setCheckpointsLocked(sb, slices.DeleteFunc(slices.Clone(s.checkpoints.lists[sb.Id]), func(c api.Checkpoint) bool { return c.Id == gone.Id }))
	writeJSON(w, http.StatusOK, gone)
}

// RestoreCheckpoint implements api.ServerInterface.
func (s *Server) RestoreCheckpoint(w http.ResponseWriter, r *http.Request, id, checkpoint string, _ api.RestoreCheckpointParams) {
	var req api.CheckpointRestore
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "bad body: "+err.Error(), "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sb, cp := s.findCheckpointLocked(w, id, checkpoint)
	if cp == nil {
		return
	}
	parts := partsOf(req.Parts)
	msg := checkParts(sb, parts)
	for _, p := range parts {
		if msg == "" && (p == api.CheckpointPartDisk && cp.Disk == nil || p == api.CheckpointPartWorkspace && cp.Workspace == nil) {
			msg = fmt.Sprintf("checkpoint %s has no %s", cp.Id, p)
		}
	}
	if msg != "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", msg, "")
		return
	}
	if len(parts) == 0 {
		if cp.Disk != nil {
			parts = append(parts, api.CheckpointPartDisk)
		}
		if cp.Workspace != nil && (cp.Disk == nil || sb.Mode != api.Review) {
			parts = append(parts, api.CheckpointPartWorkspace)
		}
	}
	op := s.checkpointOpLocked(api.OperationKindCheckpointRestore, sb.Id, func(op *api.Operation) {
		safety := s.newCheckpointLocked(sb, "", api.CheckpointReasonRestore, parts)
		s.setCheckpointsLocked(sb, append(s.checkpoints.lists[sb.Id], safety))
		c := *sb
		op.Sandbox, op.Checkpoint = &c, &safety
	})
	writeJSON(w, http.StatusAccepted, op)
}

// DiffCheckpoint implements api.ServerInterface.
func (s *Server) DiffCheckpoint(w http.ResponseWriter, _ *http.Request, id, checkpoint string, params api.DiffCheckpointParams) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb, cp := s.findCheckpointLocked(w, id, checkpoint)
	if cp == nil {
		return
	}
	if msg := checkParts(sb, partsOf(params.Parts)); msg != "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", msg, "")
		return
	}
	d := s.checkpoints.diff
	d.From, d.To = cp.Id, "current"
	if params.To != nil && *params.To != "" && *params.To != "current" {
		_, to := s.findCheckpointLocked(w, id, *params.To)
		if to == nil {
			return
		}
		d.To = to.Id
	}
	if params.Patch == nil || !*params.Patch {
		d.Patch, d.PatchTruncated = nil, nil
	}
	if parts := partsOf(params.Parts); len(parts) > 0 {
		if !slices.Contains(parts, api.CheckpointPartDisk) {
			d.Disk, d.Review = nil, nil
		}
		if !slices.Contains(parts, api.CheckpointPartWorkspace) {
			d.Workspace, d.Patch = nil, nil
		}
	}
	writeJSON(w, http.StatusOK, d)
}

// ForkSandbox implements api.ServerInterface.
func (s *Server) ForkSandbox(w http.ResponseWriter, r *http.Request, id string, _ api.ForkSandboxParams) {
	var req api.SandboxFork
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "bad body: "+err.Error(), "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	key := str(req.Checkpoint)
	if key == "current" {
		key = ""
	}
	sb, cp := s.findCheckpointLocked(w, id, key)
	if sb == nil {
		return
	}
	from := &api.ForkSource{Id: sb.Id, Name: sb.Name}
	if cp != nil {
		if cp.Disk == nil {
			writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("checkpoint %s has no disk, so it cannot make a fork", cp.Id), "")
			return
		}
		from.Checkpoint = ptr(cp.Id)
	}
	folder, branch := str(req.Workspace), str(req.Worktree)
	if (folder != "" || branch != "") && !hostFiles(sb) {
		writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("sandbox %s is in %s mode, so its fork has no workspace on the host", sb.Name, sb.Mode), "")
		return
	}
	name := str(req.Name)
	if name == "" {
		name = strings.TrimSuffix(sb.Name, "-fork") + "-fork"
		for i := 2; s.find(name) != nil; i++ {
			name = fmt.Sprintf("%s-%04x", strings.TrimSuffix(sb.Name, "-fork")+"-fork", i)
		}
	} else if s.find(name) != nil {
		writeError(w, http.StatusConflict, "conflict", fmt.Sprintf("the name %s is taken", name), "Give another name: sandpit fork SANDBOX NAME.")
		return
	}
	c := *sb
	c.Id, c.Name, c.State = "", name, api.SandboxStateCreating
	c.CreatedAt = time.Now().UTC()
	c.StartedAt, c.AgentSession, c.Ports, c.Checkpoints, c.Error, c.Warnings = nil, nil, nil, nil, nil, &[]string{}
	c.ForkedFrom = from
	c.Mounts = slices.Clone(sb.Mounts)
	if sb.Labels != nil {
		l := maps.Clone(*sb.Labels)
		maps.DeleteFunc(l, func(k, _ string) bool { return strings.HasPrefix(k, "io.sandpit.env.") })
		c.Labels = &l
	}
	if branch != "" {
		folder = *sb.Workspace + ".worktrees/" + branch
	}
	switch {
	case folder != "":
		c.Workspace = &folder
		if len(c.Mounts) > 0 {
			c.Mounts[0].Source, c.Mounts[0].Destination = folder, guestPath(folder)
		}
	case sb.Mode == api.Direct && sb.Workspace != nil:
		c.Warnings = &[]string{fmt.Sprintf("Sandboxes %s and %s work on the same folder: %s.", sb.Name, name, *sb.Workspace)}
	}
	op := s.checkpointOpLocked(api.OperationKindSandboxFork, name, func(op *api.Operation) {
		created := s.addSandbox(c)
		created.State = api.SandboxStateStopped
		if req.Start != nil && *req.Start {
			created.State = api.SandboxStateRunning
		}
		out := *created
		op.Sandbox = &out
	})
	writeJSON(w, http.StatusAccepted, op)
}
