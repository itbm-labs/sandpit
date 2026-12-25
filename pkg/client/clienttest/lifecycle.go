package clienttest

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The settings of a sandbox that change after its create, and its restart.
// As in the daemon, a sandbox that runs gets most settings at its next start:
// they wait in Pending. The fake checks only the names and the paths that it
// needs, and it does not keep the environment.

// createLifecycle sets the lifecycle settings of a new sandbox.
func (s *Server) createLifecycle(req *api.SandboxCreate, sb *api.Sandbox) {
	sb.RestartPolicy, sb.AutoRemove = ptr(api.RestartNo), req.AutoRemove
	if req.RestartPolicy != nil {
		sb.RestartPolicy = req.RestartPolicy
	}
	if n := req.IdleTimeoutSeconds; n != nil && *n > 0 {
		sb.IdleTimeoutSeconds = n
	}
}

// lifecycleField returns the first lifecycle setting in req, or "".
func lifecycleField(req *api.SandboxCreate) string {
	switch {
	case req.RestartPolicy != nil:
		return "restart_policy"
	case req.IdleTimeoutSeconds != nil:
		return "idle_timeout_seconds"
	case req.AutoRemove != nil:
		return "auto_remove"
	}
	return ""
}

// autoRemoveLocked removes a sandbox with auto_remove after its stop. As in
// the daemon, a sandbox that did not run stays, and so does a sandbox with
// changes of review mode that are not applied. They get a warning. The caller
// holds s.mu.
func (s *Server) autoRemoveLocked(sb *api.Sandbox) bool {
	if sb.AutoRemove == nil || !*sb.AutoRemove {
		return false
	}
	if sb.State == api.SandboxStateStopped || sb.State == api.SandboxStateError {
		sb.Warnings = &[]string{fmt.Sprintf("The daemon did not remove sandbox %s, because it did not run.", sb.Name)}
		return false
	}
	if sb.Review != nil && sb.Review.Pending > 0 {
		sb.Warnings = &[]string{fmt.Sprintf("The daemon did not remove sandbox %s, because you did not apply %d changes of review mode.", sb.Name, sb.Review.Pending)}
		return false
	}
	delete(s.Sandboxes, sb.Id)
	return true
}

// noUpdate answers as a daemon that does not have the call.
func (s *Server) noUpdate(w http.ResponseWriter, r *http.Request, status int) bool {
	if s.NoUpdate {
		writeError(w, status, "not_found", fmt.Sprintf("no API endpoint %s %s", r.Method, r.URL.Path), "")
	}
	return s.NoUpdate
}

// RestartSandbox implements api.ServerInterface.
func (s *Server) RestartSandbox(w http.ResponseWriter, r *http.Request, id string, _ api.RestartSandboxParams) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.noUpdate(w, r, http.StatusNotFound) {
		return
	}
	sb := s.find(id)
	if sb == nil {
		notFound(w, "sandbox", id)
		return
	}
	op := s.newOp(api.OperationKindSandboxRestart, sb.Id, func(op *api.Operation) {
		sb.State = api.SandboxStateRunning
		applyPending(sb)
		s.setPortStatesLocked(sb)
		c := *sb
		op.Sandbox = &c
	})
	writeJSON(w, http.StatusAccepted, op)
}

// GetSandboxLogs implements api.ServerInterface. It answers with the entries
// of Logs for the ID or the name of the sandbox. With follow, it also gives
// the entries of LogFollow.
func (s *Server) GetSandboxLogs(w http.ResponseWriter, r *http.Request, id string, params api.GetSandboxLogsParams) {
	s.mu.Lock()
	if s.noUpdate(w, r, http.StatusNotFound) {
		s.mu.Unlock()
		return
	}
	sb := s.find(id)
	if sb == nil {
		s.mu.Unlock()
		notFound(w, "sandbox", id)
		return
	}
	entries := slices.Clone(append(slices.Clone(s.Logs[sb.Id]), s.Logs[sb.Name]...))
	follow := s.LogFollow
	s.mu.Unlock()
	if params.Source != nil {
		entries = slices.DeleteFunc(entries, func(e api.SandboxLogEntry) bool { return e.Source != *params.Source })
	}
	if params.Tail != nil {
		left := map[api.SandboxLogSource]int{}
		var last []api.SandboxLogEntry
		for _, e := range slices.Backward(entries) {
			if left[e.Source]++; left[e.Source] <= *params.Tail {
				last = append(last, e)
			}
		}
		slices.Reverse(last)
		entries = last
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	enc := json.NewEncoder(w)
	for _, e := range entries {
		_ = enc.Encode(e)
	}
	if params.Follow == nil || !*params.Follow || follow == nil {
		return
	}
	_, _ = w.Write([]byte("\n"))
	_ = http.NewResponseController(w).Flush()
	for {
		select {
		case <-r.Context().Done():
			return
		case e, ok := <-follow:
			if !ok {
				return
			}
			_ = enc.Encode(e)
			_ = http.NewResponseController(w).Flush()
		}
	}
}

// applyPending gives sb the settings that wait for a start.
func applyPending(sb *api.Sandbox) {
	p := sb.Pending
	if p == nil {
		return
	}
	if r := p.Resources; r != nil {
		sb.Resources.Cpus = cmp.Or(r.Cpus, sb.Resources.Cpus)
		sb.Resources.MemoryBytes = cmp.Or(r.MemoryBytes, sb.Resources.MemoryBytes)
		sb.Resources.DiskBytes = cmp.Or(r.DiskBytes, sb.Resources.DiskBytes)
	}
	if p.Mounts != nil {
		sb.Mounts = *p.Mounts
	}
	if p.Shadows != nil {
		sb.Shadows = p.Shadows
	}
	sb.Pending = nil
}

// UpdateSandbox implements api.ServerInterface.
func (s *Server) UpdateSandbox(w http.ResponseWriter, r *http.Request, id string) {
	var req api.SandboxUpdate
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "bad body: "+err.Error(), "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.noUpdate(w, r, http.StatusMethodNotAllowed) {
		return
	}
	sb := s.find(id)
	if sb == nil {
		notFound(w, "sandbox", id)
		return
	}
	next := *sb
	applyPending(&next)
	next.Mounts = slices.Clone(next.Mounts)
	var p api.SandboxPending
	if sb.Pending != nil {
		p = *sb.Pending
	}
	if res := req.Resources; res != nil {
		// As in the daemon, only the limits that change wait.
		wait := deref(p.Resources)
		if n := deref(res.Cpus); n > 0 && n != deref(sb.Resources.Cpus) {
			wait.Cpus = &n
		}
		if n := deref(res.MemoryBytes); n > 0 && n != deref(sb.Resources.MemoryBytes) {
			wait.MemoryBytes = &n
		}
		if n := deref(res.DiskBytes); n > 0 && n != deref(sb.Resources.DiskBytes) {
			wait.DiskBytes = &n
		}
		if wait != (api.Resources{}) {
			p.Resources = &wait
		}
	}
	for _, dst := range deref(req.RemoveMounts) {
		i := slices.IndexFunc(next.Mounts, func(m api.Mount) bool { return m.Destination == dst })
		if i < 0 {
			writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("sandbox %s has no mount at %q", sb.Name, dst), "")
			return
		}
		next.Mounts = slices.Delete(next.Mounts, i, i+1)
		p.Mounts = &next.Mounts
	}
	for _, mt := range deref(req.AddMounts) {
		mt.Source = realPath(mt.Source)
		next.Mounts = append(next.Mounts, mt)
		p.Mounts = &next.Mounts
	}
	if n := len(deref(req.AddShadows)) + len(deref(req.RemoveShadows)); n > 0 {
		shadows := slices.DeleteFunc(slices.Clone(deref(next.Shadows)), func(v string) bool { return slices.Contains(deref(req.RemoveShadows), v) })
		shadows = append(shadows, deref(req.AddShadows)...)
		slices.Sort(shadows)
		next.Shadows, p.Shadows = &shadows, &shadows
	}
	if n := len(deref(req.Env)) + len(deref(req.RemoveEnv)); n > 0 {
		names := append(deref(p.Env), deref(req.RemoveEnv)...)
		names = slices.AppendSeq(names, maps.Keys(deref(req.Env)))
		slices.Sort(names)
		names = slices.Compact(names)
		p.Env = &names
	}
	if len(deref(req.Labels))+len(deref(req.RemoveLabels)) > 0 {
		labels := map[string]string{}
		maps.Copy(labels, deref(sb.Labels))
		for _, k := range deref(req.RemoveLabels) {
			delete(labels, k)
		}
		for k, v := range deref(req.Labels) {
			if msg := checkLabel(k, v); msg != "" {
				writeError(w, http.StatusBadRequest, "invalid_argument", msg, "")
				return
			}
			labels[k] = v
		}
		sb.Labels = &labels
	}
	if req.RestartPolicy != nil {
		sb.RestartPolicy = req.RestartPolicy
	}
	if req.IdleTimeoutSeconds != nil {
		sb.IdleTimeoutSeconds = req.IdleTimeoutSeconds
		if *req.IdleTimeoutSeconds == 0 {
			sb.IdleTimeoutSeconds = nil
		}
	}
	if req.AutoRemove != nil {
		sb.AutoRemove = req.AutoRemove
	}
	if p != (api.SandboxPending{}) {
		sb.Pending = &p
	}
	if sb.State != api.SandboxStateRunning {
		applyPending(sb)
	}
	writeJSON(w, http.StatusOK, s.withCPUUsage(sb))
}
