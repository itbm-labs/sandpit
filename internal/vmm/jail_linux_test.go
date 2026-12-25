package vmm

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	seccomp "github.com/elastic/go-seccomp-bpf"
	llsys "github.com/landlock-lsm/go-landlock/landlock/syscall"
	"golang.org/x/net/bpf"
	"golang.org/x/sys/unix"
)

// jailChildren are the child modes of the test binary, by the value of
// SANDPIT_JAIL_CHILD.
var jailChildren = map[string]func() int{"1": jailChild}

func TestMain(m *testing.M) {
	if f := jailChildren[os.Getenv("SANDPIT_JAIL_CHILD")]; f != nil {
		os.Exit(f())
	}
	// The helper starts the refresher of the review overlay and the shadow
	// keeper from its own executable (startReviewRefresher, startKeeper).
	if len(os.Args) == 2 && (os.Args[1] == refreshCommand || os.Args[1] == keepCommand) {
		os.Exit(Main(os.Args[1:]))
	}
	code := m.Run()
	if fakeKrunDir != "" {
		os.RemoveAll(fakeKrunDir)
	}
	os.Exit(code)
}

// jailChild applies the jail and reports what still works, as JSON.
func jailChild() int {
	dir := os.Getenv("SANDPIT_JAIL_DIR")
	addr := os.Getenv("SANDPIT_JAIL_ADDR")
	sleep := exec.Command("/bin/sleep", "60")
	if err := sleep.Start(); err != nil {
		fmt.Println(err)
		return 1
	}
	// A process that is not a child: the jail lets the helper signal only
	// the processes of the pidfds that it holds.
	other := exec.Command("/bin/sleep", "60")
	if err := other.Start(); err != nil {
		fmt.Println(err)
		return 1
	}
	otherPID := other.Process.Pid
	other.Process.Release()
	defer unix.Kill(otherPID, unix.SIGKILL)
	if _, err := applyJail([]string{dir}, true); err != nil {
		fmt.Println(err)
		return 1
	}
	res := map[string]string{}
	put := func(name string, err error) {
		if err == nil {
			res[name] = "ok"
		} else {
			res[name] = err.Error()
		}
	}
	put("write_inside", os.WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o600))
	put("remove_inside", os.Remove(filepath.Join(dir, "f")))
	_, err := os.ReadFile("/etc/passwd")
	put("read_outside", err)
	put("write_outside", os.WriteFile(filepath.Join(os.Getenv("SANDPIT_JAIL_OUT"), "f"), []byte("x"), 0o600))
	c, err := net.Dial("tcp", addr)
	if c != nil {
		c.Close()
	}
	put("tcp_connect", err)
	c, err = net.Dial("unix", os.Getenv("SANDPIT_JAIL_UNIX"))
	if c != nil {
		c.Close()
	}
	put("unix_connect", err)
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if l != nil {
		l.Close()
	}
	put("tcp_bind", err)
	put("mount", unix.Mount("tmpfs", dir, "tmpfs", 0, ""))
	put("unshare", unix.Unshare(unix.CLONE_NEWNET))
	put("exec", exec.Command("/bin/true").Run())
	_, _, errno := unix.RawSyscall(unix.SYS_PTRACE, unix.PTRACE_ATTACH, uintptr(sleep.Process.Pid), 0)
	put("ptrace", errnoErr(errno))
	put("mknod_block", unix.Mknod(filepath.Join(dir, "blk"), unix.S_IFBLK|0o600, int(unix.Mkdev(7, 0))))
	put("mknod_char", unix.Mknod(filepath.Join(dir, "chr"), unix.S_IFCHR|0o600, int(unix.Mkdev(1, 3))))
	put("mkfifo", unix.Mkfifo(filepath.Join(dir, "fifo"), 0o600))
	put("symlink", os.Symlink("/", filepath.Join(dir, "link")))
	_ = os.WriteFile(filepath.Join(dir, "g"), nil, 0o600)
	put("hardlink", os.Link(filepath.Join(dir, "g"), filepath.Join(dir, "h")))
	put("fork", rawFork())
	_, err = unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	put("socketpair", err)
	_, err = unix.SysvShmGet(unix.IPC_PRIVATE, 4096, unix.IPC_CREAT|0o600)
	put("shmget", err)
	// Signal 0 only checks: a broken jail must not kill anything.
	put("kill_other", unix.Kill(otherPID, 0))
	put("kill_all", unix.Kill(-1, 0))
	put("kill_self", unix.Kill(os.Getpid(), 0))
	put("caps", onlyKeptCaps())
	put("signal_child", sleep.Process.Signal(syscall.SIGKILL))
	_ = sleep.Wait()
	_ = json.NewEncoder(os.Stdout).Encode(res)
	return 0
}

// rawFork makes a process with clone and no CLONE_THREAD, as fork does. A
// child that the jail let through exits at once.
func rawFork() error {
	pid, _, e := unix.RawSyscall6(unix.SYS_CLONE, uintptr(unix.SIGCHLD), 0, 0, 0, 0, 0)
	if e != 0 {
		return e
	}
	if pid == 0 {
		unix.RawSyscall(unix.SYS_EXIT_GROUP, 0, 0, 0)
	}
	var ws unix.WaitStatus
	_, _ = unix.Wait4(int(pid), &ws, 0, nil)
	return nil
}

// onlyKeptCaps returns an error when the thread has a capability other
// than keptCaps.
func onlyKeptCaps() error {
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capget(&hdr, &data[0]); err != nil {
		return err
	}
	if data[0].Effective&^keptCaps != 0 || data[0].Permitted&^keptCaps != 0 || data[1].Effective != 0 || data[1].Permitted != 0 {
		return fmt.Errorf("capabilities left: %#x %#x", data[0].Permitted, data[1].Permitted)
	}
	return nil
}

func errnoErr(e syscall.Errno) error {
	if e == 0 {
		return nil
	}
	return e
}

func TestJail(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("the test runs as root, so that the checks of mount and unshare mean something")
	}
	abi, err := llsys.LandlockGetABIVersion()
	if err != nil || abi < 4 {
		t.Skipf("Landlock ABI %d (%v): the test needs ABI 4 or later", abi, err)
	}
	dir := t.TempDir()
	out := t.TempDir()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	usock := filepath.Join(out, "s.sock")
	uln, err := net.Listen("unix", usock)
	if err != nil {
		t.Fatal(err)
	}
	defer uln.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "SANDPIT_JAIL_CHILD=1", "SANDPIT_JAIL_DIR="+dir, "SANDPIT_JAIL_OUT="+out,
		"SANDPIT_JAIL_ADDR="+ln.Addr().String(), "SANDPIT_JAIL_UNIX="+usock)
	data, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			t.Fatalf("child: %v: %s %s", err, data, ee.Stderr)
		}
		t.Fatal(err)
	}
	var res map[string]string
	if err := json.Unmarshal(data, &res); err != nil {
		t.Fatalf("child output %q: %v", data, err)
	}
	t.Logf("jail results: %v", res)
	for _, k := range []string{"write_inside", "remove_inside", "signal_child", "kill_self", "caps"} {
		if res[k] != "ok" {
			t.Errorf("%s failed in the jail: %s", k, res[k])
		}
	}
	for _, k := range []string{"read_outside", "write_outside", "tcp_connect", "tcp_bind", "unix_connect", "mount", "unshare", "exec", "ptrace",
		"mknod_block", "mknod_char", "mkfifo", "symlink", "hardlink", "fork", "socketpair", "shmget", "kill_other", "kill_all"} {
		if res[k] == "ok" || res[k] == "" {
			t.Errorf("%s worked in the jail", k)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "f")); err == nil {
		t.Error("the jailed child wrote outside its folder")
	}
	for _, n := range []string{"blk", "chr", "fifo", "link", "h"} {
		if _, err := os.Lstat(filepath.Join(dir, n)); err == nil {
			t.Errorf("the jailed child made %s", n)
		}
	}
}

func TestSeccompFilterAssembles(t *testing.T) {
	p, archID, err := seccompPolicy(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := seccompProgram(p, archID)
	if err != nil {
		t.Fatal(err)
	}
	// The program starts with the architecture guard: a call of another
	// architecture fails before any rule.
	guard, err := bpf.Assemble(archGuard(archID))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) <= len(guard) || !slices.Equal(raw[:len(guard)], guard) {
		t.Fatalf("the program does not start with the architecture guard: %v", raw[:min(len(raw), 4)])
	}
	ret := guard[len(guard)-1]
	if ret.K != uint32(actionEPERM) {
		t.Errorf("a call of another architecture gives %#x, want EPERM", ret.K)
	}
}

// noLandlockChild hides Landlock with a seccomp filter (the landlock
// system calls fail with ENOSYS, as on a kernel with no Landlock), then
// reports what applyJail does.
func noLandlockChild() int {
	f := seccomp.Filter{
		NoNewPrivs: true,
		Flag:       seccomp.FilterFlagTSync,
		Policy: seccomp.Policy{DefaultAction: seccomp.ActionAllow, Syscalls: []seccomp.SyscallGroup{{
			Action: actionENOSYS,
			Names:  []string{"landlock_create_ruleset", "landlock_add_rule", "landlock_restrict_self"},
		}}},
	}
	if err := seccomp.LoadFilter(f); err != nil {
		fmt.Println(err)
		return 1
	}
	dir := os.Getenv("SANDPIT_JAIL_DIR")
	res := map[string]string{}
	_, err := applyJail([]string{dir}, true)
	res["need"] = fmt.Sprint(errors.Is(err, errNoLandlock))
	abi, err := applyJail([]string{dir}, false)
	res["abi"] = fmt.Sprint(abi)
	res["err"] = fmt.Sprint(err)
	_, err = unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	res["socket"] = fmt.Sprint(err)
	_ = json.NewEncoder(os.Stdout).Encode(res)
	return 0
}

func init() { jailChildren["nolandlock"] = noLandlockChild }

// TestJailNeedsLandlock checks the jail on a kernel with no Landlock: it
// fails when it needs Landlock (a root daemon), else it reports ABI 0 and
// applies seccomp.
func TestJailNeedsLandlock(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "SANDPIT_JAIL_CHILD=nolandlock", "SANDPIT_JAIL_DIR="+t.TempDir())
	data, err := cmd.Output()
	if err != nil {
		t.Fatalf("child: %v: %s", err, data)
	}
	var res map[string]string
	if err := json.Unmarshal(data, &res); err != nil {
		t.Fatalf("child output %q: %v", data, err)
	}
	want := map[string]string{"need": "true", "abi": "0", "err": "<nil>", "socket": unix.EPERM.Error()}
	if !maps.Equal(res, want) {
		t.Errorf("jail with no Landlock = %v, want %v", res, want)
	}
}
