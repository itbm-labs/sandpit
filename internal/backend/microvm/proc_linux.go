package microvm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/itbm-labs/sandpit/internal/backend/helperproc"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// helperKind is the kind of helper of this driver on Linux: the Backend
// of its hello, and the Kind of its vmm.json.
const helperKind = vmmconf.KindLibkrun

// backendName is the backend name of the driver on Linux.
const backendName = Name

// helperCommand is the subcommand of sandpit-vmm that runs the helper of
// one microVM.
const helperCommand = "krun"

// helperSysProcAttr returns the process attributes of the helper and of
// the probe. A variable, so that tests can start a fake helper without new
// namespaces.
var helperSysProcAttr = vmmconf.KrunSysProcAttr

// startProcess starts sandpit-vmm with args in a new session and a new
// network namespace (see vmmconf.KrunSysProcAttr). The output goes to
// logf. With dieWithDaemon, the kernel kills the process when the daemon
// ends: a builder VM must not run without the daemon. The helper of a
// sandbox continues to run when the daemon stops.
func startProcess(vmmPath string, args []string, logf *os.File, dieWithDaemon bool) (*exec.Cmd, error) {
	cmd := exec.Command(vmmPath, args...)
	cmd.Env = slices.Clone(helperEnv)
	cmd.Dir = "/"
	cmd.Stdout = logf
	cmd.Stderr = logf
	cmd.SysProcAttr = helperSysProcAttr(os.Geteuid() != 0)
	if dieWithDaemon {
		cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL
	}
	if err := cmd.Start(); err != nil {
		return nil, namespaceHint(err)
	}
	return cmd, nil
}

// namespaceHint adds advice to an error of a start in new namespaces. Here
// ENOSPC is the limit of the user for namespaces, and not a full disk, so
// the error does not keep its kind.
func namespaceHint(err error) error {
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EUSERS) {
		return fmt.Errorf("%v; the host does not allow new user and network namespaces for this user", err)
	}
	return err
}

// runHelperCommand runs a short sandpit-vmm command (the probe) as
// startProcess does, and returns its standard output. It keeps at most
// 1 MiB of the output and 64 KiB of the error output. It kills the command
// when ctx ends.
func runHelperCommand(ctx context.Context, vmmPath string, args ...string) ([]byte, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(vmmPath, args...)
	cmd.Env = slices.Clone(helperEnv)
	cmd.Dir = "/"
	cmd.Stdout = &limitedBuffer{buf: &stdout, max: 1 << 20}
	cmd.Stderr = &limitedBuffer{buf: &stderr, max: 64 << 10}
	cmd.SysProcAttr = helperSysProcAttr(os.Geteuid() != 0)
	if err := cmd.Start(); err != nil {
		return nil, namespaceHint(err)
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

// isHelper tells if pid is a running "sandpit-vmm krun --config cfg".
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
// helper is a session and process group leader.
func killHelper(pid int) {
	if pid <= 1 {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	_ = syscall.Kill(pid, syscall.SIGKILL)
}

// setVMM sets the libraries of libkrun in vm.
func (d *driver) setVMM(vm *vmmconf.VM) error {
	lib, fw, err := d.findLibs()
	if err != nil {
		return err
	}
	vm.Libkrun, vm.Libkrunfw = lib, fw
	return nil
}

// Library names in LibDir.
const (
	libkrunName   = "libkrun.so.1"
	libkrunfwName = "libkrunfw.so.5"
)

// findLibs finds libkrun and libkrunfw (the guest kernel): the settings
// microvm.libkrun_path and microvm.kernel_path, else the files in LibDir.
// It returns the real paths.
func (d *driver) findLibs() (libkrun, libkrunfw string, err error) {
	s := d.settings().MicroVM
	if libkrun, err = findLib("libkrun", s.LibkrunPath, filepath.Join(d.libDir(), libkrunName), "microvm.libkrun_path"); err != nil {
		return "", "", err
	}
	if libkrunfw, err = findLib("the guest kernel (libkrunfw)", s.KernelPath, filepath.Join(d.libDir(), libkrunfwName), "microvm.kernel_path"); err != nil {
		return "", "", err
	}
	return libkrun, libkrunfw, nil
}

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
		return "", fmt.Errorf("%s is not installed: %w; install the libkrun files of the Sandpit release, or set %s", what, err, key)
	}
}
