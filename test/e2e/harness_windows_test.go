//go:build e2e && windows

package e2e

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The parts of the harness that differ between Unix and Windows. The Unix
// versions are in harness_unix_test.go.

// exeSuffix is the file name suffix of a host program.
const exeSuffix = ".exe"

// runtimeBase is the folder for the runtime folders of the daemons: ""
// is the temporary folder of the user (%TEMP%). The daemon refuses a
// runtime folder that another user can change, and the temporary folder
// in the profile of the user is private. The sockets of a sandbox are
// AF_UNIX sockets in the runtime folder, and their paths must be shorter
// than 108 bytes, so the temporary folder must have a short path.
const runtimeBase = ""

// daemonDir is the working folder of each daemon: the root folder of the
// system drive. Windows does not let a program remove a folder that is
// the working folder of a process.
var daemonDir = cmpOr(os.Getenv("SystemDrive"), "C:") + `\`

// cmpOr returns a, or b when a is empty.
func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// daemonProcAttr returns the process attributes of a daemon: a process
// group of its own, so that a Ctrl-C or Ctrl-Break on the test does not
// reach the daemon, and the cleanup can still remove the sandboxes.
func daemonProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

// homeEnv returns the variables that give a daemon and its CLI commands
// the home folder home. Go programs on Windows read USERPROFILE, and Git
// for Windows reads HOME.
func homeEnv(home string) []string { return []string{"HOME=" + home, "USERPROFILE=" + home} }

// homeVar tells if the variable key names the home folder. env removes
// these variables of the test process. Windows variable names do not
// depend on case.
func homeVar(key string) bool {
	return strings.EqualFold(key, "HOME") || strings.EqualFold(key, "USERPROFILE")
}

// isExecutableFile tells if the file info is of a file that the user can
// run. Windows has no executable bit, so each regular file counts.
func isExecutableFile(fi os.FileInfo) bool { return fi.Mode().IsRegular() }

// prepareSecretStore writes an empty secret file into the config folder
// of a new daemon (p is the file). A daemon keeps using a secret file that
// exists, so the secrets of the test daemons stay out of the Credential
// Manager of the user, where all daemons of the user would share them.
func prepareSecretStore(p string) error {
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return f.Close()
}

// sendStop stops the daemon process p. Windows has no SIGTERM, so for
// SIGTERM the daemon gets the request POST /v1/system/shutdown (sandpit
// daemon stop does the same). This stops the daemon as SIGTERM does on
// Unix. Any other signal ends the process with TerminateProcess, as a
// crash does.
func sendStop(d *Daemon, p *os.Process, sig syscall.Signal) error {
	if sig != syscall.SIGTERM {
		return p.Kill()
	}
	ctx, cancel := context.WithTimeout(context.Background(), daemonStopTimeout)
	defer cancel()
	if err := d.Client().ShutdownDaemon(ctx); err != nil {
		return fmt.Errorf("POST /v1/system/shutdown: %w", err)
	}
	return nil
}

// reload makes the daemon read the settings and the policy again. Windows
// has no SIGHUP, so the daemon restarts. The sandboxes keep running while
// the daemon restarts.
func (d *Daemon) reload(t testing.TB) {
	t.Helper()
	t.Logf("Windows has no reload signal: daemon %s restarts to read the settings and the policy again", d.Name)
	d.Restart(t)
}

// maxCommandLine limits the buffer for the command line of a process.
// Windows limits a command line to 32767 UTF-16 code units; the buffer
// also holds the UNICODE_STRING header.
const maxCommandLine = 64<<10 + 64

// allProcesses returns the host processes with their command lines. It
// leaves out the processes that this user cannot open.
func allProcesses() []proc {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snap)
	self := uint32(os.Getpid())
	var out []proc
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		if e.ProcessID == 0 || e.ProcessID == self {
			continue
		}
		cl, err := commandLineOf(e.ProcessID)
		if err != nil || cl == "" {
			continue
		}
		out = append(out, proc{pid: int(e.ProcessID), cmdline: cl})
	}
	return out
}

// commandLineOf returns the command line of the process pid.
func commandLineOf(pid uint32) (string, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	n := uint32(4 << 10)
	for {
		buf := make([]byte, n)
		var ret uint32
		err := windows.NtQueryInformationProcess(h, windows.ProcessCommandLineInformation, unsafe.Pointer(&buf[0]), n, &ret)
		if err == nil {
			return unicodeString(buf, ret)
		}
		if ret <= n || ret > maxCommandLine {
			return "", err
		}
		n = ret
	}
}

// unicodeString reads the UNICODE_STRING at the start of buf. Its text
// must lie in the first ret bytes of buf.
func unicodeString(buf []byte, ret uint32) (string, error) {
	hdr := unsafe.Sizeof(windows.NTUnicodeString{})
	if uintptr(ret) < hdr || int(ret) > len(buf) {
		return "", errors.New("the command line has a bad size")
	}
	us := (*windows.NTUnicodeString)(unsafe.Pointer(&buf[0]))
	if us.Length == 0 {
		return "", nil
	}
	start := uintptr(unsafe.Pointer(&buf[0]))
	text := uintptr(unsafe.Pointer(us.Buffer))
	if us.Length%2 != 0 || text < start+hdr || text-start+uintptr(us.Length) > uintptr(ret) {
		return "", errors.New("the command line is outside its buffer")
	}
	off := text - start
	return windows.UTF16ToString(unsafe.Slice((*uint16)(unsafe.Pointer(&buf[off])), us.Length/2)), nil
}

// hasPath tells if the command line cl has the path prefix substr.
// Windows file names do not depend on case.
func hasPath(cl, substr string) bool {
	return strings.Contains(strings.ToLower(cl), strings.ToLower(substr))
}

// killPID ends the process pid with TerminateProcess.
func killPID(pid int) { _ = killProcessGroup(pid) }

// killProcessGroup ends the process pid with TerminateProcess. Windows
// has no process groups that a signal reaches. The helper of a sandbox
// holds the only handle to its job object, so the end of the helper also
// ends openvmm.exe.
func killProcessGroup(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	defer p.Release()
	return p.Kill()
}

// fileOwnerIDs returns -1 and -1: Windows files have an owner SID, not a
// UID and a GID. os.Getuid and os.Getgid also return -1 on Windows, so a
// test that compares the owner with the test user sees the same values.
func fileOwnerIDs(os.FileInfo) (uid, gid int) { return -1, -1 }
