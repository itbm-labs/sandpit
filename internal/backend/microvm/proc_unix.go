//go:build unix

package microvm

import (
	"os"

	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// The parts of the helper start that are the same on all Unix systems.
// proc_windows.go has the Windows forms.

// vmmProgram is the file name of the sandpit-vmm binary.
const vmmProgram = "sandpit-vmm"

// startHelperProcess starts sandpit-vmm with args (see startProcess of
// the system). On Unix, the jail of the helper is in vmm.json, so jail is
// not used.
func startHelperProcess(vmmPath string, args []string, logf *os.File, build bool, _ helperJail) (helperProc, error) {
	cmd, err := startProcess(vmmPath, args, logf, build)
	if err != nil {
		return helperProc{}, err
	}
	return helperProc{pid: cmd.Process.Pid, wait: cmd.Wait}, nil
}

// initDir is the last folder in which findTools looks for sandpit-init:
// LibDir.
func (d *driver) initDir() string { return d.libDir() }

// prepareJail returns the jail settings of the helper of a sandbox. On
// Unix, the helper makes its own jail, so prepareJail changes nothing.
func (d *driver) prepareJail(_, _, _ string, vm *vmmconf.VM) (helperJail, error) {
	return helperJail{memoryMiB: vm.MemoryMiB}, nil
}

// removeJail removes what prepareJail made for a sandbox. On Unix, there
// is nothing to remove.
func (d *driver) removeJail(_, _ string) error { return nil }
