package vmm

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm/sandpit/internal/gateway/netstack"
	"github.com/itbm/sandpit/internal/helperproto"
	"github.com/itbm/sandpit/internal/peercred"
	"github.com/itbm/sandpit/internal/vmm/vmmconf"
)

// Timeouts of the helper.
var (
	sandboxStartTimeout = 60 * time.Second
	defaultStopTimeout  = 10 * time.Second
	maxStopTimeout      = 10 * time.Minute
	killWait            = 10 * time.Second
	controlReadTimeout  = 10 * time.Second
)

// runscEnv is the environment of runsc. The helper has no secrets, and runsc
// gets none from the daemon either.
var runscEnv = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}

type helper struct {
	cfg *vmmconf.Config
	log *slog.Logger
	out *cappedLog

	startedAt time.Time

	// root is the runtime folder. The helper can write to it, so the
	// helper works in it only through root, which never follows a link
	// out of it (see vmmconf.MakeDir).
	root *os.Root

	runsc     *exec.Cmd
	runscDone chan struct{}
	runscErr  error

	// The pidfds of runsc and of the sandbox and gofer processes of runsc,
	// or -1. After the jail, the helper can signal only through them.
	runscFD   int
	sandboxFD int
	goferFD   int
	guestPID  atomic.Int64

	stack *netstack.Stack

	mu   sync.Mutex
	sess *helperproto.Session

	stopOnce sync.Once
}

func runGVisor(args []string) int {
	fs := flag.NewFlagSet("gvisor", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "the vmm.json file")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *cfgPath == "" || fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: sandpit-vmm gvisor --config <vmm.json>")
		return 2
	}
	if err := enterNamespace(); err != nil {
		return fail(err)
	}
	out := newCappedLog(os.Stderr, maxLogBytes)
	log := slog.New(slog.NewTextHandler(out, nil))
	cfg, err := vmmconf.Load(*cfgPath)
	if err != nil {
		log.Error("cannot read the configuration", "err", err)
		return 1
	}
	log = log.With("sandbox", cfg.SandboxID)
	h := &helper{cfg: cfg, log: log, out: out, runscDone: make(chan struct{}), runscFD: -1, sandboxFD: -1, goferFD: -1}
	if err := h.run(); err != nil {
		log.Error("helper stopped with an error", "err", err)
		return 1
	}
	log.Info("helper stopped")
	return 0
}

func (h *helper) run() error {
	c := h.cfg
	h.startedAt = time.Now()
	h.log.Info("helper starting", "pid", os.Getpid(), "rootless", c.Plan.Rootless)
	if err := vmmconf.WriteFileAtomic(c.Path(vmmconf.PIDFile), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		return fmt.Errorf("write helper.pid: %w", err)
	}
	defer func() {
		for _, f := range []string{vmmconf.PIDFile, vmmconf.GuestPIDs, vmmconf.SocketFile} {
			_ = os.Remove(c.Path(f))
		}
	}()

	if err := makeMountsPrivate(); err != nil {
		return err
	}
	root, err := os.OpenRoot(c.RuntimeDir)
	if err != nil {
		return err
	}
	defer root.Close()
	h.root = root
	if err := h.prepareDirs(); err != nil {
		return err
	}
	tapFD, err := setupNetwork(c.MTU)
	if err != nil {
		return fmt.Errorf("network set-up: %w", err)
	}
	defer unix.Close(tapFD)
	if err := h.mountRootfs(); err != nil {
		return err
	}
	spec := buildSpec(c, "/proc/"+strconv.Itoa(os.Getpid())+"/ns/net")
	data, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return err
	}
	if err := vmmconf.WriteFileAtomic(c.Path(vmmconf.BundleDir+"/config.json"), data, 0o600); err != nil {
		return fmt.Errorf("write the OCI spec: %w", err)
	}

	ln, err := h.listen()
	if err != nil {
		return err
	}
	defer ln.Close()
	stack, err := netstack.New(netstack.Options{TapFD: tapFD, MTU: c.MTU, Session: h.session, Logger: h.log})
	if err != nil {
		return err
	}
	h.stack = stack

	if err := h.startRunsc(); err != nil {
		return err
	}
	// From here on, the guest runs. Every error path must stop it.
	if err := h.waitSandbox(); err != nil {
		h.kill()
		h.waitRunsc(killWait)
		return err
	}
	// A helper of a root daemon has root on the host, so it needs Landlock.
	abi, err := applyJail([]string{c.RuntimeDir}, !c.Plan.Rootless)
	if err != nil {
		h.kill()
		h.waitRunsc(killWait)
		return fmt.Errorf("jail: %w", err)
	}
	if abi < 1 {
		h.log.Warn("the kernel has no Landlock: only seccomp restricts the helper, and it has the file access of the host user")
	}
	h.log.Info("guest started", "guest_pid", h.guestPID.Load(), "landlock_abi", abi)

	ctx, cancel := context.WithCancel(context.Background())
	stackDone := make(chan struct{})
	go func() {
		defer close(stackDone)
		if err := stack.Run(ctx); err != nil {
			h.log.Error("network stack stopped", "err", err)
			h.stop(defaultStopTimeout)
		}
	}()
	go h.acceptLoop(ln)

	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		for s := range sigs {
			h.log.Info("signal received; stopping the guest", "signal", s.String())
			go h.stop(defaultStopTimeout)
		}
	}()

	<-h.runscDone
	signal.Stop(sigs)
	h.log.Info("guest stopped", "runsc", exitText(h.runscErr))
	cancel()
	ln.Close()
	h.mu.Lock()
	if h.sess != nil {
		h.sess.Close()
		h.sess = nil
	}
	h.mu.Unlock()
	select {
	case <-stackDone:
	case <-time.After(15 * time.Second):
		h.log.Warn("network stack did not stop in time")
	}
	if err := vmmconf.ClearDir(h.root, vmmconf.RunscDir); err != nil {
		h.log.Warn("cannot remove the runsc state", "err", err)
	}
	return nil
}

func exitText(err error) string {
	if err == nil {
		return "exit status 0"
	}
	return err.Error()
}

// prepareDirs makes the runtime folders and removes old runsc state. An
// earlier helper could write to the runtime folder, so an entry that is
// not a real folder is removed, not followed.
func (h *helper) prepareDirs() error {
	c := h.cfg
	for _, d := range []string{vmmconf.RunscDir, vmmconf.BundleDir, vmmconf.RootfsDir, vmmconf.GuestDir} {
		if err := vmmconf.MakeDir(h.root, d, 0o700); err != nil {
			return fmt.Errorf("prepare %s: %w", c.Path(d), err)
		}
	}
	// A helper that was killed leaves its state; runsc refuses to run a
	// container ID that it already knows.
	if err := vmmconf.ClearDir(h.root, vmmconf.RunscDir); err != nil {
		return fmt.Errorf("remove old runsc state: %w", err)
	}
	// The guest folder is /run/sandpit in the guest. The guest files of an
	// earlier run go, and the folder belongs to guest root, so that only
	// guest root can use it. The host user is the agent user in the guest
	// (keep-id), so a folder of the host user would be open to the agent.
	guest := c.Path(vmmconf.GuestDir)
	if err := vmmconf.ClearDir(h.root, vmmconf.GuestDir); err != nil {
		return fmt.Errorf("clear %s: %w", guest, err)
	}
	uid, gid, ok := c.Plan.GuestToHost(0, 0)
	if !ok {
		return errors.New("guest root cannot be mapped")
	}
	return ensureOwnedDir(guest, uid, gid, 0o700)
}

// mountRootfs prepares the sandbox disk and mounts the overlay root file
// system of the guest.
func (h *helper) mountRootfs() error {
	c := h.cfg
	p := c.Plan
	upper, work := c.DataPath(vmmconf.UpperDir), c.DataPath(vmmconf.WorkDir)
	var st unix.Stat_t
	if err := unix.Stat(c.LowerDir, &st); err != nil {
		return fmt.Errorf("template root file system %s: %w", c.LowerDir, err)
	}
	// The upper folder is the root folder of the guest. On a new disk, it
	// gets the owner and mode of the template root.
	if err := ensureOwnedDir(upper, int(st.Uid), int(st.Gid), os.FileMode(st.Mode&0o7777)); err != nil {
		return fmt.Errorf("prepare %s: %w", upper, err)
	}
	if err := os.MkdirAll(work, 0o700); err != nil {
		return err
	}
	rootUID, rootGID, ok := p.GuestToHost(0, 0)
	if !ok {
		return errors.New("guest root cannot be mapped")
	}
	if c.Docker {
		if err := ensureOwnedDir(c.DataPath(vmmconf.DockerDir), rootUID, rootGID, 0o710); err != nil {
			return fmt.Errorf("prepare the Docker folder: %w", err)
		}
	}
	if len(c.Shadows) > 0 {
		agentUID, agentGID, ok := p.GuestToHost(c.AgentUID, c.AgentGID)
		if !ok {
			return fmt.Errorf("agent IDs %d:%d cannot be mapped", c.AgentUID, c.AgentGID)
		}
		if err := os.MkdirAll(c.DataPath(vmmconf.ShadowDir), 0o700); err != nil {
			return err
		}
		for _, s := range c.Shadows {
			if err := ensureOwnedDir(s.HostDir, agentUID, agentGID, 0o755); err != nil {
				return fmt.Errorf("prepare the shadow folder %s: %w", s.HostDir, err)
			}
		}
	}
	return mountOverlay(c.LowerDir, upper, work, c.Path(vmmconf.RootfsDir), p.Rootless)
}

// listen makes helper.sock. Only the host user (UID 0 in the user
// namespace) and root can connect.
func (h *helper) listen() (net.Listener, error) {
	path := h.cfg.Path(vmmconf.SocketFile)
	_ = os.Remove(path)
	old := unix.Umask(0o077)
	ln, err := net.Listen("unix", path)
	unix.Umask(old)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", path, err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(true)
	return &peercred.Listener{Listener: ln, OnReject: func(err error) {
		h.log.Warn("connection refused", "err", err)
	}}, nil
}

func (h *helper) startRunsc() error {
	c := h.cfg
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	cmd := exec.Command(c.Runsc.Path, runscArgs(c)...)
	cmd.Env = runscEnv
	cmd.Dir = c.Path(vmmconf.BundleDir)
	cmd.Stdout = w
	cmd.Stderr = w
	// The guest stops when the helper dies: the guest has no network then.
	// The pidfd of runsc lets the jailed helper kill it.
	pidfd := -1
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL, PidFD: &pidfd}
	h.log.Info("starting runsc", "args", cmd.Args)
	if err := cmd.Start(); err != nil {
		r.Close()
		w.Close()
		return fmt.Errorf("start runsc: %w", err)
	}
	w.Close()
	h.runsc = cmd
	h.runscFD = pidfd
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		buf := make([]byte, 32<<10)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				_, _ = h.out.Write(buf[:n])
			}
			if err != nil {
				r.Close()
				return
			}
		}
	}()
	go func() {
		h.runscErr = cmd.Wait()
		// The guest output can come after the exit of runsc; wait a moment.
		select {
		case <-copied:
		case <-time.After(2 * time.Second):
		}
		close(h.runscDone)
	}()
	return nil
}

func (h *helper) waitRunsc(d time.Duration) {
	select {
	case <-h.runscDone:
	case <-time.After(d):
	}
}

// waitSandbox waits until runsc has made the sandbox process, and keeps
// pidfds of the sandbox and gofer processes for signals.
func (h *helper) waitSandbox() error {
	c := h.cfg
	deadline := time.Now().Add(sandboxStartTimeout)
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		pids, err := readRunscState(c.Path(vmmconf.RunscDir), c.SandboxID)
		if err == nil && pids.Sandbox > 0 {
			h.sandboxFD = h.childPidfd(pids.Sandbox)
			if pids.Gofer > 0 {
				h.goferFD = h.childPidfd(pids.Gofer)
			}
			if h.sandboxFD < 0 {
				return fmt.Errorf("the sandbox process %d is not a child of runsc", pids.Sandbox)
			}
			h.guestPID.Store(int64(pids.Sandbox))
			if err := vmmconf.WriteFileAtomic(c.Path(vmmconf.GuestPIDs), []byte(strconv.Itoa(pids.Sandbox)+"\n"), 0o600); err != nil {
				h.log.Warn("cannot write guest.pid", "err", err)
			}
			return nil
		}
		select {
		case <-h.runscDone:
			return fmt.Errorf("runsc stopped before the guest started: %s", exitText(h.runscErr))
		case <-tick.C:
		}
		if time.Now().After(deadline) {
			return errors.New("runsc did not make the sandbox in time")
		}
	}
}

// childPidfd returns a pidfd for pid when it is a child of runsc, else -1.
func (h *helper) childPidfd(pid int) int {
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return -1
	}
	// Check the parent after the open: the pidfd then refers to the
	// process that was checked, even if the PID is used again later.
	if ppid, err := parentPID(pid); err != nil || ppid != h.runsc.Process.Pid {
		unix.Close(fd)
		return -1
	}
	return fd
}

func (h *helper) signalGuest(sig unix.Signal) bool {
	if h.sandboxFD < 0 {
		return false
	}
	return unix.PidfdSendSignal(h.sandboxFD, sig, nil, 0) == nil
}

// kill stops runsc and its processes at once.
func (h *helper) kill() {
	for _, fd := range []int{h.sandboxFD, h.goferFD, h.runscFD} {
		if fd >= 0 {
			_ = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
		}
	}
	if h.runsc != nil && h.runsc.Process != nil {
		_ = h.runsc.Process.Kill()
	}
}

// stop asks the guest init to stop (SIGTERM to the sandbox process, which
// runsc gives to the init of the guest), waits up to timeout, then kills
// runsc. It returns when runsc has stopped, or after a time limit.
func (h *helper) stop(timeout time.Duration) {
	h.stopOnce.Do(func() {
		go func() {
			if !h.signalGuest(unix.SIGTERM) {
				h.kill()
				return
			}
			select {
			case <-h.runscDone:
				return
			case <-time.After(timeout):
			}
			h.log.Warn("the guest did not stop in time; killing it", "timeout", timeout.String())
			h.kill()
		}()
	})
	h.waitRunsc(timeout + killWait)
}

// session returns the current daemon session.
func (h *helper) session() *helperproto.Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sess
}

func (h *helper) acceptLoop(ln net.Listener) {
	for {
		conn, err := ln.Accept()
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
		GuestPID:  int(h.guestPID.Load()),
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
	_ = st.SetReadDeadline(time.Now().Add(controlReadTimeout))
	var req helperproto.ControlRequest
	if err := helperproto.ReadJSON(st, &req); err != nil {
		return
	}
	_ = st.SetReadDeadline(time.Time{})
	resp := h.control(req)
	_ = st.SetWriteDeadline(time.Now().Add(controlReadTimeout))
	_ = helperproto.WriteJSON(st, resp)
}

func (h *helper) control(req helperproto.ControlRequest) helperproto.ControlResponse {
	switch req.Op {
	case helperproto.OpStatus:
		state := "running"
		select {
		case <-h.runscDone:
			state = "stopped"
		default:
		}
		return helperproto.ControlResponse{OK: true, State: state, GuestPID: int(h.guestPID.Load()), StartedAt: h.startedAt.Unix()}
	case helperproto.OpStats:
		s := h.stack.Stats()
		return helperproto.ControlResponse{OK: true, TCPFlows: s.TCPFlows, DNSQueries: s.DNSQueries,
			UDPDropped: s.UDPDropped, ICMPDropped: s.ICMPDropped, OtherDropped: s.OtherDropped}
	case helperproto.OpShutdown:
		timeout := time.Duration(req.TimeoutMS) * time.Millisecond
		if timeout <= 0 {
			timeout = defaultStopTimeout
		}
		timeout = min(timeout, maxStopTimeout)
		h.log.Info("shutdown requested", "timeout", timeout.String())
		h.stop(timeout)
		select {
		case <-h.runscDone:
			return helperproto.ControlResponse{OK: true, State: "stopped"}
		default:
			return helperproto.ControlResponse{OK: false, Error: "the guest did not stop"}
		}
	default:
		return helperproto.ControlResponse{OK: false, Error: "unknown control operation"}
	}
}
