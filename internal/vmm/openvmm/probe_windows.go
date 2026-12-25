package openvmm

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

var (
	modWinHvPlatform     = windows.NewLazySystemDLL("WinHvPlatform.dll")
	procWHvGetCapability = modWinHvPlatform.NewProc("WHvGetCapability")
	procIsProcessInJob   = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")
)

// whvCapabilityCodeHypervisorPresent is WHvCapabilityCodeHypervisorPresent.
// The capability is a BOOL.
const whvCapabilityCodeHypervisorPresent = 0

// checkWHP checks the Windows Hypervisor Platform: WinHvPlatform.dll
// loads, and WHvGetCapability tells that the hypervisor runs.
func checkWHP() error {
	if err := procWHvGetCapability.Find(); err != nil {
		return errors.New(`the Windows Hypervisor Platform is not installed; turn on the Windows feature "Windows Hypervisor Platform" and restart the computer`)
	}
	// The buffer is larger than the BOOL of this capability, because the
	// function can check the size against the whole WHV_CAPABILITY union.
	var buf [256]byte
	var written uint32
	r, _, _ := procWHvGetCapability.Call(whvCapabilityCodeHypervisorPresent,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), uintptr(unsafe.Pointer(&written)))
	if int32(r) < 0 {
		return fmt.Errorf("WHvGetCapability failed with HRESULT 0x%08x", uint32(r))
	}
	if *(*uint32)(unsafe.Pointer(&buf[0])) == 0 {
		return errors.New("the hypervisor does not run; turn on the Windows Hypervisor Platform and the virtualisation support of the firmware, and restart the computer")
	}
	return nil
}

// checkJail checks the jail of the probe from the inside: the token of the
// process is restricted or an AppContainer token, and the process is in a
// job object. The daemon starts the probe in the jail of the helper, so
// the test boot also shows that openvmm.exe works in that jail.
func checkJail() error {
	var t windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &t); err != nil {
		return fmt.Errorf("open the token of the probe: %w", err)
	}
	defer t.Close()
	info, err := winsec.ReadToken(t)
	if err != nil {
		return err
	}
	if !info.Restricted && !info.AppContainer {
		return errors.New("the probe does not run with a restricted token")
	}
	var in int32
	r, _, e := procIsProcessInJob.Call(uintptr(windows.CurrentProcess()), 0, uintptr(unsafe.Pointer(&in)))
	if r == 0 {
		return fmt.Errorf("check the job of the probe: %w", e)
	}
	if in == 0 {
		return errors.New("the probe does not run in a job object")
	}
	return nil
}
