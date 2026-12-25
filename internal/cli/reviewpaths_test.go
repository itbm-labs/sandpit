package cli

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

// absInAPI returns the absolute host path p as diff and apply send it.
func absInAPI(t *testing.T, p string) string {
	t.Helper()
	got, err := guestPath(p)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// A relative PATH starts at the current folder when that is in the workspace.
func TestReviewPathsRelative(t *testing.T) {
	h, ws := newReviewHarness(t)
	for _, d := range []string{"src/deep", "other"} {
		if err := os.MkdirAll(filepath.Join(ws, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	outside := t.TempDir()
	old := filepath.Join(ws, "old.txt")
	link, inLink := filepath.Join(outside, "link"), filepath.Join(ws, "to-src")
	if runtime.GOOS != "windows" {
		if err := errors.Join(os.Symlink(ws, link), os.Symlink("src", inLink)); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		wd   string
		args []string
		want []string
	}{
		{ws, []string{"src/main.go", "."}, []string{"src/main.go", "."}},
		{filepath.Join(ws, "src"), []string{"main.go", "./deep/", "../README.md", ".", old}, []string{"src/main.go", "src/deep", "README.md", "src", absInAPI(t, old)}},
		{filepath.Join(ws, "src", "deep"), []string{"../.."}, []string{"."}},
		{outside, []string{"src/main.go"}, []string{"src/main.go"}},
		{filepath.Join(ws, "gone"), []string{"a"}, []string{"gone/a"}},
		{filepath.Join(link, "src"), []string{"main.go"}, []string{"src/main.go"}},
		{inLink, []string{"main.go"}, []string{"src/main.go"}},
	} {
		if runtime.GOOS == "windows" && strings.Contains(strings.Join(append(c.args, c.wd), " "), "link") {
			continue
		}
		h.wd = c.wd
		h.mustRun(0, append([]string{"diff", "box", "--name-only"}, c.args...)...)
		if got := queryOf(t, h, "GET", "/v1/sandboxes/box/diff")["path"]; !reflect.DeepEqual(got, c.want) {
			t.Errorf("in %s: the paths %q, want %q", c.wd, got, c.want)
		}
	}
	h.wd = filepath.Join(ws, "src")
	h.mustRun(0, "apply", "box", "main.go")
	if got := lastApply(t, h).Paths; got == nil || !reflect.DeepEqual(*got, []string{"src/main.go"}) {
		t.Errorf("the paths of the apply: %v", got)
	}
	n := len(h.srv.RequestsTo("GET", "/v1/sandboxes/box/diff"))
	h.mustRun(125, "diff", "box", "../../x")
	if !strings.Contains(h.errs(), "Error: the PATH ../../x is not in the workspace "+ws) || !strings.Contains(h.errs(), "the current folder: src/ in the workspace") {
		t.Errorf("stderr %q", h.errs())
	}
	if len(h.srv.RequestsTo("GET", "/v1/sandboxes/box/diff")) != n {
		t.Error("diff sent a path that is not in the workspace")
	}
	h.mustRun(125, "diff", "nobox", "x")
	if !strings.Contains(h.errs(), "nobox") {
		t.Errorf("stderr %q", h.errs())
	}
}

// With PATHs, "no changes" names the PATHs and tells where they start.
func TestReviewNoMatch(t *testing.T) {
	h, ws := newReviewHarness(t)
	if err := os.Mkdir(filepath.Join(ws, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"diff", "box", "none.go"}, {"diff", "box", "none.go", "--stat"}} {
		h.mustRun(0, args...)
		want := "No change of sandbox box matches none.go. A relative PATH starts at the workspace " + ws + ". See all changes with: sandpit diff box --stat\n"
		if h.out() != "" || h.errs() != want {
			t.Errorf("%q: stdout %q, stderr %q, want %q", args, h.out(), h.errs(), want)
		}
	}
	h.wd = filepath.Join(ws, "src")
	h.mustRun(0, "diff", "box", "none.go", "b", "c", "d", "e")
	if want := "No change of sandbox box matches src/none.go, src/b, src/c or 2 other PATHs. A relative PATH starts at the current folder: src/ in the workspace " + ws + "."; !strings.Contains(h.errs(), want) {
		t.Errorf("stderr %q, want %q", h.errs(), want)
	}
	none := filepath.Join(ws, "none.go")
	h.mustRun(0, "diff", "box", none)
	if !strings.Contains(h.errs(), "matches "+absInAPI(t, none)+". See all changes") {
		t.Errorf("stderr %q", h.errs())
	}
	h.term.isTerm = true
	h.mustRun(0, "apply", "box", "-i", "none.go")
	if !strings.Contains(h.errs(), "No change of sandbox box matches src/none.go.") || len(h.srv.ReviewApplies("box")) != 0 {
		t.Errorf("stderr %q", h.errs())
	}
	setChanges(h)
	h.mustRun(0, "diff", "box")
	if h.errs() != "Sandbox box has no changes.\n" {
		t.Errorf("stderr %q", h.errs())
	}
}

// A review command that needs more than a second tells what it does.
func TestReviewSlow(t *testing.T) {
	oldAfter, oldEvery := slowAfter, slowEvery
	t.Cleanup(func() { slowAfter, slowEvery = oldAfter, oldEvery })
	slowAfter, slowEvery = 20*time.Millisecond, 20*time.Millisecond
	h, _ := newReviewHarness(t)
	a := newApp(h.deps())
	fail := errors.New("x")
	if err := a.slow("Reading", func() error { time.Sleep(200 * time.Millisecond); return fail }); err != fail {
		t.Errorf("slow gave %v", err)
	}
	text := h.errs()
	if !strings.HasPrefix(text, "Reading...\nReading... (") {
		t.Errorf("stderr %q", text)
	}
	time.Sleep(50 * time.Millisecond)
	if h.errs() != text {
		t.Error("a line came after the end of the work")
	}
	slowAfter = time.Hour
	h.mustRun(0, "diff", "box", "--name-only")
	if h.errs() != "" {
		t.Errorf("a fast diff wrote %q", h.errs())
	}
}
