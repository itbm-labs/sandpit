package microvm

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// Settings of Check. Variables, so that tests can change them.
var (
	// probeTimeout limits the run of "sandpit-vmm vz --probe".
	probeTimeout = 30 * time.Second
	// macOSVersion returns the version of macOS, for example "15.1".
	macOSVersion = func() (string, error) { return unix.Sysctl("kern.osproductversion") }
)

const (
	// maxProbeOutput limits the output of the probe that Check reads.
	maxProbeOutput = 64 << 10
	// minMacOS is the oldest major version of macOS for the backend.
	minMacOS = 13
)

// checker collects the results of Check.
type checker struct {
	c        backend.Check
	problems []string
}

func (k *checker) problem(format string, args ...any) {
	k.problems = append(k.problems, fmt.Sprintf(format, args...))
}

func (k *checker) detail(key, value string) { k.c.Details[key] = value }

// Check tells if the vz backend works on this host, and why not. It checks
// the Mac (Apple silicon, macOS 13 or later), the binaries, the guest
// kernel and the guest tools. Then it runs "sandpit-vmm vz --probe": the
// probe checks the entitlement of sandpit-vmm, validates a test VM with
// the guest kernel and applies the Seatbelt profile of the helper to
// itself. The probe does not start the VM. Each problem in the reason
// tells the user what to do.
//
// The VM applies the CPU and memory limits, and the guest runs a full
// Docker Engine, so Check reports neither the "docker" nor the
// "resource-limits" feature as limited.
func (d *driver) Check(ctx context.Context) backend.Check {
	k := &checker{c: backend.Check{Name: backendName, Details: map[string]string{}}}
	if v, err := macOSVersion(); err != nil {
		k.problem("cannot read the version of macOS: %v", err)
	} else {
		k.detail("macos", cleanText(v, 32))
		if major, err := strconv.Atoi(strings.SplitN(v, ".", 2)[0]); err != nil || major < minMacOS {
			k.problem("the vz backend needs macOS %d or later; update macOS", minMacOS)
		}
	}
	if runtime.GOARCH != "arm64" {
		k.problem("the vz backend needs a Mac with Apple silicon; on an Intel Mac, use a Linux VM with the libkrun or gvisor backend")
	}
	if os.Geteuid() == 0 {
		k.detail("mode", "root")
	} else {
		k.detail("mode", "user")
	}

	vmmPath, verr := findBinary("sandpit-vmm", d.opts.VMMPath, d.libDir())
	if verr != nil {
		k.problem("%v; install the complete Sandpit release", verr)
	} else {
		k.detail("sandpit_vmm", vmmPath)
	}
	if p, err := findBinary("sandpit-init", d.opts.InitPath, d.libDir()); err != nil {
		k.problem("%v; install the complete Sandpit release", err)
	} else if err := checkGuestBinary(p); err != nil {
		k.problem("sandpit-init at %s: %v; install sandpit-init for linux/arm64 of the Sandpit release", p, err)
	} else {
		k.detail("sandpit_init", p)
	}
	if p, err := d.findMke2fs(); err != nil {
		k.problem("%v", err)
	} else if err := checkGuestBinary(p); err != nil {
		k.problem("the mke2fs of the guest tools at %s: %v; install the complete Sandpit release", p, err)
	} else {
		k.detail("mke2fs", p)
	}
	kernel, kerr := d.findKernel()
	if kerr == nil {
		kerr = checkKernelImage(kernel)
		if kerr != nil {
			kerr = fmt.Errorf("the guest kernel at %s: %w; install the Image of the Sandpit release, or set microvm.kernel_path", kernel, kerr)
		}
	}
	if kerr != nil {
		k.problem("%v", kerr)
	} else {
		k.detail("kernel", kernel)
	}

	if verr == nil && kerr == nil {
		r, err := d.probe(ctx, vmmPath, kernel)
		if err != nil {
			k.problem("%v", err)
		} else {
			probeProblems(k, r)
		}
	}
	k.c.Available = len(k.problems) == 0
	k.c.Reason = strings.Join(k.problems, "; ")
	return k.c
}

// probeProblems adds the problems of a probe result.
func probeProblems(k *checker, r vmmconf.VZProbeResult) {
	if r.OK() {
		k.detail("probe", "ok")
		return
	}
	if r.VZ != "" {
		k.problem("the helper cannot use Virtualization.framework: %s", cleanText(r.VZ, maxGuestText))
	}
	if r.Config != "" {
		k.problem("Virtualization.framework refuses a test VM: %s; in a virtual machine, macOS can run no VMs "+
			"unless the host gives nested virtualisation", cleanText(r.Config, maxGuestText))
	}
	if r.Seatbelt != "" {
		k.problem("the helper cannot apply its Seatbelt profile: %s", cleanText(r.Seatbelt, maxGuestText))
	}
}

// probe runs "sandpit-vmm vz --probe" in a new folder in the runtime
// folder. The runtime folder has a short path, so that the test socket of
// the probe fits a Unix socket address.
func (d *driver) probe(ctx context.Context, vmmPath, kernel string) (vmmconf.VZProbeResult, error) {
	base := d.opts.Paths.RuntimeDir
	if err := os.MkdirAll(base, 0o700); err != nil {
		return vmmconf.VZProbeResult{}, fmt.Errorf("make %s: %w", base, err)
	}
	dir, err := os.MkdirTemp(base, ".vz-probe-")
	if err != nil {
		return vmmconf.VZProbeResult{}, fmt.Errorf("make a test folder in %s: %w", base, err)
	}
	defer os.RemoveAll(dir)
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	out, err := runHelperCommand(pctx, vmmPath, helperCommand, "--probe", "--dir", dir, "--kernel", kernel)
	if err != nil {
		return vmmconf.VZProbeResult{}, fmt.Errorf("the helper test failed: %w", err)
	}
	return parseVZProbe(out)
}
