package workspace

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWindowsLinkCount(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "f")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n := pathLinkCount(f, nil); n != 1 {
		t.Errorf("links of a new file: %d", n)
	}
	if err := os.Link(f, filepath.Join(dir, "g")); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	if n := pathLinkCount(f, nil); n != 2 {
		t.Errorf("links after os.Link: %d", n)
	}
}

func TestWindowsFileID(t *testing.T) {
	dir := t.TempDir()
	other := t.TempDir()
	a, ok := pathFileID(dir, nil)
	if !ok {
		t.Fatal("no file ID")
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if b, ok := rootFileID(r, nil); !ok || b != a {
		t.Errorf("root ID %v, %v; path ID %v", b, ok, a)
	}
	if c, ok := pathFileID(other, nil); !ok || c == a {
		t.Errorf("ID of another folder %v, %v; first folder %v", c, ok, a)
	}
	if _, ok := deviceOf(dir); !ok {
		t.Error("no volume serial number")
	}
}

func TestUNCStorage(t *testing.T) {
	for _, c := range []struct {
		p, want string
		ok      bool
	}{
		{`\\server\share\x`, "network", true},
		{`//server/share/x`, "network", true},
		{`\\?\UNC\server\share`, "network", true},
		{`\\wsl.localhost\Ubuntu\home`, "WSL (9P)", true},
		{`\\wsl$\Ubuntu`, "WSL (9P)", true},
		{`\\?\C:\x`, "", false},
		{`\\.\pipe\x`, "", false},
		{`C:\Users\x`, "", false},
		{`\\`, "", false},
	} {
		got, ok := uncStorage(c.p)
		if got != c.want || ok != c.ok {
			t.Errorf("uncStorage(%q) = %q, %v; want %q, %v", c.p, got, ok, c.want, c.ok)
		}
	}
}

func TestNetworkFSLocal(t *testing.T) {
	if name, ok := networkFS(t.TempDir()); ok {
		t.Errorf("a local temporary folder is on %s storage", name)
	}
}
