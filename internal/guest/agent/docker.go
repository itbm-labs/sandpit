package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// dockerScript starts dockerd with socket activation. The shell knows its
// PID, and exec keeps it, so LISTEN_PID is the PID of dockerd.
const dockerScript = `LISTEN_PID=$$ LISTEN_FDS=1 exec dockerd -H fd:// "$@"`

// dockerd starts dockerd on the first connection to the Docker socket.
// sandpit-init makes the listening socket and waits until it is readable.
// It never accepts a connection: dockerd gets the socket as fd 3 and
// accepts the waiting connection.
type dockerd struct {
	a       *agent
	sock    string // real path of the socket
	logPath string // real path of the log
	shell   string
	args    []string
	env     []string
	gid     int // the group of the socket, or -1

	lfd int // the listening socket

	mu       sync.Mutex
	pid      int
	running  bool
	exited   chan struct{}
	stopping bool
	stop     chan struct{}
	loopDone chan struct{}
}

// setupDocker prepares the lazy start of dockerd if Docker is on.
func (a *agent) setupDocker() {
	if !a.cfg.Docker {
		return
	}
	pathEnv := envValue(a.imageEnv, "PATH")
	if _, err := lookPath("dockerd", pathEnv, "/"); err != nil {
		if _, err := lookPath("dockerd", defaultPath, "/"); err != nil {
			a.log.printf("Docker is on, but the template has no dockerd")
			return
		}
	}
	shell := a.sys.path("/bin/sh")
	if isExecutable(shell) != nil {
		a.log.printf("Docker is on, but the template has no /bin/sh to start dockerd")
		return
	}
	root, err := a.sys.lookupUser("root")
	if err != nil {
		root = userInfo{Name: "root", Home: "/root", Shell: "/bin/sh"}
	}
	d := &dockerd{
		a:       a,
		sock:    a.opts.dockerSock,
		logPath: a.opts.dockerLog,
		shell:   shell,
		args:    append([]string{"--iptables=false", "--ip6tables=false"}, a.cfg.DockerArgs...),
		env: buildEnv(envSpec{
			Image:  a.imageEnv,
			User:   root,
			Config: a.cfg.Env,
			CA:     a.caEnv,
		}),
		gid:      a.sys.lookupGroupID("docker"),
		stop:     make(chan struct{}),
		loopDone: make(chan struct{}),
	}
	if err := d.listen(); err != nil {
		a.log.printf("make the Docker socket: %v", err)
		return
	}
	a.docker = d
	go d.loop()
	a.log.printf("dockerd starts on the first use of %s", d.sock)
}

func (d *dockerd) listen() error {
	if err := os.MkdirAll(filepath.Dir(d.sock), 0o755); err != nil {
		return err
	}
	if fi, err := os.Lstat(d.sock); err == nil {
		if fi.IsDir() {
			return fmt.Errorf("%s is a folder", d.sock)
		}
		if err := os.Remove(d.sock); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	fail := func(err error) error {
		_ = unix.Close(fd)
		return err
	}
	if err := unix.Bind(fd, &unix.SockaddrUnix{Name: d.sock}); err != nil {
		return fail(err)
	}
	if err := os.Chmod(d.sock, 0o660); err != nil {
		return fail(err)
	}
	if d.gid >= 0 && os.Geteuid() == 0 {
		if err := os.Lchown(d.sock, 0, d.gid); err != nil {
			return fail(err)
		}
	}
	if err := unix.Listen(fd, 1024); err != nil {
		return fail(err)
	}
	d.lfd = fd
	return nil
}

func (d *dockerd) loop() {
	defer close(d.loopDone)
	defer recoverLog(d.a.log, "dockerd supervisor")
	backoff := time.Second
	for {
		if !d.waitClient() {
			return
		}
		started := time.Now()
		exited, err := d.start()
		if err != nil {
			d.a.log.printf("start dockerd: %v", err)
		} else {
			select {
			case <-exited:
			case <-d.stop:
				return
			}
		}
		if d.isStopping() {
			return
		}
		if time.Since(started) > 30*time.Second {
			backoff = time.Second
		}
		select {
		case <-d.stop:
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

// waitClient waits until a client connects to the socket. It returns false
// when sandpit-init stops.
func (d *dockerd) waitClient() bool {
	for {
		select {
		case <-d.stop:
			return false
		default:
		}
		fds := []unix.PollFd{{Fd: int32(d.lfd), Events: unix.POLLIN}}
		n, err := unix.Poll(fds, 500)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			d.a.log.printf("poll the Docker socket: %v", err)
			select {
			case <-d.stop:
				return false
			case <-time.After(time.Second):
			}
			continue
		}
		if n > 0 && fds[0].Revents&unix.POLLIN != 0 {
			return true
		}
	}
}

func (d *dockerd) start() (<-chan struct{}, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopping {
		return nil, errors.New("sandpit-init stops")
	}
	if err := os.MkdirAll(filepath.Dir(d.logPath), 0o755); err != nil {
		return nil, err
	}
	logf, err := os.OpenFile(d.logPath, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o640)
	if err != nil {
		return nil, err
	}
	defer logf.Close()
	null, err := os.Open(os.DevNull)
	if err != nil {
		return nil, err
	}
	defer null.Close()
	_, _ = fmt.Fprintf(logf, "%s sandpit-init: starting dockerd\n", time.Now().UTC().Format(time.RFC3339))
	argv := append([]string{"/bin/sh", "-c", dockerScript, "--"}, d.args...)
	exited := make(chan struct{})
	lf := logf.Fd()
	attr := &syscall.ProcAttr{
		Dir:   "/",
		Env:   d.env,
		Files: []uintptr{null.Fd(), lf, lf, uintptr(d.lfd)},
		Sys:   &syscall.SysProcAttr{Setsid: true},
	}
	pid, err := d.a.reaper.forkExec(d.shell, argv, attr, func(ws syscall.WaitStatus) {
		d.mu.Lock()
		d.running = false
		d.mu.Unlock()
		d.a.log.printf("dockerd (pid %d) exited with code %d", d.pidOf(), exitCode(ws))
		close(exited)
	})
	if err != nil {
		return nil, err
	}
	d.pid, d.running, d.exited = pid, true, exited
	d.a.log.printf("a client uses the Docker socket: started dockerd, pid %d", pid)
	return exited, nil
}

func (d *dockerd) pidOf() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.pid
}

func (d *dockerd) isStopping() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.stopping
}

// terminate stops the supervisor and sends SIGTERM to dockerd. It returns
// a channel that is closed when dockerd exits, or nil if it does not run.
func (d *dockerd) terminate() <-chan struct{} {
	d.mu.Lock()
	if !d.stopping {
		d.stopping = true
		close(d.stop)
	}
	running, pid, exited := d.running, d.pid, d.exited
	d.mu.Unlock()
	if !running {
		return nil
	}
	_ = d.a.reaper.signalPID(pid, syscall.SIGTERM)
	return exited
}

// kill sends SIGKILL to the process group of dockerd if it still runs.
func (d *dockerd) kill() {
	d.mu.Lock()
	running, pid := d.running, d.pid
	d.mu.Unlock()
	if running {
		_ = d.a.reaper.signalGroup(pid, syscall.SIGKILL)
	}
}
