package microvm

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/itbm-labs/sandpit/internal/backend/helperproc"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// On macOS, the VMM is Virtualization.framework. The helper is
// "sandpit-vmm vz --config vmm.json" (package vmm/vz). It applies its own
// Seatbelt profile after the VM started. macOS has no network namespaces,
// so the helper has the network of the user until the profile applies; the
// profile then refuses all IP networks.

// helperKind is the kind of helper of this driver on macOS: the Backend of
// its hello, and the Kind of its vmm.json.
const helperKind = vmmconf.KindVZ

// backendName is the backend name of the driver on macOS.
const backendName = NameVZ

// helperCommand is the subcommand of sandpit-vmm that runs the helper of
// one microVM.
const helperCommand = "vz"

// kernelName is the guest kernel in LibDir (see VZKernelName).
var kernelName = VZKernelName(runtime.GOARCH)

// startProcess starts sandpit-vmm with args in a new session. The output
// goes to logf. With dieWithDaemon, the helper stops when the daemon ends:
// a builder VM must not run without the daemon. macOS has no parent death
// signal, so the helper gets vmmconf.EnvExitWithParent and watches its
// parent process. The helper of a sandbox continues to run when the daemon
// stops.
func startProcess(vmmPath string, args []string, logf *os.File, dieWithDaemon bool) (*exec.Cmd, error) {
	cmd := exec.Command(vmmPath, args...)
	cmd.Env = slices.Clone(helperEnv)
	if dieWithDaemon {
		cmd.Env = append(cmd.Env, vmmconf.EnvExitWithParent+"=1")
	}
	cmd.Dir = "/"
	cmd.Stdout = logf
	cmd.Stderr = logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd, nil
}

// runHelperCommand runs a short sandpit-vmm command (the probe) and
// returns its standard output. It keeps at most 1 MiB of the output and
// 64 KiB of the error output. It kills the command when ctx ends.
func runHelperCommand(ctx context.Context, vmmPath string, args ...string) ([]byte, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(vmmPath, args...)
	cmd.Env = slices.Clone(helperEnv)
	cmd.Dir = "/"
	cmd.Stdout = &limitedBuffer{buf: &stdout, max: 1 << 20}
	cmd.Stderr = &limitedBuffer{buf: &stderr, max: 64 << 10}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		<-done
		return nil, ctx.Err()
	}
	if err != nil {
		if msg := cleanText(strings.TrimSpace(stderr.String()), maxGuestText); msg != "" {
			return nil, fmt.Errorf("sandpit-vmm %s: %w: %s", args[0], err, msg)
		}
		return nil, fmt.Errorf("sandpit-vmm %s: %w", args[0], err)
	}
	return stdout.Bytes(), nil
}

// limitedBuffer keeps the first max bytes.
type limitedBuffer struct {
	buf *bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := l.max - l.buf.Len(); room > 0 {
		l.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// isHelper tells if pid is a running "sandpit-vmm vz --config cfg".
func isHelper(pid int, cfg string) bool { return helperproc.IsHelper(pid, helperCommand, cfg) }

// helperRunDir returns the runtime folder of the running helper pid of
// sandbox id, or "" when pid is no such helper. An earlier daemon can have
// started it with another runtime folder than run.
func helperRunDir(pid int, id, _ string) string {
	return helperproc.RuntimeDirOf(pid, helperCommand, id)
}

// dialSocket connects to the Unix socket p. It does not follow a link.
func dialSocket(ctx context.Context, p string) (net.Conn, error) {
	return helperproc.DialUnixNoFollow(ctx, p)
}

// killHelper kills the helper pid and all processes of its session. The
// helper is a session and process group leader. macOS ends the VMM
// process of Virtualization.framework with the helper.
func killHelper(pid int) {
	if pid <= 1 {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	_ = syscall.Kill(pid, syscall.SIGKILL)
}

// setVMM sets the guest kernel in vm.
func (d *driver) setVMM(vm *vmmconf.VM) error {
	k, err := d.findKernel()
	if err != nil {
		return err
	}
	vm.Kernel = k
	return nil
}

// findKernel finds the guest kernel: the setting microvm.kernel_path, else
// kernelName in LibDir. It returns the real path.
func (d *driver) findKernel() (string, error) {
	return findLib("the guest kernel ("+kernelName+")", d.settings().MicroVM.KernelPath, filepath.Join(d.libDir(), kernelName), "microvm.kernel_path")
}

// findLib returns the real path of the file of the setting, else of the
// default file def.
func findLib(what, setting, def, key string) (string, error) {
	p := setting
	if p == "" {
		p = def
	}
	real, err := realFile(p)
	switch {
	case err == nil:
		return real, nil
	case setting != "":
		return "", fmt.Errorf("%s at %s (the setting %s): %w", what, setting, key, err)
	default:
		return "", fmt.Errorf("%s is not installed: %w; install the complete Sandpit release, or set %s", what, err, key)
	}
}
