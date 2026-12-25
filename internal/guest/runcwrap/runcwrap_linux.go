// Package runcwrap is the runc of the Docker Engine in a sandbox.
//
// sandpit-init puts a link with the name "runc" to itself in the first
// folder of the PATH of dockerd. Thus dockerd, the containerd shim and
// BuildKit start sandpit-init each time that they want runc. The wrapper
// does one small piece of work for some commands, and then it runs the
// runc of the template with the same arguments, in the same process:
//
//   - "create" and "run" (a container and a RUN step of a build): the
//     container gets the CA certificates of the sandbox, so that HTTPS to
//     a host with a credential works in it (ca_linux.go). guestproto.
//     Config.DockerContainerCA turns this on.
//   - "exec": the new process gets the same CA variables as the
//     container (ca_linux.go).
//   - "start": the container announces its link address to its neighbours
//     (announce_linux.go). guestproto.Config.DockerAnnounce turns this on.
//
// The wrapper changes only the OCI bundle, which the Docker Engine makes
// again at each start of a container. It never changes an image, the
// configuration of a container in the Docker Engine or a file in the root
// file system of a container.
//
// A problem in this work never stops a container. The wrapper writes one
// line to the log of dockerd, and runs runc as if it was not there. It
// writes nothing to its output, because that is the output of the
// container.
package runcwrap

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// Name is the program name of the wrapper.
const Name = "runc"

// Paths and limits of the wrapper.
const (
	// LogPath is the log of dockerd.
	LogPath = "/var/log/sandpit-dockerd.log"
	// defaultPath is the PATH of a runc call that has none, and the last
	// place where the wrapper looks for runc.
	defaultPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	// defaultRoot is the state folder of runc with no --root.
	defaultRoot = "/run/runc"
	// maxJSON is the largest JSON file that the wrapper reads: the guest
	// configuration, the config.json of a bundle and the state of a
	// container.
	maxJSON = 16 << 20
	// maxLogLine is the longest text of a log line.
	maxLogLine = 1024
)

// wrapper is one run of the wrapper. Tests change the paths.
type wrapper struct {
	// config is the guest configuration.
	config string
	// ca is the PEM file of the Sandpit CA.
	ca string
	// store is the folder for the CA files of the containers.
	store string
	// sysBundles are the CA bundles of the sandbox, in the order of
	// preference.
	sysBundles []string
	// logPath is the log for the problems.
	logPath string
	// announce announces the container with the init process pid.
	announce func(pid int, netnsDir string) error
}

// settings are the fields of guestproto.Config that the wrapper uses.
type settings struct {
	ContainerCA bool `json:"docker_container_ca"`
	Announce    bool `json:"docker_announce"`
}

// Main runs the wrapper. args are all arguments of the process, with the
// program name. Main returns an exit code only when it cannot run runc.
func Main(args []string) int {
	self, err := os.Executable()
	if err != nil {
		self = guestproto.GuestDir + "/bin/sandpit-init"
	}
	runc, err := findRunc(os.Getenv("PATH"), self)
	if err != nil {
		fmt.Fprintf(os.Stderr, "runc: %v\n", err)
		return 127
	}
	w := &wrapper{
		config:     guestproto.ConfigPath,
		ca:         guestproto.CACertPath,
		store:      StoreDir,
		sysBundles: bundlePaths,
		logPath:    LogPath,
		announce:   announce,
	}
	w.prepare(args[1:])
	argv := append([]string{runc}, args[1:]...)
	err = syscall.Exec(runc, argv, os.Environ())
	fmt.Fprintf(os.Stderr, "runc: run %s: %v\n", runc, err)
	return 126
}

// findRunc returns the runc of the template: the first runc in the folders
// of pathEnv, and then of defaultPath, that is not this program (self).
func findRunc(pathEnv, self string) (string, error) {
	own, err := os.Stat(self)
	if err != nil {
		return "", err
	}
	for _, dir := range append(filepath.SplitList(pathEnv), filepath.SplitList(defaultPath)...) {
		if !filepath.IsAbs(dir) {
			continue
		}
		p := filepath.Join(dir, Name)
		fi, err := os.Stat(p)
		if err != nil || !fi.Mode().IsRegular() || fi.Mode()&0o111 == 0 || os.SameFile(fi, own) {
			continue
		}
		return p, nil
	}
	return "", errors.New("the template has no runc program")
}

// prepare does the work of the wrapper for the runc arguments args. It
// logs each problem.
func (w *wrapper) prepare(args []string) {
	defer func() {
		if r := recover(); r != nil {
			w.logf("runc wrapper: panic: %v", r)
		}
	}()
	c := parseArgs(args)
	switch c.name {
	case "create", "run", "exec", "start":
	default:
		return
	}
	var set settings
	if err := readJSON(w.config, &set); err != nil {
		w.logf("runc wrapper: read the guest configuration: %v", err)
		return
	}
	switch {
	case (c.name == "create" || c.name == "run") && set.ContainerCA:
		if err := w.addCA(c.bundle); err != nil {
			w.logf("the container %q does not trust the Sandpit CA, so HTTPS to a host with a credential fails in it: %v", c.id, err)
		}
	case c.name == "exec" && set.ContainerCA && c.process != "":
		if err := w.addExecCA(c); err != nil {
			w.logf("the new process in the container %q has no variables for the Sandpit CA: %v", c.id, err)
		}
	case c.name == "start" && set.Announce:
		st, err := readState(c)
		if err == nil {
			err = w.announce(st.InitPID, c.netnsDir())
		}
		if err != nil {
			w.logf("announce the network address of the container %q: %v; after a restart of a container, a connection to it can wait for up to 30 seconds", c.id, err)
		}
	}
}

// command is a runc command line.
type command struct {
	// root is the state folder of runc.
	root string
	// name is the name of the command, for example "create".
	name string
	// bundle is the folder of the OCI bundle for create and run.
	bundle string
	// process is the process file of exec, or "".
	process string
	// id is the ID of the container, or "".
	id string
}

// valueFlags are the flags of runc that take a value as the next
// argument: the global flags, and the flags of create, run, start and
// exec.
var valueFlags = map[string]bool{
	"root": true, "log": true, "log-format": true, "criu": true, "rootless": true,
	"bundle": true, "b": true, "console-socket": true, "pidfd-socket": true, "pid-file": true, "preserve-fds": true,
	"cwd": true, "env": true, "e": true, "user": true, "u": true, "additional-gids": true, "g": true,
	"process": true, "p": true, "process-label": true, "apparmor": true, "cap": true, "c": true, "cgroup": true,
}

// parseArgs reads the runc arguments args. It knows the flags of
// valueFlags. An unknown flag has no value for it: at worst, the wrapper
// does not find the container, and does nothing.
func parseArgs(args []string) command {
	c := command{root: defaultRoot, bundle: "."}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			if c.name != "" && c.id == "" && i+1 < len(args) {
				c.id = args[i+1]
			}
			break
		}
		if len(a) < 2 || a[0] != '-' {
			if c.name == "" {
				c.name = a
				continue
			}
			// The first argument is the ID. The arguments after it are
			// the command of exec.
			c.id = a
			break
		}
		flag, value, ok := strings.Cut(strings.TrimPrefix(a[1:], "-"), "=")
		if !valueFlags[flag] {
			continue
		}
		if !ok {
			if i+1 >= len(args) {
				break
			}
			i++
			value = args[i]
		}
		switch flag {
		case "root":
			if c.name == "" {
				c.root = value
			}
		case "bundle", "b":
			c.bundle = value
		case "process", "p":
			c.process = value
		}
	}
	return c
}

// netnsDir returns the folder where dockerd keeps the network namespaces
// of its containers. The state folder of runc is
// <exec root>/runtime-<name>/moby, and the exec root of dockerd is
// normally /var/run/docker.
func (c command) netnsDir() string {
	return filepath.Join(filepath.Dir(filepath.Dir(c.root)), "netns")
}

// state is the part of the state.json file of runc that the wrapper uses.
type state struct {
	InitPID int `json:"init_process_pid"`
	Config  struct {
		Mounts []struct {
			Source      string `json:"source"`
			Destination string `json:"destination"`
		} `json:"mounts"`
	} `json:"config"`
}

// readState reads the state of the container of c.
func readState(c command) (state, error) {
	var st state
	if c.id == "" || c.id == "." || c.id == ".." || strings.Contains(c.id, "/") {
		return st, errors.New("the container has no valid ID")
	}
	if err := readJSON(filepath.Join(c.root, c.id, "state.json"), &st); err != nil {
		return st, err
	}
	if st.InitPID <= 0 {
		return st, errors.New("the state of the container has no process")
	}
	return st, nil
}

// readJSON reads the JSON file at path into v.
func readJSON(path string, v any) error {
	data, err := readFile(path, maxJSON)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

// readFile reads the regular file at path. A file larger than limit is an
// error. It does not follow a symbolic link at path, and it does not wait
// for a FIFO.
func readFile(path string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readAll(f, limit)
}

// readAll reads the open file f, which must be a regular file with at most
// limit bytes.
func readAll(f *os.File, limit int64) ([]byte, error) {
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, &fs.PathError{Op: "read", Path: f.Name(), Err: errors.New("not a regular file")}
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, &fs.PathError{Op: "read", Path: f.Name(), Err: fmt.Errorf("larger than %d bytes", limit)}
	}
	return data, nil
}

// logf adds a line to the log of dockerd. The text can have names of the
// container, so logf keeps only printable text.
func (w *wrapper) logf(format string, args ...any) {
	text := strings.Map(func(r rune) rune {
		if r < ' ' || r >= 0x7f && r <= 0x9f {
			return ' '
		}
		return r
	}, fmt.Sprintf(format, args...))
	if len(text) > maxLogLine {
		text = strings.ToValidUTF8(text[:maxLogLine], "")
	}
	f, err := os.OpenFile(w.logPath, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o640)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = fmt.Fprintf(f, "%s sandpit-init: %s\n", time.Now().UTC().Format(time.RFC3339), text)
}
