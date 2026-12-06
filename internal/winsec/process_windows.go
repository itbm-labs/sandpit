package winsec

import (
	"errors"
	"fmt"
	"math"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// validPID tells if pid can be a Windows process ID. Process 0 is the
// idle process of the system.
func validPID(pid int) bool { return pid > 0 && uint64(pid) <= math.MaxUint32 }

// ProcessAlive tells if the process with the ID pid runs. A process that
// this process may not open, for example a process of another user, counts
// as running.
func ProcessAlive(pid int) bool {
	if !validPID(pid) {
		return false
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	defer windows.CloseHandle(h)
	// A handle can stay open after the process ended; the process object
	// is signalled then.
	ev, err := windows.WaitForSingleObject(h, 0)
	return err != nil || ev == uint32(windows.WAIT_TIMEOUT)
}

// ProcessImage returns the full path of the program of the process with
// the ID pid, for example C:\Program Files\Sandpit\bin\sandpitd.exe.
func ProcessImage(pid int) (string, error) {
	if !validPID(pid) {
		return "", fmt.Errorf("bad process ID %d", pid)
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return "", fmt.Errorf("open process %d: %w", pid, err)
	}
	defer windows.CloseHandle(h)
	return imageOf(h)
}

// imageOf returns the full path of the program of an open process.
func imageOf(h windows.Handle) (string, error) {
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return "", fmt.Errorf("read the program of the process: %w", err)
	}
	return windows.UTF16ToString(buf[:n]), nil
}

// TerminateProgram ends the process with the ID pid with TerminateProcess
// and exit code 1, but only when the base name of its program is name
// (the case and a .exe suffix do not matter). Windows soon gives the ID of
// an ended process to a new process, so the check and the end use the
// same process handle.
func TerminateProgram(pid int, name string) error {
	if !validPID(pid) {
		return fmt.Errorf("bad process ID %d", pid)
	}
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return fmt.Errorf("open process %d: %w", pid, err)
	}
	defer windows.CloseHandle(h)
	img, err := imageOf(h)
	if err != nil {
		return err
	}
	if !SameProgram(img, name) {
		return fmt.Errorf("process %d runs %s, not %s", pid, filepath.Base(img), name)
	}
	if err := windows.TerminateProcess(h, 1); err != nil {
		return fmt.Errorf("end process %d: %w", pid, err)
	}
	return nil
}
