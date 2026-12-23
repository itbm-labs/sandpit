package vmm

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/vmm/internal/compat32"
)

func init() { jailChildren["compat32"] = compat32Child }

// compat32Child makes i386 system calls through int 0x80 before and after
// the jail. It prints "ia32 ok" when the kernel runs them before the jail
// (a kernel with no IA32 emulation kills the child), then the results
// after the jail as JSON.
func compat32Child() int {
	runtime.LockOSThread()
	dir := os.Getenv("SANDPIT_JAIL_DIR")
	if int32(compat32.Syscall(compat32.SysGetpid, 0, 0, 0)) != int32(os.Getpid()) {
		fmt.Println("ia32 off")
		return 0
	}
	fmt.Println("ia32 ok")
	// The kernel reads only the low 32 bits of the registers, so the
	// socket address must be below 4 GiB.
	mem, err := unix.Mmap(-1, 0, 4096, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANON|unix.MAP_32BIT)
	if err != nil {
		fmt.Println(err)
		return 1
	}
	sock := os.Getenv("SANDPIT_JAIL_UNIX")
	*(*uint16)(unsafe.Pointer(&mem[0])) = unix.AF_UNIX
	copy(mem[2:], sock)
	addr := uintptr(unsafe.Pointer(&mem[0]))
	addrLen := uintptr(2 + len(sock) + 1)
	// socketcall(SYS_SOCKET, args): the three arguments as 32-bit words.
	args := (*[3]uint32)(unsafe.Pointer(&mem[1024]))
	args[0], args[1], args[2] = unix.AF_UNIX, unix.SOCK_STREAM, 0
	// A socket made before the jail, for the i386 connect.
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		fmt.Println(err)
		return 1
	}
	if _, err := applyJail([]string{dir}, false); err != nil {
		fmt.Println(err)
		return 1
	}
	// The steps go to stderr, so that a failure shows the last step.
	fmt.Fprintln(os.Stderr, "jail applied")
	calls := []struct {
		name       string
		nr         uintptr
		a1, a2, a3 uintptr
	}{
		{"getpid", compat32.SysGetpid, 0, 0, 0},
		{"socket", compat32.SysSocket, unix.AF_UNIX, unix.SOCK_STREAM, 0},
		{"socketcall", compat32.SysSocketcall, 1, uintptr(unsafe.Pointer(&args[0])), 0},
		{"connect", compat32.SysConnect, uintptr(fd), addr, addrLen},
	}
	res := map[string]int32{}
	for _, c := range calls {
		fmt.Fprintln(os.Stderr, "i386", c.name)
		res[c.name] = int32(compat32.Syscall(c.nr, c.a1, c.a2, c.a3))
		fmt.Fprintln(os.Stderr, "i386", c.name, "=", res[c.name])
	}
	_ = json.NewEncoder(os.Stdout).Encode(res)
	return 0
}

// TestJailCompat32 checks that the jail refuses all i386 system calls
// (int 0x80) on amd64. The rules of go-seccomp-bpf check only the native
// architecture.
func TestJailCompat32(t *testing.T) {
	dir := t.TempDir()
	out := t.TempDir()
	usock := filepath.Join(out, "s.sock")
	ln, err := net.Listen("unix", usock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "SANDPIT_JAIL_CHILD=compat32", "SANDPIT_JAIL_DIR="+dir, "SANDPIT_JAIL_UNIX="+usock)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	sc := bufio.NewScanner(bytes.NewReader(data))
	if !sc.Scan() || sc.Text() != "ia32 ok" {
		t.Skipf("the kernel does not run i386 system calls (%v): %q", err, data)
	}
	if err != nil {
		var uts unix.Utsname
		_ = unix.Uname(&uts)
		t.Fatalf("child: %v: %s\nstderr of the child:\n%s\nkernel: %s", err, data, stderr.Bytes(), unix.ByteSliceToString(uts.Release[:]))
	}
	if !sc.Scan() {
		t.Fatalf("no results from the child: %q", data)
	}
	var res map[string]int32
	if err := json.Unmarshal(sc.Bytes(), &res); err != nil {
		t.Fatalf("child output %q: %v", data, err)
	}
	t.Logf("i386 calls in the jail: %v", res)
	for _, k := range []string{"getpid", "socket", "socketcall", "connect"} {
		if v, ok := res[k]; !ok || v != -int32(unix.EPERM) {
			t.Errorf("i386 %s in the jail = %d, want -EPERM", k, v)
		}
	}
}
