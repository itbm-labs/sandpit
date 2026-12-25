package paths

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

func TestDefaultWindows(t *testing.T) {
	for _, v := range []string{"SANDPIT_CONFIG_DIR", "SANDPIT_DATA_DIR", "SANDPIT_STATE_DIR", "SANDPIT_RUNTIME_DIR"} {
		t.Setenv(v, "")
	}
	t.Setenv("XDG_CONFIG_HOME", `C:\xdg`)
	p, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	local, err := localAppData()
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(local, "sandpit")
	if p.ConfigDir != filepath.Join(base, "config") || p.DataDir != filepath.Join(base, "data") ||
		p.StateDir != filepath.Join(base, "state") || p.RuntimeDir != windowsRuntimeDir(local) {
		t.Errorf("paths %+v", p)
	}
	t.Setenv("SANDPIT_DATA_DIR", `D:\data`)
	t.Setenv("SANDPIT_RUNTIME_DIR", `D:\run`)
	if p, err = Default(); err != nil || p.DataDir != `D:\data` || p.RuntimeDir != `D:\run` {
		t.Errorf("overrides: %+v, %v", p, err)
	}
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := p.Socket(), PipeName(sid, `D:\run`); got != want {
		t.Errorf("socket %q, want %q", got, want)
	}
	t.Setenv("SANDPIT_CONFIG_DIR", `D:\config`)
	t.Setenv("SANDPIT_STATE_DIR", `D:\state`)
	want := Paths{ConfigDir: `D:\config`, DataDir: `D:\data`, StateDir: `D:\state`, RuntimeDir: `D:\run`}
	if p, err = Default(); err != nil || !reflect.DeepEqual(p, want) {
		t.Errorf("all overrides: %+v, %v", p, err)
	}
}

func TestEnsureWindows(t *testing.T) {
	base := t.TempDir()
	p := Paths{
		ConfigDir:  filepath.Join(base, "config"),
		DataDir:    filepath.Join(base, "data"),
		StateDir:   filepath.Join(base, "state"),
		RuntimeDir: filepath.Join(base, "run"),
	}
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{p.ConfigDir, p.DataDir, p.StateDir, p.RuntimeDir} {
		s, err := winsec.FileSecurity(d)
		if err != nil {
			t.Fatal(err)
		}
		if s.Owner != sid || len(s.Writers(sid)) != 0 {
			t.Errorf("%s: %+v", d, s)
		}
		for _, a := range s.ACEs {
			if a.SID == winsec.SIDAdministrators {
				t.Errorf("%s gives access to Administrators", d)
			}
		}
	}
	if err := CheckRuntimeDir(p.RuntimeDir); err != nil {
		t.Errorf("CheckRuntimeDir: %v", err)
	}
	// Ensure works again on the folders that exist.
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	if err := CheckRuntimeDir(filepath.Join(base, "none")); err != nil {
		t.Errorf("missing folder: %v", err)
	}
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	wantUnsafeWindows(t, CheckRuntimeDir(file), "not a folder")
	link := filepath.Join(base, "link")
	if err := os.Symlink(p.RuntimeDir, link); err != nil {
		t.Skipf("cannot make a symbolic link: %v", err)
	}
	wantUnsafeWindows(t, CheckRuntimeDir(link), "symbolic link")
	if err := (Paths{ConfigDir: p.ConfigDir, DataDir: p.DataDir, StateDir: p.StateDir, RuntimeDir: link}).Ensure(); err == nil {
		t.Error("Ensure of a link passed")
	}
}

// setSecurity sets the owner and the protected access list of dir from an
// SDDL text.
func setSecurity(t *testing.T, dir, sddl string) error {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	owner, _, err := sd.Owner()
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	return windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		owner, nil, dacl, nil)
}

// TestAdministratorsOwner checks a runtime folder of an elevated process:
// the owner Administrators passes when only the user, LocalSystem and
// Administrators can write, and Ensure makes the user the owner. Windows
// lets only an elevated process give a folder to Administrators.
func TestAdministratorsOwner(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("only an elevated process can give a folder to Administrators")
	}
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	rt := filepath.Join(base, "run")
	if err := os.Mkdir(rt, 0o700); err != nil {
		t.Fatal(err)
	}
	const good = "(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	user := "(A;OICI;FA;;;" + sid + ")"
	if err := setSecurity(t, rt, "O:BAD:P"+good+user+"(A;OICI;FA;;;BU)"); err != nil {
		t.Fatal(err)
	}
	p := Paths{ConfigDir: filepath.Join(base, "c"), DataDir: filepath.Join(base, "d"), StateDir: filepath.Join(base, "s"), RuntimeDir: rt}
	wantUnsafeWindows(t, CheckRuntimeDir(rt), "can be changed by other users")
	wantUnsafeWindows(t, p.Ensure(), "can be changed by other users")
	if err := setSecurity(t, rt, "O:BAD:P"+good+user); err != nil {
		t.Fatal(err)
	}
	if err := CheckRuntimeDir(rt); err != nil {
		t.Errorf("CheckRuntimeDir: %v", err)
	}
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	s, err := winsec.FileSecurity(rt)
	if err != nil {
		t.Fatal(err)
	}
	if s.Owner != sid || len(s.ACEs) != 2 {
		t.Errorf("after Ensure: %+v", s)
	}
}

// TestMakeDirWindows checks that each new folder, also a parent, has the
// user as the owner and an owner-only access list.
func TestMakeDirWindows(t *testing.T) {
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	d := filepath.Join(base, "a", "b")
	for range 2 {
		if err := MakeDir(d); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{filepath.Dir(d), d} {
		s, err := winsec.FileSecurity(p)
		if err != nil {
			t.Fatal(err)
		}
		if s.Owner != sid || s.PrivateDirProblem(sid) != "" || len(s.ACEs) != 2 {
			t.Errorf("%s: %+v", p, s)
		}
	}
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := MakeDir(file); err == nil {
		t.Error("MakeDir of a file passed")
	}
}

func wantUnsafeWindows(t *testing.T, err error, reason string) {
	t.Helper()
	var ue *UnsafeDirError
	if !errors.As(err, &ue) || !strings.Contains(ue.Reason, reason) {
		t.Fatalf("error %v, want an UnsafeDirError that %s", err, reason)
	}
	if !strings.Contains(ue.Hint(), "SANDPIT_RUNTIME_DIR") {
		t.Errorf("hint %q", ue.Hint())
	}
}

// On Windows, the remote socket is a named pipe, and the organisation
// policy folder is in the ProgramData folder of the computer. The
// variable ProgramData does not change it.
func TestRemoteAndOrgPathsWindows(t *testing.T) {
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	p := Paths{ConfigDir: `D:\config`, DataDir: `D:\data`, StateDir: `D:\state`, RuntimeDir: `D:\run`}
	if got, want := p.RemoteSocket(), RemotePipeName(sid, `D:\run`); got != want || got == p.Socket() {
		t.Errorf("remote socket %q, want %q (API socket %q)", got, want, p.Socket())
	}
	if got := p.KitGrantsFile(); got != `D:\config\kit-grants.json` {
		t.Errorf("KitGrantsFile = %q", got)
	}
	pd := programDataDir()
	if !filepath.IsAbs(pd) {
		t.Fatalf("ProgramData folder %q", pd)
	}
	want := filepath.Join(pd, "Sandpit", "org-policy")
	t.Setenv("ProgramData", `D:\elsewhere`)
	t.Setenv("SANDPIT_ORG_POLICY_DIR", "")
	if got := OrgPolicyDir(); got != want {
		t.Errorf("OrgPolicyDir = %q, want %q", got, want)
	}
}
