//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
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

// TestPhaseGating checks that features of later phases give exit code 125
// and the roadmap message, in the CLI and in the API.
func TestPhaseGating(t *testing.T) {
	d := Shared(t)
	ws := NewWorkspace(t)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"diff", "some-sandbox"}, "Review mode comes in phase 3 of the Sandpit roadmap."},
		{[]string{"tui"}, "comes in phase 4 of the Sandpit roadmap."},
		{[]string{"create", "shell", ws, "--template", Template(), "--mode", "review", "--name", UniqueName("mv")}, "Review mode comes in phase 3 of the Sandpit roadmap."},
		// The daemon refuses the backend: the error comes from the API.
		{[]string{"create", "shell", ws, "--template", Template(), "--backend", "openvmm", "--name", UniqueName("mv")}, "The OpenVMM backend comes in phase 3 of the Sandpit roadmap."},
	} {
		r := d.Run(t, tc.args...)
		if r.Code != 125 || !strings.Contains(r.Stderr, tc.want) {
			t.Errorf("want exit code 125 and %q: %s", tc.want, r)
		}
	}
	// No sandbox was made.
	if out := d.MustRun(t, "ls", "-a", "-q").Stdout; strings.Contains(out, "mv-") {
		t.Errorf("a refused create left a sandbox:\n%s", out)
	}

	// The API gives the code not_implemented.
	be := "openvmm"
	_, err := d.Client().CreateSandbox(Context(t), api.SandboxCreate{Agent: "shell", Workspace: &ws, Backend: &be})
	if !client.IsNotImplemented(err) {
		t.Fatalf("CreateSandbox with the openvmm backend: want not_implemented, got %v", err)
	}
	var ae *client.Error
	if !errors.As(err, &ae) || ae.Status != 501 || !strings.Contains(ae.Message, "comes in phase 3 of the Sandpit roadmap.") {
		t.Errorf("CreateSandbox error: %#v", err)
	}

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
