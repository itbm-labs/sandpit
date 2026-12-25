package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// TestWindowsMountPaths checks the paths that the CLI makes for the local
// daemon: SRC keeps its drive, and the sandbox sees the folder at the path
// of Git Bash.
func TestWindowsMountPaths(t *testing.T) {
	h := newHarness(t)
	a := newApp(h.deps())
	cmd := &cobra.Command{}
	for _, tc := range []struct {
		in, src, dst string
		ro           bool
	}{
		{`C:\src\ref:/ref:ro`, `C:\src\ref`, "/ref", true},
		{`C:/src/ref:/ref`, `C:\src\ref`, "/ref", false},
		{`C:\src\ref`, `C:\src\ref`, "/c/src/ref", false},
		{`D:\src\ref:ro`, `D:\src\ref`, "/d/src/ref", true},
	} {
		m, err := a.parseMount(cmd, tc.in)
		if err != nil || m.Source != tc.src || m.Destination != tc.dst || (m.ReadOnly != nil) != tc.ro {
			t.Errorf("%s: %+v, %v", tc.in, m, err)
		}
	}
	if _, err := a.parseMount(cmd, `\\server\share`); err == nil || !strings.Contains(err.Error(), "SRC:DST") {
		t.Errorf("network share with no DST: %v", err)
	}
}

// TestWindowsReviewPaths checks the PATHs of diff: an absolute path becomes
// the path that the sandbox sees, and a relative path starts at the current
// folder in the workspace.
func TestWindowsReviewPaths(t *testing.T) {
	h, ws := newReviewHarness(t)
	if err := os.MkdirAll(filepath.Join(ws, "src", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.wd = filepath.Join(ws, "src")
	h.mustRun(0, "diff", "box", "--name-only", filepath.Join(ws, "app", "x.txt"), `sub\y.txt`)
	want := []string{"/" + strings.ToLower(ws[:1]) + filepath.ToSlash(ws[2:]) + "/app/x.txt", "src/sub/y.txt"}
	if got := queryOf(t, h, "GET", "/v1/sandboxes/box/diff")["path"]; !slices.Equal(got, want) {
		t.Errorf("the paths %q, want %q", got, want)
	}
}

// TestWindowsAbsPath checks the paths that are not absolute, and that do not
// start at the current folder.
func TestWindowsAbsPath(t *testing.T) {
	h := newHarness(t)
	h.wd = `D:\work`
	h.env["HOME"] = `C:\Users\me`
	a := newApp(h.deps())
	for in, want := range map[string]string{
		`\src\app`: `D:\src\app`, "/src/app": `D:\src\app`, "/": `D:\`, `src\app`: `D:\work\src\app`, "C:/src/": `C:\src`,
		`~\src`: `C:\Users\me\src`, "~/src": `C:\Users\me\src`, "~": `C:\Users\me`, "~src": `D:\work\~src`,
	} {
		if got, err := a.absPath(in); err != nil || got != want {
			t.Errorf("absPath(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
	if got, err := a.absPath("Q:x"); err != nil || !strings.HasPrefix(got, `Q:\`) {
		t.Errorf("absPath of a folder of a drive = %q, %v", got, err)
	}
}

// TestWindowsFollowLog checks that "daemon logs -f" does not stop the
// rotation of the log.
func TestWindowsFollowLog(t *testing.T) {
	log := filepath.Join(t.TempDir(), "x.log")
	if err := os.WriteFile(log, []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := openShared(log)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := os.Rename(log, log+".1"); err != nil {
		t.Fatalf("rename an open log: %v", err)
	}
	if err := os.WriteFile(log, []byte("two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 8)
	if n, err := f.Read(b); err != nil || string(b[:n]) != "one\n" {
		t.Errorf("read %q, %v", b[:n], err)
	}
}
