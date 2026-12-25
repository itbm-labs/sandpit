package cli

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// lastLine returns the last line of the output.
func (h *harness) lastLine() string {
	lines := strings.Split(strings.TrimSpace(h.out()), "\n")
	return lines[len(lines)-1]
}

// doctorJSON runs doctor and returns the checks by their IDs.
func (h *harness) doctorJSON(t *testing.T, code int, args ...string) map[string]check {
	t.Helper()
	h.mustRun(code, append([]string{"doctor", "--json"}, args...)...)
	var list []check
	if err := json.Unmarshal([]byte(h.out()), &list); err != nil {
		t.Fatalf("%v in %s", err, h.out())
	}
	out := map[string]check{}
	for _, c := range list {
		if c.ID == "" {
			t.Errorf("the check %q has no ID", c.Name)
		}
		out[c.ID] = c
	}
	if n := len(list); n == 0 || list[n-1].ID != "ready" {
		t.Errorf("the last check is not ready: %s", h.out())
	}
	return out
}

// kvmHost is a computer with KVM and with no part of gVisor.
func kvmHost(t *testing.T) *fakeHost {
	host := newFakeHost(t)
	host.stats = map[string]bool{"/dev/kvm": true, "/usr/bin/git": true}
	delete(host.files, "/etc/subuid")
	delete(host.files, "/etc/subgid")
	return host
}

func setBackends(h *harness, def string, backends ...api.BackendInfo) {
	h.srv.Lock()
	defer h.srv.Unlock()
	h.srv.Info.DefaultBackend = def
	h.srv.Info.Backends = backends
}

// TestDoctorUnusedBackend checks that the missing parts of gVisor are
// information on a computer where new sandboxes are microVMs, and that they
// are failures as soon as a sandbox uses gVisor.
func TestDoctorUnusedBackend(t *testing.T) {
	h := newHarness(t)
	h.probes = kvmHost(t).probes(t)
	microvm, gvisor := api.BackendInfoKindMicrovm, api.BackendInfoKindGvisor
	noRunsc := api.BackendInfo{Name: "gvisor", Kind: &gvisor, Reason: ptr("runsc is not found")}
	setBackends(h, "libkrun", noRunsc, api.BackendInfo{Name: "libkrun", Kind: &microvm, Available: true})

	h.mustRun(0, "doctor")
	for _, want := range []string{
		"info  runsc            not needed, because new sandboxes are microVMs (libkrun): gVisor (runsc) is not in PATH",
		"Hint: Only to use gVisor: Install gVisor",
		"info  newuidmap        not needed",
		"info  subuid           not needed",
		"info  backend gvisor   not available: runsc is not found",
		"ok    backend libkrun  available",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor output has no %q:\n%s", want, h.out())
		}
	}
	if got := h.lastLine(); got != "Ready: new sandboxes are microVMs (libkrun)." {
		t.Errorf("last line = %q", got)
	}

	// The limits of a backend that nobody uses are information too.
	setBackends(h, "libkrun", api.BackendInfo{Name: "gvisor", Kind: &gvisor, Available: true, Limited: &[]string{"resource-limits"}},
		api.BackendInfo{Name: "libkrun", Kind: &microvm, Available: true})
	if c := h.doctorJSON(t, 0); c["backend-gvisor"].Status != checkInfo || c["resource-limits"].Status != checkInfo {
		t.Errorf("limits of an unused backend: %+v, %+v", c["backend-gvisor"], c["resource-limits"])
	}

	ws := h.workspace("w")
	for _, n := range []string{"old", "older", "oldest", "ancient"} {
		h.srv.AddSandbox(api.Sandbox{Name: n, Agent: "claude", Workspace: &ws, Backend: "gvisor", State: api.SandboxStateStopped})
	}
	setBackends(h, "libkrun", noRunsc, api.BackendInfo{Name: "libkrun", Kind: &microvm, Available: true})
	h.mustRun(1, "doctor")
	for _, want := range []string{
		"fail  runsc            gVisor (runsc) is not in PATH",
		"fail  backend gvisor   not available: runsc is not found. The sandboxes ancient, old, older and 1 more sandbox cannot start.",
		"Hint: Correct the problems of the backend.",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor output has no %q:\n%s", want, h.out())
		}
	}
	if got := h.lastLine(); got != "Ready: new sandboxes are microVMs (libkrun)." {
		t.Errorf("last line = %q", got)
	}
}

// TestDoctorReady checks the last line for each state of the daemon.
func TestDoctorReady(t *testing.T) {
	h := newHarness(t)
	h.probes = newFakeHost(t).probes(t)
	microvm, gvisor := api.BackendInfoKindMicrovm, api.BackendInfoKindGvisor
	good := api.BackendInfo{Name: "gvisor", Kind: &gvisor, Available: true}
	bad := api.BackendInfo{Name: "libkrun", Kind: &microvm, Reason: ptr("no KVM")}
	for _, tc := range []struct {
		name string
		def  string
		list []api.BackendInfo
		org  *api.SystemOrgPolicyInfo
		code int
		want string
	}{
		{"gVisor", "gvisor", []api.BackendInfo{good, bad}, nil, 0, "Ready: new sandboxes use gVisor."},
		{"plug-in", "acme", []api.BackendInfo{{Name: "acme", Available: true}}, nil, 0, "Ready: new sandboxes use the acme backend."},
		{"an old daemon", "", []api.BackendInfo{good}, nil, 0, "Ready: the daemon does not tell the backend of new sandboxes."},
		{"the other backend works", "libkrun", []api.BackendInfo{good, bad}, nil, 1,
			"Not ready: the backend libkrun of new sandboxes does not work. The backend gvisor works. To use it, run: sandpit settings set backend auto"},
		{"no backend works", "libkrun", []api.BackendInfo{bad}, nil, 1,
			"Not ready: the backend libkrun of new sandboxes does not work. Correct the checks that failed, or let Sandpit do it: sandpit setup"},
		{"organisation policy", "gvisor", []api.BackendInfo{good}, &api.SystemOrgPolicyInfo{State: api.OrgPolicyStateExpired}, 1,
			"Not ready: the organisation policy is not valid, so the daemon refuses new sandboxes. " + orgAdminHint},
	} {
		setBackends(h, tc.def, tc.list...)
		h.srv.Lock()
		h.srv.Info.OrgPolicy = tc.org
		h.srv.Unlock()
		if code := h.run("doctor"); code != tc.code || h.lastLine() != tc.want {
			t.Errorf("%s: exit %d, last line %q, want %d, %q", tc.name, code, h.lastLine(), tc.code, tc.want)
		}
	}
}

// TestDoctorNoDaemon checks the checks and the last line when no daemon runs:
// the settings and /dev/kvm tell which backend a daemon selects.
func TestDoctorNoDaemon(t *testing.T) {
	h := newHarness(t)
	noSocket(t, h)
	start := "Not ready: the daemon does not run, so doctor cannot test a backend. Start it with: sandpit daemon start. Then run doctor again."
	failed := "Not ready: the daemon gave no answer, and a check failed. Correct the checks that failed, or let Sandpit do it: sandpit setup"

	// With KVM, a daemon selects libkrun.
	host := kvmHost(t)
	h.probes = host.probes(t)
	h.mustRun(0, "doctor")
	if want := "info  runsc            not needed, because this computer has KVM for the libkrun backend: gVisor"; !strings.Contains(h.out(), want) {
		t.Errorf("doctor output has no %q:\n%s", want, h.out())
	}
	if h.lastLine() != start {
		t.Errorf("last line = %q", h.lastLine())
	}

	// The settings select gVisor.
	h.writeSettingsFile("backend: gvisor\n")
	h.probes = host.probes(t)
	h.mustRun(1, "doctor")
	if !strings.Contains(h.out(), "fail  runsc            gVisor") || h.lastLine() != failed {
		t.Errorf("backend gvisor:\n%s", h.out())
	}

	// The settings select libkrun, and this user cannot use KVM. gVisor is
	// not needed.
	h.writeSettingsFile("backend: microvm\n")
	h.probes = host.probes(t)
	h.probes.openRW = func(string) error { return fs.ErrPermission }
	c := h.doctorJSON(t, 1)
	if c["kvm"].Status != checkFail || c["runsc"].Status != checkInfo || c["ready"].Status != checkFail {
		t.Errorf("backend microvm: kvm %+v, runsc %+v, ready %+v", c["kvm"], c["runsc"], c["ready"])
	}

	// With no KVM, a daemon selects gVisor.
	h.writeSettingsFile("backend: auto\n")
	h.probes = host.probes(t)
	delete(host.stats, "/dev/kvm")
	if c := h.doctorJSON(t, 1); c["kvm"].Status != checkInfo || c["runsc"].Status != checkFail {
		t.Errorf("no KVM: kvm %+v, runsc %+v", c["kvm"], c["runsc"])
	}
}

// TestDoctorDaemonSettings checks the lines of the settings and of the
// organisation policy.
func TestDoctorDaemonSettings(t *testing.T) {
	h := newHarness(t)
	h.probes = newFakeHost(t).probes(t)
	if c := h.doctorJSON(t, 0); c["settings"].ID != "" || c["organisation-policy"].ID != "" {
		t.Errorf("lines for no settings file and no policy: %+v", c)
	}
	h.writeSettingsFile("backend: [\n")
	c := h.doctorJSON(t, 1)["settings"]
	if c.Status != checkFail || !strings.Contains(c.Message, "the settings file has an error: ") || !strings.Contains(c.Hint, "sandpit settings edit") {
		t.Errorf("bad file: %+v", c)
	}
	h.writeSettingsFile("backend: auto\n")
	h.srv.Lock()
	h.srv.Info.SettingsRestartKeys = &[]string{"mirror.enabled"}
	h.srv.Info.OrgPolicy = &api.SystemOrgPolicyInfo{State: api.OrgPolicyStateActive, Name: ptr("Acme\x1b[31m")}
	h.srv.Unlock()
	h.mustRun(0, "doctor")
	for _, want := range []string{
		"ok    settings             " + h.paths.SettingsFile(),
		"warn  settings             the daemon uses the old value of: mirror.enabled",
		"Hint: These settings apply after a restart. Run: sandpit daemon restart.",
		"ok    organisation policy  active: Acme",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor output has no %q:\n%s", want, h.out())
		}
	}
	if strings.Contains(h.out(), "\x1b") {
		t.Errorf("doctor output has a control character: %q", h.out())
	}
}

// TestDoctorFormat checks --format and --json.
func TestDoctorFormat(t *testing.T) {
	h := newHarness(t)
	h.probes = newFakeHost(t).probes(t)
	h.mustRun(0, "--format", "json", "doctor")
	first := h.out()
	h.mustRun(0, "doctor", "--json")
	if h.out() != first || !strings.HasPrefix(first, "[") {
		t.Errorf("--json and --format json differ:\n%s\n%s", first, h.out())
	}
	if code := h.run("doctor", "--format", "xml"); code != 125 || !strings.Contains(h.errs(), `unknown format "xml"`) {
		t.Errorf("--format xml: exit %d, %q", code, h.errs())
	}
	if code := h.run("doctor", "--json", "--format", "table"); code != 125 || !strings.Contains(h.errs(), "do not work together") {
		t.Errorf("--json --format table: exit %d, %q", code, h.errs())
	}
	if code := h.run("ls", "--json"); code != 0 || strings.TrimSpace(h.out()) != "[]" {
		t.Errorf("ls --json: exit %d, %q", code, h.out())
	}
}

// TestDoctorPackageHints checks that a hint has the command of the
// distribution.
func TestDoctorPackageHints(t *testing.T) {
	h := newHarness(t)
	host := newFakeHost(t)
	host.stats = map[string]bool{"/usr/bin/pacman": true}
	host.files["/etc/os-release"] = "ID=arch\n"
	h.probes = host.probes(t)
	find := h.probes.lookPath
	h.probes.lookPath = func(name string) (string, error) {
		if name == "newuidmap" {
			return "", exec.ErrNotFound
		}
		return find(name)
	}
	c := h.doctorJSON(t, 1)
	if got := c["newuidmap"].Hint; got != "Install the package with newuidmap. Run: sudo pacman -S --needed --noconfirm shadow" {
		t.Errorf("newuidmap hint = %q", got)
	}
	if got := c["git"].Hint; got != "Install Git. Run: sudo pacman -S --needed --noconfirm git" {
		t.Errorf("git hint = %q", got)
	}
	h.probes = host.probes(t)
	h.probes.goos = "darwin"
	if got := h.doctorJSON(t, 0)["git"].Hint; !strings.Contains(got, "xcode-select --install") {
		t.Errorf("git hint on macOS = %q", got)
	}
}

// TestDoctorMacGit checks /usr/bin/git of a Mac with no command line tools. It
// is in PATH, but it only shows a dialog.
func TestDoctorMacGit(t *testing.T) {
	works := false
	a := &app{probes: &probes{
		goos:     "darwin",
		lookPath: func(string) (string, error) { return "/usr/bin/git", nil },
		run: func(string, ...string) (string, error) {
			if works {
				return "git version 2.50.1 (Apple Git-155)\n", nil
			}
			return "xcode-select: note: No developer tools were found, requesting install.\n", errors.New("exit status 1")
		},
	}}
	if c := a.checkGit(); c.Status != checkWarn || !strings.Contains(c.Hint, "xcode-select --install") || !strings.Contains(c.Message, "No developer tools were found") {
		t.Errorf("no command line tools: %+v", c)
	}
	works = true
	if c := a.checkGit(); c.Status != checkOK || c.Message != "/usr/bin/git (git version 2.50.1 (Apple Git-155))" {
		t.Errorf("command line tools: %+v", c)
	}
}

// TestDoctorIDs checks that docs/troubleshooting.md has the ID of each check
// in the code, and no other ID.
func TestDoctorIDs(t *testing.T) {
	want := map[string]bool{"newuidmap": true, "newgidmap": true, "subuid": true, "subgid": true, "ready": true,
		"backend-gvisor": true, "backend-libkrun": true, "backend-vz": true, "backend-openvmm": true, "server-certificate": true}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	name := regexp.MustCompile(`\bcheck\{Name: "([^"]+)"`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range name.FindAllStringSubmatch(string(src), -1) {
			if m[1] != "backend " {
				want[checkID(m[1])] = true
			}
		}
	}
	doc, err := os.ReadFile("../../docs/troubleshooting.md")
	if err != nil {
		t.Fatal(err)
	}
	_, table, _ := strings.Cut(string(doc), "| ID | Checks |\n| --- | --- |\n")
	table, _, _ = strings.Cut(table, "\n\n")
	have := map[string]bool{}
	for line := range strings.Lines(table) {
		cell := strings.Split(line, "|")[1]
		for _, m := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(cell, -1) {
			have[m[1]] = true
		}
	}
	for id := range want {
		if !have[id] {
			t.Errorf("docs/troubleshooting.md does not have the check %q", id)
		}
	}
	for id := range have {
		if !want[id] {
			t.Errorf("docs/troubleshooting.md has the check %q, which the code does not have", id)
		}
	}
	for name, id := range map[string]string{"/dev/kvm": "kvm", "user namespaces": "user-namespaces", "SSH agent": "ssh-agent"} {
		if got := checkID(name); got != id {
			t.Errorf("checkID(%q) = %q", name, got)
		}
	}
}
