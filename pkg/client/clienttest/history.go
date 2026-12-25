package clienttest

import (
	"archive/tar"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The conversations of the agents that the daemon keeps.
//
// The fake keeps them in memory, in the order of AddHistory: add the last
// one first. An ID must be complete, or its start must be unique.

// fakeConversation is one conversation of the fake.
type fakeConversation struct {
	api.HistoryEntry
	text string
	// restored are the IDs of the sandboxes that got it.
	restored []string
}

// AddHistory adds a conversation to the fake. Its Markdown and the content
// of its one file is text. Do not call it under Lock.
func (s *Server) AddHistory(e api.HistoryEntry, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.UpdatedAt.IsZero() {
		e.UpdatedAt = time.Now().UTC()
	}
	if e.SavedAt.IsZero() {
		e.SavedAt = e.UpdatedAt
	}
	s.history = append(s.history, fakeConversation{HistoryEntry: e, text: text})
}

// HistoryIDs returns the IDs of the conversations of the fake.
func (s *Server) HistoryIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := []string{}
	for _, c := range s.history {
		ids = append(ids, c.Id)
	}
	return ids
}

// Restored returns the IDs of the sandboxes that got the conversation id.
func (s *Server) Restored(id string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.history {
		if c.Id == id {
			return slices.Clone(c.restored)
		}
	}
	return nil
}

// hasConversation tells if the agent of the sandbox id has an earlier
// conversation: from the field Conversation, or from a restore. The caller
// holds s.mu.
func (s *Server) hasConversation(id string) bool {
	return s.Conversation || slices.ContainsFunc(s.history, func(c fakeConversation) bool { return slices.Contains(c.restored, id) })
}

// findHistory returns the index of the conversation id, or writes an error.
// The caller holds s.mu.
func (s *Server) findHistory(w http.ResponseWriter, id string) (int, bool) {
	found := []int{}
	for i, c := range s.history {
		if c.Id == id {
			return i, true
		}
		if len(id) >= 4 && strings.HasPrefix(c.Id, id) {
			found = append(found, i)
		}
	}
	switch len(found) {
	case 0:
		notFound(w, "conversation", id)
		return 0, false
	case 1:
		return found[0], true
	}
	writeError(w, http.StatusBadRequest, "invalid_argument", "more than one conversation has an ID that starts with "+id, "")
	return 0, false
}

// ListHistory implements api.ServerInterface.
func (s *Server) ListHistory(w http.ResponseWriter, _ *http.Request, params api.ListHistoryParams) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := api.HistoryList{Items: []api.HistoryEntry{}}
	for _, c := range s.history {
		if ws := deref(params.Workspace); ws != "" && ws != deref(c.Workspace) {
			continue
		}
		if a := deref(params.Agent); a != "" && a != c.Agent {
			continue
		}
		if sb := deref(params.Sandbox); sb != "" && sb != c.Sandbox && sb != c.SandboxId {
			continue
		}
		out.Items = append(out.Items, c.HistoryEntry)
	}
	writeJSON(w, http.StatusOK, out)
}

// RemoveHistory implements api.ServerInterface.
func (s *Server) RemoveHistory(w http.ResponseWriter, _ *http.Request, id api.HistoryID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i, ok := s.findHistory(w, id)
	if !ok {
		return
	}
	s.history = slices.Delete(s.history, i, i+1)
	w.WriteHeader(http.StatusNoContent)
}

// GetHistoryTranscript implements api.ServerInterface.
func (s *Server) GetHistoryTranscript(w http.ResponseWriter, _ *http.Request, id api.HistoryID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i, ok := s.findHistory(w, id)
	if !ok {
		return
	}
	if !s.history[i].Transcript {
		writeError(w, http.StatusNotImplemented, "not_implemented", "this version of Sandpit cannot show a conversation of this agent as text", "")
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	_, _ = io.WriteString(w, s.history[i].text)
}

// GetHistoryFiles implements api.ServerInterface.
func (s *Server) GetHistoryFiles(w http.ResponseWriter, _ *http.Request, id api.HistoryID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i, ok := s.findHistory(w, id)
	if !ok {
		return
	}
	c := s.history[i]
	w.Header().Set("Content-Type", "application/x-tar")
	tw := tar.NewWriter(w)
	_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: ".claude/projects/-src-app/" + c.Session + ".jsonl", Mode: 0o600, Size: int64(len(c.text))})
	_, _ = io.WriteString(tw, c.text)
	_ = tw.Close()
}

// RestoreHistory implements api.ServerInterface.
func (s *Server) RestoreHistory(w http.ResponseWriter, r *http.Request, id api.HistoryID) {
	var body api.HistoryRestore
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Sandbox == "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", "sandbox is required", "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	i, ok := s.findHistory(w, id)
	if !ok {
		return
	}
	sb := s.find(body.Sandbox)
	switch {
	case sb == nil:
		notFound(w, "sandbox", body.Sandbox)
	case sb.State != api.SandboxStateRunning:
		writeError(w, http.StatusConflict, "conflict", "sandbox "+sb.Name+" is not running", "sandpit start "+sb.Name)
	case sb.Agent != s.history[i].Agent:
		writeError(w, http.StatusConflict, "conflict", "the conversation is from another agent", "")
	case s.history[i].SandboxId == sb.Id, slices.Contains(s.history[i].restored, sb.Id):
		writeError(w, http.StatusConflict, "conflict", "sandbox "+sb.Name+" has this conversation already", "")
	default:
		s.history[i].restored = append(s.history[i].restored, sb.Id)
		w.WriteHeader(http.StatusNoContent)
	}
}
