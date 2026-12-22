package cli

import (
	"encoding/binary"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// WinHvPlatform.dll is in System32 when the Windows feature "Windows
// Hypervisor Platform" is on. NewLazySystemDLL loads it only from System32.
var (
	modWinHvPlatform     = windows.NewLazySystemDLL("WinHvPlatform.dll")
	procWHvGetCapability = modWinHvPlatform.NewProc("WHvGetCapability")
)

// whvCapabilityCodeHypervisorPresent is WHvCapabilityCodeHypervisorPresent.
// The capability is a BOOL.
const whvCapabilityCodeHypervisorPresent = 0

// checkHypervisor checks the Windows Hypervisor Platform: WinHvPlatform.dll
// loads, and WHvGetCapability tells that the hypervisor runs. It returns
// errWHPMissing or errHypervisorOff, or another error when the check
// cannot run. The openvmm probe of the daemon does the same check in the
// jail of a helper.
func checkHypervisor() error {
	if err := procWHvGetCapability.Find(); err != nil {
		return errWHPMissing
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
	if binary.LittleEndian.Uint32(buf[:4]) == 0 {
		return errHypervisorOff
	}
	return nil
}
