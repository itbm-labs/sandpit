package clienttest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// Tasks and branches.
//
// The fake keeps the tasks of SetTasks and of createTask. A new task has
// queued attempts, and the fake runs nothing. The logs and the patches are
// the texts of SetTaskText. A branch operation gives the answer of
// SetBranch.

// taskState is the task state of a fake. Server.mu guards it.
type taskState struct {
	list   []api.Task
	texts  map[string]string
	branch api.SandboxBranch
	newer  *api.SandboxWork
	fail   *api.Error
}

// SetTasks sets the tasks, the newest first.
func (s *Server) SetTasks(list ...api.Task) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tasks.list = slices.Clone(list)
}

// Tasks returns the tasks.
func (s *Server) Tasks() []api.Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.tasks.list)
}

// SetTaskText sets a text of an attempt. kind is log, check or diff, or
// "diff:N" for the comparison with the attempt N.
func (s *Server) SetTaskText(attempt int, kind, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tasks.texts == nil {
		s.tasks.texts = map[string]string{}
	}
	s.tasks.texts[fmt.Sprintf("%d %s", attempt, kind)] = text
}

// SetBranch sets the result of the branch operations and of the picks. When
// fail is not nil, they fail with it.
func (s *Server) SetBranch(b api.SandboxBranch, fail *api.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tasks.branch, s.tasks.fail = b, fail
}

// SetNewerWork sets the work of a branch that has newer work of its sandbox
// than each result. As the daemon does, a pick then gives this work, and does
// not make or move the branch.
func (s *Server) SetNewerWork(w api.SandboxWork) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tasks.newer = &w
}

// CreateSandboxBranch implements api.ServerInterface.
func (s *Server) CreateSandboxBranch(w http.ResponseWriter, r *http.Request, id string, _ api.CreateSandboxBranchParams) {
	var req api.SandboxBranchCreate
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "bad body: "+err.Error(), "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.find(id)
	if sb == nil {
		notFound(w, "sandbox", id)
		return
	}
	res := s.pickedLocked(req.Branch, "sandpit/"+sb.Name)
	fail := s.tasks.fail
	op := s.checkpointOpLocked(api.OperationKindSandboxBranch, sb.Id, func(op *api.Operation) {
		if fail != nil {
			op.State, op.Error = api.OperationStateFailed, fail
			return
		}
		op.Branch = &res
	})
	writeJSON(w, http.StatusAccepted, op)
}

func (s *Server) pickedLocked(name *string, def string) api.SandboxBranch {
	res := s.tasks.branch
	if name != nil && *name != "" {
		res.Branch = *name
	} else if res.Branch == "" && res.Work.Base != res.Work.Commit {
		res.Branch = def
	}
	if res.Work.Commits == nil {
		res.Work.Commits = []api.WorkCommit{}
	}
	if res.Work.Warnings == nil {
		res.Work.Warnings = []string{}
	}
	return res
}

// ListTasks implements api.ServerInterface.
func (s *Server) ListTasks(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	writeJSON(w, http.StatusOK, api.TaskList{Items: append([]api.Task{}, s.tasks.list...)})
}

func (s *Server) taskLocked(w http.ResponseWriter, key string) *api.Task {
	for i, t := range s.tasks.list {
		if t.Id == key || t.Name == key || len(key) >= 4 && strings.HasPrefix(t.Id, key) {
			return &s.tasks.list[i]
		}
	}
	notFound(w, "task", key)
	return nil
}

func (s *Server) attemptLocked(w http.ResponseWriter, key string, n int) (*api.Task, *api.TaskAttempt) {
	t := s.taskLocked(w, key)
	if t == nil {
		return nil, nil
	}
	if n < 1 || n > len(t.Attempts) {
		notFound(w, "attempt", fmt.Sprint(n))
		return nil, nil
	}
	return t, &t.Attempts[n-1]
}

// CreateTask implements api.ServerInterface.
func (s *Server) CreateTask(w http.ResponseWriter, r *http.Request, _ api.CreateTaskParams) {
	var req api.TaskCreate
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "bad body: "+err.Error(), "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.idSeq++
	t := api.Task{Id: fmt.Sprintf("%012x", s.idSeq), Name: "task", Prompt: req.Prompt, Active: true, CreatedAt: time.Now().UTC(),
		Base: strings.Repeat("a", 40), Mode: api.Clone, Check: req.Check, Parallel: req.Parallel, TimeoutS: req.TimeoutS}
	if req.Name != nil {
		t.Name = *req.Name
	}
	if req.Sandbox.Workspace != nil {
		t.Repository = *req.Sandbox.Workspace
	}
	if req.Sandbox.Mode != nil {
		t.Mode = *req.Sandbox.Mode
	}
	agents := []string{req.Sandbox.Agent}
	if req.Agents != nil {
		agents = *req.Agents
	}
	count := 1
	if req.Count != nil {
		count = *req.Count
	}
	for range count {
		for _, a := range agents {
			n := len(t.Attempts) + 1
			t.Attempts = append(t.Attempts, api.TaskAttempt{Number: n, Agent: a, Sandbox: fmt.Sprintf("%s-%d", t.Name, n), State: api.TaskStateQueued})
		}
	}
	s.tasks.list = append([]api.Task{t}, s.tasks.list...)
	writeJSON(w, http.StatusCreated, t)
}

// GetTask implements api.ServerInterface.
func (s *Server) GetTask(w http.ResponseWriter, _ *http.Request, task string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.taskLocked(w, task); t != nil {
		writeJSON(w, http.StatusOK, t)
	}
}

// DeleteTask implements api.ServerInterface.
func (s *Server) DeleteTask(w http.ResponseWriter, _ *http.Request, task string, params api.DeleteTaskParams) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.taskLocked(w, task)
	if t == nil {
		return
	}
	if t.Active && (params.Force == nil || !*params.Force) {
		writeError(w, http.StatusConflict, "conflict", "task "+t.Name+" has attempts that did not end", "Use --force.")
		return
	}
	id := t.Id
	s.tasks.list = slices.DeleteFunc(s.tasks.list, func(t api.Task) bool { return t.Id == id })
	w.WriteHeader(http.StatusNoContent)
}

// StopTask implements api.ServerInterface.
func (s *Server) StopTask(w http.ResponseWriter, _ *http.Request, task string, params api.StopTaskParams) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.taskLocked(w, task)
	if t == nil {
		return
	}
	t.Active = false
	for i := range t.Attempts {
		a := &t.Attempts[i]
		switch a.State {
		case api.TaskStateSucceeded, api.TaskStateFailed, api.TaskStateStopped:
			continue
		}
		if params.Attempt != nil && *params.Attempt != a.Number {
			t.Active = true
			continue
		}
		a.State = api.TaskStateStopped
	}
	writeJSON(w, http.StatusOK, t)
}

// GetTaskLog implements api.ServerInterface.
func (s *Server) GetTaskLog(w http.ResponseWriter, _ *http.Request, task string, attempt int, params api.GetTaskLogParams) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, a := s.attemptLocked(w, task, attempt); a == nil {
		return
	}
	kind := "log"
	if params.Check != nil && *params.Check {
		kind = "check"
	}
	text := s.tasks.texts[fmt.Sprintf("%d %s", attempt, kind)]
	if params.Offset != nil {
		text = text[min(int64(len(text)), *params.Offset):]
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, text)
}

// GetTaskDiff implements api.ServerInterface.
func (s *Server) GetTaskDiff(w http.ResponseWriter, _ *http.Request, task string, attempt int, params api.GetTaskDiffParams) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, a := s.attemptLocked(w, task, attempt); a == nil {
		return
	}
	kind := "diff"
	if params.To != nil {
		kind = fmt.Sprintf("diff:%d", *params.To)
	}
	w.Header().Set("Content-Type", "text/x-diff; charset=utf-8")
	_, _ = io.WriteString(w, s.tasks.texts[fmt.Sprintf("%d %s", attempt, kind)])
}

// PickTaskAttempt implements api.ServerInterface.
func (s *Server) PickTaskAttempt(w http.ResponseWriter, r *http.Request, task string, attempt int, _ api.PickTaskAttemptParams) {
	var req api.TaskPick
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "bad body: "+err.Error(), "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, a := s.attemptLocked(w, task, attempt)
	if a == nil {
		return
	}
	if e := s.tasks.fail; e != nil {
		writeError(w, http.StatusConflict, e.Code, e.Message, "")
		return
	}
	res := s.pickedLocked(req.Branch, "sandpit/"+a.Sandbox)
	if a.Result != nil {
		res.Work = a.Result.Work
	}
	if n := s.tasks.newer; n != nil {
		res.Work, res.Created, res.Moved = *n, false, false
	}
	if res.Branch == "" {
		res.Branch = "sandpit/" + a.Sandbox
	}
	a.Branch = &res.Branch
	writeJSON(w, http.StatusOK, res)
}
