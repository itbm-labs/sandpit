//go:build linux

package agent

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/pkg/sftp"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The test binary runs as the SFTP child when the agent starts it with
// the program name guestproto.SFTPServerName (sftpExe is the test binary),
// as cmd/sandpit-init does.
func init() {
	if len(os.Args) > 0 && filepath.Base(os.Args[0]) == guestproto.SFTPServerName {
		os.Exit(SFTPServer(os.Args[1:]))
	}
}

func TestParseSFTPArgs(t *testing.T) {
	o, err := parseSFTPArgs([]string{"--uid=1000", "--gid=1001", "--groups=998,27", "--home=/home/agent"})
	if err != nil || o.uid != 1000 || o.gid != 1001 || !slices.Equal(o.groups, []uint32{998, 27}) || o.home != "/home/agent" {
		t.Fatalf("parseSFTPArgs = %+v, %v", o, err)
	}
	o, err = parseSFTPArgs([]string{"--uid", "0", "--gid", "0", "--groups="})
	if err != nil || o.uid != 0 || o.gid != 0 || o.groups != nil || o.home != "/" {
		t.Fatalf("parseSFTPArgs for root = %+v, %v", o, err)
	}
	many := make([]string, maxSFTPGroups+1)
	for i := range many {
		many[i] = strconv.Itoa(i)
	}
	for _, args := range [][]string{
		nil,
		{"--uid=1"},
		{"--gid=1"},
		{"--uid=-1", "--gid=1"},
		{"--uid=4294967295", "--gid=1"},
		{"--uid=4294967296", "--gid=1"},
		{"--uid=+1", "--gid=1"},
		{"--uid=1 ", "--gid=1"},
		{"--uid=0x10", "--gid=1"},
		{"--uid=1", "--gid=1", "--groups=1,,2"},
		{"--uid=1", "--gid=1", "--groups=a"},
		{"--uid=1", "--gid=1", "--groups=" + strings.Join(many, ",")},
		{"--uid=1", "--gid=1", "--home=home"},
		{"--uid=1", "--gid=1", "--home=/a/../b"},
		{"--uid=1", "--gid=1", "--home=/a\x00b"},
		{"--uid=1", "--gid=1", "--home=/" + strings.Repeat("a", maxSFTPHome)},
		{"--uid=1", "--gid=1", "extra"},
		{"--uid=1", "--gid=1", "--other=1"},
	} {
		if o, err := parseSFTPArgs(args); err == nil {
			t.Errorf("parseSFTPArgs(%q) = %+v, want an error", args, o)
		}
	}
}

// runSFTPChild runs the test binary as the SFTP child with args. It
// returns the command with pipes to its stdin and stdout.
func runSFTPChild(t *testing.T, args ...string) (*exec.Cmd, io.WriteCloser, io.Reader, *bytes.Buffer) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := &exec.Cmd{Path: exe, Args: append([]string{guestproto.SFTPServerName}, args...), Dir: "/"}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return cmd, in, out, &stderr
}

// exitCodeOf returns the exit code of a finished command.
func exitCodeOf(t *testing.T, err error) int {
	t.Helper()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ee):
		return ee.ExitCode()
	default:
		t.Fatal(err)
		return -1
	}
}

// The SFTP child refuses bad arguments with exit code 2. Without root, it
// refuses a user that is not the user of the process.
func TestSFTPChildRefuses(t *testing.T) {
	cmd, in, _, stderr := runSFTPChild(t, "--uid=1", "--gid=1", "extra")
	in.Close()
	if code := exitCodeOf(t, cmd.Wait()); code != 2 || stderr.String() != "sandpit-sftp-server: the arguments are not valid\n" {
		t.Fatalf("extra argument: exit code %d, stderr %q", code, stderr.String())
	}
	if os.Geteuid() == 0 {
		return
	}
	other := os.Getuid() + 1
	cmd, in, _, stderr = runSFTPChild(t, "--uid="+strconv.Itoa(other), "--gid="+strconv.Itoa(os.Getgid()))
	in.Close()
	if code := exitCodeOf(t, cmd.Wait()); code != 1 || !strings.Contains(stderr.String(), "the process does not have the IDs of the user") {
		t.Fatalf("other user: exit code %d, stderr %q", code, stderr.String())
	}
}

// The SFTP child changes to the user, so that the files that it makes
// belong to the user and it cannot write where the user cannot write.
func TestSFTPChildServesAsUser(t *testing.T) {
	uid, gid := os.Getuid(), os.Getgid()
	if os.Geteuid() == 0 {
		uid, gid = testAgentUID, testAgentUID
	}
	base, err := os.MkdirTemp("", "sftp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	home := filepath.Join(base, "home")
	for _, d := range []string{base, home} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chown(home, uid, gid); err != nil {
		t.Fatal(err)
	}
	cmd, in, out, stderr := runSFTPChild(t, "--uid="+strconv.Itoa(uid), "--gid="+strconv.Itoa(gid), "--groups=", "--home="+home)
	c, err := sftp.NewClientPipe(out, in)
	if err != nil {
		in.Close()
		_ = cmd.Wait()
		t.Fatalf("sftp client: %v (stderr %q)", err, stderr.String())
	}
	// The working folder is the home folder.
	if wd, err := c.Getwd(); err != nil || wd != home {
		t.Errorf("Getwd = %q, %v; want %q", wd, err, home)
	}
	f, err := c.Create("new.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("data")); err != nil {
		t.Fatal(err)
	}
	f.Close()
	fi, err := os.Stat(filepath.Join(home, "new.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if st := fi.Sys().(*syscall.Stat_t); int(st.Uid) != uid || int(st.Gid) != gid {
		t.Errorf("the new file has the owner %d:%d, want %d:%d", st.Uid, st.Gid, uid, gid)
	}
	if os.Geteuid() == 0 {
		// The child is not root: it cannot write in a folder of root.
		if _, err := c.Create(filepath.Join(base, "root.txt")); !isSFTPPermissionDenied(err) {
			t.Errorf("create in a folder of root: %v, want permission denied", err)
		}
	}
	checkSFTPNoNewPrivs(t, c)
	c.Close()
	in.Close()
	if code := exitCodeOf(t, cmd.Wait()); code != 0 {
		t.Errorf("exit code %d, stderr %q", code, stderr.String())
	}
}

// checkSFTPNoNewPrivs reads the status of the threads of the SFTP child
// through its SFTP server (/proc/self is the child). Each thread has
// no_new_privs. A test binary with cgo cannot set the flag on all threads
// (setNoNewPrivs), so then one thread with the flag is enough.
func checkSFTPNoNewPrivs(t *testing.T, c *sftp.Client) {
	t.Helper()
	_, _, errno := syscall.AllThreadsSyscall(syscall.SYS_GETPID, 0, 0, 0)
	allThreads := errno == 0
	tasks, err := c.ReadDir("/proc/self/task")
	if err != nil || len(tasks) == 0 {
		t.Fatalf("read the threads of the SFTP child: %v", err)
	}
	set := 0
	for _, task := range tasks {
		f, err := c.Open("/proc/self/task/" + task.Name() + "/status")
		if err != nil {
			continue // the thread ended
		}
		data, err := io.ReadAll(f)
		f.Close()
		if err != nil {
			continue
		}
		switch {
		case strings.Contains(string(data), "\nNoNewPrivs:\t1\n"):
			set++
		case allThreads:
			t.Errorf("thread %s of the SFTP child has no no_new_privs", task.Name())
		}
	}
	if set == 0 {
		t.Errorf("no thread of the SFTP child has no_new_privs")
	}
}

// isSFTPPermissionDenied tells if err is the SFTP error "permission
// denied". The client gives fs.ErrPermission for it.
func isSFTPPermissionDenied(err error) bool {
	var se *sftp.StatusError
	return errors.Is(err, fs.ErrPermission) || errors.As(err, &se) && se.FxCode() == sftp.ErrSSHFxPermissionDenied
}
