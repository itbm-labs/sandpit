//go:build linux

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"os"
	"path"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Containers with a restart policy.
//
// dockerd starts at the first use of its socket. But a container with a
// restart policy must come back with no use of the socket, as it comes
// back on a computer that starts again. Thus sandpit-init examines the
// container files of dockerd at the start of the sandbox, and when dockerd
// stops. When dockerd would start a container again, sandpit-init starts
// dockerd in the background (dockerd.request).
//
// dockerd needs some seconds to start. When a connection to a published
// port of such a container comes in this time, the port forward waits for
// the container (dialGuestPort).

const (
	// dockerDataDir is the default data folder of dockerd.
	dockerDataDir = "/var/lib/docker"
	// maxContainers is the largest number of container folders that
	// sandpit-init examines, and maxContainerFile the largest container
	// file that it reads.
	maxContainers    = 4096
	maxContainerFile = 8 << 20
	// maxRestartPorts is the largest number of ports of one container.
	maxRestartPorts = 1024
	// dockerPortWait is the longest time that a port forward waits for a
	// container. It is less than portfwd.DialTimeout of the daemon.
	dockerPortWait = 25 * time.Second
	// dockerPortRetry is the interval between two tries to connect.
	dockerPortRetry = 200 * time.Millisecond
	// maxAutoStarts is the number of starts of dockerd in sequence for the
	// containers, when dockerd stops soon each time. Then only a client
	// starts it.
	maxAutoStarts = 5
)

// restartSet tells which containers dockerd starts again when it starts.
type restartSet struct {
	// count is the number of containers.
	count int
	// ports are the TCP ports that they publish.
	ports map[uint16]bool
	// anyPort tells that one of them uses the network of the sandbox, so
	// it can listen on each port.
	anyPort bool
}

// has tells if a container of the set can listen on the port.
func (s restartSet) has(port uint16) bool { return s.anyPort || s.ports[port] }

// hostConfig and containerConfig are the parts of the files
// hostconfig.json and config.v2.json of a container that tell if dockerd
// starts it again (package container of Docker Engine).
type hostConfig struct {
	NetworkMode   string
	RestartPolicy struct{ Name string }
	PortBindings  map[string][]struct{ HostPort string }
}

type containerConfig struct {
	State struct {
		Running  bool
		ExitCode int
	}
	HasBeenManuallyStopped bool
	HasBeenStartedBefore   bool
}

// restartInfo reads the two files of a container. It tells if dockerd
// starts the container again when it starts, as Daemon.restore and
// RestartManager.ShouldRestart of Docker Engine do. ports are the TCP ports
// of the sandbox that the container publishes. host tells that it uses the
// network of the sandbox.
func restartInfo(hostJSON, configJSON []byte) (restarts bool, ports []uint16, host bool) {
	var hc hostConfig
	var cc containerConfig
	if json.Unmarshal(hostJSON, &hc) != nil || json.Unmarshal(configJSON, &cc) != nil || !cc.HasBeenStartedBefore {
		return false, nil, false
	}
	switch hc.RestartPolicy.Name {
	case "always":
	case "unless-stopped":
		if cc.HasBeenManuallyStopped {
			return false, nil, false
		}
	case "on-failure":
		// A container that still has the state "running" stopped with the
		// sandbox. For dockerd, that is a failure.
		if !cc.State.Running && cc.State.ExitCode == 0 {
			return false, nil, false
		}
	default:
		return false, nil, false
	}
	for spec, binds := range hc.PortBindings {
		if _, proto, ok := strings.Cut(spec, "/"); ok && proto != "tcp" {
			continue
		}
		for _, b := range binds {
			// A free port of dockerd is "" or "0", and a range is "80-90".
			from, to, isRange := strings.Cut(b.HostPort, "-")
			first, err := strconv.ParseUint(from, 10, 16)
			if err != nil || first == 0 {
				continue
			}
			last := first
			if isRange {
				if last, err = strconv.ParseUint(to, 10, 16); err != nil {
					continue
				}
			}
			for p := first; p <= last && len(ports) < maxRestartPorts; p++ {
				ports = append(ports, uint16(p))
			}
		}
	}
	return true, ports, hc.NetworkMode == "host"
}

// restartContainers examines the containers of dockerd. All reads go
// through an os.Root of the guest root, and never through a symbolic link
// at the end of a path.
func (a *agent) restartContainers(args []string) restartSet {
	set := restartSet{ports: map[uint16]bool{}}
	root, err := os.OpenRoot(a.sys.path("/"))
	if err != nil {
		return set
	}
	defer root.Close()
	dir := strings.TrimPrefix(path.Join(dockerDataRoot(root, args), "containers"), "/")
	d, err := root.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			a.log.printf("look for containers with a restart policy: %v", err)
		}
		return set
	}
	defer d.Close()
	names, _ := d.Readdirnames(maxContainers)
	for _, n := range names {
		hc, err := readRootFile(root, path.Join(dir, n, "hostconfig.json"), maxContainerFile)
		if err != nil {
			continue
		}
		cc, err := readRootFile(root, path.Join(dir, n, "config.v2.json"), maxContainerFile)
		if err != nil {
			continue
		}
		restarts, ports, host := restartInfo(hc, cc)
		if !restarts {
			continue
		}
		set.count++
		set.anyPort = set.anyPort || host
		for _, p := range ports {
			set.ports[p] = true
		}
	}
	return set
}

// dockerDataRoot returns the data folder of dockerd: the value of
// --data-root in args, or of data-root in its configuration file, or
// dockerDataDir.
func dockerDataRoot(root *os.Root, args []string) string {
	for i, arg := range args {
		if v, ok := strings.CutPrefix(arg, "--data-root="); ok {
			return absOr(v, dockerDataDir)
		}
		if arg == "--data-root" && i+1 < len(args) {
			return absOr(args[i+1], dockerDataDir)
		}
	}
	var cfg struct {
		DataRoot string `json:"data-root"`
	}
	p := strings.TrimPrefix(path.Clean(dockerConfigPath(args)), "/")
	if data, err := readRootFile(root, p, maxDockerConfig); err == nil && json.Unmarshal(data, &cfg) == nil {
		return absOr(cfg.DataRoot, dockerDataDir)
	}
	return dockerDataDir
}

// absOr returns p when it is an absolute path, else def.
func absOr(p, def string) string {
	if path.IsAbs(p) {
		return path.Clean(p)
	}
	return def
}

// readRootFile reads the regular file rel of root, of at most limit bytes.
func readRootFile(root *os.Root, rel string, limit int64) ([]byte, error) {
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readRegular(f, limit)
}

// dialGuestPort connects to the TCP port on the loopback address of the
// guest (dialLoopback). When nothing listens there, and dockerd is about to
// start a container that publishes the port, it waits for the container.
func (a *agent) dialGuestPort(ctx context.Context, port uint16) (net.Conn, error) {
	dial := func() (net.Conn, error) {
		dctx, cancel := context.WithTimeout(ctx, portDialTimeout)
		defer cancel()
		return dialLoopback(dctx, dialTCP, port)
	}
	c, err := dial()
	d := a.dockerSup()
	if err == nil || d == nil {
		return c, err
	}
	ready := d.startsPort(port)
	if ready == nil {
		return nil, err
	}
	timer := time.NewTimer(dockerPortWait)
	defer timer.Stop()
	for last := false; ; {
		if c, err = dial(); err == nil || last {
			return c, err
		}
		select {
		case <-ready:
			// dockerd started all the containers, so this is the last try.
			last = true
		case <-timer.C:
			return nil, err
		case <-ctx.Done():
			return nil, err
		case <-time.After(dockerPortRetry):
		}
	}
}
