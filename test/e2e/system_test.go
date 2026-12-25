//go:build e2e

package e2e

import (
	"encoding/json"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func TestDoctor(t *testing.T) {
	d := Shared(t)
	r := d.Run(t, "doctor")
	if r.Code != 0 {
		t.Fatalf("doctor failed: %s", r)
	}
	wants := []*regexp.Regexp{
		regexp.MustCompile(`(?m)^ok\s+daemon\s+version \S+ at ` + regexp.QuoteMeta(d.Paths.Socket())),
		regexp.MustCompile(`(?m)^(ok|warn)\s+backend ` + regexp.QuoteMeta(Backend()) + `\s+available`),
	}
	names := []string{"daemon", "backend " + Backend(), "secret store"}
	switch runtime.GOOS {
	case "linux":
		wants = append(wants,
			regexp.MustCompile(`(?m)^ok\s+runsc\s+`+regexp.QuoteMeta(suite.runsc)),
			regexp.MustCompile(`(?m)^ok\s+newuidmap\s`),
			regexp.MustCompile(`(?m)^ok\s+newgidmap\s`))
		names = append(names, "runsc", "newuidmap", "newgidmap", "subuid", "subgid", "user namespaces", "/dev/kvm", "backend gvisor")
	case "darwin":
		wants = append(wants, regexp.MustCompile(`(?m)^info\s+host\s+macOS: the daemon has only the vz backend`))
		names = append(names, "host", "git", "git helper")
	}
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
	if !regexp.MustCompile(`(?m)^warn\s+daemon\s+does not run: `).MatchString(r.Stdout) {
		t.Errorf("doctor does not show that the daemon does not run:\n%s", r.Stdout)
	}
}

func TestVersion(t *testing.T) {
	d := Shared(t)
	r := d.MustRun(t, "version")
	if !regexp.MustCompile(`(?m)^Client: .+ \(API v1, go\S+, ` + runtime.GOOS + `/\w+\)$`).MatchString(r.Stdout) {
		t.Errorf("no client version:\n%s", r.Stdout)
	}
	if !regexp.MustCompile(`(?m)^Daemon: \S+.*\(` + runtime.GOOS + `/\w+\)$`).MatchString(r.Stdout) {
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

// TestAutostart checks that a command starts the local daemon when no
// daemon runs, and tells so on stderr only.
func TestAutostart(t *testing.T) {
	d := NewDaemon(t, WithoutTemplate())
	d.Stop(t)
	t.Cleanup(func() { d.run(RunOptions{}, "daemon", "stop") })
	r := d.run(RunOptions{Env: []string{"SANDPIT_AUTOSTART=1"}}, "ls", "--json")
	if r.Code != 0 || strings.TrimSpace(r.Stdout) != "[]" || !strings.Contains(r.Stderr, "Starting the Sandpit daemon") {
		t.Fatalf("ls that starts the daemon: %s", r)
	}
	if r := d.MustRun(t, "version"); strings.Contains(r.Stdout, "not reachable") {
		t.Errorf("version after the start:\n%s", r.Stdout)
	}
	d.MustRun(t, "daemon", "stop")
	if r := d.Run(t, "ls"); r.Code != 125 {
		t.Errorf("ls after daemon stop: %s", r)
	}
}

// TestUnavailableBackends checks that the microVM backends are features of
// this version: a create with such a backend makes a sandbox, or it fails
// with a reason from the host (exit code 125). The error never says that
// the backend is not available in this version of Sandpit.
func TestUnavailableBackends(t *testing.T) {
	d := Shared(t)
	ws := NewWorkspace(t)

	// On a host where a backend works, the create makes a sandbox (not
	// started). Else the error tells why the backend does not work.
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
		if r.Code != 125 || strings.Contains(r.Stderr, notInThisVersion) {
			t.Errorf("create with the %s backend: want exit code 125 and a reason from the host: %s", be, r)
		}
		if be == "vz" && runtime.GOOS == "linux" && !strings.Contains(r.Stderr, "needs macOS") {
			t.Errorf("create with the vz backend on Linux: want the message that vz needs macOS: %s", r)
		}
	}
}

// notInThisVersion is a part of the message for a feature that this
// version of Sandpit does not have. A test checks that an error for a
// problem of the host does not have it.
const notInThisVersion = "is not available in this version"

// createRefused sends a create request that the daemon must refuse, and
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
