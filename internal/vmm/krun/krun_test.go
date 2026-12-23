//go:build linux && cgo

package krun

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"hash/fnv"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/vmm/vmspec"
)

// The environment of the fake libkrun (testdata/fakekrun.c).
const (
	envFakeLog   = "SANDPIT_FAKEKRUN_LOG"
	envFakeFail  = "SANDPIT_FAKEKRUN_FAIL"
	envFakeStart = "SANDPIT_FAKEKRUN_START"
)

// The environment of the test with the real libraries.
const (
	envRealKrun   = "SANDPIT_TEST_LIBKRUN"
	envRealKrunfw = "SANDPIT_TEST_LIBKRUNFW"
)

// envChild tells TestChild which job to do in a new process.
const envChild = "SANDPIT_KRUN_TEST_CHILD"

var fakeDir string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "sandpit-krun-test")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fakeDir = dir
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// fakeLibs are the fake libraries. A process loads each one only once, and
// all tests share them.
type fakeLibs struct {
	fw       string // libkrunfw.so.5
	krun     string // libkrun.so.1
	noDisk   string // libkrun.so.1 with no krun_add_disk3
	noSoname string // libkrunfw with no soname
	krun2    string // a library with the soname libkrun.so.2
}

var (
	fakeOnce  sync.Once
	fakes     fakeLibs
	errFakes  error
	shared    *Lib
	errShared error
)

// ccCommand returns the C compiler of the Go tool chain: "go env CC".
func ccCommand() ([]string, error) {
	gocmd := filepath.Join(runtime.GOROOT(), "bin", "go")
	if _, err := os.Stat(gocmd); err != nil {
		gocmd = "go"
	}
	out, err := exec.Command(gocmd, "env", "CC").Output()
	if err != nil {
		return nil, fmt.Errorf("go env CC: %w", err)
	}
	cc := strings.Fields(string(out))
	if len(cc) == 0 {
		return nil, errors.New("go env CC is empty")
	}
	return cc, nil
}

func buildFake(cc []string, out, src, soname string, flags ...string) error {
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	args := append(append([]string(nil), cc[1:]...), "-shared", "-fPIC", "-O1", "-Wall", "-Iinclude", "-o", out)
	if soname != "" {
		args = append(args, "-Wl,-soname,"+soname)
	}
	args = append(append(args, flags...), filepath.Join("testdata", src), "-ldl")
	if b, err := exec.Command(cc[0], args...).CombinedOutput(); err != nil {
		return fmt.Errorf("build %s: %v\n%s", src, err, b)
	}
	return nil
}

func getFakes(t *testing.T) fakeLibs {
	t.Helper()
	fakeOnce.Do(func() {
		cc, err := ccCommand()
		if err != nil {
			errFakes = err
			return
		}
		f := fakeLibs{
			fw:       filepath.Join(fakeDir, "fw", "libkrunfw.so.5"),
			krun:     filepath.Join(fakeDir, "krun", "libkrun.so.1"),
			noDisk:   filepath.Join(fakeDir, "nodisk", "libkrun.so.1"),
			noSoname: filepath.Join(fakeDir, "nosoname", "libkrunfw.so.5"),
			krun2:    filepath.Join(fakeDir, "krun2", "libkrun.so.2"),
		}
		for _, b := range []struct {
			out, src, soname string
			flags            []string
		}{
			{f.fw, "fakekrunfw.c", "libkrunfw.so.5", nil},
			{f.krun, "fakekrun.c", "libkrun.so.1", nil},
			{f.noDisk, "fakekrun.c", "libkrun.so.1", []string{"-DFAKE_OMIT_DISK3"}},
			{f.noSoname, "fakekrunfw.c", "", nil},
			{f.krun2, "fakekrun.c", "libkrun.so.2", nil},
		} {
			if err := buildFake(cc, b.out, b.src, b.soname, b.flags...); err != nil {
				errFakes = err
				return
			}
		}
		fakes = f
		shared, errShared = Open(f.krun, f.fw)
	})
	if errFakes != nil {
		t.Fatal(errFakes)
	}
	return fakes
}

// sharedLib returns the fake libkrun, loaded.
func sharedLib(t *testing.T) *Lib {
	t.Helper()
	getFakes(t)
	if errShared != nil {
		t.Fatal(errShared)
	}
	return shared
}

// testVM is a VM description with real host files.
type testVM struct {
	vm      *vmspec.VM
	dir     string
	init    []byte
	netPeer int
	console *os.File // the read end of the console pipe
	log     string
}

func newTestVM(t *testing.T) *testVM {
	t.Helper()
	dir := t.TempDir()
	tv := &testVM{dir: dir, log: filepath.Join(dir, "calls.log")}
	for _, d := range []string{"boot", "ws", "ref"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tv.init = bytes.Repeat([]byte("sandpit-init\x00\x7fELF"), 1000)
	initPath := filepath.Join(dir, "sandpit-init")
	for _, f := range []struct {
		name string
		data []byte
		mode os.FileMode
	}{
		{"sandpit-init", tv.init, 0o755},
		{"base.ext4", []byte("base"), 0o444},
		{"disk.img", nil, 0o644},
	} {
		if err := os.WriteFile(filepath.Join(dir, f.name), f.data, f.mode); err != nil {
			t.Fatal(err)
		}
	}
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	tv.netPeer = fds[1]
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	tv.console = r
	t.Cleanup(func() {
		unix.Close(fds[0])
		unix.Close(fds[1])
		r.Close()
		w.Close()
	})
	tv.vm = &vmspec.VM{
		CPUs:      2,
		MemoryMiB: 1024,
		BootDir:   filepath.Join(dir, "boot"),
		InitPath:  initPath,
		Disks: []vmspec.Disk{
			{ID: "sandpit-base", Path: filepath.Join(dir, "base.ext4"), ReadOnly: true},
			{ID: "sandpit-rw", Path: filepath.Join(dir, "disk.img")},
		},
		Shares: []vmspec.Share{
			{Tag: "m0", Path: filepath.Join(dir, "ws")},
			{Tag: "m1", Path: filepath.Join(dir, "ref"), ReadOnly: true},
		},
		Agent:   vmspec.Agent{Port: 1024, Socket: filepath.Join(dir, "agent.sock")},
		Net:     &vmspec.Net{FD: fds[0], MAC: "5a:94:ef:e4:0c:de"},
		Console: vmspec.Console{FD: int(w.Fd())},
	}
	t.Setenv(envFakeLog, tv.log)
	return tv
}

func (tv *testVM) calls(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(tv.log)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	return lines
}

func (tv *testVM) initFNV() string {
	h := fnv.New64a()
	h.Write(tv.init)
	return fmt.Sprintf("%016x", h.Sum64())
}

// wantCalls is the call list of the full test VM, before start or free.
func (tv *testVM) wantCalls() []string {
	vm := tv.vm
	return []string{
		"krun_create_ctx fw_at_load=1 fw=1",
		"krun_set_vm_config cpus=2 mib=1024",
		// TSI off.
		"krun_disable_implicit_vsock",
		"krun_add_vsock tsi=0",
		"krun_add_vsock_port2 port=1024 path=" + vm.Agent.Socket + " listen=1",
		// The boot folder, read-only, with our init.
		"krun_disable_implicit_init",
		"krun_add_virtiofs3 tag=/dev/root path=" + vm.BootDir + " shm=0 ro=1 implicit_init=0",
		fmt.Sprintf("krun_fs_add_overlay_file tag=/dev/root path=init.krun len=%d fnv=%s mode=100755 one_shot=0", len(tv.init), tv.initFNV()),
		// Raw disks; the base disk is read-only.
		"krun_add_disk3 id=sandpit-base path=" + vm.Disks[0].Path + " format=0 ro=1 direct=0 sync=1",
		"krun_add_disk3 id=sandpit-rw path=" + vm.Disks[1].Path + " format=0 ro=0 direct=0 sync=1",
		"krun_add_virtiofs4 tag=m0 path=" + vm.Shares[0].Path + " shm=0 ro=0 semantics=1",
		"krun_add_virtiofs4 tag=m1 path=" + vm.Shares[1].Path + " shm=0 ro=1 semantics=1",
		"krun_add_net_unixgram path=(null) fd_given=1 mac=5a:94:ef:e4:0c:de features=0 flags=0",
		"krun_disable_implicit_console",
		"krun_add_serial_console_default in=-1 out_given=1",
		"krun_set_kernel_console id=" + kernelConsole(),
	}
}

func equalCalls(t *testing.T, got, want []string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("libkrun calls:\n%s\n\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestCheckCalls(t *testing.T) {
	l := sharedLib(t)
	tv := newTestVM(t)
	if err := l.Check(tv.vm); err != nil {
		t.Fatal(err)
	}
	equalCalls(t, tv.calls(t), append(tv.wantCalls(), "krun_free_ctx"))

	// The fake got the descriptors of the description.
	buf := make([]byte, 64)
	unix.SetNonblock(tv.netPeer, true)
	n, err := unix.Read(tv.netPeer, buf)
	if err != nil || string(buf[:n]) != "fake frame" {
		t.Errorf("network peer read %q, %v", buf[:max(n, 0)], err)
	}
	tv.console.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err = tv.console.Read(buf)
	if err != nil || string(buf[:n]) != "fake console\n" {
		t.Errorf("console read %q, %v", buf[:max(n, 0)], err)
	}
}

func runInThread(l *Lib, vm *vmspec.VM) error {
	// Run locks its thread; the thread ends with the goroutine.
	ch := make(chan error, 1)
	go func() { ch <- l.Run(vm) }()
	return <-ch
}

func TestRun(t *testing.T) {
	l := sharedLib(t)
	tv := newTestVM(t)
	err := runInThread(l, tv.vm)
	if err == nil || !errors.Is(err, syscall.EINVAL) || !strings.Contains(err.Error(), "krun_start_enter") {
		t.Fatalf("Run() = %v, want the krun_start_enter error", err)
	}
	equalCalls(t, tv.calls(t), append(tv.wantCalls(), "krun_start_enter"))

	// libkrun returns from krun_start_enter only on an error.
	tv = newTestVM(t)
	t.Setenv(envFakeStart, "0")
	if err := runInThread(l, tv.vm); err == nil || !strings.Contains(err.Error(), "no error") {
		t.Fatalf("Run() = %v", err)
	}
}

func TestContext(t *testing.T) {
	l := sharedLib(t)
	tv := newTestVM(t)
	c, err := l.Configure(tv.vm)
	if err != nil {
		t.Fatal(err)
	}
	equalCalls(t, tv.calls(t), tv.wantCalls())
	if err := c.Free(); err != nil {
		t.Fatal(err)
	}
	if err := c.Free(); err == nil || !strings.Contains(err.Error(), "already used") {
		t.Fatalf("second Free() = %v", err)
	}
	if err := c.Start(); err == nil || !strings.Contains(err.Error(), "already used") {
		t.Fatalf("Start() after Free() = %v", err)
	}
	equalCalls(t, tv.calls(t), append(tv.wantCalls(), "krun_free_ctx"))

	tv = newTestVM(t)
	c, err = l.Configure(tv.vm)
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan error, 1)
	go func() { ch <- c.Start() }()
	if err := <-ch; !errors.Is(err, syscall.EINVAL) {
		t.Fatalf("Start() = %v", err)
	}
	if err := c.Free(); err == nil {
		t.Fatal("Free() after Start() gave no error")
	}
	equalCalls(t, tv.calls(t), append(tv.wantCalls(), "krun_start_enter"))
}

func TestBuilderVM(t *testing.T) {
	l := sharedLib(t)
	tv := newTestVM(t)
	vm := tv.vm
	vm.Net, vm.Shares, vm.Console = nil, nil, vmspec.Console{}
	vm.Disks = vm.Disks[1:]
	vm.CPUs, vm.MemoryMiB = 1, 512
	if err := l.Check(vm); err != nil {
		t.Fatal(err)
	}
	equalCalls(t, tv.calls(t), []string{
		"krun_create_ctx fw_at_load=1 fw=1",
		"krun_set_vm_config cpus=1 mib=512",
		// TSI stays off with no network card.
		"krun_disable_implicit_vsock",
		"krun_add_vsock tsi=0",
		"krun_add_vsock_port2 port=1024 path=" + vm.Agent.Socket + " listen=1",
		"krun_disable_implicit_init",
		"krun_add_virtiofs3 tag=/dev/root path=" + vm.BootDir + " shm=0 ro=1 implicit_init=0",
		fmt.Sprintf("krun_fs_add_overlay_file tag=/dev/root path=init.krun len=%d fnv=%s mode=100755 one_shot=0", len(tv.init), tv.initFNV()),
		"krun_add_disk3 id=sandpit-rw path=" + vm.Disks[0].Path + " format=0 ro=0 direct=0 sync=1",
		"krun_disable_implicit_console",
		"krun_free_ctx",
	})
}

func TestNetPath(t *testing.T) {
	l := sharedLib(t)
	tv := newTestVM(t)
	p := filepath.Join(tv.dir, "net.sock")
	c, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: p, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	tv.vm.Net = &vmspec.Net{Path: p, MAC: "02:00:00:00:00:02"}
	if err := l.Check(tv.vm); err != nil {
		t.Fatal(err)
	}
	want := "krun_add_net_unixgram path=" + p + " fd_given=0 mac=02:00:00:00:00:02 features=0 flags=0"
	if !strings.Contains(strings.Join(tv.calls(t), "\n"), want) {
		t.Fatalf("no %q in:\n%s", want, strings.Join(tv.calls(t), "\n"))
	}
}

// TestCallErrors makes each libkrun call fail, and checks that the error
// names the call and that the context is freed.
func TestCallErrors(t *testing.T) {
	l := sharedLib(t)
	for _, fn := range []string{
		"krun_create_ctx", "krun_set_vm_config", "krun_disable_implicit_vsock", "krun_add_vsock",
		"krun_add_vsock_port2", "krun_disable_implicit_init", "krun_add_virtiofs3",
		"krun_fs_add_overlay_file", "krun_add_disk3", "krun_add_virtiofs4",
		"krun_add_net_unixgram", "krun_disable_implicit_console",
		"krun_add_serial_console_default", "krun_set_kernel_console",
	} {
		t.Run(fn, func(t *testing.T) {
			tv := newTestVM(t)
			t.Setenv(envFakeFail, fn)
			err := l.Check(tv.vm)
			if err == nil || !errors.Is(err, syscall.EIO) || !strings.Contains(err.Error(), fn+":") {
				t.Fatalf("Check() = %v, want an error from %s", err, fn)
			}
			calls := tv.calls(t)
			if fn == "krun_create_ctx" {
				if len(calls) != 0 {
					t.Fatalf("calls after the failed create: %q", calls)
				}
				return
			}
			if len(calls) == 0 || calls[len(calls)-1] != "krun_free_ctx" {
				t.Fatalf("the context was not freed:\n%s", strings.Join(calls, "\n"))
			}
		})
	}
}

// TestAgentSocketExists checks that a file at the agent socket path stops
// the VM before any libkrun call. libkrun refuses such a path.
func TestAgentSocketExists(t *testing.T) {
	l := sharedLib(t)
	tv := newTestVM(t)
	if err := os.WriteFile(tv.vm.Agent.Socket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := l.Check(tv.vm)
	if err == nil || !strings.Contains(err.Error(), "exists") {
		t.Fatalf("Check() = %v", err)
	}
	if calls := tv.calls(t); len(calls) != 0 {
		t.Fatalf("libkrun calls after a failed check: %q", calls)
	}
}

func TestPrepareErrors(t *testing.T) {
	l := sharedLib(t)
	tests := []struct {
		name string
		edit func(*testing.T, *testVM)
		want string
	}{
		{"invalid", func(_ *testing.T, tv *testVM) { tv.vm.CPUs = 0 }, "CPUs"},
		{"no init", func(_ *testing.T, tv *testVM) { tv.vm.InitPath = "" }, "init_path is empty"},
		{"kernel", func(_ *testing.T, tv *testVM) { tv.vm.Kernel = "/boot/Image" }, "libkrunfw"},
		{"no boot folder", func(_ *testing.T, tv *testVM) { tv.vm.BootDir = filepath.Join(tv.dir, "none") }, "boot_dir"},
		{"boot file", func(_ *testing.T, tv *testVM) { tv.vm.BootDir = tv.vm.InitPath }, "not a folder"},
		{"init folder", func(_ *testing.T, tv *testVM) { tv.vm.InitPath = tv.vm.BootDir }, "not a regular file"},
		{"empty init", func(t *testing.T, tv *testVM) {
			if err := os.WriteFile(tv.vm.InitPath, nil, 0o755); err != nil {
				t.Fatal(err)
			}
		}, "bytes"},
		{"missing init", func(_ *testing.T, tv *testVM) { tv.vm.InitPath = filepath.Join(tv.dir, "none") }, "init binary"},
		{"missing disk", func(_ *testing.T, tv *testVM) { tv.vm.Disks[0].Path = filepath.Join(tv.dir, "none") }, "disk sandpit-base"},
		{"disk folder", func(_ *testing.T, tv *testVM) { tv.vm.Disks[1].Path = tv.vm.BootDir }, "not a regular file"},
		{"one file for two disks", func(t *testing.T, tv *testVM) {
			link := filepath.Join(tv.dir, "base-link.ext4")
			if err := os.Symlink(tv.vm.Disks[1].Path, link); err != nil {
				t.Fatal(err)
			}
			tv.vm.Disks[0].Path = link
		}, "the same file as disk sandpit-base"},
		{"share file", func(_ *testing.T, tv *testVM) { tv.vm.Shares[0].Path = tv.vm.InitPath }, "share m0"},
		{"no socket folder", func(_ *testing.T, tv *testVM) {
			tv.vm.Agent.Socket = filepath.Join(tv.dir, "none", "agent.sock")
		}, "folder of the agent socket"},
		{"stream socket", func(t *testing.T, tv *testVM) {
			fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { unix.Close(fds[0]); unix.Close(fds[1]) })
			tv.vm.Net.FD = fds[0]
		}, "not a SOCK_DGRAM"},
		{"closed network descriptor", func(_ *testing.T, tv *testVM) { tv.vm.Net.FD = 1000 }, "network descriptor"},
		{"network path not a socket", func(_ *testing.T, tv *testVM) {
			tv.vm.Net = &vmspec.Net{Path: tv.vm.InitPath, MAC: "02:00:00:00:00:02"}
		}, "not a socket"},
		{"read-only console", func(_ *testing.T, tv *testVM) { tv.vm.Console.FD = int(tv.console.Fd()) }, "not open for writing"},
		{"closed console", func(_ *testing.T, tv *testVM) { tv.vm.Console.FD = 1001 }, "console descriptor"},
	}
	if os.Geteuid() != 0 {
		tests = append(tests, struct {
			name string
			edit func(*testing.T, *testVM)
			want string
		}{"read-only rw disk", func(_ *testing.T, tv *testVM) { tv.vm.Disks[0].ReadOnly = false }, "cannot write"})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tv := newTestVM(t)
			tt.edit(t, tv)
			for _, f := range []func(*vmspec.VM) error{l.Check, func(vm *vmspec.VM) error { return runInThread(l, vm) }} {
				err := f(tv.vm)
				if err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Fatalf("error %v, want one with %q", err, tt.want)
				}
			}
			if calls := tv.calls(t); len(calls) != 0 {
				t.Fatalf("libkrun calls after a failed check: %q", calls)
			}
		})
	}
	if err := l.Check(nil); err == nil {
		t.Fatal("Check(nil) gave no error")
	}
}

func TestOpenErrors(t *testing.T) {
	f := getFakes(t)
	tests := []struct {
		name, lib, fw, want string
	}{
		{"relative fw", f.krun, "libkrunfw.so.5", "not an absolute clean path"},
		{"relative lib", "libkrun.so.1", f.fw, "not an absolute clean path"},
		{"dot fw", f.krun, "./libkrunfw.so.5", "not an absolute clean path"},
		{"unclean lib", filepath.Dir(f.krun) + "/../krun/libkrun.so.1", f.fw, "not an absolute clean path"},
		{"empty lib", "", f.fw, "not an absolute clean path"},
		{"zero byte", f.krun + "\x00x", f.fw, "not an absolute clean path"},
		{"missing fw", f.krun, filepath.Join(fakeDir, "none.so"), "cannot load libkrunfw"},
		{"missing lib", filepath.Join(fakeDir, "none.so"), f.fw, "cannot load libkrun"},
		{"fw without soname", f.krun, f.noSoname, "does not refer to this file"},
		{"missing function", f.noDisk, f.fw, "has no function krun_add_disk3"},
		{"other soname", f.krun2, f.fw, "is not the libkrun 1.x library"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l, err := Open(tt.lib, tt.fw)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Open() = %v, %v; want an error with %q", l, err, tt.want)
			}
		})
	}
	// A second Open of the same files gives the same libraries.
	l, err := Open(f.krun, f.fw)
	if err != nil {
		t.Fatal(err)
	}
	if l.handle() != sharedLib(t).handle() {
		t.Fatal("a second Open loaded another copy")
	}
}

func TestInitLog(t *testing.T) {
	// libkrun allows one log set-up for each process, so a new process
	// does the test.
	f := getFakes(t)
	runChild(t, "initlog", "SANDPIT_KRUN_TEST_LIB="+f.krun, "SANDPIT_KRUN_TEST_FW="+f.fw)
}

// TestRealLibkrun runs the binding against a real libkrun and libkrunfw,
// for example the builds of packaging/guest. It runs in new processes: a
// process can load only one libkrun.so.1, and a libkrun panic stops the
// whole process.
func TestRealLibkrun(t *testing.T) {
	lib, fw := os.Getenv(envRealKrun), os.Getenv(envRealKrunfw)
	if lib == "" || fw == "" {
		t.Skipf("set %s and %s to test the real libraries", envRealKrun, envRealKrunfw)
	}
	runChild(t, "real")
	if _, err := os.Stat("/dev/kvm"); err == nil {
		t.Log("this host has /dev/kvm; the start test runs only on a host with no KVM")
		return
	}
	// With no KVM, libkrun 1.19.8 loads the kernel from libkrunfw, then
	// stops the process with a panic when it cannot open /dev/kvm. The
	// test checks only that libkrun found the libkrunfw that Open loaded.
	out, _ := childOutput("real-start")
	switch {
	case !bytes.Contains(out, []byte(startMarker)):
		t.Fatalf("the child did not reach krun_start_enter:\n%s", out)
	case bytes.Contains(out, []byte(resultENOENT)), bytes.Contains(out, []byte("Couldn't find or load")):
		t.Fatalf("libkrun did not find libkrunfw:\n%s", out)
	case bytes.Contains(out, []byte("Can't load libkrunfw symbols")):
		t.Fatalf("libkrun found no kernel in libkrunfw:\n%s", out)
	}
	t.Logf("krun_start_enter with no KVM: %s", firstLine(out, "RESULT:", "panicked", "Error creating"))
}

// Markers of the child output for the start test.
const (
	startMarker  = "START: krun_start_enter"
	resultENOENT = "RESULT: ENOENT"
)

func firstLine(out []byte, keys ...string) string {
	for _, line := range strings.Split(string(out), "\n") {
		for _, k := range keys {
			if strings.Contains(line, k) {
				return strings.TrimSpace(line)
			}
		}
	}
	return "(no result line)"
}

func childOutput(job string, env ...string) ([]byte, error) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestChild$", "-test.count=1", "-test.v")
	cmd.Env = append(append(os.Environ(), envChild+"="+job), env...)
	return cmd.CombinedOutput()
}

func runChild(t *testing.T, job string, env ...string) {
	t.Helper()
	out, err := childOutput(job, env...)
	if err != nil || !bytes.Contains(out, []byte("--- PASS: TestChild")) {
		t.Fatalf("child %s: %v\n%s", job, err, out)
	}
}

// TestChild is the test of a child process. It does nothing in a normal
// test run.
func TestChild(t *testing.T) {
	job := os.Getenv(envChild)
	switch job {
	case "":
		t.Skip("runs only in a child process")
	case "initlog":
		childInitLog(t)
	case "real", "real-start":
		childReal(t, job == "real-start")
	default:
		t.Fatalf("unknown job %q", job)
	}
}

func childInitLog(t *testing.T) {
	l, err := Open(os.Getenv("SANDPIT_KRUN_TEST_LIB"), os.Getenv("SANDPIT_KRUN_TEST_FW"))
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "calls.log")
	t.Setenv(envFakeLog, log)
	if err := l.InitLog(1, LogWarn); err == nil {
		t.Fatal("InitLog accepted standard output")
	}
	if err := l.InitLog(2, LogTrace+1); err == nil {
		t.Fatal("InitLog accepted a bad level")
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := l.InitLog(int(w.Fd()), LogWarn); err != nil {
		t.Fatal(err)
	}
	// libkrun got a copy, so our descriptor can close.
	w.Close()
	buf := make([]byte, 64)
	r.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err := r.Read(buf)
	if err != nil || string(buf[:n]) != "fake libkrun log\n" {
		t.Fatalf("log pipe read %q, %v", buf[:max(n, 0)], err)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	// Level warn, no colours, no RUST_LOG.
	if got := strings.TrimSpace(string(data)); got != "krun_init_log level=2 style=2 options=1" {
		t.Fatalf("calls %q", got)
	}
	if err := l.InitLog(2, LogWarn); err == nil || !strings.Contains(err.Error(), "already") {
		t.Fatalf("second InitLog() = %v", err)
	}
}

func childReal(t *testing.T, start bool) {
	l, err := Open(os.Getenv(envRealKrun), os.Getenv(envRealKrunfw))
	if err != nil {
		t.Fatal(err)
	}
	tv := newTestVM(t)
	if !start {
		// Every configuration call must return 0.
		if err := l.Check(tv.vm); err != nil {
			t.Fatal(err)
		}
		// A second VM in the same process works too.
		if err := l.Check(newTestVM(t).vm); err != nil {
			t.Fatal(err)
		}
		return
	}
	// The parent reads these lines; a libkrun panic can stop the process
	// in krun_start_enter.
	fmt.Fprintln(os.Stderr, startMarker)
	err = runInThread(l, tv.vm)
	if errors.Is(err, syscall.ENOENT) {
		fmt.Fprintln(os.Stderr, resultENOENT)
	} else {
		fmt.Fprintln(os.Stderr, "RESULT:", err)
	}
	if err == nil {
		t.Fatal("Run returned no error")
	}
}
