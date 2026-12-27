package vmm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/gateway/netstack"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/vmm/krun"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
	"github.com/itbm-labs/sandpit/internal/vmm/vmspec"
)

// The libkrun helper ("sandpit-vmm krun") holds one microVM. One process
// has the VMM, the user-space network stack and helper.sock:
//
//  1. The driver starts the helper in a new network namespace (see
//     vmmconf.KrunSysProcAttr). The helper refuses a namespace with a
//     network interface other than lo and the unused fallback tunnels of
//     the kernel (see fallbackTunnels).
//  2. The helper checks /dev/kvm. libkrun 1.19.8 panics in
//     krun_start_enter when it cannot open the device, so the helper
//     checks it first and gives a clear error.
//  3. It makes a SOCK_DGRAM socket pair for the network card. libkrun gets
//     one end (vmspec.Net.FD), and the network stack gets the other end
//     (netstack.LinkDgram).
//  4. It makes two pipes, for the guest console and for the libkrun log.
//     Goroutines copy them into vmm.log (see lineLog).
//  5. It listens on helper.sock, loads libkrun and makes all libkrun calls
//     but krun_start_enter (krun.Lib.Configure).
//  6. It applies its jail (applyKrunJail), and calls krun_start_enter on
//     the main thread. libkrun keeps that thread.
//
// When the guest powers off, libkrun ends the process with _exit(0). The
// daemon removes helper.sock and helper.pid. libkrun on Linux has no call
// that stops the VM from the host, so OpShutdown and SIGTERM end the
// process.

// init locks the main goroutine to the main thread of a libkrun helper,
// so that krun_start_enter runs on the main thread (see runKrun).
func init() {
	if len(os.Args) > 1 && os.Args[1] == "krun" {
		runtime.LockOSThread()
	}
}

// Settings of the libkrun helper.
const (
	// krunLogLevel is the level of the libkrun log in vmm.log.
	krunLogLevel = krun.LogWarn
	// netSocketBuffer is the send and receive buffer of each end of the
	// network socket pair. The kernel limits it to net.core.wmem_max and
	// net.core.rmem_max.
	netSocketBuffer = 1 << 20
	// kvmAPIVersion is the KVM API version that libkrun needs.
	kvmAPIVersion = 12
	// kvmGetAPIVersion is the KVM_GET_API_VERSION ioctl, _IO(0xAE, 0x00).
	kvmGetAPIVersion = 0xAE00
)

// Test hooks of the libkrun helper.
var (
	// krunCheckKVM checks the KVM device.
	krunCheckKVM = checkKVM
	// krunStart starts the VM. It returns only on an error.
	krunStart = (*krun.Context).Start
)

type krunHelper struct {
	cfg *vmmconf.Config
	log *slog.Logger
	out *cappedLog
	// lock is the lock of the data folder.
	lock *vmmconf.DataLock

	startedAt time.Time
	// root is the runtime folder (see helper.root).
	root *os.Root
	ln   net.Listener

	// status is /proc/self/status, open from before the jail.
	status *os.File
	stack  *netstack.Stack
	// logs are the pipes of the guest console and of the log of libkrun.
	logs []logCopy

	mu   sync.Mutex
	sess *helperproto.Session

	exitOnce sync.Once
}

// runKrun is "sandpit-vmm krun --config <vmm.json>". It returns only on an
// error: on success, libkrun ends the process when the guest powers off.
func runKrun(args []string) int {
	fs := flag.NewFlagSet("krun", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "the vmm.json file")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *cfgPath == "" || fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: sandpit-vmm krun --config <vmm.json>")
		return 2
	}
	out := newCappedLog(os.Stderr, maxLogBytes)
	log := slog.New(slog.NewTextHandler(out, nil))
	cfg, err := vmmconf.Load(*cfgPath)
	if err != nil {
		log.Error("cannot read the configuration", "err", err)
		return 1
	}
	if cfg.Kind != vmmconf.KindLibkrun {
		log.Error("the configuration is not for a libkrun helper", "kind", cfg.Kind)
		return 1
	}
	log = log.With("sandbox", cfg.SandboxID)
	// The lock stays until the process ends. With no lock, there is no
	// cleanup: the files in the runtime folder are of the other helper.
	lock, err := vmmconf.LockData(cfg.DataDir)
	if err != nil {
		log.Error("cannot start the helper", "err", err)
		return 1
	}
	defer lock.Close()
	warnNoLock(log, lock)
	h := &krunHelper{cfg: cfg, log: log, out: out, lock: lock}
	err = h.run()
	h.flushLogs()
	log.Error("helper stopped with an error", "err", err)
	h.cleanup()
	return 1
}

// run sets up the VM and starts it. It returns only on an error.
func (h *krunHelper) run() error {
	c := h.cfg
	h.startedAt = time.Now()
	h.log.Info("helper starting", "pid", os.Getpid(), "rootless", c.Plan.Rootless)
	if err := krunCheckKVM(kvmDevice); err != nil {
		return err
	}
	if err := checkNetNamespace(); err != nil {
		return err
	}
	if err := vmmconf.WriteFileAtomic(c.Path(vmmconf.PIDFile), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		return fmt.Errorf("write helper.pid: %w", err)
	}
	root, err := os.OpenRoot(c.RuntimeDir)
	if err != nil {
		return err
	}
	h.root = root
	if err := h.prepareDirs(); err != nil {
		return err
	}

	vmFD, stackFD, err := netSocketPair()
	if err != nil {
		return err
	}
	consoleR, consoleW, err := logPipe()
	if err != nil {
		return fmt.Errorf("console pipe: %w", err)
	}
	h.copyLog(consoleR, "console: ")
	krunR, krunW, err := logPipe()
	if err != nil {
		return fmt.Errorf("libkrun log pipe: %w", err)
	}
	h.copyLog(krunR, "libkrun: ")

	h.ln, err = (&helper{cfg: c, log: h.log}).listen()
	if err != nil {
		return err
	}
	h.stack, err = netstack.New(netstack.Options{TapFD: stackFD, Link: netstack.LinkDgram, MTU: c.MTU, Session: h.session, Logger: h.log})
	if err != nil {
		return err
	}

	v := c.VM
	lib, err := krun.Open(v.Libkrun, v.Libkrunfw)
	if err != nil {
		return err
	}
	// libkrun takes a copy of the descriptor.
	err = lib.InitLog(krunW, krunLogLevel)
	unix.Close(krunW)
	if err != nil {
		return err
	}
	spec, err := c.VMSpec(vmFD, consoleW)
	if err != nil {
		return err
	}
	vm, err := lib.Configure(spec)
	if err != nil {
		return fmt.Errorf("configure the VM: %w", err)
	}
	// Landlock allows no access to /proc after the jail.
	if h.status, err = os.Open("/proc/self/status"); err != nil {
		return err
	}

	abi, err := applyKrunJail(newKrunJail(c))
	if err != nil {
		return fmt.Errorf("jail: %w", err)
	}
	if abi < 1 {
		h.log.Warn("the kernel has no Landlock: only seccomp restricts the helper, and it has the file access of the host user")
	}

	// The signal set-up comes before the accept loop, so that it is in
	// place when the daemon gets the hello.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		s := <-sigs
		h.log.Info("signal received; stopping the VM", "signal", s.String())
		h.exit(0)
	}()
	// Go sends a SIGPIPE on a thread that Go did not make to the default
	// handler, which ends the process. libkrun can write to a pipe with no
	// reader, for example a FIFO of the guest in a share. That write must
	// fail with EPIPE and not stop the VM.
	signal.Ignore(syscall.SIGPIPE)
	go func() {
		if err := h.stack.Run(context.Background()); err != nil {
			h.log.Error("network stack stopped", "err", err)
			h.exit(1)
		}
	}()
	go h.acceptLoop()

	h.log.Info("starting the VM", "cpus", v.CPUs, "memory_mib", v.MemoryMiB, "landlock_abi", abi)
	// On the main thread, because of init. Start does not return while
	// the VM runs.
	return fmt.Errorf("start the VM: %w", krunStart(vm))
}

// prepareDirs makes the guest folder for the agent socket. virtio-fs sets
// the umask of the process to 0, so libkrun makes the socket with mode
// 0777. The folder thus has mode 0700: only the host user and root can
// use the socket.
func (h *krunHelper) prepareDirs() error {
	c := h.cfg
	guest := c.Path(vmmconf.GuestDir)
	if err := vmmconf.MakeDir(h.root, vmmconf.GuestDir, 0o700); err != nil {
		return fmt.Errorf("prepare %s: %w", guest, err)
	}
	if err := h.root.Chmod(vmmconf.GuestDir, 0o700); err != nil {
		return fmt.Errorf("prepare %s: %w", guest, err)
	}
	// An old agent socket goes: libkrun refuses a path that exists.
	if err := vmmconf.ClearDir(h.root, vmmconf.GuestDir); err != nil {
		return fmt.Errorf("clear %s: %w", guest, err)
	}
	return nil
}

// cleanup removes helper.sock and helper.pid. First it removes the PID from
// the lock: without helper.pid, the driver reads the PID from the lock, and
// this process still needs time to end.
func (h *krunHelper) cleanup() {
	h.lock.Clear()
	if h.ln != nil {
		h.ln.Close()
	}
	_ = os.Remove(h.cfg.Path(vmmconf.PIDFile))
}

// exit ends the helper process, and with it the VM.
func (h *krunHelper) exit(code int) {
	h.exitOnce.Do(func() {
		h.cleanup()
		h.log.Info("helper stopped", "exit_code", code)
		os.Exit(code)
	})
}

func (h *krunHelper) session() *helperproto.Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sess
}

func (h *krunHelper) acceptLoop() {
	for {
		conn, err := h.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			h.log.Warn("accept", "err", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		go h.serveConn(conn)
	}
}

// serveConn runs one daemon session. A new session replaces the old one.
func (h *krunHelper) serveConn(conn net.Conn) {
	sess, err := helperproto.Server(conn, helperproto.Hello{
		SandboxID: h.cfg.SandboxID,
		HelperPID: os.Getpid(),
		Backend:   vmmconf.KindLibkrun,
		Features:  []string{helperproto.FeatureVM},
	})
	if err != nil {
		conn.Close()
		return
	}
	h.mu.Lock()
	old := h.sess
	h.sess = sess
	h.mu.Unlock()
	if old != nil {
		old.Close()
	}
	for {
		hdr, st, err := sess.Accept()
		if err != nil {
			break
		}
		if hdr.Type != helperproto.TypeControl {
			st.Close()
			continue
		}
		go h.handleControl(st)
	}
	h.mu.Lock()
	if h.sess == sess {
		h.sess = nil
	}
	h.mu.Unlock()
	sess.Close()
}

func (h *krunHelper) handleControl(st net.Conn) {
	defer st.Close()
	_ = st.SetReadDeadline(time.Now().Add(controlReadTimeout))
	var req helperproto.ControlRequest
	if err := helperproto.ReadJSON(st, &req); err != nil {
		return
	}
	_ = st.SetReadDeadline(time.Time{})
	resp := h.control(req)
	_ = st.SetWriteDeadline(time.Now().Add(controlReadTimeout))
	_ = helperproto.WriteJSON(st, resp)
	if req.Op == helperproto.OpShutdown {
		st.Close()
		h.exit(0)
	}
}

func (h *krunHelper) control(req helperproto.ControlRequest) helperproto.ControlResponse {
	switch req.Op {
	case helperproto.OpStatus:
		return helperproto.ControlResponse{OK: true, State: "running", StartedAt: h.startedAt.Unix()}
	case helperproto.OpStats:
		// The frames that the datagram link drops count as other drops.
		s := h.stack.Stats()
		resp := helperproto.ControlResponse{OK: true, TCPFlows: s.TCPFlows, DNSQueries: s.DNSQueries,
			UDPDropped: s.UDPDropped, ICMPDropped: s.ICMPDropped, OtherDropped: s.OtherDropped + s.LinkDropped}
		if rss, ok := readRSS(h.status); ok {
			resp.MemoryBytes, resp.MemorySource = rss, helperproto.MemorySourceRSS
		}
		// The virtual CPUs run in threads of the helper, so the CPU
		// time of the helper is the CPU time of the sandbox.
		if n, ok := rusageNanos(); ok {
			resp.CPUNanos, resp.CPUSource = n, helperproto.CPUSourceRusage
		}
		return resp
	case helperproto.OpShutdown:
		// The daemon asks the guest agent to power off first. Then
		// libkrun ends the process, so the daemon gets no answer. When
		// the guest is still on after the timeout, the helper answers
		// and ends the process (see handleControl).
		timeout := time.Duration(req.TimeoutMS) * time.Millisecond
		if timeout <= 0 {
			timeout = defaultStopTimeout
		}
		timeout = min(timeout, maxStopTimeout)
		h.log.Info("shutdown requested", "timeout", timeout.String())
		time.Sleep(timeout)
		h.log.Warn("the guest did not power off in time; stopping the VM")
		return helperproto.ControlResponse{OK: true, State: "stopped"}
	default:
		return helperproto.ControlResponse{OK: false, Error: "unknown control operation"}
	}
}

// checkKVM checks the KVM device at path: it opens for reading and
// writing, and it has the KVM API version that libkrun needs.
func checkKVM(path string) error {
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CLOEXEC, 0)
	switch {
	case errors.Is(err, unix.ENOENT):
		return fmt.Errorf("%s does not exist, so this host cannot run microVMs. Turn on hardware virtualisation "+
			"(in a VM: nested virtualisation), and load the kvm module (kvm_intel or kvm_amd)", path)
	case errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM):
		return fmt.Errorf("cannot open %s for reading and writing: %w. Give the user of the daemon access to "+
			"the device, for example with the kvm group", path, err)
	case err != nil:
		return fmt.Errorf("cannot open %s: %w", path, err)
	}
	defer unix.Close(fd)
	v, err := unix.IoctlRetInt(fd, kvmGetAPIVersion)
	if err != nil {
		return fmt.Errorf("%s is not a KVM device: %w", path, err)
	}
	if v != kvmAPIVersion {
		return fmt.Errorf("%s has the KVM API version %d; libkrun needs version %d", path, v, kvmAPIVersion)
	}
	return nil
}

// fallbackTunnels are the interfaces that the tunnel modules of the kernel
// make in each new network namespace when net.core.fb_tunnels_only_for_init_net
// is 0, the default. Nothing can remove them. They are down, have no address
// and give no network.
var fallbackTunnels = []string{
	"tunl0", "gre0", "gretap0", "erspan0", "ip_vti0", // IPv4
	"sit0", "ip6tnl0", "ip6gre0", "ip6_vti0", // IPv6
}

// checkNetNamespace makes sure that the helper has no network: its network
// namespace has no interface but lo and unused fallback tunnels.
func checkNetNamespace() error {
	ifs, err := net.Interfaces()
	if err != nil {
		return fmt.Errorf("list the network interfaces: %w", err)
	}
	return checkInterfaces(ifs, func(i net.Interface) ([]net.Addr, error) { return i.Addrs() })
}

// checkInterfaces is checkNetNamespace for the interfaces ifs. addrs gives
// the addresses of an interface.
func checkInterfaces(ifs []net.Interface, addrs func(net.Interface) ([]net.Addr, error)) error {
	for _, i := range ifs {
		if i.Name == "lo" {
			continue
		}
		if slices.Contains(fallbackTunnels, i.Name) && i.Flags&net.FlagUp == 0 {
			a, err := addrs(i)
			if err != nil {
				return fmt.Errorf("list the addresses of the network interface %q: %w", i.Name, err)
			}
			if len(a) == 0 {
				continue
			}
		}
		return fmt.Errorf("the helper has the network interface %q; start it in a new network namespace. "+
			"If the kernel makes this interface in each new network namespace, set the sysctl net.core.fb_tunnels_only_for_init_net to 1", i.Name)
	}
	return nil
}

// netSocketPair makes the socket pair of the network card. Each datagram
// is one Ethernet frame. vmFD goes to libkrun, stackFD to the network
// stack.
func netSocketPair() (vmFD, stackFD int, err error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return -1, -1, fmt.Errorf("network socket pair: %w", err)
	}
	for _, fd := range fds {
		// The kernel limits the sizes; a smaller buffer still works.
		_ = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_SNDBUF, netSocketBuffer)
		_ = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_RCVBUF, netSocketBuffer)
	}
	return fds[0], fds[1], nil
}

// logPipe makes a pipe for guest output: the read end for the helper as a
// file, and the write end for libkrun as a descriptor.
//
// The write end blocks. The UART of libkrun writes each byte with its own
// call, and it logs an error for each byte that it cannot write, so a
// non-blocking pipe would lose output and fill the log with errors. The
// helper reads the pipe at once and does not stop (copyLines), so a write
// waits only while the helper copies.
func logPipe() (*os.File, int, error) {
	var p [2]int
	if err := unix.Pipe2(p[:], unix.O_CLOEXEC); err != nil {
		return nil, -1, err
	}
	// Only the read end is non-blocking: the two ends are two open files.
	if err := unix.SetNonblock(p[0], true); err != nil {
		unix.Close(p[0])
		unix.Close(p[1])
		return nil, -1, err
	}
	return os.NewFile(uintptr(p[0]), "guest output"), p[1], nil
}

// readRSS returns VmRSS of the status file f (/proc/self/status) in bytes.
func readRSS(f *os.File) (int64, bool) {
	if f == nil {
		return 0, false
	}
	buf := make([]byte, 8<<10)
	n, err := f.ReadAt(buf, 0)
	if n == 0 && err != nil {
		return 0, false
	}
	return parseVmRSS(buf[:n])
}

// parseVmRSS returns the VmRSS line of a /proc/PID/status text in bytes.
func parseVmRSS(status []byte) (int64, bool) {
	for line := range bytes.Lines(status) {
		rest, ok := bytes.CutPrefix(line, []byte("VmRSS:"))
		if !ok {
			continue
		}
		f := bytes.Fields(rest)
		if len(f) != 2 || string(f[1]) != "kB" {
			return 0, false
		}
		kb, err := strconv.ParseInt(string(f[0]), 10, 64)
		if err != nil || kb < 0 || kb > math.MaxInt64/1024 {
			return 0, false
		}
		return kb * 1024, true
	}
	return 0, false
}

// maxLogLine is the largest line of guest output in vmm.log, in bytes. A
// longer line is cut into more lines.
const maxLogLine = 1024

// lineLog writes the guest output of one pipe to the log. The output is
// guest data, so lineLog makes each line safe: it replaces control
// characters, bidi controls, line and paragraph separators and bad UTF-8
// with spaces. It removes the spaces at the end of a line, and it drops a
// line that is then empty. Each line gets the prefix, and it goes to out
// in one write. The capped log limits the total size.
type lineLog struct {
	out    io.Writer
	prefix string
	buf    []byte
}

// Write takes guest output. It never fails. It keeps at most maxLogLine
// bytes of a line that has no newline yet.
func (w *lineLog) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		line, rest, complete := bytes.Cut(p, []byte{'\n'})
		p = rest
		w.buf = append(w.buf, line...)
		for len(w.buf) > maxLogLine {
			k := cutAt(w.buf, maxLogLine)
			w.emit(w.buf[:k])
			w.buf = append(w.buf[:0], w.buf[k:]...)
		}
		if complete {
			w.emit(w.buf)
			w.buf = w.buf[:0]
		}
	}
	return n, nil
}

// Flush writes the last line, which has no newline.
func (w *lineLog) Flush() {
	w.emit(w.buf)
	w.buf = w.buf[:0]
}

func (w *lineLog) emit(line []byte) {
	s := cleanLine(line)
	if s == "" {
		return
	}
	_, _ = io.WriteString(w.out, w.prefix+s+"\n")
}

// cutAt returns the length of the first part of b when b is cut at about
// max bytes. The cut does not split a UTF-8 sequence. b has more than max
// bytes.
func cutAt(b []byte, max int) int {
	for k := max; k > max-utf8.UTFMax && k > 0; k-- {
		if utf8.RuneStart(b[k]) {
			return k
		}
	}
	return max
}

// cleanLine makes one line of guest output safe for the log.
func cleanLine(b []byte) string {
	var s strings.Builder
	s.Grow(len(b))
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		b = b[size:]
		if r == utf8.RuneError && size <= 1 || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' ||
			unicode.Is(unicode.Bidi_Control, r) {
			r = ' '
		}
		s.WriteRune(r)
	}
	return strings.TrimRight(s.String(), " ")
}

// logCopy is a pipe that copyLines copies to the log. done is closed at the
// end of the copy.
type logCopy struct {
	r    *os.File
	done chan struct{}
}

// copyLog starts to copy the pipe r to the log, with a prefix for each line.
func (h *krunHelper) copyLog(r *os.File, prefix string) {
	l := logCopy{r: r, done: make(chan struct{})}
	h.logs = append(h.logs, l)
	go func() {
		defer close(l.done)
		copyLines(r, &lineLog{out: h.out, prefix: prefix})
	}()
}

// flushLogs ends the copies after an error of libkrun, and writes all that
// libkrun wrote before: it tells the reason of the error there. libkrun keeps
// the write ends of the pipes open, so the copies find no end.
func (h *krunHelper) flushLogs() {
	for _, l := range h.logs {
		if l.r.SetReadDeadline(time.Now()) == nil {
			<-l.done
		}
	}
}

// copyLines copies the output in the pipe r to the log until r ends, or until
// its read deadline.
func copyLines(r *os.File, w *lineLog) {
	defer r.Close()
	defer w.Flush()
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			_, _ = w.Write(buf[:n])
		}
		if errors.Is(err, os.ErrDeadlineExceeded) {
			copyRest(r, w, buf)
			return
		}
		if err != nil {
			return
		}
	}
}

// copyRest copies the output that is in the pipe r now. It does not wait, and
// it stops after more than a full pipe, because libkrun can still write.
func copyRest(r *os.File, w *lineLog, buf []byte) {
	if r.SetReadDeadline(time.Time{}) != nil {
		return
	}
	c, err := r.SyscallConn()
	if err != nil {
		return
	}
	for range 8 {
		n := 0
		_ = c.Read(func(fd uintptr) bool {
			n, _ = unix.Read(int(fd), buf)
			return true // no wait for more output
		})
		if n <= 0 {
			return
		}
		_, _ = w.Write(buf[:n])
	}
}

// probeMAC is the guest link address of the test VM of runProbeKrun.
const probeMAC = "5a:94:ef:e4:0c:de"

// runProbeKrun is "sandpit-vmm probe --krun". The driver runs it in the
// namespaces of a libkrun helper. It checks /dev/kvm and the network
// namespace, loads the libraries, configures a small test VM with all the
// devices of a sandbox but disks, and applies the jail. It does not start
// the VM. dir is an empty folder
// for the test files; the probe empties it again before the jail. It
// prints a vmmconf.KrunProbeResult.
func runProbeKrun(dir, libPath, fwPath string) int {
	if err := checkAbs(dir); err != nil {
		return fail(err)
	}
	var r vmmconf.KrunProbeResult
	if err := krunCheckKVM(kvmDevice); err != nil {
		r.KVM = err.Error()
	}
	// The jail refuses the netlink socket of this check.
	if err := checkNetNamespace(); err != nil {
		r.Network = err.Error()
	}
	j := krunJail{runtimeDir: dir, kvm: kvmDevice, root: os.Geteuid() == 0}
	if lib, err := krun.Open(libPath, fwPath); err != nil {
		r.Libkrun = err.Error()
	} else {
		j.libs = []string{libPath, fwPath}
		if err := probeKrunConfig(lib, dir, libPath, fwPath); err != nil {
			r.Config = err.Error()
		}
	}
	_ = clearDir(dir)
	abi, err := applyKrunJail(j)
	if err != nil {
		r.Jail = err.Error()
	}
	r.LandlockABI = abi
	if err := json.NewEncoder(os.Stdout).Encode(r); err != nil {
		return fail(err)
	}
	return 0
}

// probeKrunConfig configures a test VM in dir and frees it. The init is
// this program; libkrun only maps it.
func probeKrunConfig(lib *krun.Lib, dir, libPath, fwPath string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	boot := filepath.Join(dir, "boot")
	if err := os.Mkdir(boot, 0o700); err != nil {
		return err
	}
	vmFD, stackFD, err := netSocketPair()
	if err != nil {
		return err
	}
	defer unix.Close(stackFD)
	consoleR, consoleW, err := logPipe()
	if err != nil {
		unix.Close(vmFD)
		return err
	}
	defer consoleR.Close()
	vm := &vmspec.VM{
		CPUs:      1,
		MemoryMiB: vmspec.MinMemoryMiB,
		BootDir:   boot,
		InitPath:  exe,
		Agent:     vmspec.Agent{Port: guestproto.VsockPort, Socket: filepath.Join(dir, vmmconf.AgentSocket)},
		Net:       &vmspec.Net{FD: vmFD, MAC: probeMAC},
		Console:   vmspec.Console{FD: consoleW},
		Libkrun:   libPath,
		Libkrunfw: fwPath,
	}
	// libkrun owns the descriptors of the VM, also after a free. The
	// probe ends soon, so they stay open.
	return lib.Check(vm)
}
