//go:build cgo

package vmm

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"testing"

	llsys "github.com/landlock-lsm/go-landlock/landlock/syscall"
	"golang.org/x/sys/unix"
	"kernel.org/pub/linux/libs/security/libcap/psx"
)

func init() { jailChildren["psx"] = psxChild }

// addPathRule adds a Landlock rule for path to the ruleset fd.
func addPathRule(fd int, path string, access uint64) error {
	f, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(f)
	return llsys.LandlockAddPathBeneathRule(fd, &llsys.PathBeneathAttr{AllowedAccess: access, ParentFd: f}, 0)
}

// psxChild restricts its thread with Landlock, with only the rule of
// psxRules, as the kernel TSYNC path of go-landlock does, then makes a psx
// system call. libpsx kills the process when it cannot list the threads.
func psxChild() int {
	runtime.LockOSThread()
	fd, err := llsys.LandlockCreateRuleset(&llsys.RulesetAttr{HandledAccessFS: psxAccess}, 0)
	if err != nil {
		fmt.Println("no landlock:", err)
		return 0
	}
	if err := addPathRule(fd, psxTaskDir(), psxAccess); err != nil {
		fmt.Println(err)
		return 1
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		fmt.Println(err)
		return 1
	}
	if err := llsys.LandlockRestrictSelf(fd, 0); err != nil {
		fmt.Println(err)
		return 1
	}
	if _, err := os.ReadDir("/"); err == nil {
		fmt.Println("the Landlock restriction does not apply")
		return 1
	}
	_, _, e := psx.Syscall6(unix.SYS_PRCTL, unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0, 0)
	fmt.Println("psx:", e)
	return 0
}

// TestPsxAfterLandlock checks that the rule of psxRules lets libpsx (cgo
// builds) work after Landlock. Without it, the jail of the helper was killed
// on kernels with Landlock TSYNC, where go-landlock does not add the rule.
func TestPsxAfterLandlock(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "SANDPIT_JAIL_CHILD=psx")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child: %v: %s", err, out)
	}
	switch s := string(out); s {
	case "psx: errno 0\n":
	default:
		if len(s) > 12 && s[:12] == "no landlock:" {
			t.Skip(s)
		}
		t.Fatalf("child output %q", s)
	}
}

// TestHoldPsxTaskDir checks that the jail keeps the folder that libpsx lists
// open. Else the kernel can drop it from its cache, and the Landlock rule
// does not hold for the folder that the next lookup makes.
func TestHoldPsxTaskDir(t *testing.T) {
	open := func() (n int) {
		ents, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			if l, _ := os.Readlink("/proc/self/fd/" + e.Name()); l == psxTaskDir() {
				n++
			}
		}
		return n
	}
	before := open()
	release := holdPsxTaskDir()
	if n := open(); n != before+1 {
		t.Errorf("%d descriptors of %s, want %d", n, psxTaskDir(), before+1)
	}
	release()
	if n := open(); n != before {
		t.Errorf("%d descriptors of %s after the release, want %d", n, psxTaskDir(), before)
	}
}
