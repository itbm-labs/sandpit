package vmm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"slices"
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
	"github.com/itbm-labs/sandpit/internal/overlay"
	"github.com/itbm-labs/sandpit/internal/peercred"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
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
	// lock is the lock of the data folder.
	lock *vmmconf.DataLock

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
	// goferPID is the PID of the gofer process of runsc, or 0. It is set
	// only when goferFD refers to it.
	goferPID int

	// mem measures the memory of the sandbox for OpStats. The helper opens
	// its files before the jail (see openMemStat).
	mem *memStat
	// cpu measures the CPU time of the sandbox for OpStats. The helper
	// opens its files before the jail (see openCPUStat).
	cpu *cpuStat
	// oom counts the processes of the sandbox that the kernel killed because
	// of the memory. It is nil when the helper cannot tell.
	oom *oomStat
	// oomDone gives the reason when the kernel killed the sandbox because
	// of the memory, else "" (see watchOOM). It is nil when the helper
	// cannot tell.
	oomDone chan string
	// killed is true after the helper killed the sandbox itself.
	killed atomic.Bool

	stack *netstack.Stack

	// agent gives the connections of the daemon to the guest agent.
	agent *agentConns

	// refresher refreshes the review overlay (see refresh_linux.go). It is
	// nil with no review overlay, and when it did not start.
	refresher *reviewRefresher
	// keeper keeps the shadows over their paths (see shadow_linux.go). It
	// is nil when no shadow is in a mount of the host.
	keeper *shadowKeeper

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
	// The lock stays until the process ends. With no lock, there is no
	// cleanup: the files in the runtime folder are of the other helper.
	lock, err := vmmconf.LockData(cfg.DataDir)
	if err != nil {
		log.Error("cannot start the helper", "err", err)
		return 1
	}
	defer lock.Close()
	warnNoLock(log, lock)
	h := &helper{cfg: cfg, log: log, out: out, lock: lock, runscDone: make(chan struct{}), runscFD: -1, sandboxFD: -1, goferFD: -1}
	if err := h.run(); err != nil {
		log.Error("helper stopped with an error", "err", err)
		return 1
	}
	log.Info("helper stopped")
	return 0
}

// warnNoLock logs that the file system of the data folder has no locks.
func warnNoLock(log *slog.Logger, lock *vmmconf.DataLock) {
	if lock.Unsupported != nil {
		log.Warn("the file system of the data folder has no file locks; nothing keeps a second helper from the disk of this sandbox", "err", lock.Unsupported)
	}
}

func (h *helper) run() error {
	c := h.cfg
	h.startedAt = time.Now()
	h.log.Info("helper starting", "pid", os.Getpid(), "rootless", c.Plan.Rootless)
	if err := vmmconf.WriteFileAtomic(c.Path(vmmconf.PIDFile), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		return fmt.Errorf("write helper.pid: %w", err)
	}
	defer func() {
		// First the lock: without helper.pid, the driver reads the PID
		// from it, and this process still needs time to end.
		h.lock.Clear()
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
	if err := h.mountReview(); err != nil {
		return err
	}
	h.startRefresher()
	if h.refresher != nil {
		defer h.refresher.close()
	}
	if err := h.startShadowKeeper(); err != nil {
		return err
	}
	if h.keeper != nil {
		defer h.keeper.close()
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
	if h.agent, err = listenAgent(c.AgentSocketPath(), h.log); err != nil {
		return err
	}
	defer h.agent.close()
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
	// After the jail, Landlock refuses to open the files of the memory
	// and CPU measurements, so the helper opens them now.
	h.mem = openMemStat(hostMemPaths, c.SandboxID, int(h.guestPID.Load()), h.goferPID)
	defer h.mem.close()
	if h.mem.source == "" {
		h.log.Warn("the helper cannot measure the memory of the sandbox")
	} else {
		h.log.Info("memory measurement", "source", h.mem.source, "of", h.mem.where)
	}
	h.cpu = openCPUStat(hostMemPaths, c.SandboxID, int(h.guestPID.Load()), h.goferPID)
	defer h.cpu.close()
	if h.cpu.source == "" {
		h.log.Warn("the helper cannot measure the CPU time of the sandbox")
	} else {
		h.log.Info("CPU measurement", "source", h.cpu.source, "of", h.cpu.where)
	}
	h.startOOMWatch()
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
	go h.agent.serve()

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
	h.writeStopInfo()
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
	dirs := []string{vmmconf.RunscDir, vmmconf.BundleDir, vmmconf.RootfsDir, vmmconf.GuestDir}
	if c.Review != nil {
		dirs = append(dirs, vmmconf.ReviewDir)
	}
	for _, d := range dirs {
		if err := vmmconf.MakeDir(h.root, d, 0o700); err != nil {
			return fmt.Errorf("prepare %s: %w", c.Path(d), err)
		}
	}
	// A helper that was killed leaves its state; runsc refuses to run a
	// container ID that it already knows.
	if err := vmmconf.ClearDir(h.root, vmmconf.RunscDir); err != nil {
		return fmt.Errorf("remove old runsc state: %w", err)
	}
	// The guest folder has the socket of the guest agent (see
	// agentconns_linux.go). The guest does not see the folder. An older
	// helper gave the folder to guest root, so it gets the owner of the
	// helper again: the host user, or root.
	guest := c.Path(vmmconf.GuestDir)
	if err := vmmconf.ClearDir(h.root, vmmconf.GuestDir); err != nil {
		return fmt.Errorf("clear %s: %w", guest, err)
	}
	return ensureOwnedDir(guest, os.Geteuid(), os.Getegid(), 0o700)
}

// mountRootfs prepares the sandbox disk and mounts the overlay root file
// system of the guest.
func (h *helper) mountRootfs() error {
	c := h.cfg
	p := c.Plan
	upper, work := c.DataPath(vmmconf.UpperDir), c.DataPath(vmmconf.WorkDir)
	// The topmost folder of the template gives the root folder.
	top := c.LowerDirs[len(c.LowerDirs)-1]
	var st unix.Stat_t
	if err := unix.Stat(top, &st); err != nil {
		return fmt.Errorf("template root file system %s: %w", top, err)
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
			if s.File {
				if err := ensureOwnedFile(s.HostDir, agentUID, agentGID, 0o644); err != nil {
					return fmt.Errorf("prepare the shadow file %s: %w", s.HostDir, err)
				}
				continue
			}
			if err := ensureOwnedDir(s.HostDir, agentUID, agentGID, 0o755); err != nil {
				return fmt.Errorf("prepare the shadow folder %s: %w", s.HostDir, err)
			}
		}
	}
	return mountOverlay(c.LowerDirs, upper, work, c.Path(vmmconf.RootfsDir), p.Rootless, 0, "")
}

// mountReview mounts the review overlay of the workspace, when the sandbox
// is in review mode (Config.Review). The host workspace is the lower layer,
// and <data>/review/upper is the upper layer. The merged view goes to
// <runtime>/review, and buildMounts binds it at the workspace path of the
// guest. The helper does this before the jail, as for the root file system.
//
// The steps:
//
//  1. Open the workspace with O_PATH, O_DIRECTORY and O_NOFOLLOW. The
//     mount uses this file descriptor, so the workspace path can have any
//     character.
//  2. Make the upper and the work folder. A new upper folder gets the owner
//     and the mode of the workspace folder, because the root folder of the
//     overlay shows them.
//  3. Prune the upper layer with the prune list of the daemon
//     (guest-files/review-prune.json). A bad list or a failed prune does
//     not stop the start: the helper logs it, and the guest then sees the
//     old entries.
//  4. Write the list of the entries that the upper layer has now
//     (guestproto.ReviewBootName in the review folder). The daemon reads it
//     after the start (backend.LiveReviewReader).
//  5. Mount the overlay with overlay.MountOptions and nodev and nosuid.
//
// The overlay always keeps its attributes in the "user.overlay." namespace
// (userxattr), also with root: gVisor shows these attributes to the guest
// agent, but not the "trusted.overlay." attributes.
func (h *helper) mountReview() error {
	c := h.cfg
	r := c.Review
	if r == nil {
		return nil
	}
	lower, err := unix.Open(r.Lower, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open the workspace %s for the review overlay: %w", r.Lower, err)
	}
	defer unix.Close(lower)
	var st unix.Stat_t
	if err := unix.Fstat(lower, &st); err != nil {
		return fmt.Errorf("stat the workspace %s: %w", r.Lower, err)
	}
	dir := c.DataPath(vmmconf.ReviewDir)
	upper, work := filepath.Join(dir, vmmconf.UpperDir), filepath.Join(dir, vmmconf.WorkDir)
	if err := ensureDir(dir, 0o700); err != nil {
		return fmt.Errorf("prepare %s: %w", dir, err)
	}
	if err := ensureOwnedDir(upper, int(st.Uid), int(st.Gid), os.FileMode(st.Mode&0o7777)); err != nil {
		return fmt.Errorf("prepare the upper layer of the review overlay %s: %w", upper, err)
	}
	if err := ensureDir(work, 0o700); err != nil {
		return fmt.Errorf("prepare %s: %w", work, err)
	}
	if err := overlay.RemoveBootList(dir, guestproto.ReviewBootName); err != nil {
		return fmt.Errorf("remove the old list of the review overlay: %w", err)
	}
	h.pruneReview(upper, lower)
	if err := overlay.WriteBootList(context.Background(), upper, dir, guestproto.ReviewBootName, true); err != nil {
		// Without the list, the daemon keeps the records of the entries
		// that the prune removed. This can only give a conflict too many.
		h.log.Warn("cannot write the list of the review overlay", "err", err)
	}
	opts := overlay.MountOptions(lower, upper, work, true)
	target := c.Path(vmmconf.ReviewDir)
	if err := unix.Mount("overlay", target, "overlay", unix.MS_NODEV|unix.MS_NOSUID, opts); err != nil {
		return fmt.Errorf("mount the review overlay at %s: %w", target, err)
	}
	h.log.Info("review overlay mounted", "workspace", r.Lower, "guest_path", r.Target)
	return nil
}

// startRefresher starts the refresher of the review overlay. Without it, the
// sandbox still works, but it can see old host files until its next start.
// So an error goes to the log only.
func (h *helper) startRefresher() {
	if h.cfg.Review == nil {
		return
	}
	r, err := startReviewRefresher(h.cfg.Path(vmmconf.ReviewDir))
	if err != nil {
		h.log.Warn("cannot refresh the review overlay; the sandbox can see old host files until its next start", "err", err)
		return
	}
	h.refresher = r
}

// pruneReview removes the entries of the prune list from the upper layer
// of the review overlay. lower is an open file descriptor of the
// workspace. Errors go to the log only.
func (h *helper) pruneReview(upper string, lower int) {
	list, err := guestproto.ReadReviewPrune(h.cfg.DataPath(filepath.Join(vmmconf.GuestFilesDir, guestproto.ReviewPruneName)))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return
	case err != nil:
		h.log.Warn("cannot read the prune list of the review overlay; no entries are pruned", "err", err)
		return
	case len(list) == 0:
		return
	}
	n, err := overlay.Prune(upper, lower, list, true)
	if err != nil {
		h.log.Warn("the prune of the review overlay stopped", "err", err, "removed", n, "items", len(list))
		return
	}
	h.log.Info("review overlay pruned", "removed", n, "items", len(list))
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
	// The first extra file is the file descriptor 3 (agentConnsFD).
	cmd.ExtraFiles = []*os.File{h.agent.guest}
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
	h.agent.guest.Close()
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
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		pids, err := readRunscState(c.Path(vmmconf.RunscDir), c.SandboxID)
		if err == nil && pids.Sandbox > 0 {
			h.sandboxFD = h.childPidfd(pids.Sandbox)
			if pids.Gofer > 0 {
				h.goferFD = h.childPidfd(pids.Gofer)
				if h.goferFD >= 0 {
					h.goferPID = pids.Gofer
				}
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
	h.killed.Store(true)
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
		Backend:   h.cfg.Backend,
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
		resp := helperproto.ControlResponse{OK: true, TCPFlows: s.TCPFlows, DNSQueries: s.DNSQueries,
			UDPDropped: s.UDPDropped, ICMPDropped: s.ICMPDropped, OtherDropped: s.OtherDropped}
		if n, ok := h.mem.read(); ok {
			resp.MemoryBytes, resp.MemorySource = n, h.mem.source
			resp.MemoryWorkingSet = h.mem.workingSet(n)
		}
		if n, ok := h.cpu.read(); ok {
			resp.CPUNanos, resp.CPUSource = n, h.cpu.source
		}
		if n, reason, at := h.oom.kills(); n > 0 {
			resp.MemoryKills, resp.MemoryKillReason, resp.MemoryKilledAt = n, reason, at.UnixMilli()
		}
		return resp
	case helperproto.OpReviewRefresh:
		if h.refresher == nil {
			return helperproto.ControlResponse{OK: false, Error: "the helper cannot refresh a review overlay"}
		}
		if err := h.refresher.refresh(); err != nil {
			h.log.Warn("the refresh of the review overlay failed", "err", err)
			return helperproto.ControlResponse{OK: false, Error: err.Error()}
		}
		return helperproto.ControlResponse{OK: true}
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

// The memory measurement of the gVisor helper, for OpStats.
//
// The best measurement is the memory counter of the cgroup of the sandbox:
// memory.current on cgroup v2, memory.usage_in_bytes on cgroup v1. The
// kernel charges to this cgroup all the memory of the processes in it: the
// guest memory file of the gVisor Sentry (also the parts that only the stub
// processes of the guest map), the page cache that they use, and the memory
// of the kernel for them. The helper uses the counter only of a cgroup that
// belongs to this sandbox alone:
//
//   - With root, runsc puts the sandbox and gofer processes in the cgroup
//     /sandpit/<sandbox ID> (see buildSpec).
//   - Without root, the daemon can put the helper, and so runsc and the
//     guest, in the systemd scope sandpit-<sandbox ID>-<PID>.scope.
//
// With no such cgroup, the helper adds the proportional set sizes (PSS) of
// the sandbox and gofer processes of runsc, from smaps_rollup. This is
// less: it does not count guest memory that only a stub process of the
// guest maps, or the memory of runsc and of the helper.
//
// Landlock refuses to open new files outside the runtime folder after the
// jail, so the helper opens the files before the jail and keeps them open.
// A read at offset 0 of such a kernel file gives the current value.

// maxMemFile is the largest kernel file that the memory measurement reads.
// A file that fills the buffer counts as bad.
const maxMemFile = 16 << 10

// maxCgroupPath is the longest cgroup path that the helper accepts.
const maxCgroupPath = 4096

// memPaths are the kernel folders of the memory and CPU measurements.
// Tests use other folders.
type memPaths struct {
	// proc is the proc file system, usually /proc.
	proc string
	// cgroup is the cgroup file system, usually /sys/fs/cgroup. On cgroup
	// v1, each controller is in its own folder, for example memory and
	// cpuacct.
	cgroup string
	// fsType returns "v2" for a folder on a cgroup v2 file system, "v1"
	// for a folder on a cgroup v1 file system, and "" for other folders.
	fsType func(dir string) string
}

// hostMemPaths are the folders of the host.
var hostMemPaths = memPaths{proc: "/proc", cgroup: "/sys/fs/cgroup", fsType: cgroupFSType}

// cgroupFSType returns the cgroup version of the file system of dir, or ""
// when dir is not on a cgroup file system.
func cgroupFSType(dir string) string {
	var st unix.Statfs_t
	if unix.Statfs(dir, &st) != nil {
		return ""
	}
	switch st.Type {
	case unix.CGROUP2_SUPER_MAGIC:
		return "v2"
	case unix.CGROUP_SUPER_MAGIC:
		return "v1"
	}
	return ""
}

// memStat reads the memory that the sandbox uses on the host. A nil memStat
// and a memStat with no source measure nothing.
type memStat struct {
	// source is helperproto.MemorySourceCgroup or MemorySourcePSS, or ""
	// when the helper cannot measure the memory.
	source string
	// where tells what the helper measures, for the log: the cgroup path,
	// or the PIDs of the processes.
	where string

	mu    sync.Mutex
	files []*os.File
	buf   []byte
	// stat is memory.stat of the cgroup, or nil. It has the value cacheKey:
	// the file cache that the kernel can free at once.
	stat     *os.File
	cacheKey string
}

// openMemStat opens the files of the memory measurement of the sandbox id:
// the memory counter of its own cgroup, else the smaps_rollup files of the
// sandbox and gofer processes. A PID of 0 or less is not used. It returns a
// memStat with no source when it cannot measure.
func openMemStat(p memPaths, id string, sandboxPID, goferPID int) *memStat {
	if sandboxPID <= 0 {
		return &memStat{}
	}
	if m := openCgroupMem(p, id, sandboxPID); m != nil {
		return m
	}
	if m := openPSSMem(p, sandboxPID, goferPID); m != nil {
		return m
	}
	return &memStat{}
}

// openCgroupMem opens the memory counter of the cgroup of pid, when that
// cgroup belongs to the sandbox id (ownCgroup). It returns nil when it
// cannot.
func openCgroupMem(p memPaths, id string, pid int) *memStat {
	f, cg, v2 := openOwnCgroupFile(p, id, pid, "memory", "memory.current", "memory.usage_in_bytes")
	if f == nil {
		return nil
	}
	m := &memStat{source: helperproto.MemorySourceCgroup, where: cg, files: []*os.File{f}, buf: make([]byte, maxMemFile)}
	if _, ok := m.read(); !ok {
		m.close()
		return nil
	}
	// On cgroup v1, usage_in_bytes counts the cgroups below too, as the
	// total_ values of memory.stat do. Without the file, the helper only
	// does not know the working set.
	m.cacheKey = "inactive_file"
	if !v2 {
		m.cacheKey = "total_inactive_file"
	}
	m.stat, _, _ = openOwnCgroupFile(p, id, pid, "memory", "memory.stat", "memory.stat")
	return m
}

// openOwnCgroupFile opens a file of the cgroup of pid, when that cgroup
// belongs to the sandbox id (ownCgroup). On cgroup v2, the file is v2File
// in the cgroup. On cgroup v1, it is v1File in the cgroup of the hierarchy
// that has the controller, below the folder of that controller. It
// returns the file, the cgroup path and true for cgroup v2. The file is
// nil when it cannot open it.
func openOwnCgroupFile(p memPaths, id string, pid int, controller, v2File, v1File string) (*os.File, string, bool) {
	data, err := readKernelFile(filepath.Join(p.proc, strconv.Itoa(pid), "cgroup"))
	if err != nil {
		return nil, "", false
	}
	// On cgroup v1, the cgroup folder is usually a tmpfs with a folder
	// for each hierarchy.
	var root, file, cg string
	var ok, v2 bool
	if v1 := filepath.Join(p.cgroup, controller); p.fsType(p.cgroup) == "v2" {
		root, file, v2 = p.cgroup, v2File, true
		cg, ok = parseProcCgroup(data, "")
	} else if p.fsType(v1) == "v1" {
		root, file = v1, v1File
		cg, ok = parseProcCgroup(data, controller)
	} else {
		return nil, "", false
	}
	if !ok || !ownCgroup(cg, id) {
		return nil, "", false
	}
	// The cgroup path comes from the kernel. The root still keeps the
	// open in the cgroup file system.
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, "", false
	}
	defer r.Close()
	f, err := r.Open(strings.TrimPrefix(cg, "/") + "/" + file)
	if err != nil {
		return nil, "", false
	}
	return f, cg, v2
}

// openPSSMem opens the smaps_rollup files of the processes. It returns nil
// when it cannot open the file of the first PID.
func openPSSMem(p memPaths, pids ...int) *memStat {
	m := &memStat{source: helperproto.MemorySourcePSS, buf: make([]byte, maxMemFile)}
	var used []string
	for i, pid := range pids {
		if pid <= 0 {
			continue
		}
		f, err := os.Open(filepath.Join(p.proc, strconv.Itoa(pid), "smaps_rollup"))
		if err != nil {
			if i == 0 {
				return nil
			}
			continue
		}
		m.files = append(m.files, f)
		used = append(used, strconv.Itoa(pid))
	}
	m.where = "processes " + strings.Join(used, " ")
	if _, ok := m.read(); !ok {
		m.close()
		return nil
	}
	return m
}

// read returns the memory in bytes, and false when it cannot measure it.
// It is safe for concurrent use.
func (m *memStat) read() (int64, bool) {
	if m == nil || m.source == "" {
		return 0, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var total int64
	for _, f := range m.files {
		n, err := f.ReadAt(m.buf, 0)
		if n == len(m.buf) || n == 0 && err != nil {
			return 0, false
		}
		var v int64
		var ok bool
		if m.source == helperproto.MemorySourceCgroup {
			v, ok = parseCgroupBytes(m.buf[:n])
		} else {
			v, ok = parsePss(m.buf[:n])
		}
		if !ok || v > math.MaxInt64-total {
			return 0, false
		}
		total += v
	}
	return total, true
}

// workingSet returns the part of the memory n of read that the kernel cannot
// free at once: n without the inactive file cache. It returns 0 when it
// cannot measure it. It is safe for concurrent use.
func (m *memStat) workingSet(n int64) int64 {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stat == nil {
		return 0
	}
	k, err := m.stat.ReadAt(m.buf, 0)
	if k == len(m.buf) || k == 0 && err != nil {
		return 0
	}
	cache, ok := parseMemoryStat(m.buf[:k], m.cacheKey)
	if !ok {
		return 0
	}
	// The two files are read one after the other.
	return max(n-cache, 0)
}

// close closes the files.
func (m *memStat) close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stat != nil {
		m.stat.Close()
		m.stat = nil
	}
	for _, f := range m.files {
		f.Close()
	}
	m.files, m.source = nil, ""
}

// readKernelFile reads a small kernel file, at most maxMemFile bytes.
func readKernelFile(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, maxMemFile)
	n, err := f.ReadAt(buf, 0)
	if n == len(buf) {
		return nil, fmt.Errorf("%s is larger than %d bytes", p, maxMemFile)
	}
	if n == 0 && err != nil {
		return nil, err
	}
	return buf[:n], nil
}

// parseProcCgroup returns the cgroup path in a /proc/<pid>/cgroup text.
// With controller "", it returns the path of the cgroup v2 line
// ("0::/path"). Else it returns the path of the cgroup v1 hierarchy that
// has the controller, for example "4:memory:/path". The path must be
// absolute and clean.
func parseProcCgroup(data []byte, controller string) (string, bool) {
	for line := range bytes.Lines(data) {
		f := strings.SplitN(strings.TrimSuffix(string(line), "\n"), ":", 3)
		if len(f) != 3 {
			continue
		}
		if controller == "" {
			if f[0] != "0" || f[1] != "" {
				continue
			}
		} else if !slices.Contains(strings.Split(f[1], ","), controller) {
			continue
		}
		p := f[2]
		if len(p) > maxCgroupPath || !strings.HasPrefix(p, "/") || path.Clean(p) != p || strings.ContainsRune(p, 0) {
			return "", false
		}
		return p, true
	}
	return "", false
}

// ownCgroup tells if the cgroup path belongs to the sandbox id alone: its
// last element is the sandbox ID (the cgroup of runsc), or the scope unit
// sandpit-<id>-<PID>.scope of the daemon.
func ownCgroup(cg, id string) bool {
	if id == "" || cg == "/" {
		return false
	}
	base := path.Base(cg)
	if base == id {
		return true
	}
	pid, ok := strings.CutPrefix(base, "sandpit-"+id+"-")
	if !ok {
		return false
	}
	pid, ok = strings.CutSuffix(pid, ".scope")
	if !ok || pid == "" {
		return false
	}
	for _, r := range pid {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// parseCgroupBytes reads a memory counter of a cgroup: a number of bytes
// and a new line.
func parseCgroupBytes(data []byte) (int64, bool) {
	s := strings.TrimSpace(string(data))
	if s == "" || strings.ContainsAny(s, "+-") {
		return 0, false
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v < 0 {
		return 0, false
	}
	return v, true
}

// parseMemoryStat returns the value key of a memory.stat text of a cgroup:
// lines with a name, a space and a number of bytes.
func parseMemoryStat(data []byte, key string) (int64, bool) {
	for line := range bytes.Lines(data) {
		if v, ok := bytes.CutPrefix(line, []byte(key+" ")); ok {
			return parseCgroupBytes(v)
		}
	}
	return 0, false
}

// parsePss reads the Pss line of a smaps_rollup text, in bytes.
func parsePss(data []byte) (int64, bool) {
	for line := range bytes.Lines(data) {
		rest, ok := bytes.CutPrefix(line, []byte("Pss:"))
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
