//go:build !windows

package openvmm

import "errors"

// errNeedsWindows tells that a check of the probe needs Windows.
var errNeedsWindows = errors.New("the openvmm helper needs Windows")

// checkWHP fails: the Windows Hypervisor Platform needs Windows.
func checkWHP() error { return errNeedsWindows }

// checkJail fails: the jail of the helper needs Windows.
func checkJail() error { return errNeedsWindows }
