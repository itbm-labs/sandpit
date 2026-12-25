//go:build !unix && !windows

package cli

import (
	"errors"
	"os"
	"os/exec"
)

var (
	sigTerm  os.Signal = os.Interrupt
	sigWinch os.Signal
)

var forwardSignals = []os.Signal{os.Interrupt}

var endSignals = []os.Signal{os.Interrupt}

var sigHup os.Signal

func signalExit(os.Signal) int { return 130 }

func signalName(s os.Signal) string {
	if s == os.Interrupt {
		return "SIGINT"
	}
	return s.String()
}

func detach(*exec.Cmd) {}

func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	return err == nil && p != nil
}

func terminate(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	if err := p.Kill(); err != nil {
		return errors.New("cannot stop the daemon: " + err.Error())
	}
	return nil
}

func ownedByRoot(os.FileInfo) bool { return false }

// openShared opens a log file for reading. An open file does not block a
// rename or a remove on this system.
func openShared(name string) (*os.File, error) { return os.Open(name) }

// kill ends a process that does not act on terminate, which already kills.
func kill(pid int) error { return terminate(pid) }
