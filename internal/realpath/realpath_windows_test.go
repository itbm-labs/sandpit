package realpath

import (
	"errors"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func junction(t *testing.T, link, target string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v: %s", err, out)
	}
}

func TestEvalJunction(t *testing.T) {
	base, err := Eval(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(base, "A Long Real Folder")
	child := filepath.Join(real, "child")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "junction")
	junction(t, link, real)
	second := filepath.Join(base, "second")
	junction(t, second, link)
	for p, want := range map[string]string{
		real:                            real,
		link:                            real,
		filepath.Join(link, "child"):    child,
		second:                          real,
		filepath.Join(second, "child"):  child,
		strings.ToUpper(child):          child,
		child + `\..\child\`:            child,
		filepath.VolumeName(base) + `\`: filepath.VolumeName(base) + `\`,
		`\\?\` + real:                   real,
		`\\?\` + link:                   real,
		`\\.\` + link + `\child`:        child,
	} {
		if got, err := Eval(p); err != nil || got != want {
			t.Errorf("Eval(%q) = %q, %v, want %q", p, got, err, want)
		}
	}
	// The fallback for a volume without a final path gives the same.
	for _, p := range []string{real, link, second, filepath.Join(second, "child")} {
		want, _ := Eval(p)
		if got, err := walk(p); err != nil || got != want {
			t.Errorf("walk(%q) = %q, %v, want %q", p, got, err, want)
		}
	}
	// A junction to a missing folder, and a missing file.
	gone := filepath.Join(base, "gone")
	if err := os.Mkdir(gone, 0o755); err != nil {
		t.Fatal(err)
	}
	dead := filepath.Join(base, "dead")
	junction(t, dead, gone)
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{dead, filepath.Join(link, "missing")} {
		if got, err := Eval(p); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Eval(%q) = %q, %v, want fs.ErrNotExist", p, got, err)
		}
	}
}

func TestEvalShortName(t *testing.T) {
	base, err := Eval(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	long := filepath.Join(base, "a long folder name")
	if err := os.Mkdir(long, 0o755); err != nil {
		t.Fatal(err)
	}
	in, err := windows.UTF16PtrFromString(long)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]uint16, windows.MAX_PATH)
	if _, err := windows.GetShortPathName(in, &buf[0], uint32(len(buf))); err != nil {
		t.Fatal(err)
	}
	if got, err := Eval(windows.UTF16ToString(buf)); err != nil || got != long {
		t.Errorf("Eval = %q, %v, want %q", got, err, long)
	}
}

// TestEvalUnixSocket checks that a Unix socket, which is a reparse point,
// keeps its name, also below a junction.
func TestEvalUnixSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "rp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if dir, err = Eval(dir); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(dir, "r")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "l")
	junction(t, link, real)
	sock := filepath.Join(real, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	for _, p := range []string{sock, filepath.Join(link, "s")} {
		if got, err := Eval(p); err != nil || got != sock {
			t.Errorf("Eval(%q) = %q, %v, want %q", p, got, err, sock)
		}
	}
}

// TestEvalSubst checks that a drive of subst gives the folder behind it.
func TestEvalSubst(t *testing.T) {
	base, err := Eval(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(base, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for d := 'Z'; d > 'G'; d-- {
		drive := string(d) + ":"
		if _, err := os.Stat(drive + `\`); err == nil {
			continue
		}
		if out, err := exec.Command("subst", drive, base).CombinedOutput(); err != nil {
			t.Skipf("subst: %v: %s", err, out)
		}
		t.Cleanup(func() { _ = exec.Command("subst", drive, "/D").Run() })
		for p, want := range map[string]string{drive + `\sub`: filepath.Join(base, "sub"), drive + `\`: base} {
			if got, err := Eval(p); err != nil || got != want {
				t.Errorf("Eval(%q) = %q, %v, want %q", p, got, err, want)
			}
		}
		return
	}
	t.Skip("no free drive letter")
}
