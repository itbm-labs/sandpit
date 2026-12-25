package server

import (
	"context"
	"io"
	"net/http"

	"github.com/itbm-labs/sandpit/internal/history"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The conversations of the agents that the manager keeps on the host (see
// internal/sandbox/history.go).
//
// All operations need the scope run, also the list: a title can have the
// text of the user, and a conversation can have each file that the agent
// read.

// markdownContentType is the type of a transcript. The text is untrusted, so
// a browser must not take it for HTML.
const markdownContentType = "text/markdown; charset=utf-8"

// historyManager is the part of the sandbox manager that the history
// endpoints use. *sandbox.Manager implements it. A manager without it gives
// 501.
type historyManager interface {
	History(f history.Filter) []history.Entry
	RemoveHistory(id string) error
	HistoryTranscript(id string) (func(io.Writer) error, error)
	HistoryFiles(id string) (func(io.Writer) error, error)
	RestoreHistory(ctx context.Context, id, sandbox string) error
}

var _ historyManager = (*sandbox.Manager)(nil)

// historyManager returns the manager of the history endpoints, or writes an
// error.
func (s *server) historyManager(w http.ResponseWriter, r *http.Request) (historyManager, bool) {
	m, ok := s.manager(w, r)
	if !ok {
		return nil, false
	}
	hm, ok := m.(historyManager)
	if !ok {
		s.writeError(w, r, newError(http.StatusNotImplemented, sandbox.CodeNotImplemented,
			"this daemon keeps no conversations"))
		return nil, false
	}
	return hm, true
}

// ListHistory implements api.ServerInterface.
func (s *server) ListHistory(w http.ResponseWriter, r *http.Request, params api.ListHistoryParams) {
	m, ok := s.historyManager(w, r)
	if !ok {
		return
	}
	list := m.History(history.Filter{Workspace: deref(params.Workspace), Agent: deref(params.Agent), Sandbox: deref(params.Sandbox)})
	out := api.HistoryList{Items: make([]api.HistoryEntry, 0, len(list))}
	for _, e := range list {
		out.Items = append(out.Items, apiHistoryEntry(e))
	}
	writeJSON(w, http.StatusOK, out)
}

// RemoveHistory implements api.ServerInterface.
func (s *server) RemoveHistory(w http.ResponseWriter, r *http.Request, id api.HistoryID) {
	m, ok := s.historyManager(w, r)
	if !ok {
		return
	}
	if err := m.RemoveHistory(id); err != nil {
		s.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// GetHistoryTranscript implements api.ServerInterface.
func (s *server) GetHistoryTranscript(w http.ResponseWriter, r *http.Request, id api.HistoryID) {
	m, ok := s.historyManager(w, r)
	if !ok {
		return
	}
	write, err := m.HistoryTranscript(id)
	s.writeHistory(w, r, id, markdownContentType, write, err)
}

// GetHistoryFiles implements api.ServerInterface.
func (s *server) GetHistoryFiles(w http.ResponseWriter, r *http.Request, id api.HistoryID) {
	m, ok := s.historyManager(w, r)
	if !ok {
		return
	}
	write, err := m.HistoryFiles(id)
	s.writeHistory(w, r, id, "application/x-tar", write, err)
}

// writeHistory sends what write writes, or the error err.
func (s *server) writeHistory(w http.ResponseWriter, r *http.Request, id, contentType string, write func(io.Writer) error, err error) {
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	dw := &deadlineWriter{w: w, rc: http.NewResponseController(w)}
	if err := write(dw); err != nil {
		if dw.err == nil && r.Context().Err() == nil {
			s.log.Warn("the answer with a conversation stopped", "id", id, "error", toAPIError(err).Message)
		}
		// The status is sent. Break the connection, so that the client does
		// not take a cut answer for a complete one.
		panic(http.ErrAbortHandler)
	}
}

// RestoreHistory implements api.ServerInterface.
func (s *server) RestoreHistory(w http.ResponseWriter, r *http.Request, id api.HistoryID) {
	m, ok := s.historyManager(w, r)
	if !ok {
		return
	}
	var body api.HistoryRestore
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	if body.Sandbox == "" {
		s.writeError(w, r, invalid("sandbox is required").withHint("Give the name of a running sandbox."))
		return
	}
	if err := m.RestoreHistory(r.Context(), id, body.Sandbox); err != nil {
		s.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func apiHistoryEntry(e history.Entry) api.HistoryEntry {
	prompt := e.CanContinuePrompt()
	out := api.HistoryEntry{
		Id:                e.ID,
		Agent:             e.Agent,
		Session:           e.Session,
		Workspace:         ptrIf(e.Workspace),
		SandboxId:         e.SandboxID,
		Sandbox:           e.Sandbox,
		Title:             ptrIf(e.Info.Title),
		UpdatedAt:         e.Updated,
		SavedAt:           e.Saved,
		SizeBytes:         e.Size(),
		CanContinue:       e.CanContinue(),
		CanContinuePrompt: &prompt,
		Transcript:        e.HasTranscript(),
	}
	if e.HasTranscript() {
		n := e.Info.Messages
		out.Messages = &n
	}
	if !e.Info.Started.IsZero() {
		t := e.Info.Started
		out.StartedAt = &t
	}
	return out
}
