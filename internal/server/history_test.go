package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/history"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// fakeHistoryManager adds the history methods to the fake manager.
type fakeHistoryManager struct {
	*fakeManager
	entry    history.Entry
	filter   history.Filter
	removed  []string
	restored []string
	writeErr error
}

func (m *fakeHistoryManager) History(f history.Filter) []history.Entry {
	m.filter = f
	return []history.Entry{m.entry}
}

func (m *fakeHistoryManager) find(id string) error {
	if id != m.entry.ID {
		return &sandbox.Error{Code: sandbox.CodeNotFound, Message: "no conversation"}
	}
	return nil
}

func (m *fakeHistoryManager) RemoveHistory(id string) error {
	m.removed = append(m.removed, id)
	return m.find(id)
}

func (m *fakeHistoryManager) write(id, text string) (func(io.Writer) error, error) {
	if err := m.find(id); err != nil {
		return nil, err
	}
	return func(w io.Writer) error {
		if _, err := io.WriteString(w, text); err != nil {
			return err
		}
		return m.writeErr
	}, nil
}

func (m *fakeHistoryManager) HistoryTranscript(id string) (func(io.Writer) error, error) {
	return m.write(id, "# <b>title</b>\n")
}

func (m *fakeHistoryManager) HistoryFiles(id string) (func(io.Writer) error, error) {
	return m.write(id, "tar")
}

func (m *fakeHistoryManager) RestoreHistory(_ context.Context, id, sb string) error {
	m.restored = append(m.restored, id+" "+sb)
	return m.find(id)
}

func TestHistory(t *testing.T) {
	h := newHarness(t)
	h.withFakeManager()
	h.expectError(http.StatusNotImplemented, "not_implemented", "GET", "/v1/history", nil)

	at := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	m := &fakeHistoryManager{fakeManager: newFakeManager(), entry: history.Entry{
		ID: "0123456789ab", Agent: "claude", Session: "s", Workspace: "/src/app", Workdir: "/src/app", SandboxID: "sb-1", Sandbox: "box",
		Info: history.Info{Title: "fix it", Messages: 3, Started: at}, Updated: at, Saved: at,
		Files: []history.File{{Size: 5}, {Size: 6}},
	}}
	h.srv.mgr = m

	var list api.HistoryList
	h.expect(http.StatusOK, "GET", "/v1/history?workspace=/src/app&agent=claude&sandbox=box", nil, &list)
	if m.filter != (history.Filter{Workspace: "/src/app", Agent: "claude", Sandbox: "box"}) {
		t.Errorf("filter = %+v", m.filter)
	}
	if len(list.Items) != 1 {
		t.Fatalf("list = %+v", list)
	}
	if e := list.Items[0]; e.Id != "0123456789ab" || *e.Title != "fix it" || *e.Messages != 3 || e.SizeBytes != 11 || !e.CanContinue || !*e.CanContinuePrompt || !e.Transcript || !e.StartedAt.Equal(at) {
		t.Errorf("entry = %+v", e)
	}

	resp, body := h.do("GET", "/v1/history/0123456789ab/transcript", nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != markdownContentType ||
		resp.Header.Get("X-Content-Type-Options") != "nosniff" || !strings.HasPrefix(string(body), "# ") {
		t.Errorf("transcript: %d %v %q", resp.StatusCode, resp.Header, body)
	}
	h.expectError(http.StatusNotFound, "not_found", "GET", "/v1/history/ffffffffffff/files", nil)

	// An error in the middle breaks the connection, so that the client does
	// not take the answer for a complete one.
	m.writeErr = errors.New("disk")
	cut, err := h.ts.Client().Get(h.ts.URL + "/v1/history/0123456789ab/files")
	if err == nil {
		_, err = io.ReadAll(cut.Body)
		_ = cut.Body.Close()
	}
	if err == nil {
		t.Error("a cut answer has no error")
	}

	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/history/0123456789ab/restore", map[string]any{"sandbox": ""})
	h.expect(http.StatusNoContent, "POST", "/v1/history/0123456789ab/restore", map[string]any{"sandbox": "box"}, nil)
	h.expect(http.StatusNoContent, "DELETE", "/v1/history/0123456789ab", nil, nil)
	if len(m.restored) != 1 || m.restored[0] != "0123456789ab box" || len(m.removed) != 1 {
		t.Errorf("restored %v, removed %v", m.restored, m.removed)
	}
}

func TestSandboxHistoryGap(t *testing.T) {
	const gap = "The history can miss the last conversations of the agent."
	if got := apiSandbox(&sandbox.Sandbox{Name: "a", HistoryGap: gap}).HistoryGap; got == nil || *got != gap {
		t.Errorf("history_gap = %v", got)
	}
	if got := apiSandbox(&sandbox.Sandbox{Name: "a"}).HistoryGap; got != nil {
		t.Errorf("history_gap with no gap = %q", *got)
	}
}
