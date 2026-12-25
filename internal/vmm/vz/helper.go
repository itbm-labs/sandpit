//go:build unix

package vz

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/gateway/netstack"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/peercred"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
	"github.com/itbm-labs/sandpit/internal/vmm/vmspec"
)

// Timeouts of the helper. Variables, so that tests can change them.
var (
	// defaultStopTimeout and maxStopTimeout limit the wait of OpShutdown
	// for the guest to power off.
	defaultStopTimeout = 10 * time.Second
	maxStopTimeout     = 10 * time.Minute
	// controlTimeout limits the read of a control request and the write
	// of its answer.
	controlTimeout = 10 * time.Second
	// connectTimeout limits a vsock connection to the guest agent.
	connectTimeout = 10 * time.Second
	// stopWait is how long the helper waits for the VM to stop after
	// Stop.
	stopWait = 10 * time.Second
	// parentPoll is the interval of the check of the parent process (see
	// runOptions.exitWithParent).
	parentPoll = time.Second
)

// Limits and settings of the helper.
const (
	// maxAgentConns limits the open connections of the agent socket.
	maxAgentConns = 64
	// maxPendingConnects limits the vsock connections that wait for the
	// VMM. A connection waits in the VMM until the guest takes it or
	// refuses it, so a guest that does neither could otherwise keep many
	// goroutines.
	maxPendingConnects = 64
	// maxInitBytes limits the sandpit-init binary that the helper copies
	// into the boot share.
	maxInitBytes = 256 << 20
	// netSendBuffer and netRecvBuffer are the buffers of each end of the
	// network socket pair. Virtualization.framework needs a receive
	// buffer of at least two times the send buffer, and it works best
	// with four times.
	netSendBuffer = 1 << 20
	netRecvBuffer = 4 << 20
	// bootTag is the virtio-fs tag of the boot share. The guest kernel
	// mounts it as the root file system (see commandLine).
	bootTag = "sandpit-boot"
	// probeMemoryMiB is the memory of the test VM of the probe.
	probeMemoryMiB = 256
	// probeMAC is the guest link address of the test VM of the probe.
	probeMAC = "5a:94:ef:e4:0c:de"
)

// vmConfig is the VM that the helper gives to the VMM binding. The binding
// takes copies of the files, so the helper closes them after Validate or
// Start.
type vmConfig struct {
	// VM is the VM description. VM.Net.FD and VM.Console.FD are the
	// descriptors of Net and ConsoleOut.
	VM *vmspec.VM
	// CommandLine is the kernel command line.
	CommandLine string
	// MTU is the MTU of the network card, or 0 for 1500.
	MTU int
	// Net is the VMM end of the SOCK_DGRAM socket pair, or nil when the
	// VM has no network card.
	Net *os.File
	// ConsoleIn is the input of the guest console (/dev/null), and
	// ConsoleOut gets the output of the guest console.
	ConsoleIn, ConsoleOut *os.File
}

// hypervisor configures and starts VMs. The darwin binding uses
// Virtualization.framework. Tests use a fake.
type hypervisor interface {
	// Validate configures the VM of c and validates the configuration. It
	// does not start the VM.
	Validate(c *vmConfig) error
	// Start configures the VM of c, validates the configuration and starts
	// the VM. It returns when the VM runs.
	Start(c *vmConfig) (machine, error)
}

// machine is a VM that runs.
type machine interface {
	// Connect connects to the vsock port of the guest. It can block until
	// the guest takes or refuses the connection.
	Connect(port uint32) (net.Conn, error)
	// RequestStop asks the guest to power off.
	RequestStop() error
	// Stop stops the VM at once.
	Stop() error
	// Done is closed when the VM has stopped.
	Done() <-chan struct{}
	// Err tells why the VM stopped, after Done: nil when the guest powered
	// off.
	Err() error
}

type helper struct {
	cfg  *vmmconf.Config
	log  *slog.Logger
	out  io.Writer
	hv   hypervisor
	jail func(profile string) error
	opts runOptions
	// lock is the lock of the data folder.
	lock *vmmconf.DataLock

	startedAt time.Time
	// root is the runtime folder. The helper works in it only through
	// root, which never follows a link out of it (see vmmconf.MakeDir).
	root    *os.Root
	ln      net.Listener
	agentLn net.Listener
	stack   *netstack.Stack
	// stackFD is the network stack end of the socket pair, or -1.
	stackFD int
	vm      machine
	port    uint32

	// conns limits the open agent connections, and pending counts the
	// vsock connections that wait for the VMM.
	conns   chan struct{}
	pending atomic.Int32

	mu   sync.Mutex
	sess *helperproto.Session

	quitOnce sync.Once
	quit     chan struct{}
	quitCode atomic.Int32
}

func newHelper(cfg *vmmconf.Config, log *slog.Logger, out io.Writer, hv hypervisor, jail func(string) error, opts runOptions) *helper {
	return &helper{
		cfg:     cfg,
		log:     log,
		out:     out,
		hv:      hv,
		jail:    jail,
		opts:    opts,
		stackFD: -1,
		conns:   make(chan struct{}, maxAgentConns),
		quit:    make(chan struct{}),
	}
}

// run starts the VM and serves it until it stops. It returns the exit
// code of the helper: 0 when the guest powered off or the daemon stopped
// the VM, 1 on an error.
func (h *helper) run() int {
	// The lock stays until the process ends. With no lock, there is no
	// cleanup: the files in the runtime folder are of the other helper.
	lock, err := vmmconf.LockData(h.cfg.DataDir)
	if err != nil {
		h.log.Error("cannot start the helper", "err", err)
		return 1
	}
	defer lock.Close()
	h.lock = lock
	if lock.Unsupported != nil {
		h.log.Warn("the file system of the data folder has no file locks; nothing keeps a second helper from the disk of this sandbox", "err", lock.Unsupported)
	}
	if err := h.start(); err != nil {
		h.log.Error("helper stopped with an error", "err", err)
		h.cleanup()
		return 1
	}
	code := h.wait()
	h.cleanup()
	h.log.Info("helper stopped", "exit_code", code)
	return code
}

// start sets up the VM, starts it and applies the Seatbelt profile. Then
// it starts to serve the daemon, the agent socket and the network stack.
func (h *helper) start() error {
	c := h.cfg
	h.startedAt = time.Now()
	h.log.Info("helper starting", "pid", os.Getpid())
	ppid := os.Getppid()
	if h.opts.exitWithParent && ppid == 1 {
		return errors.New("the daemon that started the helper has stopped")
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
	if err := installInit(c.InitPath, c.VM.BootDir); err != nil {
		return fmt.Errorf("copy sandpit-init into the boot share: %w", err)
	}

	vc := &vmConfig{CommandLine: commandLine(), MTU: c.MTU}
	// The VMM takes copies of these files, so they go at the end of start
	// in all cases.
	defer vc.close()
	netFD := 0
	if c.VM.MAC != "" {
		vmFD, stackFD, err := netSocketPair()
		if err != nil {
			return err
		}
		vc.Net = os.NewFile(uintptr(vmFD), "vm network")
		h.stackFD = stackFD
		netFD = vmFD
	}
	consoleR, consoleW, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("console pipe: %w", err)
	}
	vc.ConsoleOut = consoleW
	// Fd makes the write end blocking. The read end is another open file
	// and stays non-blocking.
	consoleFD := int(consoleW.Fd())
	if vc.ConsoleIn, err = os.Open(os.DevNull); err != nil {
		consoleR.Close()
		return err
	}

	if h.ln, err = h.listen(c.Path(vmmconf.SocketFile)); err != nil {
		consoleR.Close()
		return err
	}
	if h.agentLn, err = h.listen(c.AgentSocketPath()); err != nil {
		consoleR.Close()
		return err
	}
	if h.stackFD >= 0 {
		h.stack, err = netstack.New(netstack.Options{TapFD: h.stackFD, Link: netstack.LinkDgram, MTU: c.MTU, Session: h.session, Logger: h.log})
		if err != nil {
			consoleR.Close()
			return err
		}
	}
	if vc.VM, err = c.VMSpec(netFD, consoleFD); err != nil {
		consoleR.Close()
		return err
	}
	h.port = vc.VM.Agent.Port
	profile, err := h.profile()
	if err != nil {
		consoleR.Close()
		return err
	}

	v := c.VM
	h.log.Info("starting the VM", "cpus", v.CPUs, "memory_mib", v.MemoryMiB)
	vm, err := h.hv.Start(vc)
	if err != nil {
		consoleR.Close()
		return fmt.Errorf("start the VM: %w", err)
	}
	h.vm = vm
	if err := h.jail(profile); err != nil {
		consoleR.Close()
		_ = vm.Stop()
		return fmt.Errorf("apply the Seatbelt profile: %w", err)
	}

	// The signal set-up comes before the accept loop, so that it is in
	// place when the daemon gets the hello.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		s := <-sigs
		h.log.Info("signal received; stopping the VM", "signal", s.String())
		h.requestQuit(0)
	}()
	// A write to a pipe with no reader must fail with EPIPE and not end
	// the helper.
	signal.Ignore(syscall.SIGPIPE)
	go copyLines(consoleR, &lineLog{out: h.out, prefix: "console: "})
	if h.stack != nil {
		go func() {
			if err := h.stack.Run(context.Background()); err != nil {
				h.log.Error("network stack stopped", "err", err)
				h.requestQuit(1)
			}
		}()
	}
	go h.acceptLoop()
	go h.agentLoop()
	if h.opts.exitWithParent {
		go h.watchParent(ppid)
	}
	h.log.Info("the VM runs")
	return nil
}

// close closes the files of c.
func (c *vmConfig) close() {
	for _, f := range []*os.File{c.Net, c.ConsoleIn, c.ConsoleOut} {
		if f != nil {
			f.Close()
		}
	}
}

// wait waits until the VM stops or the helper must stop, and returns the
// exit code.
func (h *helper) wait() int {
	select {
	case <-h.vm.Done():
		if err := h.vm.Err(); err != nil {
			h.log.Error("the VM stopped with an error", "err", err)
			return 1
		}
		h.log.Info("the guest powered off")
		return 0
	case <-h.quit:
	}
	h.log.Info("stopping the VM")
	if err := h.vm.Stop(); err != nil {
		h.log.Warn("stop the VM", "err", err)
	}
	select {
	case <-h.vm.Done():
	case <-time.After(stopWait):
		h.log.Warn("the VM did not stop in time; the helper ends, and macOS stops the VM with it")
	}
	return int(h.quitCode.Load())
}

// requestQuit makes wait stop the VM. The first code wins.
func (h *helper) requestQuit(code int) {
	h.quitOnce.Do(func() {
		h.quitCode.Store(int32(code))
		close(h.quit)
	})
}

// watchParent ends the helper when its parent process ppid ends. The
// parent process ID then changes, for example to 1 (launchd).
func (h *helper) watchParent(ppid int) {
	for {
		if p := os.Getppid(); p != ppid || p == 1 {
			h.log.Warn("the daemon that started the helper has stopped; stopping the VM")
			h.requestQuit(1)
			return
		}
		select {
		case <-h.quit:
			return
		case <-time.After(parentPoll):
		}
	}
}

// prepareDirs makes the guest folder for the agent socket with mode 0700:
// only the host user and root can use the socket.
func (h *helper) prepareDirs() error {
	guest := h.cfg.Path(vmmconf.GuestDir)
	if err := vmmconf.MakeDir(h.root, vmmconf.GuestDir, 0o700); err != nil {
		return fmt.Errorf("prepare %s: %w", guest, err)
	}
	if err := h.root.Chmod(vmmconf.GuestDir, 0o700); err != nil {
		return fmt.Errorf("prepare %s: %w", guest, err)
	}
	if err := vmmconf.ClearDir(h.root, vmmconf.GuestDir); err != nil {
		return fmt.Errorf("clear %s: %w", guest, err)
	}
	return nil
}

// cleanup closes the listeners, which removes helper.sock and the agent
// socket, and removes helper.pid. First it removes the PID from the lock:
// without helper.pid, the driver reads the PID from the lock, and this
// process still needs time to end.
func (h *helper) cleanup() {
	h.lock.Clear()
	for _, ln := range []net.Listener{h.ln, h.agentLn} {
		if ln != nil {
			ln.Close()
		}
	}
	if h.root != nil {
		_ = h.root.Remove(vmmconf.PIDFile)
		h.root.Close()
	} else {
		_ = os.Remove(h.cfg.Path(vmmconf.PIDFile))
	}
}

// listen listens on the Unix socket p with mode 0600, and accepts only
// connections of the same user.
func (h *helper) listen(p string) (net.Listener, error) {
	_ = os.Remove(p)
	old := syscall.Umask(0o077)
	ln, err := net.Listen("unix", p)
	syscall.Umask(old)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", p, err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(true)
	return &peercred.Listener{Listener: ln, OnReject: func(err error) {
		h.log.Warn("connection refused", "err", err)
	}}, nil
}

// profile returns the Seatbelt profile of the helper (see profileSpec).
func (h *helper) profile() (string, error) {
	c := h.cfg
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	write, err := realPaths(c.RuntimeDir)
	if err != nil {
		return "", err
	}
	dirs, err := realPaths(c.RuntimeDir, c.DataDir, c.VM.BootDir)
	if err != nil {
		return "", err
	}
	files, err := realPaths(exe, c.InitPath, c.VM.Kernel)
	if err != nil {
		return "", err
	}
	deny, err := realPaths(denyReadDirs...)
	if err != nil {
		return "", err
	}
	return seatbeltProfile(profileSpec{WriteDirs: write, DenyReadDirs: deny, ReadDirs: dirs, ReadFiles: files})
}

func (h *helper) session() *helperproto.Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sess
}

func (h *helper) acceptLoop() {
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
func (h *helper) serveConn(conn net.Conn) {
	sess, err := helperproto.Server(conn, helperproto.Hello{
		SandboxID: h.cfg.SandboxID,
		HelperPID: os.Getpid(),
		Backend:   vmmconf.KindVZ,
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

func (h *helper) handleControl(st net.Conn) {
	defer st.Close()
	_ = st.SetReadDeadline(time.Now().Add(controlTimeout))
	var req helperproto.ControlRequest
	if err := helperproto.ReadJSON(st, &req); err != nil {
		return
	}
	_ = st.SetReadDeadline(time.Time{})
	resp := h.control(req)
	_ = st.SetWriteDeadline(time.Now().Add(controlTimeout))
	_ = helperproto.WriteJSON(st, resp)
	if req.Op == helperproto.OpShutdown {
		st.Close()
		h.requestQuit(0)
	}
}

func (h *helper) control(req helperproto.ControlRequest) helperproto.ControlResponse {
	switch req.Op {
	case helperproto.OpStatus:
		return helperproto.ControlResponse{OK: true, State: "running", StartedAt: h.startedAt.Unix()}
	case helperproto.OpStats:
		// The memory of the guest is in the VMM process of
		// Virtualization.framework, so the helper reports no memory.
		resp := helperproto.ControlResponse{OK: true}
		if h.stack != nil {
			s := h.stack.Stats()
			resp.TCPFlows, resp.DNSQueries = s.TCPFlows, s.DNSQueries
			resp.UDPDropped, resp.ICMPDropped, resp.OtherDropped = s.UDPDropped, s.ICMPDropped, s.OtherDropped+s.LinkDropped
		}
		return resp
	case helperproto.OpShutdown:
		// The daemon asks the guest agent to power off first. The helper
		// also asks the guest through the VMM, and waits. When the guest
		// is still on after the timeout, wait stops the VM.
		timeout := time.Duration(req.TimeoutMS) * time.Millisecond
		if timeout <= 0 {
			timeout = defaultStopTimeout
		}
		timeout = min(timeout, maxStopTimeout)
		h.log.Info("shutdown requested", "timeout", timeout.String())
		if err := h.vm.RequestStop(); err != nil {
			h.log.Info("the VMM cannot ask the guest to power off", "err", err)
		}
		select {
		case <-h.vm.Done():
		case <-time.After(timeout):
			h.log.Warn("the guest did not power off in time; stopping the VM")
		}
		return helperproto.ControlResponse{OK: true, State: "stopped"}
	default:
		return helperproto.ControlResponse{OK: false, Error: "unknown control operation"}
	}
}

// agentLoop serves the agent socket: it connects each connection to the
// vsock port of the guest agent.
func (h *helper) agentLoop() {
	for {
		conn, err := h.agentLn.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			h.log.Warn("accept on the agent socket", "err", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		select {
		case h.conns <- struct{}{}:
		default:
			h.log.Warn("too many connections to the guest agent; refused one", "limit", maxAgentConns)
			conn.Close()
			continue
		}
		go func() {
			defer func() { <-h.conns }()
			h.proxyAgent(conn)
		}()
	}
}

// proxyAgent copies the bytes between conn and a new vsock connection to
// the guest agent, until one side ends.
func (h *helper) proxyAgent(conn net.Conn) {
	defer conn.Close()
	g, err := h.connectGuest()
	if err != nil {
		// The daemon connects while the guest starts, so this is normal
		// for some time.
		h.log.Debug("connect to the guest agent", "err", err)
		return
	}
	defer g.Close()
	done := make(chan struct{}, 2)
	cp := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		done <- struct{}{}
	}
	go cp(g, conn)
	go cp(conn, g)
	select {
	case <-done:
	case <-h.vm.Done():
	}
}

// errConnectTimeout tells that the VMM did not finish a vsock connection
// in time.
var errConnectTimeout = errors.New("the guest agent did not take the connection in time")

// connectGuest connects to the vsock port of the guest agent, with a
// timeout.
func (h *helper) connectGuest() (net.Conn, error) {
	if h.pending.Add(1) > maxPendingConnects {
		h.pending.Add(-1)
		return nil, errors.New("too many connections to the guest agent wait for the VMM")
	}
	type result struct {
		conn net.Conn
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		defer h.pending.Add(-1)
		c, err := h.vm.Connect(h.port)
		ch <- result{c, err}
	}()
	t := time.NewTimer(connectTimeout)
	defer t.Stop()
	select {
	case r := <-ch:
		return r.conn, r.err
	case <-t.C:
	case <-h.vm.Done():
	}
	// A late connection goes.
	go func() {
		if r := <-ch; r.conn != nil {
			r.conn.Close()
		}
	}()
	return nil, errConnectTimeout
}

// installInit copies sandpit-init (src) into the boot share bootDir as
// vmmconf.InitMountPoint. The kernel starts it as PID 1 (see commandLine).
// The copy replaces the old file in one step.
func installInit(src, bootDir string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", src)
	}
	if fi.Size() > maxInitBytes {
		return fmt.Errorf("%s has more than %d bytes", src, maxInitBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxInitBytes+1))
	if err != nil {
		return err
	}
	if len(data) > maxInitBytes {
		return fmt.Errorf("%s has more than %d bytes", src, maxInitBytes)
	}
	root, err := os.OpenRoot(bootDir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := vmmconf.MakeDir(root, path.Dir(vmmconf.InitMountPoint), 0o755); err != nil {
		return err
	}
	return vmmconf.WriteFileAtomic(filepath.Join(bootDir, filepath.FromSlash(vmmconf.InitMountPoint)), data, 0o755)
}

// commandLine returns the kernel command line of a VM. The root file
// system is the read-only boot share, and the init is sandpit-init in it,
// so stage 0 of sandpit-init is the same as with libkrun. The console is
// the virtio console (hvc0). After a panic, the kernel restarts at once,
// which stops the VM. The command line has no secrets.
func commandLine() string {
	return strings.Join([]string{
		"console=hvc0",
		"root=" + bootTag,
		"rootfstype=virtiofs",
		"ro",
		"init=/" + vmmconf.InitMountPoint,
		"panic=-1",
		"panic_print=0",
		"nomodule",
		"quiet",
	}, " ")
}

// netSocketPair makes the socket pair of the network card. Each datagram
// is one Ethernet frame. vmFD goes to the VMM, stackFD to the network
// stack.
func netSocketPair() (vmFD, stackFD int, err error) {
	// macOS has no SOCK_CLOEXEC, so the fork lock keeps the descriptors
	// out of a new process until they are close-on-exec.
	syscall.ForkLock.RLock()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err == nil {
		unix.CloseOnExec(fds[0])
		unix.CloseOnExec(fds[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return -1, -1, fmt.Errorf("network socket pair: %w", err)
	}
	for _, fd := range fds {
		// The kernel limits the sizes; a smaller buffer still works.
		_ = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_SNDBUF, netSendBuffer)
		_ = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_RCVBUF, netRecvBuffer)
	}
	return fds[0], fds[1], nil
}

// prober runs the checks of "sandpit-vmm vz --probe".
type prober struct {
	hv   hypervisor
	jail func(profile string) error
	// version returns the version of macOS.
	version func() (string, error)
	// host checks the host: the version of macOS, the CPU and the
	// entitlement of the program.
	host func() error
}

// run checks the host, validates a test VM with the kernel, and applies
// the Seatbelt profile of a helper with the runtime folder dir to the
// probe itself, as the last step. dir is an empty folder for the test
// files. run does not start the VM.
func (p prober) run(dir, kernel string) vmmconf.VZProbeResult {
	var r vmmconf.VZProbeResult
	if v, err := p.version(); err == nil {
		r.MacOS = v
	}
	if err := p.host(); err != nil {
		r.VZ = err.Error()
	}
	if err := probeConfig(p.hv, dir, kernel); err != nil {
		r.Config = err.Error()
	}
	if err := p.applyProfile(dir, kernel); err != nil {
		r.Seatbelt = err.Error()
	}
	return r
}

// applyProfile applies the Seatbelt profile of a helper with the runtime
// and data folder dir.
func (p prober) applyProfile(dir, kernel string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dirs, err := realPaths(dir)
	if err != nil {
		return err
	}
	files, err := realPaths(exe, kernel)
	if err != nil {
		return err
	}
	deny, err := realPaths(denyReadDirs...)
	if err != nil {
		return err
	}
	profile, err := seatbeltProfile(profileSpec{WriteDirs: dirs, DenyReadDirs: deny, ReadDirs: dirs, ReadFiles: files})
	if err != nil {
		return err
	}
	return p.jail(profile)
}

// probeConfig validates a small test VM with all the devices of a sandbox
// but disks. The boot share is a new folder in dir.
func probeConfig(hv hypervisor, dir, kernel string) error {
	if !filepath.IsAbs(dir) || !filepath.IsAbs(kernel) {
		return errors.New("the probe needs absolute paths")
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
	vc := &vmConfig{CommandLine: commandLine(), Net: os.NewFile(uintptr(vmFD), "vm network")}
	defer vc.close()
	consoleR, consoleW, err := os.Pipe()
	if err != nil {
		return err
	}
	defer consoleR.Close()
	vc.ConsoleOut = consoleW
	if vc.ConsoleIn, err = os.Open(os.DevNull); err != nil {
		return err
	}
	vm := &vmspec.VM{
		CPUs:      1,
		MemoryMiB: probeMemoryMiB,
		BootDir:   boot,
		Kernel:    filepath.Clean(kernel),
		Agent:     vmspec.Agent{Port: guestproto.VsockPort, Socket: filepath.Join(dir, vmmconf.AgentSocket)},
		Net:       &vmspec.Net{FD: vmFD, MAC: probeMAC},
		Console:   vmspec.Console{FD: int(consoleW.Fd())},
	}
	if err := vm.Validate(); err != nil {
		return err
	}
	vc.VM = vm
	return hv.Validate(vc)
}
