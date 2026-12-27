package microvm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// Settings of Check. Variables, so that tests can change them.
var (
	// kvmDevice is the KVM device.
	kvmDevice = "/dev/kvm"
	// kvmCheck checks the KVM device.
	kvmCheck = checkKVM
	// probeTimeout limits the run of "sandpit-vmm probe --krun".
	probeTimeout = 30 * time.Second
)

const (
	// kvmAPIVersion is the KVM API version that libkrun needs.
	kvmAPIVersion = 12
	// kvmGetAPIVersion is the KVM_GET_API_VERSION ioctl, _IO(0xAE, 0x00).
	kvmGetAPIVersion = 0xAE00
	// maxProbeOutput limits the output of the probe that Check reads.
	maxProbeOutput = 64 << 10
)

// Limited features of a microVM sandbox. The names are the names of the
// gVisor backend.
const (
	// FeatureHelperJail is the limited feature of a sandbox when the
	// kernel has no Landlock: then only seccomp restricts the helper, and
	// the helper has the file access of the host user. (A helper of a
	// root daemon does not start with no Landlock.)
	FeatureHelperJail = "helper-jail"
	// FeatureFileOwnership is the limited feature of a sandbox when the
	// daemon runs as root: virtio-fs makes the files of the guest with the
	// user IDs of the guest. Files that root makes in the guest belong to
	// root on the host, also with the setuid bit.
	FeatureFileOwnership = "file-ownership"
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

// Check tells if the libkrun backend works on this host, and why not. It
// checks /dev/kvm, the binaries, libkrun, the guest kernel (libkrunfw) and
// the guest tools. Then it runs "sandpit-vmm probe --krun" in the
// namespaces of a helper: the probe checks the network namespace, loads
// libkrun, configures a test VM with no disks and applies the jail of the
// helper. The probe does not start the VM: libkrun 1.19 ends the whole
// process in krun_start_enter when /dev/kvm does not work. Each problem in
// the reason tells the user what to do.
//
// The VM applies the CPU and memory limits, and the guest runs a full
// Docker Engine, so Check reports neither the "docker" nor the
// "resource-limits" feature as limited.
func (d *driver) Check(ctx context.Context) backend.Check {
	k := &checker{c: backend.Check{Name: Name, Details: map[string]string{}}}
	var uts unix.Utsname
	if unix.Uname(&uts) == nil {
		k.detail("kernel", unix.ByteSliceToString(uts.Release[:]))
	}
	rootless := os.Geteuid() != 0
	if rootless {
		k.detail("mode", "rootless")
	} else {
		k.detail("mode", "root")
		k.detail("file_ownership", "the guest has the user IDs of the host in the shared folders: files that root makes in the sandbox belong to root on the host, "+
			"also with the setuid bit; do not run them on the host, and run the daemon as your user")
		k.c.Limited = append(k.c.Limited, FeatureFileOwnership)
	}

	kvmErr := kvmCheck(kvmDevice)
	if kvmErr != nil {
		k.problem("%v", kvmErr)
	} else {
		k.detail("kvm", kvmDevice)
	}
	vmmPath, verr := findBinary("sandpit-vmm", d.opts.VMMPath, d.libDir())
	if verr != nil {
		k.problem("%v; install the complete Sandpit release", verr)
	} else {
		k.detail("sandpit_vmm", vmmPath)
	}
	if p, err := findBinary("sandpit-init", d.opts.InitPath, d.libDir()); err != nil {
		k.problem("%v; install the complete Sandpit release", err)
	} else {
		k.detail("sandpit_init", p)
	}
	if p, err := d.findMke2fs(); err != nil {
		k.problem("%v", err)
	} else {
		k.detail("mke2fs", p)
	}
	lib, fw, lerr := d.findLibs()
	if lerr != nil {
		k.problem("%v", lerr)
	} else {
		k.detail("libkrun", lib)
		k.detail("libkrunfw", fw)
	}

	if verr == nil && lerr == nil {
		r, err := d.probe(ctx, vmmPath, lib, fw)
		if err != nil {
			k.problem("%v", err)
		} else {
			probeProblems(k, r, kvmErr == nil)
			checkLandlock(k, r.LandlockABI, rootless)
		}
	}
	k.c.Available = len(k.problems) == 0
	k.c.Reason = strings.Join(k.problems, "; ")
	return k.c
}

// probeProblems adds the problems of a probe result. kvmOK tells that the
// check of /dev/kvm of the daemon passed; otherwise the problem is already
// in the list.
func probeProblems(k *checker, r vmmconf.KrunProbeResult, kvmOK bool) {
	if r.OK() {
		k.detail("probe", "ok")
		return
	}
	if r.KVM != "" && kvmOK {
		k.problem("the helper cannot use KVM: %s", cleanText(r.KVM, maxGuestText))
	}
	if r.Network != "" {
		k.problem("the network namespace of the helper is not empty: %s", cleanText(r.Network, maxGuestText))
	}
	if r.Libkrun != "" {
		k.problem("the helper cannot load libkrun and libkrunfw: %s; install the libkrun files of the Sandpit release, "+
			"or set microvm.libkrun_path and microvm.kernel_path", cleanText(r.Libkrun, maxGuestText))
	}
	if r.Config != "" {
		k.problem("libkrun cannot configure a test VM: %s; install libkrun 1.19 of the Sandpit release", cleanText(r.Config, maxGuestText))
	}
	if r.Jail != "" {
		k.problem("the helper cannot apply its seccomp and Landlock jail: %s", cleanText(r.Jail, maxGuestText))
	}
}

// checkLandlock adds the landlock detail, and the helper-jail limited
// feature when the kernel has no Landlock. abi is the result of the probe.
// A helper of a root daemon needs Landlock: the probe then reports a jail
// problem.
func checkLandlock(k *checker, abi int, rootless bool) {
	if abi >= 1 {
		k.detail("landlock", "ABI "+strconv.Itoa(abi))
		return
	}
	k.detail("landlock", "not available: only seccomp restricts the helper of a sandbox, and the helper has the file access of this user; "+
		"use Linux 5.13 or later with landlock in the list of security modules (CONFIG_LSM or the lsm= boot option)")
	if rootless {
		k.c.Limited = append(k.c.Limited, FeatureHelperJail)
	}
}

// checkKVM checks the KVM device at path: it opens for reading and
// writing, and it has the KVM API version that libkrun needs. The texts
// are the texts of the helper.
func checkKVM(path string) error {
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	switch {
	case errors.Is(err, unix.ENOENT):
		return fmt.Errorf("%s does not exist, so this host cannot run microVMs. Turn on hardware virtualisation "+
			"(in a VM: nested virtualisation), and load the kvm module (kvm_intel or kvm_amd)", path)
	case errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM):
		return fmt.Errorf("cannot open %s for reading and writing: %w. Give the user of the daemon access to "+
			"the device, for example with the kvm group", path, err)
	case err != nil:
		return fmt.Errorf("cannot open %s: %w", path, err)
	}
	defer unix.Close(fd)
	v, err := unix.IoctlRetInt(fd, kvmGetAPIVersion)
	if err != nil {
		return fmt.Errorf("%s is not a KVM device: %w", path, err)
	}
	if v != kvmAPIVersion {
		return fmt.Errorf("%s has the KVM API version %d; libkrun needs version %d", path, v, kvmAPIVersion)
	}
	return nil
}

// probe runs "sandpit-vmm probe --krun" in the namespaces of a helper, in
// a new folder in the runtime folder. The runtime folder has a short path,
// so that the test socket of the probe fits a Unix socket address.
func (d *driver) probe(ctx context.Context, vmmPath, lib, fw string) (vmmconf.KrunProbeResult, error) {
	base := d.opts.Paths.RuntimeDir
	if err := os.MkdirAll(base, 0o700); err != nil {
		return vmmconf.KrunProbeResult{}, fmt.Errorf("make %s: %w", base, err)
	}
	dir, err := os.MkdirTemp(base, ".krun-probe-")
	if err != nil {
		return vmmconf.KrunProbeResult{}, fmt.Errorf("make a test folder in %s: %w", base, err)
	}
	defer os.RemoveAll(dir)
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	out, err := runHelperCommand(pctx, vmmPath, "probe", "--krun", "--dir", dir, "--libkrun", lib, "--libkrunfw", fw)
	if err != nil {
		return vmmconf.KrunProbeResult{}, fmt.Errorf("the helper test failed: %w", err)
	}
	return parseProbe(out)
}

// parseProbe reads the output of "sandpit-vmm probe --krun": one JSON
// object. The error does not quote the output.
func parseProbe(out []byte) (vmmconf.KrunProbeResult, error) {
	var r vmmconf.KrunProbeResult
	if len(out) > maxProbeOutput {
		return r, fmt.Errorf("the helper test gave %d bytes of output; the limit is %d", len(out), maxProbeOutput)
	}
	// The result must be a JSON object. The decoder takes "null" as a
	// zero result, and a zero result has no problems, so the check would
	// pass with no test.
	out = bytes.TrimSpace(out)
	if len(out) == 0 || out[0] != '{' {
		return vmmconf.KrunProbeResult{}, errors.New("the helper test gave output that is not a JSON result")
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	if err := dec.Decode(&r); err != nil {
		return vmmconf.KrunProbeResult{}, errors.New("the helper test gave output that is not a JSON result")
	}
	if dec.More() {
		return vmmconf.KrunProbeResult{}, errors.New("the helper test gave more than one JSON result")
	}
	if r.LandlockABI < 0 || r.LandlockABI > 1000 {
		return vmmconf.KrunProbeResult{}, fmt.Errorf("the helper test gave the bad Landlock ABI %d", r.LandlockABI)
	}
	return r, nil
}
