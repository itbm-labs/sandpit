package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// shortPath returns the path p with short names (8.3). It skips the test
// when the volume has no short names.
func shortPath(t *testing.T, p string) string {
	t.Helper()
	in, err := windows.UTF16PtrFromString(p)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]uint16, maxLongPath)
	n, err := windows.GetShortPathName(in, &buf[0], uint32(len(buf)))
	if err != nil {
		t.Fatal(err)
	}
	s := windows.UTF16ToString(buf[:n])
	if !strings.Contains(filepath.Base(s), "~") {
		t.Skipf("the volume has no short names: %s", s)
	}
	return s
}

// TestWindowsShortSkillStore checks that a skill store with a short name in
// its path is allowed, and that a junction is refused by its long name and
// by its short name.
func TestWindowsShortSkillStore(t *testing.T) {
	te := newTestEnv(t)
	base := realTempDir(t)
	store := filepath.Join(base, "a long skill store")
	if err := os.MkdirAll(filepath.Join(store, "review"), 0o755); err != nil {
		t.Fatal(err)
	}
	short := shortPath(t, store)
	if got := longHostPath(short); !sameHostPath(got, store) {
		t.Errorf("longHostPath(%q) = %q, want %q", short, got, store)
	}
	got, err := te.mi.readSkillStore("sb", short)
	if err != nil || !got["review"] {
		t.Errorf("a short name: %v, %v", got, err)
	}

	link := filepath.Join(base, "a long junction name")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, store).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v: %s", err, out)
	}
	for _, p := range []string{link, shortPath(t, link)} {
		got, err := te.mi.readSkillStore("sb", p)
		if got != nil {
			t.Errorf("%s: names %v", p, got)
		}
		wantSandboxError(t, err, CodeForbidden, ReasonKitInvalid)
	}
	missing := filepath.Join(base, "missing")
	if got := longHostPath(missing); got != missing {
		t.Errorf("longHostPath(%q) = %q", missing, got)
	}
}
