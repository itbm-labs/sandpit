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
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/backend/helperproc"
	"github.com/itbm-labs/sandpit/internal/overlay"
	"github.com/itbm-labs/sandpit/internal/templates/unpack"
	"github.com/itbm-labs/sandpit/internal/userns"
	"github.com/itbm-labs/sandpit/internal/vmm/diskusage"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// childEnv is the environment of sandpit-vmm. The helper must have no
// secrets, so it gets nothing from the environment of the daemon.
var childEnv = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}

type launchOptions struct {
	args []string
	// newNet adds new network and mount namespaces.
	newNet bool
	// newMount adds a new mount namespace.
	newMount bool
	// plan.Rootless adds a new user namespace with the outer maps.
	plan           userns.Plan
	stdin          io.Reader
	stdout, stderr io.Writer
	setsid         bool
	// extraFiles are given to the child from file descriptor 4 on.
	extraFiles []*os.File
	// beforeRelease runs after the child started and before it continues
	// (after the user namespace maps). An error stops the child.
	beforeRelease func(pid int) error
}

// writeMappings writes the outer user namespace maps of a child. Tests
// change it.
var writeMappings = func(plan userns.Plan, pid int) error { return plan.WriteMappings(pid) }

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
	cmd.Stdin = o.stdin
	cmd.Stdout = o.stdout
	cmd.Stderr = o.stderr
	cmd.ExtraFiles = append([]*os.File{r}, o.extraFiles...)
	var flags uintptr
	if o.newNet {
		flags |= unix.CLONE_NEWNET | unix.CLONE_NEWNS
	}
	if o.newMount {
		flags |= unix.CLONE_NEWNS
	}
	if o.plan.Rootless {
		flags |= unix.CLONE_NEWUSER
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: o.setsid, Cloneflags: flags}
	if err := cmd.Start(); err != nil {
		r.Close()
		w.Close()
		if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EUSERS) {
			// Here ENOSPC is the limit of the user for namespaces, and not
			// a full disk, so the error does not keep its kind.
			return nil, fmt.Errorf("%v; the host does not allow new namespaces for this user", err)
		}
		return nil, err
	}
	r.Close()
	if o.plan.Rootless {
		if err := writeMappings(o.plan, cmd.Process.Pid); err != nil {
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
		if exitedDiskFull(err) {
			return nil, &kindError{msg: "sandpit-vmm " + args[0] + ": " + vmmErrorText(msg, err), kind: syscall.ENOSPC}
		}
		if msg != "" {
			return nil, fmt.Errorf("sandpit-vmm %s: %w: %s", args[0], err, msg)
		}
		return nil, fmt.Errorf("sandpit-vmm %s: %w", args[0], err)
	}
	return stdout.Bytes(), nil
}

// exitedDiskFull tells if a sandpit-vmm command ended with the exit code for
// a disk with no free space. err is the error of its Wait.
func exitedDiskFull(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == vmmconf.ExitDiskFull
}

// vmmErrorText returns the error text of a sandpit-vmm command from its
// standard error output, or the text of err when there is none.
func vmmErrorText(stderr string, err error) string {
	msg := strings.TrimSpace(strings.TrimPrefix(cleanText(stderr, maxStreamStderr), "sandpit-vmm: "))
	if msg == "" {
		msg = err.Error()
	}
	return msg
}

// streamIO are the streams of a sandpit-vmm command that runVMMStream
// runs.
type streamIO struct {
	// stdin is the standard input. Nil means no input.
	stdin io.Reader
	// stdout gets the standard output as it comes.
	stdout io.Writer
	// files are given to the command from file descriptor 4 on.
	files []*os.File
}

// maxStreamStderr is the largest part of the standard error output of a
// streaming command that the driver keeps.
const maxStreamStderr = 64 << 10

// runVMMStream runs a sandpit-vmm command that streams data, for example
// export. It runs the command as the user of plan: in a new user namespace
// with the outer maps when plan is rootless, otherwise as this process,
// with no new network namespace. It copies the standard output to s.stdout
// as it comes, and returns when the command has ended and all output is
// copied. It kills the command when ctx ends. When the command fails, the
// error is a *vmmError with the exit code and the standard error output.
func runVMMStream(ctx context.Context, vmmPath string, plan userns.Plan, s streamIO, args ...string) error {
	if len(args) == 0 {
		return errors.New("no sandpit-vmm command to run")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd, err := launch(vmmPath, launchOptions{
		args:       args,
		plan:       plan,
		stdin:      s.stdin,
		stdout:     s.stdout,
		stderr:     &limitedBuffer{buf: &stderr, max: maxStreamStderr},
		extraFiles: s.files,
	})
	if err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err = <-done:
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		<-done
		return ctx.Err()
	}
	if err == nil {
		return nil
	}
	ve := &vmmError{cmd: args[0], code: -1, msg: cleanText(stderr.String(), maxStreamStderr), err: err}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		ve.code = exit.ExitCode()
	}
	return ve
}

// vmmError is the error of a sandpit-vmm command that failed.
type vmmError struct {
	cmd string
	// code is the exit code, or -1 when the command did not exit.
	code int
	// msg is the standard error output, cleaned.
	msg string
	err error
}

func (e *vmmError) Error() string {
	if e.msg != "" {
		return fmt.Sprintf("sandpit-vmm %s: %v: %s", e.cmd, e.err, e.msg)
	}
	return fmt.Sprintf("sandpit-vmm %s: %v", e.cmd, e.err)
}

func (e *vmmError) Unwrap() error { return e.err }

// The exit codes of "sandpit-vmm export" for the errors that the driver
// must tell apart. Package vmm has the same values.
const (
	exitExportRedirect = 3
	exitExportLimit    = 4
)

// maxExportStats is the largest JSON text of the counts of "sandpit-vmm
// export" that the driver reads.
const maxExportStats = 4 << 20

// exportWithVMM writes the layer of the upper layer folder upper to w with
// "sandpit-vmm export", as the user of plan. It turns the exit codes of
// the command back into overlay.ErrRedirect and overlay.ErrLimit. The
// owners map with plan.HostToGuest, so o.MapOwner is not used.
func (d *driver) exportWithVMM(ctx context.Context, plan userns.Plan, upper string, o overlay.LayerOptions, w io.Writer) (overlay.LayerStats, error) {
	vmmPath, err := findBinary("sandpit-vmm", d.opts.VMMPath)
	if err != nil {
		return overlay.LayerStats{}, err
	}
	pj, err := json.Marshal(plan)
	if err != nil {
		return overlay.LayerStats{}, err
	}
	// The pipe of the counts is file descriptor 4 of the command.
	args := []string{"export", "--src=" + upper, "--plan=" + string(pj), "--stats-fd=4"}
	if o.UserXattr {
		args = append(args, "--userxattr")
	}
	if o.MaxBytes > 0 {
		args = append(args, "--max-bytes="+strconv.FormatInt(o.MaxBytes, 10))
	}
	if o.MaxEntries > 0 {
		args = append(args, "--max-entries="+strconv.FormatInt(o.MaxEntries, 10))
	}
	for _, p := range o.Exclude {
		args = append(args, "--exclude="+p)
	}
	r, pw, err := os.Pipe()
	if err != nil {
		return overlay.LayerStats{}, err
	}
	type result struct {
		data []byte
		err  error
	}
	got := make(chan result, 1)
	go func() {
		data, err := io.ReadAll(io.LimitReader(r, maxExportStats+1))
		// Read the rest, so that the command never waits on a full pipe.
		_, _ = io.Copy(io.Discard, r)
		r.Close()
		got <- result{data, err}
	}()
	out := &countWriter{w: w}
	err = runVMMStream(ctx, vmmPath, plan, streamIO{stdout: out, files: []*os.File{pw}}, args...)
	pw.Close()
	res := <-got
	if out.err != nil {
		// The reader of the layer stopped first, so the command got a
		// broken pipe. The error of w tells why.
		return overlay.LayerStats{Bytes: out.n}, out.err
	}
	if err != nil {
		return overlay.LayerStats{Bytes: out.n}, exportError(err)
	}
	if res.err != nil {
		return overlay.LayerStats{}, fmt.Errorf("read the counts of sandpit-vmm export: %w", res.err)
	}
	var st overlay.LayerStats
	if len(res.data) > maxExportStats || json.Unmarshal(res.data, &st) != nil || st.Entries < 0 || len(st.Skipped) > overlay.MaxSkipped {
		return overlay.LayerStats{}, errors.New("sandpit-vmm export gave bad counts")
	}
	// The driver counts the bytes that it got.
	st.Bytes = out.n
	return st, nil
}

// exportError turns the error of "sandpit-vmm export" with an exit code of
// overlay.ErrRedirect or overlay.ErrLimit into an error that matches it.
func exportError(err error) error {
	var ve *vmmError
	if !errors.As(err, &ve) {
		return err
	}
	var kind error
	switch ve.code {
	case exitExportRedirect:
		kind = overlay.ErrRedirect
	case exitExportLimit:
		kind = overlay.ErrLimit
	default:
		return err
	}
	msg := strings.TrimSpace(strings.TrimPrefix(ve.msg, "sandpit-vmm:"))
	if msg == "" {
		msg = kind.Error()
	}
	return &kindError{msg: msg, kind: kind}
}

// kindError is an error with its own text that matches the error kind.
type kindError struct {
	msg  string
	kind error
}

func (e *kindError) Error() string { return e.msg }
func (e *kindError) Unwrap() error { return e.kind }

// countWriter counts the bytes that it writes to w, and keeps the first
// error of w.
type countWriter struct {
	w   io.Writer
	n   int64
	err error
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	if err != nil && c.err == nil {
		c.err = err
	}
	return n, err
}

// cleanText makes text from sandpit-vmm, which can hold paths from the
// guest, safe to show: it replaces control characters, bidi controls, line
// and paragraph separators and bad UTF-8 with spaces. It cuts the text to
// at most max bytes and then adds "..." to show the cut.
func cleanText(s string, max int) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError && size <= 1 || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' ||
			unicode.Is(unicode.Bidi_Control, r) {
			r = ' '
		}
		if b.Len()+utf8.RuneLen(r) > max {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// dialAgent connects to the guest agent socket at p. With root, it
// connects directly. With no root, the socket and its folder belong to
// guest root, a subordinate ID, so "sandpit-vmm connect" connects in a new
// user namespace with the outer maps, where it has the rights of root over
// these files, and sends the connection back on a socket pair.
func (d *driver) dialAgent(ctx context.Context, p string) (net.Conn, error) {
	if os.Geteuid() == 0 {
		return helperproc.DialUnixNoFollow(ctx, p)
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

// exitNoStack is the exit code of "sandpit-vmm unpack-stack" when the host
// cannot unpack into several folders. Package vmm has the same value.
const exitNoStack = 3

// unpackStack runs "sandpit-vmm unpack-stack". It runs also with root in
// its own process, because the command mounts file systems, and these mounts
// must stay in a mount namespace of their own.
func (d *driver) unpackStack(ctx context.Context, plan userns.Plan, folders []unpack.Folder, work string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	spec := vmmconf.UnpackStack{Plan: plan, Folders: folders, Work: work}
	if err := spec.Validate(); err != nil {
		return fmt.Errorf("%w: %w", unpack.ErrNoStack, err)
	}
	vmmPath, err := findBinary("sandpit-vmm", d.opts.VMMPath)
	if err != nil {
		return fmt.Errorf("%w: %w", unpack.ErrNoStack, err)
	}
	in, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd, err := launch(vmmPath, launchOptions{
		args: []string{"unpack-stack"}, plan: plan, newMount: true,
		stdin: bytes.NewReader(in), stderr: &limitedBuffer{buf: &stderr, max: maxStreamStderr},
	})
	if err != nil {
		return fmt.Errorf("%w: %w", unpack.ErrNoStack, err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err = <-done:
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		<-done
		return ctx.Err()
	}
	if err == nil {
		return nil
	}
	msg := vmmErrorText(stderr.String(), err)
	if exitedDiskFull(err) {
		return &kindError{msg: msg, kind: syscall.ENOSPC}
	}
	// An older sandpit-vmm does not know the command: exit code 2.
	var exit *exec.ExitError
	if errors.As(err, &exit) && (exit.ExitCode() == exitNoStack || exit.ExitCode() == 2) {
		return &kindError{msg: msg, kind: unpack.ErrNoStack}
	}
	return errors.New(msg)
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
