package vmm

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	llsys "github.com/landlock-lsm/go-landlock/landlock/syscall"
	"golang.org/x/sys/unix"
)

func TestMain(m *testing.M) {
	if os.Getenv("SANDPIT_JAIL_CHILD") == "1" {
		os.Exit(jailChild())
	}
	os.Exit(m.Run())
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
	if err := applyJail([]string{dir}); err != nil {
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
	put("signal_child", sleep.Process.Signal(syscall.SIGKILL))
	_ = sleep.Wait()
	_ = json.NewEncoder(os.Stdout).Encode(res)
	return 0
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
	for _, k := range []string{"write_inside", "remove_inside", "signal_child"} {
		if res[k] != "ok" {
			t.Errorf("%s failed in the jail: %s", k, res[k])
		}
	}
	for _, k := range []string{"read_outside", "write_outside", "tcp_connect", "tcp_bind", "unix_connect", "mount", "unshare", "exec", "ptrace"} {
		if res[k] == "ok" || res[k] == "" {
			t.Errorf("%s worked in the jail", k)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "f")); err == nil {
		t.Error("the jailed child wrote outside its folder")
	}
}

func TestSeccompFilterAssembles(t *testing.T) {
	f, err := seccompFilter()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Policy.Assemble(); err != nil {
		t.Fatal(err)
	}
}
