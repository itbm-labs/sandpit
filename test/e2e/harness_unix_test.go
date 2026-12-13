//go:build e2e && unix

package e2e

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The parts of the harness that differ between Unix and Windows. The
// Windows versions are in harness_windows_test.go.

// exeSuffix is the file name suffix of a host program.
const exeSuffix = ""

// runtimeBase is the folder for the runtime folders of the daemons. Unix
// socket paths must be shorter than 108 bytes (104 on macOS), and the
// runtime folder holds the sockets of each sandbox. TMPDIR can be long, so
// the runtime folders are in /tmp.
const runtimeBase = "/tmp"

// daemonDir is the working folder of each daemon. The root folder keeps
// no folder of a test in use.
const daemonDir = "/"

// daemonProcAttr returns the process attributes of a daemon: a process
// group of its own, so that a Ctrl-C on the test does not reach the
// daemon, and the cleanup can still remove the sandboxes.
func daemonProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// homeEnv returns the variables that give a daemon and its CLI commands
// the home folder home.
func homeEnv(home string) []string { return []string{"HOME=" + home} }

// homeVar tells if the variable key names the home folder. env removes
// these variables of the test process.
func homeVar(key string) bool { return key == "HOME" }

// isExecutableFile tells if the file info is of a file that the user can
// run: a regular file with an executable bit.
func isExecutableFile(fi os.FileInfo) bool {
	return fi.Mode().IsRegular() && fi.Mode()&0o111 != 0
}

// prepareSecretStore prepares the secret store of a new daemon. The
// harness removes DBUS_SESSION_BUS_ADDRESS from the environment, so a
// daemon on Linux cannot reach the Secret Service and keeps its secrets in
// a file in its own folders.
func prepareSecretStore(string) error { return nil }

// sendStop sends sig to the daemon process p: SIGTERM stops the daemon,
// and SIGKILL ends it as a crash does.
func sendStop(_ *Daemon, p *os.Process, sig syscall.Signal) error {
	return p.Signal(sig)
}

// reload sends SIGHUP and waits until the log shows that the daemon read
// the settings and the policy again.
func (d *Daemon) reload(t testing.TB) {
	t.Helper()
	pid := d.PID()
	if pid == 0 {
		t.Fatalf("reload daemon %s: it does not run", d.Name)
	}
	from := d.logSize()
	if err := syscall.Kill(pid, syscall.SIGHUP); err != nil {
		t.Fatalf("reload daemon %s: %v", d.Name, err)
	}
	Poll(t, 30*time.Second, "the daemon reloads", func() error {
		s := d.logTail(from)
		if strings.Contains(s, `"policy reloaded"`) || strings.Contains(s, `"reload the policy`) {
			return nil
		}
		return errors.New("no reload in the log yet")
	})
}

// allProcesses returns the host processes with their command lines, from
// /proc. On a host with no /proc, for example macOS, it returns none.
func allProcesses() []proc {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	self := os.Getpid()
	var out []proc
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == self {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil || len(b) == 0 {
			continue
		}
		cl := strings.TrimSpace(strings.ReplaceAll(string(b), "\x00", " "))
		out = append(out, proc{pid: pid, cmdline: cl})
	}
	return out
}

// hasPath tells if the command line cl has the path prefix substr.
func hasPath(cl, substr string) bool { return strings.Contains(cl, substr) }

// killPID ends the process pid with SIGKILL.
func killPID(pid int) { _ = syscall.Kill(pid, syscall.SIGKILL) }

// killProcessGroup ends the process group of the process pid with SIGKILL.
func killProcessGroup(pid int) error { return syscall.Kill(-pid, syscall.SIGKILL) }

// fileOwnerIDs returns the UID and GID of the owner of a host file.
func fileOwnerIDs(fi os.FileInfo) (uid, gid int) {
	st := fi.Sys().(*syscall.Stat_t)
	return int(st.Uid), int(st.Gid)
}
