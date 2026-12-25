package vmm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/overlay"
	"github.com/itbm-labs/sandpit/internal/templates/unpack"
	"github.com/itbm-labs/sandpit/internal/userns"
	"github.com/itbm-labs/sandpit/internal/vmm/diskusage"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// runUnpack unpacks image layers into a folder. The driver starts it in the
// outer user namespace when the daemon has no root, so that the files get
// the subordinate IDs that the guest sees as their owners.
func runUnpack(args []string) int {
	fs := flag.NewFlagSet("unpack", flag.ContinueOnError)
	dst := fs.String("dst", "", "the target folder")
	planJSON := fs.String("plan", "", "the user namespace plan as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	layers := fs.Args()
	if *dst == "" || *planJSON == "" || len(layers) == 0 {
		fmt.Fprintln(os.Stderr, "usage: sandpit-vmm unpack --dst <dir> --plan <json> -- <layer>...")
		return 2
	}
	if err := enterNamespace(); err != nil {
		return fail(err)
	}
	var plan userns.Plan
	if err := json.Unmarshal([]byte(*planJSON), &plan); err != nil {
		return fail(fmt.Errorf("bad plan: %w", err))
	}
	if err := checkAbs(*dst); err != nil {
		return fail(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if err := UnpackLayers(ctx, plan, layers, *dst); err != nil {
		return fail(err)
	}
	return 0
}

// UnpackLayers extracts layers into dst with the owners that the guest
// must see. With a rootless plan, the caller must run in the outer user
// namespace. The root folder of dst gets the owner of guest root.
func UnpackLayers(ctx context.Context, plan userns.Plan, layers []string, dst string) error {
	if err := unpack.Layers(ctx, layers, dst, unpackOptions(plan)); err != nil {
		return err
	}
	return ownRoot(plan, dst)
}

// ownRoot gives the root folder of unpacked layers the owner of guest root,
// when it belongs to this process.
func ownRoot(plan userns.Plan, dst string) error {
	uid, gid, ok := plan.GuestToHost(0, 0)
	if !ok {
		return errors.New("guest root cannot be mapped")
	}
	var st unix.Stat_t
	if err := unix.Lstat(dst, &st); err != nil {
		return err
	}
	if int(st.Uid) == os.Geteuid() && (int(st.Uid) != uid || int(st.Gid) != gid) {
		if err := os.Lchown(dst, uid, gid); err != nil {
			return fmt.Errorf("set owner of %s: %w", dst, err)
		}
	}
	return nil
}

// The exit codes of "sandpit-vmm export" for the errors that the driver
// must tell apart. Package backend/gvisor has the same values.
const (
	exitExportRedirect = 3
	exitExportLimit    = 4
)

// exportBuffer is the size of the buffer on the standard output of
// "sandpit-vmm export".
const exportBuffer = 256 << 10

// runExport writes the changes of a stopped gVisor sandbox, its upper
// layer, as one uncompressed OCI layer to standard output. The driver
// starts it in the outer user namespace when the daemon has no root: there
// it has the rights of root over the files of all the IDs of the sandbox,
// and the plan maps the owners back to guest IDs. It never follows a
// symbolic link. With --stats-fd, it writes the counts (overlay.LayerStats)
// as JSON to that file descriptor at the end.
func runExport(args []string) int {
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	src := fs.String("src", "", "the upper layer folder of the sandbox")
	planJSON := fs.String("plan", "", "the user namespace plan as JSON")
	userXattr := fs.Bool("userxattr", false, "read the user.overlay. attributes")
	maxBytes := fs.Int64("max-bytes", 0, "the largest size of the tar stream in bytes (0: no limit)")
	maxEntries := fs.Int64("max-entries", 0, "the largest number of tar entries (0: no limit)")
	statsFD := fs.Int("stats-fd", -1, "the file descriptor for the counts")
	var exclude listFlag
	fs.Var(&exclude, "exclude", "a guest path to leave out, with all entries under it (repeatable)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *src == "" || *planJSON == "" || fs.NArg() != 0 || *statsFD != -1 && *statsFD < 3 {
		fmt.Fprintln(os.Stderr, "usage: sandpit-vmm export --src <dir> --plan <json> [--userxattr] [--exclude <path>]...\n"+
			"       [--max-bytes <n>] [--max-entries <n>] [--stats-fd <n>]")
		return 2
	}
	if err := enterNamespace(); err != nil {
		return fail(err)
	}
	var plan userns.Plan
	if err := json.Unmarshal([]byte(*planJSON), &plan); err != nil {
		return fail(fmt.Errorf("bad plan: %w", err))
	}
	if err := checkAbs(*src); err != nil {
		return fail(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	out := bufio.NewWriterSize(os.Stdout, exportBuffer)
	st, err := overlay.WriteLayer(ctx, *src, overlay.LayerOptions{
		Exclude:    exclude,
		MapOwner:   plan.HostToGuest,
		UserXattr:  *userXattr,
		MaxBytes:   *maxBytes,
		MaxEntries: *maxEntries,
	}, out)
	if err == nil {
		err = out.Flush()
	}
	switch {
	case errors.Is(err, overlay.ErrRedirect):
		fail(err)
		return exitExportRedirect
	case errors.Is(err, overlay.ErrLimit):
		fail(err)
		return exitExportLimit
	case err != nil:
		return fail(err)
	}
	if *statsFD >= 0 {
		f := os.NewFile(uintptr(*statsFD), "stats")
		err := json.NewEncoder(f).Encode(st)
		f.Close()
		if err != nil {
			return fail(fmt.Errorf("write the counts: %w", err))
		}
	}
	return 0
}

// reviewBuffer is the size of the buffer on the standard output of
// "sandpit-vmm review-list" and "sandpit-vmm review-get".
const reviewBuffer = 256 << 10

// maxReviewGetInput is the largest JSON path list that "sandpit-vmm
// review-get" reads on its standard input, in bytes (about 96 MiB). Each
// list that the driver sends fits (package backend/gvisor,
// pathListReader): at most guestproto.MaxReviewGetPaths paths of at most
// guestproto.MaxReviewPath bytes. JSON needs at most 6 bytes for one byte
// of a valid path (a control character as \u00XX), and 3 more bytes for
// the quotes and the comma of each path. The 3 last bytes are the brackets
// and a newline. The command keeps only the paths in memory, at most 16 MiB.
const maxReviewGetInput = guestproto.MaxReviewGetPaths*(6*guestproto.MaxReviewPath+3) + 3

// runReviewList writes the entries of the upper layer of the review
// overlay of a stopped gVisor sandbox to standard output, as
// guestproto.ReviewBatch frames: the stream of guestproto.OpReviewList.
// The driver starts it in the outer user namespace when the daemon has no
// root: there it has the rights of root over the files of all the IDs of
// the sandbox. The plan is the user namespace plan of the driver; the
// command checks it, as the other commands do. The gVisor review overlay
// always keeps its attributes in the "user.overlay." namespace. The command
// never follows a symbolic link in the upper layer.
func runReviewList(args []string) int {
	fs := flag.NewFlagSet("review-list", flag.ContinueOnError)
	src := fs.String("src", "", "the upper layer folder of the review overlay")
	planJSON := fs.String("plan", "", "the user namespace plan as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *src == "" || *planJSON == "" || fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: sandpit-vmm review-list --src <dir> --plan <json>")
		return 2
	}
	if err := enterNamespace(); err != nil {
		return fail(err)
	}
	if err := checkReviewSource(*src, *planJSON); err != nil {
		return fail(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	out := bufio.NewWriterSize(os.Stdout, reviewBuffer)
	err := writeReviewList(ctx, *src, out)
	if err == nil {
		err = out.Flush()
	}
	if err != nil {
		return fail(err)
	}
	return 0
}

// runReviewGet reads a JSON array of paths on standard input, and writes a
// tar stream of these entries of the upper layer of the review overlay of
// a stopped gVisor sandbox to standard output: the stream of
// guestproto.OpReviewGet (overlay.ReviewTar). The path list has at most
// guestproto.MaxReviewGetPaths paths, and each path must pass
// guestproto.CleanReviewPath. The command runs as runReviewList does, and
// never follows a symbolic link in the upper layer.
func runReviewGet(args []string) int {
	fs := flag.NewFlagSet("review-get", flag.ContinueOnError)
	src := fs.String("src", "", "the upper layer folder of the review overlay")
	planJSON := fs.String("plan", "", "the user namespace plan as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *src == "" || *planJSON == "" || fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: sandpit-vmm review-get --src <dir> --plan <json> < <path list>")
		return 2
	}
	if err := enterNamespace(); err != nil {
		return fail(err)
	}
	if err := checkReviewSource(*src, *planJSON); err != nil {
		return fail(err)
	}
	paths, err := readReviewGetPaths(os.Stdin)
	if err != nil {
		return fail(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	out := bufio.NewWriterSize(os.Stdout, reviewBuffer)
	err = overlay.ReviewTar(ctx, *src, paths, true, out)
	if err == nil {
		err = out.Flush()
	}
	if err != nil {
		return fail(err)
	}
	return 0
}

// checkReviewSource checks the arguments of the review commands: the plan
// must be valid JSON, and src must be an absolute clean path of a real
// folder, not a symbolic link.
func checkReviewSource(src, planJSON string) error {
	var plan userns.Plan
	if err := json.Unmarshal([]byte(planJSON), &plan); err != nil {
		return fmt.Errorf("bad plan: %w", err)
	}
	if err := checkAbs(src); err != nil {
		return err
	}
	fi, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("the upper layer %s is not a folder", src)
	}
	return nil
}

// writeReviewList writes the entries of the upper layer at upper to w as
// guestproto.ReviewBatch frames (overlay.ReviewList with the
// "user.overlay." attributes). The list stops at
// guestproto.MaxReviewEntries entries, and the last batch then has
// Truncated set. The last batch has Done set. After an error, the stream
// has no last batch.
func writeReviewList(ctx context.Context, upper string, w io.Writer) error {
	var pending []guestproto.ReviewEntry
	flush := func(done, truncated bool) error {
		rest := pending
		for len(rest) > 0 || done {
			n, err := guestproto.WriteReviewBatch(w, rest, done, truncated)
			if err != nil {
				return err
			}
			rest = rest[n:]
			if len(rest) == 0 {
				break
			}
		}
		pending = pending[:0]
		return nil
	}
	truncated, err := overlay.ReviewList(ctx, upper, overlay.ReviewOptions{UserXattr: true}, func(e guestproto.ReviewEntry) error {
		pending = append(pending, e)
		if len(pending) < guestproto.MaxReviewBatch {
			return nil
		}
		return flush(false, false)
	})
	if err != nil {
		return err
	}
	return flush(true, truncated)
}

// errBadPathList is the error of a path list that is not a JSON array of
// strings. It does not quote the list.
var errBadPathList = errors.New("the path list is not a JSON array of strings")

// readReviewGetPaths reads the path list of "sandpit-vmm review-get": a
// JSON array of strings of at most maxReviewGetInput bytes. Only white
// space can follow the array. It refuses more than
// guestproto.MaxReviewGetPaths paths, and a path that
// guestproto.CleanReviewPath refuses. It reads one path at a time, so it
// stops at the first path over the limit. The errors do not quote the
// paths.
func readReviewGetPaths(r io.Reader) ([]string, error) {
	lr := &io.LimitedReader{R: r, N: maxReviewGetInput + 1}
	bad := func(err error) ([]string, error) {
		if lr.N <= 0 {
			return nil, fmt.Errorf("the path list has more than %d bytes", maxReviewGetInput)
		}
		return nil, err
	}
	dec := json.NewDecoder(lr)
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('[') {
		return bad(errBadPathList)
	}
	paths := []string{}
	for dec.More() {
		if len(paths) == guestproto.MaxReviewGetPaths {
			return bad(fmt.Errorf("the path list has more than %d paths", guestproto.MaxReviewGetPaths))
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return bad(errBadPathList)
		}
		var p string
		if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &p) != nil {
			return bad(errBadPathList)
		}
		if _, err := guestproto.CleanReviewPath(p); err != nil {
			return bad(fmt.Errorf("path %d of the path list: %w", len(paths), err))
		}
		paths = append(paths, p)
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim(']') {
		return bad(errBadPathList)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return bad(errBadPathList)
	}
	if lr.N <= 0 {
		return bad(nil)
	}
	return paths, nil
}

// listFlag is a flag that can come more than once.
type listFlag []string

func (l *listFlag) String() string { return strings.Join(*l, ",") }

func (l *listFlag) Set(v string) error {
	*l = append(*l, v)
	return nil
}

// runRemove removes folders. The driver starts it in the outer user
// namespace when the daemon has no root, because the files of a sandbox
// disk can belong to subordinate IDs.
func runRemove(args []string) int {
	fs := flag.NewFlagSet("rm", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "usage: sandpit-vmm rm -- <dir>...")
		return 2
	}
	if err := enterNamespace(); err != nil {
		return fail(err)
	}
	code := 0
	for _, d := range fs.Args() {
		if err := checkAbs(d); err != nil {
			code = fail(err)
			continue
		}
		if err := os.RemoveAll(d); err != nil {
			code = fail(err)
		}
	}
	return code
}

// runDiskUsage prints the bytes that the files under one folder use on the
// disk, as a decimal number. The driver starts it in the outer user
// namespace when the daemon has no root: there it has the rights of root
// over the files of all the IDs of a sandbox, so that it can read the
// folders that the daemon cannot read, for example a folder of guest root
// with mode 0700.
func runDiskUsage(args []string) int {
	fs := flag.NewFlagSet("du", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: sandpit-vmm du -- <dir>")
		return 2
	}
	if err := enterNamespace(); err != nil {
		return fail(err)
	}
	dir := fs.Arg(0)
	if err := checkAbs(dir); err != nil {
		return fail(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	n, _, err := diskusage.Measure(ctx, dir)
	if err != nil {
		return fail(err)
	}
	fmt.Println(n)
	return 0
}

// connectFD is the file descriptor on which "sandpit-vmm connect" sends the
// connected socket: a Unix socket that the driver gives.
const connectFD = 4

// connectTimeout limits the connect to the guest agent socket.
const connectTimeout = 10 * time.Second

// runConnect connects to a Unix socket and sends the connected socket to
// the driver. The driver starts it in the outer user namespace when the
// daemon has no root: the guest agent socket and its folder belong to guest
// root, a subordinate ID, and only a process with the rights of root in
// that namespace can connect.
func runConnect(args []string) int {
	fs := flag.NewFlagSet("connect", flag.ContinueOnError)
	path := fs.String("path", "", "the Unix socket")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *path == "" || fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: sandpit-vmm connect --path <socket>")
		return 2
	}
	if err := enterNamespace(); err != nil {
		return fail(err)
	}
	if err := checkAbs(*path); err != nil {
		return fail(err)
	}
	fd, err := connectNoFollow(*path, connectTimeout)
	if err != nil {
		return fail(err)
	}
	if err := unix.Sendmsg(connectFD, []byte{0}, unix.UnixRights(fd), nil, 0); err != nil {
		return fail(fmt.Errorf("send the connection: %w", err))
	}
	return 0
}

// connectNoFollow connects a stream socket to the Unix socket at p. It
// refuses a symbolic link and anything that is not a socket: the folder of
// the guest agent socket is in the control of the guest.
func connectNoFollow(p string, timeout time.Duration) (int, error) {
	pfd, err := unix.Open(p, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, &os.PathError{Op: "open", Path: p, Err: err}
	}
	defer unix.Close(pfd)
	var st unix.Stat_t
	if err := unix.Fstat(pfd, &st); err != nil {
		return -1, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFSOCK {
		return -1, fmt.Errorf("%s is not a socket", p)
	}
	s, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		return -1, err
	}
	err = unix.Connect(s, &unix.SockaddrUnix{Name: "/proc/self/fd/" + strconv.Itoa(pfd)})
	if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EINPROGRESS) {
		err = waitConnect(s, timeout)
	}
	if err != nil {
		unix.Close(s)
		return -1, &os.PathError{Op: "connect", Path: p, Err: err}
	}
	return s, nil
}

func waitConnect(s int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return unix.ETIMEDOUT
		}
		fds := []unix.PollFd{{Fd: int32(s), Events: unix.POLLOUT}}
		n, err := unix.Poll(fds, int(left/time.Millisecond)+1)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
		if n == 0 {
			continue
		}
		soErr, err := unix.GetsockoptInt(s, unix.SOL_SOCKET, unix.SO_ERROR)
		if err != nil {
			return err
		}
		if soErr != 0 {
			return unix.Errno(soErr)
		}
		return nil
	}
}

func checkAbs(p string) error {
	if !filepath.IsAbs(p) || filepath.Clean(p) != p || p == "/" {
		return fmt.Errorf("refusing the path %q: it must be an absolute clean path and not /", p)
	}
	return nil
}

// runProbe checks, in the namespaces that the driver made, that the helper
// can make a TAP device and mount an overlay in dir. It prints a
// vmmconf.ProbeResult as JSON.
func runProbe(args []string) int {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	dir := fs.String("dir", "", "an empty folder on the file system of the sandbox disks")
	rootless := fs.Bool("rootless", false, "mount the overlay with userxattr")
	krunMode := fs.Bool("krun", false, "check the libkrun helper instead (see runProbeKrun)")
	libkrun := fs.String("libkrun", "", "the libkrun.so.1 file, with --krun")
	libkrunfw := fs.String("libkrunfw", "", "the libkrunfw.so.5 file, with --krun")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dir == "" || *krunMode && (*libkrun == "" || *libkrunfw == "") {
		fmt.Fprintln(os.Stderr, "usage: sandpit-vmm probe --dir <dir> [--rootless]\n"+
			"       sandpit-vmm probe --krun --dir <dir> --libkrun <file> --libkrunfw <file>")
		return 2
	}
	if *krunMode {
		return runProbeKrun(*dir, *libkrun, *libkrunfw)
	}
	if err := enterNamespace(); err != nil {
		return fail(err)
	}
	var r vmmconf.ProbeResult
	r.Caps = hasSysAdmin()
	if err := makeMountsPrivate(); err != nil {
		r.Mounts = err.Error()
	}
	if fd, err := openTAP("probe0"); err != nil {
		r.TAP = err.Error()
	} else {
		unix.Close(fd)
	}
	if r.Mounts == "" {
		if err := probeOverlay(*dir, *rootless); err != nil {
			r.Overlay = err.Error()
		}
	}
	// The probe runs as root in its namespace, so it removes what it made.
	_ = clearDir(*dir)
	// The last check: the jail of the helper. After it, the probe can only
	// write to the open standard output. A helper of a root daemon needs
	// Landlock, as in the helper.
	abi, err := applyJail([]string{*dir}, !*rootless)
	if err != nil {
		r.Jail = err.Error()
	}
	r.LandlockABI = abi
	if err := json.NewEncoder(os.Stdout).Encode(r); err != nil {
		return fail(err)
	}
	return 0
}

func probeOverlay(dir string, userxattr bool) error {
	if err := checkAbs(dir); err != nil {
		return err
	}
	var paths [4]string
	for i, n := range []string{"lower", "upper", "work", "merged"} {
		paths[i] = filepath.Join(dir, n)
		if err := os.Mkdir(paths[i], 0o700); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(paths[0], "file"), []byte("x"), 0o600); err != nil {
		return err
	}
	if err := mountOverlay(paths[:1], paths[1], paths[2], paths[3], userxattr, 0, ""); err != nil {
		return err
	}
	defer unix.Unmount(paths[3], unix.MNT_DETACH)
	if err := os.WriteFile(filepath.Join(paths[3], "file"), []byte("y"), 0o600); err != nil {
		return fmt.Errorf("write through overlayfs: %w", err)
	}
	return nil
}
