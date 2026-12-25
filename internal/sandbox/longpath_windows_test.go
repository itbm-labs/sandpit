package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/realpath"
)

// shortPath returns the path p with short names (8.3). It skips the test
// when the volume has no short names.
func shortPath(t *testing.T, p string) string {
	t.Helper()
	in, err := windows.UTF16PtrFromString(p)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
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
	if got := realpath.Long(short); !sameHostPath(got, store) {
		t.Errorf("realpath.Long(%q) = %q, want %q", short, got, store)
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
	if got := realpath.Long(missing); got != missing {
		t.Errorf("realpath.Long(%q) = %q", missing, got)
	}
}

// TestWindowsProtectedMount checks that no form of a path to a Sandpit
// folder passes as a mount source.
func TestWindowsProtectedMount(t *testing.T) {
	te := newTestEnv(t)
	base := realTempDir(t)
	secret := filepath.Join(base, "sandpit data")
	if err := os.Mkdir(secret, 0o755); err != nil {
		t.Fatal(err)
	}
	te.mi.protected = append(te.mi.protected, secret)
	link := filepath.Join(base, "innocent")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, secret).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v: %s", err, out)
	}
	unc := `\\localhost\` + strings.Replace(secret, ":", "$", 1)
	for _, p := range []string{secret, link, `\\?\` + secret, `\\?\` + link, strings.ToUpper(secret), shortPath(t, secret), unc} {
		if _, err := os.Stat(p); err != nil {
			t.Logf("skip %s: %v", p, err)
			continue
		}
		_, err := te.mi.checkMounts([]backend.Mount{{Source: p, Destination: "/data"}}, "/home/agent")
		if err == nil || err.Code != CodeForbidden {
			t.Errorf("%s: error %v, want %s", p, err, CodeForbidden)
		}
	}
	ok := filepath.Join(base, "ok")
	if err := os.Mkdir(ok, 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := te.mi.checkMounts([]backend.Mount{{Source: `\\?\` + ok, Destination: "/data"}}, "/home/agent")
	if err != nil || len(got) != 1 || got[0].Source != ok {
		t.Errorf("a good folder: %+v, %v", got, err)
	}
}
