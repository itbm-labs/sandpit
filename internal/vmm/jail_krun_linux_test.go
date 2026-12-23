package vmm

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	seccomp "github.com/elastic/go-seccomp-bpf"
	"github.com/elastic/go-seccomp-bpf/arch"
	llsys "github.com/landlock-lsm/go-landlock/landlock/syscall"
	"golang.org/x/net/bpf"
	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/userns"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
	"github.com/itbm-labs/sandpit/internal/vmm/vmspec"
)

// seccompSim runs a seccomp program on one system call.
type seccompSim struct {
	t      *testing.T
	vm     *bpf.VM
	archID uint32
	nr     map[string]int
}

func newSeccompSim(t *testing.T, p seccomp.Policy, archID uint32) *seccompSim {
	t.Helper()
	insts, err := p.Assemble()
	if err != nil {
		t.Fatal(err)
	}
	vm, err := bpf.NewVM(append(archGuard(archID), insts...))
	if err != nil {
		t.Fatal(err)
	}
	info, err := arch.GetInfo("")
	if err != nil {
		t.Fatal(err)
	}
	return &seccompSim{t: t, vm: vm, archID: archID, nr: info.SyscallNames}
}

// run returns the action of the filter for the call name with args. The
// fields of seccomp_data are in the byte order of the host; the BPF
// machine of x/net/bpf loads big-endian words, so each 32-bit word is
// stored big-endian at its offset.
func (s *seccompSim) run(archID uint32, name string, args ...uint64) uint32 {
	s.t.Helper()
	nr, ok := s.nr[name]
	if !ok {
		s.t.Fatalf("no system call %s", name)
	}
	in := make([]byte, 64)
	binary.BigEndian.PutUint32(in[0:], uint32(nr))
	binary.BigEndian.PutUint32(in[4:], archID)
	for i, a := range args {
		binary.BigEndian.PutUint32(in[16+8*i:], uint32(a))
		binary.BigEndian.PutUint32(in[20+8*i:], uint32(a>>32))
	}
	r, err := s.vm.Run(in)
	if err != nil {
		s.t.Fatal(err)
	}
	return uint32(r)
}

func (s *seccompSim) has(name string) bool { _, ok := s.nr[name]; return ok }

func TestKrunSeccompPolicy(t *testing.T) {
	const pid = 4242
	allow, eperm, enosys := uint32(seccomp.ActionAllow), uint32(actionEPERM), uint32(actionENOSYS)
	type call struct {
		name string
		args []uint64
		want uint32
	}
	calls := []call{
		{"read", nil, allow},
		{"ioctl", []uint64{3, 0xae80}, allow},
		{"execve", nil, eperm},
		{"execveat", nil, eperm},
		{"ptrace", nil, eperm},
		{"mount", nil, eperm},
		{"unshare", nil, eperm},
		{"setns", nil, eperm},
		{"bpf", nil, eperm},
		{"io_uring_setup", nil, eperm},
		{"connect", nil, eperm},
		{"socketpair", []uint64{unix.AF_UNIX}, eperm},
		{"open_by_handle_at", nil, eperm},
		{"socket", []uint64{unix.AF_UNIX, unix.SOCK_STREAM}, allow},
		{"socket", []uint64{unix.AF_UNIX, unix.SOCK_STREAM | unix.SOCK_NONBLOCK | unix.SOCK_CLOEXEC}, allow},
		{"socket", []uint64{unix.AF_UNIX, unix.SOCK_SEQPACKET}, allow},
		{"socket", []uint64{unix.AF_UNIX, unix.SOCK_DGRAM}, eperm},
		{"socket", []uint64{unix.AF_UNIX, unix.SOCK_DGRAM | unix.SOCK_CLOEXEC}, eperm},
		{"socket", []uint64{unix.AF_UNIX, unix.SOCK_RAW}, eperm},
		{"socket", []uint64{unix.AF_INET, unix.SOCK_STREAM}, eperm},
		{"socket", []uint64{unix.AF_INET6, unix.SOCK_DGRAM}, eperm},
		{"socket", []uint64{unix.AF_NETLINK, unix.SOCK_RAW}, eperm},
		{"socket", []uint64{unix.AF_VSOCK, unix.SOCK_STREAM}, eperm},
		{"socket", []uint64{1<<32 | unix.AF_UNIX}, eperm},
		{"bind", nil, allow},
		{"listen", nil, allow},
		{"accept4", nil, allow},
		{"symlinkat", nil, allow},
		{"linkat", nil, allow},
		{"mknodat", []uint64{3, 0, unix.S_IFIFO | 0o600}, allow},
		{"mknodat", []uint64{3, 0, unix.S_IFSOCK | 0o600}, allow},
		{"mknodat", []uint64{3, 0, unix.S_IFREG | 0o600}, allow},
		{"mknodat", []uint64{3, 0, unix.S_IFCHR | 0o600}, eperm},
		{"mknodat", []uint64{3, 0, unix.S_IFBLK | 0o600}, eperm},
		{"clone", []uint64{unix.CLONE_VM | unix.CLONE_THREAD | unix.CLONE_SIGHAND}, allow},
		{"clone", []uint64{uint64(unix.SIGCHLD)}, eperm},
		{"clone", []uint64{unix.CLONE_THREAD | unix.CLONE_NEWNET}, eperm},
		{"clone3", nil, enosys},
		{"kill", []uint64{pid, 0}, allow},
		{"kill", []uint64{pid + 1, 0}, eperm},
		{"tgkill", []uint64{pid, 7, 34}, allow},
		{"tgkill", []uint64{1, 7, 34}, eperm},
		{"prlimit64", []uint64{0}, allow},
		{"prlimit64", []uint64{1}, eperm},
		{"setresuid", nil, allow},
	}
	sim := func(logMode bool) *seccompSim {
		p, archID, err := krunSeccompPolicy(pid, logMode)
		if err != nil {
			t.Fatal(err)
		}
		return newSeccompSim(t, p, archID)
	}
	s := sim(false)
	for _, c := range calls {
		if !s.has(c.name) {
			continue
		}
		if got := s.run(s.archID, c.name, c.args...); got != c.want {
			t.Errorf("%s%v = %#x, want %#x", c.name, c.args, got, c.want)
		}
	}
	if s.has("mknod") {
		if got := s.run(s.archID, "mknod", 0, unix.S_IFCHR); got != eperm {
			t.Errorf("mknod of a device = %#x", got)
		}
		if got := s.run(s.archID, "mknod", 0, unix.S_IFIFO); got != allow {
			t.Errorf("mknod of a FIFO = %#x", got)
		}
	}
	if got := s.run(s.archID^1, "read"); got != eperm {
		t.Errorf("a call of another architecture = %#x, want EPERM", got)
	}

	// The log mode allows and logs each call that the filter refuses.
	logAction := uint32(seccomp.ActionLog)
	s = sim(true)
	for _, c := range calls {
		if !s.has(c.name) {
			continue
		}
		want := c.want
		if want != allow {
			want = logAction
		}
		if got := s.run(s.archID, c.name, c.args...); got != want {
			t.Errorf("log mode: %s%v = %#x, want %#x", c.name, c.args, got, want)
		}
	}
	if got := s.run(s.archID^1, "read"); got != eperm {
		t.Errorf("log mode: a call of another architecture = %#x, want EPERM", got)
	}

	// The program fits in the kernel limit.
	p, archID, err := krunSeccompPolicy(pid, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seccompProgram(p, archID); err != nil {
		t.Fatal(err)
	}
	// The gVisor policy does not change.
	g, _, err := seccompPolicy(pid)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(g.Syscalls[0].Names, "symlinkat") || !slices.Contains(g.Syscalls[0].Names, "socket") {
		t.Error("krunSeccompPolicy changed the gVisor policy")
	}
}

func krunTestConfig(dir string) *vmmconf.Config {
	return &vmmconf.Config{
		Version:    vmmconf.Version,
		SandboxID:  "0123456789ab",
		RuntimeDir: filepath.Join(dir, "run"),
		DataDir:    filepath.Join(dir, "data"),
		InitPath:   filepath.Join(dir, "init"),
		Plan:       userns.Plan{Rootless: true, HostUID: os.Getuid(), HostGID: os.Getgid()},
		Kind:       vmmconf.KindLibkrun,
		VM: &vmmconf.VM{
			Libkrun:   filepath.Join(dir, "lib/libkrun.so.1"),
			Libkrunfw: filepath.Join(dir, "lib/libkrunfw.so.5"),
			CPUs:      1,
			MemoryMiB: 256,
			BootDir:   filepath.Join(dir, "data/guest-files"),
			Disks: []vmspec.Disk{
				{ID: "base", Path: filepath.Join(dir, "base.img"), ReadOnly: true},
				{ID: "rw", Path: filepath.Join(dir, "data/rw.img")},
			},
			Shares: []vmspec.Share{
				{Tag: "m0", Path: filepath.Join(dir, "work")},
				{Tag: "m1", Path: filepath.Join(dir, "ref"), ReadOnly: true},
			},
			MAC: "5a:94:ef:e4:0c:de",
		},
	}
}

func TestNewKrunJail(t *testing.T) {
	dir := "/x"
	c := krunTestConfig(dir)
	c.VM.SeccompLog = true
	j := newKrunJail(c)
	if !slices.Equal(j.libs, []string{"/x/lib/libkrun.so.1", "/x/lib/libkrunfw.so.5"}) ||
		!slices.Equal(j.roFiles, []string{"/x/base.img"}) || !slices.Equal(j.rwFiles, []string{"/x/data/rw.img"}) ||
		!slices.Equal(j.roDirs, []string{"/x/data/guest-files", "/x/ref"}) || !slices.Equal(j.rwDirs, []string{"/x/work"}) ||
		j.runtimeDir != "/x/run" || j.kvm != "/dev/kvm" || !j.seccompLog {
		t.Errorf("jail %+v", j)
	}
	if j.root != (os.Geteuid() == 0) {
		t.Errorf("root = %v for user ID %d with a rootless plan", j.root, os.Geteuid())
	}
	c.Plan.Rootless = false
	if !newKrunJail(c).root {
		t.Error("the jail of a root daemon is not a root jail")
	}
}

func TestKrunLandlockRules(t *testing.T) {
	j := newKrunJail(krunTestConfig("/x"))
	text := func(abi int) string {
		var b strings.Builder
		for _, r := range krunLandlockRules(j, abi) {
			fmt.Fprintln(&b, r)
		}
		return b.String()
	}
	v1, v2 := text(1), text(2)
	if strings.Contains(v1, "refer") {
		t.Errorf("ABI 1 rules have the refer right:\n%s", v1)
	}
	if !strings.Contains(v2, "refer") {
		t.Errorf("ABI 2 rules have no refer right:\n%s", v2)
	}
	for _, s := range []string{v1, v2} {
		for _, bad := range []string{"make_char", "make_block"} {
			if strings.Contains(s, bad) {
				t.Errorf("the rules have %s:\n%s", bad, s)
			}
		}
	}
	// The rights of the runtime folder and of the shares.
	if krunRuntimeRights&(llsys.AccessFSMakeSym|llsys.AccessFSMakeFifo|llsys.AccessFSMakeDir|llsys.AccessFSExecute|llsys.AccessFSRefer) != 0 ||
		krunRuntimeRights&llsys.AccessFSMakeSock == 0 {
		t.Errorf("runtime rights %v", krunRuntimeRights)
	}
	if krunShareRights&(llsys.AccessFSMakeChar|llsys.AccessFSMakeBlock|llsys.AccessFSExecute) != 0 {
		t.Errorf("share rights %v", krunShareRights)
	}
	// A VM with no disks and no shares (not a real VM) still has rules
	// for the libraries, the runtime folder and KVM.
	if n := len(krunLandlockRules(krunJail{libs: []string{"/a"}, runtimeDir: "/r", kvm: "/dev/kvm"}, 6)); n != 3+len(psxRules()) {
		t.Errorf("%d rules for an empty VM", n)
	}
}

// krunJailChild applies the krun jail to the folders of SANDPIT_JAIL_DIR,
// and reports what still works, as JSON.
func krunJailChild() int {
	dir := os.Getenv("SANDPIT_JAIL_DIR")
	c := krunTestConfig(dir)
	c.Plan.Rootless = os.Getenv("SANDPIT_JAIL_ROOTLESS") == "1"
	c.VM.SeccompLog = os.Getenv("SANDPIT_JAIL_LOG") == "1"
	j := newKrunJail(c)
	// /dev/null stands in for /dev/kvm: it opens for reading and writing,
	// and an ioctl call on it gives ENOTTY when Landlock allows the call.
	j.kvm = "/dev/null"
	abi, err := applyKrunJail(j)
	if err != nil {
		fmt.Println(err)
		return 1
	}
	res := map[string]string{"abi": fmt.Sprint(abi)}
	put := func(name string, err error) {
		if err == nil {
			res[name] = "ok"
		} else {
			res[name] = err.Error()
		}
	}
	p := func(elem ...string) string { return filepath.Join(append([]string{dir}, elem...)...) }
	_, err = os.ReadFile(c.VM.Libkrun)
	put("read_lib", err)
	put("write_lib", os.WriteFile(c.VM.Libkrun, nil, 0o600))
	_, err = os.ReadFile(p("base.img"))
	put("read_base", err)
	put("write_base", writeExisting(p("base.img")))
	put("write_rw", writeExisting(p("data/rw.img")))
	_, err = os.ReadDir(c.VM.BootDir)
	put("list_boot", err)
	put("write_boot", os.WriteFile(p("data/guest-files/new"), nil, 0o600))
	_, err = os.ReadFile(p("data/other"))
	put("read_data", err)
	_, err = os.ReadDir(p("ref"))
	put("list_ro_share", err)
	put("write_ro_share", os.WriteFile(p("ref/new"), nil, 0o600))
	put("share_write", os.WriteFile(p("work/f"), []byte("x"), 0o600))
	put("share_mkdir", os.Mkdir(p("work/d"), 0o700))
	put("share_symlink", os.Symlink("f", p("work/l")))
	put("share_link", os.Link(p("work/f"), p("work/h")))
	put("share_fifo", unix.Mkfifo(p("work/fifo"), 0o600))
	put("share_rename", os.Rename(p("work/f"), p("work/d/f")))
	put("share_char", unix.Mknod(p("work/chr"), unix.S_IFCHR|0o600, int(unix.Mkdev(1, 3))))
	put("share_remove", os.Remove(p("work/h")))
	put("run_write", os.WriteFile(p("run/f"), []byte("x"), 0o600))
	put("run_remove", os.Remove(p("run/f")))
	ln, err := net.Listen("unix", p("run/guest/agent.sock"))
	if ln != nil {
		ln.Close()
	}
	put("run_listen", err)
	put("run_symlink", os.Symlink("/", p("run/l")))
	put("run_mkdir", os.Mkdir(p("run/d"), 0o700))
	put("run_fifo", unix.Mkfifo(p("run/fifo"), 0o600))
	_, err = os.ReadFile("/etc/passwd")
	put("read_outside", err)
	f, err := os.OpenFile("/dev/null", os.O_RDWR, 0)
	put("kvm_open", err)
	if f != nil {
		_, err = unix.IoctlGetTermios(int(f.Fd()), unix.TCGETS)
		res["kvm_ioctl"] = fmt.Sprint(err)
		f.Close()
	}
	s, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, 0)
	if err == nil {
		unix.Close(s)
	}
	put("socket_inet", err)
	s, err = unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err == nil {
		err = unix.Connect(s, &unix.SockaddrUnix{Name: os.Getenv("SANDPIT_JAIL_UNIX")})
		unix.Close(s)
	}
	put("unix_connect", err)
	s, err = unix.Socket(unix.AF_UNIX, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err == nil {
		unix.Close(s)
	}
	put("socket_unix_dgram", err)
	put("exec", exec.Command("/bin/true").Run())
	put("fork", rawFork())
	put("unshare", unix.Unshare(unix.CLONE_NEWNET))
	put("caps", onlyCaps(krunCapsFor(!c.Plan.Rootless || os.Geteuid() == 0)))
	_ = json.NewEncoder(os.Stdout).Encode(res)
	return 0
}

func init() { jailChildren["krun"] = krunJailChild }

func krunCapsFor(root bool) uint32 {
	if root {
		return krunRootCaps
	}
	return 0
}

// writeExisting opens an existing file for writing.
func writeExisting(p string) error {
	f, err := os.OpenFile(p, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = f.Write([]byte("x"))
	return errors.Join(err, f.Close())
}

// onlyCaps returns an error when the thread has a capability other than
// keep.
func onlyCaps(keep uint32) error {
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capget(&hdr, &data[0]); err != nil {
		return err
	}
	if data[0].Effective&^keep != 0 || data[0].Permitted&^keep != 0 || data[1].Effective != 0 || data[1].Permitted != 0 {
		return fmt.Errorf("capabilities left: %#x %#x", data[0].Permitted, data[1].Permitted)
	}
	return nil
}

// makeKrunJailDir makes the files of krunTestConfig in dir.
func makeKrunJailDir(t *testing.T, dir string) {
	t.Helper()
	for _, d := range []string{"lib", "data/guest-files", "work", "ref", "run/guest"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"lib/libkrun.so.1", "lib/libkrunfw.so.5", "base.img", "data/rw.img", "data/other", "data/guest-files/config.json", "init"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func runKrunJailChild(t *testing.T, env ...string) map[string]string {
	t.Helper()
	dir := t.TempDir()
	makeKrunJailDir(t, dir)
	usock := filepath.Join(t.TempDir(), "s.sock")
	uln, err := net.Listen("unix", usock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { uln.Close() })
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), append([]string{"SANDPIT_JAIL_CHILD=krun", "SANDPIT_JAIL_DIR=" + dir, "SANDPIT_JAIL_UNIX=" + usock}, env...)...)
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
	for _, n := range []string{"work/chr", "run/l", "run/d", "run/fifo", "data/guest-files/new", "ref/new"} {
		if _, err := os.Lstat(filepath.Join(dir, n)); err == nil {
			t.Errorf("the jailed child made %s", n)
		}
	}
	return res
}

func needLandlock(t *testing.T, min int) {
	t.Helper()
	abi, err := llsys.LandlockGetABIVersion()
	if err != nil || abi < min {
		t.Skipf("Landlock ABI %d (%v): the test needs ABI %d or later", abi, err, min)
	}
}

// TestKrunJail checks the jail of the libkrun helper of a root daemon and
// of a rootless daemon.
func TestKrunJail(t *testing.T) {
	needLandlock(t, 5)
	modes := map[string][]string{"rootless": {"SANDPIT_JAIL_ROOTLESS=1"}}
	if os.Getuid() == 0 {
		modes["root"] = nil
	}
	for name, env := range modes {
		t.Run(name, func(t *testing.T) {
			res := runKrunJailChild(t, env...)
			for _, k := range []string{"read_lib", "read_base", "write_rw", "list_boot", "list_ro_share",
				"share_write", "share_mkdir", "share_symlink", "share_link", "share_fifo", "share_rename", "share_remove",
				"run_write", "run_remove", "run_listen", "kvm_open", "caps"} {
				if res[k] != "ok" {
					t.Errorf("%s failed in the jail: %s", k, res[k])
				}
			}
			for _, k := range []string{"write_lib", "write_base", "write_boot", "read_data", "write_ro_share", "share_char",
				"run_symlink", "run_mkdir", "run_fifo", "read_outside", "socket_inet", "unix_connect", "socket_unix_dgram",
				"exec", "fork", "unshare"} {
				if res[k] == "ok" || res[k] == "" {
					t.Errorf("%s worked in the jail", k)
				}
			}
			for _, k := range []string{"socket_inet", "socket_unix_dgram"} {
				if res[k] != unix.EPERM.Error() {
					t.Errorf("%s = %s, want EPERM from seccomp", k, res[k])
				}
			}
			if res["kvm_ioctl"] != unix.ENOTTY.Error() {
				t.Errorf("ioctl on the KVM device = %s, want ENOTTY", res["kvm_ioctl"])
			}
		})
	}
}

// TestKrunJailLogMode checks that the log mode lets the calls through that
// the filter refuses, and keeps Landlock.
func TestKrunJailLogMode(t *testing.T) {
	needLandlock(t, 5)
	res := runKrunJailChild(t, "SANDPIT_JAIL_ROOTLESS=1", "SANDPIT_JAIL_LOG=1")
	if res["socket_inet"] != "ok" {
		t.Errorf("socket(AF_INET) in log mode = %s, want ok", res["socket_inet"])
	}
	if res["read_outside"] == "ok" || res["share_write"] != "ok" {
		t.Errorf("Landlock changed in log mode: read_outside %s, share_write %s", res["read_outside"], res["share_write"])
	}
}
