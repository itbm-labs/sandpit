//go:build !cgo

package vmm

import "github.com/landlock-lsm/go-landlock/landlock"

// psxRules returns no rules: without cgo, the psx package uses
// syscall.AllThreadsSyscall, which does not read /proc.
func psxRules() []landlock.Rule { return nil }

// holdPsxTaskDir does nothing: see psxRules.
func holdPsxTaskDir() (release func()) { return func() {} }
