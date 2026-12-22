//go:build !windows

package openvmm

import "syscall"

// sysProcAttr returns the process attributes of the child. Only Windows
// needs some; other systems run the helper only in tests.
func sysProcAttr() *syscall.SysProcAttr { return nil }

// takeJob does nothing: only Windows has job objects.
func takeJob() error { return nil }
