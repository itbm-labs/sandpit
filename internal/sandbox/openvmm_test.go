package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// setHostOS sets hostOS for the test.
func setHostOS(t *testing.T, goos string) {
	t.Helper()
	old := hostOS
	t.Cleanup(func() { hostOS = old })
	hostOS = goos
}

// withOpenVMM gives the manager the gVisor fake and the microVM fake vm
// with the name openvmm.
func withOpenVMM(vm *fakeVM) envOpt {
	return func(te *testEnv, o *Options) {
		o.Drivers = map[string]backend.Driver{backendGVisor: te.drv, backendOpenVMM: vm}
	}
}

// TestOpenVMMBackend checks the openvmm backend: it needs Windows, the
// value microvm selects it on Windows, and auto selects it when its check
// passes.
func TestOpenVMMBackend(t *testing.T) {
	te := newTestEnv(t)
	tpl := "oci-layout:" + te.layout + ":shell"
	// The test sets the system, so that it is the same on each host.
	setHostOS(t, "linux")
	_, err := te.m.Create(bg, CreateRequest{Agent: "shell", Template: tpl, Backend: "openvmm"})
	if e := wantCode(t, err, CodeUnavailable); e.Message != "the openvmm backend needs Windows" || !strings.Contains(e.Hint, "On Linux") {
		t.Errorf("openvmm on Linux: %+v", e)
	}
	if total, _ := te.m.Counts(); total != 0 {
		t.Fatalf("%d sandboxes", total)
	}

	vm := newFakeVM()
	vm.name = backendOpenVMM
	vm.check = backend.Check{Name: backendOpenVMM, Available: true}
	te = newTestEnv(t, withOpenVMM(vm))
	tpl = "oci-layout:" + te.layout + ":shell"
	if got := te.m.DefaultBackend(bg); got != backendOpenVMM {
		t.Errorf("auto: %q, want openvmm", got)
	}
	setHostOS(t, "windows")
	sb := te.create(CreateRequest{Agent: "shell", Template: tpl, Backend: "microvm"})
	if sb.Backend != backendOpenVMM {
		t.Errorf("microvm on Windows: backend %q", sb.Backend)
	}
	te.setCheck(vm.fakeDriver, backend.Check{Name: backendOpenVMM, Reason: "the Windows Hypervisor Platform does not work"})
	if got := te.m.DefaultBackend(bg); got != backendGVisor {
		t.Errorf("auto with no WHP: %q", got)
	}
}

func TestBackendOSErrorsWindows(t *testing.T) {
	for _, tc := range []struct {
		name, goos, msg, hint string
	}{
		{backendOpenVMM, "linux", "the openvmm backend needs Windows", "On Linux"},
		{backendOpenVMM, "darwin", "the openvmm backend needs Windows", "On macOS"},
		{backendOpenVMM, "plan9", "the openvmm backend needs Windows", "Use the backend auto."},
		{backendVZ, "windows", "the vz backend (Virtualization.framework) needs macOS", "On Windows, use the backend auto or openvmm."},
		{backendLibkrun, "windows", "the libkrun backend needs Linux", "On Windows"},
		{backendGVisor, "windows", "the gvisor backend needs Linux", "On Windows"},
	} {
		xerr := backendOSError(tc.name, tc.goos)
		if xerr == nil || xerr.Code != CodeUnavailable || xerr.Message != tc.msg || !strings.Contains(xerr.Hint, tc.hint) {
			t.Errorf("%s on %s: %+v", tc.name, tc.goos, xerr)
		}
	}
	if xerr := backendOSError(backendOpenVMM, "windows"); xerr != nil {
		t.Errorf("openvmm on Windows: %+v", xerr)
	}
	if NoBackendError("windows") != nil {
		t.Error("Windows has no backend")
	}
	for goos, want := range map[string]string{"linux": backendLibkrun, "darwin": backendVZ, "windows": backendOpenVMM, "freebsd": backendLibkrun} {
		if got := microVMBackend(goos); got != want {
			t.Errorf("microVMBackend(%s) = %q, want %q", goos, got, want)
		}
	}
}

func TestHostIDs(t *testing.T) {
	if uid, gid := hostIDs("windows"); uid != guestproto.DefaultAgentUID || gid != guestproto.DefaultAgentGID {
		t.Errorf("windows: %d %d", uid, gid)
	}
	if uid, gid := hostIDs("linux"); uid != os.Getuid() || gid != os.Getgid() {
		t.Errorf("linux: %d %d", uid, gid)
	}
}

func TestWithin(t *testing.T) {
	for _, tc := range []struct {
		p, base string
		want    bool
	}{
		{"/a/b", "/a", true}, {"/a", "/a", true}, {"/ab", "/a", false}, {"/a", "/a/b", false},
		{"/c/Users/me/src/x", "/c/Users/me/src", true}, {"/c/Users/me", "/c/Users/me/src", false},
	} {
		if got := within(tc.p, tc.base); got != tc.want {
			t.Errorf("within(%q, %q) = %v", tc.p, tc.base, got)
		}
	}
}

// TestGuestPathWindows checks the guest paths of a workspace on a Windows
// host: the drive form of Git Bash.
func TestGuestPathWindows(t *testing.T) {
	setHostOS(t, "windows")
	if g := guestPath(`C:\Users\me\src`); g != "/c/Users/me/src" {
		t.Errorf("guest path %q", g)
	}
	if g := guestPath(`\\server\share\src`); g != "" {
		t.Errorf("a network share: %q", g)
	}
	if checkDestination(guestPath(`\\server\share`)) == nil {
		t.Error("checkDestination accepts a share with no guest path")
	}
	ws := workspace.Info{Path: `C:\Users\me\src`, RealPath: `C:\Users\me\src`}
	got, xerr := resolveShadows([]string{"node_modules", "/c/Users/me/src/dist"}, ws)
	if xerr != nil || !slices.Equal(got.paths, []string{"/c/Users/me/src/dist", "/c/Users/me/src/node_modules"}) || len(got.files) != 0 {
		t.Errorf("shadows %+v %+v", got, xerr)
	}
	// The guest is Linux: a guest path with another case is not in the
	// workspace, also on Windows.
	for _, bad := range []string{"/c/Users/me", "/c/Users/me/src", "..", "/tmp/x", "/c/users/me/src/dist"} {
		if _, xerr := resolveShadows([]string{bad}, ws); xerr == nil {
			t.Errorf("shadow %q: no error", bad)
		}
	}
	if _, xerr := resolveShadows([]string{"x"}, workspace.Info{Path: `\\server\share`, RealPath: `\\server\share`}); xerr == nil {
		t.Error("a shadow folder in a workspace with no guest path: no error")
	}
}

// TestGuestPathUnix checks that the guest path of a workspace on Linux is
// the host path.
func TestGuestPathUnix(t *testing.T) {
	setHostOS(t, "linux")
	d := workspaceDir(t, "ws")
	if g := guestPath(d); g != d {
		t.Errorf("guest path %q, want %q", g, d)
	}
	if g := guestPath(d + "/./x/.."); g != d {
		t.Errorf("guest path %q, want %q", g, d)
	}
	if !isHostAbsClean(d) || isHostAbsClean("rel") || isHostAbsClean(d+"/") || isHostAbsClean("") {
		t.Error("isHostAbsClean")
	}
}

func TestCheckOpenVMMMounts(t *testing.T) {
	ok := []backend.Mount{{Source: filepath.Join("/", "a b", "c"), Destination: "/x"}}
	if xerr := checkOpenVMMMounts(ok); xerr != nil {
		t.Errorf("no comma: %+v", xerr)
	}
	bad := append(ok, backend.Mount{Source: "/a,b", Destination: "/y"})
	if xerr := checkOpenVMMMounts(bad); xerr == nil || xerr.Code != CodeInvalid || !strings.Contains(xerr.Message, "comma") {
		t.Errorf("comma: %+v", xerr)
	}
}

// TestOpenVMMCommaWorkspace checks that a create with the openvmm backend
// refuses a workspace with a comma in its path before it makes a sandbox.
func TestOpenVMMCommaWorkspace(t *testing.T) {
	vm := newFakeVM()
	vm.name = backendOpenVMM
	vm.check = backend.Check{Name: backendOpenVMM, Available: true}
	te := newTestEnv(t, withOpenVMM(vm))
	tpl := "oci-layout:" + te.layout + ":shell"
	_, err := te.m.Create(bg, CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "a,b"), Template: tpl, Backend: "openvmm"})
	if e := wantCode(t, err, CodeInvalid); !strings.Contains(e.Message, "comma") {
		t.Errorf("%+v", e)
	}
	if total, _ := te.m.Counts(); total != 0 {
		t.Fatalf("%d sandboxes", total)
	}
}
