//go:build linux

package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm/sandpit/internal/gateway/netconf"
	"github.com/itbm/sandpit/internal/guestproto"
)

// dockerScript starts dockerd with socket activation. The shell knows its
// PID, and exec keeps it, so LISTEN_PID is the PID of dockerd.
const dockerScript = `LISTEN_PID=$$ LISTEN_FDS=1 exec dockerd -H fd:// "$@"`

// Guest paths and limits of the Docker set-up.
const (
	// dockerBinDir holds links with the names of the iptables programs to
	// the legacy iptables programs. It comes first in the PATH of dockerd.
	// It is on the sandbox disk. It is not in /run/sandpit, because that
	// folder is a host folder that the guest can write.
	dockerBinDir = "/var/lib/sandpit/docker-bin"
	// ipForwardPath is the switch for IP forwarding.
	ipForwardPath = "/proc/sys/net/ipv4/ip_forward"
	// dockerToolTimeout limits one run of an iptables program. The Docker
	// step runs before the agent listens, and the backend waits only a
	// limited time for the first answer.
	dockerToolTimeout = 10 * time.Second
	// maxStateDepth limits the folder depth of the clean-up of the old
	// Docker state.
	maxStateDepth = 32
)

// legacyTools are the programs that dockerd runs by name, each with its
// legacy program. The netstack of gVisor has the legacy iptables interface
// but no nftables. With the nftables programs, the DNS server of dockerd
// for a user-defined network (for example of a Compose project) cannot
// start, so service names do not resolve.
var legacyTools = []struct{ name, legacy string }{
	{"iptables", "iptables-legacy"},
	{"iptables-save", "iptables-legacy-save"},
	{"iptables-restore", "iptables-legacy-restore"},
	{"ip6tables", "ip6tables-legacy"},
	{"ip6tables-save", "ip6tables-legacy-save"},
	{"ip6tables-restore", "ip6tables-legacy-restore"},
}

// dockerStateNames are the pid file and the state folders that dockerd and
// containerd keep in /run (and in /var/run, when it is not a link).
var dockerStateNames = []string{"docker.pid", "docker", "containerd"}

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
	// binDir is a guest folder that comes first in the PATH of dockerd,
	// or "".
	binDir string
	// env is the environment of dockerd. Only the loop sets and reads it.
	env []string
	gid int // the group of the socket, or -1

	lfd int // the listening socket

	mu       sync.Mutex
	pid      int
	running  bool
	exited   chan struct{}
	stopping bool
	stop     chan struct{}
	loopDone chan struct{}
}

// setupDocker prepares Docker if it is on. sandpit-init runs it before it
// listens, so that each hello and health answer has its result in
// Response.Limited. It removes the state of a dockerd of an earlier boot,
// prepares the network of the Docker containers, and makes the socket for
// the lazy start of dockerd. The dockerd arguments come only from
// Config.DockerArgs: the backend sets them.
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
	a.cleanDockerState()
	d := &dockerd{
		a:        a,
		sock:     a.opts.dockerSock,
		logPath:  a.opts.dockerLog,
		shell:    shell,
		args:     slices.Clone(a.cfg.DockerArgs),
		binDir:   a.prepareDockerNetwork(),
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

// cleanDockerState removes the pid file and the state folders of a dockerd
// and a containerd of an earlier boot. In gVisor, /run is on the sandbox
// disk: a stale /var/run/docker.pid stops the next dockerd, and stale
// containerd state can make containerd hang. The clean-up works in an
// os.Root of the guest root. It does not follow symbolic links, and it
// does not go into a mount point or remove it.
func (a *agent) cleanDockerState() {
	root, err := os.OpenRoot(a.sys.path("/"))
	if err != nil {
		a.log.printf("remove the old Docker state: %v", err)
		return
	}
	defer root.Close()
	c := stateCleaner{root: root, sys: a.sys, mounts: a.sys.mountPoints()}
	for _, dir := range []string{"run", "var/run"} {
		fi, err := realDir(root, dir)
		if err != nil {
			continue // for example /var/run, a link to /run
		}
		for _, name := range dockerStateNames {
			c.remove(dir+"/"+name, statDev(fi), 0)
		}
	}
	if c.removed > 0 {
		a.log.printf("removed %d files and folders of an old dockerd and containerd", c.removed)
	}
	if c.kept > 0 {
		a.log.printf("kept %d mount points or entries in the old Docker state", c.kept)
	}
}

// stateCleaner removes the old Docker state.
type stateCleaner struct {
	root   *os.Root
	sys    sysRoot
	mounts map[string]bool // real paths
	// removed and kept count the entries.
	removed, kept int
}

// remove removes the entry rel of the root and, for a folder, its
// contents. parentDev is the device of the parent folder. A mount point
// stays: an entry in the mount table, or one on another device.
func (c *stateCleaner) remove(rel string, parentDev uint64, depth int) {
	fi, err := c.root.Lstat(rel)
	if err != nil {
		return
	}
	if c.mounts[c.sys.path("/"+rel)] || statDev(fi) != parentDev {
		c.kept++
		return
	}
	if fi.IsDir() {
		if depth >= maxStateDepth {
			c.kept++
			return
		}
		f, err := c.root.Open(rel)
		if err != nil {
			c.kept++
			return
		}
		names, _ := f.Readdirnames(-1)
		f.Close()
		for _, n := range names {
			c.remove(rel+"/"+n, statDev(fi), depth+1)
		}
	}
	if err := c.root.Remove(rel); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			c.kept++
		}
		return
	}
	c.removed++
}

// statDev returns the device of a file.
func statDev(fi fs.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Dev) // the type differs between architectures
	}
	return 0
}

// realDir checks that each part of the path rel of root is a folder and
// not a symbolic link. It returns the information of the last part.
func realDir(root *os.Root, rel string) (fs.FileInfo, error) {
	var fi fs.FileInfo
	p := ""
	for part := range strings.SplitSeq(rel, "/") {
		p = path.Join(p, part)
		var err error
		if fi, err = root.Lstat(p); err != nil {
			return nil, err
		}
		if !fi.IsDir() {
			return nil, fmt.Errorf("/%s is not a folder", p)
		}
	}
	return fi, nil
}

// mkdirReal makes the folder rel of root and its parents, with mode 0755.
// Each part of the path must be a folder and not a symbolic link.
func mkdirReal(root *os.Root, rel string) error {
	p := ""
	for part := range strings.SplitSeq(rel, "/") {
		p = path.Join(p, part)
		fi, err := root.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			if err = root.Mkdir(p, 0o755); err == nil || errors.Is(err, fs.ErrExist) {
				fi, err = root.Lstat(p)
			}
		}
		if err != nil {
			return err
		}
		if !fi.IsDir() {
			return fmt.Errorf("/%s is not a folder", p)
		}
	}
	return nil
}

// prepareDockerNetwork prepares the network of the Docker containers when
// the backend asks for it with Config.DockerSNAT and
// Config.DockerLegacyIPTables. It returns the folder of the legacy
// iptables links for the PATH of dockerd, or "". When the template has no
// iptables-legacy, or when a step fails, LimitedDockerNetwork goes into the
// limited features: containers on a Docker bridge network do not work
// fully. Containers with the host network still work.
func (a *agent) prepareDockerNetwork() string {
	if !a.cfg.DockerSNAT && !a.cfg.DockerLegacyIPTables {
		return ""
	}
	ipt := a.findTool("iptables-legacy")
	if ipt == "" {
		a.log.printf("the template has no iptables-legacy: containers on a Docker bridge network cannot connect out of the sandbox, " +
			"and the names of Compose services do not resolve; containers with --network=host still work")
		a.limited.add(guestproto.LimitedDockerNetwork)
		return ""
	}
	ok := true
	if a.cfg.DockerSNAT {
		if err := a.dockerSNAT(ipt); err != nil {
			a.log.printf("add the source NAT rule for the Docker networks: %v", err)
			ok = false
		}
	}
	binDir := ""
	if a.cfg.DockerLegacyIPTables {
		if n, err := a.linkLegacyTools(); err != nil {
			a.log.printf("make the legacy iptables links in %s: %v", dockerBinDir, err)
			ok = false
		} else {
			binDir = dockerBinDir
			a.log.printf("dockerd uses the legacy iptables programs (%d links in %s)", n, dockerBinDir)
		}
	}
	if !ok {
		a.limited.add(guestproto.LimitedDockerNetwork)
	}
	return binDir
}

// findTool returns the guest path of the program name of the template, or
// "". It looks in the standard system folders, then (only in the guest) in
// the PATH of the image. A test root has only its own system folders, so
// that a test never runs a program of the host.
func (a *agent) findTool(name string) string {
	if p := a.sys.findExecutable(name); p != "" {
		return p
	}
	if a.sys == "" || a.sys == "/" {
		if p, err := lookPath(name, envValue(a.imageEnv, "PATH"), "/"); err == nil {
			return p
		}
	}
	return ""
}

// dockerSNAT turns on IP forwarding, then adds a source NAT rule for TCP
// and one for UDP. Traffic from a Docker network then leaves the guest
// with the guest address, which is the only source address that the
// helper accepts. The policy and the policy log apply to it as to all
// other traffic of the sandbox.
func (a *agent) dockerSNAT(ipt string) error {
	if err := a.writeSysctl(ipForwardPath, "1\n"); err != nil {
		return fmt.Errorf("turn on IP forwarding: %w", err)
	}
	for _, proto := range []string{"tcp", "udp"} {
		if err := a.runDockerTool(ipt, snatArgs(proto)...); err != nil {
			return err
		}
	}
	return nil
}

// snatArgs returns the iptables arguments of the source NAT rule for the
// protocol proto.
func snatArgs(proto string) []string {
	return []string{"-t", "nat", "-A", "POSTROUTING", "-o", netconf.GuestInterface, "-p", proto,
		"-j", "SNAT", "--to-source", netconf.GuestIP.String()}
}

// writeSysctl writes v to the kernel setting at the guest path p.
func (a *agent) writeSysctl(p, v string) error {
	f, err := os.OpenFile(a.sys.path(p), os.O_WRONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	_, werr := f.WriteString(v)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

// runDockerTool runs a program of the template with argv and no shell.
func (a *agent) runDockerTool(guestPath string, args ...string) error {
	env := []string{"PATH=" + defaultPath, "HOME=/root", "LANG=C.UTF-8"}
	name := path.Base(guestPath)
	out, code, err := a.runCommand(dockerToolTimeout, env, a.sys.path(guestPath), args...)
	if err != nil {
		return fmt.Errorf("run %s: %w", name, err)
	}
	if code != 0 {
		return fmt.Errorf("%s %s exited with code %d: %s", name, strings.Join(args, " "), code, lastLine(out))
	}
	return nil
}

// linkLegacyTools makes a link in dockerBinDir for each program of
// legacyTools whose legacy program the template has. It removes the other
// names. It works in an os.Root of the guest root, and refuses a symbolic
// link or a file in the path of the folder. It returns the number of
// links.
func (a *agent) linkLegacyTools() (int, error) {
	root, err := os.OpenRoot(a.sys.path("/"))
	if err != nil {
		return 0, err
	}
	defer root.Close()
	rel := strings.TrimPrefix(dockerBinDir, "/")
	if err := mkdirReal(root, rel); err != nil {
		return 0, err
	}
	bin, err := root.OpenRoot(rel)
	if err != nil {
		return 0, err
	}
	defer bin.Close()
	n := 0
	for _, t := range legacyTools {
		if err := bin.Remove(t.name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return n, err
		}
		target := a.findTool(t.legacy)
		if target == "" {
			continue
		}
		if err := bin.Symlink(target, t.name); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// makeEnv returns the environment of dockerd: the environment of root,
// with binDir first in PATH. It needs the CA variables of the boot steps,
// so the loop calls it after the boot steps.
func (d *dockerd) makeEnv() []string {
	root, err := d.a.sys.lookupUser("root")
	if err != nil {
		root = userInfo{Name: "root", Home: "/root", Shell: "/bin/sh"}
	}
	env := buildEnv(envSpec{
		Image:  d.a.imageEnv,
		User:   root,
		Config: d.a.cfg.Env,
		CA:     d.a.caEnv,
	})
	if d.binDir != "" {
		env = withPathFirst(env, d.binDir)
	}
	return env
}

// withPathFirst returns env with dir as the first folder of PATH.
func withPathFirst(env []string, dir string) []string {
	out := slices.Clone(env)
	for i, kv := range out {
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			out[i] = "PATH=" + dir + ":" + v
			return out
		}
	}
	return append(out, "PATH="+dir+":"+defaultPath)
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
	// A client can connect before the boot steps end. It waits in the
	// queue of the socket.
	select {
	case <-d.a.ready:
	case <-d.stop:
		return
	}
	d.env = d.makeEnv()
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
