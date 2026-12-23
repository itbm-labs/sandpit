package cli

import (
	"os"
	"path/filepath"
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
	got, err := a.reviewPaths(cmd, []string{`C:\src\app\x.txt`, `sub\y.txt`})
	if err != nil || len(got) != 2 || got[0] != "/c/src/app/x.txt" || got[1] != "sub/y.txt" {
		t.Errorf("review paths %q, %v", got, err)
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
