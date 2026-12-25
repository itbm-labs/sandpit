package microvm

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// vzTestDriver returns a driver with short folders, a fake sandpit-vmm
// (a shell script that prints probe), and fake guest files.
func vzTestDriver(t *testing.T, probe string) *driver {
	t.Helper()
	base, err := os.MkdirTemp("", "vz")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	lib := filepath.Join(base, "lib")
	kernel, program := vzGuestFiles(runtime.GOARCH)
	writeFile(t, filepath.Join(lib, kernelName), kernel, 0o644)
	writeFile(t, filepath.Join(lib, "guest", runtime.GOARCH, "mke2fs"), program, 0o755)
	init := writeFile(t, filepath.Join(base, "sandpit-init"), program, 0o755)
	vmm := writeFile(t, filepath.Join(base, "sandpit-vmm"), []byte("#!/bin/sh\n[ \"$1 $2\" = \"vz --probe\" ] || exit 3\necho '"+probe+"'\n"), 0o755)
	p := paths.Paths{
		ConfigDir:  filepath.Join(base, "config"),
		DataDir:    filepath.Join(base, "data"),
		StateDir:   filepath.Join(base, "state"),
		RuntimeDir: filepath.Join(base, "run"),
	}
	d, err := newDriver(Options{Paths: p, VMMPath: vmm, InitPath: init, LibDir: lib})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestCheckVZ(t *testing.T) {
	old := macOSVersion
	macOSVersion = func() (string, error) { return "15.1", nil }
	t.Cleanup(func() { macOSVersion = old })

	d := vzTestDriver(t, `{"macos":"15.1"}`)
	if d.Name() != NameVZ {
		t.Errorf("name %q", d.Name())
	}
	c := d.Check(context.Background())
	if !c.Available || c.Name != NameVZ || c.Details["probe"] != "ok" || c.Details["macos"] != "15.1" {
		t.Fatalf("check %+v", c)
	}

	d = vzTestDriver(t, `{"macos":"15.1","seatbelt":"bad profile","vz":"no entitlement"}`)
	c = d.Check(context.Background())
	if c.Available || !strings.Contains(c.Reason, "Seatbelt profile: bad profile") || !strings.Contains(c.Reason, "no entitlement") {
		t.Fatalf("check %+v", c)
	}

	// An old macOS, a compressed kernel and a sandpit-init for macOS. The
	// kernel is longer than the header that Check reads: a shorter file
	// gives a different problem.
	macOSVersion = func() (string, error) { return "12.6", nil }
	d = vzTestDriver(t, `{}`)
	writeFile(t, filepath.Join(d.libDir(), kernelName), append([]byte{0x1f, 0x8b, 8, 0}, make([]byte, 1024)...), 0o644)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	d.opts.InitPath = exe
	c = d.Check(context.Background())
	for _, want := range []string{"macOS 13 or later", "the guest kernel at", "Linux kernel", "sandpit-init at"} {
		if c.Available || !strings.Contains(c.Reason, want) {
			t.Errorf("check %+v: no %q", c, want)
		}
	}
}

func TestSetVMMVZ(t *testing.T) {
	d := vzTestDriver(t, `{}`)
	vm := &vmmconf.VM{}
	if err := d.setVMM(vm); err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(filepath.Join(d.libDir(), kernelName))
	if vm.Kernel != want || vm.Libkrun != "" || vm.Libkrunfw != "" {
		t.Errorf("VM %+v", vm)
	}
	if err := os.Remove(filepath.Join(d.libDir(), kernelName)); err != nil {
		t.Fatal(err)
	}
	if err := d.setVMM(vm); err == nil || !strings.Contains(err.Error(), "microvm.kernel_path") {
		t.Errorf("no kernel: %v", err)
	}
}

// TestStartProcessVZ checks the environment of a helper: a builder VM
// gets vmmconf.EnvExitWithParent, the helper of a sandbox does not, and
// neither gets the environment of the daemon.
func TestStartProcessVZ(t *testing.T) {
	t.Setenv("SANDPIT_TEST_SECRET", "x")
	for _, build := range []bool{false, true} {
		logPath := filepath.Join(t.TempDir(), "log")
		logf, err := os.Create(logPath)
		if err != nil {
			t.Fatal(err)
		}
		cmd, err := startProcess("/usr/bin/env", nil, logf, build)
		logf.Close()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		env := string(data)
		if strings.Contains(env, "SANDPIT_TEST_SECRET") || !strings.Contains(env, "PATH=") ||
			strings.Contains(env, vmmconf.EnvExitWithParent+"=1") != build {
			t.Errorf("build %v: environment %q", build, env)
		}
	}
}
