//go:build unix

package hostopen

import (
	"runtime"
	"syscall"
)

// macOpen is the program that opens a URL on macOS.
const macOpen = "/usr/bin/open"

// systemCommands returns the program of the system that opens a URL:
// /usr/bin/open on macOS, and xdg-open from the PATH on the other Unix
// systems. On Linux, /usr/bin/open can be another program (openvt), so
// Open never uses it there.
func systemCommands(lookPath func(string) (string, error), _ func(string) string) [][]string {
	if runtime.GOOS == "darwin" {
		return [][]string{{macOpen}}
	}
	p, err := lookPath("xdg-open")
	if err != nil {
		return nil
	}
	return [][]string{{p}}
}

// sysProcAttr puts the program in its own process group, so that a signal
// to the group of the daemon (for example Ctrl-C in a terminal) does not
// stop a browser that it started.
func sysProcAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setpgid: true} }

// checkProgram accepts each program. Only Windows runs some programs
// through a shell (see the package documentation).
func checkProgram(string) error { return nil }
