package cli

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// windowsHost returns probes of a Windows host: the hypervisor runs, git
// and git-remote-sandpit.exe are in PATH, and the helper is a copy of
// sandpit.exe. The Linux files of newFakeHost are there too, so a Linux
// check would pass: the test sees that doctor does not run them.
func windowsHost(t *testing.T) *probes {
	t.Helper()
	host := newFakeHost(t)
	host.mu.Lock()
	host.stats["/usr/bin/git"] = true
	host.stats["/usr/bin/"+GitRemoteHelper] = true
	host.run = func(name string, args ...string) (string, error) {
		if name == "/usr/bin/git" {
			return "git version 2.52.0.windows.1\n", nil
		}
		return "", os.ErrNotExist
	}
	host.mu.Unlock()
	p := host.probes(t)
	p.goos = "windows"
	p.whp = func() error { return nil }
	p.executable = func() (string, error) { return "/usr/bin/sandpit", nil }
	p.sameContent = func(a, b string) (bool, error) { return true, nil }
	return p
}

// openvmmBackend returns the backend line of a daemon on Windows.
func openvmmBackend(available bool, details map[string]string, limited ...string) api.BackendInfo {
	microvm := api.BackendInfoKindMicrovm
	b := api.BackendInfo{Name: "openvmm", Kind: &microvm, Available: available, Details: &details}
	if len(limited) > 0 {
		b.Limited = &limited
	}
	if !available {
		reason := "the Windows Hypervisor Platform does not work: no hypervisor"
		b.Reason = &reason
	}
	return b
}

// TestDoctorWindows checks the doctor lines on Windows: no checks of the
// Linux backends, the Windows Hypervisor Platform, the files and the jail
// of the openvmm backend, the named pipe and the secret store.
func TestDoctorWindows(t *testing.T) {
	h := newHarness(t)
	h.probes = windowsHost(t)
	sid := "S-1-5-21-1-2-3-1001"
	h.srv.Lock()
	h.srv.Info.DefaultBackend = "openvmm"
	h.srv.Info.UserSid = &sid
	h.srv.Info.SecretStore = "keychain"
	h.srv.Info.Backends = []api.BackendInfo{openvmmBackend(true, map[string]string{
		"openvmm":         `C:\Program Files\Sandpit\bin\openvmm.exe`,
		"openvmm_version": "openvmm 0.5.0",
		"kernel":          `C:\Program Files\Sandpit\lib\guest\amd64\vmlinux`,
		"appcontainer":    "off: a restricted token and a job object restrict the helper of a sandbox",
	}, "helper-jail")}
	h.srv.Unlock()
	sock := h.srv.Socket
	if name, ok := strings.CutPrefix(h.srv.Host(), "npipe:////./pipe/"); ok {
		sock = `\\.\pipe\` + name
	}
	h.mustRun(0, "doctor")
	for _, want := range []string{
		"info  host",
		`Windows: the daemon has only the openvmm backend. The line "backend openvmm" tells if it works.`,
		"ok    whp              the Windows Hypervisor Platform runs",
		"ok    git              /usr/bin/git (git version 2.52.0.windows.1)",
		"ok    git helper       /usr/bin/git-remote-sandpit, a copy of /usr/bin/sandpit",
		"ok    daemon           version 0.1.0-fake",
		"ok    pipe             " + sock + "; the daemon runs as this user (SID " + sid + ")",
		"warn  backend openvmm  available; these features work only partly: helper-jail",
		"Hint: AppContainer: off: a restricted token and a job object restrict the helper of a sandbox.",
		`ok    openvmm          C:\Program Files\Sandpit\bin\openvmm.exe (openvmm 0.5.0)`,
		`ok    guest kernel     C:\Program Files\Sandpit\lib\guest\amd64\vmlinux`,
		"info  jail             a restricted token and a job object restrict the helper of each sandbox. The AppContainer is off",
		"Hint: Set microvm.windows_appcontainer: true in settings.yaml",
		"ok    secret store     the Windows Credential Manager",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor output has no %q:\n%s", want, h.out())
		}
	}
	for _, name := range []string{"runsc", "newuidmap", "newgidmap", "subuid", "subgid", "user namespaces", "apparmor", "/dev/kvm"} {
		if strings.Contains(h.out(), "  "+name+" ") {
			t.Errorf("doctor on Windows has the Linux check %q:\n%s", name, h.out())
		}
	}

	// With the AppContainer, the jail line is ok and has no hint.
	h.srv.Lock()
	h.srv.Info.Backends = []api.BackendInfo{openvmmBackend(true, map[string]string{"appcontainer": "on"})}
	h.srv.Unlock()
	h.mustRun(0, "doctor")
	if want := "ok    jail             a restricted token and a job object restrict the helper of each sandbox, and an AppContainer"; !strings.Contains(h.out(), want) {
		t.Errorf("doctor output has no %q:\n%s", want, h.out())
	}
	if strings.Contains(h.out(), "windows_appcontainer") {
		t.Errorf("doctor output has the AppContainer hint with the AppContainer on:\n%s", h.out())
	}

	// The openvmm backend does not work: the files that the daemon found
	// still show, and the hint does not name another backend.
	h.srv.Lock()
	h.srv.Info.Backends = []api.BackendInfo{openvmmBackend(false, map[string]string{"openvmm": `C:\sp\openvmm.exe`})}
	h.srv.Unlock()
	if code := h.run("doctor"); code != 1 {
		t.Errorf("doctor with a default backend that does not work: exit %d", code)
	}
	for _, want := range []string{
		"fail  backend openvmm  not available: the Windows Hypervisor Platform does not work: no hypervisor",
		"Hint: Correct the problems. The daemon has no other backend on Windows.",
		`ok    openvmm          C:\sp\openvmm.exe`,
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor output has no %q:\n%s", want, h.out())
		}
	}
	if strings.Contains(h.out(), "backend: auto") || strings.Contains(h.out(), "guest kernel") {
		t.Errorf("doctor output names another backend, or a kernel that the daemon did not report:\n%s", h.out())
	}
}

// TestDoctorWindowsWHP checks the line of the Windows Hypervisor Platform:
// a host with no hypervisor fails, because the daemon has no other backend
// on Windows.
func TestDoctorWindowsWHP(t *testing.T) {
	h := newHarness(t)
	h.srv.Lock()
	h.srv.Info.DefaultBackend = "openvmm"
	h.srv.Info.Backends = []api.BackendInfo{openvmmBackend(true, nil)}
	h.srv.Unlock()
	for _, tc := range []struct {
		err  error
		want []string
	}{
		{errWHPMissing, []string{
			"fail  whp              the Windows Hypervisor Platform is not installed. The openvmm backend needs it.",
			`Hint: Turn on the Windows feature "Windows Hypervisor Platform", or select the WHP feature of the Sandpit installer. Then restart Windows.`,
			"Enable-WindowsOptionalFeature -Online -FeatureName HypervisorPlatform -All",
		}},
		{errHypervisorOff, []string{
			"fail  whp              the Windows Hypervisor Platform is installed, but the hypervisor does not run",
			"Hint: Turn on the virtualisation support of the processor (Intel VT-x or AMD-V) in the firmware settings.",
		}},
		{errors.New("WHvGetCapability failed with HRESULT 0x80070005"), []string{
			"fail  whp              cannot check the Windows Hypervisor Platform: WHvGetCapability failed with HRESULT 0x80070005",
		}},
	} {
		p := windowsHost(t)
		p.whp = func() error { return tc.err }
		h.probes = p
		if code := h.run("doctor"); code != 1 {
			t.Errorf("doctor with %v: exit %d", tc.err, code)
		}
		for _, want := range tc.want {
			if !strings.Contains(h.out(), want) {
				t.Errorf("doctor output with %v has no %q:\n%s", tc.err, want, h.out())
			}
		}
	}
}

// TestDoctorWindowsGitHelper checks the line of git-remote-sandpit.exe,
// which is a copy of sandpit.exe on Windows.
func TestDoctorWindowsGitHelper(t *testing.T) {
	h := newHarness(t)
	noSocket(t, h)

	// Another program.
	p := windowsHost(t)
	p.sameContent = func(a, b string) (bool, error) { return false, nil }
	h.probes = p
	h.mustRun(0, "doctor")
	for _, want := range []string{
		"warn  git helper  git-remote-sandpit at /usr/bin/git-remote-sandpit is not a copy of this sandpit (/usr/bin/sandpit)",
		"Hint: Copy this sandpit over it in PowerShell: Copy-Item -Force '/usr/bin/sandpit' '/usr/bin/git-remote-sandpit'",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor output has no %q:\n%s", want, h.out())
		}
	}

	// The compare fails.
	p.sameContent = func(a, b string) (bool, error) { return false, os.ErrPermission }
	h.mustRun(0, "doctor")
	if want := "warn  git helper  cannot compare /usr/bin/git-remote-sandpit with this sandpit (/usr/bin/sandpit)"; !strings.Contains(h.out(), want) {
		t.Errorf("doctor output has no %q:\n%s", want, h.out())
	}

	// No helper and no git: the hints are for Windows.
	p = windowsHost(t)
	p.lookPath = func(string) (string, error) { return "", os.ErrNotExist }
	h.probes = p
	h.mustRun(0, "doctor")
	for _, want := range []string{
		"Hint: Install Git for Windows, for example: winget install --id Git.Git -e",
		"warn  git helper  git-remote-sandpit.exe is not in PATH",
		"Hint: Install Sandpit with the installer or with winget. Or copy sandpit.exe in PowerShell: Copy-Item '/usr/bin/sandpit' '" +
			filepath.Join("/usr/bin", GitRemoteHelper+".exe") + "'",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor output has no %q:\n%s", want, h.out())
		}
	}
	if strings.Contains(h.out(), "ln -s") || strings.Contains(h.out(), "apt install") {
		t.Errorf("doctor on Windows gives a Linux hint:\n%s", h.out())
	}
}

// TestDoctorWindowsSecretStore checks the secret store lines of a daemon
// on Windows.
func TestDoctorWindowsSecretStore(t *testing.T) {
	h := newHarness(t)
	h.probes = windowsHost(t)
	for store, want := range map[string][]string{
		"file+dpapi": {"ok    secret store    a file encrypted with the Windows data protection API (DPAPI) for this user"},
		"file": {
			"warn  secret store    a file that is not encrypted",
			"Hint: The daemon cannot use the Credential Manager or DPAPI in this logon session",
			"Sign in to Windows with a password, then restart the daemon.",
		},
	} {
		h.srv.Lock()
		h.srv.Info.SecretStore = store
		h.srv.Unlock()
		h.mustRun(0, "doctor")
		for _, w := range want {
			if !strings.Contains(h.out(), w) {
				t.Errorf("doctor output for %s has no %q:\n%s", store, w, h.out())
			}
		}
		if strings.Contains(h.out(), "gnome-keyring") || strings.Contains(h.out(), "mode-0600") {
			t.Errorf("doctor on Windows gives the Linux secret store text:\n%s", h.out())
		}
	}
}

// TestIsMicroVMOpenVMM checks that an earlier daemon on Windows, which
// gives no kind, has a microVM backend.
func TestIsMicroVMOpenVMM(t *testing.T) {
	if !isMicroVM(api.BackendInfo{Name: "openvmm"}) {
		t.Error("isMicroVM(openvmm) = false")
	}
}

// TestSameFileContent checks the compare of the git helper copy.
func TestSameFileContent(t *testing.T) {
	dir := t.TempDir()
	write := func(name, data string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	a, b, c, d := write("a", "same bytes"), write("b", "same bytes"), write("c", "other bytes"), write("d", "samE bytes")
	for _, tc := range []struct {
		x, y string
		want bool
	}{{a, b, true}, {a, c, false}, {a, d, false}} {
		if got, err := sameFileContent(tc.x, tc.y); err != nil || got != tc.want {
			t.Errorf("sameFileContent(%s, %s) = %v, %v; want %v", filepath.Base(tc.x), filepath.Base(tc.y), got, err, tc.want)
		}
	}
	if _, err := sameFileContent(a, filepath.Join(dir, "missing")); err == nil {
		t.Error("sameFileContent of a missing file gives no error")
	}
}

// TestCheckHypervisor runs the check of the hypervisor. On Windows, the
// check calls WinHvPlatform.dll. A host without the hypervisor gives one
// of the two known errors. Off Windows, the check always fails.
func TestCheckHypervisor(t *testing.T) {
	err := checkHypervisor()
	if runtime.GOOS != "windows" {
		if err == nil {
			t.Error("checkHypervisor off Windows gives no error")
		}
		return
	}
	switch {
	case err == nil:
		t.Log("the Windows Hypervisor Platform runs")
	case errors.Is(err, errWHPMissing), errors.Is(err, errHypervisorOff):
		t.Logf("checkHypervisor: %v", err)
	default:
		t.Errorf("checkHypervisor: %v", err)
	}
}
