package clienttest

import (
	"archive/tar"
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestHistory(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	list, err := c.ListHistory(ctx, nil)
	if err != nil || len(list) != 0 {
		t.Fatalf("ListHistory of a new fake = %v, %v", list, err)
	}
	srv.AddHistory(api.HistoryEntry{Id: "aaaa11111111", Agent: "claude", Session: "s1", Workspace: ptr("/src/app"), Sandbox: "one", SandboxId: "sb-1", Transcript: true, CanContinue: true}, "# one\n")
	srv.AddHistory(api.HistoryEntry{Id: "bbbb11111111", Agent: "gemini", Session: "s2", Sandbox: "two", SandboxId: "sb-2"}, "two")

	list, err = c.ListHistory(ctx, &api.ListHistoryParams{Workspace: ptr("/src/app"), Agent: ptr("claude"), Sandbox: ptr("one")})
	if err != nil || len(list) != 1 || list[0].Id != "aaaa11111111" {
		t.Errorf("ListHistory with filters = %+v, %v", list, err)
	}

	r, err := c.HistoryTranscript(ctx, "aaaa")
	if err != nil {
		t.Fatal(err)
	}
	text, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil || string(text) != "# one\n" {
		t.Errorf("HistoryTranscript = %q, %v", text, err)
	}
	_, err = c.HistoryTranscript(ctx, "bbbb")
	wantKitLibErr(t, err, http.StatusNotImplemented, "not_implemented", "")

	r, err = c.HistoryFiles(ctx, "bbbb")
	if err != nil {
		t.Fatal(err)
	}
	if h, err := tar.NewReader(r).Next(); err != nil || h.Size != 3 {
		t.Errorf("HistoryFiles: %+v, %v", h, err)
	}
	_ = r.Close()

	srv.AddSandbox(api.Sandbox{Id: "sb-9", Name: "new", Agent: "claude", State: api.SandboxStateRunning})
	if err := c.RestoreHistory(ctx, "aaaa11111111", "new"); err != nil {
		t.Fatal(err)
	}
	if got := srv.Restored("aaaa11111111"); len(got) != 1 || got[0] != "sb-9" {
		t.Errorf("Restored = %v", got)
	}
	wantKitLibErr(t, c.RestoreHistory(ctx, "aaaa11111111", "new"), http.StatusConflict, "conflict", "")
	wantKitLibErr(t, c.RestoreHistory(ctx, "aaaa11111111", "nothing"), http.StatusNotFound, "not_found", "")

	if err := c.RemoveHistory(ctx, "aaaa11111111"); err != nil {
		t.Fatal(err)
	}
	wantKitLibErr(t, c.RemoveHistory(ctx, "aaaa11111111"), http.StatusNotFound, "not_found", "")
	if got := srv.HistoryIDs(); len(got) != 1 || got[0] != "bbbb11111111" {
		t.Errorf("HistoryIDs = %v", got)
	}
}
