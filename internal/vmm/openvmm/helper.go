package openvmm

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
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/itbm-labs/sandpit/internal/gateway/netstack"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/peercred"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// Timeouts and pauses of the helper. Variables, so that tests can change
// them.
var (
	// defaultStopTimeout and maxStopTimeout limit the wait of OpShutdown
	// for the guest to power off.
	defaultStopTimeout = 10 * time.Second
	maxStopTimeout     = 10 * time.Minute
	// controlTimeout limits the read of a control request and the write
	// of its answer.
	controlTimeout = 10 * time.Second
	// stopWait is how long the helper waits for openvmm.exe to end after
	// it closed the standard input, and again after it ended the process.
	stopWait = 10 * time.Second
	// consoleRetryMin and consoleRetryMax are the limits of the pause
	// between two connects to the console socket. OpenVMM drops the
	// console output while no client is connected to the socket, so the
	// pause stays short.
	consoleRetryMin = 10 * time.Millisecond
	consoleRetryMax = 100 * time.Millisecond
	// drainWait limits the wait for the last output of openvmm.exe and of
	// the guest console after openvmm.exe ended, so that the log gets the
	// last lines, for example the error of a failed start.
	drainWait = 2 * time.Second
	// netRetryMin and netRetryMax are the limits of the pause between two
	// connects of the network link. The pause doubles after each failed
	// connect and after each connection that ends in less than
	// netStable.
	netRetryMin = 100 * time.Millisecond
	netRetryMax = 5 * time.Second
	netStable   = 10 * time.Second
)

// Limits of the helper.
const (
	// maxAgentConns limits the open connections of the agent socket. Each
	// connection holds a connection to the hybrid vsock socket, and
	// DialHybrid has a timeout, so this also limits the connects that
	// wait for OpenVMM.
	maxAgentConns = 64
	// maxInitBytes limits the sandpit-init binary that the helper copies
	// into the boot share.
	maxInitBytes = 256 << 20
)

type helper struct {
	cfg     *vmmconf.Config
	log     *slog.Logger
	out     io.Writer
	starter starter
	rt      Runtime
	getenv  func(string) string

	startedAt time.Time
	// root is the runtime folder. The helper works in it only through
	// root, which never follows a link out of it (see vmmconf.MakeDir).
	root    *os.Root
	ln      net.Listener
	agentLn net.Listener
	stack   *netstack.Stack
	port    uint32

	// proc is openvmm.exe, and stdin is the write end of its standard
	// input. vmDone is closed when proc has ended; vmCode and vmErr are
	// its result.
	proc     process
	stdin    *os.File
	vmDone   chan struct{}
	vmCode   int
	vmErr    error
	stopOnce sync.Once
	// outDone is closed when the log has all output of openvmm.exe, and
	// consoleDone when consoleLoop has ended. Both are nil until their
	// goroutines start.
	outDone     chan struct{}
	consoleDone chan struct{}

	// ctx ends when the helper stops. It stops the network stack, the
	// connects of DialHybrid and the loops.
	ctx    context.Context
	cancel context.CancelFunc

	// conns limits the open agent connections.
	conns chan struct{}
	// agentUp is closed when the guest agent takes its first connection.
	agentUp   chan struct{}
	agentOnce sync.Once

	mu      sync.Mutex
	sess    *helperproto.Session
	console net.Conn

	quitOnce sync.Once
	quit     chan struct{}
	quitCode atomic.Int32
}

func newHelper(cfg *vmmconf.Config, log *slog.Logger, out io.Writer, st starter) *helper {
	ctx, cancel := context.WithCancel(context.Background())
	return &helper{
		cfg:     cfg,
		log:     log,
		out:     out,
		starter: st,
		rt:      newRuntime(cfg),
		getenv:  os.Getenv,
		vmDone:  make(chan struct{}),
		ctx:     ctx,
		cancel:  cancel,
		conns:   make(chan struct{}, maxAgentConns),
		agentUp: make(chan struct{}),
		quit:    make(chan struct{}),
	}
}

// run starts the VM and serves it until it stops. It returns the exit
// code of the helper: 0 when the guest powered off or the daemon stopped
// the VM, 1 on an error.
func (h *helper) run() int {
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

// start sets up the helper and starts openvmm.exe. Then it starts to
// serve the daemon, the agent socket, the console and the network stack.
func (h *helper) start() error {
	c := h.cfg
	h.startedAt = time.Now()
	h.log.Info("helper starting", "pid", os.Getpid())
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
	args, err := Args(c, h.rt)
	if err != nil {
		return err
	}
	vm, err := c.VMSpec(0, 0)
	if err != nil {
		return err
	}
	h.port = vm.Agent.Port
	if h.ln, err = h.listen(c.Path(vmmconf.SocketFile)); err != nil {
		return err
	}
	if h.agentLn, err = h.listen(c.AgentSocketPath()); err != nil {
		return err
	}
	if vm.Net != nil {
		h.stack, err = netstack.New(netstack.Options{Link: netstack.LinkStream, MTU: c.MTU, Session: h.session, Logger: h.log})
		if err != nil {
			return err
		}
	}
	if err := h.startVMM(args); err != nil {
		return err
	}

	// The signal set-up comes before the accept loop, so that it is in
	// place when the daemon gets the hello.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, os.Interrupt)
	go func() {
		defer signal.Stop(sigs)
		select {
		case s := <-sigs:
			h.log.Info("signal received; stopping the VM", "signal", s.String())
			h.requestQuit(0)
		case <-h.ctx.Done():
		}
	}()
	// A write to a pipe or socket with no reader must fail with EPIPE and
	// not end the helper.
	signal.Ignore(syscall.SIGPIPE)
	h.consoleDone = make(chan struct{})
	go func() {
		defer close(h.consoleDone)
		h.consoleLoop()
	}()
	if h.stack != nil {
		go func() {
			if err := h.stack.Run(h.ctx); err != nil && h.ctx.Err() == nil {
				h.log.Error("network stack stopped", "err", err)
				h.requestQuit(1)
			}
		}()
		go h.netLoop()
	}
	go h.acceptLoop()
	go h.agentLoop()
	h.log.Info("the VM runs", "cpus", vm.CPUs, "memory_mib", vm.MemoryMiB)
	return nil
}

// startVMM starts openvmm.exe with the arguments args. Its standard input
// is a pipe that stays open, and its standard output and standard error
// go through a pipe to the log.
func (h *helper) startVMM(args []string) error {
	inR, inW, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("make the input pipe of openvmm.exe: %w", err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		return fmt.Errorf("make the output pipe of openvmm.exe: %w", err)
	}
	h.log.Info("starting openvmm.exe", "path", h.cfg.VM.OpenVMM)
	p, err := h.starter.Start(&command{
		Path:   h.cfg.VM.OpenVMM,
		Args:   args,
		Env:    childEnv(h.getenv),
		Dir:    h.cfg.RuntimeDir,
		Stdin:  inR,
		Stdout: outW,
		Stderr: outW,
	})
	// The child has its own copies of these ends.
	inR.Close()
	outW.Close()
	if err != nil {
		inW.Close()
		outR.Close()
		return fmt.Errorf("start openvmm.exe: %w", err)
	}
	h.proc, h.stdin = p, inW
	h.log.Info("openvmm.exe started", "pid", p.Pid())
	h.outDone = make(chan struct{})
	go func() {
		defer close(h.outDone)
		copyLines(outR, &lineLog{out: h.out, prefix: "openvmm: "})
	}()
	go func() {
		h.vmCode, h.vmErr = p.Wait()
		close(h.vmDone)
	}()
	return nil
}

// wait waits until the VM stops or the helper must stop, and returns the
// exit code.
func (h *helper) wait() int {
	select {
	case <-h.vmDone:
		return h.vmExit()
	case <-h.quit:
	}
	h.log.Info("stopping the VM")
	h.stopVMM()
	return int(h.quitCode.Load())
}

// vmExit logs why openvmm.exe ended, and returns the exit code of the
// helper. Call it only after vmDone.
func (h *helper) vmExit() int {
	switch {
	case h.vmErr != nil:
		h.log.Error("openvmm.exe ended with an error", "err", h.vmErr)
		return 1
	case h.vmCode == exitPowerOff:
		h.log.Info("the guest powered off")
		return 0
	case h.vmCode == exitReset:
		h.log.Error("the guest restarted, or its kernel stopped with an error; the VM stopped", "exit_code", h.vmCode)
	case h.vmCode == exitCrash:
		h.log.Error("the guest crashed; the VM stopped", "exit_code", h.vmCode)
	default:
		h.log.Error("openvmm.exe ended with an error", "exit_code", h.vmCode)
	}
	return 1
}

// stopVMM stops openvmm.exe: it closes the standard input, so that
// OpenVMM stops the VM and ends. When the process does not end in time,
// stopVMM ends it. Only the first call does these steps.
func (h *helper) stopVMM() {
	if h.proc == nil {
		return
	}
	h.stopOnce.Do(h.stopProc)
}

func (h *helper) stopProc() {
	h.stdin.Close()
	select {
	case <-h.vmDone:
		return
	case <-time.After(stopWait):
	}
	h.log.Warn("openvmm.exe did not end in time after its input closed; ending it")
	if err := h.proc.Kill(); err != nil {
		h.log.Warn("end openvmm.exe", "err", err)
	}
	select {
	case <-h.vmDone:
	case <-time.After(stopWait):
		h.log.Warn("openvmm.exe did not end in time; the helper ends, and the job ends the process")
	}
}

// requestQuit makes wait stop the VM. The first code wins.
func (h *helper) requestQuit(code int) {
	h.quitOnce.Do(func() {
		h.quitCode.Store(int32(code))
		close(h.quit)
	})
}

// prepareDirs makes the guest folder for the sockets with mode 0700: only
// the host user and root can use the sockets. It removes all old entries
// of the folder, so that no old socket of a guest vsock port
// (vsock.sock_<port>) stays.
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

// cleanup stops openvmm.exe if it still runs, waits for its last output,
// closes the listeners, which removes helper.sock and the agent socket,
// and removes helper.pid.
func (h *helper) cleanup() {
	h.stopVMM()
	h.drain()
	h.cancel()
	for _, ln := range []net.Listener{h.ln, h.agentLn} {
		if ln != nil {
			ln.Close()
		}
	}
	h.mu.Lock()
	if h.console != nil {
		h.console.Close()
	}
	h.mu.Unlock()
	if h.root != nil {
		_ = h.root.Remove(vmmconf.PIDFile)
		h.root.Close()
	} else {
		_ = os.Remove(h.cfg.Path(vmmconf.PIDFile))
	}
}

// drain waits until the log has the last output of openvmm.exe and of the
// guest console. Both streams end when openvmm.exe ends. A process that
// does not end keeps them open, so the wait has the limit drainWait.
func (h *helper) drain() {
	timeout := time.After(drainWait)
	for _, ch := range []chan struct{}{h.outDone, h.consoleDone} {
		if ch == nil {
			continue
		}
		select {
		case <-ch:
		case <-timeout:
			return
		}
	}
}

// listen listens on the Unix socket p, and accepts only connections of
// the same user.
func (h *helper) listen(p string) (net.Listener, error) {
	_ = os.Remove(p)
	ln, err := listenUnix(p)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", p, err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(true)
	return &peercred.Listener{Listener: ln, OnReject: func(err error) {
		h.log.Warn("connection refused", "err", err)
	}}, nil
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
		Backend:   vmmconf.KindOpenVMM,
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
		// The memory of the guest is in openvmm.exe, so the helper
		// reports no memory and no CPU time.
		resp := helperproto.ControlResponse{OK: true}
		if h.stack != nil {
			s := h.stack.Stats()
			resp.TCPFlows, resp.DNSQueries = s.TCPFlows, s.DNSQueries
			resp.UDPDropped, resp.ICMPDropped, resp.OtherDropped = s.UDPDropped, s.ICMPDropped, s.OtherDropped+s.LinkDropped
		}
		return resp
	case helperproto.OpShutdown:
		// The daemon asks the guest agent to power off first. OpenVMM has
		// no power button on its command line, so the helper only waits.
		// When the guest is still on after the timeout, wait stops the VM.
		timeout := time.Duration(req.TimeoutMS) * time.Millisecond
		if timeout <= 0 {
			timeout = defaultStopTimeout
		}
		timeout = min(timeout, maxStopTimeout)
		h.log.Info("shutdown requested", "timeout", timeout.String())
		select {
		case <-h.vmDone:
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
	g, err := DialHybrid(h.ctx, h.rt.VsockSocket, h.port)
	if err != nil {
		// The daemon connects while the guest starts, so this is normal
		// for some time.
		h.log.Debug("connect to the guest agent", "err", err)
		return
	}
	defer g.Close()
	h.agentOnce.Do(func() { close(h.agentUp) })
	done := make(chan struct{}, 2)
	cp := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		done <- struct{}{}
	}
	go cp(g, conn)
	go cp(conn, g)
	select {
	case <-done:
	case <-h.vmDone:
	case <-h.ctx.Done():
	}
}

// watchedConn is a network link connection that tells when the network
// stack closes it.
type watchedConn struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
}

func (c *watchedConn) Close() error {
	err := net.ErrClosed
	c.once.Do(func() {
		err = c.Conn.Close()
		close(c.closed)
	})
	return err
}

// netLoop connects the network link: after the guest agent takes its
// first connection, it connects to guestproto.NetVsockPort and gives the
// connection to the network stack. sandpit-init listens on that port
// before the guest agent listens. When the network stack closes the
// connection, for example because the guest closed it, netLoop connects
// again.
func (h *helper) netLoop() {
	select {
	case <-h.agentUp:
	case <-h.vmDone:
		return
	case <-h.ctx.Done():
		return
	}
	pause := netRetryMin
	for {
		conn, err := DialHybrid(h.ctx, h.rt.VsockSocket, guestproto.NetVsockPort)
		if err == nil {
			w := &watchedConn{Conn: conn, closed: make(chan struct{})}
			if err := h.stack.AttachConn(w); err != nil {
				if h.ctx.Err() == nil {
					h.log.Warn("cannot attach the network link", "err", err)
				}
				return
			}
			h.log.Info("the network link to the guest is up")
			since := time.Now()
			select {
			case <-w.closed:
			case <-h.vmDone:
				return
			case <-h.ctx.Done():
				return
			}
			if time.Since(since) >= netStable {
				pause = netRetryMin
			}
			h.log.Info("the network link to the guest closed; connecting again", "pause", pause.String())
		} else {
			h.log.Debug("connect the network link", "err", err)
		}
		select {
		case <-time.After(pause):
		case <-h.vmDone:
			return
		case <-h.ctx.Done():
			return
		}
		pause = min(pause*2, netRetryMax)
	}
}

// consoleLoop copies the guest console into the log. openvmm.exe listens
// on the console socket, so the helper connects to it, again after a
// pause when the socket is not there yet or when the connection ends,
// until openvmm.exe ends. The pause doubles after each failed connect and
// after each connection that ends in less than netStable.
func (h *helper) consoleLoop() {
	pause := consoleRetryMin
	for {
		conn, err := net.DialTimeout("unix", h.rt.ConsoleSocket, time.Second)
		if err == nil {
			h.mu.Lock()
			stopped := h.ctx.Err() != nil
			if !stopped {
				h.console = conn
			}
			h.mu.Unlock()
			if stopped {
				conn.Close()
				return
			}
			since := time.Now()
			copyLines(conn, &lineLog{out: h.out, prefix: "console: "})
			h.mu.Lock()
			if h.console == conn {
				h.console = nil
			}
			h.mu.Unlock()
			conn.Close()
			if time.Since(since) >= netStable {
				pause = consoleRetryMin
			}
		}
		select {
		case <-time.After(pause):
		case <-h.vmDone:
			return
		case <-h.ctx.Done():
			return
		}
		pause = min(pause*2, consoleRetryMax)
	}
}

// installInit copies sandpit-init (src) into the boot share bootDir as
// vmmconf.InitMountPoint. The kernel starts it as PID 1 (see commandLine).
// The copy replaces the old file in one step, and it never follows a link
// in the boot share.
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
