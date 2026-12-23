package microvm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
	"github.com/itbm-labs/sandpit/internal/vmm/vmspec"
	"github.com/itbm-labs/sandpit/internal/winjail"
)

// Settings of Check. Variables, so that tests can change them.
var (
	// probeTimeout limits the run of "sandpit-vmm openvmm --probe". The
	// probe boots a test VM.
	probeTimeout = 60 * time.Second
)

// maxProbeOutput limits the output of the probe that Check reads.
const maxProbeOutput = 64 << 10

// FeatureHelperJail is the limited feature of a sandbox when the helper
// runs with no AppContainer: then a restricted token and a job object
// restrict the helper, and the helper keeps the file access of the host
// user. The name is the name of the other backends.
const FeatureHelperJail = "helper-jail"

// checker collects the results of Check.
type checker struct {
	c        backend.Check
	problems []string
}

func (k *checker) problem(format string, args ...any) {
	k.problems = append(k.problems, fmt.Sprintf(format, args...))
}

func (k *checker) detail(key, value string) { k.c.Details[key] = value }

// Check tells if the openvmm backend works on this host, and why not. It
// checks the architecture, the binaries, the guest kernel, the guest tools
// and the folders of Sandpit. Then it runs "sandpit-vmm openvmm --probe"
// in the jail of a helper: the probe checks the Windows Hypervisor
// Platform and openvmm.exe, boots a test VM with the guest kernel, and
// checks its own jail. Each problem in the reason tells the user what to
// do.
//
// The VM applies the CPU and memory limits, and the guest runs a full
// Docker Engine, so Check reports neither the "docker" nor the
// "resource-limits" feature as limited. With no AppContainer, Check
// reports the "helper-jail" feature as limited.
func (d *driver) Check(ctx context.Context) backend.Check {
	k := &checker{c: backend.Check{Name: backendName, Details: map[string]string{}}}
	arch := runtime.GOARCH
	k.detail("arch", arch)
	if _, ok := guestMachines[arch]; !ok {
		k.problem("the openvmm backend needs an x64 or Arm64 computer, not %s", arch)
	}
	appContainer := d.settings().WindowsAppContainerEnabled()

	vmmPath, verr := findBinary(vmmProgram, d.opts.VMMPath, d.libDir())
	if verr != nil {
		k.problem("%v; install the complete Sandpit release", verr)
	} else {
		k.detail("sandpit_vmm", vmmPath)
	}
	if p, err := findBinary("sandpit-init", d.opts.InitPath, d.initDir()); err != nil {
		k.problem("%v; install the complete Sandpit release", err)
	} else if err := checkGuestBinaryArch(p, arch); err != nil {
		k.problem("sandpit-init at %s: %v; install sandpit-init for linux/%s of the Sandpit release", p, err, arch)
	} else {
		k.detail("sandpit_init", p)
	}
	if p, err := d.findMke2fs(); err != nil {
		k.problem("%v", err)
	} else if err := checkGuestBinaryArch(p, arch); err != nil {
		k.problem("the mke2fs of the guest tools at %s: %v; install the complete Sandpit release", p, err)
	} else {
		k.detail("mke2fs", p)
	}
	exe, oerr := d.findOpenVMM()
	if oerr != nil {
		k.problem("%v", oerr)
	} else {
		k.detail("openvmm", exe)
	}
	kernel, kerr := d.findKernel()
	if kerr == nil {
		if kerr = checkKernelFor(kernel, arch); kerr != nil {
			kerr = fmt.Errorf("the guest kernel at %s: %w; install the %s of the Sandpit release, or set microvm.kernel_path", kernel, kerr, kernelName())
		}
	}
	if kerr != nil {
		k.problem("%v", kerr)
	} else {
		k.detail("kernel", kernel)
	}
	perr := d.checkPaths(k)

	if verr == nil && oerr == nil && kerr == nil && perr == nil {
		r, err := d.probe(ctx, vmmPath, kernel, exe, appContainer)
		if err != nil {
			k.problem("%v", err)
		} else {
			openVMMProbeProblems(k, r)
		}
	}
	if appContainer {
		k.detail("appcontainer", "on")
	} else {
		k.detail("appcontainer", "off: a restricted token and a job object restrict the helper of a sandbox, "+
			"and the helper has the file access of this user; set microvm.windows_appcontainer to true "+
			"when the check passes with it")
		k.c.Limited = append(k.c.Limited, FeatureHelperJail)
	}
	k.c.Available = len(k.problems) == 0
	k.c.Reason = strings.Join(k.problems, "; ")
	return k.c
}

// errBadPaths tells that checkPaths found a problem.
var errBadPaths = errors.New("the folders of Sandpit cannot be used")

// checkPaths checks the data and runtime folders against the rules of the
// command line of openvmm.exe (see vmmconf.Config.checkOpenVMMPaths). The
// longest socket paths are those of a builder VM.
func (d *driver) checkPaths(k *checker) error {
	bad := false
	for _, f := range []struct{ what, path, key string }{
		{"data", d.opts.Paths.DataDir, "SANDPIT_DATA_DIR"},
		{"runtime", d.opts.Paths.RuntimeDir, "SANDPIT_RUNTIME_DIR"},
	} {
		if strings.ContainsAny(f.path, ",;=") {
			k.problem("the %s folder %s has a comma, a semicolon or an equals sign, which OpenVMM cannot use in a path; set %s to another folder",
				f.what, f.path, f.key)
			bad = true
		}
	}
	run := filepath.Join(d.opts.Paths.RuntimeDir, buildDirName, "000000000000", "run", vmmconf.GuestDir)
	for _, s := range []struct {
		name string
		max  int
	}{
		{vmmconf.AgentSocket, vmspec.MaxSocketPath},
		{vmmconf.ConsoleSocket, vmmconf.OpenVMMMaxSocketPath},
		{vmmconf.VsockSocket, vmmconf.OpenVMMMaxSocketPath},
	} {
		if p := filepath.Join(run, s.name); len(p) > s.max {
			k.problem("the runtime folder %s is too long: the socket path %s has more than %d bytes, which is too long for a Unix socket; "+
				"set SANDPIT_RUNTIME_DIR to a folder with a shorter path", d.opts.Paths.RuntimeDir, p, s.max)
			bad = true
			break
		}
	}
	if bad {
		return errBadPaths
	}
	return nil
}

// probe runs "sandpit-vmm openvmm --probe" in a new folder in the runtime
// folder. The runtime folder has a short path, so that the sockets of the
// test VM fit a Unix socket address. With appContainer, the probe runs in
// the AppContainer profile of the probe, as the helper of a sandbox does.
func (d *driver) probe(ctx context.Context, vmmPath, kernel, exe string, appContainer bool) (vmmconf.OpenVMMProbeResult, error) {
	base := d.opts.Paths.RuntimeDir
	if err := os.MkdirAll(base, 0o700); err != nil {
		return vmmconf.OpenVMMProbeResult{}, fmt.Errorf("make %s: %w", base, err)
	}
	dir, err := os.MkdirTemp(base, ".ovm-")
	if err != nil {
		return vmmconf.OpenVMMProbeResult{}, fmt.Errorf("make a test folder in %s: %w", base, err)
	}
	defer os.RemoveAll(dir)
	profile := ""
	if appContainer {
		name, err := winjail.ProfileName("probe")
		if err != nil {
			return vmmconf.OpenVMMProbeResult{}, err
		}
		sid, err := winjail.EnsureProfile(name)
		if err != nil {
			return vmmconf.OpenVMMProbeResult{}, fmt.Errorf("the AppContainer of the helper test: %w", err)
		}
		defer func() { _ = winjail.DeleteProfile(name) }()
		aclMu.Lock()
		err = winjail.Grant(dir, sid, true)
		aclMu.Unlock()
		if err != nil {
			return vmmconf.OpenVMMProbeResult{}, fmt.Errorf("give the AppContainer of the helper test access to %s: %w", dir, err)
		}
		profile = name
	}
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	out, err := runHelperCommand(pctx, vmmPath, profile, helperCommand, "--probe", "--dir", dir, "--kernel", kernel, "--openvmm", exe)
	if err != nil {
		return vmmconf.OpenVMMProbeResult{}, fmt.Errorf("the helper test failed: %w", err)
	}
	return parseOpenVMMProbe(out)
}
