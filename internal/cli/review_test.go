package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The changes of the review sandbox of the tests. The patch has guest
// bytes that a terminal must not get: an escape sequence, a carriage
// return, a C1 control and a bidi control.
const reviewPatch = "diff --git a/README.md b/README.md\n" +
	"index 1111111..2222222 100644\n" +
	"--- a/README.md\n" +
	"+++ b/README.md\n" +
	"@@ -1,2 +1,3 @@\n" +
	" first line\n" +
	"-old \x1b[31mred\x1b[0m\r\n" +
	"+new\tline \u009b2J\n" +
	"+bidi \u202etxt.exe\n" +
	"diff --git a/old.txt b/old.txt\n" +
	"deleted file mode 100644\n" +
	"--- a/old.txt\n" +
	"+++ /dev/null\n" +
	"@@ -1 +0,0 @@\n" +
	"-gone\n" +
	"diff --git a/src/main.go b/src/main.go\n" +
	"new file mode 100644\n" +
	"--- /dev/null\n" +
	"+++ b/src/main.go\n" +
	"@@ -0,0 +1 @@\n" +
	"+package main\n"

// oddName is a guest path with a control character and a new line.
const oddName = "we\x1bird\nname"

func fileSide(size int64) *api.ReviewSide {
	return &api.ReviewSide{Type: api.ReviewSideTypeFile, Size: ptr(size), Mode: ptr(0o644)}
}

// reviewChanges returns the changes of the review sandbox of the tests.
func reviewChanges() []api.ReviewChange {
	return []api.ReviewChange{
		{Path: "README.md", Kind: api.ReviewChangeKindModified, Old: fileSide(20), New: fileSide(30),
			LinesAdded: ptr(2), LinesDeleted: ptr(1), OldDigest: ptr("sha256:aa"), NewDigest: ptr("sha256:bb")},
		{Path: "bin/tool", Kind: api.ReviewChangeKindAdded, New: fileSide(2048), Binary: ptr(true),
			OldDigest: ptr("absent"), NewDigest: ptr("sha256:cc"), Notes: &[]string{"executable"}},
		{Path: "old.txt", Kind: api.ReviewChangeKindDeleted, Old: fileSide(5),
			LinesAdded: ptr(0), LinesDeleted: ptr(1), OldDigest: ptr("sha256:dd"), NewDigest: ptr("absent")},
		{Path: "src", Kind: api.ReviewChangeKindAdded, New: &api.ReviewSide{Type: api.ReviewSideTypeDir, Mode: ptr(0o755)},
			LinesAdded: ptr(0), LinesDeleted: ptr(0), OldDigest: ptr("absent"), NewDigest: ptr("dir")},
		{Path: "src/main.go", Kind: api.ReviewChangeKindAdded, New: fileSide(13),
			LinesAdded: ptr(1), LinesDeleted: ptr(0), OldDigest: ptr("absent"), NewDigest: ptr("sha256:ee")},
	}
}

// newReviewHarness returns a harness with the running sandbox box in
// review mode, with the changes of reviewChanges and reviewPatch.
func newReviewHarness(t *testing.T) (*harness, string) {
	t.Helper()
	h := newHarness(t)
	ws := h.workspace("proj")
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Mode: api.Review, Workspace: &ws, Review: &api.ReviewInfo{},
		Mounts: []api.Mount{{Source: ws, Destination: ws, ReadOnly: ptr(true), Review: ptr(true)}}})
	h.srv.SetReview("box", api.ReviewDiff{Changes: reviewChanges()}, reviewPatch)
	return h, ws
}

// setChanges replaces the changes of box.
func setChanges(h *harness, changes ...api.ReviewChange) {
	h.srv.SetReview("box", api.ReviewDiff{Changes: changes}, reviewPatch)
}

// queryOf returns the query of the last request to method and path.
func queryOf(t *testing.T, h *harness, method, path string) url.Values {
	t.Helper()
	reqs := h.srv.RequestsTo(method, path)
	if len(reqs) == 0 {
		t.Fatalf("no request %s %s", method, path)
	}
	q, err := url.ParseQuery(reqs[len(reqs)-1].Query)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

// lastApply returns the last apply request of box.
func lastApply(t *testing.T, h *harness) api.ReviewApply {
	t.Helper()
	applies := h.srv.ReviewApplies("box")
	if len(applies) == 0 {
		t.Fatal("no apply request")
	}
	return applies[len(applies)-1]
}

func numApplies(h *harness) int { return len(h.srv.ReviewApplies("box")) }

// rawControls returns the control characters of s other than tab and new
// line, after it removes the colour codes of the patch.
func rawControls(s string) []rune {
	for _, c := range []string{colorMeta, colorFrag, colorOld, colorNew, colorReset} {
		s = strings.ReplaceAll(s, c, "")
	}
	var out []rune
	for _, r := range s {
		if escapeRune(r) {
			out = append(out, r)
		}
	}
	return out
}

// TestDiffPatchToPipe checks that the patch to a pipe is the patch of the
// daemon with no change, so that git apply can read it.
func TestDiffPatchToPipe(t *testing.T) {
	h, _ := newReviewHarness(t)
	h.mustRun(0, "diff", "box")
	if h.out() != reviewPatch {
		t.Errorf("patch = %q, want %q", h.out(), reviewPatch)
	}
	if n := len(h.srv.RequestsTo("GET", "/v1/sandboxes/box/diff")); n != 1 {
		t.Errorf("%d diff requests, want 1", n)
	}
	if q := queryOf(t, h, "GET", "/v1/sandboxes/box/diff/patch"); q.Has("context") || q.Has("path") {
		t.Errorf("patch query = %v", q)
	}
	// --color never to a pipe is the same.
	h.mustRun(0, "diff", "box", "--color", "never")
	if h.out() != reviewPatch {
		t.Errorf("patch with --color never = %q", h.out())
	}
}

// TestDiffEscapesOnTerminal checks that the patch on a terminal has no
// control character of the guest, keeps tabs and new lines, and gets the
// colours of git diff with --color auto.
func TestDiffEscapesOnTerminal(t *testing.T) {
	h, _ := newReviewHarness(t)
	h.term.isTerm = true
	h.env["TERM"] = "xterm-256color"
	h.mustRun(0, "diff", "box")
	out := h.out()
	if bad := rawControls(out); len(bad) > 0 {
		t.Errorf("the output has the raw control characters %q:\n%s", bad, out)
	}
	for _, want := range []string{
		colorMeta + "diff --git a/README.md b/README.md" + colorReset + "\n",
		colorMeta + "--- a/README.md" + colorReset + "\n",
		colorFrag + "@@ -1,2 +1,3 @@" + colorReset + "\n",
		" first line\n",
		colorOld + `-old \x1b[31mred\x1b[0m\x0d` + colorReset + "\n",
		colorNew + "+new\tline \\u009b2J" + colorReset + "\n",
		colorNew + `+bidi \u202etxt.exe` + colorReset + "\n",
		colorMeta + "deleted file mode 100644" + colorReset + "\n",
		colorOld + "-gone" + colorReset + "\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the output has no %q:\n%q", want, out)
		}
	}

	// Escaped, but no colour.
	for _, tc := range []struct {
		args []string
		env  map[string]string
	}{
		{[]string{"diff", "box", "--color", "never"}, nil},
		{[]string{"diff", "box"}, map[string]string{"NO_COLOR": "1"}},
		{[]string{"diff", "box"}, map[string]string{"TERM": "dumb"}},
	} {
		for k, v := range tc.env {
			h.env[k] = v
		}
		h.mustRun(0, tc.args...)
		out := h.out()
		if strings.Contains(out, "\x1b") {
			t.Errorf("%v %v: the output has an escape character:\n%q", tc.args, tc.env, out)
		}
		if !strings.Contains(out, "-old \\x1b[31mred\\x1b[0m\\x0d\n") || !strings.Contains(out, "+new\tline \\u009b2J\n") {
			t.Errorf("%v %v: output = %q", tc.args, tc.env, out)
		}
		for k := range tc.env {
			delete(h.env, k)
		}
	}
}

// TestDiffColorAlwaysToPipe checks that --color always escapes the patch
// too, because the output then goes to a terminal later, for example
// through less -R.
func TestDiffColorAlwaysToPipe(t *testing.T) {
	h, _ := newReviewHarness(t)
	h.mustRun(0, "diff", "box", "--color", "always")
	out := h.out()
	if !strings.Contains(out, colorFrag) || len(rawControls(out)) > 0 {
		t.Errorf("output = %q", out)
	}
}

// TestDiffWarningLimit checks that a diff with many conflicts and many refused
// changes names only the first ones on stderr, and that JSON has all of them.
func TestDiffWarningLimit(t *testing.T) {
	h, _ := newReviewHarness(t)
	list := func(conflicts, refused int) {
		var changes []api.ReviewChange
		for i := range max(conflicts, refused) {
			if i < conflicts {
				changes = append(changes, api.ReviewChange{Path: fmt.Sprintf("c%04d", i), Kind: api.ReviewChangeKindModified, Old: fileSide(1), New: fileSide(1), Conflict: ptr("the host file changed after the sandbox read it")})
			}
			if i < refused {
				changes = append(changes, api.ReviewChange{Path: fmt.Sprintf("r%04d", i), Kind: api.ReviewChangeKindAdded, New: fileSide(1), Refused: ptr("no")})
			}
		}
		setChanges(h, changes...)
	}
	list(4000, 21)
	h.mustRun(0, "diff", "box", "--name-only")
	if n := strings.Count(h.errs(), "Warning: "); n != 42 {
		t.Errorf("%d warnings:\n%s", n, h.errs())
	}
	wantTexts(t, "stderr", h.errs(), "Warning: c0019 is in conflict with the host: the host file changed", "Warning: apply refuses r0019: no\n",
		"Warning: 3980 other changes are in conflict with the host. To see all of them, run: sandpit diff --name-status box\n",
		"Warning: apply refuses 1 other change. To see all of them, run: sandpit diff --name-status box\n")
	h.mustRun(0, "--format", "json", "diff", "box")
	if n := strings.Count(h.out(), `"conflict"`); n != 4000 || strings.Contains(h.errs(), "Warning: ") {
		t.Errorf("%d conflicts in the JSON output, stderr %q", n, h.errs())
	}
	list(20, 20)
	h.mustRun(0, "diff", "box", "--name-only")
	if n := strings.Count(h.errs(), "Warning: "); n != 40 || strings.Contains(h.errs(), "other change") {
		t.Errorf("%d warnings at the limit:\n%s", n, h.errs())
	}
}

// TestDiffForms checks --stat, --name-only, -q, --name-status and
// --format json, and the quoted path of a guest name with special
// characters.
func TestDiffForms(t *testing.T) {
	h, _ := newReviewHarness(t)
	changes := reviewChanges()
	changes = append(changes,
		api.ReviewChange{Path: "evil", Kind: api.ReviewChangeKindAdded, New: &api.ReviewSide{Type: api.ReviewSideTypeSymlink, Link: ptr("/etc/passwd")},
			Refused: ptr("the link points out of the workspace"), LinesAdded: ptr(1), LinesDeleted: ptr(0)},
		api.ReviewChange{Path: "notes.md", Kind: api.ReviewChangeKindTypeChanged, Old: fileSide(1), New: &api.ReviewSide{Type: api.ReviewSideTypeDir},
			Conflict: ptr("the host file changed after the sandbox read it"), LinesAdded: ptr(0), LinesDeleted: ptr(1)},
		api.ReviewChange{Path: oddName, Kind: api.ReviewChangeKindAdded, New: fileSide(1), LinesAdded: ptr(1), LinesDeleted: ptr(0)},
	)
	setChanges(h, changes...)

	h.mustRun(0, "diff", "box", "--stat")
	want := " README.md         |   3 ++-\n" +
		" bin/tool          | Bin 0 -> 2048 bytes\n" +
		" old.txt           |   1 -\n" +
		" src               |   0\n" +
		" src/main.go       |   1 +\n" +
		" evil              |   1 +\n" +
		" notes.md          |   1 -\n" +
		" \"we\\033ird\\nname\" |   1 +\n" +
		" 8 changes, 5 insertions(+), 3 deletions(-)\n"
	if h.out() != want {
		t.Errorf("--stat =\n%s\nwant\n%s", h.out(), want)
	}
	if q := queryOf(t, h, "GET", "/v1/sandboxes/box/diff"); q.Get("stat") != "true" {
		t.Errorf("--stat query = %v", q)
	}
	for _, w := range []string{
		"Warning: apply refuses evil: the link points out of the workspace\n",
		"Warning: notes.md is in conflict with the host: the host file changed after the sandbox read it\n",
	} {
		if !strings.Contains(h.errs(), w) {
			t.Errorf("stderr has no %q: %q", w, h.errs())
		}
	}
	if len(h.srv.RequestsTo("GET", "/v1/sandboxes/box/diff/patch")) != 0 {
		t.Error("--stat got the patch")
	}

	names := "README.md\nbin/tool\nold.txt\nsrc\nsrc/main.go\nevil\nnotes.md\n\"we\\033ird\\nname\"\n"
	for _, args := range [][]string{{"diff", "box", "--name-only"}, {"diff", "box", "-q"}} {
		h.mustRun(0, args...)
		if h.out() != names {
			t.Errorf("%v = %q", args, h.out())
		}
	}
	if q := queryOf(t, h, "GET", "/v1/sandboxes/box/diff"); q.Has("stat") {
		t.Errorf("--name-only asked for the line counts: %v", q)
	}

	h.mustRun(0, "diff", "box", "--name-status")
	wantStatus := "M  README.md\nA  bin/tool\nD  old.txt\nA  src\nA  src/main.go\nAx evil\nT! notes.md\nA  \"we\\033ird\\nname\"\n"
	if h.out() != wantStatus {
		t.Errorf("--name-status = %q, want %q", h.out(), wantStatus)
	}

	h.mustRun(0, "diff", "box", "--format", "json")
	var d api.ReviewDiff
	if err := json.Unmarshal([]byte(h.out()), &d); err != nil {
		t.Fatalf("json: %v\n%s", err, h.out())
	}
	if len(d.Changes) != 8 || d.Changes[7].Path != oddName || d.Changes[0].LinesAdded != nil || d.Totals.Refused != 1 || d.Totals.Conflicts != 1 {
		t.Errorf("json diff = %+v", d)
	}
	if strings.Contains(h.out(), "\x1b") || h.errs() != "" {
		t.Errorf("json: raw escape in stdout, or stderr %q", h.errs())
	}
	h.mustRun(0, "diff", "box", "--format", "json", "--stat")
	d = api.ReviewDiff{}
	if err := json.Unmarshal([]byte(h.out()), &d); err != nil || d.Changes[0].LinesAdded == nil {
		t.Errorf("json with --stat: %v %+v", err, d.Changes)
	}
}

// TestDiffStatScale checks that the bar of --stat fits the terminal.
func TestDiffStatScale(t *testing.T) {
	h, _ := newReviewHarness(t)
	setChanges(h,
		api.ReviewChange{Path: "big.txt", Kind: api.ReviewChangeKindModified, Old: fileSide(1), New: fileSide(2), LinesAdded: ptr(300), LinesDeleted: ptr(100)},
		api.ReviewChange{Path: "small.txt", Kind: api.ReviewChangeKindModified, Old: fileSide(1), New: fileSide(2), LinesAdded: ptr(1), LinesDeleted: ptr(0)},
	)
	h.term.isTerm = true
	h.term.cols = 40
	h.mustRun(0, "diff", "box", "--stat", "--color", "never")
	lines := strings.Split(strings.TrimSuffix(h.out(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("output = %q", h.out())
	}
	for _, l := range lines[:2] {
		if len(l) > 40 {
			t.Errorf("line %q is longer than the terminal", l)
		}
	}
	if !strings.HasPrefix(lines[0], " big.txt   | 400 +") || !strings.HasSuffix(lines[0], "-") || lines[1] != " small.txt |   1 +" {
		t.Errorf("output = %q", h.out())
	}
	if lines[2] != " 2 changes, 301 insertions(+), 100 deletions(-)" {
		t.Errorf("summary = %q", lines[2])
	}
	h.mustRun(0, "diff", "box", "--stat", "--color", "always")
	if !strings.Contains(h.out(), colorNew+"+") || !strings.Contains(h.out(), colorOld+"-") {
		t.Errorf("--stat with colour = %q", h.out())
	}
}

// TestDiffPathsAndContext checks the PATH arguments and -U.
func TestDiffPathsAndContext(t *testing.T) {
	h, ws := newReviewHarness(t)
	h.mustRun(0, "diff", "box", "./src/", ws+"/old.txt", "-U", "7")
	if q := queryOf(t, h, "GET", "/v1/sandboxes/box/diff"); !reflect.DeepEqual(q["path"], []string{"src", absInAPI(t, ws+"/old.txt")}) {
		t.Errorf("diff paths = %v", q["path"])
	}
	q := queryOf(t, h, "GET", "/v1/sandboxes/box/diff/patch")
	if !reflect.DeepEqual(q["path"], []string{"src", absInAPI(t, ws+"/old.txt")}) || q.Get("context") != "7" {
		t.Errorf("patch query = %v", q)
	}
	if strings.Contains(h.out(), "README.md") || !strings.Contains(h.out(), "diff --git a/old.txt b/old.txt") || !strings.Contains(h.out(), "+package main") {
		t.Errorf("patch of the paths = %q", h.out())
	}
	h.mustRun(0, "diff", "box", "-U", "0")
	if q := queryOf(t, h, "GET", "/v1/sandboxes/box/diff/patch"); q.Get("context") != "0" {
		t.Errorf("-U 0 query = %v", q)
	}
	// A path that is not in the workspace, and a path that the daemon refuses.
	h.mustRun(125, "diff", "box", "../x")
	if !strings.Contains(h.errs(), "Error: the PATH ../x is not in the workspace "+ws) {
		t.Errorf("stderr = %q", h.errs())
	}
	if runtime.GOOS == "windows" {
		return // a\b is the path a/b
	}
	h.mustRun(125, "diff", "box", "a\\b")
	if !strings.Contains(h.errs(), "Error: path 1:") {
		t.Errorf("stderr = %q", h.errs())
	}
}

// TestDiffBinary checks --binary, and the warning for a patch that git
// apply refuses because it does not have the content of a binary file.
func TestDiffBinary(t *testing.T) {
	h, _ := newReviewHarness(t)
	patch := reviewPatch +
		"diff --git a/img.png b/img.png\nindex 1111111..2222222 100644\nBinary files a/img.png and b/img.png differ\n" +
		"diff --git a/new.bin b/new.bin\nnew file mode 100644\nindex 0000000..2222222\nBinary files /dev/null and b/new.bin differ\n" +
		"diff --git a/n b/n\nindex 1111111..2222222 100644\n--- a/n\n+++ b/n\n@@ -1 +1 @@\n-Binary files a and b differ\n+Binary files \n"
	h.srv.SetReview("box", api.ReviewDiff{Changes: reviewChanges()}, patch)
	h.mustRun(0, "diff", "box")
	if h.out() != patch {
		t.Errorf("patch = %q", h.out())
	}
	if !strings.Contains(h.errs(), "2 binary files, so git apply refuses it. Add --binary") {
		t.Errorf("stderr = %q", h.errs())
	}
	if q := queryOf(t, h, "GET", "/v1/sandboxes/box/diff/patch"); q.Has("binary") {
		t.Errorf("query = %v", q)
	}
	h.mustRun(0, "diff", "box", "--binary")
	if q := queryOf(t, h, "GET", "/v1/sandboxes/box/diff/patch"); q.Get("binary") != "true" {
		t.Errorf("query = %v", q)
	}
	if !strings.Contains(h.errs(), "2 binary files, because") || strings.Contains(h.errs(), "Add --binary") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.srv.SetReview("box", api.ReviewDiff{Changes: reviewChanges()}, reviewPatch)
	h.mustRun(0, "diff", "box", "--binary")
	if strings.Contains(h.errs(), "binary") {
		t.Errorf("stderr = %q", h.errs())
	}
}

// TestBinaryLines checks the count with writes of each size.
func TestBinaryLines(t *testing.T) {
	const patch = "Binary files a and b differ\n Binary files a\nBinary files c\n\nBinary\n files \nBinary files d"
	for size := 1; size <= len(patch); size++ {
		b := &binaryLines{}
		for p := []byte(patch); len(p) > 0; {
			n := min(size, len(p))
			if m, err := b.Write(p[:n]); m != n || err != nil {
				t.Fatalf("Write = %d, %v", m, err)
			}
			p = p[n:]
		}
		if b.n != 3 {
			t.Errorf("size %d: %d lines, want 3", size, b.n)
		}
	}
}

// TestDiffUsage checks the flags that do not go together.
func TestDiffUsage(t *testing.T) {
	h, _ := newReviewHarness(t)
	for _, args := range [][]string{
		{"diff"},
		{"diff", "box", "--stat", "--name-only"},
		{"diff", "box", "--name-only", "--name-status"},
		{"diff", "box", "--format", "json", "--name-only"},
		{"diff", "box", "--stat", "-U", "1"},
		{"diff", "box", "--stat", "--binary"},
		{"diff", "box", "--format", "json", "--binary"},
		{"diff", "box", "--git"},
		{"diff", "box", "--git", "--binary"},
		{"diff", "box", "--format", "json", "-U", "1"},
		{"diff", "box", "-U", "101"},
		{"diff", "box", "-U", "-1"},
		{"diff", "box", "--color", "sometimes"},
		{"diff", "box", ""},
	} {
		if code := h.run(args...); code != 125 || !strings.Contains(h.errs(), "Run 'sandpit diff --help'") {
			t.Errorf("%q: exit %d, stderr %q", args, code, h.errs())
		}
	}
	if n := len(h.srv.RequestsTo("GET", "/v1/sandboxes/box/diff")); n != 0 {
		t.Errorf("a usage error sent %d diff requests", n)
	}
}

// TestDiffNoChangesAndErrors checks a sandbox with no changes, and the
// errors of the daemon.
func TestDiffNoChangesAndErrors(t *testing.T) {
	h, _ := newReviewHarness(t)
	setChanges(h)
	h.mustRun(0, "diff", "box")
	if h.out() != "" || !strings.Contains(h.errs(), "Sandbox box has no changes.") {
		t.Errorf("stdout %q, stderr %q", h.out(), h.errs())
	}
	if len(h.srv.RequestsTo("GET", "/v1/sandboxes/box/diff/patch")) != 0 {
		t.Error("diff got the patch of no changes")
	}
	h.mustRun(0, "diff", "box", "--stat")
	if h.out() != "" {
		t.Errorf("--stat of no changes = %q", h.out())
	}

	h.srv.AddSandbox(api.Sandbox{Name: "direct", Agent: "claude"})
	h.mustRun(125, "diff", "direct")
	if !strings.Contains(h.errs(), "Error: sandbox direct is not in review mode") || !strings.Contains(h.errs(), "Hint: Make a sandbox with --mode review") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.srv.AddSandbox(api.Sandbox{Name: "vm", Agent: "claude", Mode: api.Review, Backend: "libkrun", State: api.SandboxStateStopped})
	h.mustRun(125, "apply", "vm", "-f")
	if !strings.Contains(h.errs(), "Hint: Start the sandbox: sandpit start vm") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.mustRun(125, "diff", "nope")
}

// setHidden gives box the changes and the counts of the changes that are
// not in the list.
func setHidden(h *harness, git *api.ReviewGitChanges, ignored *api.ReviewIgnoredChanges, changes ...api.ReviewChange) {
	h.srv.SetReview("box", api.ReviewDiff{Changes: changes, Git: git, Ignored: ignored}, reviewPatch)
}

// TestReviewHiddenNotice checks the lines that tell the commits of the
// sandbox and the changes of the ignored paths.
func TestReviewHiddenNotice(t *testing.T) {
	h, _ := newReviewHarness(t)
	const useClone = " in its private .git folder. Apply never copies Git data. To get the commits of an agent, use clone mode.\n"
	paths := []api.ReviewIgnoredPath{{Path: "node_modules", Changes: 8000}, {Path: "di\x1bst", Changes: 200}, {Path: "out", Changes: 7}, {Path: "tmp", Changes: 1}}
	for _, tc := range []struct {
		name    string
		git     *api.ReviewGitChanges
		ignored *api.ReviewIgnoredChanges
		want    string
	}{
		{"nothing", &api.ReviewGitChanges{Changes: 3}, &api.ReviewIgnoredChanges{}, ""},
		{"one commit", &api.ReviewGitChanges{Changes: 3, Commits: 1}, nil, "Sandbox box has 1 commit" + useClone},
		{"unknown commits and a stash", &api.ReviewGitChanges{Commits: 2, CommitsUnknown: true, Stash: true}, nil,
			"Sandbox box has at least 2 commits and a Git stash" + useClone},
		{"new Git data", &api.ReviewGitChanges{CommitsUnknown: true}, nil, "Sandbox box has new Git data" + useClone},
		{"ignored", nil, &api.ReviewIgnoredChanges{Changes: 8210, Paths: paths, MorePaths: 2},
			"8210 changes in ignored paths (node_modules, \"di\\033st\", out and 3 more) are not in the list. Add --ignored to "},
		{"one ignored", nil, &api.ReviewIgnoredChanges{Changes: 1, Paths: paths[3:]}, "1 change in ignored paths (tmp) is not in the list. Add --ignored to "},
	} {
		for _, changes := range [][]api.ReviewChange{nil, reviewChanges()} {
			setHidden(h, tc.git, tc.ignored, changes...)
			verb := map[string]string{"diff": "see them.\n", "apply": "apply them too.\n", "discard": "discard them too.\n"}
			for name, args := range map[string][]string{
				"diff": {"diff", "box"}, "apply": {"apply", "box", "--dry-run"}, "discard": {"apply", "box", "--discard", "--dry-run"},
			} {
				h.mustRun(0, args...)
				want := tc.want
				if strings.HasSuffix(want, "--ignored to ") {
					want += verb[name]
				}
				if got := h.errs(); !strings.Contains(got, want) || want == "" && strings.Contains(got, ".git") {
					t.Errorf("%s, %q with %d changes: stderr %q, want %q", tc.name, args, len(changes), got, want)
				}
				tip := "Tip: sandpit update box --shadow node_modules keeps the dependencies out of the review.\n"
				if got := h.errs(); strings.Contains(got, tip) != (tc.name == "ignored") {
					t.Errorf("%s, %q: stderr %q, want the tip only for many ignored changes", tc.name, args, got)
				}
				if strings.Contains(h.out(), "private .git") {
					t.Errorf("%s, %q: stdout %q", tc.name, args, h.out())
				}
			}
			// The JSON output has the counts, and stderr has no line.
			h.mustRun(0, "diff", "box", "--format", "json")
			if h.errs() != "" && tc.want != "" && strings.Contains(h.errs(), strings.TrimSuffix(tc.want, "\n")) {
				t.Errorf("%s: stderr of JSON %q", tc.name, h.errs())
			}
			var d api.ReviewDiff
			if err := json.Unmarshal([]byte(h.out()), &d); err != nil || d.Git == nil || d.Ignored == nil {
				t.Errorf("%s: JSON %s, %v", tc.name, h.out(), err)
			}
		}
	}
}

// TestReviewGitAndIgnoredFlags checks the parameters that --git and
// --ignored send.
func TestReviewGitAndIgnoredFlags(t *testing.T) {
	h, _ := newReviewHarness(t)
	const diffPath, patchPath = "/v1/sandboxes/box/diff", "/v1/sandboxes/box/diff/patch"
	gitChange := api.ReviewChange{Path: ".git/config", Kind: api.ReviewChangeKindAdded, New: fileSide(3), Refused: ptr("Sandpit does not write in .git folders")}
	setChanges(h, append(reviewChanges(), gitChange)...)
	h.mustRun(0, "diff", "box", "--name-only", "--git")
	if q := queryOf(t, h, "GET", diffPath); q.Get("git") != "true" || q.Has("ignored") {
		t.Errorf("query %v", q)
	}
	// The refusal of a path in a .git folder is no news.
	if !strings.Contains(h.out(), ".git/config\n") || strings.Contains(h.errs(), ".git/config") {
		t.Errorf("stdout %q, stderr %q", h.out(), h.errs())
	}
	h.mustRun(0, "diff", "box", "--ignored")
	if q := queryOf(t, h, "GET", diffPath); q.Get("ignored") != "true" || q.Has("git") {
		t.Errorf("query %v", q)
	}
	if q := queryOf(t, h, "GET", patchPath); q.Get("ignored") != "true" {
		t.Errorf("patch query %v", q)
	}
	setChanges(h, reviewChanges()[0])
	h.mustRun(0, "apply", "box", "--ignored", "-f")
	if q := queryOf(t, h, "GET", diffPath); q.Get("ignored") != "true" {
		t.Errorf("query %v", q)
	}
	if req := lastApply(t, h); req.Ignored == nil || !*req.Ignored {
		t.Errorf("apply request %+v", req)
	}
	// Without the flag, the request has no field that an older daemon does
	// not know.
	setChanges(h, reviewChanges()[0])
	h.mustRun(0, "apply", "box", "-f")
	if req := lastApply(t, h); req.Ignored != nil {
		t.Errorf("apply request %+v", req)
	}
}

// TestReviewHostEdited checks the warning for a file that the host changed
// before the sandbox wrote it.
func TestReviewHostEdited(t *testing.T) {
	h, _ := newReviewHarness(t)
	chs := make([]api.ReviewChange, 7)
	for i := range chs {
		chs[i] = reviewChanges()[0]
		chs[i].Path = fmt.Sprintf("f%d.go", i)
		chs[i].Notes = &[]string{review.NoteHostEdited}
	}
	setChanges(h, chs[:1]...)
	const text = " while the sandbox ran, before the sandbox wrote the file. Check in the patch that the sandbox version has the change of the host.\n"
	h.term.isTerm = true
	h.stdin = strings.NewReader("n\n")
	h.mustRun(0, "diff", "box", "--name-only")
	if want := "Warning: the host changed f0.go" + text; !strings.Contains(h.errs(), want) {
		t.Errorf("stderr %q, want %q", h.errs(), want)
	}
	// Apply tells it before the question.
	h.run("apply", "box")
	if i, j := strings.Index(h.errs(), "Warning: the host changed f0.go"+text), strings.Index(h.errs(), "Apply 1 change to"); i < 0 || j < i {
		t.Errorf("stderr of apply %q", h.errs())
	}
	h.stdin = strings.NewReader("n\n")
	h.run("apply", "box", "--discard")
	if strings.Contains(h.errs(), "the host changed") || !strings.Contains(h.errs(), "Discard 1 change") {
		t.Errorf("stderr of a discard %q", h.errs())
	}
	setChanges(h, chs...)
	h.mustRun(0, "diff", "box", "--stat")
	if want := "Warning: the host changed f0.go, f1.go, f2.go, f3.go, f4.go and 2 more" + text; !strings.Contains(h.errs(), want) {
		t.Errorf("stderr %q, want %q", h.errs(), want)
	}
}

// TestDiffTruncatedAndWarnings checks the warnings of the daemon and of a
// list that is not complete.
func TestDiffTruncatedAndWarnings(t *testing.T) {
	h, _ := newReviewHarness(t)
	h.srv.SetReview("box", api.ReviewDiff{Changes: reviewChanges()[:1], Truncated: ptr(true), Warnings: &[]string{"bad \x1b[2J warning"}}, reviewPatch)
	h.mustRun(0, "diff", "box", "--name-only")
	for _, w := range []string{
		"Warning: bad \\x1b[2J warning\n",
		"Warning: sandbox box has more changes than the daemon can list. Give PATHs to see the other changes.\n",
	} {
		if !strings.Contains(h.errs(), w) {
			t.Errorf("stderr has no %q: %q", w, h.errs())
		}
	}
	// Apply of all changes needs PATHs, and asks nothing.
	h.term.isTerm = true
	h.mustRun(125, "apply", "box")
	if !strings.Contains(h.errs(), "Error: sandbox box has more changes than the daemon can list, so apply needs PATHs") || numApplies(h) != 0 {
		t.Errorf("stderr = %q, %d applies", h.errs(), numApplies(h))
	}
}

// errAfter is a reader that returns data and then an error.
type errAfter struct {
	data string
	err  error
}

func (r *errAfter) Read(p []byte) (int, error) {
	if r.data == "" {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

// TestCopyPatchReadError checks that a patch whose read fails gives an
// error, and is not shown as complete.
func TestCopyPatchReadError(t *testing.T) {
	for _, isTerm := range []bool{false, true} {
		h := newHarness(t)
		h.term.isTerm = isTerm
		a := newApp(h.deps())
		err := a.copyPatch(&errAfter{data: "diff --git a/x b/x\n+cut", err: io.ErrUnexpectedEOF}, false)
		var se *sandpitError
		if !errors.As(err, &se) || !strings.Contains(se.msg, "the patch is not complete: unexpected EOF") {
			t.Errorf("terminal %v: err = %v", isTerm, err)
		}
		if !strings.Contains(h.out(), "+cut") {
			t.Errorf("terminal %v: output = %q", isTerm, h.out())
		}
	}
}

// TestPatchWriterLongLine checks that a line longer than maxPatchLine is
// written in parts, with one colour code at its start and one reset at its
// end, and that a character across a part boundary stays whole.
func TestPatchWriterLongLine(t *testing.T) {
	var out strings.Builder
	p := &patchWriter{w: &out, color: true}
	long := "+" + strings.Repeat("a", maxPatchLine-2) + "é" + strings.Repeat("b", 10) + "\x1b"
	for _, chunk := range []string{long[:maxPatchLine-1], long[maxPatchLine-1 : maxPatchLine+3], long[maxPatchLine+3:], "\n"} {
		if _, err := io.WriteString(p, chunk); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	want := colorNew + long[:len(long)-1] + `\x1b` + colorReset + "\n"
	if out.String() != want {
		t.Errorf("output has %d bytes, want %d", out.Len(), len(want))
	}
	if strings.Count(out.String(), colorNew) != 1 || strings.Count(out.String(), colorReset) != 1 {
		t.Error("the long line has more than one colour code")
	}
	// A patch that ends with no new line ends the colour.
	out.Reset()
	p = &patchWriter{w: &out, color: true}
	_, _ = io.WriteString(p, "-no new line")
	_ = p.Close()
	if out.String() != colorOld+"-no new line"+colorReset {
		t.Errorf("output = %q", out.String())
	}
}

// TestApplyAsks checks that apply with no PATH asks, that it sends the
// changes that the user saw with their digests, and the output.
func TestApplyAsks(t *testing.T) {
	h, ws := newReviewHarness(t)
	// No terminal, or --no-input: apply stops with the command to run.
	for _, args := range [][]string{{"apply", "box"}, {"apply", "box", "--no-input"}} {
		h.mustRun(125, args...)
		if !strings.Contains(h.errs(), "Error: this command needs a confirmation") || !strings.Contains(h.errs(), "Hint: Run: sandpit apply box -f") {
			t.Errorf("%v: stderr = %q", args, h.errs())
		}
	}
	h.term.isTerm = true
	h.stdin = strings.NewReader("n\n")
	h.mustRun(1, "apply", "box")
	if !strings.Contains(h.errs(), "Apply 5 changes to "+ws+"? [y/N] ") || !strings.Contains(h.errs(), "cancelled") {
		t.Errorf("stderr = %q", h.errs())
	}
	if numApplies(h) != 0 {
		t.Fatal("apply sent a request after the answer n")
	}

	h.stdin = strings.NewReader("y\n")
	h.mustRun(0, "apply", "box")
	req := lastApply(t, h)
	// src selects src/main.go, so only the expect digests name it.
	wantPaths := []string{"README.md", "bin/tool", "old.txt", "src"}
	if req.Paths == nil || !reflect.DeepEqual(*req.Paths, wantPaths) || req.Expect == nil || len(*req.Expect) != 5 {
		t.Fatalf("apply request = %+v", req)
	}
	if e := (*req.Expect)[0]; e.Path != "README.md" || *e.OldDigest != "sha256:aa" || *e.NewDigest != "sha256:bb" {
		t.Errorf("expect[0] = %+v", e)
	}
	if req.DryRun != nil || req.Discard != nil || req.Overwrite != nil {
		t.Errorf("apply flags = %+v", req)
	}
	wantOut := "applied   write    README.md\n" +
		"applied   write    bin/tool\n" +
		"applied   delete   old.txt\n" +
		"applied   mkdir    src\n" +
		"applied   write    src/main.go\n"
	if h.out() != wantOut {
		t.Errorf("stdout = %q, want %q", h.out(), wantOut)
	}
	if !strings.Contains(h.errs(), "Applied 5 changes to "+ws+".") {
		t.Errorf("stderr = %q", h.errs())
	}
	// The changes are on the host now.
	h.mustRun(0, "apply", "box")
	if !strings.Contains(h.errs(), "Sandbox box has no changes.") {
		t.Errorf("stderr = %q", h.errs())
	}
}

// TestApplyNoQuestion checks -f, PATHs and --dry-run: apply asks nothing,
// and does not get the diff.
func TestApplyNoQuestion(t *testing.T) {
	h, _ := newReviewHarness(t)
	h.term.isTerm = true
	h.mustRun(0, "apply", "box", "--dry-run")
	req := lastApply(t, h)
	if req.DryRun == nil || !*req.DryRun || req.Paths != nil || req.Expect != nil {
		t.Errorf("dry run request = %+v", req)
	}
	if !strings.HasPrefix(h.out(), "planned   write    README.md\n") || !strings.Contains(h.errs(), "Dry run: apply would write 5 changes to the workspace of sandbox box. It wrote nothing.") {
		t.Errorf("stdout %q, stderr %q", h.out(), h.errs())
	}
	h.mustRun(0, "apply", "box", "./src", "README.md")
	req = lastApply(t, h)
	if req.Paths == nil || !reflect.DeepEqual(*req.Paths, []string{"src", "README.md"}) || req.Expect != nil {
		t.Errorf("paths request = %+v", req)
	}
	if h.out() != "applied   write    README.md\napplied   mkdir    src\napplied   write    src/main.go\n" {
		t.Errorf("stdout = %q", h.out())
	}
	h.mustRun(0, "apply", "box", "-f", "-q")
	req = lastApply(t, h)
	if req.Paths != nil || req.Expect != nil {
		t.Errorf("-f request = %+v", req)
	}
	if h.out() != "bin/tool\nold.txt\n" || h.errs() != "" {
		t.Errorf("-q: stdout %q, stderr %q", h.out(), h.errs())
	}
	if n := len(h.srv.RequestsTo("GET", "/v1/sandboxes/box/diff")); n != 0 {
		t.Errorf("apply got the diff %d times", n)
	}
}

// TestApplyConflict checks that a conflict blocks the apply with exit
// code 1 and asks nothing, and that --overwrite applies it.
func TestApplyConflict(t *testing.T) {
	h, _ := newReviewHarness(t)
	changes := reviewChanges()
	changes[0].Conflict = ptr("the host file changed after the sandbox read it")
	setChanges(h, changes...)
	h.term.isTerm = true
	h.mustRun(1, "apply", "box")
	req := lastApply(t, h)
	if req.DryRun == nil || !*req.DryRun || req.Expect == nil {
		t.Errorf("request = %+v", req)
	}
	if strings.Contains(h.errs(), "[y/N]") {
		t.Errorf("apply asked: %q", h.errs())
	}
	if !strings.Contains(h.out(), "conflict  write    README.md (the host file changed after the sandbox read it; use --merge or --overwrite)\n") ||
		!strings.Contains(h.out(), "skipped   write    bin/tool (another change is in conflict, so apply writes nothing)\n") {
		t.Errorf("stdout = %q", h.out())
	}
	if !strings.Contains(h.errs(), "Error: 1 change is in conflict with the host, so apply wrote nothing") ||
		!strings.Contains(h.errs(), "Hint: Examine the changes with: sandpit diff box. To put the changes of the host and of the sandbox together in the text files, add --merge. To apply only the other changes, add --skip-conflicts. To write over the host versions, add --overwrite.") {
		t.Errorf("stderr = %q", h.errs())
	}
	// -f sends a real apply, and the daemon writes nothing.
	h.mustRun(1, "apply", "box", "-f")
	if req := lastApply(t, h); req.DryRun != nil {
		t.Errorf("-f request = %+v", req)
	}
	// --overwrite asks, then applies all changes.
	h.stdin = strings.NewReader("y\n")
	h.mustRun(0, "apply", "box", "--overwrite")
	req = lastApply(t, h)
	if req.Overwrite == nil || !*req.Overwrite || req.DryRun != nil {
		t.Errorf("--overwrite request = %+v", req)
	}
	if !strings.Contains(h.out(), "applied   write    README.md (overwrite of a conflict: the host file changed after the sandbox read it)") {
		t.Errorf("stdout = %q", h.out())
	}
}

// TestApplyMerge checks --merge, --conflict-markers and --skip-conflicts: the
// request, the question, the output and the exit code.
func TestApplyMerge(t *testing.T) {
	h, ws := newReviewHarness(t)
	h.term.isTerm = true
	reset := func(edit func(chs []api.ReviewChange)) {
		chs := reviewChanges()
		chs[0].Conflict = ptr("the host file changed after the sandbox read it")
		if edit != nil {
			edit(chs)
		}
		setChanges(h, chs...)
	}

	// All conflicts have a merge: a dry run, the question, the apply.
	reset(nil)
	h.stdin = strings.NewReader("y\n")
	h.mustRun(0, "apply", "box", "--merge")
	if !strings.Contains(h.errs(), "Apply 5 changes to "+ws+" (1 merged with the host version)? [y/N] ") ||
		!strings.Contains(h.errs(), "Applied 5 changes to "+ws+" (1 merged with the host version).") {
		t.Errorf("stderr = %q", h.errs())
	}
	if !strings.Contains(h.out(), "applied   merge    README.md (the host version has the changes of the host and of the sandbox)\n") {
		t.Errorf("stdout = %q", h.out())
	}
	applies := h.srv.ReviewApplies("box")
	if len(applies) != 2 || applies[0].DryRun == nil || applies[1].DryRun != nil {
		t.Fatalf("applies = %+v", applies)
	}
	for _, req := range applies {
		if req.Merge == nil || !*req.Merge || req.ConflictMarkers != nil || req.SkipConflicts != nil || req.Expect == nil {
			t.Errorf("request = %+v", req)
		}
	}
	reset(nil)
	h.mustRun(exitSandpit, "apply", "box", "--no-input", "--conflict-markers", "--skip-conflicts", "--ignored")
	if want := "Hint: Run: sandpit apply box --ignored --conflict-markers --skip-conflicts -f"; !strings.Contains(h.errs(), want) {
		t.Errorf("stderr = %q", h.errs())
	}

	// The same lines: the merge fails, and nothing is written.
	sameLines := func(chs []api.ReviewChange) { chs[0].Conflict = ptr("both changed the same lines") }
	reset(sameLines)
	h.mustRun(1, "apply", "box", "--merge")
	if strings.Contains(h.errs(), "[y/N]") || !strings.Contains(h.errs(), "Error: 1 change is in conflict with the host, so apply wrote nothing") ||
		!strings.Contains(h.errs(), "To write the files with both versions between conflict markers, add --conflict-markers. To apply only the other changes, add --skip-conflicts.") {
		t.Errorf("stderr = %q", h.errs())
	}
	if !strings.Contains(h.out(), "changed the same lines (1 conflict); use --conflict-markers or --overwrite)\n") {
		t.Errorf("stdout = %q", h.out())
	}

	// --skip-conflicts applies the others, and the exit code tells the rest.
	h.stdin = strings.NewReader("y\n")
	h.mustRun(1, "apply", "box", "--merge", "--skip-conflicts")
	if !strings.Contains(h.errs(), "Apply 4 changes to "+ws+" (apply leaves out 1 change in conflict)? [y/N] ") ||
		!strings.Contains(h.errs(), "Applied 4 changes to "+ws+".") ||
		!strings.Contains(h.errs(), "Error: 1 change is in conflict with the host, and apply left it out") ||
		strings.Contains(h.errs(), "add --skip-conflicts") {
		t.Errorf("stderr = %q", h.errs())
	}
	if !strings.Contains(h.out(), "conflict  write    README.md") || !strings.Contains(h.out(), "applied   write    bin/tool\n") {
		t.Errorf("stdout = %q", h.out())
	}

	// Conflict markers: the exit code and the hint tell the files to correct.
	h.mustRun(1, "apply", "box", "--conflict-markers", "--dry-run")
	if !strings.Contains(h.errs(), "Error: 1 file would get conflict markers") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.mustRun(1, "apply", "box", "--conflict-markers", "-f")
	if req := lastApply(t, h); req.Merge == nil || !*req.Merge || req.ConflictMarkers == nil || !*req.ConflictMarkers {
		t.Errorf("request = %+v", req)
	}
	if !strings.Contains(h.errs(), "Applied 1 change to the workspace of sandbox box (1 merged with the host version, 1 with conflict markers).") ||
		!strings.Contains(h.errs(), "Error: 1 file has conflict markers") ||
		!strings.Contains(h.errs(), "Hint: Correct on the host: README.md. Each conflict starts with a line <<<<<<< host.") {
		t.Errorf("stderr = %q", h.errs())
	}
}

// TestApplyOldDaemon checks the error of a daemon that does not know an
// option.
func TestApplyOldDaemon(t *testing.T) {
	a := &app{host: "local"}
	for field, want := range map[string]string{"merge": "use --merge", "conflict_markers": "use --conflict-markers", "expect": `use the setting "expect"`} {
		err := a.applyError(&client.Error{Status: http.StatusBadRequest, Code: client.CodeInvalid, Message: fmt.Sprintf("bad JSON body: unknown field %q", field)})
		var ce *sandpitError
		if !errors.As(err, &ce) || !strings.Contains(ce.msg, "the daemon is older than this CLI and cannot "+want) || !strings.Contains(ce.hint, "sandpit daemon restart") {
			t.Errorf("%s: error %#v", field, err)
		}
	}
	other := &client.Error{Code: client.CodeInvalid, Message: "no change matches the path"}
	if err := a.applyError(other); err != error(other) {
		t.Errorf("error %#v", err)
	}
}

// TestApplyRefused checks the exit code 1 and the output of a refused
// change, and that its reason is escaped.
func TestApplyRefused(t *testing.T) {
	h, _ := newReviewHarness(t)
	changes := reviewChanges()[:1]
	changes = append(changes, api.ReviewChange{Path: "evil", Kind: api.ReviewChangeKindAdded,
		New: &api.ReviewSide{Type: api.ReviewSideTypeSymlink, Link: ptr("/etc")}, Refused: ptr("the link \x1b[2J points out of the workspace")})
	setChanges(h, changes...)
	h.term.isTerm = true
	h.stdin = strings.NewReader("y\n")
	h.mustRun(1, "apply", "box")
	if !strings.Contains(h.errs(), "Apply 1 change to ") || !strings.Contains(h.errs(), "(apply refuses 1 change more)? [y/N]") {
		t.Errorf("question: %q", h.errs())
	}
	if !strings.Contains(h.out(), "applied   write    README.md\n") ||
		!strings.Contains(h.out(), "refused   symlink  evil (the link \\x1b[2J points out of the workspace)\n") {
		t.Errorf("stdout = %q", h.out())
	}
	if !strings.Contains(h.errs(), "Error: apply refuses 1 change") ||
		!strings.Contains(h.errs(), "Hint: Sandpit never applies a refused change. To remove it from the diff, run: sandpit apply box --discard PATH") {
		t.Errorf("stderr = %q", h.errs())
	}
	// Only a refused change is left: nothing to ask.
	h.mustRun(1, "apply", "box")
	if strings.Contains(h.errs(), "[y/N]") {
		t.Errorf("apply asked: %q", h.errs())
	}
}

// TestApplyDiscard checks --discard: the question, the request and the
// summary, and that --overwrite does not go with it.
func TestApplyDiscard(t *testing.T) {
	h, _ := newReviewHarness(t)
	h.mustRun(125, "apply", "box", "--discard", "--overwrite")
	for _, args := range [][]string{
		{"--discard", "--merge"}, {"--discard", "--conflict-markers"}, {"--discard", "--skip-conflicts"},
		{"--overwrite", "--merge"}, {"--overwrite", "--conflict-markers"}, {"--overwrite", "--skip-conflicts"},
	} {
		h.mustRun(125, append([]string{"apply", "box"}, args...)...)
		if !strings.Contains(h.errs(), "Run 'sandpit apply --help'") {
			t.Errorf("%v: stderr = %q", args, h.errs())
		}
	}
	h.mustRun(125, "apply", "box", "--discard")
	if !strings.Contains(h.errs(), "Hint: Run: sandpit apply box --discard -f") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.term.isTerm = true
	h.stdin = strings.NewReader("yes\n")
	h.mustRun(0, "apply", "box", "--discard")
	if !strings.Contains(h.errs(), "Discard 5 changes of sandbox box? The host workspace does not change. [y/N]") {
		t.Errorf("question: %q", h.errs())
	}
	req := lastApply(t, h)
	if req.Discard == nil || !*req.Discard || req.Paths == nil || len(*req.Paths) != 4 || len(*req.Expect) != 5 {
		t.Errorf("request = %+v", req)
	}
	if !strings.HasPrefix(h.out(), "applied   discard  README.md\n") ||
		!strings.Contains(h.errs(), "Discarded 5 changes. The next start of sandbox box removes them from the sandbox.") {
		t.Errorf("stdout %q, stderr %q", h.out(), h.errs())
	}
}

// TestApplyJSON checks --format json, also with exit code 1.
func TestApplyJSON(t *testing.T) {
	h, _ := newReviewHarness(t)
	h.mustRun(0, "apply", "box", "src", "--format", "json")
	var res api.ReviewApplyResult
	if err := json.Unmarshal([]byte(h.out()), &res); err != nil || res.Applied != 2 || len(res.Items) != 2 {
		t.Fatalf("json: %v %+v", err, res)
	}
	if h.errs() != "" {
		t.Errorf("stderr = %q", h.errs())
	}
	changes := reviewChanges()
	changes[2].Conflict = ptr("the host has a new file at this path")
	setChanges(h, changes...)
	h.mustRun(1, "apply", "box", "-f", "--format", "json")
	res = api.ReviewApplyResult{}
	if err := json.Unmarshal([]byte(h.out()), &res); err != nil || res.Conflicts != 1 || res.Applied != 0 {
		t.Fatalf("json: %v %+v", err, res)
	}
}

// TestApplySummaryCheckpoint checks the text about the checkpoint from before
// the apply.
func TestApplySummaryCheckpoint(t *testing.T) {
	const undo = "To undo the apply, run: sandpit checkpoint restore box cp-00000001\n"
	for _, c := range []struct {
		checkpoint, warning string
		quiet               bool
		want                string
	}{
		{"", "", false, "Applied 1 change to /w.\n"},
		{"cp-00000001", "", false, "Applied 1 change to /w.\nThe workspace from before the apply is checkpoint cp-00000001. " + undo},
		{"cp-00000001", "A restore does not undo a.\x1b[2J", false, undo + "Warning: A restore does not undo a.\\x1b[2J\n"},
		{"", "There is no checkpoint.", true, "Warning: There is no checkpoint.\n"},
	} {
		var b strings.Builder
		a := &app{errOut: &b, quiet: c.quiet}
		a.applySummary(&api.ReviewApplyResult{Applied: 1, Checkpoint: &c.checkpoint, CheckpointWarning: &c.warning}, "box", "/w", &applyFlags{})
		if got := b.String(); !strings.HasSuffix(got, c.want) || strings.Contains(got, "\x1b") {
			t.Errorf("%+v: %q", c, got)
		}
	}
}

// TestApplyInteractive checks -i: y, n, d and q, a refused change, and the
// rule for a folder with changes in it.
func TestApplyInteractive(t *testing.T) {
	h, _ := newReviewHarness(t)
	h.mustRun(125, "apply", "box", "-i")
	if !strings.Contains(h.errs(), "Error: --interactive needs a terminal to ask questions") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.term.isTerm = true
	h.mustRun(125, "apply", "box", "-i", "--no-input")
	if numApplies(h) != 0 {
		t.Fatal("apply -i with no terminal sent a request")
	}

	changes := reviewChanges()
	changes = append(changes, api.ReviewChange{Path: "evil", Kind: api.ReviewChangeKindAdded,
		New: &api.ReviewSide{Type: api.ReviewSideTypeSymlink, Link: ptr("/etc")}, Refused: ptr("the link points out of the workspace")})
	setChanges(h, changes...)
	// README.md: help, then the patch, then yes. bin/tool: no.
	// old.txt: yes. src/main.go: yes. src is a folder with a change in
	// it, so apply asks nothing about it, and accepts it with
	// src/main.go.
	h.stdin = strings.NewReader("?\nd\ny\nn\nyes\ny\n")
	h.mustRun(0, "apply", "box", "-i")
	req := lastApply(t, h)
	if req.Paths == nil || !reflect.DeepEqual(*req.Paths, []string{"README.md", "old.txt", "src"}) || req.Expect == nil || len(*req.Expect) != 4 {
		t.Fatalf("request = %+v", req)
	}
	errs := h.errs()
	for _, want := range []string{
		"Apply M README.md? [y,n,d,q,?] ",
		"d: show the patch of this change\n",
		"Apply A bin/tool (notes: executable)? [y,n,d,q,?] ",
		"Apply D old.txt? [y,n,d,q,?] ",
		"Apply A src/main.go? [y,n,d,q,?] ",
		"Apply refuses A evil (the link points out of the workspace).\n",
	} {
		if !strings.Contains(errs, want) {
			t.Errorf("stderr has no %q:\n%s", want, errs)
		}
	}
	if strings.Contains(errs, "Apply A src?") {
		t.Errorf("apply asked about the folder src:\n%s", errs)
	}
	// d shows the patch of README.md only, escaped, before the result.
	out := h.out()
	if !strings.HasPrefix(out, colorMeta+"diff --git a/README.md b/README.md") || strings.Contains(out, "a/old.txt") || len(rawControls(out)) > 0 {
		t.Errorf("stdout = %q", out)
	}
	// The patch request names the digests of the diff that the user saw,
	// the same digests as the apply, so that the daemon shows only the
	// content that the apply writes.
	if n := len(h.srv.RequestsTo("GET", "/v1/sandboxes/box/diff/patch")); n != 0 {
		t.Errorf("%d GET patch requests, want none", n)
	}
	preqs := h.srv.RequestsTo("POST", "/v1/sandboxes/box/diff/patch")
	if len(preqs) != 1 {
		t.Fatalf("%d POST patch requests, want 1", len(preqs))
	}
	var pbody api.ReviewPatch
	if err := json.Unmarshal(preqs[0].Body, &pbody); err != nil {
		t.Fatal(err)
	}
	wantSeen := []api.ReviewExpect{{Path: "README.md", OldDigest: ptr("sha256:aa"), NewDigest: ptr("sha256:bb")}}
	if pbody.Paths == nil || !reflect.DeepEqual(*pbody.Paths, []string{"README.md"}) || pbody.Expect == nil || !reflect.DeepEqual(*pbody.Expect, wantSeen) {
		t.Errorf("patch body = %s", preqs[0].Body)
	}
	if !slices.ContainsFunc(*req.Expect, func(e api.ReviewExpect) bool { return reflect.DeepEqual(e, wantSeen[0]) }) {
		t.Errorf("the apply has other digests than the patch: %+v", *req.Expect)
	}

	// No to src/main.go: the folder src is not accepted. q stops.
	setChanges(h, changes...)
	h.stdin = strings.NewReader("n\nn\nn\nn\n")
	h.mustRun(0, "apply", "box", "-i")
	if n := numApplies(h); n != 1 {
		t.Errorf("%d applies after no to all, want 1", n)
	}
	if !strings.Contains(h.errs(), "You accepted no changes. Apply wrote nothing.") || h.out() != "" {
		t.Errorf("stdout %q, stderr %q", h.out(), h.errs())
	}
	h.stdin = strings.NewReader("y\nq\n")
	h.mustRun(0, "apply", "box", "-i", "--discard")
	req = lastApply(t, h)
	if req.Discard == nil || !*req.Discard || !reflect.DeepEqual(*req.Paths, []string{"README.md"}) {
		t.Errorf("discard request = %+v", req)
	}
	if !strings.Contains(h.errs(), "Discard M README.md? [y,n,d,q,?] ") {
		t.Errorf("stderr = %q", h.errs())
	}
	// The end of the input stops the questions.
	h.stdin = strings.NewReader("")
	h.mustRun(0, "apply", "box", "-i")
}

// TestApplyInteractiveFolder checks that a folder with changes in it is
// accepted when the user accepts all of them, also in a folder in a
// folder.
func TestApplyInteractiveFolder(t *testing.T) {
	h, _ := newReviewHarness(t)
	dir := func(p string) api.ReviewChange {
		return api.ReviewChange{Path: p, Kind: api.ReviewChangeKindDeleted, Old: &api.ReviewSide{Type: api.ReviewSideTypeDir}}
	}
	file := func(p string) api.ReviewChange {
		return api.ReviewChange{Path: p, Kind: api.ReviewChangeKindDeleted, Old: fileSide(1)}
	}
	setChanges(h, dir("a"), dir("a/b"), file("a/b/c"), file("a/d"), file("z"))
	h.term.isTerm = true
	h.stdin = strings.NewReader("y\ny\nn\n")
	h.mustRun(0, "apply", "box", "-i")
	req := lastApply(t, h)
	if !reflect.DeepEqual(*req.Paths, []string{"a"}) || len(*req.Expect) != 4 {
		t.Errorf("paths = %v, expect = %+v", *req.Paths, *req.Expect)
	}
	setChanges(h, dir("a"), dir("a/b"), file("a/b/c"), file("a/d"), file("z"))
	h.stdin = strings.NewReader("y\nn\ny\n")
	h.mustRun(0, "apply", "box", "-i")
	req = lastApply(t, h)
	if !reflect.DeepEqual(*req.Paths, []string{"a/b", "z"}) || len(*req.Expect) != 3 {
		t.Errorf("paths = %v, expect = %+v", *req.Paths, *req.Expect)
	}
}

// TestApplySeenTooLarge checks that apply sends no digests when the list
// is larger than the limit of the daemon, and warns.
func TestApplySeenTooLarge(t *testing.T) {
	h := newHarness(t)
	a := newApp(h.deps())
	long := strings.Repeat("x", 200)
	var changes []api.ReviewChange
	for i := 0; i < maxSeenBody/len(long)+1; i++ {
		changes = append(changes, api.ReviewChange{Path: long})
	}
	req := api.ReviewApply{}
	a.setSeen(&req, changes, []string{"src"})
	if req.Expect != nil || req.Paths == nil || !reflect.DeepEqual(*req.Paths, []string{"src"}) {
		t.Errorf("request = %+v", req)
	}
	if !strings.Contains(h.errs(), "Warning: the list of changes is too large to send with the digests.") {
		t.Errorf("stderr = %q", h.errs())
	}
}

// TestRunCreateReviewMode checks the create body of --mode review and the
// extra mounts that review mode refuses.
func TestRunCreateReviewMode(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("proj")
	ref := h.workspace("ref")
	h.mustRun(0, "create", "claude", ws, "--mode", "review", "--mount", ref+":/ref:ro", "--shadow", "node_modules", "--worktree", "feat")
	var got api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &got)
	if got.Mode == nil || *got.Mode != api.Review || got.Mounts == nil || len(*got.Mounts) != 1 || got.Worktree == nil || got.Shadows == nil {
		t.Fatalf("body = %+v", got)
	}
	for _, args := range [][]string{
		{"create", "claude", ws, ref, "--mode", "review"},
		{"run", "claude", ws, "--mode", "review", "--mount", ref + ":/ref"},
		{"run", "claude", ws, "--mode", "review", "--mount", ref + ":/ref:rw"},
	} {
		if code := h.run(args...); code != 125 || !strings.Contains(h.errs(), "a sandbox in review mode can have only read-only extra mounts") {
			t.Errorf("%v: exit %d, stderr %q", args, code, h.errs())
		}
	}
}

// TestRunReviewHint checks the hint after the attach to a sandbox in
// review mode ends.
func TestRunReviewHint(t *testing.T) {
	h, _ := newReviewHarness(t)
	h.mustRun(0, "attach", "box")
	want := "Sandbox box has 5 changes that are not on the host. See them with: sandpit diff box. Apply them with: sandpit apply box\n"
	if !strings.Contains(h.errs(), want) {
		t.Errorf("stderr = %q", h.errs())
	}
	// No hint with no changes, and with -q.
	h.mustRun(0, "attach", "box", "-q")
	if strings.Contains(h.errs(), "sandpit apply") {
		t.Errorf("-q: stderr = %q", h.errs())
	}
	setChanges(h, reviewChanges()[:1]...)
	h.mustRun(0, "attach", "box")
	if want := "Sandbox box has 1 change that is not on the host. See it with: sandpit diff box. Apply it with: sandpit apply box\n"; !strings.Contains(h.errs(), want) {
		t.Errorf("one change: stderr = %q", h.errs())
	}
	setChanges(h)
	h.mustRun(0, "attach", "box")
	if strings.Contains(h.errs(), "sandpit apply") {
		t.Errorf("no changes: stderr = %q", h.errs())
	}
	// No hint for a sandbox in another mode.
	h.srv.AddSandbox(api.Sandbox{Name: "direct", Agent: "claude"})
	h.mustRun(0, "attach", "direct")
	if strings.Contains(h.errs(), "review") || len(h.srv.RequestsTo("GET", "/v1/sandboxes/direct/diff")) != 0 {
		t.Errorf("direct: stderr = %q", h.errs())
	}
	// A diff that fails gives the hint with no count.
	h.srv.SetReview("box", api.ReviewDiff{Changes: reviewChanges()}, reviewPatch)
	h.srv.Lock()
	for _, sb := range h.srv.Sandboxes {
		if sb.Name == "box" {
			sb.Mode = api.Direct
		}
	}
	h.srv.Unlock()
	a := newApp(h.deps())
	c, err := a.client()
	if err != nil {
		t.Fatal(err)
	}
	a.reviewHint(t.Context(), c, "box")
	if !strings.Contains(h.errs(), "Sandbox box is in review mode. See its changes with: sandpit diff box. Apply them with: sandpit apply box\n") {
		t.Errorf("stderr = %q", h.errs())
	}
}

// TestInspectReview checks the review rows of inspect.
func TestInspectReview(t *testing.T) {
	h, ws := newReviewHarness(t)
	h.mustRun(0, "inspect", "box")
	for _, want := range []string{
		"Mount:", ws + " -> " + ws + " (review)",
		"Review:", "no check of the changes yet (see them with: sandpit diff box)",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("inspect has no %q:\n%s", want, h.out())
		}
	}
	h.mustRun(0, "diff", "box", "-q")
	h.mustRun(0, "apply", "box", "src")
	h.mustRun(0, "inspect", "box")
	if !strings.Contains(h.out(), "3 changes not applied (checked ") || !strings.Contains(h.out(), ", last apply ") {
		t.Errorf("inspect:\n%s", h.out())
	}
	when := time.Date(2020, 1, 2, 3, 4, 0, 0, time.Local)
	if got := reviewText("box", &api.ReviewInfo{Pending: 1, CheckedAt: &when}); got != "1 change not applied (checked 2020-01-02 03:04)" {
		t.Errorf("reviewText = %q", got)
	}
	if got := reviewText("box", &api.ReviewInfo{Unchecked: ptr(true), CheckedAt: &when}); got != "0 changes not applied (checked 2020-01-02 03:04; there can be more now)" {
		t.Errorf("reviewText = %q", got)
	}
}

// TestRmAsksForPendingChanges checks that rm and prune ask before they
// remove a sandbox with changes that are not applied.
func TestRmAsksForPendingChanges(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("proj")
	add := func(name string, state api.SandboxState, pending int) {
		h.srv.AddSandbox(api.Sandbox{Id: "id-" + name, Name: name, Agent: "claude", Mode: api.Review, Workspace: &ws, State: state, Review: &api.ReviewInfo{Pending: pending}})
	}
	add("a", api.SandboxStateStopped, 3)
	add("b", api.SandboxStateStopped, 0)
	add("c", api.SandboxStateRunning, 2)
	h.mustRun(125, "rm", "a")
	if !strings.Contains(h.errs(), "Error: this command needs a confirmation") || !strings.Contains(h.errs(), "Hint: Run: sandpit rm -f a") {
		t.Errorf("stderr = %q", h.errs())
	}
	if len(h.srv.RequestsTo("DELETE", "/v1/sandboxes/a")) != 0 {
		t.Fatal("rm removed a with no confirmation")
	}
	h.mustRun(0, "rm", "b")
	// A running sandbox: the daemon refuses, so rm asks nothing.
	h.term.isTerm = true
	h.mustRun(125, "rm", "c")
	if strings.Contains(h.errs(), "[y/N]") || !strings.Contains(h.errs(), "sandbox c is running") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.stdin = strings.NewReader("n\n")
	h.mustRun(1, "rm", "a")
	if !strings.Contains(h.errs(), "Sandbox a has 3 changes that you did not apply. Remove it and lose them? [y/N]") {
		t.Errorf("stderr = %q", h.errs())
	}
	add("d", api.SandboxStateStopped, 1)
	h.stdin = strings.NewReader("n\n")
	h.mustRun(1, "prune")
	if !strings.Contains(h.errs(), "Remove 2 stopped sandboxes and their disks (a, d), and lose 4 changes of review mode that you did not apply (a: 3, d: 1)? [y/N]") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.mustRun(0, "rm", "-f", "a", "c")
	if h.out() != "a\nc\n" {
		t.Errorf("rm -f output = %q", h.out())
	}
}

// TestRemoveUncountedChanges checks that rm, prune and reset ask about a
// sandbox in review mode whose changes the daemon did not count.
func TestRemoveUncountedChanges(t *testing.T) {
	h := newHarness(t)
	h.term.isTerm = true
	ws := h.workspace("proj")
	add := func(name string, state api.SandboxState, pending int, unchecked bool) {
		h.srv.AddSandbox(api.Sandbox{Id: "id-" + name, Name: name, Agent: "claude", Mode: api.Review, Workspace: &ws, State: state,
			Review: &api.ReviewInfo{Pending: pending, Unchecked: &unchecked}})
	}
	no := func(want string, args ...string) {
		t.Helper()
		h.stdin = strings.NewReader("n\n")
		h.mustRun(1, args...)
		if !strings.Contains(h.errs(), want) {
			t.Errorf("%q: stderr %q, want %q", args, h.errs(), want)
		}
	}
	add("a", api.SandboxStateStopped, 0, true)
	add("b", api.SandboxStateStopped, 2, true)
	add("c", api.SandboxStateStopped, 1, false)
	add("d", api.SandboxStateRunning, 4, true)
	add("e", api.SandboxStateStopped, 0, false)
	no("Sandpit did not count the changes of sandbox a, so it can have changes that you did not apply. Remove it and lose them? [y/N]", "rm", "a")
	no("Sandbox b had 2 changes that you did not apply at the last check, and it can have more. Remove it and lose them? [y/N]", "rm", "b")
	no("Remove 4 stopped sandboxes and their disks (a, b, c, e), and lose changes of review mode that you did not apply (a: not checked, b: 2 or more, c: 1)? [y/N]", "prune")
	h.srv.AddSandbox(cloneSandbox("f", func(c *api.CloneInfo) { c.UncommittedFiles = ptr(3) }))
	no("These sandboxes in clone mode have work that is lost with their disks (f: 3 files that are not committed). "+
		"Remove all 6 sandboxes and their disks, lose changes of review mode that you did not apply (a: not checked, b: 2 or more, c: 1, d: 4 or more), "+
		"reset the policy, empty the registry mirror and remove the package caches? The conversations of the agents stay in the history. [y/N]", "reset")
	h.mustRun(0, "ls", "-a")
	if n := strings.Count(h.out(), "not checked"); n != 1 {
		t.Errorf("ls:\n%s", h.out())
	}
	// A fork that did not start had no stop.
	h.srv.AddSandbox(api.Sandbox{Id: "id-g", Name: "g", Agent: "claude", Mode: api.Review, Workspace: &ws, State: api.SandboxStateStopped,
		ForkedFrom: &api.ForkSource{Id: "id-c", Name: "c"}, Review: &api.ReviewInfo{Unchecked: ptr(true)}})
	no("Sandpit did not count the changes of sandbox g, so it can have changes that you did not apply. Remove it and lose them? [y/N]", "rm", "g")
	if strings.Contains(h.errs(), "stop") {
		t.Errorf("the question names a stop: %q", h.errs())
	}
	h.mustRun(0, "rm", "-f", "g")
	h.mustRun(0, "rm", "e")
	h.mustRun(0, "rm", "-f", "a", "b", "c", "d", "f")
	no("Remove all 0 sandboxes and their disks, reset the policy, empty the registry mirror and remove the package caches? The conversations of the agents stay in the history. [y/N]", "reset")
}
