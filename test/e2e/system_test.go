//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
)

func TestDoctor(t *testing.T) {
	d := Shared(t)
	r := d.Run(t, "doctor")
	if r.Code != 0 {
		t.Fatalf("doctor failed: %s", r)
	}
	wants := []*regexp.Regexp{
		regexp.MustCompile(`(?m)^ok\s+runsc\s+` + regexp.QuoteMeta(suite.runsc)),
		regexp.MustCompile(`(?m)^ok\s+daemon\s+version \S+ at ` + regexp.QuoteMeta(d.Paths.Socket())),
		regexp.MustCompile(`(?m)^(ok|warn)\s+backend ` + regexp.QuoteMeta(Backend()) + `\s+available`),
		regexp.MustCompile(`(?m)^ok\s+newuidmap\s`),
		regexp.MustCompile(`(?m)^ok\s+newgidmap\s`),
	}
	names := []string{"runsc", "newuidmap", "newgidmap", "subuid", "subgid", "user namespaces", "/dev/kvm", "daemon", "backend gvisor", "backend " + Backend(), "secret store"}
	if Backend() == backendLibkrun {
		// The libkrun backend works, so doctor shows its files and the
		// usable /dev/kvm.
		wants = append(wants,
			regexp.MustCompile(`(?m)^ok\s+libkrun\s+/\S+; guest kernel /\S+`),
			regexp.MustCompile(`(?m)^info\s+/dev/kvm\s+present and usable`))
		names = append(names, "libkrun")
	}
	for _, want := range wants {
		if !want.MatchString(r.Stdout) {
			t.Errorf("doctor output does not match %q:\n%s", want, r.Stdout)
		}
	}

	r = d.Run(t, "doctor", "--format", "json")
	if r.Code != 0 {
		t.Fatalf("doctor --format json failed: %s", r)
	}
	var checks []struct {
		Name, Status, Message, Hint string
	}
	if err := json.Unmarshal([]byte(r.Stdout), &checks); err != nil {
		t.Fatalf("doctor JSON: %v\n%s", err, r.Stdout)
	}
	seen := map[string]string{}
	for _, c := range checks {
		seen[c.Name] = c.Status
		if c.Status == "fail" {
			t.Errorf("check %s failed: %s (%s)", c.Name, c.Message, c.Hint)
		}
	}
	for _, name := range names {
		if _, ok := seen[name]; !ok {
			t.Errorf("doctor JSON has no check %q: %s", name, r.Stdout)
		}
	}
}

func TestDoctorWithoutDaemon(t *testing.T) {
	d := NewDaemon(t, WithoutTemplate())
	d.Stop(t)
	r := d.Run(t, "doctor")
	// No running daemon is a warning, not a failure.
	if r.Code != 0 {
		t.Fatalf("doctor with no daemon: %s", r)
	}
	if !regexp.MustCompile(`(?m)^warn\s+daemon\s+not reachable`).MatchString(r.Stdout) {
		t.Errorf("doctor does not show that the daemon is not reachable:\n%s", r.Stdout)
	}
}

func TestVersion(t *testing.T) {
	d := Shared(t)
	r := d.MustRun(t, "version")
	if !regexp.MustCompile(`(?m)^Client: .+ \(API v1, go\S+, linux/\w+\)$`).MatchString(r.Stdout) {
		t.Errorf("no client version:\n%s", r.Stdout)
	}
	if !regexp.MustCompile(`(?m)^Daemon: \S+.*\(linux/\w+\)$`).MatchString(r.Stdout) {
		t.Errorf("no daemon version:\n%s", r.Stdout)
	}

	r = d.MustRun(t, "version", "--format", "json")
	var v struct {
		Client struct {
			Version    string `json:"version"`
			APIVersion string `json:"api_version"`
		} `json:"client"`
		Daemon *api.SystemInfo `json:"daemon"`
	}
	if err := json.Unmarshal([]byte(r.Stdout), &v); err != nil {
		t.Fatalf("version JSON: %v\n%s", err, r.Stdout)
	}
	if v.Client.Version == "" || v.Client.APIVersion != "v1" {
		t.Errorf("bad client version in %s", r.Stdout)
	}
	if v.Daemon == nil || v.Daemon.Version == "" {
		t.Fatalf("no daemon version in %s", r.Stdout)
	}
	// The binaries come from one build.
	if !strings.HasPrefix(v.Client.Version, v.Daemon.Version) {
		t.Errorf("client version %q and daemon version %q differ", v.Client.Version, v.Daemon.Version)
	}

	// The SDK sees the same daemon.
	info, err := d.Client().SystemInfo(Context(t))
	if err != nil {
		t.Fatalf("SystemInfo: %v", err)
	}
	if info.Version != v.Daemon.Version {
		t.Errorf("SDK version %q, CLI version %q", info.Version, v.Daemon.Version)
	}
}

func TestVersionWithoutDaemon(t *testing.T) {
	d := NewDaemon(t, WithoutTemplate())
	d.Stop(t)
	r := d.Run(t, "version")
	if r.Code != 0 {
		t.Fatalf("version with no daemon: %s", r)
	}
	if !strings.Contains(r.Stdout, "Client: ") || !strings.Contains(r.Stdout, "Daemon: not reachable") {
		t.Errorf("version with no daemon:\n%s", r.Stdout)
	}
	// Another command gives the Sandpit exit code and a hint.
	r = d.Run(t, "ls")
	if r.Code != 125 || !strings.Contains(r.Stderr, "cannot connect to the Sandpit daemon") || !strings.Contains(r.Stderr, "sandpit daemon start") {
		t.Errorf("ls with no daemon: %s", r)
	}
}

// TestPhaseGating checks that the features of phase 4 give exit code 125
// and the roadmap message, and that the microVM backends of phase 2 have no
// phase error. Some features keep the test of their gate in a file of their
// own (gate_<feature>_test.go). The change that ships such a feature
// deletes or rewrites its file, and does not change this test.
func TestPhaseGating(t *testing.T) {
	d := Shared(t)
	ws := NewWorkspace(t)
	checkPhaseGate(t, d, "The TUI dashboard", 4, "tui")

	// The microVM backends of phase 2 have no phase error. On a host where
	// a backend works, the create makes a sandbox (not started). Else the
	// error tells why the backend does not work.
	for _, be := range []string{"libkrun", "krun", "microvm", "vz"} {
		name := UniqueName("vm")
		r := d.Run(t, "create", "shell", ws, "--template", Template(), "--backend", be, "--name", name, "--no-start")
		if r.Code == 0 {
			d.CleanupSandbox(t, name)
			if be == "vz" && runtime.GOOS != "darwin" {
				t.Errorf("create with the vz backend on %s: %s", runtime.GOOS, r)
			}
			continue
		}
		if r.Code != 125 || strings.Contains(r.Stderr, "Sandpit roadmap") {
			t.Errorf("create with the %s backend: want exit code 125 and no phase error: %s", be, r)
		}
		if be == "vz" && runtime.GOOS == "linux" && !strings.Contains(r.Stderr, "needs macOS") {
			t.Errorf("create with the vz backend on Linux: want the message that vz needs macOS: %s", r)
		}
	}
}

// checkPhaseGate runs the CLI with args. It checks that the CLI gives exit
// code 125 and the roadmap message of feature and phase n.
func checkPhaseGate(t *testing.T, d *Daemon, feature string, n int, args ...string) {
	t.Helper()
	want := fmt.Sprintf("%s comes in phase %d of the Sandpit roadmap.", feature, n)
	if r := d.Run(t, args...); r.Code != 125 || !strings.Contains(r.Stderr, want) {
		t.Errorf("want exit code 125 and %q: %s", want, r)
	}
}

// checkAPIPhaseError checks that err is the error of a phase gate in the
// API: HTTP status 501, the code not_implemented and the roadmap message of
// feature and phase n.
func checkAPIPhaseError(t *testing.T, err error, feature string, n int) {
	t.Helper()
	want := fmt.Sprintf("%s comes in phase %d of the Sandpit roadmap.", feature, n)
	var ae *client.Error
	if !client.IsNotImplemented(err) || !errors.As(err, &ae) || ae.Status != 501 || !strings.Contains(ae.Message, want) {
		t.Errorf("want HTTP status 501, the code not_implemented and %q; got %#v", want, err)
	}
}

// createRefused sends a create request that a phase gate must refuse, and
// returns the error. The request does not start the sandbox. After an
// error, createRefused checks that the daemon made no sandbox. When the
// daemon makes the sandbox all the same, the cleanup removes it.
func createRefused(t *testing.T, d *Daemon, req api.SandboxCreate) error {
	t.Helper()
	name := UniqueName("gate")
	tmpl, start := Template(), false
	req.Name, req.Template, req.Start = &name, &tmpl, &start
	_, err := d.Client().CreateSandbox(Context(t), req)
	if err == nil {
		d.CleanupSandbox(t, name)
	} else {
		checkNoSandbox(t, d, name)
	}
	return err
}

// checkNoSandbox checks that the daemon has no sandbox with one of the
// names. A refused create must not leave a sandbox.
func checkNoSandbox(t *testing.T, d *Daemon, names ...string) {
	t.Helper()
	for _, name := range names {
		sb, err := d.Client().GetSandbox(Context(t), name)
		switch {
		case err == nil:
			t.Errorf("a refused create left the sandbox %s (state %s)", name, sb.State)
			d.CleanupSandbox(t, name)
		case !client.IsNotFound(err):
			t.Errorf("get the sandbox %s: %v", name, err)
		}
	}
}
