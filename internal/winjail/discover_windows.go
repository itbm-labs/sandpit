package winjail

import (
	"math"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"

	"github.com/itbm-labs/sandpit/internal/backend/helperproc"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
	"github.com/itbm-labs/sandpit/internal/winsec"
)

// clockSlack allows for a small step of the clock between the start of
// the helper and the write of its PID file.
const clockSlack = 2 * time.Second

// IsHelper tells if pid is a running "<exe> <subcommand> --config
// <config>" process that started before it wrote its PID file. The
// checks:
//   - The program of the process is exe. When exe is an absolute path,
//     the full path must match (the case does not matter); else only the
//     base name must match, with or without .exe.
//   - The command line matches (helperproc.IsHelper).
//   - The PID file (vmmconf.PIDFile) in the folder of config names pid,
//     and the process started before the last write of that file. A new
//     process with an old process ID started later.
//
// After a daemon restart, the driver uses IsHelper to find the helpers
// that still run.
func IsHelper(pid int, exe, subcommand, config string) bool {
	if pid <= 0 || uint64(pid) > math.MaxUint32 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	if ev, err := windows.WaitForSingleObject(h, 0); err != nil || ev != uint32(windows.WAIT_TIMEOUT) {
		return false
	}
	img, err := imageOf(h)
	if err != nil || !sameExe(img, exe) {
		return false
	}
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil {
		return false
	}
	fpid, mtime, err := helperproc.ReadPIDFile(filepath.Join(filepath.Dir(config), vmmconf.PIDFile))
	if err != nil || fpid != pid || time.Unix(0, created.Nanoseconds()).After(mtime.Add(clockSlack)) {
		return false
	}
	return helperproc.IsHelper(pid, subcommand, config)
}

// sameExe tells if the program path img is the program exe (see
// IsHelper).
func sameExe(img, exe string) bool {
	if filepath.IsAbs(exe) {
		return strings.EqualFold(filepath.Clean(img), filepath.Clean(exe))
	}
	return winsec.SameProgram(img, exe)
}

// imageOf returns the full path of the program of an open process.
func imageOf(h windows.Handle) (string, error) {
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return "", err
	}
	return windows.UTF16ToString(buf[:n]), nil
}

// Terminate ends the helper process pid with TerminateProcess, but only
// when its program is HelperProgram (sandpit-vmm.exe). The check and the
// end use one process handle, so a new process with the same ID is safe.
// The helper holds the only handle to its job (Config.PassJob), so the
// job closes with the helper, and Windows also ends openvmm.exe
// (JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE).
func Terminate(pid int) error {
	return winsec.TerminateProgram(pid, HelperProgram)
}
