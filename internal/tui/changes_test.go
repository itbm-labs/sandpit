package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/exp/teatest/v2"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// Keys that the function press does not send.
var (
	rightKey = tea.KeyPressMsg{Code: tea.KeyRight}
	spaceKey = tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
)

const (
	digestA = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	digestB = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// testChanges are the changes of the sandbox box of addReview.
func testChanges() []api.ReviewChange {
	return []api.ReviewChange{
		{Path: ".git/hooks/pre-commit", Kind: api.ReviewChangeKindAdded, NewDigest: ptr(digestB), Refused: ptr("a path with .git can run code on the host")},
		{Path: "README.md", Kind: api.ReviewChangeKindModified, OldDigest: ptr(digestA), NewDigest: ptr(digestB)},
		{Path: "old.txt", Kind: api.ReviewChangeKindDeleted, OldDigest: ptr(digestA), Conflict: ptr("the file changed on the host")},
		{Path: "src/a\x1b[2J\u202e.go", Kind: api.ReviewChangeKindAdded, NewDigest: ptr(digestA)},
		{Path: "src/run.sh", Kind: api.ReviewChangeKindAdded, NewDigest: ptr(digestB), Notes: &[]string{"executable"}},
	}
}

const testPatch = "diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -1,2 +1,2 @@\n # App\n-old\tline\n+new \x1b[31mline\u202e\n"

// addReview adds the sandbox box in review mode.
func (h *harness) addReview() {
	sb := sandbox("box", "claude", api.SandboxStateRunning, "/home/me/src/app")
	sb.Mode = api.Review
	h.srv.AddSandbox(sb)
	h.srv.SetReview("box", api.ReviewDiff{Changes: testChanges()}, testPatch)
}

// openChanges opens the Changes part of the first sandbox.
func (h *harness) openChanges() {
	h.t.Helper()
	h.waitReady()
	h.press("enter")
	h.waitText("[Info]")
	h.press("l", "l", "l", "l")
	h.waitText("[Changes]")
}

// waitChanges waits until the part has a new list with n changes.
func (h *harness) waitChanges(n int) {
	h.t.Helper()
	h.waitFor(fmt.Sprintf("%d changes", n), func(m *model) bool {
		p := detailOf(m).changes
		return !p.running && !p.loading && p.diff != nil && len(p.diff.Changes) == n
	})
}

// TestChanges checks the Changes part of a sandbox in review mode: the list,
// the patch of a file, the selection, and the apply of the selected files
// with the digests of the list.
func TestChanges(t *testing.T) {
	h := newHarness(t)
	h.addReview()
	h.start()
	h.openChanges()
	h.waitText("5 changes.")
	h.goldenSub("list")

	// The first change is refused.
	h.press("a")
	h.waitText("Sandpit never applies 1 change: a path with .git can run code on the host.")

	h.press("down", "enter")
	h.waitText("@@ -1,2 +1,2 @@")
	h.goldenSub("patch")
	h.press("esc")
	h.waitText("[Changes]")

	// Select two files, then apply them.
	h.tm.Send(spaceKey)
	h.press("down")
	h.tm.Send(spaceKey)
	h.waitText("5 changes, 2 selected.")
	h.press("a")
	h.waitText("Apply 2 changes?")
	h.goldenSub("apply")
	h.press("y")
	h.waitText("Applied 2 changes to /home/me/src/app.")
	h.waitChanges(3)
	got := h.srv.ReviewApplies("box")
	if len(got) != 1 {
		t.Fatalf("%d apply requests, want 1", len(got))
	}
	want := testChanges()
	if p := *got[0].Paths; !slices.Equal(p, []string{want[1].Path, want[3].Path}) {
		t.Errorf("the paths = %q", p)
	}
	if e := *got[0].Expect; len(e) != 2 || *e[0].OldDigest != digestA || *e[0].NewDigest != digestB || e[1].OldDigest != nil {
		t.Errorf("the digests = %+v", e)
	}
	if got[0].Overwrite != nil || got[0].Discard != nil {
		t.Errorf("the request = %+v", got[0])
	}
}

// TestChangesConflict checks that a conflict needs an answer that names it,
// and the discard of all changes.
func TestChangesConflict(t *testing.T) {
	h := newHarness(t)
	h.addReview()
	h.start()
	h.openChanges()
	h.waitText("5 changes.")
	h.press("down", "down", "a")
	h.waitText("Conflict with the host: old.txt: the file changed on the host.")
	h.waitText("overwrite")
	h.press("n")
	h.waitText("[Changes]")
	if n := len(h.srv.ReviewApplies("box")); n != 0 {
		t.Fatalf("%d apply requests after n", n)
	}
	h.press("a", "y")
	h.waitText("Applied 1 change to /home/me/src/app.")
	h.waitChanges(4)

	h.press("*")
	h.waitText("4 changes, 4 selected.")
	h.press("d")
	h.waitText("Discard 4 changes?")
	h.press("y")
	h.waitText("Discarded 4 changes.")
	h.waitText("No changes. The sandbox has the same files as the host.")
	got := h.srv.ReviewApplies("box")
	if len(got) != 2 || got[0].Overwrite == nil || !*got[0].Overwrite || got[1].Discard == nil || !*got[1].Discard {
		t.Errorf("the requests = %+v", got)
	}
}

// TestChangesStale checks a change that is not the same any more: the daemon
// writes nothing, and the dashboard tells it.
func TestChangesStale(t *testing.T) {
	h := newHarness(t)
	h.addReview()
	h.start()
	h.openChanges()
	h.waitText("5 changes.")
	h.press("down")
	list := testChanges()
	list[1].NewDigest = ptr(digestA)
	h.srv.SetReview("box", api.ReviewDiff{Changes: list}, testPatch)
	h.press("a", "y")
	h.waitText("Cannot apply the changes: the sandbox or the host changed after you read the list")
	// The patch of the new list works.
	h.waitFor("the new list", func(m *model) bool {
		p := detailOf(m).changes
		return !p.running && !p.loading && *p.diff.Changes[1].NewDigest == digestA
	})
	h.press("enter")
	h.waitText("@@ -1,2 +1,2 @@")
}

// TestChangesSmall checks the list in a terminal of 80x24 with many
// changes, and the filter.
func TestChangesSmall(t *testing.T) {
	h := newHarness(t)
	h.addReview()
	var list []api.ReviewChange
	for i := range 40 {
		list = append(list, api.ReviewChange{Path: fmt.Sprintf("src/a/very/long/folder/with/a/name/that/does/not/fit/on/the/line/file-%02d.go", i), Kind: api.ReviewChangeKindModified})
	}
	h.srv.SetReview("box", api.ReviewDiff{Changes: list}, "")
	c, err := client.New(h.srv.Host())
	if err != nil {
		t.Fatal(err)
	}
	h.startModel(NewModel(Options{Client: c, Getenv: func(k string) string { return h.env[k] }, Now: h.clock.now}), teatest.WithInitialTermSize(80, 24))
	h.openChanges()
	h.waitText("40 changes.")
	h.press("G")
	h.waitText("file-39.go")
	h.golden()
	h.press("/", "0", "7", "enter")
	h.waitFor("the filter", func(m *model) bool { return len(detailOf(m).changes.visible()) == 1 })
}

// TestChangesModes checks what the part tells for the other modes, and for a
// daemon that knows no review mode.
func TestChangesModes(t *testing.T) {
	for _, tt := range []struct {
		name string
		mode api.WorkspaceMode
		want []string
	}{
		{"direct", api.Direct, []string{"writes to the folder of the host directly", "git -C '/home/me/my app' diff"}},
		{"clone", api.Clone, []string{"works in a clone", "git -C '/home/me/my app' fetch sandpit-box"}},
		{"mountless", api.Mountless, []string{"sandpit cp box:PATH ."}},
		{"old daemon", "", []string{"writes to the folder of the host directly"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			sb := sandbox("box", "claude", api.SandboxStateRunning, "/home/me/my app")
			sb.Mode = tt.mode
			if tt.mode == api.Clone {
				sb.Clone = &api.CloneInfo{Source: "/home/me/my app", Remote: "sandpit-box"}
			}
			h.srv.AddSandbox(sb)
			h.start()
			h.openChanges()
			for _, w := range tt.want {
				h.waitText(w)
			}
			h.press("a", "d", "enter")
			h.waitText("[Changes]")
			if n := len(h.srv.RequestsTo("GET", "/v1/sandboxes/box/diff")); n != 0 {
				t.Errorf("the dashboard read the changes %d times", n)
			}
		})
	}
}

// TestChosen checks that a folder selects the changes in it, because the
// daemon applies them too.
func TestChosen(t *testing.T) {
	p := &changesPart{diff: &api.ReviewDiff{Changes: []api.ReviewChange{{Path: "a"}, {Path: "a/b"}, {Path: "a/b/c"}, {Path: "ab"}}}, marked: map[string]bool{"a": true}}
	var got []string
	for _, ch := range p.chosen() {
		got = append(got, ch.Path)
	}
	if strings.Join(got, " ") != "a a/b a/b/c" {
		t.Errorf("the chosen changes = %q", got)
	}
}
