package server

import (
	"context"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/tasks"
	"github.com/itbm-labs/sandpit/internal/workspace"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The endpoints of tasks (package tasks) and of the branch from the work of a
// sandbox (sandbox.Manager.MakeBranch).
//
// Each change needs the run scope. The settings of the sandboxes of a task
// get the same checks as a create request. A branch goes to the repository of
// the workspace, which can be a parent folder of the workspace, so that
// repository must be in the roots of the token too.
//
// The logs, the patches and the texts of the commits come from a sandbox, so
// they are untrusted data. The server sends them as data, and never logs
// them.

// TaskService runs tasks (tasks.Service).
type TaskService interface {
	Create(ctx context.Context, sp tasks.Spec) (*tasks.Task, error)
	List() []*tasks.Task
	Get(key string) (*tasks.Task, error)
	Stop(ctx context.Context, key string, n int) (*tasks.Task, error)
	Remove(ctx context.Context, key string, force bool) error
	Pick(ctx context.Context, key string, n int, branch string) (*sandbox.BranchResult, error)
	Diff(ctx context.Context, w io.Writer, key string, n, against int) error
	Log(key string, n int, check bool) (*os.File, error)
	Usage() int64
}

var _ TaskService = (*tasks.Service)(nil)

// branchManager is the manager method of a branch.
type branchManager interface {
	MakeBranch(ctx context.Context, req sandbox.BranchRequest) (*sandbox.Operation, error)
}

var _ branchManager = (*sandbox.Manager)(nil)

// taskService returns the task service, or writes an error and returns false.
func (s *server) taskService(w http.ResponseWriter, r *http.Request) (TaskService, bool) {
	if s.opts.Tasks == nil {
		s.writeError(w, r, newError(http.StatusServiceUnavailable, sandbox.CodeUnavailable, "this daemon has no tasks").
			withHint("Look at the log of the daemon."))
		return nil, false
	}
	return s.opts.Tasks, true
}

// repoAllowed tells if the principal of r can change the repository of a
// workspace. A workspace that is not in a repository gives true: the manager
// refuses it.
func repoAllowed(r *http.Request, ws string) bool {
	if isAdmin(r) || ws == "" {
		return true
	}
	info, err := workspace.Inspect(ws)
	if err != nil || info.WorkTree == "" {
		return true
	}
	p, _ := principalOf(r)
	return realInRoots(p.roots, info.WorkTree) && (info.CommonDir == "" || realInRoots(p.roots, info.CommonDir))
}

// CreateSandboxBranch implements api.ServerInterface.
func (s *server) CreateSandboxBranch(w http.ResponseWriter, r *http.Request, id api.SandboxID, _ api.CreateSandboxBranchParams) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	bm, ok := m.(branchManager)
	if !ok {
		s.writeError(w, r, newError(http.StatusNotImplemented, sandbox.CodeNotImplemented, "this daemon cannot make a branch"))
		return
	}
	var body api.SandboxBranchCreate
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	if _, ws := s.reviewTarget(id); !repoAllowed(r, ws) {
		s.writeError(w, r, errOutsideRoots(r, "the repository of the workspace"))
		return
	}
	op, err := bm.MakeBranch(background(r), sandbox.BranchRequest{
		Sandbox: id, Branch: deref(body.Branch),
		WorkRequest: sandbox.WorkRequest{Committed: deref(body.Committed), Message: deref(body.Message)},
	})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeOperation(w, op)
}

// ListTasks implements api.ServerInterface.
func (s *server) ListTasks(w http.ResponseWriter, r *http.Request) {
	ts, ok := s.taskService(w, r)
	if !ok {
		return
	}
	out := api.TaskList{Items: []api.Task{}}
	for _, t := range ts.List() {
		out.Items = append(out.Items, apiTask(t))
	}
	writeJSON(w, http.StatusOK, out)
}

// CreateTask implements api.ServerInterface.
func (s *server) CreateTask(w http.ResponseWriter, r *http.Request, _ api.CreateTaskParams) {
	ts, ok := s.taskService(w, r)
	if !ok {
		return
	}
	var body api.TaskCreate
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	list := deref(body.Agents)
	if len(list) == 0 {
		list = []string{body.Sandbox.Agent}
	}
	body.Sandbox.Agent = list[0]
	req, err := createRequest(body.Sandbox)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if e := s.authorizeCreate(r, &body.Sandbox); e != nil {
		s.writeError(w, r, e)
		return
	}
	// The clones of a task are of the whole repository.
	if !repoAllowed(r, req.Workspace) {
		s.writeError(w, r, errOutsideRoots(r, "the repository of the workspace"))
		return
	}
	s.createMCPOptions(&body.Sandbox, &req)
	spec, err := tasks.SpecOf(req)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	t, err := ts.Create(r.Context(), tasks.Spec{
		Name: deref(body.Name), Prompt: body.Prompt, Agents: list, Count: deref(body.Count),
		Check: deref(body.Check), Parallel: deref(body.Parallel),
		Timeout:     time.Duration(min(deref(body.TimeoutS), int(tasks.MaxTimeout/time.Second)+1)) * time.Second,
		KeepRunning: deref(body.KeepRunning), Sandbox: spec,
	})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, apiTask(t))
}

// GetTask implements api.ServerInterface.
func (s *server) GetTask(w http.ResponseWriter, r *http.Request, task api.TaskID) {
	ts, ok := s.taskService(w, r)
	if !ok {
		return
	}
	t, err := ts.Get(task)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, apiTask(t))
}

// DeleteTask implements api.ServerInterface.
func (s *server) DeleteTask(w http.ResponseWriter, r *http.Request, task api.TaskID, params api.DeleteTaskParams) {
	ts, ok := s.taskService(w, r)
	if !ok {
		return
	}
	// A client that goes away must not leave a half of the sandboxes.
	if err := ts.Remove(background(r), task, deref(params.Force)); err != nil {
		s.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// StopTask implements api.ServerInterface.
func (s *server) StopTask(w http.ResponseWriter, r *http.Request, task api.TaskID, params api.StopTaskParams) {
	ts, ok := s.taskService(w, r)
	if !ok {
		return
	}
	t, err := ts.Stop(r.Context(), task, deref(params.Attempt))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, apiTask(t))
}

// GetTaskLog implements api.ServerInterface.
func (s *server) GetTaskLog(w http.ResponseWriter, r *http.Request, task api.TaskID, attempt api.TaskAttemptNumber, params api.GetTaskLogParams) {
	ts, ok := s.taskService(w, r)
	if !ok {
		return
	}
	offset := deref(params.Offset)
	if offset < 0 {
		s.writeError(w, r, invalid("offset must not be negative"))
		return
	}
	f, err := ts.Log(task, attempt, deref(params.Check))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	defer f.Close()
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			s.writeError(w, r, err)
			return
		}
	}
	s.writeText(w, r, "text/plain; charset=utf-8", func(w io.Writer) error { _, err := io.Copy(w, f); return err })
}

// GetTaskDiff implements api.ServerInterface.
func (s *server) GetTaskDiff(w http.ResponseWriter, r *http.Request, task api.TaskID, attempt api.TaskAttemptNumber, params api.GetTaskDiffParams) {
	ts, ok := s.taskService(w, r)
	if !ok {
		return
	}
	if to := deref(params.To); params.To != nil && to < 1 {
		s.writeError(w, r, invalid("to must be 1 or more"))
		return
	}
	s.writeText(w, r, patchContentType, func(w io.Writer) error { return ts.Diff(r.Context(), w, task, attempt, deref(params.To)) })
}

// writeText writes an answer with untrusted text. An error before the first
// byte gives an error answer, and a later one ends the connection.
func (s *server) writeText(w http.ResponseWriter, r *http.Request, contentType string, f func(io.Writer) error) {
	tw := &textWriter{w: w, dw: &deadlineWriter{w: w, rc: http.NewResponseController(w)}, contentType: contentType}
	err := f(tw)
	switch {
	case err == nil:
		tw.start()
	case !tw.started:
		s.writeError(w, r, err)
	default:
		if tw.dw.err == nil && r.Context().Err() == nil {
			s.log.Warn("the answer of a task stopped", "error", toAPIError(err).Message)
		}
		panic(http.ErrAbortHandler)
	}
}

type textWriter struct {
	w           http.ResponseWriter
	dw          *deadlineWriter
	contentType string
	started     bool
}

func (t *textWriter) start() {
	if t.started {
		return
	}
	t.started = true
	h := t.w.Header()
	h.Set("Content-Type", t.contentType)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	t.w.WriteHeader(http.StatusOK)
}

func (t *textWriter) Write(p []byte) (int, error) {
	t.start()
	return t.dw.Write(p)
}

// PickTaskAttempt implements api.ServerInterface.
func (s *server) PickTaskAttempt(w http.ResponseWriter, r *http.Request, task api.TaskID, attempt api.TaskAttemptNumber, _ api.PickTaskAttemptParams) {
	ts, ok := s.taskService(w, r)
	if !ok {
		return
	}
	var body api.TaskPick
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	t, err := ts.Get(task)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if !repoAllowed(r, t.Repository) {
		s.writeError(w, r, errOutsideRoots(r, "the repository of the task"))
		return
	}
	res, err := ts.Pick(r.Context(), t.ID, attempt, deref(body.Branch))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, apiBranch(res))
}

func apiTask(t *tasks.Task) api.Task {
	out := api.Task{
		Id: t.ID, Name: t.Name, Prompt: t.Prompt, Repository: t.Repository, Base: t.Base, Folder: ptrIf(t.Folder),
		Mode: api.WorkspaceMode(t.Sandbox.Mode), Active: t.Active(), CreatedAt: t.CreatedAt,
		Check: ptrIf(t.Check), Parallel: ptrIf(t.Parallel), TimeoutS: ptrIf(int(t.Timeout / time.Second)),
		KeepRunning: ptrIf(t.KeepRunning),
		Attempts:    make([]api.TaskAttempt, 0, len(t.Attempts)),
	}
	if r := t.Sandbox.Resources; r != (backend.Resources{}) {
		out.Resources = &api.Resources{Cpus: ptrIf(r.CPUs), MemoryBytes: ptrIf(r.MemoryBytes), DiskBytes: ptrIf(r.DiskBytes)}
	}
	for _, a := range t.Attempts {
		v := api.TaskAttempt{
			Number: a.Number, Agent: a.Agent, Sandbox: a.Sandbox, SandboxId: ptrIf(a.SandboxID), State: api.TaskState(a.State),
			ExitCode: a.ExitCode, Error: ptrIf(a.Error), Hint: ptrIf(a.Hint), Branch: ptrIf(a.Branch),
			StartedAt: timePtr(a.StartedAt), EndedAt: timePtr(a.EndedAt), FinishedAt: timePtr(a.FinishedAt),
		}
		if r := a.Result; r != nil {
			v.Result = &api.TaskResult{Work: apiWork(&r.Work), Files: r.Files, LinesAdded: r.LinesAdded, LinesDeleted: r.LinesDeleted}
		}
		if c := a.Check; c != nil {
			v.Check = &api.TaskCheck{Passed: c.Passed(), ExitCode: c.ExitCode, DurationMs: c.Duration.Milliseconds(), Error: ptrIf(c.Error)}
		}
		out.Attempts = append(out.Attempts, v)
	}
	return out
}

func apiWork(w *sandbox.Work) api.SandboxWork {
	out := api.SandboxWork{
		Repository: w.Repository, Base: w.Base, Commit: w.Commit, CommitCount: w.CommitCount, Uncommitted: w.Uncommitted,
		Commits: make([]api.WorkCommit, 0, len(w.Commits)), Warnings: append([]string{}, w.Warnings...),
	}
	for _, c := range w.Commits {
		out.Commits = append(out.Commits, api.WorkCommit{Id: c.ID, Author: c.Author, Time: c.Time, Subject: c.Subject})
	}
	return out
}

// apiBranch converts the result of a branch. It can be nil.
func apiBranch(b *sandbox.BranchResult) *api.SandboxBranch {
	if b == nil {
		return nil
	}
	return &api.SandboxBranch{Branch: b.Branch, Created: b.Created, Moved: b.Moved, Work: apiWork(&b.Work)}
}
