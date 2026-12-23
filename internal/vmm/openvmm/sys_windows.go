package openvmm

import (
	"syscall"

	"golang.org/x/sys/windows"

	"github.com/itbm-labs/sandpit/internal/winjail"
)

// sysProcAttr returns the process attributes of openvmm.exe: no console
// (DETACHED_PROCESS), so that no console host process starts in the job.
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS}
}

// takeJob keeps the handle of the job object that the daemon gave to the
// helper (winjail.EnvJob). The helper never closes it: Windows closes it
// when the helper ends, and the job then ends openvmm.exe. A helper that
// the daemon starts with no job handle, for example a builder VM, gets no
// error.
func takeJob() error {
	_, err := winjail.TakeJob()
	return err
}
