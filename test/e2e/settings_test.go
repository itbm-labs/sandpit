//go:build e2e

package e2e

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// TestDaemonSettings checks GET and PUT /v1/system/settings: a change
// writes only its keys to settings.yaml and keeps the comments, a new
// sandbox gets the new defaults at once, a bad value gives
// invalid_argument, and a settings file with an error gives conflict. In
// both error cases the file does not change.
func TestDaemonSettings(t *testing.T) {
	d := NewDaemon(t)
	c := d.Client()
	ctx := Context(t)
	path := d.SettingsPath()
	orig := readFile(t, path)
	writeFile(t, path, "# Settings of the e2e test.\n"+orig)
	t.Cleanup(func() { _ = os.WriteFile(path, []byte(orig), 0o600) })

	before, err := c.DaemonSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if before.Backend != Backend() || before.File != path || zeroIfNil(before.Resources.Cpus) < 1 ||
		zeroIfNil(before.Resources.MemoryBytes) < 256<<20 || zeroIfNil(before.Resources.DiskBytes) < 1<<30 {
		t.Fatalf("settings %+v, resources %+v; want the backend %s and the file %s", before, before.Resources, Backend(), path)
	}

	// Only two keys change.
	cpus, mem := 1, int64(512<<20)
	got, err := c.UpdateDaemonSettings(ctx, api.DaemonSettingsUpdate{Resources: &api.Resources{Cpus: &cpus, MemoryBytes: &mem}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Backend != Backend() || zeroIfNil(got.Resources.Cpus) != 1 || zeroIfNil(got.Resources.MemoryBytes) != 512<<20 ||
		zeroIfNil(got.Resources.DiskBytes) != zeroIfNil(before.Resources.DiskBytes) {
		t.Errorf("after the change: %+v, resources %+v", got, got.Resources)
	}
	file := readFile(t, path)
	for _, want := range []string{"# Settings of the e2e test.", "backend: " + Backend(), "cpus: 1", "memory: 512MiB"} {
		if !strings.Contains(file, want) {
			t.Errorf("settings.yaml has no %q:\n%s", want, file)
		}
	}
	if strings.Contains(file, "disk:") {
		t.Errorf("settings.yaml has a disk key:\n%s", file)
	}
	if log := d.Log(); !strings.Contains(log, "daemon settings changed") {
		t.Errorf("the daemon log has no line about the change:\n%s", log)
	}

	// A new sandbox gets the new defaults with no reload of the daemon.
	sb := d.Create(t, "shell", "--name", UniqueName("set"), "--mode", "mountless", "--no-start")
	if zeroIfNil(sb.Resources.Cpus) != 1 || zeroIfNil(sb.Resources.MemoryBytes) != 512<<20 {
		t.Errorf("a new sandbox has %d CPUs and %d bytes of memory; want 1 and %d", zeroIfNil(sb.Resources.Cpus), zeroIfNil(sb.Resources.MemoryBytes), 512<<20)
	}

	// Zero removes the key: the default of the host applies again.
	zero := 0
	if got, err = c.UpdateDaemonSettings(ctx, api.DaemonSettingsUpdate{Resources: &api.Resources{Cpus: &zero}}); err != nil {
		t.Fatal(err)
	}
	if zeroIfNil(got.Resources.Cpus) != zeroIfNil(before.Resources.Cpus) || zeroIfNil(got.Resources.MemoryBytes) != 512<<20 {
		t.Errorf("after cpus 0: resources %+v", got.Resources)
	}
	if file := readFile(t, path); strings.Contains(file, "cpus:") || !strings.Contains(file, "memory: 512MiB") {
		t.Errorf("settings.yaml after cpus 0:\n%s", file)
	}

	// The backend.
	for _, b := range []string{"auto", Backend()} {
		got, err = c.UpdateDaemonSettings(ctx, api.DaemonSettingsUpdate{Backend: &b})
		if err != nil || got.Backend != b {
			t.Fatalf("change the backend to %s: %+v, %v", b, got, err)
		}
		if file := readFile(t, path); !strings.Contains(file, "backend: "+b+"\n") {
			t.Errorf("settings.yaml after the backend %s:\n%s", b, file)
		}
	}

	// Bad values: invalid_argument, and the file does not change.
	good := readFile(t, path)
	qemu, many, tiny, small := "qemu", 257, int64(1<<20), int64(1<<30-1)
	for _, u := range []api.DaemonSettingsUpdate{
		{Backend: &qemu},
		{Resources: &api.Resources{Cpus: &many}},
		{Resources: &api.Resources{MemoryBytes: &tiny}},
		{Resources: &api.Resources{DiskBytes: &small}},
	} {
		_, err := c.UpdateDaemonSettings(ctx, u)
		var ae *client.Error
		if !errors.As(err, &ae) || ae.Status != http.StatusBadRequest || ae.Code != client.CodeInvalid {
			t.Errorf("%+v: error %v, want invalid_argument", u, err)
		}
	}
	if file := readFile(t, path); file != good {
		t.Errorf("bad values changed settings.yaml:\n%s", file)
	}

	// A file with an error: conflict, the file does not change, and the
	// settings in memory stay.
	const bad = "backend: [\n"
	writeFile(t, path, bad)
	b := Backend()
	_, err = c.UpdateDaemonSettings(ctx, api.DaemonSettingsUpdate{Backend: &b, Resources: &api.Resources{Cpus: &cpus}})
	var ae *client.Error
	if !errors.As(err, &ae) || ae.Status != http.StatusConflict || ae.Code != client.CodeConflict || !strings.Contains(ae.Message, path) {
		t.Errorf("a file with an error: %v, want conflict", err)
	}
	if file := readFile(t, path); file != bad {
		t.Errorf("the file with an error changed to:\n%s", file)
	}
	if got, err := c.DaemonSettings(ctx); err != nil || got.Backend != Backend() || zeroIfNil(got.Resources.MemoryBytes) != 512<<20 {
		t.Errorf("settings after the conflict: %+v, %v", got, err)
	}
	// The cleanup of the sandbox runs the CLI, so give back a good file.
	writeFile(t, path, good)
}

// TestSandboxCPUUsage checks cpu_usage_ns: the daemon reports the CPU time
// of a running sandbox, the value grows while the guest runs a busy loop,
// GET /v1/sandboxes has it only with usage=true, and a stopped sandbox has
// no value. With root and the resource limits, the gVisor helper measures
// the cgroup of the sandbox.
func TestSandboxCPUUsage(t *testing.T) {
	d := Shared(t)
	c := d.Client()
	ctx := Context(t)
	sb := d.CreateShell(t, "")
	cpu := func() (int64, error) {
		got := d.Inspect(t, sb.Name)
		if got.CpuUsageNs == nil {
			return 0, errors.New("the sandbox has no cpu_usage_ns")
		}
		return *got.CpuUsageNs, nil
	}
	var before int64
	Poll(t, statsTimeout, "the daemon reports the CPU time of the running sandbox", func() error {
		var err error
		before, err = cpu()
		return err
	})
	source := helperCPUSource(d, sb.Id)
	t.Logf("cpu_usage_ns %d; %s", before, source)
	// The proc measurement does not count the guest code that runs in
	// the stub processes of gVisor, so it grows only by the system calls
	// of the loop.
	want := int64(1_000_000_000)
	if Backend() == backendGVisor {
		limited := strList(d.Inspect(t, sb.Name).Limited)
		switch {
		case !strings.Contains(source, "CPU measurement"):
			t.Errorf("the helper log does not tell how the helper measures the CPU time: %s", source)
		case IsRoot() && !slices.Contains(limited, "resource-limits") && !strings.Contains(source, "source=cgroup"):
			t.Errorf("a sandbox with limits does not use the CPU counter of its cgroup: %s", source)
		}
		if !strings.Contains(source, "source=cgroup") {
			want = 50_000_000
		}
	}

	// A busy loop, and a loop of system calls (each redirection opens
	// and closes /dev/null), for 4 seconds.
	d.Sh(t, sb.Name, "(while :; do :; done) & a=$!; (while :; do : >/dev/null; done) & b=$!; "+
		"sleep 4; kill $a $b; wait $a $b 2>/dev/null; true")
	var after int64
	Poll(t, statsTimeout, fmt.Sprintf("the CPU time grows by %d ns or more", want), func() error {
		var err error
		if after, err = cpu(); err != nil {
			return err
		}
		if after < before+want {
			return fmt.Errorf("cpu_usage_ns %d, %d before the busy loop", after, before)
		}
		return nil
	})
	t.Logf("cpu_usage_ns %d after the busy loop", after)

	// The list asks the helpers only with usage=true.
	for _, usage := range []bool{false, true} {
		list, err := c.ListSandboxes(ctx, &api.ListSandboxesParams{Usage: &usage})
		if err != nil {
			t.Fatal(err)
		}
		got := findSandbox(list, sb.Name)
		switch {
		case got == nil:
			t.Fatalf("the list has no sandbox %s", sb.Name)
		case usage && (got.CpuUsageNs == nil || *got.CpuUsageNs < after || got.MemoryUsageBytes == nil):
			t.Errorf("list with usage: cpu_usage_ns %v (at least %d), memory_usage_bytes %v", got.CpuUsageNs, after, got.MemoryUsageBytes)
		case !usage && (got.CpuUsageNs != nil || got.MemoryUsageBytes != nil):
			t.Errorf("list with no usage: cpu_usage_ns %v, memory_usage_bytes %v", got.CpuUsageNs, got.MemoryUsageBytes)
		}
	}

	d.MustRun(t, "stop", "-t", "1", sb.Name)
	if got := d.WaitState(t, sb.Name, api.SandboxStateStopped, stateTimeout); got.CpuUsageNs != nil {
		t.Errorf("cpu_usage_ns %d of a stopped sandbox", *got.CpuUsageNs)
	}
}

// helperCPUSource returns the line of the helper log that tells how the
// helper measures the CPU time, or why there is no such line.
func helperCPUSource(d *Daemon, id string) string {
	data, err := os.ReadFile(filepath.Join(d.Paths.SandboxRuntimeDir(id), "vmm.log"))
	if err != nil {
		return "no helper log: " + err.Error()
	}
	for line := range strings.Lines(string(data)) {
		if strings.Contains(line, "CPU measurement") || strings.Contains(line, "cannot measure the CPU time") {
			return strings.TrimSpace(line)
		}
	}
	return "the helper log has no line about the CPU measurement"
}

// zeroIfNil returns the value of p, or the zero value when p is nil.
func zeroIfNil[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}
