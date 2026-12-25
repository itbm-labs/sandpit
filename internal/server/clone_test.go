package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestAPICloneInfo(t *testing.T) {
	id := strings.Repeat("a", 40)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	base := sandbox.CloneState{Source: "/src", Remote: "sandpit-x", Path: "/src"}
	ready, checked := base, base
	ready.Ready = true
	checked.Ready, checked.CheckedAt, checked.UnmergedCommits, checked.UncommittedFiles = true, at, 2, 1
	checked.Branch, checked.Head, checked.Branches = "main", id, []sandbox.CloneBranch{{Name: "main", Commit: id}}
	checked.Note = "note"
	common := `{"path":"/src","ready":true,"remote":"sandpit-x","source":"/src"`
	for _, tc := range []struct {
		name  string
		state sandbox.CloneState
		want  string
	}{
		{"not made", base, `{"path":"/src","ready":false,"remote":"sandpit-x","source":"/src"}`},
		// No number: a client must not read "no commits".
		{"no check", ready, common + `,"unchecked":true}`},
		{"checked", checked, common + `,"branch":"main","branches":[{"commit":"` + id + `","name":"main"}],"checked_at":"2026-01-02T03:04:05Z","head":"` + id +
			`","note":"note","stashes":0,"unchecked":false,"uncommitted_files":1,"unfetched_commits":0,"unmerged_commits":2}`},
	} {
		b, err := json.Marshal(apiCloneInfo(&tc.state))
		if err != nil {
			t.Fatal(err)
		}
		var got, want any
		if json.Unmarshal(b, &got) != nil || json.Unmarshal([]byte(tc.want), &want) != nil {
			t.Fatal("bad JSON")
		}
		g, _ := json.Marshal(got)
		w, _ := json.Marshal(want)
		if string(g) != string(w) {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, g, w)
		}
	}
}

func TestCheckSandboxClone(t *testing.T) {
	h := newHarness(t)
	m := h.withFakeManager()
	m.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "cl", Mode: sandbox.ModeClone, State: sandbox.StateRunning,
		Clone: &sandbox.CloneState{Ready: true, CheckedAt: time.Now(), UnfetchedCommits: 3}})
	var sb api.Sandbox
	h.expect(http.StatusOK, http.MethodPost, "/v1/sandboxes/cl/clone/check", nil, &sb)
	if sb.Clone == nil || deref(sb.Clone.UnfetchedCommits) != 3 {
		t.Errorf("sandbox %+v", sb.Clone)
	}
	h.expectError(http.StatusNotFound, "not_found", http.MethodPost, "/v1/sandboxes/none/clone/check", nil)
}
