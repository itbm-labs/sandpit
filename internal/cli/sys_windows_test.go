package cli

import (
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsSignals(t *testing.T) {
	if got := signalName(os.Interrupt); got != "SIGINT" {
		t.Errorf("signalName(Interrupt) = %q", got)
	}
	if got := signalName(syscall.SIGTERM); got != "SIGTERM" {
		t.Errorf("signalName(SIGTERM) = %q", got)
	}
	if got := signalExit(os.Interrupt); got != 130 {
		t.Errorf("signalExit(Interrupt) = %d", got)
	}
	if got := signalExit(sigWinch); got != exitFailed {
		t.Errorf("signalExit(sigWinch) = %d", got)
	}
	if pollSize == nil {
		t.Error("no resize poll on Windows")
	}
}

func TestWindowsDetach(t *testing.T) {
	cmd := exec.Command("sandpitd.exe")
	detach(cmd)
	a := cmd.SysProcAttr
	if a == nil || a.CreationFlags&windows.DETACHED_PROCESS == 0 || a.CreationFlags&windows.CREATE_NEW_PROCESS_GROUP == 0 || !a.HideWindow {
		t.Fatalf("attributes %+v", a)
	}
	if got := a.CreationFlags&windows.CREATE_BREAKAWAY_FROM_JOB != 0; got != mayBreakAway() {
		t.Errorf("breakaway flag %v, mayBreakAway %v", got, mayBreakAway())
	}
}

func TestWindowsProcess(t *testing.T) {
	if !processAlive(os.Getpid()) {
		t.Error("this process does not run")
	}
	// terminate ends only sandpitd.
	if err := terminate(os.Getpid()); err == nil || !strings.Contains(err.Error(), "not sandpitd") {
		t.Errorf("terminate of the test process: %v", err)
	}
}
