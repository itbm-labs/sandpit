package daemon

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/templates"
)

// TestMakeDrivers checks the backend of Windows: openvmm, a driver that
// starts a sandbox from a base disk and makes base disks.
func TestMakeDrivers(t *testing.T) {
	p := testPaths(t)
	drivers, err := makeDrivers(p, config.Defaults, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if len(drivers) != 1 || drivers["openvmm"] == nil {
		t.Fatalf("drivers %v", drivers)
	}
	v := drivers["openvmm"]
	if v.Name() != "openvmm" {
		t.Errorf("name %q", v.Name())
	}
	if di, ok := v.(backend.DiskImager); !ok || !di.UsesBaseDisk() {
		t.Error("openvmm is not a DiskImager")
	}
	if _, ok := v.(templates.DiskBuilder); !ok {
		t.Error("openvmm is not a DiskBuilder")
	}
	// No driver unpacks layers on the host.
	u := unpacker(drivers)
	if _, ok := u.(noUnpacker); !ok {
		t.Errorf("unpacker %T", u)
	}
	if err := u.UnpackLayers(context.Background(), nil, t.TempDir()); err != errNoBackend {
		t.Errorf("unpack: %v", err)
	}
}

// TestReleaseLibDirWindows checks the search for the guest files of the
// openvmm backend near the daemon program.
func TestReleaseLibDirWindows(t *testing.T) {
	base := t.TempDir()
	exe := filepath.Join(base, "bin", "sandpitd.exe")
	put := func(lib string) {
		t.Helper()
		dir := filepath.Join(lib, "guest", runtime.GOARCH)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, releaseKernelName()), []byte("kernel"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	installer := filepath.Join(base, "lib")
	if got := releaseLibDir(exe); got != installer {
		t.Errorf("no kernel: %q, want %q", got, installer)
	}
	put(filepath.Join(base, "bin"))
	if got := releaseLibDir(exe); got != filepath.Join(base, "bin") {
		t.Errorf("kernel next to the program: %q", got)
	}
	put(filepath.Join(base, "bin", "lib"))
	if got := releaseLibDir(exe); got != filepath.Join(base, "bin", "lib") {
		t.Errorf("kernel in lib: %q", got)
	}
	put(installer)
	if got := releaseLibDir(exe); got != installer {
		t.Errorf("kernel in ..\\lib: %q, want %q", got, installer)
	}
}

// restrictedDenied tells if the access list acl starts with an entry that
// denies restrictedAccess to RESTRICTED.
func restrictedDenied(t *testing.T, acl *windows.ACL) bool {
	t.Helper()
	if acl == nil || acl.AceCount == 0 {
		return false
	}
	var ace *windows.ACCESS_ALLOWED_ACE
	if err := windows.GetAce(acl, 0, &ace); err != nil {
		t.Fatal(err)
	}
	sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
	return ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE &&
		uint32(ace.Mask)&restrictedAccess == restrictedAccess && sid.String() == "S-1-5-12"
}

// TestDenyRestricted checks that the daemon process, a thread of it and
// the default access list of its token deny all access to RESTRICTED,
// and that a second call is no error.
func TestDenyRestricted(t *testing.T) {
	for range 2 {
		if err := denyRestricted(); err != nil {
			t.Fatal(err)
		}
	}
	sd, err := windows.GetSecurityInfo(windows.CurrentProcess(), windows.SE_KERNEL_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil || !restrictedDenied(t, dacl) {
		t.Errorf("the process access list %s does not deny RESTRICTED first (%v)", sd, err)
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	th, err := windows.OpenThread(windows.READ_CONTROL, false, windows.GetCurrentThreadId())
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(th)
	sd, err = windows.GetSecurityInfo(th, windows.SE_KERNEL_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if dacl, _, err = sd.DACL(); err != nil || !restrictedDenied(t, dacl) {
		t.Errorf("the thread access list %s does not deny RESTRICTED first (%v)", sd, err)
	}

	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &tok); err != nil {
		t.Fatal(err)
	}
	defer tok.Close()
	words := make([]uint64, maxTokenDACL/8)
	var n uint32
	if err := windows.GetTokenInformation(tok, windows.TokenDefaultDacl, (*byte)(unsafe.Pointer(&words[0])), maxTokenDACL, &n); err != nil {
		t.Fatal(err)
	}
	if !restrictedDenied(t, (*tokenDefaultDACL)(unsafe.Pointer(&words[0])).DefaultDacl) {
		t.Error("the default access list of the token does not deny RESTRICTED first")
	}
}
