package gvisor

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/overlay"
	"github.com/itbm-labs/sandpit/internal/userns"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// Review mode in the gVisor backend.
//
// In review mode, Mounts[0] of the spec has Review set: its source is the
// host workspace, the lower layer of the review overlay. The driver takes
// this mount out of the mounts of vmm.json and puts it in the review
// section (vmmconf.Review). The helper mounts the overlay on the host with
// <data>/review/upper as the upper layer, and runsc binds the merged view
// at the workspace path of the guest. The overlay keeps its attributes in
// the "user.overlay." namespace, also with root. Before the mount, the
// helper prunes the upper layer with the prune list of the spec
// (Spec.ReviewPrune), which the driver writes to the guest-files folder.
//
// The upper layer is on the host, so the driver can read it when the
// sandbox is stopped, and also while the sandbox runs
// (backend.LiveReviewReader). With root, the driver reads it in this
// process. With no root, "sandpit-vmm review-list" and "sandpit-vmm
// review-get" read it in the outer user namespace, where they have the
// rights of root over the files of all the IDs of the sandbox. All data in
// the upper layer comes from the guest, so it is untrusted.
//
// A read of a stopped sandbox holds the lock of the sandbox, so the sandbox
// cannot start. A read of a running sandbox does not hold it, so that a
// stop does not wait for a long list. This is safe:
//
//   - The driver only reads. The kernel does not allow a change of the
//     upper layer below a mounted overlay, but it allows reads.
//   - A write that returned in the guest is in the upper layer. runsc uses
//     the shared file access for the merged view, so it keeps no written
//     data, and overlayfs writes to the inode of the upper file.
//   - The sandbox can change the upper layer during the read. The walk of
//     the overlay package opens each name with O_NOFOLLOW from the file
//     descriptor of its parent folder, refuses another file system, opens a
//     file without a wait for a FIFO, and checks the inode after the open.
//     So a name that the sandbox swaps can only give another entry of the
//     upper layer, or an error, never a file of the host. The daemon checks
//     the content of a file against the SHA-256 of the list.

var _ backend.LiveReviewReader = (*driver)(nil)

// reviewMount returns the mount of spec that is the lower layer of the
// review overlay. checkSpec makes sure that only Mounts[0] can be one.
func reviewMount(spec *backend.Spec) (backend.Mount, bool) {
	for _, m := range spec.Mounts {
		if m.Review {
			return m, true
		}
	}
	return backend.Mount{}, false
}

// checkReviewMount checks mount i of a spec: only the first mount can be
// the lower layer of the review overlay, and that mount must be
// read-only.
func checkReviewMount(i int, m backend.Mount) error {
	if !m.Review {
		return nil
	}
	if i != 0 {
		return fmt.Errorf("mount %d (%s to %s): only the first mount can be the lower layer of the review overlay", i, m.Source, m.Destination)
	}
	if !m.ReadOnly {
		return fmt.Errorf("mount %d (%s to %s) is the lower layer of the review overlay, so it must be read-only", i, m.Source, m.Destination)
	}
	return nil
}

// splitReviewMount returns the mounts of spec without the review mount,
// and the review section of vmm.json. The review section is nil when the
// sandbox is not in review mode.
func splitReviewMount(spec *backend.Spec) ([]backend.Mount, *vmmconf.Review) {
	m, ok := reviewMount(spec)
	if !ok {
		return spec.Mounts, nil
	}
	rest := make([]backend.Mount, 0, len(spec.Mounts)-1)
	for _, x := range spec.Mounts {
		if !x.Review {
			rest = append(rest, x)
		}
	}
	return rest, &vmmconf.Review{Lower: filepath.Clean(m.Source), Target: m.Destination}
}

// ReviewList writes the entries of the upper layer of the review overlay
// of the sandbox id to w, as guestproto.ReviewBatch frames: the stream of
// guestproto.OpReviewList. The sandbox can run. A sandbox that has no upper
// layer yet gives an empty list. After an error, the stream has no last
// batch. It implements backend.LiveReviewReader.
func (d *driver) ReviewList(ctx context.Context, id string, w io.Writer) error {
	return d.planReviewList(ctx, id, w, true)
}

// ReviewScan is ReviewList with no SHA-256 of the files. It implements
// backend.LiveReviewReader.
func (d *driver) ReviewScan(ctx context.Context, id string, w io.Writer) error {
	return d.planReviewList(ctx, id, w, false)
}

func (d *driver) planReviewList(ctx context.Context, id string, w io.Writer, hash bool) error {
	if _, _, err := d.dirs(id); err != nil {
		return err
	}
	plan, err := userns.NewPlan()
	if err != nil {
		return err
	}
	return d.reviewList(ctx, id, w, hash, plan)
}

// ReviewBoot writes the list that the helper made at the last start
// (overlay.WriteBootList). The file is in a folder that the guest does not
// see, and has the frames of the stream. It implements
// backend.LiveReviewReader.
func (d *driver) ReviewBoot(_ context.Context, id string, w io.Writer) error {
	data, _, err := d.dirs(id)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(data, vmmconf.ReviewDir, guestproto.ReviewBootName), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(w, f)
	return err
}

// ReviewGet writes a tar stream of the named entries of the upper layer of
// the review overlay of the sandbox id to w, in the sequence of paths: the
// stream of guestproto.OpReviewGet (overlay.ReviewTar). The sandbox can
// run. It implements backend.LiveReviewReader.
//
// It refuses more than guestproto.MaxReviewGetPaths paths, and a path that
// guestproto.CleanReviewPath refuses. It never follows a symbolic link in
// the upper layer.
func (d *driver) ReviewGet(ctx context.Context, id string, paths []string, w io.Writer) error {
	if _, _, err := d.dirs(id); err != nil {
		return err
	}
	plan, err := userns.NewPlan()
	if err != nil {
		return err
	}
	return d.reviewGet(ctx, id, paths, w, plan)
}

// reviewList is ReviewList, or ReviewScan without hash, with the plan of
// the daemon user. A rootless plan uses sandpit-vmm, a root plan this
// process.
func (d *driver) reviewList(ctx context.Context, id string, w io.Writer, hash bool, plan userns.Plan) error {
	upper, ok, unlock, err := d.lockReview(id)
	if err != nil {
		return err
	}
	defer unlock()
	if !ok {
		// The sandbox has not written to the workspace yet.
		_, err := guestproto.WriteReviewBatch(w, nil, true, false)
		return err
	}
	if !plan.Rootless {
		o := overlay.ReviewOptions{UserXattr: true}
		if !hash {
			o.HashBudget = -1
		}
		_, err := overlay.WriteReviewList(ctx, upper, o, w)
		return err
	}
	pj, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	args := []string{"review-list", "--src=" + upper, "--plan=" + string(pj)}
	if !hash {
		args = append(args, "--no-hash")
	}
	return d.reviewWithVMM(ctx, plan, nil, w, args...)
}

// reviewGet is ReviewGet with the plan of the daemon user. A rootless plan
// uses sandpit-vmm, a root plan this process.
func (d *driver) reviewGet(ctx context.Context, id string, paths []string, w io.Writer, plan userns.Plan) error {
	if len(paths) > guestproto.MaxReviewGetPaths {
		return fmt.Errorf("the request has %d paths; the limit is %d", len(paths), guestproto.MaxReviewGetPaths)
	}
	for i, p := range paths {
		if _, err := guestproto.CleanReviewPath(p); err != nil {
			return fmt.Errorf("path %d of the request: %w", i, err)
		}
	}
	upper, ok, unlock, err := d.lockReview(id)
	if err != nil {
		return err
	}
	defer unlock()
	if !ok {
		if len(paths) > 0 {
			return fmt.Errorf("the review overlay of sandbox %s has no entries", id)
		}
		return tar.NewWriter(w).Close()
	}
	if !plan.Rootless {
		// The tar writer makes many small writes, and w is a pipe.
		bw := bufio.NewWriterSize(w, reviewBuffer)
		if err := overlay.ReviewTar(ctx, upper, paths, true, bw); err != nil {
			return err
		}
		return bw.Flush()
	}
	pj, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	return d.reviewWithVMM(ctx, plan, newPathListReader(paths), w, "review-get", "--src="+upper, "--plan="+string(pj))
}

// reviewBuffer is the size of the buffer of the tar stream of reviewGet.
const reviewBuffer = 256 << 10

// lockReview prepares a read of the review overlay of the sandbox id. It
// returns the upper layer folder, and a function to call after the read.
// For a stopped sandbox, it holds the lock of the sandbox until then. For a
// running sandbox, it holds no lock. ok is false when the sandbox has no
// upper layer yet. It refuses a sandbox with no data folder. When it
// returns an error, it does not hold the lock.
func (d *driver) lockReview(id string) (upper string, ok bool, unlock func(), err error) {
	data, _, err := d.dirs(id)
	if err != nil {
		return "", false, nil, err
	}
	unlock = d.lock(id)
	fail := func(err error) (string, bool, func(), error) {
		unlock()
		return "", false, nil, err
	}
	if st, _ := d.status(id); st.State == backend.StateRunning {
		unlock()
		unlock = func() {}
	}
	switch fi, err := os.Lstat(data); {
	case errors.Is(err, fs.ErrNotExist):
		return fail(fmt.Errorf("sandbox %s has no disk", id))
	case err != nil:
		return fail(err)
	case !fi.IsDir():
		return fail(fmt.Errorf("the disk of sandbox %s is not a folder", id))
	}
	upper = filepath.Join(data, vmmconf.ReviewDir, vmmconf.UpperDir)
	switch fi, err := os.Lstat(upper); {
	case errors.Is(err, fs.ErrNotExist):
		return upper, false, unlock, nil
	case err != nil:
		return fail(err)
	case !fi.IsDir():
		return fail(fmt.Errorf("the upper layer of the review overlay of sandbox %s is not a folder", id))
	}
	return upper, true, unlock, nil
}

// reviewWithVMM runs a review command of sandpit-vmm as the user of plan,
// with stdin as its standard input, and copies its standard output to w.
// When w fails, the error of w is the result.
func (d *driver) reviewWithVMM(ctx context.Context, plan userns.Plan, stdin io.Reader, w io.Writer, args ...string) error {
	vmmPath, err := findBinary("sandpit-vmm", d.opts.VMMPath)
	if err != nil {
		return err
	}
	out := &countWriter{w: w}
	err = runVMMStream(ctx, vmmPath, plan, streamIO{stdin: stdin, stdout: out}, args...)
	if out.err != nil {
		// The reader stopped first, so the command got a broken pipe.
		return out.err
	}
	return err
}

// pathListReader gives the standard input of "sandpit-vmm review-get": the
// paths as one JSON array, then a newline. It encodes one path at a time,
// so the whole list is never in memory. ReviewGet checks the paths first,
// so the input is never larger than the limit of review-get (package vmm,
// maxReviewGetInput): at most guestproto.MaxReviewGetPaths paths, each with
// at most 6 bytes of JSON for each byte of the path.
type pathListReader struct {
	paths []string
	// next is the index of the next path, or -1 before the "[".
	next int
	buf  bytes.Buffer
	enc  *json.Encoder
}

func newPathListReader(paths []string) *pathListReader {
	r := &pathListReader{paths: paths, next: -1}
	r.enc = json.NewEncoder(&r.buf)
	// Fewer escapes make a shorter input.
	r.enc.SetEscapeHTML(false)
	return r
}

func (r *pathListReader) Read(p []byte) (int, error) {
	for r.buf.Len() == 0 {
		switch {
		case r.next < 0:
			r.buf.WriteByte('[')
		case r.next < len(r.paths):
			if r.next > 0 {
				r.buf.WriteByte(',')
			}
			if err := r.enc.Encode(r.paths[r.next]); err != nil {
				return 0, err
			}
			// Encode adds a newline; JSON allows it between the items,
			// but the input is shorter without it.
			r.buf.Truncate(r.buf.Len() - 1)
		case r.next == len(r.paths):
			r.buf.WriteString("]\n")
		default:
			return 0, io.EOF
		}
		r.next++
	}
	return r.buf.Read(p)
}
