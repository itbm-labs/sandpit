package winsec

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCurrentUserSID(t *testing.T) {
	sid, err := CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sid, "S-1-") {
		t.Fatalf("SID %q", sid)
	}
	info, err := TokenInfo(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if info.SID != sid {
		t.Errorf("token SID %q, want %q", info.SID, sid)
	}
	// A test runs with a normal token of its user.
	if err := info.CheckSameUser(sid); err != nil {
		t.Errorf("own token: %v (%+v)", err, info)
	}
	if _, err := TokenInfo(0); err == nil {
		t.Error("TokenInfo(0) passed")
	}
}

func TestProtectDir(t *testing.T) {
	sid, err := CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "run")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ProtectDir(dir, sid); err != nil {
		t.Fatal(err)
	}
	s, err := FileSecurity(dir)
	if err != nil {
		t.Fatal(err)
	}
	if s.Owner != sid || s.NullDACL || s.Attributes&AttributeDirectory == 0 || s.Attributes&AttributeReparsePoint != 0 {
		t.Fatalf("security %+v", s)
	}
	if w := s.Writers(sid); len(w) != 0 {
		t.Errorf("other writers %q", w)
	}
	var sids []string
	for _, a := range s.ACEs {
		if a.Flags&FlagInherited != 0 {
			t.Errorf("inherited entry %+v in a protected list", a)
		}
		sids = append(sids, a.SID)
	}
	slices.Sort(sids)
	want := []string{SIDLocalSystem, sid}
	slices.Sort(want)
	if !slices.Equal(sids, want) {
		t.Errorf("entries for %q, want %q", sids, want)
	}
	// A new file takes the owner-only entries.
	f := filepath.Join(dir, "f")
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fs, err := FileSecurity(f)
	if err != nil {
		t.Fatal(err)
	}
	if w := fs.Writers(sid); len(w) != 0 {
		t.Errorf("other writers of a new file %q", w)
	}
	if err := ProtectDir(f, sid); err == nil {
		t.Error("ProtectDir of a file passed")
	}
	// A link is refused, also a link to a good folder.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Skipf("cannot make a symbolic link: %v", err)
	}
	if err := ProtectDir(link, sid); err == nil {
		t.Error("ProtectDir of a link passed")
	}
	ls, err := FileSecurity(link)
	if err != nil {
		t.Fatal(err)
	}
	if ls.Attributes&AttributeReparsePoint == 0 {
		t.Errorf("link attributes %#x", ls.Attributes)
	}
}

func TestMakeDir(t *testing.T) {
	sid, err := CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "run")
	if err := MakeDir(dir, sid); err != nil {
		t.Fatal(err)
	}
	s, err := FileSecurity(dir)
	if err != nil {
		t.Fatal(err)
	}
	// The owner is the user also when the test has an elevated token, for
	// which Windows takes the group Administrators by default.
	if s.Owner != sid || s.PrivateDirProblem(sid) != "" || len(s.ACEs) != 2 {
		t.Errorf("security %+v", s)
	}
	for _, a := range s.ACEs {
		if a.Flags&FlagInherited != 0 || a.SID != sid && a.SID != SIDLocalSystem {
			t.Errorf("entry %+v", a)
		}
	}
	// The process can use the folder.
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o600); err != nil {
		t.Error(err)
	}
	if err := MakeDir(dir, sid); !errors.Is(err, os.ErrExist) {
		t.Errorf("a folder that exists: %v", err)
	}
	if err := MakeDir(filepath.Join(dir, "none", "x"), sid); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("no parent: %v", err)
	}
}

func TestOpenShared(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.log")
	if err := os.WriteFile(p, []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := OpenShared(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := os.Rename(p, p+".1"); err != nil {
		t.Errorf("rename an open file: %v", err)
	}
	b := make([]byte, 8)
	if n, err := f.Read(b); err != nil || string(b[:n]) != "one" {
		t.Errorf("read %q, %v", b[:n], err)
	}
	if _, err := OpenShared(p); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a missing file: %v", err)
	}
}

func TestLockFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	a, err := OpenLockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := LockFile(a, false); err != nil {
		t.Fatal(err)
	}
	if _, err := a.WriteAt([]byte("1234\n"), 0); err != nil {
		t.Fatal(err)
	}
	b, err := OpenLockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if err := LockFile(b, false); !errors.Is(err, ErrLocked) {
		t.Fatalf("second lock: %v", err)
	}
	// The lock does not cover the content.
	buf := make([]byte, 16)
	if n, _ := b.ReadAt(buf, 0); string(buf[:n]) != "1234\n" {
		t.Errorf("content %q", buf[:n])
	}
	if err := UnlockFile(a); err != nil {
		t.Fatal(err)
	}
	if err := LockFile(b, true); err != nil {
		t.Fatalf("lock after the unlock: %v", err)
	}
	if _, err := OpenLockFile(filepath.Dir(path)); err == nil {
		t.Error("OpenLockFile of a folder passed")
	}
	// A daemon that stops removes its PID file while the file is open
	// and locked.
	if err := os.Remove(path); err != nil {
		t.Errorf("remove a locked file: %v", err)
	}
}

func TestProcess(t *testing.T) {
	if !ProcessAlive(os.Getpid()) {
		t.Error("this process does not run")
	}
	if ProcessAlive(0) || ProcessAlive(-1) {
		t.Error("a bad process ID runs")
	}
	img, err := ProcessImage(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(filepath.Base(img), filepath.Base(exe)) {
		t.Errorf("image %q, executable %q", img, exe)
	}
	// TerminateProgram refuses this process: its program is not sandpitd.
	if err := TerminateProgram(os.Getpid(), "sandpitd"); err == nil || !strings.Contains(err.Error(), "not sandpitd") {
		t.Errorf("TerminateProgram: %v", err)
	}
}
