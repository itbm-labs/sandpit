//go:build linux || darwin

package helperproc

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestRuntimeDirOf(t *testing.T) {
	const id = "0123456789ab"
	run := filepath.Join(t.TempDir(), "sb", id)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Args = []string{"sandpit-vmm", "gvisor", "--config", filepath.Join(run, "vmm.json")}
	cmd.Env = append(os.Environ(), "HELPERPROC_TEST_SLEEP=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	pid := cmd.Process.Pid
	deadline := time.Now().Add(5 * time.Second)
	for RuntimeDirOf(pid, "gvisor", id) != run {
		if time.Now().After(deadline) {
			t.Fatalf("RuntimeDirOf = %q, want %q", RuntimeDirOf(pid, "gvisor", id), run)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := RuntimeDirOf(pid, "krun", id); got != "" {
		t.Errorf("another subcommand: %q", got)
	}
	if got := RuntimeDirOf(pid, "gvisor", "ba9876543210"); got != "" {
		t.Errorf("another sandbox: %q", got)
	}
	if got := RuntimeDirOf(os.Getpid(), "gvisor", id); got != "" {
		t.Errorf("the test process: %q", got)
	}
}

func TestSandboxDirOf(t *testing.T) {
	const id = "0123456789ab"
	for config, want := range map[string]string{
		"/run/user/1000/sandpit/sb/" + id + "/vmm.json": "/run/user/1000/sandpit/sb/" + id,
		"/r//sb/" + id + "/vmm.json":                    "/r/sb/" + id,
		"/r/sb/" + id + "/other.json":                   "",
		"/r/sb/ba9876543210/vmm.json":                   "",
		"/r/build/" + id + "/vmm.json":                  "",
		"/r/sb/" + id + "/run/vmm.json":                 "",
		"r/sb/" + id + "/vmm.json":                      "",
		"/r/sb/" + id + "/../x/vmm.json":                "",
		"":                                              "",
	} {
		if got := sandboxDirOf(config, id); got != want {
			t.Errorf("sandboxDirOf(%q) = %q, want %q", config, got, want)
		}
	}
	if got := sandboxDirOf("/r/sb/vmm.json", ""); got != "" {
		t.Errorf("no ID: %q", got)
	}
}
