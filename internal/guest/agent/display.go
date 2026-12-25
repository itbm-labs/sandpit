//go:build linux

package agent

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The virtual display (see guestproto/display.go).
//
// When Config.Display is set, a boot step starts the display supervisor.
// The supervisor looks for a server at fixed absolute paths, with no PATH
// search:
//
//   - TigerVNC Xvnc (displayXvncPaths): one process that is the X server
//     and the VNC server;
//   - else Xvfb (displayXvfbPaths) and x11vnc (displayX11vncPaths): the X
//     server, then a VNC server for it.
//
// The processes run as the agent user, in their own session, with their
// output in displayLogPath. The VNC server listens only on
// guestproto.DisplayAddr and asks for no password; the daemon is the only
// way to it from outside the guest. The VNC server does not exchange
// clipboard text with a viewer, and a viewer cannot change the screen
// size. When a process exits, or when the VNC server does not answer in
// displayReadyTimeout, the supervisor stops the processes, waits (1
// second, doubled after each quick exit, at most 30 seconds) and starts
// the server again. It logs each restart.
// When the image has a window manager (displayWMPaths), the supervisor
// starts it after the server (see displaywm.go).
// When no server is in the image, the state is failed, and the supervisor
// looks again after each wait, so that a server that a user installs later
// starts.

// The programs of the display, in the order of preference.
var (
	displayXvncPaths   = []string{"/usr/bin/Xvnc", "/usr/bin/Xtigervnc", "/usr/local/bin/Xvnc"}
	displayXvfbPaths   = []string{"/usr/bin/Xvfb", "/usr/local/bin/Xvfb"}
	displayX11vncPaths = []string{"/usr/bin/x11vnc", "/usr/local/bin/x11vnc"}
)

const (
	// displayLogPath gets the output of the display processes.
	displayLogPath = "/var/log/sandpit-display.log"
	// displayLogMax is the size at which a start empties the log.
	displayLogMax = 1 << 20
	// displayX11Dir is the folder of the X sockets.
	displayX11Dir = "/tmp/.X11-unix"
	// displayNumber is the number of guestproto.DisplayName.
	displayNumber = "99"
	// displayPort is the port of guestproto.DisplayAddr.
	displayPort = "5999"
	// displayConnectWait limits how long OpDisplayConnect waits for a
	// server that starts.
	displayConnectWait = 15 * time.Second
	// displayMinBackoff and displayMaxBackoff are the waits between two
	// starts.
	displayMinBackoff = time.Second
	displayMaxBackoff = 30 * time.Second
	// displayStableRun is how long a server must run before the wait
	// starts again at displayMinBackoff.
	displayStableRun = time.Minute
	// displayErrText limits DisplayStatus.Error.
	displayErrText = 256
)

// displayAddr and displayPortArg are the address of the VNC server and its
// port as an argument. displayReadyTimeout limits the wait for the VNC
// server after a start. Tests change them.
var (
	displayAddr         = guestproto.DisplayAddr
	displayPortArg      = displayPort
	displayReadyTimeout = 20 * time.Second
)

// errNoDisplayServer is the error when the image has no X server with a
// VNC server.
var errNoDisplayServer = errors.New("the template has no X server with VNC: install TigerVNC (Xvnc), or Xvfb and x11vnc")

func init() { registerFeature(guestproto.FeatureDisplay) }

// displaySup is the display supervisor.
type displaySup struct {
	a      *agent
	width  int
	height int
	// addr is the address of the VNC server (displayAddr).
	addr string
	// port is the port of addr, as an argument.
	port string
	// readyTimeout is displayReadyTimeout.
	readyTimeout time.Duration

	mu       sync.Mutex
	cond     *sync.Cond
	state    string
	server   string
	errText  string
	restarts int
	pids     []int
	// wmPid is the window manager, or 0.
	wmPid    int
	exited   chan struct{}
	stopping bool
	stop     chan struct{}
	done     chan struct{}
}

// newDisplaySup returns a supervisor for the display of cfg.
func newDisplaySup(a *agent, cfg guestproto.DisplayConfig) *displaySup {
	d := &displaySup{
		a: a, width: cfg.Width, height: cfg.Height,
		addr: displayAddr, port: displayPortArg, readyTimeout: displayReadyTimeout,
		state: guestproto.DisplayStarting,
		stop:  make(chan struct{}),
		done:  make(chan struct{}),
	}
	d.cond = sync.NewCond(&d.mu)
	return d
}

// bootDisplay is the boot step of the display. It starts the supervisor
// and does not wait for the server.
func (a *agent) bootDisplay() {
	c := a.cfg.Display
	if c == nil {
		return
	}
	if err := c.Validate(); err != nil {
		a.log.printf("display: %v", err)
		return
	}
	d := newDisplaySup(a, *c)
	a.displayMu.Lock()
	a.display = d
	a.displayMu.Unlock()
	go d.loop()
}

// displaySupervisor returns the supervisor, or nil when the sandbox has no
// display.
func (a *agent) displaySupervisor() *displaySup {
	a.displayMu.Lock()
	defer a.displayMu.Unlock()
	return a.display
}

// status returns the state of the display.
func (d *displaySup) status() guestproto.DisplayStatus {
	d.mu.Lock()
	defer d.mu.Unlock()
	return guestproto.DisplayStatus{State: d.state, Server: d.server, Restarts: d.restarts, Error: d.errText}
}

func (d *displaySup) setState(state, errText string) {
	d.mu.Lock()
	d.state, d.errText = state, cutText(errText, displayErrText)
	d.cond.Broadcast()
	d.mu.Unlock()
}

// loop starts the server, waits for its end and starts it again, until
// terminate.
func (d *displaySup) loop() {
	defer close(d.done)
	defer recoverLog(d.a.log, "display supervisor")
	backoff := displayMinBackoff
	reportedMissing := false
	for {
		started := time.Now()
		exited, err := d.start()
		switch {
		case errors.Is(err, errNoDisplayServer):
			if !reportedMissing {
				d.a.log.printf("display: %v", err)
				reportedMissing = true
			}
			d.setState(guestproto.DisplayFailed, err.Error())
		case err != nil:
			d.a.log.printf("display: start the server: %v", err)
			d.setState(guestproto.DisplayFailed, "cannot start the display server: "+err.Error())
		default:
			reportedMissing = false
			// A server that does not answer in time stops here, and
			// starts again after the wait.
			if d.waitReady(exited) {
				d.manageWindows(exited)
			}
			d.killAll(syscall.SIGTERM)
			select {
			case <-exited:
			case <-time.After(2 * time.Second):
				d.killAll(syscall.SIGKILL)
				<-exited
			}
		}
		if d.isStopping() {
			return
		}
		if time.Since(started) >= displayStableRun {
			backoff = displayMinBackoff
		}
		if err == nil {
			d.mu.Lock()
			d.restarts++
			n := d.restarts
			d.state = guestproto.DisplayStarting
			d.cond.Broadcast()
			d.mu.Unlock()
			d.a.log.printf("display: the server stopped; restart %d in %v", n, backoff)
		}
		select {
		case <-d.stop:
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, displayMaxBackoff)
	}
}

// waitReady waits until the VNC server answers, the server exits or the
// timeout passes, and sets the state. It tells if the VNC server answers.
func (d *displaySup) waitReady(exited <-chan struct{}) bool {
	deadline := time.Now().Add(d.readyTimeout)
	for {
		if err := probeRFB(d.addr, time.Second); err == nil {
			d.mu.Lock()
			server := d.server
			d.mu.Unlock()
			d.setState(guestproto.DisplayReady, "")
			d.a.log.printf("display: %s ready on %s (%dx%d)", server, guestproto.DisplayName, d.width, d.height)
			return true
		}
		select {
		case <-exited:
			d.setState(guestproto.DisplayStarting, "the display server stopped; see "+displayLogPath)
			return false
		case <-d.stop:
			return false
		case <-time.After(200 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			d.setState(guestproto.DisplayFailed, "the VNC server did not answer in time; see "+displayLogPath)
			d.a.log.printf("display: the VNC server did not answer in %v; stop it", d.readyTimeout)
			return false
		}
	}
}

// probeRFB connects to addr and reads the version message of an RFB
// server.
func probeRFB(addr string, timeout time.Duration) error {
	c, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(timeout))
	b := make([]byte, 12)
	if _, err := io.ReadFull(c, b); err != nil {
		return err
	}
	if string(b[:4]) != "RFB " {
		return errors.New("the server does not speak RFB")
	}
	return nil
}

// findProgram returns the guest path of the first executable of paths.
func (d *displaySup) findProgram(paths []string) string {
	for _, p := range paths {
		if isExecutable(d.a.sys.path(p)) == nil {
			return p
		}
	}
	return ""
}

// start starts the processes of the server. The channel is closed when
// the first of them exits.
func (d *displaySup) start() (<-chan struct{}, error) {
	if xvnc := d.findProgram(displayXvncPaths); xvnc != "" {
		return d.startXvnc(xvnc)
	}
	xvfb, x11vnc := d.findProgram(displayXvfbPaths), d.findProgram(displayX11vncPaths)
	if xvfb == "" || x11vnc == "" {
		return nil, errNoDisplayServer
	}
	return d.startXvfb(xvfb, x11vnc)
}

// xvncArgs returns the arguments of Xvnc. A viewer cannot change the
// screen size (the size is fixed at create), and the server does not take
// clipboard text from a viewer or send clipboard text to a viewer: the
// clipboard of the host never goes to the guest automatically.
func (d *displaySup) xvncArgs(path string) []string {
	return []string{path, guestproto.DisplayName,
		"-geometry", strconv.Itoa(d.width) + "x" + strconv.Itoa(d.height),
		"-depth", "24",
		"-SecurityTypes", "None",
		"-rfbport", d.port,
		"-localhost",
		"-interface", "127.0.0.1",
		"-nolisten", "tcp",
		"-AlwaysShared",
		"-DisconnectClients=0",
		"-AcceptSetDesktopSize=0",
		"-AcceptCutText=0",
		"-SendCutText=0",
		"-desktop", "sandpit",
	}
}

// xvfbArgs returns the arguments of Xvfb.
func (d *displaySup) xvfbArgs(path string) []string {
	return []string{path, guestproto.DisplayName,
		"-screen", "0", strconv.Itoa(d.width) + "x" + strconv.Itoa(d.height) + "x24",
		"-nolisten", "tcp",
	}
}

// x11vncArgs returns the arguments of x11vnc. As with Xvnc, the server
// does not exchange clipboard text with a viewer (-nosel).
func (d *displaySup) x11vncArgs(path string) []string {
	return []string{path, "-display", guestproto.DisplayName,
		"-rfbport", d.port, "-localhost", "-listen", "127.0.0.1",
		"-shared", "-forever", "-nopw", "-nosel", "-quiet",
	}
}

func (d *displaySup) startXvnc(path string) (<-chan struct{}, error) {
	d.prepare()
	exited := make(chan struct{})
	var once sync.Once
	closeExited := func() { once.Do(func() { close(exited) }) }
	pid, err := d.spawn(d.xvncArgs(path), closeExited)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.pids, d.server, d.exited = []int{pid}, "Xvnc", exited
	d.mu.Unlock()
	return exited, nil
}

func (d *displaySup) startXvfb(xvfb, x11vnc string) (<-chan struct{}, error) {
	d.prepare()
	exited := make(chan struct{})
	var once sync.Once
	closeExited := func() { once.Do(func() { close(exited) }) }
	pid, err := d.spawn(d.xvfbArgs(xvfb), closeExited)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.pids, d.server, d.exited = []int{pid}, "Xvfb and x11vnc", exited
	d.mu.Unlock()
	// x11vnc needs the X socket of Xvfb.
	sock := d.a.sys.path(displayX11Dir + "/X" + displayNumber)
	deadline := time.Now().Add(d.readyTimeout)
	for {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		select {
		case <-exited:
			return exited, nil
		case <-d.stop:
			return exited, nil
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			return exited, nil
		}
	}
	vpid, err := d.spawn(d.x11vncArgs(x11vnc), closeExited)
	if err != nil {
		d.a.log.printf("display: start x11vnc: %v", err)
		d.killAll(syscall.SIGTERM)
		return exited, nil
	}
	d.mu.Lock()
	d.pids = append(d.pids, vpid)
	d.mu.Unlock()
	return exited, nil
}

// prepare makes the folder of the X sockets, and removes the lock file
// and the socket of an earlier server, which would stop a new start.
func (d *displaySup) prepare() {
	dir := d.a.sys.path(displayX11Dir)
	fi, err := os.Lstat(dir)
	if err == nil && (!fi.IsDir() || fi.Mode()&fs.ModeSymlink != 0) {
		_ = os.Remove(dir)
		err = fs.ErrNotExist
	}
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			d.a.log.printf("display: make %s: %v", displayX11Dir, err)
		}
	}
	// The mode of an X socket folder is 1777, owned by root.
	if err := os.Chmod(dir, 0o777|fs.ModeSticky); err != nil {
		d.a.log.printf("display: change the mode of %s: %v", displayX11Dir, err)
	}
	if os.Geteuid() == 0 {
		_ = os.Lchown(dir, 0, 0)
	}
	for _, p := range []string{"/tmp/.X" + displayNumber + "-lock", displayX11Dir + "/X" + displayNumber} {
		if err := os.Remove(d.a.sys.path(p)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			d.a.log.printf("display: remove %s: %v", p, err)
		}
	}
}

// openLog opens the log of the display processes. A start empties a log
// that is larger than displayLogMax.
func (d *displaySup) openLog() (*os.File, error) {
	p := d.a.sys.path(displayLogPath)
	if err := os.MkdirAll(d.a.sys.path("/var/log"), 0o755); err != nil {
		return nil, err
	}
	flags := os.O_WRONLY | os.O_APPEND | os.O_CREATE | syscallNoFollow
	if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() && fi.Size() > displayLogMax {
		flags |= os.O_TRUNC
	}
	return os.OpenFile(p, flags, 0o644)
}

// spawn starts one process as the agent user, in its own session, with
// its output in the log. onExit runs when it exits.
func (d *displaySup) spawn(argv []string, onExit func()) (int, error) {
	u, err := d.a.agentUserInfo()
	if err != nil {
		return 0, err
	}
	logf, err := d.openLog()
	if err != nil {
		return 0, err
	}
	defer logf.Close()
	null, err := os.Open(os.DevNull)
	if err != nil {
		return 0, err
	}
	defer null.Close()
	_, _ = fmt.Fprintf(logf, "%s sandpit-init: starting %s\n", time.Now().UTC().Format(time.RFC3339), argv[0])
	env := []string{
		"PATH=" + defaultPath,
		"HOME=" + u.Home,
		"USER=" + u.Name,
		"LOGNAME=" + u.Name,
		"LANG=C.UTF-8",
		"DISPLAY=" + guestproto.DisplayName,
	}
	lf := logf.Fd()
	attr := &syscall.ProcAttr{
		Dir:   "/",
		Env:   env,
		Files: []uintptr{null.Fd(), lf, lf},
		Sys:   &syscall.SysProcAttr{Setsid: true, Credential: credential(u)},
	}
	name := argv[0]
	pid, err := d.a.reaper.forkExec(d.a.sys.path(argv[0]), argv, attr, func(ws syscall.WaitStatus) {
		d.a.log.printf("display: %s exited with code %d", name, exitCode(ws))
		onExit()
	})
	if err != nil {
		return 0, err
	}
	return pid, nil
}

// agentUserInfo returns the agent user, or root when the sandbox runs the
// agent as root.
func (a *agent) agentUserInfo() (userInfo, error) {
	name := a.cfg.AgentUser
	if name == "" {
		name = "root"
	}
	return a.sys.lookupUser(name)
}

// killAll sends sig to the process group of each display process.
func (d *displaySup) killAll(sig syscall.Signal) {
	d.mu.Lock()
	pids := append([]int(nil), d.pids...)
	if d.wmPid != 0 {
		pids = append(pids, d.wmPid)
	}
	d.mu.Unlock()
	for _, pid := range pids {
		_ = d.a.reaper.signalGroup(pid, sig)
	}
}

func (d *displaySup) isStopping() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.stopping
}

// terminate stops the supervisor and the server. It returns a channel
// that is closed when the supervisor ends.
func (d *displaySup) terminate() <-chan struct{} {
	d.mu.Lock()
	if !d.stopping {
		d.stopping = true
		close(d.stop)
		d.cond.Broadcast()
	}
	d.mu.Unlock()
	return d.done
}

// kill sends SIGKILL to the display processes.
func (d *displaySup) kill() { d.killAll(syscall.SIGKILL) }

// waitState waits until the state is not "starting", or until the
// timeout passes. It returns the state.
func (d *displaySup) waitState(timeout time.Duration) string {
	t := time.AfterFunc(timeout, func() {
		d.mu.Lock()
		d.cond.Broadcast()
		d.mu.Unlock()
	})
	defer t.Stop()
	deadline := time.Now().Add(timeout)
	d.mu.Lock()
	defer d.mu.Unlock()
	for d.state == guestproto.DisplayStarting && !d.stopping && time.Now().Before(deadline) {
		d.cond.Wait()
	}
	return d.state
}

// opDisplayStatus serves guestproto.OpDisplayStatus.
func (a *agent) opDisplayStatus(st net.Conn) {
	d := a.displaySupervisor()
	if d == nil {
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Display: &guestproto.DisplayStatus{State: guestproto.DisplayOff}})
		return
	}
	s := d.status()
	_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Display: &s})
}

// opDisplayConnect serves guestproto.OpDisplayConnect: it connects the
// stream to the VNC server, and copies the bytes in both directions until
// one side ends.
func (a *agent) opDisplayConnect(st net.Conn) {
	d := a.displaySupervisor()
	if d == nil {
		_ = guestproto.WriteJSON(st, errResp("the sandbox has no display"))
		return
	}
	state := d.waitState(displayConnectWait)
	if state != guestproto.DisplayReady {
		s := d.status()
		msg := "the display is not ready (" + s.State + ")"
		if s.Error != "" {
			msg += ": " + s.Error
		}
		_ = guestproto.WriteJSON(st, errResp("%s", msg))
		return
	}
	c, err := net.DialTimeout("tcp", d.addr, 5*time.Second)
	if err != nil {
		_ = guestproto.WriteJSON(st, errResp("cannot connect to the VNC server: %v", err))
		return
	}
	defer c.Close()
	if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
		return
	}
	// The connection ends when the supervisor stops.
	ended := make(chan struct{})
	defer close(ended)
	go func() {
		select {
		case <-d.stop:
			_ = c.Close()
			_ = st.Close()
		case <-ended:
		}
	}()
	errc := make(chan error, 2)
	go func() {
		_, err := io.Copy(c, st)
		errc <- err
	}()
	go func() {
		_, err := io.Copy(st, c)
		errc <- err
	}()
	<-errc
	_ = c.Close()
	_ = st.Close()
	<-errc
}

// cutText cuts s to at most n bytes of valid UTF-8 text.
func cutText(s string, n int) string {
	b := cleanHookOutput([]byte(s), n)
	return string(b)
}
