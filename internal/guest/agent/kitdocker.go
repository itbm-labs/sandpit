//go:build linux

package agent

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The Docker Engine of dockerd@1 (guestproto.KitConfig.Dockerd).
//
// A kit sandbox gets the Docker Engine only from dockerd@1. setupDocker
// calls setupKitDocker in place of the socket activation of a sandbox
// without kits:
//
//   - Without Config.Kit.Dockerd, sandpit-init starts no engine, also
//     when the image has dockerd.
//   - With it, the Docker step of the boot removes the state of an
//     earlier engine, writes the hosts.toml file of the registry mirror,
//     and prepares the network of the containers, as for a sandbox
//     without kits. It does not make the Docker socket: the engine makes
//     /var/run/docker.sock itself.
//   - With AutoStart, the kit step "dockerd" of kit.start starts the
//     engine, before the confinement of the workload and before the
//     startup hooks. It runs the dockerd that the PATH of the image finds,
//     as root and with no argument, so that the engine reads the
//     /etc/docker/daemon.json of the image. The legacy iptables links
//     come first in the PATH of dockerd (prepareDockerNetwork). The step
//     waits until GET /_ping on /var/run/docker.sock answers with the
//     status 200, for at most KitDockerd.WaitSec. Then it makes the
//     socket usable by the user of the workload (shareSocket). When the
//     engine does not answer in time, the step fails with
//     guestproto.KitDockerdNoAnswer, and the daemon names the time limit.
//   - Without AutoStart, sandpit-init never starts the engine. The kits
//     start it, for example from a startup hook.
//
// dockerd is not a process of the workload. sandpit-init starts it
// outside the confinement of the workload, as the engine of a sandbox
// without kits. A supervisor starts it again when it stops, with a
// back-off, and makes the socket usable again after each new start. A
// shutdown stops it as for a sandbox without kits (dockerd.terminate).
//
// The output of dockerd goes to its log in the guest
// (/var/log/sandpit-dockerd.log). No log line of sandpit-init holds it.

func init() {
	registerFeature(guestproto.FeatureKitDockerd)
	registerKitStep("dockerd", func(a *agent, kc *guestproto.KitConfig) error {
		return a.startKitDockerd(kc.Dockerd)
	})
}

// Limits of the engine of dockerd@1.
const (
	// kitPingTimeout limits one GET /_ping.
	kitPingTimeout = 2 * time.Second
	// kitPingFast is the interval between two pings in the first
	// kitPingFastFor after a start of dockerd. Then the interval is
	// kitPingSlow.
	kitPingFast    = 200 * time.Millisecond
	kitPingFastFor = 30 * time.Second
	kitPingSlow    = time.Second
	// maxPingResponse is the most that sandpit-init reads of an answer of
	// the engine, with its header.
	maxPingResponse = 64 << 10
	// kitEngineMaxBackoff is the longest wait before a new start of a
	// dockerd that stopped.
	kitEngineMaxBackoff = 30 * time.Second
	// kitEngineStable is how long dockerd must run so that the back-off
	// starts again at one second.
	kitEngineStable = 30 * time.Second
)

// kitEngine is the engine of dockerd@1 for one boot. Its dockerd keeps the
// process state that a shutdown uses.
type kitEngine struct {
	d *dockerd
	// prog is the guest path of dockerd. Only start sets it, before the
	// supervisor starts.
	prog string
	// started tells that the supervisor runs. kit.start holds a.kit.mu, so
	// only one start reads and sets it at a time.
	started bool
	// ready is closed when the engine answers GET /_ping for the first
	// time in this boot.
	ready     chan struct{}
	readyOnce sync.Once
}

// setupKitDocker is the Docker step of the boot of a kit sandbox with
// Docker on (see the top of the file).
func (a *agent) setupKitDocker() {
	kd := a.cfg.Kit.Dockerd
	if kd == nil {
		a.log.printf("the kits do not ask for dockerd@1, so sandpit-init starts no Docker Engine")
		return
	}
	a.cleanDockerState()
	if args := a.configureMirror(nil); len(args) > 0 {
		a.log.printf("dockerd@1: dockerd gets no argument, so the registry mirror applies only through %s/%s",
			mirrorHostsDir, mirrorHostsName)
	}
	binDir := a.prepareDockerPrograms()
	if !kd.AutoStart {
		a.log.printf("dockerd@1 does not start the Docker Engine (autoStart is false); the kits start it")
		return
	}
	d := &dockerd{
		a:        a,
		sock:     a.opts.dockerSock,
		logPath:  a.opts.dockerLog,
		binDir:   binDir,
		lfd:      -1,
		gid:      -1,
		stop:     make(chan struct{}),
		loopDone: make(chan struct{}),
	}
	d.kit = &kitEngine{d: d, ready: make(chan struct{})}
	a.setDockerSup(d)
	a.log.printf("dockerd@1: the Docker Engine starts at kit.start")
}

// startKitDockerd is the kit step "dockerd": it starts the engine of
// dockerd@1 when AutoStart is set, and waits for its first answer.
func (a *agent) startKitDockerd(kd *guestproto.KitDockerd) error {
	if kd == nil || !kd.AutoStart {
		return nil
	}
	d := a.dockerSup()
	if d == nil || d.kit == nil {
		return errors.New("dockerd@1: the sandbox has no Docker support")
	}
	return d.kit.start(time.Duration(kd.WaitSec) * time.Second)
}

// start starts the supervisor once in each boot, and waits until the
// engine answers GET /_ping, for at most wait. A second call (a kit.start
// after a failed one) only waits.
func (k *kitEngine) start(wait time.Duration) error {
	d := k.d
	if !k.started {
		prog, err := lookPath("dockerd", envValue(d.a.imageEnv, "PATH"), "/")
		if err != nil {
			return errors.New("dockerd@1: " + guestproto.KitDockerdNoProgram)
		}
		k.prog = prog
		d.env = d.makeEnv()
		k.started = true
		go k.loop()
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-k.ready:
		return nil
	case <-timer.C:
		d.a.log.printf("dockerd@1: the Docker Engine did not answer GET /_ping on %s in %v", d.sock, wait)
		return errors.New(guestproto.KitDockerdNoAnswer)
	case <-d.stop:
		return errors.New("dockerd@1: sandpit-init stops")
	}
}

// loop is the supervisor: it starts dockerd, waits for its first answer,
// makes the socket usable, and starts dockerd again when it stops.
func (k *kitEngine) loop() {
	d := k.d
	defer close(d.loopDone)
	defer recoverLog(d.a.log, "dockerd@1 supervisor")
	backoff := time.Second
	for {
		started := time.Now()
		exited, err := k.startProcess()
		if err != nil {
			d.a.log.printf("dockerd@1: start dockerd: %v", err)
		} else {
			if k.waitAnswer(exited) {
				k.answered()
			}
			select {
			case <-exited:
			case <-d.stop:
				return
			}
		}
		if d.isStopping() {
			return
		}
		if time.Since(started) > kitEngineStable {
			backoff = time.Second
		}
		select {
		case <-d.stop:
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, kitEngineMaxBackoff)
	}
}

// startProcess starts dockerd with no argument. Its output goes to the
// log of dockerd.
func (k *kitEngine) startProcess() (<-chan struct{}, error) {
	d := k.d
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopping {
		return nil, errors.New("sandpit-init stops")
	}
	if err := os.MkdirAll(filepath.Dir(d.logPath), 0o755); err != nil {
		return nil, err
	}
	logf, err := os.OpenFile(d.logPath, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o640)
	if err != nil {
		return nil, err
	}
	defer logf.Close()
	null, err := os.Open(os.DevNull)
	if err != nil {
		return nil, err
	}
	defer null.Close()
	_, _ = fmt.Fprintf(logf, "%s sandpit-init: starting dockerd for dockerd@1\n", time.Now().UTC().Format(time.RFC3339))
	exited := make(chan struct{})
	lf := logf.Fd()
	attr := &syscall.ProcAttr{
		Dir:   "/",
		Env:   d.env,
		Files: []uintptr{null.Fd(), lf, lf},
		Sys:   &syscall.SysProcAttr{Setsid: true},
	}
	pid, err := d.a.reaper.forkExec(k.prog, []string{"dockerd"}, attr, func(ws syscall.WaitStatus) {
		d.mu.Lock()
		d.running = false
		d.mu.Unlock()
		d.a.log.printf("dockerd@1: dockerd (pid %d) exited with code %d", d.pidOf(), exitCode(ws))
		close(exited)
	})
	if err != nil {
		return nil, err
	}
	d.pid, d.running, d.exited = pid, true, exited
	d.a.log.printf("dockerd@1: started dockerd, pid %d", pid)
	return exited, nil
}

// waitAnswer pings the engine until it answers, dockerd exits or
// sandpit-init stops. It tells if the engine answered.
func (k *kitEngine) waitAnswer(exited <-chan struct{}) bool {
	start := time.Now()
	for {
		if pingEngine(k.d.sock) {
			return true
		}
		interval := kitPingFast
		if time.Since(start) > kitPingFastFor {
			interval = kitPingSlow
		}
		select {
		case <-exited:
			return false
		case <-k.d.stop:
			return false
		case <-time.After(interval):
		}
	}
}

// answered makes the socket usable by the user of the workload, and
// tells start that the engine answered.
func (k *kitEngine) answered() {
	a := k.d.a
	if u, err := a.workloadUser(); err != nil {
		a.log.printf("dockerd@1: find the user of the workload: %v; the Docker socket keeps its owner and mode", err)
	} else if changed, err := shareSocket(k.d.sock, u); err != nil {
		a.log.printf("dockerd@1: make the Docker socket usable by the user of the workload: %v", err)
	} else if changed {
		a.log.printf("dockerd@1: the Docker socket has the group %d and the mode 0660 for the user of the workload", u.GID)
	}
	k.readyOnce.Do(func() {
		a.log.printf("dockerd@1: the Docker Engine answers")
		close(k.ready)
	})
}

// pingEngine sends GET /_ping to the engine on the Unix socket sock. It
// tells if the answer has the status 200.
func pingEngine(sock string) bool {
	_, ok := engineGet(sock, "/_ping")
	return ok
}

// engineGet sends a GET request for path to the engine on the Unix socket
// sock. It returns the body, and tells if the answer has the status 200. It
// reads at most maxPingResponse bytes.
func engineGet(sock, path string) ([]byte, bool) {
	c, err := net.DialTimeout("unix", sock, kitPingTimeout)
	if err != nil {
		return nil, false
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(kitPingTimeout)); err != nil {
		return nil, false
	}
	if _, err := io.WriteString(c, "GET "+path+" HTTP/1.1\r\nHost: docker\r\nUser-Agent: sandpit-init\r\nConnection: close\r\n\r\n"); err != nil {
		return nil, false
	}
	resp, err := http.ReadResponse(bufio.NewReader(io.LimitReader(c, maxPingResponse)), nil)
	if err != nil {
		return nil, false
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return body, err == nil && resp.StatusCode == http.StatusOK
}

// shareSocket makes the socket p usable by the user u: when u cannot read
// and write it, the socket gets the primary group of u and the mode 0660.
// The owner stays. It does not follow a symbolic link at p, and it changes
// only a socket. It tells if it changed the socket.
func shareSocket(p string, u userInfo) (bool, error) {
	fd, err := unix.Open(p, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return false, err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return false, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFSOCK {
		return false, errors.New("it is not a socket")
	}
	if socketUsableBy(st, u) {
		return false, nil
	}
	if err := unix.Fchownat(fd, "", int(st.Uid), u.GID, unix.AT_EMPTY_PATH); err != nil {
		return false, fmt.Errorf("change the group: %w", err)
	}
	// Linux has no chmod for a file descriptor of O_PATH, and no lchmod.
	// The link in /proc/self/fd names the same socket.
	if err := unix.Chmod("/proc/self/fd/"+strconv.Itoa(fd), 0o660); err != nil {
		return false, fmt.Errorf("change the mode: %w", err)
	}
	return true, nil
}

// socketUsableBy tells if the user u can read and write the file of st.
func socketUsableBy(st unix.Stat_t, u userInfo) bool {
	const rw = 0o6
	perm := st.Mode & 0o777
	switch {
	case u.UID == 0:
		return true
	case int(st.Uid) == u.UID:
		return perm>>6&rw == rw
	case int(st.Gid) == u.GID || slices.Contains(u.Groups, st.Gid):
		return perm>>3&rw == rw
	default:
		return perm&rw == rw
	}
}
