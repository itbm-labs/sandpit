package gvisor

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// victimDir makes a folder with a file and a subfolder, which a helper
// that was taken over could point links at.
func victimDir(t *testing.T) string {
	t.Helper()
	v := filepath.Join(t.TempDir(), "victim")
	if err := os.MkdirAll(filepath.Join(v, "keep"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(v, "file"), []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	return v
}

func checkVictimDir(t *testing.T, v string) {
	t.Helper()
	if data, err := os.ReadFile(filepath.Join(v, "file")); err != nil || string(data) != "original" {
		t.Errorf("the victim file changed: %q, %v", data, err)
	}
	if fi, err := os.Stat(filepath.Join(v, "keep")); err != nil || !fi.IsDir() {
		t.Errorf("the victim folder lost an entry: %v", err)
	}
}

// TestStopDoesNotFollowLinks checks that Stop of a stopped sandbox (and so
// cleanupRuntime) does not follow links that the helper put in its runtime
// folder.
func TestStopDoesNotFollowLinks(t *testing.T) {
	d := testDriver(t)
	_, run, err := d.dirs(testID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(run, 0o700); err != nil {
		t.Fatal(err)
	}
	victim := victimDir(t)
	for _, n := range []string{vmmconf.RunscDir, vmmconf.GuestDir} {
		if err := os.Symlink(victim, filepath.Join(run, n)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(victim, vmmconf.AgentSocket), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(victim, "file"), filepath.Join(run, vmmconf.PIDFile)); err != nil {
		t.Fatal(err)
	}
	if err := d.Stop(context.Background(), testID, time.Second); err != nil {
		t.Fatal(err)
	}
	checkVictimDir(t, victim)
	if _, err := os.Stat(filepath.Join(victim, vmmconf.AgentSocket)); err != nil {
		t.Errorf("Stop removed a file through the guest link: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(run, vmmconf.RunscDir)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Stop kept the runsc link: %v", err)
	}
}

// TestStatusFIFO checks that a FIFO in place of the PID file does not
// block Status.
func TestStatusFIFO(t *testing.T) {
	d := testDriver(t)
	_, run, err := d.dirs(testID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(run, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(run, vmmconf.PIDFile), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan backend.Status, 1)
	go func() {
		st, _ := d.Status(context.Background(), testID)
		done <- st
	}()
	select {
	case st := <-done:
		if st.State != backend.StateStopped {
			t.Errorf("Status with a FIFO = %+v", st)
		}
	case <-time.After(5 * time.Second):
		// Unblock the open of the old code, so that the test ends.
		if f, err := os.OpenFile(filepath.Join(run, vmmconf.PIDFile), os.O_WRONLY, 0); err == nil {
			f.Close()
		}
		t.Fatal("Status blocked on a FIFO in place of the PID file")
	}
}

// TestStatusStopReason checks that Status of a stopped sandbox tells the
// reason that the helper wrote, and that it does not trust the file.
func TestStatusStopReason(t *testing.T) {
	d := testDriver(t)
	_, run, err := d.dirs(testID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(run, 0o700); err != nil {
		t.Fatal(err)
	}
	status := func() string {
		t.Helper()
		st, err := d.Status(context.Background(), testID)
		if err != nil || st.State != backend.StateStopped {
			t.Fatalf("Status = %+v, %v", st, err)
		}
		return st.StopReason
	}
	file := filepath.Join(run, vmmconf.StopFile)
	if got := status(); got != "" {
		t.Errorf("reason %q with no file", got)
	}
	for reason, want := range map[string]string{
		vmmconf.StopMemoryLimit: backend.StopReasonMemoryLimit,
		vmmconf.StopHostMemory:  backend.StopReasonHostMemory,
		"another reason":        "",
	} {
		if err := (vmmconf.StopInfo{Reason: reason}).Write(run); err != nil {
			t.Fatal(err)
		}
		if got := status(); got != want {
			t.Errorf("reason %q for %q, want %q", got, reason, want)
		}
	}
	// A helper that the guest took over can put another entry there.
	victim := filepath.Join(t.TempDir(), "victim.json")
	if err := os.WriteFile(victim, []byte(`{"reason":"memory-limit"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, put := range map[string]func() error{
		"link":       func() error { return os.Symlink(victim, file) },
		"FIFO":       func() error { return unix.Mkfifo(file, 0o600) },
		"large file": func() error { return os.WriteFile(file, make([]byte, vmmconf.MaxStopFile+1), 0o600) },
	} {
		_ = os.Remove(file)
		if err := put(); err != nil {
			t.Fatal(err)
		}
		if got := status(); got != "" {
			t.Errorf("reason %q from a %s", got, name)
		}
	}
	// A stop that the user asks for removes the reason of an earlier run.
	_ = os.Remove(file)
	if err := (vmmconf.StopInfo{Reason: vmmconf.StopMemoryLimit}).Write(run); err != nil {
		t.Fatal(err)
	}
	if err := d.Stop(context.Background(), testID, time.Second); err != nil {
		t.Fatal(err)
	}
	if got := status(); got != "" {
		t.Errorf("reason %q after Stop", got)
	}
}

// scriptDriver returns a driver that starts the shell script in place of
// sandpit-vmm, and a spec for it.
func scriptDriver(t *testing.T, script string) (*driver, *backend.Spec) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("Start with no root needs subordinate IDs")
	}
	d := testDriver(t)
	bin := t.TempDir()
	// A runsc with its sidecar folder, which Start only finds.
	runsc := filepath.Join(bin, "runsc")
	writeExec(t, runsc)
	if err := os.Mkdir(filepath.Join(bin, sidecarDir), 0o755); err != nil {
		t.Fatal(err)
	}
	settings := config.Defaults()
	settings.Runsc.Path = runsc
	d.settings = func() config.Settings { return settings }
	vmm := filepath.Join(bin, "sandpit-vmm")
	if err := os.WriteFile(vmm, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	d.opts.VMMPath = vmm
	d.opts.InitPath = runsc
	spec := testSpec(d)
	spec.Image.RootfsDir = t.TempDir()
	spec.Mounts = nil
	spec.Shadows = nil
	old := startTimeout
	startTimeout = 3 * time.Second
	t.Cleanup(func() { startTimeout = old })
	return d, spec
}

// TestStartWritesMTU checks that the TAP device gets the large MTU, and that
// the Docker networks keep 1500.
func TestStartWritesMTU(t *testing.T) {
	copied := filepath.Join(t.TempDir(), "vmm.json")
	d, spec := scriptDriver(t, "cp \"$3\" '"+copied+"'\nexit 1\n")
	if err := d.Start(context.Background(), spec); err == nil {
		t.Fatal("Start with a helper that stops worked")
	}
	cfg, err := vmmconf.Load(copied)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MTU != netconf.TAPMTU {
		t.Errorf("the MTU of the guest link is %d, want %d", cfg.MTU, netconf.TAPMTU)
	}
	if !slices.Contains(dockerArgs(), "--mtu=1500") {
		t.Errorf("dockerd gets %v, want --mtu=1500", dockerArgs())
	}
}

// TestStartDoesNotFollowLogLink checks that Start makes a new vmm.log and
// does not truncate or write the target of a link in its place.
func TestStartDoesNotFollowLogLink(t *testing.T) {
	// A helper that writes to its output and stops at once.
	d, spec := scriptDriver(t, "echo WRITTEN-BY-HELPER\nexit 1\n")
	_, run, err := d.dirs(testID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(run, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "bashrc")
	if err := os.WriteFile(target, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(run, vmmconf.LogFile)); err != nil {
		t.Fatal(err)
	}
	if err := d.Start(context.Background(), spec); err == nil {
		t.Fatal("Start with a helper that stops worked")
	}
	if data, _ := os.ReadFile(target); string(data) != "original" {
		t.Errorf("Start wrote through the vmm.log link: %q", data)
	}
	fi, err := os.Lstat(filepath.Join(run, vmmconf.LogFile))
	if err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("vmm.log is not a new file: %v, %v", fi, err)
	}
}

// TestRemoveCgroups checks the removal of the cgroups of runsc on a fake
// cgroup v1 tree: rmdir only, in each hierarchy.
func TestRemoveCgroups(t *testing.T) {
	root := t.TempDir()
	old := cgroupRoot
	cgroupRoot = root
	defer func() { cgroupRoot = old }()
	var dirs []string
	for _, c := range []string{"memory", "cpu,cpuacct", "pids"} {
		dir := filepath.Join(root, c, "sandpit", testID)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, dir)
	}
	if err := os.Symlink("cpu,cpuacct", filepath.Join(root, "cpu")); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(root, "memory", "sandpit", "ba9876543210")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	// A folder that is not empty stays: removeCgroups never removes more
	// than an empty cgroup.
	if err := os.WriteFile(filepath.Join(dirs[2], "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	removeCgroups(testID)
	for _, d := range dirs[:2] {
		if _, err := os.Stat(d); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("removeCgroups left %s: %v", d, err)
		}
	}
	if _, err := os.Stat(dirs[2]); err != nil {
		t.Errorf("removeCgroups removed a folder that is not empty: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("removeCgroups removed the cgroup of another sandbox: %v", err)
	}
	removeCgroups("../../x") // not an ID: no-op
}

// TestStatusLimitsApplied checks that Status tells if the limits of a
// helper that the driver started apply, and nothing for other helpers.
func TestStatusLimitsApplied(t *testing.T) {
	d := testDriver(t)
	_, run, err := d.dirs(testID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(run, 0o700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Args = []string{"sandpit-vmm", "gvisor", "--config", filepath.Join(run, vmmconf.ConfigFile)}
	cmd.Env = append(os.Environ(), "GVISOR_TEST_SLEEP=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	pid := cmd.Process.Pid
	if err := os.WriteFile(filepath.Join(run, vmmconf.PIDFile), []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		st, _ := d.Status(context.Background(), testID)
		if st.State == backend.StateRunning {
			if st.LimitsApplied != nil {
				t.Fatalf("Status of a helper of another daemon has LimitsApplied %v", *st.LimitsApplied)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Status does not find the fake helper")
		}
		time.Sleep(10 * time.Millisecond)
	}
	applied := false
	d.mu.Lock()
	d.children[testID] = &child{pid: pid, done: make(chan struct{}), limitsApplied: &applied}
	d.mu.Unlock()
	st, _ := d.Status(context.Background(), testID)
	if st.State != backend.StateRunning || st.LimitsApplied == nil || *st.LimitsApplied {
		t.Fatalf("Status = %+v; want running with limits not applied", st)
	}
}
