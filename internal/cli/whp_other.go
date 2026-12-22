//go:build !windows

package cli

import "errors"

// checkHypervisor checks the Windows Hypervisor Platform, which only
// Windows has. Doctor runs the check only on Windows.
func checkHypervisor() error {
	return errors.New("the Windows Hypervisor Platform needs Windows")
}
