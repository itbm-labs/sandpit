package gvisor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/diskspace"
	"github.com/itbm-labs/sandpit/internal/nsexec"
	"github.com/itbm-labs/sandpit/internal/userns"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// Timeouts of Check. Variables, so that tests can change them.
var (
	versionTimeout = 10 * time.Second
	probeTimeout   = 30 * time.Second
)

// Files that Check reads. Variables, so that tests can change them.
var (
	tunDevice          = "/dev/net/tun"
	procFilesystems    = "/proc/filesystems"
	maxUserNSFile      = "/proc/sys/user/max_user_namespaces"
	unprivUserNSFile   = "/proc/sys/kernel/unprivileged_userns_clone"
	apparmorUserNSFile = "/proc/sys/kernel/apparmor_restrict_unprivileged_userns"
	cgroupRoot         = "/sys/fs/cgroup"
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

// Check tells if the gVisor backend works on this host. It looks for the
// binaries and the host settings, and then runs "sandpit-vmm probe" in new
// namespaces, as Start does. Each problem in the reason tells the user what
// to do.
func (d *driver) Check(ctx context.Context) backend.Check {
	k := &checker{c: backend.Check{Name: Name, Limited: []string{"docker"}, Details: map[string]string{}}}
	var uts unix.Utsname
	if unix.Uname(&uts) == nil {
		k.detail("kernel", unix.ByteSliceToString(uts.Release[:]))
	}
	k.detail("platform", platform(d.settings()))

	if runsc, err := d.findRunsc(); err != nil {
		k.problem("%v", err)
	} else {
		k.detail("runsc", runsc)
		if v, err := runscVersion(ctx, runsc); err != nil {
			k.problem("runsc at %s does not run: %v; install the complete gVisor release again", runsc, err)
		} else {
			k.detail("runsc_version", v)
		}
	}
	vmmPath, verr := findBinary("sandpit-vmm", d.opts.VMMPath)
	if verr != nil {
		k.problem("%v; install the complete Sandpit release", verr)
	} else {
		k.detail("sandpit_vmm", vmmPath)
	}
	if p, err := findBinary("sandpit-init", d.opts.InitPath); err != nil {
		k.problem("%v; install the complete Sandpit release", err)
	} else {
		k.detail("sandpit_init", p)
	}
	checkTUN(k)
	if !hasFilesystem(procFilesystems, "overlay") {
		// The kernel can load the module on the first mount. The probe tells.
		k.detail("overlay", "not loaded yet")
	}

	plan, perr := userns.NewPlan()
	root := os.Geteuid() == 0
	cgroup := ""
	if root {
		cgroup = cgroupMode()
	}
	scopesOK, scopesWhy := false, ""
	if !root {
		scopesOK, scopesWhy = d.scopes.available()
	}
	limits, enforced := resourceLimits(root, cgroup, scopesOK, scopesWhy)
	k.detail("resource_limits", limits)
	if !enforced {
		k.c.Limited = append(k.c.Limited, FeatureResourceLimits)
	}
	if root {
		k.detail("mode", "root")
		checkRootOwnership(k)
	} else {
		k.detail("mode", "rootless")
		checkUserNamespaces(k)
		for _, tool := range []string{"newuidmap", "newgidmap"} {
			p, err := userns.FindTool(tool)
			if err != nil {
				k.problem("%v", err)
				continue
			}
			k.detail(tool, p)
			if !privilegedTool(p) {
				k.problem("%s is not setuid root and has no file capabilities, so it cannot write the ID maps; install the package of your distribution again (uidmap on Debian and Ubuntu, shadow-utils on Fedora)", p)
			}
		}
		if perr != nil {
			k.problem("%v", perr)
		} else {
			k.detail("subuid", fmt.Sprintf("%d:%d", plan.SubUID.Start, plan.SubUID.Count))
			k.detail("subgid", fmt.Sprintf("%d:%d", plan.SubGID.Start, plan.SubGID.Count))
		}
	}
	restricted := readTrim(apparmorUserNSFile) == "1"
	if restricted {
		k.detail("apparmor_userns", "restricted")
	}

	// The probe needs the helper binary and the plan, and it says little
	// more when the host already has problems.
	if len(k.problems) == 0 && verr == nil && perr == nil {
		if r, err := d.probe(ctx, vmmPath, plan); err != nil {
			msg := err.Error()
			if restricted && plan.Rootless {
				msg += "; " + apparmorAdvice(vmmPath)
			}
			k.problem("%s", msg)
		} else {
			k.detail("probe", "ok")
			checkLandlock(k, r.LandlockABI)
		}
	}
	k.c.Available = len(k.problems) == 0
	k.c.Reason = strings.Join(k.problems, "; ")
	return k.c
}

// FeatureHelperJail is the limited feature of a sandbox when the kernel has
// no Landlock: then only seccomp restricts the helper, and the helper has
// the file access of the host user. (A helper of a root daemon does not
// start with no Landlock.)
const FeatureHelperJail = "helper-jail"

// checkLandlock adds the landlock detail, and the helper-jail limited
// feature when the kernel has no Landlock. abi is the result of the probe.
func checkLandlock(k *checker, abi int) {
	if abi >= 1 {
		k.detail("landlock", "ABI "+strconv.Itoa(abi))
		return
	}
	k.detail("landlock", "not available: only seccomp restricts the helper of a sandbox, and the helper has the file access of this user; "+
		"use Linux 5.13 or later with landlock in the list of security modules (CONFIG_LSM or the lsm= boot option)")
	k.c.Limited = append(k.c.Limited, FeatureHelperJail)
}

// FeatureFileOwnership is the limited feature of a sandbox when the daemon
// runs as root. The guest then has no user namespace: root in the sandbox
// is root on the host for the files of the workspace and of the mounts
// that it can write to. The files that it makes there belong to root on
// the host, and can have the setuid bit.
const FeatureFileOwnership = "file-ownership"

// checkRootOwnership adds the file_ownership detail and the file-ownership
// limited feature of a root daemon.
func checkRootOwnership(k *checker) {
	k.detail("file_ownership", "the guest has the user IDs of the host: files that root makes in the sandbox belong to root on the host, "+
		"also with the setuid bit; do not run them on the host, and run the daemon as your user")
	k.c.Limited = append(k.c.Limited, FeatureFileOwnership)
}

// FeatureResourceLimits is the limited feature of a sandbox when runsc
// does not apply its CPU, memory and process limits. The disk limit of the
// manager still applies.
const FeatureResourceLimits = backend.FeatureResourceLimits

// resourceLimits returns the resource_limits detail of Check, and tells if
// the CPU, memory and process limits apply. root tells if the daemon runs
// as root, and cgroup is the result of cgroupMode. With no root, runsc
// applies no limits, and scopesOK and scopesWhy are the result of
// userScopes.available.
func resourceLimits(root bool, cgroup string, scopesOK bool, scopesWhy string) (detail string, enforced bool) {
	switch {
	case !root && scopesOK:
		return "enforced with a systemd user scope for each sandbox (cgroup v2)", true
	case !root:
		return "not enforced: the daemon has no root, so runsc applies no CPU, memory or process limits, and the daemon cannot use systemd user scopes: " + scopesWhy, false
	case cgroup == "":
		return "not enforced: runsc cannot write to the cgroup file system at " + cgroupRoot, false
	default:
		return "enforced with cgroup " + cgroup, true
	}
}

// runscVersion runs "runsc --version" and returns its first line.
func runscVersion(ctx context.Context, runsc string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, runsc, "--version")
	cmd.Env = nsexec.ChildEnv()
	cmd.Dir = "/"
	cmd.Stdout = &limitedBuffer{buf: &out, max: 4 << 10}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(out.String()); msg != "" {
			return "", fmt.Errorf("%w: %s", err, firstLine(msg))
		}
		return "", err
	}
	v := firstLine(strings.TrimSpace(out.String()))
	if v == "" {
		return "", errors.New("no version output")
	}
	return v, nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func checkTUN(k *checker) {
	fi, err := os.Stat(tunDevice)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		k.problem("%s does not exist; load the tun kernel module (modprobe tun) or, in a container, give it the device", tunDevice)
	case err != nil:
		k.problem("%s: %v", tunDevice, err)
	case fi.Mode()&fs.ModeCharDevice == 0:
		k.problem("%s is not a character device", tunDevice)
	default:
		if err := unix.Access(tunDevice, unix.R_OK|unix.W_OK); err != nil {
			k.problem("this user cannot open %s for reading and writing (%v); give all users read and write access to it (mode 0666, the usual setting)", tunDevice, err)
		}
	}
}

func checkUserNamespaces(k *checker) {
	if v := readTrim(maxUserNSFile); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n == 0 {
			k.problem("user namespaces are off; set the sysctl user.max_user_namespaces to a value above 0, for example 15000")
		}
	}
	if readTrim(unprivUserNSFile) == "0" {
		k.problem("user namespaces for users without root are off; set the sysctl kernel.unprivileged_userns_clone to 1")
	}
}

// privilegedTool tells if the ID map tool p can do its work: it must be
// setuid root or have file capabilities.
func privilegedTool(p string) bool {
	fi, err := os.Stat(p)
	if err != nil {
		return false
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Uid == 0 && fi.Mode()&fs.ModeSetuid != 0 {
		return true
	}
	n, err := unix.Getxattr(p, "security.capability", nil)
	return err == nil && n > 0
}

func apparmorAdvice(vmmPath string) string {
	return "AppArmor stops user namespaces for users without root (kernel.apparmor_restrict_unprivileged_userns is 1). " +
		"As root, write the file /etc/apparmor.d/sandpit-vmm with the text " +
		"'abi <abi/4.0>, include <tunables/global> profile sandpit-vmm " + vmmPath + " flags=(unconfined) { userns, }' " +
		"and run 'apparmor_parser -r /etc/apparmor.d/sandpit-vmm'"
}

// hasFilesystem tells if the kernel lists the file system type name.
func hasFilesystem(procFile, name string) bool {
	f, err := os.Open(procFile)
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) > 0 && fields[len(fields)-1] == name {
			return true
		}
	}
	return false
}

func readTrim(p string) string {
	data, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// cgroupMode tells if runsc can make the cgroup of a sandbox, and how:
// "v2" when the cgroup root is a writable cgroup v2 file system, "v1" when
// the memory controller of cgroup v1 is writable, and "" when runsc cannot
// apply limits.
func cgroupMode() string {
	var st unix.Statfs_t
	if err := unix.Statfs(cgroupRoot, &st); err != nil {
		return ""
	}
	if st.Type == unix.CGROUP2_SUPER_MAGIC {
		if unix.Access(cgroupRoot, unix.W_OK) == nil {
			return "v2"
		}
		return ""
	}
	mem := filepath.Join(cgroupRoot, "memory")
	if err := unix.Statfs(mem, &st); err != nil || st.Type != unix.CGROUP_SUPER_MAGIC {
		return ""
	}
	if unix.Access(mem, unix.W_OK) == nil {
		return "v1"
	}
	return ""
}

// probe runs "sandpit-vmm probe" in new namespaces, in a temporary folder
// on the file system of the sandbox disks.
func (d *driver) probe(ctx context.Context, vmmPath string, plan userns.Plan) (vmmconf.ProbeResult, error) {
	base := d.opts.Paths.SandboxesDir()
	if err := os.MkdirAll(base, 0o700); err != nil {
		return vmmconf.ProbeResult{}, fmt.Errorf("make %s: %w", base, err)
	}
	dir, err := os.MkdirTemp(base, ".probe-")
	if err != nil {
		return vmmconf.ProbeResult{}, fmt.Errorf("make a test folder in %s: %w", base, err)
	}
	defer func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), probeTimeout)
		defer cancel()
		_ = d.removeTrees(rctx, []string{dir})
	}()
	args := []string{"probe", "--dir", dir}
	if plan.Rootless {
		args = append(args, "--rootless")
	}
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	out, err := runVMM(pctx, vmmPath, true, plan, args...)
	if err != nil {
		return vmmconf.ProbeResult{}, fmt.Errorf("the helper test failed: %w", err)
	}
	var r vmmconf.ProbeResult
	if err := json.Unmarshal(bytes.TrimSpace(out), &r); err != nil {
		return vmmconf.ProbeResult{}, fmt.Errorf("the helper test gave bad output: %w", err)
	}
	return r, probeProblems(r, base, plan.Rootless)
}

// freeSpace is diskspace.Free, or a function of a test.
var freeSpace = diskspace.Free

// overlayProblem tells what to do when the helper could not mount an
// overlay file system in base. msg is the error text of the helper.
func overlayProblem(msg, base string, rootless bool) string {
	// A mount can also give ENOSPC, for the limit of the mounts of the
	// host, so look at the disk too.
	if strings.Contains(msg, syscall.ENOSPC.Error()) {
		if free, err := freeSpace(base); err == nil && free < diskspace.FullBytes {
			return diskspace.Message + ", so the helper cannot test its file system in " + base + " (" + msg + "); free some disk space, for example with sandpit rm NAME or sandpit template rm REF"
		}
	}
	msg = "the helper cannot mount an overlay file system in " + base + " (" + msg + "); put the Sandpit data folder on a local file system such as ext4, xfs or btrfs"
	if rootless {
		msg += ", and use Linux 5.11 or later, which lets users without root mount overlays"
	}
	return msg
}

// probeProblems turns a probe result into one error that tells what to do.
func probeProblems(r vmmconf.ProbeResult, base string, rootless bool) error {
	var p []string
	if !r.Caps {
		p = append(p, "the helper has no CAP_SYS_ADMIN in its namespaces")
	}
	if r.Mounts != "" {
		p = append(p, "the helper cannot make its mounts private: "+r.Mounts)
	}
	if r.TAP != "" {
		p = append(p, "the helper cannot make a TAP device in its network namespace ("+r.TAP+"); check that "+tunDevice+" works and that no security module stops it")
	}
	if r.Overlay != "" {
		p = append(p, overlayProblem(r.Overlay, base, rootless))
	}
	if r.Jail != "" {
		p = append(p, "the helper cannot apply its seccomp and Landlock jail: "+r.Jail)
	}
	if len(p) == 0 {
		return nil
	}
	return errors.New(strings.Join(p, "; "))
}
