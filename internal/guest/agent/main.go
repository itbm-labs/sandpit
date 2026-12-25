//go:build linux

package agent

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/connpass"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/version"
)

const (
	// defaultShutdownTimeout is the time that processes get after SIGTERM.
	defaultShutdownTimeout = 10 * time.Second
	// maxShutdownTimeout limits the timeout of a shutdown request. It is
	// the longest stop timeout of the daemon, which also limits the call,
	// so that the guest never cuts a timeout that the user asked for.
	maxShutdownTimeout = 24 * time.Hour
	// defaultAgentID is the agent UID and GID when the config has none.
	defaultAgentID = guestproto.DefaultAgentUID
)

// options are the settings of one run. Tests change the paths.
type options struct {
	configPath string
	listenPath string
	// root is the root folder for the boot steps ("/" in the guest).
	root     sysRoot
	procRoot string
	// pid1 turns on the work of an init process: reap all orphans, set the
	// hostname, and kill all processes at shutdown.
	pid1       bool
	dockerSock string
	dockerLog  string
	stderr     io.Writer
	// imageEnv is the image environment. Nil means os.Environ().
	imageEnv []string
	// started is called when the agent listens. Tests use it.
	started func(*agent)
	// vm is set when sandpit-init is PID 1 of a microVM (see
	// vminit_linux.go). Stage 0 then made the root file system.
	vm bool
	// listener is the listener of the agent. Nil means a Unix socket at
	// listenPath. In a microVM, it is the vsock listener. On the gVisor
	// backend, it gets the connections from the helper (package connpass).
	listener net.Listener
	// build is the disk of a builder VM. With it, sandpit-init reads no
	// config, runs no boot steps and serves only the disk build.
	build *buildTarget
	// export is the disk of an export VM (vminit_export_linux.go). With
	// it, sandpit-init reads no config, runs no boot steps and serves only
	// the layer export.
	export *exportTarget
	// rwDisk is the open root folder of the read-write disk of a microVM,
	// or nil. OpDiskFreeze freezes its file system (freeze.go), and trim.go
	// gives its free space back to the host.
	rwDisk *os.File
	// drainTimeout and attachWait replace the constants with these names
	// (exec.go) when they are not 0. Tests use them.
	drainTimeout time.Duration
	attachWait   time.Duration
}

func main(args []string) int {
	o := options{
		configPath: guestproto.ConfigPath,
		listenPath: guestproto.ListenPath,
		root:       "/",
		procRoot:   "/proc",
		pid1:       os.Getpid() == 1,
		dockerSock: "/var/run/docker.sock",
		dockerLog:  "/var/log/sandpit-dockerd.log",
		stderr:     os.Stderr,
	}
	if o.pid1 && isVMBoot("/") {
		// The arguments come from the kernel command line, so they are
		// not flags of sandpit-init.
		return runVM(o, args)
	}
	fset := flag.NewFlagSet("sandpit-init", flag.ContinueOnError)
	fset.SetOutput(os.Stderr)
	configPath := fset.String("config", o.configPath, "the path of the guest configuration `file`")
	listenPath := fset.String("listen", o.listenPath, "the `path` of the agent socket")
	connsFD := fset.Int(guestproto.ConnsFDFlag, -1, "the `file descriptor` that gives the connections of the daemon, in place of the agent socket")
	if err := fset.Parse(args); err != nil {
		return 2
	}
	if fset.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "sandpit-init: unexpected argument %q\n", fset.Arg(0))
		return 2
	}
	o.configPath, o.listenPath = *configPath, *listenPath
	if *connsFD >= 0 {
		// The listener comes first, because it stops the programs of the
		// guest from inheriting the file descriptor.
		ln, err := connpass.NewListener(*connsFD)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sandpit-init: get the connections of the daemon: %v\n", err)
			return 1
		}
		o.listener = ln
	}
	return run(o)
}

// agent is the state of sandpit-init.
type agent struct {
	opts     options
	log      *logger
	sys      sysRoot
	cfg      guestproto.Config
	reaper   *reaper
	started  time.Time
	imageEnv []string
	caEnv    map[string]string
	// trust is the background work on the trust store (ca.go), or nil.
	// trustDone closes when it ended.
	trust     *trustJob
	trustDone chan struct{}
	// env is the environment for new sessions (agentenv.go).
	env     envState
	execs   *execManager
	notices *notices
	// docker is the supervisor of dockerd, or nil. dockerMu guards it: the
	// user can install dockerd in a sandbox that runs (dockerwatch.go).
	dockerMu sync.Mutex
	docker   *dockerd
	// kit is the kit state of this boot (kit.go).
	kit kitRuntime
	// limited holds the features that work only in part in this guest.
	limited limitedSet
	// state is the state of the agent session (agentstate.go), or nil.
	// A boot step sets it.
	state atomic.Pointer[stateWatch]
	// display is the display supervisor (display.go), or nil. displayMu
	// guards it.
	displayMu sync.Mutex
	display   *displaySup
	// freeze stops the writes of the guest for a checkpoint (freeze.go).
	freeze freezer
	// trim gives the free disk space of a microVM back (trim.go).
	trim trimmer
	// activity counts the requests of the daemon and the output of the
	// execs. The port watch reads it (portwatch.go).
	activity atomic.Uint64

	// ready closes when the boot steps ended. booting is the name of the
	// boot step that runs, or nil (ready.go).
	ready    chan struct{}
	booting  atomic.Pointer[string]
	quit     chan struct{}
	quitOnce sync.Once
	shutOnce sync.Once
	// stopMu makes a quiesce and a shutdown run one at a time. gate refuses
	// new processes after them (quiesce.go).
	stopMu sync.Mutex
	gate   quietGate
}

func run(o options) int {
	if o.stderr == nil {
		o.stderr = os.Stderr
	}
	a := &agent{
		opts:    o,
		log:     newLogger(o.stderr),
		sys:     o.root,
		started: time.Now(),
		ready:   make(chan struct{}),
		quit:    make(chan struct{}),

		trustDone: make(chan struct{}),
	}
	a.imageEnv = o.imageEnv
	if a.imageEnv == nil {
		a.imageEnv = os.Environ()
	}
	a.execs = newExecManager(a)
	a.trim.open(o.rwDisk)
	a.notices = &notices{a: a}

	// Catch SIGPIPE instead of ignoring it: an ignored signal stays ignored
	// in each child process, and a caught signal does not.
	pipeCh := make(chan os.Signal, 1)
	signal.Notify(pipeCh, syscall.SIGPIPE)
	defer signal.Stop(pipeCh)
	go func() {
		for range pipeCh {
		}
	}()
	termCh := make(chan os.Signal, 1)
	signal.Notify(termCh, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(termCh)
	strayCh := make(chan os.Signal, 8)
	signal.Notify(strayCh, straySignals...)
	defer signal.Stop(strayCh)
	strayDone := make(chan struct{})
	defer close(strayDone)
	go a.logStraySignals(strayCh, strayDone)

	a.reaper = newReaper(a.log, o.pid1)
	a.reaper.start()
	defer a.reaper.close()

	a.log.printf("sandpit-init %s starts (pid %d)", version.String(), os.Getpid())
	if o.build == nil && o.export == nil {
		cfg, err := readConfig(o.configPath)
		if err != nil {
			a.log.printf("read the config: %v", err)
			return 1
		}
		a.cfg = a.configDefaults(cfg)
		if o.pid1 {
			a.setHostname()
		}
	}
	// The Docker step runs before the agent listens, so that the first
	// hello answer has its limits.
	a.step("prepare Docker", a.setupDocker)

	ln := o.listener
	if ln == nil {
		var err error
		if ln, err = a.listen(); err != nil {
			a.log.printf("listen on %s: %v", o.listenPath, err)
			return 1
		}
	}
	defer ln.Close()
	go a.acceptLoop(ln)
	if o.started != nil {
		o.started(a)
	}

	if o.build == nil && o.export == nil {
		a.boot()
	} else {
		// A builder VM and an export VM have no template root file
		// system, so they have no boot steps.
		close(a.ready)
	}
	go a.trimLoop(strayDone)

	select {
	case sig := <-termCh:
		a.log.printf("received %v", sig)
		a.shutdown(defaultShutdownTimeout)
		a.requestQuit()
	case <-a.quit:
	}
	a.log.printf("sandpit-init exits")
	return 0
}

// straySignals end a Go program, some with a dump, when another process
// sends them. A real init keeps running on them, for example on the SIGHUP
// of "sudo kill -HUP 1", so sandpit-init catches them. The Go runtime gives
// the channel only a signal that another process sends: a fault of
// sandpit-init itself still crashes it. Notify, not Ignore, keeps the
// default action in each child process.
var straySignals = []os.Signal{
	syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGABRT, syscall.SIGILL,
	syscall.SIGTRAP, syscall.SIGBUS, syscall.SIGFPE, syscall.SIGSEGV,
	syscall.SIGSTKFLT, syscall.SIGSYS,
}

// strayLogInterval limits the log lines for stray signals, so that a loop
// of kill calls in the guest cannot fill the log.
const strayLogInterval = 10 * time.Second

func (a *agent) logStraySignals(ch <-chan os.Signal, done <-chan struct{}) {
	var last time.Time
	n := 0
	for {
		select {
		case <-done:
			return
		case sig := <-ch:
			n++
			if time.Since(last) < strayLogInterval {
				continue
			}
			last = time.Now()
			if n == 1 {
				a.log.printf("ignored the signal %v: sandpit-init keeps running", sig)
			} else {
				a.log.printf("ignored %d signals, the last %v: sandpit-init keeps running", n, sig)
			}
			n = 0
		}
	}
}

func readConfig(p string) (guestproto.Config, error) {
	var cfg guestproto.Config
	data, err := readLimited(p, 16<<20)
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("parse %s: %w", p, err)
	}
	return cfg, nil
}

// configDefaults fills in the defaults.
func (a *agent) configDefaults(cfg guestproto.Config) guestproto.Config {
	if cfg.AgentUser == "" {
		cfg.AgentUser = "agent"
	}
	if cfg.AgentUser != "root" {
		if cfg.AgentUID <= 0 {
			if cfg.AgentUID == 0 {
				a.log.printf("the config has no agent UID or UID 0; the agent user gets UID %d", defaultAgentID)
			}
			cfg.AgentUID = defaultAgentID
		}
		if cfg.AgentGID <= 0 {
			cfg.AgentGID = cfg.AgentUID
		}
		if cfg.AgentHome == "" {
			cfg.AgentHome = "/home/" + cfg.AgentUser
		}
	} else {
		cfg.AgentUID, cfg.AgentGID = 0, 0
		if cfg.AgentHome == "" {
			cfg.AgentHome = "/root"
		}
	}
	if cfg.Workdir == "" {
		cfg.Workdir = cfg.AgentHome
	}
	return cfg
}

func (a *agent) setHostname() {
	h := a.cfg.Hostname
	if h == "" {
		h = a.cfg.Name
	}
	if h == "" || len(h) > 64 {
		return
	}
	if err := unix.Sethostname([]byte(h)); err != nil {
		a.log.printf("set the hostname: %v", err)
	}
}

// boot runs the boot steps. An error in a step is logged, and the other
// steps still run, so that the sandbox stays usable.
func (a *agent) boot() {
	a.bootStep("install the Sandpit CA", a.bootCA)
	a.bootStep("prepare the agent user", a.bootUser)
	a.bootStep("give the mount folders to the agent user", a.bootMountParents)
	a.bootStep("make the working folder", a.bootWorkdir)
	a.bootStep("write the Git identity", a.bootGit)
	a.bootStep("prepare the SSH agent socket", a.bootSSHAgent)
	a.bootStep("start the BROWSER shim", a.startBrowser)
	a.bootStep("make the xdg-open helper of open-url", a.bootKitOpenURL)
	a.bootStep("make the clipboard helpers of clipboard", a.bootKitClipboard)
	a.bootStep("prepare the state of the agent", a.bootAgentState)
	a.bootStep("make the kit folder", a.bootKitDir)
	a.bootStep("write the seed files", a.writeSeeds)
	a.bootStep("write the TOML keys", a.writeTOMLKeys)
	a.bootStep("write the agent files", a.writeAgentFiles)
	a.bootStep("write the agent configuration of the user", a.writeAgentConfig)
	a.bootStep("write the agent context", a.writeContext)
	a.bootStep("start the display", a.bootDisplay)
	a.bootDone()
	a.bootTrust()
	if a.cfg.AgentAutostart {
		a.step("start the agent session", func() {
			resp := a.execs.start(guestproto.Request{ExecID: guestproto.AgentExecID, TTY: true, Stdin: true})
			if !resp.OK {
				a.log.printf("start the agent session: %s", resp.Error)
			}
		})
	}
}

// step runs one boot step. A panic in a step must not stop PID 1.
func (a *agent) step(name string, fn func()) {
	defer recoverLog(a.log, name)
	fn()
}

func (a *agent) bootCA() {
	if !a.sys.exists(guestproto.CACertPath) {
		a.log.printf("no CA certificate at %s", guestproto.CACertPath)
		return
	}
	bundle, job, err := a.installCA()
	if err != nil {
		a.log.printf("install the Sandpit CA: %v", err)
	} else {
		a.log.printf("the Sandpit CA is in %s", bundle)
	}
	a.caEnv = caEnv(bundle)
	a.trust = job
}

// bootTrust starts the background work on the trust store. trustDone
// closes at its end.
func (a *agent) bootTrust() {
	if a.trust == nil {
		close(a.trustDone)
		return
	}
	go func() {
		defer close(a.trustDone)
		defer recoverLog(a.log, "trust store")
		a.runTrustJob(a.trust)
	}()
}

// waitTrust waits until the background work on the trust store ends, for
// at most limit.
func (a *agent) waitTrust(limit time.Duration) {
	select {
	case <-a.trustDone:
		return
	default:
	}
	a.log.printf("waiting for the trust store hooks")
	select {
	case <-a.trustDone:
	case <-a.quit:
	case <-time.After(limit):
		a.log.printf("the trust store hooks still run after %v", limit)
	}
}

func (a *agent) bootUser() {
	if a.kitBootUser() {
		// sbx@1: the image user takes the place of the agent user.
		return
	}
	if a.cfg.AgentUser == "root" {
		return
	}
	spec := agentUserSpec{
		Name: a.cfg.AgentUser,
		UID:  a.cfg.AgentUID,
		GID:  a.cfg.AgentGID,
		Home: a.cfg.AgentHome,
		Sudo: a.cfg.Sudo,
	}
	ch, err := a.sys.ensureUser(spec)
	switch {
	case err != nil:
		a.log.printf("make the agent user: %v", err)
	case ch.Created:
		a.log.printf("made the agent user %s (%d:%d)", spec.Name, spec.UID, spec.GID)
	case ch.OldUID != spec.UID || ch.OldGID != spec.GID:
		a.log.printf("changed the agent user %s from %d:%d to %d:%d", spec.Name, ch.OldUID, ch.OldGID, spec.UID, spec.GID)
	}
	if err == nil {
		if err := a.sys.ensureHome(spec, ch, a.log); err != nil {
			a.log.printf("prepare the home folder %s: %v", ch.Home, err)
		}
	}
	if changed, err := a.sys.ensureSudo(spec.Name, spec.Sudo); err != nil {
		a.log.printf("write %s: %v", sudoersFile, err)
	} else if changed {
		a.log.printf("updated %s", sudoersFile)
	}
}

// bootWorkdir makes the working folder of the agent if it does not exist,
// for example /home/agent/workspace in a mountless sandbox of a template
// with no such folder. It also makes the start folder when the daemon asks
// for it. The new folders belong to the agent user.
func (a *agent) bootWorkdir() {
	u, err := a.sys.lookupUser(a.cfg.AgentUser)
	if err != nil {
		a.log.printf("make the working folder %s: %v", a.cfg.Workdir, err)
		return
	}
	dirs := []string{a.cfg.Workdir}
	if a.cfg.StartDir != "" && a.cfg.MakeStartDir {
		dirs = append(dirs, a.cfg.StartDir)
	}
	for _, dir := range dirs {
		n, err := a.sys.ensureDir(dir, u.UID, u.GID)
		switch {
		case err != nil:
			a.log.printf("make the working folder %s: %v", dir, err)
		case n > 0:
			a.log.printf("made the working folder %s", dir)
		}
	}
}

func (a *agent) bootGit() {
	u, err := a.sys.lookupUser(a.cfg.AgentUser)
	if err != nil {
		return
	}
	if changed, err := a.sys.ensureGitIdentity(u.Home, u.UID, u.GID, a.cfg.GitName, a.cfg.GitEmail); err != nil {
		a.log.printf("write the Git identity: %v", err)
	} else if changed {
		a.log.printf("wrote the Git identity to %s", filepath.Join(u.Home, ".gitconfig"))
	}
}

func (a *agent) listen() (net.Listener, error) {
	p := a.opts.listenPath
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return nil, err
	}
	if fi, err := os.Lstat(p); err == nil {
		if fi.IsDir() {
			return nil, fmt.Errorf("%s is a folder", p)
		}
		if err := os.Remove(p); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	ln, err := net.Listen("unix", p)
	if err != nil {
		return nil, err
	}
	// Only root in the guest can use the agent socket. The host side
	// connects through the folder of the host.
	if err := os.Chmod(p, 0o600); err != nil {
		a.log.printf("set the mode of %s: %v", p, err)
	}
	a.log.printf("listening on %s", p)
	return ln, nil
}

func (a *agent) acceptLoop(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			a.log.printf("accept: %v", err)
			select {
			case <-a.quit:
				return
			case <-time.After(100 * time.Millisecond):
			}
			continue
		}
		go func() {
			defer recoverLog(a.log, "connection")
			defer c.Close()
			if err := guestproto.Serve(c, a); err != nil {
				a.log.printf("connection: %v", err)
			}
		}()
	}
}

func (a *agent) requestQuit() {
	a.quitOnce.Do(func() { close(a.quit) })
}

// Serve handles one stream. It implements guestproto.Handler.
func (a *agent) Serve(req guestproto.Request, st net.Conn) {
	defer st.Close()
	defer recoverLog(a.log, "request "+req.Op)
	a.activity.Add(1)
	switch req.Op {
	case guestproto.OpHello, guestproto.OpHealth:
		_ = guestproto.WriteJSON(st, guestproto.Response{
			OK:       true,
			Version:  guestproto.Version,
			Uptime:   time.Since(a.started).Milliseconds(),
			Agent:    version.String(),
			Features: a.featureList(),
			Limited:  a.limited.list(),
			CPUNanos: int64(guestCPUTime()),
			Boot:     a.bootStepName(),
		})
		return
	case guestproto.OpShutdown:
		a.opShutdown(req, st)
		return
	}
	if st = a.waitReady(req, st); st == nil {
		return
	}
	if a.opts.build != nil && req.Op != guestproto.OpDiskBuild {
		_ = guestproto.WriteJSON(st, errResp("a builder VM does not serve %s", req.Op))
		return
	}
	if a.opts.export != nil && req.Op != guestproto.OpLayerExport {
		_ = guestproto.WriteJSON(st, errResp("an export VM does not serve %s", req.Op))
		return
	}
	switch req.Op {
	case guestproto.OpFilesPut, guestproto.OpAgentFiles, guestproto.OpFSEvents, guestproto.OpReviewSync, guestproto.OpKitInstall, guestproto.OpKitStart:
		// These operations write files of the guest.
		a.freeze.wait()
	}
	switch req.Op {
	case guestproto.OpExecStart:
		_ = guestproto.WriteJSON(st, a.execs.start(req))
	case guestproto.OpExecAttach:
		if err := checkExecID(req.ExecID); err != nil {
			_ = guestproto.WriteJSON(st, errResp("%v", err))
			return
		}
		a.execs.attach(req.ExecID, st)
	case guestproto.OpExecStatus:
		_ = guestproto.WriteJSON(st, a.execs.status(req.ExecID))
	case guestproto.OpExecSignal:
		_ = guestproto.WriteJSON(st, a.execs.signal(req.ExecID, req.Signal))
	case guestproto.OpExecResize:
		_ = guestproto.WriteJSON(st, a.execs.resize(req.ExecID, req.Rows, req.Cols))
	case guestproto.OpFilesGet:
		a.filesGet(req, st)
	case guestproto.OpFilesPut:
		a.filesPut(req, st)
	case guestproto.OpProcessLookup:
		_ = guestproto.WriteJSON(st, a.processLookup(req.SrcPort))
	case guestproto.OpPortForward:
		a.portForward(req, st)
	case guestproto.OpPortWatch:
		a.portWatch(st)
	case guestproto.OpSSHAgentAccept:
		a.sshAgentAccept(req, st)
	case guestproto.OpClock:
		_ = guestproto.WriteJSON(st, a.opClock(req))
	case guestproto.OpStats:
		_ = guestproto.WriteJSON(st, a.opStats())
	case guestproto.OpFSEvents:
		a.fsEvents(req, st)
	case guestproto.OpDiskBuild:
		a.diskBuild(req, st)
	case guestproto.OpReviewList:
		a.reviewList(req, st)
	case guestproto.OpReviewBoot:
		a.reviewBoot(st)
	case guestproto.OpReviewGet:
		a.reviewGet(req, st)
	case guestproto.OpReviewSync:
		a.reviewSync(st)
	case guestproto.OpBrowserAccept:
		a.browserAccept(req, st)
	case guestproto.OpAgentState:
		a.agentState(st)
	case guestproto.OpAgentFiles:
		a.agentFiles(req, st)
	case guestproto.OpAgentEnv:
		a.agentEnv(req, st)
	case guestproto.OpAgentConversation:
		_ = guestproto.WriteJSON(st, a.agentConversation(req))
	case guestproto.OpLayerExport:
		a.layerExport(req, st)
	case guestproto.OpKitInstall:
		a.kitInstall(req, st)
	case guestproto.OpKitStart:
		a.kitStart(req, st)
	case guestproto.OpPortReverse:
		a.portReverse(req, st)
	case guestproto.OpSSHServe:
		a.serveSSH(req, st)
	case guestproto.OpDisplayStatus:
		a.opDisplayStatus(st)
	case guestproto.OpDisplayConnect:
		a.opDisplayConnect(st)
	case guestproto.OpDiskFreeze:
		a.diskFreeze(req, st)
	case guestproto.OpQuiesce:
		a.opQuiesce(req, st)
	default:
		_ = guestproto.WriteJSON(st, errResp("unknown operation %q", req.Op))
	}
}

func (a *agent) processLookup(port uint16) guestproto.Response {
	if port == 0 {
		return errResp("the source port is 0")
	}
	info, err := lookupPort(a.opts.procRoot, port)
	if err != nil {
		return errResp("%v", err)
	}
	return guestproto.Response{
		OK:      true,
		PID:     info.PID,
		Command: info.Command,
		User:    a.sys.userName(info.UID),
	}
}

func (a *agent) opShutdown(req guestproto.Request, st net.Conn) {
	a.shutdown(stopTimeout(req))
	_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
	if a.opts.vm {
		// The VM powers off when run ends. Wait until the daemon closes
		// the stream, so that the answer gets to the host first.
		_ = st.SetReadDeadline(time.Now().Add(vmAnswerWait))
		_, _ = io.Copy(io.Discard, io.LimitReader(st, 1<<20))
	}
	_ = st.Close()
	a.requestQuit()
}

// stopTimeout returns the timeout of a request that stops the processes.
func stopTimeout(req guestproto.Request) time.Duration {
	if req.TimeoutMS > 0 {
		return min(time.Duration(req.TimeoutMS)*time.Millisecond, maxShutdownTimeout)
	}
	return defaultShutdownTimeout
}

// shutdown stops all processes (endProcesses). Then it writes the data of the
// file systems to the disks.
//
// In a microVM, the VM powers off after the shutdown, when run ends (see
// bootVM). The answer of the shutdown call thus gets to the daemon first.
func (a *agent) shutdown(timeout time.Duration) {
	a.stopMu.Lock()
	defer a.stopMu.Unlock()
	a.shutOnce.Do(func() {
		deadline := time.Now().Add(timeout)
		// A stopped process cannot end.
		a.freeze.close()
		a.log.printf("shutdown: stopping all processes (timeout %v)", timeout)
		a.gate.close()
		a.endProcesses("shutdown", timeout, a.execs.terminate, 0)
		unix.Sync()
		// After the sync, the blocks of deleted files are free.
		a.logTrim(a.trim.stop(min(trimStopLimit, time.Until(deadline))))
		a.log.printf("shutdown: done")
	})
}

// terminateOthers is the part of endProcesses that only PID 1 can do. The
// exec leaders are not the only processes: an exec can leave background
// processes when it exits, a daemon or a nohup server calls setsid, and an
// interactive shell puts each job in its own process group. Each process
// that has no SIGTERM yet gets one, and SIGCONT so that a stopped job can
// act on it. A process with a terminal, such as a shell in tmux, also gets
// SIGHUP, because an interactive shell ignores SIGTERM. A daemon has no
// terminal and gets no SIGHUP: for many daemons, this signal means that
// they must read their settings again. dockerd stops first, because it stops its containers with
// their own stop signals. Then terminateOthers waits until no process
// other than PID 1 and keep runs, or until the deadline. It returns the number
// of processes that still run.
func (a *agent) terminateOthers(what string, groups map[int]bool, dockerExited <-chan struct{}, deadline time.Time, keep int) int {
	if dockerExited != nil {
		select {
		case <-dockerExited:
		case <-time.After(time.Until(deadline)):
		}
	}
	procs, err := a.otherProcs(keep)
	if err != nil {
		a.log.printf("%s: list the processes: %v", what, err)
		return 1
	}
	for _, p := range procs {
		if groups[p.pgid] {
			continue // the group of a running exec has SIGTERM already
		}
		_ = syscall.Kill(p.pid, syscall.SIGTERM)
		if p.tty {
			_ = syscall.Kill(p.pid, syscall.SIGHUP)
		}
		_ = syscall.Kill(p.pid, syscall.SIGCONT)
	}
	for {
		procs, err := a.otherProcs(keep)
		if err != nil {
			return 1
		}
		if len(procs) == 0 || !time.Now().Before(deadline) {
			return len(procs)
		}
		time.Sleep(min(50*time.Millisecond, time.Until(deadline)))
	}
}

// waitAll waits until each channel is closed or the deadline passes. It
// returns the number of open channels.
func waitAll(chs []<-chan struct{}, deadline time.Time) int {
	left := 0
	for _, ch := range chs {
		select {
		case <-ch:
		case <-time.After(time.Until(deadline)):
			left++
		}
	}
	return left
}

// runCommand runs a tool of the guest, with the output in a pipe. It
// returns the first 64 KiB of the output and the exit code.
func (a *agent) runCommand(timeout time.Duration, env []string, path string, args ...string) ([]byte, int, error) {
	return a.runProgram(program{timeout: timeout, env: env, path: path, args: args})
}

// maxProgramInput is the largest input of a program. It fits in the buffer
// of a pipe, so that the write does not wait for the program.
const maxProgramInput = 4096

// program is a tool of the guest that sandpit-init runs.
type program struct {
	timeout time.Duration
	env     []string
	// stdin is the input, of at most maxProgramInput bytes.
	stdin []byte
	// nice is the nice value of the program. 0 keeps the value of
	// sandpit-init.
	nice int
	path string
	args []string
}

// stdinFile returns the input of p as a file.
func (p program) stdinFile() (*os.File, error) {
	if len(p.stdin) == 0 {
		return os.Open(os.DevNull)
	}
	if len(p.stdin) > maxProgramInput {
		return nil, fmt.Errorf("the input of %s has more than %d bytes", filepath.Base(p.path), maxProgramInput)
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	_, err = w.Write(p.stdin)
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

// runProgram runs p, with the output in a pipe. It returns the first
// 64 KiB of the output and the exit code.
func (a *agent) runProgram(p program) ([]byte, int, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, 0, err
	}
	in, err := p.stdinFile()
	if err != nil {
		r.Close()
		w.Close()
		return nil, 0, err
	}
	exited := make(chan int, 1)
	attr := &syscall.ProcAttr{
		Dir:   "/",
		Env:   p.env,
		Files: []uintptr{in.Fd(), w.Fd(), w.Fd()},
		Sys:   &syscall.SysProcAttr{Setsid: true},
	}
	pid, err := a.reaper.forkExec(p.path, append([]string{p.path}, p.args...), attr, func(ws syscall.WaitStatus) {
		exited <- exitCode(ws)
	})
	w.Close()
	in.Close()
	if err != nil {
		r.Close()
		return nil, 0, err
	}
	if p.nice != 0 {
		_ = a.reaper.niceGroup(pid, p.nice)
	}
	outCh := make(chan []byte, 1)
	go func() {
		out, _ := io.ReadAll(io.LimitReader(r, 64<<10))
		_, _ = io.Copy(io.Discard, r)
		outCh <- out
	}()
	var code int
	select {
	case code = <-exited:
	case <-time.After(p.timeout):
		_ = a.reaper.signalGroup(pid, syscall.SIGKILL)
		code = <-exited
		err = fmt.Errorf("%s did not end in %v", filepath.Base(p.path), p.timeout)
	}
	var out []byte
	select {
	case out = <-outCh:
	case <-time.After(2 * time.Second):
		// A background process keeps the pipe open.
	}
	r.Close()
	return out, code, err
}
