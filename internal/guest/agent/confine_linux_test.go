//go:build linux && (amd64 || arm64)

package agent

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	seccomp "github.com/elastic/go-seccomp-bpf"
	"github.com/elastic/go-seccomp-bpf/arch"
	"golang.org/x/net/bpf"
	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// dockerCaps are the default capabilities of a kit (kits.defaultCaps).
var dockerCaps = []string{
	"CAP_AUDIT_WRITE", "CAP_CHOWN", "CAP_DAC_OVERRIDE", "CAP_FOWNER", "CAP_FSETID", "CAP_KILL",
	"CAP_MKNOD", "CAP_NET_BIND_SERVICE", "CAP_NET_RAW", "CAP_SETFCAP", "CAP_SETGID", "CAP_SETPCAP",
	"CAP_SETUID", "CAP_SYS_CHROOT",
}

// dockerCapMask is the bit set of dockerCaps.
const dockerCapMask = 0xa80425fb

func TestConfineKeep(t *testing.T) {
	keep, err := confineKeep(dockerCaps)
	if err != nil || keep != dockerCapMask {
		t.Fatalf("confineKeep(docker) = %#x, %v; want %#x", keep, err, uint64(dockerCapMask))
	}
	if keep, err := confineKeep(nil); err != nil || keep != confineKeepAll {
		t.Fatalf("confineKeep(nil) = %#x, %v", keep, err)
	}
	if len(confineCaps) != unix.CAP_LAST_CAP+1 {
		t.Errorf("the table has %d capabilities, want %d", len(confineCaps), unix.CAP_LAST_CAP+1)
	}
	_, err = confineKeep([]string{"CAP_CHOWN", "CAP_NOT_REAL\x1b[2J"})
	if err == nil || !strings.Contains(err.Error(), "CAP_NOT_REAL2J") || strings.Contains(err.Error(), "\x1b") {
		t.Fatalf("confineKeep(unknown) = %v", err)
	}
}

func TestDecodeConfineConfig(t *testing.T) {
	good := []string{
		`{"role":"holder","stage":"/run/sandpit-kit","devices":["/dev/fuse"],"pidns":true}`,
		`{"role":"holder","stage":"/run/sandpit-kit","privileged":true}`,
		`{"role":"exec","path":"/bin/sh","dir":"/w","files":3,"keep":5,"seccomp":true,"cred":{"uid":1000,"gid":1000,"groups":[27]}}`,
		`{"role":"exec","path":"/bin/sh","files":3}`,
		`{"role":"exec","path":"/bin/sh","files":3,"foreground":true,"ctty":2}`,
	}
	for _, s := range good {
		if _, err := decodeConfineConfig([]byte(s)); err != nil {
			t.Errorf("decode %s: %v", s, err)
		}
	}
	bad := []string{
		``,
		`{}`,
		`{"role":"other"}`,
		`{"role":"holder"}`,
		`{"role":"holder","stage":"/run/../x"}`,
		`{"role":"holder","stage":"/run","devices":["/etc/passwd"]}`,
		`{"role":"holder","stage":"/run","devices":["/dev/../etc"]}`,
		`{"role":"exec","path":"sh","files":3}`,
		`{"role":"exec","path":"/bin/sh","files":-1}`,
		`{"role":"exec","path":"/bin/sh","files":65}`,
		`{"role":"exec","path":"/bin/sh","dir":"/a\u0000b","files":3}`,
		`{"role":"exec","path":"/bin/sh","files":3,"extra":1}`,
		`{"role":"exec","path":"/bin/sh","files":3} {}`,
		`{"role":"exec","path":"/bin/sh","files":3,"foreground":true,"ctty":3}`,
		`{"role":"exec","path":"/bin/sh","files":3,"foreground":true,"ctty":-1}`,
		`{"role":"exec","path":"/bin/sh","files":3,"ctty":1}`,
		`{"role":"exec","path":"/bin/sh","files":3,"cred":{"uid":1,"gid":1,"groups":[` + strings.Repeat("1,", 1024) + `1]}}`,
		strings.Repeat(" ", maxConfineConfig+1),
	}
	for _, s := range bad {
		if _, err := decodeConfineConfig([]byte(s)); err == nil {
			t.Errorf("decode %.80q: no error", s)
		}
	}
}

// FuzzConfineConfig checks that the decoder never panics, and that a
// config that it accepts passes the check again after a round trip.
func FuzzConfineConfig(f *testing.F) {
	f.Add([]byte(`{"role":"holder","stage":"/run/sandpit-kit","devices":["/dev/fuse"],"pidns":true}`))
	f.Add([]byte(`{"role":"exec","path":"/bin/sh","dir":"/w","files":3,"keep":5,"seccomp":true,"cred":{"uid":1000,"gid":1000,"groups":[27]}}`))
	f.Add([]byte(`{"role":"exec"}`))
	f.Add([]byte(`{"role":"exec","path":"/bin/sh","files":3,"foreground":true,"ctty":0}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		c, err := decodeConfineConfig(data)
		if err != nil {
			return
		}
		b, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		c2, err := decodeConfineConfig(b)
		if err != nil {
			t.Fatalf("round trip of %q: %v", b, err)
		}
		if c2.Role != c.Role || c2.Path != c.Path || c2.Keep != c.Keep || c2.Foreground != c.Foreground || c2.Ctty != c.Ctty || !slices.Equal(c2.Devices, c.Devices) {
			t.Fatalf("round trip changed %+v to %+v", c, c2)
		}
	})
}

func TestConfineReport(t *testing.T) {
	r := confineReport{Stage: confineStageDevice, Errno: uint32(unix.ENOENT), Index: 1}
	got, ok := parseConfineReport(r.bytes())
	if !ok || got != r {
		t.Fatalf("round trip = %+v, %v", got, ok)
	}
	err := got.err([]string{"/dev/a", "/dev/fuse"})
	if err == nil || !strings.Contains(err.Error(), "/dev/fuse") || !errors.Is(err, unix.ENOENT) {
		t.Fatalf("err = %v", err)
	}
	if err := (confineReport{Stage: confineStageStart, Errno: uint32(unix.EACCES)}).err(nil); err != unix.EACCES {
		t.Fatalf("a start error = %v, want EACCES as is", err)
	}
	if err := (confineReport{Stage: confineStageSeccomp, Errno: uint32(unix.EINVAL)}).err(nil); err == nil || !strings.Contains(err.Error(), "seccomp") {
		t.Fatalf("a seccomp error = %v", err)
	}
	for _, b := range [][]byte{nil, make([]byte, 11), make([]byte, 13), (confineReport{Stage: 99}).bytes(), (confineReport{Errno: 5000}).bytes()} {
		if _, ok := parseConfineReport(b); ok {
			t.Errorf("parseConfineReport(%x) accepted", b)
		}
	}
}

// confineSim runs the default filter in the BPF machine of x/net/bpf.
type confineSim struct {
	t      *testing.T
	vm     *bpf.VM
	archID uint32
	nr     map[string]int
}

func newConfineSim(t *testing.T, keep uint64) *confineSim {
	t.Helper()
	raw, err := confineProgramBPF(keep)
	if err != nil {
		t.Fatal(err)
	}
	insts := make([]bpf.Instruction, len(raw))
	for i, r := range raw {
		insts[i] = r.Disassemble()
	}
	vm, err := bpf.NewVM(insts)
	if err != nil {
		t.Fatal(err)
	}
	info, err := arch.GetInfo("")
	if err != nil {
		t.Fatal(err)
	}
	return &confineSim{t: t, vm: vm, archID: uint32(info.ID), nr: info.SyscallNames}
}

// run returns the action for the call name with args. The machine of
// x/net/bpf loads big-endian words, so each 32-bit word of seccomp_data
// is stored big-endian at its offset.
func (s *confineSim) run(archID uint32, name string, args ...uint64) uint32 {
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

func TestConfineFilter(t *testing.T) {
	allow, eperm, enosys := uint32(seccomp.ActionAllow), uint32(confineActionEPERM), uint32(confineActionENOSYS)
	// Each name of the lists is a system call of amd64 or of arm64.
	amd, _ := arch.GetInfo("amd64")
	arm, _ := arch.GetInfo("arm64")
	lists := [][]string{confineAlwaysDenied}
	for _, g := range confineCapDenied {
		lists = append(lists, g.names)
	}
	for _, l := range lists {
		for _, n := range l {
			_, a := amd.SyscallNames[n]
			_, b := arm.SyscallNames[n]
			if !a && !b {
				t.Errorf("%s is not a system call of amd64 or arm64", n)
			}
		}
	}
	def := newConfineSim(t, dockerCapMask)
	fuse := newConfineSim(t, dockerCapMask|1<<unix.CAP_SYS_ADMIN)
	all := newConfineSim(t, confineKeepAll)
	type call struct {
		name           string
		args           []uint64
		def, fuse, all uint32
	}
	calls := []call{
		{"read", nil, allow, allow, allow},
		{"execve", nil, allow, allow, allow},
		{"ptrace", nil, allow, allow, allow},
		{"chroot", nil, allow, allow, allow},
		{"keyctl", nil, eperm, eperm, eperm},
		{"add_key", nil, eperm, eperm, eperm},
		{"io_uring_setup", nil, eperm, eperm, eperm},
		{"mount", nil, eperm, allow, allow},
		{"umount2", nil, eperm, allow, allow},
		{"unshare", nil, eperm, allow, allow},
		{"setns", nil, eperm, allow, allow},
		{"open_tree", nil, eperm, allow, allow},
		{"bpf", nil, eperm, allow, allow},
		{"perf_event_open", nil, eperm, allow, allow},
		{"init_module", nil, eperm, eperm, allow},
		{"reboot", nil, eperm, eperm, allow},
		{"settimeofday", nil, eperm, eperm, allow},
		{"open_by_handle_at", nil, eperm, eperm, allow},
		{"userfaultfd", nil, eperm, eperm, allow},
		{"kcmp", nil, eperm, eperm, allow},
		{"pidfd_getfd", nil, eperm, eperm, allow},
		{"process_madvise", nil, eperm, eperm, allow},
		{"socket", []uint64{unix.AF_INET}, allow, allow, allow},
		{"socket", []uint64{unix.AF_UNIX}, allow, allow, allow},
		{"socket", []uint64{unix.AF_VSOCK}, eperm, eperm, eperm},
		// The kernel reads only the low 32 bits of the family.
		{"socket", []uint64{1<<32 | unix.AF_VSOCK}, eperm, eperm, eperm},
		{"clone", []uint64{uint64(unix.SIGCHLD)}, allow, allow, allow},
		{"clone", []uint64{unix.CLONE_VM | unix.CLONE_THREAD | unix.CLONE_SIGHAND}, allow, allow, allow},
		{"clone", []uint64{unix.CLONE_NEWUSER | uint64(unix.SIGCHLD)}, eperm, allow, allow},
		{"clone", []uint64{unix.CLONE_NEWNS}, eperm, allow, allow},
		{"clone3", nil, enosys, allow, allow},
	}
	for _, c := range calls {
		if got := def.run(def.archID, c.name, c.args...); got != c.def {
			t.Errorf("default %s%v = %#x, want %#x", c.name, c.args, got, c.def)
		}
		if got := fuse.run(fuse.archID, c.name, c.args...); got != c.fuse {
			t.Errorf("fuse %s%v = %#x, want %#x", c.name, c.args, got, c.fuse)
		}
		if got := all.run(all.archID, c.name, c.args...); got != c.all {
			t.Errorf("all %s%v = %#x, want %#x", c.name, c.args, got, c.all)
		}
	}
	// A call of another architecture fails, also a call that the
	// filter allows.
	if got := def.run(uint32(arch.I386.ID), "read"); got != eperm {
		t.Errorf("an i386 call = %#x, want EPERM", got)
	}
}

// needConfine skips a test that needs root with CAP_SYS_ADMIN to make
// namespaces.
func needConfine(t *testing.T) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("the confinement needs root")
	}
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capget(&hdr, &data[0]); err != nil || data[0].Effective&(1<<unix.CAP_SYS_ADMIN) == 0 {
		t.Skip("the confinement needs CAP_SYS_ADMIN")
	}
}

// confineGuest starts a guest with the confinement c, runs kit.start, and
// stops the holder at the end of the test.
func confineGuest(t *testing.T, c guestproto.KitConfine, startup []guestproto.KitHook) (*testGuest, guestproto.Response) {
	t.Helper()
	g := startGuest(t, guestproto.Config{Kit: &guestproto.KitConfig{Confine: c, Startup: startup}}, nil)
	t.Cleanup(func() {
		if st := confineCur.Swap(nil); st != nil {
			st.stop()
		}
	})
	return g, g.kitCall(guestproto.OpKitStart)
}

// execOutput runs argv as root in the guest and returns the exit code and
// the output.
func execOutput(t *testing.T, g *testGuest, id string, argv ...string) (int, string) {
	t.Helper()
	g.start(guestproto.Request{ExecID: id, Argv: argv, User: "root"})
	a := g.attach(id)
	code := a.wait()
	return code, a.out.String() + a.stderr.String()
}

// statusField returns a field of /proc/self/status.
func statusField(status, name string) string {
	for _, l := range strings.Split(status, "\n") {
		if v, ok := strings.CutPrefix(l, name+":"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func TestConfineDefault(t *testing.T) {
	needConfine(t)
	m := sharedTestDir(t)
	hook := []guestproto.KitHook{{Kit: "example.com/kit:1", User: guestproto.KitUserRoot, Argv: []string{"/bin/sh", "-c", "grep -E '^(CapBnd|Seccomp):' /proc/self/status > " + m + "/hook"}}}
	g, resp := confineGuest(t, guestproto.KitConfine{Caps: dockerCaps, Seccomp: guestproto.KitSeccompDefault, PIDNS: guestproto.KitPIDNSChild}, hook)
	if !resp.OK {
		t.Fatalf("kit.start = %+v\nlog:\n%s", resp, g.log.String())
	}
	if !strings.Contains(g.log.String(), "the workload is confined: 14 capabilities, seccomp default, PID namespace child, 0 devices") {
		t.Errorf("the log has no confinement line:\n%s", g.log.String())
	}
	// The startup hook ran in the confinement.
	hookOut := waitTestFile(t, m+"/hook")
	if statusField(hookOut, "CapBnd") != fmt.Sprintf("%016x", dockerCapMask) || statusField(hookOut, "Seccomp") != "2" {
		t.Errorf("the hook has %q", hookOut)
	}

	code, out := execOutput(t, g, "status", "/bin/cat", "/proc/self/status")
	if code != 0 {
		t.Fatalf("cat = %d %q", code, out)
	}
	if got := statusField(out, "CapBnd"); got != fmt.Sprintf("%016x", dockerCapMask) {
		t.Errorf("CapBnd = %s", got)
	}
	if got := statusField(out, "CapInh"); got != "0000000000000000" {
		t.Errorf("CapInh = %s", got)
	}
	if got := statusField(out, "Seccomp"); got != "2" {
		t.Errorf("Seccomp = %s", got)
	}
	// The new PID namespace: PID 1 is the holder, and the command is not
	// PID 1.
	code, out = execOutput(t, g, "pid1", "/bin/sh", "-c", "tr '\\0' ' ' < /proc/1/cmdline; echo; echo $$")
	if code != 0 || !strings.HasPrefix(out, confineProgram+" ") {
		t.Errorf("/proc/1/cmdline = %d %q", code, out)
	}
	if lines := strings.Split(strings.TrimSpace(out), "\n"); len(lines) != 2 || lines[1] == "1" {
		t.Errorf("the shell PID is %q", out)
	}
	// The small /dev.
	code, out = execOutput(t, g, "dev", "/bin/ls", "-1", "/dev")
	if code != 0 {
		t.Fatalf("ls /dev = %d %q", code, out)
	}
	for _, want := range []string{"null", "zero", "urandom", "pts", "ptmx", "fd", "stdin"} {
		if !slices.Contains(strings.Fields(out), want) {
			t.Errorf("/dev has no %s: %q", want, out)
		}
	}
	for _, not := range []string{"fuse", "kmsg", "mem"} {
		if slices.Contains(strings.Fields(out), not) {
			t.Errorf("/dev has %s: %q", not, out)
		}
	}
	// The seccomp filter refuses mount and unshare.
	if code, out = execOutput(t, g, "unshare", "/usr/bin/unshare", "-m", "true"); code == 0 {
		t.Errorf("unshare -m worked: %q", out)
	}
	// /proc/sys and /sys are read-only.
	code, out = execOutput(t, g, "ro", "/usr/bin/awk", `$5 == "/proc/sys" || $5 == "/sys" { print $5, $6 }`, "/proc/self/mountinfo")
	if code != 0 || !strings.Contains(out, "/proc/sys ro,") || !strings.Contains(out, "/sys ro,") {
		t.Errorf("the mounts are %d %q", code, out)
	}
	// A command that cannot start gives the error at once, as without
	// the confinement: here, execve fails because the interpreter of the
	// script does not exist.
	writeTestFile(t, m+"/bad", "#!/no/such/interpreter\n", 0o755)
	resp, err := g.client.Call(guestproto.Request{Op: guestproto.OpExecStart, ExecID: "bad", Argv: []string{m + "/bad"}, User: "root"})
	if err == nil || resp.OK || resp.PID != 0 || !strings.Contains(err.Error(), "no such file") {
		t.Errorf("start of a script with no interpreter = %+v, %v", resp, err)
	}
	// The host /dev did not change.
	if _, err := os.Stat("/dev/kmsg"); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stat /dev/kmsg: %v", err)
	}
}

func TestConfinePrivilegedInitial(t *testing.T) {
	needConfine(t)
	all := make([]string, 0, len(confineCaps))
	for n := range confineCaps {
		all = append(all, n)
	}
	g, resp := confineGuest(t, guestproto.KitConfine{Caps: all, Seccomp: guestproto.KitSeccompOff, PIDNS: guestproto.KitPIDNSInitial}, nil)
	if !resp.OK {
		t.Fatalf("kit.start = %+v\nlog:\n%s", resp, g.log.String())
	}
	code, out := execOutput(t, g, "status", "/bin/cat", "/proc/self/status")
	if code != 0 {
		t.Fatalf("cat = %d %q", code, out)
	}
	bnd, err := strconv.ParseUint(statusField(out, "CapBnd"), 16, 64)
	if err != nil {
		t.Fatalf("CapBnd in %q: %v", out, err)
	}
	for _, c := range []int{unix.CAP_SYS_ADMIN, unix.CAP_SYS_MODULE, unix.CAP_SYS_RAWIO} {
		if bnd&(1<<c) == 0 {
			t.Errorf("CapBnd %x has no capability %d", bnd, c)
		}
	}
	if got := statusField(out, "Seccomp"); got != "0" {
		t.Errorf("Seccomp = %s", got)
	}
	// The PID namespace of the guest: the command sees the guest agent.
	code, out = execOutput(t, g, "self", "/bin/sh", "-c", "test -d /proc/"+strconv.Itoa(os.Getpid())+" && echo seen")
	if code != 0 || !strings.Contains(out, "seen") {
		t.Errorf("the command does not see the guest agent: %d %q", code, out)
	}
}

func TestConfineDevices(t *testing.T) {
	needConfine(t)
	c := guestproto.KitConfine{Caps: append(slices.Clone(dockerCaps), "CAP_SYS_ADMIN"), Seccomp: guestproto.KitSeccompDefault, PIDNS: guestproto.KitPIDNSChild, Devices: []string{"/dev/full"}}
	g, resp := confineGuest(t, c, nil)
	if !resp.OK {
		t.Fatalf("kit.start = %+v\nlog:\n%s", resp, g.log.String())
	}
	code, out := execOutput(t, g, "dev", "/bin/sh", "-c", "test -c /dev/full && grep -E '^(CapBnd|Seccomp):' /proc/self/status")
	if code != 0 {
		t.Fatalf("test -c /dev/full = %d %q", code, out)
	}
	if bnd, _ := strconv.ParseUint(statusField(out, "CapBnd"), 16, 64); bnd != dockerCapMask|1<<unix.CAP_SYS_ADMIN {
		t.Errorf("CapBnd = %x", bnd)
	}
	// A device that the guest does not have stops kit.start.
	confineCur.Swap(nil).stop()
	c.Devices = []string{"/dev/sandpit-no-such-device"}
	g, resp = confineGuest(t, c, nil)
	if resp.OK || !strings.Contains(resp.Error, "/dev/sandpit-no-such-device") {
		t.Fatalf("kit.start with a missing device = %+v", resp)
	}
	if confineCur.Load() != nil {
		t.Error("a failed confinement is in use")
	}
	_ = g
}

// The shim gives the exit code of the command, and a signal to the
// process group of the shim gets to the command.
func TestConfineExitAndSignal(t *testing.T) {
	needConfine(t)
	g, resp := confineGuest(t, guestproto.KitConfine{Caps: dockerCaps, PIDNS: guestproto.KitPIDNSChild}, nil)
	if !resp.OK {
		t.Fatalf("kit.start = %+v", resp)
	}
	if code, out := execOutput(t, g, "exit", "/bin/sh", "-c", "exit 7"); code != 7 {
		t.Errorf("exit code = %d %q", code, out)
	}
	g.start(guestproto.Request{ExecID: "sleep", Argv: []string{"/bin/sleep", "60"}, User: "root"})
	a := g.attach("sleep")
	if r := g.call(guestproto.Request{Op: guestproto.OpExecSignal, ExecID: "sleep", Signal: "TERM"}); !r.OK {
		t.Fatalf("signal = %+v", r)
	}
	if code := a.wait(); code != 128+int(syscall.SIGTERM) {
		t.Errorf("exit code after SIGTERM = %d", code)
	}
}

// TestConfineTerminal checks that a command with a terminal leads the
// foreground process group of the terminal in its PID namespace, so that
// a shell with job control can start.
func TestConfineTerminal(t *testing.T) {
	needConfine(t)
	g, resp := confineGuest(t, guestproto.KitConfine{Caps: dockerCaps, PIDNS: guestproto.KitPIDNSChild}, nil)
	if !resp.OK {
		t.Fatalf("kit.start = %+v", resp)
	}
	// Fields 5 and 8 of /proc/PID/stat are the process group and the
	// foreground process group of the terminal.
	g.start(guestproto.Request{ExecID: "tty", TTY: true, Argv: []string{"/bin/sh", "-c", `cut -d' ' -f5,8 /proc/$$/stat`}, User: "root"})
	a := g.attach("tty")
	if code := a.wait(); code != 0 {
		t.Fatalf("exit code %d, output %q", code, a.out.String())
	}
	pgrp, fg, ok := strings.Cut(strings.TrimSpace(a.out.String()), " ")
	if !ok || pgrp == "0" || pgrp != fg {
		t.Errorf("process group and foreground process group %q, want the same number that is not 0", a.out.String())
	}

	// A signal to the session gets to the command through the shim.
	g.start(guestproto.Request{ExecID: "ttysleep", TTY: true, Argv: []string{"/bin/sleep", "60"}, User: "root"})
	a = g.attach("ttysleep")
	if r := g.call(guestproto.Request{Op: guestproto.OpExecSignal, ExecID: "ttysleep", Signal: "TERM"}); !r.OK {
		t.Fatalf("signal = %+v", r)
	}
	if code := a.wait(); code != 128+int(syscall.SIGTERM) {
		t.Errorf("exit code after SIGTERM = %d", code)
	}
}

// TestConfineHolderTerm checks that the holder stops after a SIGTERM, as
// a shutdown of the guest agent sends one to each process: at once
// without a new PID namespace, and in the new PID namespace only when no
// other process of the namespace is left.
func TestConfineHolderTerm(t *testing.T) {
	needConfine(t)
	exited := func(st *confineState, d time.Duration) bool {
		select {
		case <-st.exited:
			return true
		case <-time.After(d):
			return false
		}
	}

	g, resp := confineGuest(t, guestproto.KitConfine{Caps: dockerCaps, PIDNS: guestproto.KitPIDNSChild}, nil)
	if !resp.OK {
		t.Fatalf("kit.start = %+v", resp)
	}
	st := confineCur.Load()
	g.start(guestproto.Request{ExecID: "sleep", Argv: []string{"/bin/sleep", "60"}, User: "root"})
	a := g.attach("sleep")
	if err := syscall.Kill(st.holder, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if exited(st, 500*time.Millisecond) {
		t.Fatal("the holder stopped while a process of its PID namespace runs")
	}
	if r := g.call(guestproto.Request{Op: guestproto.OpExecSignal, ExecID: "sleep", Signal: "TERM"}); !r.OK {
		t.Fatalf("signal = %+v", r)
	}
	if code := a.wait(); code != 128+int(syscall.SIGTERM) {
		t.Errorf("exit code after SIGTERM = %d", code)
	}
	if !exited(st, 10*time.Second) {
		t.Fatal("the holder did not stop after the last process of its PID namespace")
	}
	resp2, err := g.client.Call(guestproto.Request{Op: guestproto.OpExecStart, ExecID: "after", Argv: []string{"/bin/true"}, User: "root"})
	if err == nil || resp2.OK || !strings.Contains(err.Error(), "restart the sandbox") {
		t.Errorf("an exec after the stop of the holder = %+v, %v", resp2, err)
	}
	confineCur.Swap(nil).stop()

	_, resp = confineGuest(t, guestproto.KitConfine{Caps: dockerCaps, PIDNS: guestproto.KitPIDNSInitial}, nil)
	if !resp.OK {
		t.Fatalf("kit.start = %+v", resp)
	}
	st = confineCur.Load()
	if err := syscall.Kill(st.holder, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if !exited(st, 10*time.Second) {
		t.Fatal("the holder without a PID namespace did not stop after SIGTERM")
	}
}
