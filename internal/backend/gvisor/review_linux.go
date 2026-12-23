package gvisor

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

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
// sandbox is stopped (backend.ReviewReader). With root, the driver reads
// it in this process. With no root, "sandpit-vmm review-list" and
// "sandpit-vmm review-get" read it in the outer user namespace, where they
// have the rights of root over the files of all the IDs of the sandbox.
// The driver holds the lock of the sandbox while it reads, so the sandbox
// cannot start, and it refuses a running sandbox. All data in the upper
// layer comes from the guest, so it is untrusted.

var _ backend.ReviewReader = (*driver)(nil)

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
// of the stopped sandbox id to w, as guestproto.ReviewBatch frames: the
// stream of guestproto.OpReviewList. A sandbox that has no upper layer yet
// gives an empty list. It implements backend.ReviewReader.
//
// It refuses a running sandbox. It holds the lock of the sandbox while it
// reads. After an error, the stream has no last batch.
func (d *driver) ReviewList(ctx context.Context, id string, w io.Writer) error {
	if _, _, err := d.dirs(id); err != nil {
		return err
	}
	plan, err := userns.NewPlan()
	if err != nil {
		return err
	}
	return d.reviewList(ctx, id, w, plan)
}

// ReviewGet writes a tar stream of the named entries of the upper layer of
// the review overlay of the stopped sandbox id to w, in the sequence of
// paths: the stream of guestproto.OpReviewGet (overlay.ReviewTar). It
// implements backend.ReviewReader.
//
// It refuses more than guestproto.MaxReviewGetPaths paths, a path that
// guestproto.CleanReviewPath refuses, and a running sandbox. It holds the
// lock of the sandbox while it reads. It never follows a symbolic link in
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

// reviewList is ReviewList with the plan of the daemon user. A rootless
// plan uses sandpit-vmm, a root plan this process.
func (d *driver) reviewList(ctx context.Context, id string, w io.Writer, plan userns.Plan) error {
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
		return writeReviewList(ctx, upper, w)
	}
	pj, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	return d.reviewWithVMM(ctx, plan, nil, w, "review-list", "--src="+upper, "--plan="+string(pj))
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
		return overlay.ReviewTar(ctx, upper, paths, true, w)
	}
	pj, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	return d.reviewWithVMM(ctx, plan, newPathListReader(paths), w, "review-get", "--src="+upper, "--plan="+string(pj))
}

// lockReview takes the lock of the sandbox id for a read of its review
// overlay, and returns the upper layer folder and a function that releases
// the lock. ok is false when the sandbox has no upper layer yet. It
// refuses a running sandbox and a sandbox with no data folder. When it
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
		return fail(fmt.Errorf("sandbox %s is running; the driver reads the review overlay only of a stopped sandbox", id))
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

// writeReviewList writes the entries of the upper layer at upper to w as
// guestproto.ReviewBatch frames (overlay.ReviewList with the
// "user.overlay." attributes), as "sandpit-vmm review-list" does. The list
// stops at guestproto.MaxReviewEntries entries, and the last batch then
// has Truncated set. After an error, the stream has no last batch.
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
