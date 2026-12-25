//go:build linux

package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/guest/runcwrap"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// dockerScript starts dockerd with socket activation. The shell knows its
// PID, and exec keeps it, so LISTEN_PID is the PID of dockerd.
const dockerScript = `LISTEN_PID=$$ LISTEN_FDS=1 exec dockerd -H fd:// "$@"`

// Guest paths and limits of the Docker set-up.
const (
	// dockerBinDir holds links with the names of the iptables programs to
	// the legacy iptables programs, and the link "runc" to sandpit-init
	// (package runcwrap). It comes first in the PATH of dockerd. It is on
	// the sandbox disk.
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

	lfd int // the listening socket, or -1 for dockerd@1
	// kit is the engine of dockerd@1 (kitdocker.go), or nil.
	kit *kitEngine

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
// prepares the network of the Docker containers, sets up the registry
// mirror, and makes the socket for the lazy start of dockerd. The dockerd
// arguments come from Config.DockerArgs, which the backend sets, and from
// the mirror step (see configureMirror).
func (a *agent) setupDocker() {
	if !a.cfg.Docker {
		return
	}
	if a.cfg.Kit != nil {
		// A kit sandbox gets the Docker Engine only from dockerd@1.
		a.setupKitDocker()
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
	args := slices.Clone(a.cfg.DockerArgs)
	args = append(args, a.configureMirror(args)...)
	d := &dockerd{
		a:        a,
		sock:     a.opts.dockerSock,
		logPath:  a.opts.dockerLog,
		shell:    shell,
		args:     args,
		binDir:   a.prepareDockerPrograms(),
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

// Guest paths and limits of the registry mirror set-up.
const (
	// mirrorHostsDir holds the registry host configuration of Docker Engine
	// (containerd image store) for all registries.
	mirrorHostsDir = "/etc/docker/certs.d/_default"
	// mirrorHostsName is the name of the host configuration file.
	mirrorHostsName = "hosts.toml"
	// mirrorMarker is the first line of a hosts.toml file that sandpit-init
	// wrote. The agent changes or removes only a file with this line.
	// Template save removes it too.
	mirrorMarker = "# written by sandpit-init"
	// mirrorTemp is the name of the temporary file of a hosts.toml write.
	mirrorTemp = ".hosts.toml.sandpit-tmp"
	// dockerConfigFile is the default configuration file of dockerd.
	dockerConfigFile = "/etc/docker/daemon.json"
	// maxDockerConfig is the largest dockerd configuration file that the
	// agent reads.
	maxDockerConfig = 1 << 20
	// maxHostsFile is the most that the agent reads of a hosts.toml file.
	maxHostsFile = 64 << 10
)

// configureMirror sets up the registry mirror of the gateway for dockerd,
// when Config.RegistryMirror is set. args are the dockerd arguments of the
// backend. It returns the dockerd arguments to add:
//
//   - It writes mirrorHostsDir/hosts.toml with mirrorMarker as its first
//     line. With the containerd image store, Docker Engine then sends the
//     pulls of all registries to the mirror first, and pulls from the
//     registry itself when the mirror does not have an image. It keeps a
//     hosts.toml without the marker: the template set it up itself.
//   - It adds --registry-mirror (for Docker Hub with the classic image
//     store) and --insecure-registry (the mirror uses plain HTTP on the
//     private link), unless the dockerd configuration file sets
//     registry-mirrors or insecure-registries. dockerd refuses to start
//     when a flag and the file set the same option.
//
// With no mirror, it removes a hosts.toml with the marker of an earlier
// boot. All work goes through an os.Root of the guest root, and it never
// writes through a symbolic link.
func (a *agent) configureMirror(args []string) []string {
	root, err := os.OpenRoot(a.sys.path("/"))
	if err != nil {
		a.log.printf("set up the registry mirror: %v", err)
		return nil
	}
	defer root.Close()
	if a.cfg.RegistryMirror == "" {
		a.removeMirrorHosts(root)
		return nil
	}
	u, err := parseMirrorURL(a.cfg.RegistryMirror)
	if err != nil {
		a.log.printf("the registry mirror is off: %v", err)
		a.removeMirrorHosts(root)
		return nil
	}
	a.writeMirrorHosts(root, u)
	cfgPath := dockerConfigPath(args)
	keys, err := dockerConfigKeys(root, cfgPath)
	if err != nil {
		a.log.printf("read %s: %v; dockerd gets no registry mirror flags", cfgPath, err)
		return nil
	}
	var add []string
	if flag := "--registry-mirror=" + u.String(); keys["registry-mirrors"] {
		a.log.printf("%s sets registry-mirrors, so dockerd gets no --registry-mirror flag", cfgPath)
	} else if !slices.Contains(args, flag) {
		add = append(add, flag)
	}
	if u.Scheme == "http" {
		if flag := "--insecure-registry=" + u.Host; keys["insecure-registries"] {
			a.log.printf("%s sets insecure-registries, so dockerd gets no --insecure-registry flag; "+
				"add %s to it for pulls through the registry mirror", cfgPath, u.Host)
		} else if !slices.Contains(args, flag) {
			add = append(add, flag)
		}
	}
	return add
}

// parseMirrorURL checks the URL of the registry mirror. It must be an http
// or https URL with a host name in lower case, an optional port, and no
// path, user, query or fragment. Thus it is safe in a TOML key and in a
// dockerd flag.
func parseMirrorURL(s string) (*url.URL, error) {
	u, err := url.Parse(s)
	if err != nil {
		return nil, errors.New("the mirror URL is not valid")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("the mirror URL must use http or https")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("the mirror URL must have only a scheme, a host and a port")
	}
	host, port := u.Hostname(), u.Port()
	hostPort := host
	if port != "" {
		hostPort += ":" + port
	}
	if host == "" || len(host) > 253 || u.Host != hostPort {
		return nil, errors.New("the mirror URL has no valid host")
	}
	for _, c := range host {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '.' && c != '-' {
			return nil, errors.New("the mirror URL has no valid host")
		}
	}
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return nil, errors.New("the mirror URL has no valid port")
		}
	}
	return &url.URL{Scheme: u.Scheme, Host: u.Host}, nil
}

// mirrorHostsTOML returns the hosts.toml file for the mirror at u.
func mirrorHostsTOML(u *url.URL) []byte {
	return []byte(mirrorMarker + "\n" +
		"# Docker Engine sends image pulls for all registries to the Sandpit\n" +
		"# registry mirror first. When the mirror does not have an image, Docker\n" +
		"# Engine pulls it from the registry itself.\n" +
		"[host.\"" + u.Scheme + "://" + u.Host + "\"]\n" +
		"  capabilities = [\"pull\", \"resolve\"]\n")
}

// mirrorHostsState is the state of an existing hosts.toml file.
type mirrorHostsState int

const (
	hostsAbsent  mirrorHostsState = iota // no file
	hostsMarked                          // a regular file that starts with mirrorMarker
	hostsForeign                         // any other file, folder or link
)

// readMirrorHosts returns the state and the content of the hosts.toml file
// in dir. It does not follow a symbolic link.
func readMirrorHosts(dir *os.Root) (mirrorHostsState, []byte) {
	fi, err := dir.Lstat(mirrorHostsName)
	if errors.Is(err, fs.ErrNotExist) {
		return hostsAbsent, nil
	}
	if err != nil || !fi.Mode().IsRegular() {
		return hostsForeign, nil
	}
	f, err := dir.OpenFile(mirrorHostsName, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return hostsForeign, nil
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxHostsFile+1))
	if err != nil || len(data) > maxHostsFile || !bytes.HasPrefix(data, []byte(mirrorMarker+"\n")) {
		return hostsForeign, nil
	}
	return hostsMarked, data
}

// writeMirrorHosts writes the hosts.toml file of the mirror at u. It keeps
// a file without the marker.
func (a *agent) writeMirrorHosts(root *os.Root, u *url.URL) {
	where := mirrorHostsDir + "/" + mirrorHostsName
	rel := strings.TrimPrefix(mirrorHostsDir, "/")
	if err := mkdirReal(root, rel); err != nil {
		a.log.printf("write %s: %v; Docker Engine uses the registry mirror only for Docker Hub", where, err)
		return
	}
	dir, err := root.OpenRoot(rel)
	if err != nil {
		a.log.printf("write %s: %v; Docker Engine uses the registry mirror only for Docker Hub", where, err)
		return
	}
	defer dir.Close()
	want := mirrorHostsTOML(u)
	switch state, data := readMirrorHosts(dir); {
	case state == hostsForeign:
		a.log.printf("kept %s of the template: it does not start with %q, so Docker Engine uses the registry mirror only for Docker Hub", where, mirrorMarker)
		return
	case state == hostsMarked && bytes.Equal(data, want):
		return
	}
	if err := replaceFile(dir, mirrorHostsName, want); err != nil {
		a.log.printf("write %s: %v; Docker Engine uses the registry mirror only for Docker Hub", where, err)
		return
	}
	a.log.printf("Docker Engine sends image pulls to the registry mirror %s (%s)", u.Host, where)
}

// removeMirrorHosts removes a hosts.toml file with the marker, when the
// mirror is off. It keeps all other files.
func (a *agent) removeMirrorHosts(root *os.Root) {
	rel := strings.TrimPrefix(mirrorHostsDir, "/")
	if _, err := realDir(root, rel); err != nil {
		return
	}
	dir, err := root.OpenRoot(rel)
	if err != nil {
		return
	}
	defer dir.Close()
	if state, _ := readMirrorHosts(dir); state != hostsMarked {
		return
	}
	if err := dir.Remove(mirrorHostsName); err != nil && !errors.Is(err, fs.ErrNotExist) {
		a.log.printf("remove %s/%s: %v", mirrorHostsDir, mirrorHostsName, err)
		return
	}
	a.log.printf("the registry mirror is off: removed %s/%s", mirrorHostsDir, mirrorHostsName)
}

// replaceFile writes data to name in dir with mode 0644: it writes a new
// temporary file, then renames it over name. The rename replaces a link
// and never writes through one.
func replaceFile(dir *os.Root, name string, data []byte) error {
	if err := dir.Remove(mirrorTemp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := dir.OpenFile(mirrorTemp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o644)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	if err := f.Chmod(0o644); werr == nil {
		werr = err
	}
	if err := f.Close(); werr == nil {
		werr = err
	}
	if werr == nil {
		werr = dir.Rename(mirrorTemp, name)
	}
	if werr != nil {
		_ = dir.Remove(mirrorTemp)
	}
	return werr
}

// dockerConfigPath returns the guest path of the dockerd configuration
// file: the value of --config-file in args, or dockerConfigFile.
func dockerConfigPath(args []string) string {
	p := dockerConfigFile
	for i := 0; i < len(args); i++ {
		switch v, ok := strings.CutPrefix(args[i], "--config-file="); {
		case ok:
			p = v
		case args[i] == "--config-file" && i+1 < len(args):
			p = args[i+1]
			i++
		}
	}
	return p
}

// dockerConfigKeys returns the top-level keys of the dockerd configuration
// file at the guest path p. A file that does not exist has no keys. A file
// that is too large, or that is not a JSON object, gives an error.
func dockerConfigKeys(root *os.Root, p string) (map[string]bool, error) {
	if !path.IsAbs(p) {
		return nil, errors.New("the path is not absolute")
	}
	rel := strings.TrimPrefix(path.Clean(p), "/")
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]bool{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil {
		return nil, err
	} else if !fi.Mode().IsRegular() {
		return nil, errors.New("it is not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxDockerConfig+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxDockerConfig {
		return nil, fmt.Errorf("it is larger than %d bytes", maxDockerConfig)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil || m == nil {
		return nil, errors.New("it is not a JSON object")
	}
	keys := make(map[string]bool, len(m))
	for k := range m {
		keys[k] = true
	}
	return keys, nil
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

// prepareDockerPrograms prepares the network of the Docker containers and
// the runc wrapper. It returns the folder of the links for the PATH of
// dockerd, or "" when there are none.
func (a *agent) prepareDockerPrograms() string {
	binDir := a.prepareDockerNetwork()
	linked, err := a.linkRunc()
	if err != nil {
		a.log.printf("make the runc link in %s: %v; the containers do not get the Sandpit CA, "+
			"and a connection to a container that starts again can wait for up to 30 seconds", dockerBinDir, err)
	}
	if linked {
		return dockerBinDir
	}
	return binDir
}

// linkRunc makes the link "runc" to sandpit-init in dockerBinDir when the
// config asks for some work of the wrapper (package runcwrap), else it
// removes the link. It also removes the CA files of the containers of an
// earlier boot. It tells if the link exists. It works in an os.Root of the
// guest root, as linkLegacyTools.
func (a *agent) linkRunc() (bool, error) {
	root, err := os.OpenRoot(a.sys.path("/"))
	if err != nil {
		return false, err
	}
	defer root.Close()
	if err := root.RemoveAll(strings.TrimPrefix(runcwrap.StoreDir, "/")); err != nil {
		a.log.printf("remove the old CA files of the containers: %v", err)
	}
	rel := strings.TrimPrefix(dockerBinDir, "/")
	want := a.cfg.DockerContainerCA || a.cfg.DockerAnnounce
	if !want {
		if _, err := realDir(root, rel); err != nil {
			return false, nil
		}
	} else if err := mkdirReal(root, rel); err != nil {
		return false, err
	}
	bin, err := root.Open(rel)
	if err != nil {
		return false, err
	}
	defer bin.Close()
	fd := int(bin.Fd())
	if err := unix.Unlinkat(fd, runcwrap.Name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return false, err
	}
	if !want {
		return false, nil
	}
	// As for the BROWSER shim, a copy is necessary when the guest has no
	// path to the running sandpit-init.
	exe, _ := os.Executable()
	if shimLinkOK(a.sys.path(dockerBinDir), exe, "/proc/self/exe") {
		err = unix.Symlinkat(exe, fd, runcwrap.Name)
	} else {
		err = copyShim(fd, runcwrap.Name, "/proc/self/exe")
	}
	return err == nil, err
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
