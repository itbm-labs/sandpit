//go:build linux

package agent

import (
	"bytes"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// Docker Engine that the user installs in a sandbox that runs.
//
// setupDocker prepares Docker when the sandbox starts. When the template
// has no dockerd, or no iptables-legacy for the network of the containers,
// the user can install it with the package manager. Without more work, the
// user must then restart the sandbox. Thus sandpit-init watches the
// folders of the programs, and does the missing steps when the program is
// there. The watch waits in the kernel, so it uses no CPU time.

const (
	// dockerWatchSettle is the time with no change in the folders before
	// sandpit-init examines them. A package manager writes many files.
	dockerWatchSettle = time.Second
	// dockerWatchMax is the longest time between the first change and the
	// examination.
	dockerWatchMax = 10 * time.Second
)

// dockerComplete tells if sandpit-init has done all the steps of Docker
// that a program of the template can stop.
func (a *agent) dockerComplete() bool {
	return a.dockerSup() != nil && !a.limited.has(guestproto.LimitedDockerNetwork)
}

// watchDockerInstall starts the watch of the program folders. The watch
// ends when Docker is complete.
func (a *agent) watchDockerInstall() {
	w, err := a.newDirWatch()
	if err != nil {
		a.log.printf("watch the program folders for Docker: %v; after an installation of Docker, restart the sandbox", err)
		return
	}
	go func() {
		<-a.quit
		w.Close()
	}()
	go func() {
		defer recoverLog(a.log, "watch for Docker")
		defer w.Close()
		// The set-up needs the boot steps, for example the agent user.
		select {
		case <-a.ready:
		case <-a.quit:
			return
		}
		for !a.dockerComplete() {
			if !waitChange(w) {
				return
			}
			a.finishDocker()
		}
	}()
}

// newDirWatch returns an inotify file for changes in the program folders:
// the PATH of the image and the standard folders. A test root has only its
// own standard folders.
func (a *agent) newDirWatch() (*os.File, error) {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, d := range filepath.SplitList(defaultPath) {
		dirs = append(dirs, a.sys.path(d))
	}
	dirs = append(dirs, filepath.SplitList(envValue(a.imageEnv, "PATH"))...)
	n := 0
	for _, d := range dirs {
		if !filepath.IsAbs(d) {
			continue
		}
		// A new program is a new name in the folder, or a file that
		// becomes executable. Two names of one folder give one watch.
		if _, err := unix.InotifyAddWatch(fd, d, unix.IN_CREATE|unix.IN_MOVED_TO|unix.IN_ATTRIB|unix.IN_ONLYDIR); err == nil {
			n++
		}
	}
	if n == 0 {
		_ = unix.Close(fd)
		return nil, errors.New("there is no folder with programs")
	}
	return os.NewFile(uintptr(fd), "inotify"), nil
}

// waitChange waits for a change, and then until there is no change for
// dockerWatchSettle. It returns false when w is closed.
func waitChange(w *os.File) bool {
	buf := make([]byte, 64<<10)
	_ = w.SetReadDeadline(time.Time{})
	if _, err := w.Read(buf); err != nil {
		return false
	}
	for end := time.Now().Add(dockerWatchMax); time.Now().Before(end); {
		_ = w.SetReadDeadline(time.Now().Add(dockerWatchSettle))
		if _, err := w.Read(buf); err != nil {
			return errors.Is(err, os.ErrDeadlineExceeded)
		}
	}
	return true
}

// finishDocker does the steps of Docker that are possible now.
func (a *agent) finishDocker() {
	if a.dockerSup() == nil {
		if !a.hasDockerd() {
			return
		}
		if c, err := net.DialTimeout("unix", a.opts.dockerSock, kitPingTimeout); err == nil {
			// The user started dockerd, and its socket must stay.
			c.Close()
			return
		}
		a.log.printf("dockerd is installed now")
		if !a.startDockerSup(a.lateDockerGroup()) {
			return
		}
	} else if a.limited.has(guestproto.LimitedDockerNetwork) && a.findTool("iptables-legacy") != "" {
		a.prepareDockerNetwork()
		if !a.limited.has(guestproto.LimitedDockerNetwork) {
			a.dockerSup().useNewPrograms()
		}
	}
}

// useNewPrograms stops a dockerd that started before the iptables programs
// were there: it looks for them only at its start, and it needs them for
// the names of the Compose services. dockerd starts again at its next use.
// It does not stop dockerd while a container runs.
func (d *dockerd) useNewPrograms() {
	d.mu.Lock()
	running, pid := d.running, d.pid
	d.mu.Unlock()
	if !running {
		return
	}
	if body, ok := engineGet(d.sock, "/containers/json"); !ok || string(bytes.TrimSpace(body)) != "[]" {
		d.a.log.printf("the names of Compose services resolve after a new start of dockerd, which stops the containers that run now; " +
			"to do this, run as root in the sandbox: pkill dockerd")
		return
	}
	d.a.log.printf("stop dockerd, so that it uses the new iptables programs at its next start")
	_ = d.a.reaper.signalPID(pid, syscall.SIGTERM)
}

// lateDockerGroup returns the group of the Docker socket when the user
// installs dockerd in a sandbox that runs. The agent user is not in the
// new group "docker", and a process gets a new group only at its start.
// Thus the socket belongs to the group of the agent user.
func (a *agent) lateDockerGroup() int {
	gid := a.sys.lookupGroupID("docker")
	u, err := a.sys.lookupUser(a.cfg.AgentUser)
	if err != nil || u.UID == 0 || gid >= 0 && (u.GID == gid || slices.Contains(u.Groups, uint32(gid))) {
		return gid
	}
	return u.GID
}
