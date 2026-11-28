package gvisor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm/sandpit/internal/templates/unpack"
	"github.com/itbm/sandpit/internal/userns"
	"github.com/itbm/sandpit/internal/vmm/diskusage"
	"github.com/itbm/sandpit/internal/vmm/vmmconf"
)

// childEnv is the environment of sandpit-vmm. The helper must have no
// secrets, so it gets nothing from the environment of the daemon.
var childEnv = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}

type launchOptions struct {
	args []string
	// newNet adds new network and mount namespaces.
	newNet bool
	// plan.Rootless adds a new user namespace with the outer maps.
	plan           userns.Plan
	stdout, stderr io.Writer
	setsid         bool
	// extraFiles are given to the child from file descriptor 4 on.
	extraFiles []*os.File
	// beforeRelease runs after the child started and before it continues
	// (after the user namespace maps). An error stops the child.
	beforeRelease func(pid int) error
}

// launch starts sandpit-vmm with the namespace protocol of package vmmconf:
// it starts the child in new namespaces, writes the user namespace maps
// (rootless), and then writes one byte to the sync pipe on fd 3.
func launch(vmmPath string, o launchOptions) (*exec.Cmd, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(vmmPath, o.args...)
	cmd.Env = append(append([]string(nil), childEnv...), vmmconf.EnvSync+"=1")
	cmd.Dir = "/"
	cmd.Stdout = o.stdout
	cmd.Stderr = o.stderr
	cmd.ExtraFiles = append([]*os.File{r}, o.extraFiles...)
	var flags uintptr
	if o.newNet {
		flags |= unix.CLONE_NEWNET | unix.CLONE_NEWNS
	}
	if o.plan.Rootless {
		flags |= unix.CLONE_NEWUSER
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: o.setsid, Cloneflags: flags}
	if err := cmd.Start(); err != nil {
		r.Close()
		w.Close()
		if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EUSERS) {
			return nil, fmt.Errorf("%w; the host does not allow new namespaces for this user", err)
		}
		return nil, err
	}
	r.Close()
	if o.plan.Rootless {
		if err := o.plan.WriteMappings(cmd.Process.Pid); err != nil {
			w.Close()
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return nil, fmt.Errorf("write the user namespace maps: %w", err)
		}
	}
	if o.beforeRelease != nil {
		if err := o.beforeRelease(cmd.Process.Pid); err != nil {
			w.Close()
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return nil, err
		}
	}
	_, werr := w.Write([]byte{1})
	w.Close()
	if werr != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, fmt.Errorf("the child stopped at once: %w", werr)
	}
	return cmd, nil
}

// runVMM runs a short sandpit-vmm command (unpack, rm, probe) and returns
// its standard output. It kills the command when ctx ends.
func runVMM(ctx context.Context, vmmPath string, newNet bool, plan userns.Plan, args ...string) ([]byte, error) {
	return runVMMOpts(ctx, vmmPath, launchOptions{args: args, newNet: newNet, plan: plan})
}

// runVMMFiles is runVMM with extra files from file descriptor 4 on, and no
// new network namespace.
func runVMMFiles(ctx context.Context, vmmPath string, plan userns.Plan, files []*os.File, args ...string) ([]byte, error) {
	return runVMMOpts(ctx, vmmPath, launchOptions{args: args, plan: plan, extraFiles: files})
}

func runVMMOpts(ctx context.Context, vmmPath string, o launchOptions) ([]byte, error) {
	args := o.args
	var stdout, stderr bytes.Buffer
	o.stdout = &limitedBuffer{buf: &stdout, max: 1 << 20}
	o.stderr = &limitedBuffer{buf: &stderr, max: 64 << 10}
	cmd, err := launch(vmmPath, o)
	if err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err = <-done:
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		<-done
		return nil, ctx.Err()
	}
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("sandpit-vmm %s: %w: %s", args[0], err, msg)
		}
		return nil, fmt.Errorf("sandpit-vmm %s: %w", args[0], err)
	}
	return stdout.Bytes(), nil
}

// dialAgent connects to the guest agent socket at p. With root, it
// connects directly. With no root, the socket and its folder belong to
// guest root, a subordinate ID, so "sandpit-vmm connect" connects in a new
// user namespace with the outer maps, where it has the rights of root over
// these files, and sends the connection back on a socket pair.
func (d *driver) dialAgent(ctx context.Context, p string) (net.Conn, error) {
	if os.Geteuid() == 0 {
		return dialUnixNoFollow(ctx, p)
	}
	plan, err := userns.NewPlan()
	if err != nil {
		return nil, err
	}
	vmmPath, err := findBinary("sandpit-vmm", d.opts.VMMPath)
	if err != nil {
		return nil, err
	}
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fds[0])
	childEnd := os.NewFile(uintptr(fds[1]), "connect")
	_, err = runVMMFiles(ctx, vmmPath, plan, []*os.File{childEnd}, "connect", "--path", p)
	childEnd.Close()
	if err != nil {
		return nil, err
	}
	return recvConn(fds[0])
}

// recvConn reads one message with exactly one file descriptor from the
// socket s, and returns the file descriptor as a Unix connection.
func recvConn(s int) (net.Conn, error) {
	buf := make([]byte, 1)
	oob := make([]byte, unix.CmsgSpace(4*4))
	_, oobn, flags, _, err := unix.Recvmsg(s, buf, oob, unix.MSG_DONTWAIT|unix.MSG_CMSG_CLOEXEC)
	if err != nil {
		return nil, fmt.Errorf("receive the connection: %w", err)
	}
	msgs, err := unix.ParseSocketControlMessage(oob[:oobn])
	if err != nil {
		return nil, err
	}
	var got []int
	for i := range msgs {
		if fds, err := unix.ParseUnixRights(&msgs[i]); err == nil {
			got = append(got, fds...)
		}
	}
	if flags&unix.MSG_CTRUNC != 0 || len(got) != 1 {
		for _, fd := range got {
			unix.Close(fd)
		}
		return nil, fmt.Errorf("receive the connection: %d file descriptors", len(got))
	}
	f := os.NewFile(uintptr(got[0]), "agent")
	defer f.Close()
	conn, err := net.FileConn(f)
	if err != nil {
		return nil, err
	}
	if _, ok := conn.(*net.UnixConn); !ok {
		conn.Close()
		return nil, errors.New("receive the connection: not a Unix socket")
	}
	return conn, nil
}

// limitedBuffer keeps the first max bytes.
type limitedBuffer struct {
	buf *bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := l.max - l.buf.Len(); room > 0 {
		l.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// kill kills the helper pid and all processes of its session.
func (d *driver) kill(pid int) {
	if pid <= 1 {
		return
	}
	// The helper is a session and process group leader (Setsid).
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	_ = syscall.Kill(pid, syscall.SIGKILL)
}

// isHelper tells if pid is a running "sandpit-vmm gvisor --config cfg"
// process. It protects against a PID that the system used again.
func isHelper(pid int, cfg string) bool {
	if pid <= 1 {
		return false
	}
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil {
		return false
	}
	args := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
	if len(args) != 4 || args[1] != "gvisor" || args[2] != "--config" || args[3] != cfg {
		return false
	}
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	i := bytes.LastIndexByte(stat, ')')
	if i < 0 || i+2 >= len(stat) {
		return false
	}
	state := stat[i+2]
	return state != 'Z' && state != 'X'
}

// maxPIDFileBytes limits the size of a PID file.
const maxPIDFileBytes = 32

// readPIDFile reads a PID file that the helper wrote, and its time. The
// helper can write to its runtime folder, so readPIDFile does not follow a
// link and reads only a regular file; a FIFO does not block it.
func readPIDFile(p string) (int, time.Time, error) {
	f, err := openNoFollow(p)
	if err != nil {
		return 0, time.Time{}, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return 0, time.Time{}, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxPIDFileBytes {
		return 0, time.Time{}, errors.New("bad PID file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxPIDFileBytes+1))
	if err != nil {
		return 0, time.Time{}, err
	}
	pid, err := parsePID(data)
	return pid, fi.ModTime(), err
}

// openNoFollow opens p for reading. It refuses a symbolic link, and does
// not wait for a writer when p is a FIFO. The caller checks the file type.
func openNoFollow(p string) (*os.File, error) {
	fd, err := unix.Open(p, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: p, Err: err}
	}
	return os.NewFile(uintptr(fd), p), nil
}

// dialUnixNoFollow connects to the Unix socket at p. It refuses a symbolic
// link and anything that is not a socket: it opens the socket file with
// O_PATH and O_NOFOLLOW and connects through /proc/self/fd.
func dialUnixNoFollow(ctx context.Context, p string) (net.Conn, error) {
	fd, err := unix.Open(p, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: p, Err: err}
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return nil, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFSOCK {
		return nil, fmt.Errorf("%s is not a socket", p)
	}
	var dialer net.Dialer
	return dialer.DialContext(ctx, "unix", "/proc/self/fd/"+strconv.Itoa(fd))
}

// removeTrees removes folders. With no root, the files of a sandbox can
// belong to subordinate IDs, so sandpit-vmm removes them in a user
// namespace where these IDs are mapped.
func (d *driver) removeTrees(ctx context.Context, dirs []string) error {
	if os.Geteuid() == 0 {
		for _, p := range dirs {
			if err := os.RemoveAll(p); err != nil {
				return err
			}
		}
		return nil
	}
	plan, perr := userns.NewPlan()
	vmmPath, verr := findBinary("sandpit-vmm", d.opts.VMMPath)
	if perr != nil || verr != nil {
		// No namespace: this works when the files belong to the user.
		for _, p := range dirs {
			if err := os.RemoveAll(p); err != nil {
				return fmt.Errorf("%w (%v)", err, errors.Join(perr, verr))
			}
		}
		return nil
	}
	_, err := runVMM(ctx, vmmPath, false, plan, append([]string{"rm", "--"}, dirs...)...)
	return err
}

// RemoveTree removes a folder that can hold files of subordinate IDs, for
// example a template root file system that UnpackLayers made. With no root,
// it removes the folder in the outer user namespace, where these IDs are
// mapped. It implements templates.TreeRemover.
func (d *driver) RemoveTree(ctx context.Context, dir string) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || dir == "/" {
		return fmt.Errorf("bad folder %q", dir)
	}
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return d.removeTrees(ctx, []string{dir})
}

func (d *driver) unpack(ctx context.Context, plan userns.Plan, layers []string, dst string) error {
	if !plan.Rootless {
		return unpack.Layers(ctx, layers, dst, unpack.Options{Chown: plan.GuestToHost})
	}
	vmmPath, err := findBinary("sandpit-vmm", d.opts.VMMPath)
	if err != nil {
		return err
	}
	pj, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	args := append([]string{"unpack", "--dst", dst, "--plan", string(pj), "--"}, layers...)
	_, err = runVMM(ctx, vmmPath, false, plan, args...)
	return err
}

// measureTree returns the bytes that the files under dir use on the disk.
//
// With no root, the guest can make folders that the daemon cannot read, for
// example a folder of guest root (a subordinate ID) with mode 0700, or a
// folder of the agent with mode 0. A walk of the daemon does not count the
// files in them, so the disk limit would not see them. So with no root,
// sandpit-vmm measures dir in a user namespace where all the IDs of the
// sandbox are mapped.
func (d *driver) measureTree(ctx context.Context, dir string) (int64, error) {
	if os.Geteuid() != 0 {
		plan, perr := userns.NewPlan()
		vmmPath, verr := findBinary("sandpit-vmm", d.opts.VMMPath)
		if perr == nil && verr == nil {
			out, err := runVMM(ctx, vmmPath, false, plan, "du", "--", dir)
			if err != nil {
				return 0, err
			}
			return parseDiskUsage(out)
		}
		// No namespace: count what the daemon can read. With no namespace,
		// no sandbox can start either.
	}
	return diskUsage(ctx, dir)
}

// parseDiskUsage reads the output of "sandpit-vmm du".
func parseDiskUsage(out []byte) (int64, error) {
	s := strings.TrimSpace(string(out))
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		if len(s) > 64 {
			s = s[:64]
		}
		return 0, fmt.Errorf("sandpit-vmm du gave bad output %q", s)
	}
	return n, nil
}

// diskUsage returns the bytes that the files under dir use on the disk. It
// counts each inode once and skips folders that it cannot read.
func diskUsage(ctx context.Context, dir string) (int64, error) {
	n, _, err := diskusage.Measure(ctx, dir)
	return n, err
}
