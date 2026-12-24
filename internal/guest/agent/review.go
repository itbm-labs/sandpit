//go:build linux

package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"syscall"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/overlay"
)

// Review mode in the guest.
//
// In review mode, Config.Review names the workspace and the read-only view
// of the upper layer of the overlay (normally guestproto.ReviewUpperDir).
// The backend makes the overlay: stage 0 of sandpit-init in a microVM (see
// vminit_linux.go), and the helper on the host in the gVisor backend. The
// guest agent only reads the upper layer for the daemon, with the overlay
// package:
//
//   - guestproto.OpReviewList writes the entries of the upper layer as
//     guestproto.ReviewBatch frames (overlay.ReviewList). The list stops at
//     guestproto.MaxReviewEntries entries, and the last batch then has
//     Truncated set. With Request.NoHash, the agent does not read the
//     files, and the entries have no SHA-256.
//   - guestproto.OpReviewBoot writes the list that stage 0 made at the start
//     of the sandbox (overlay.WriteBootList). Only a microVM has it: the
//     daemon reads the list of a gVisor sandbox on the host.
//   - guestproto.OpReviewGet writes a tar stream of the entries of
//     Request.Paths, in the sequence of the request (overlay.ReviewTar). It
//     takes at most guestproto.MaxReviewGetPaths paths, and each path must
//     pass guestproto.CleanReviewPath.
//
// Both calls check the request and the upper layer before the OK answer.
// After the OK answer, an error cannot go to the daemon in the stream. The
// agent then logs the error and closes the stream early: the last batch,
// or the end of the tar stream, does not come, so the daemon refuses the
// data.
//
// The upper layer is guest data, so the daemon treats all of it as
// untrusted.

// reviewMaxEntries is the largest number of entries of one list. It is a
// variable for the tests.
var reviewMaxEntries = guestproto.MaxReviewEntries

// reviewDrainLimit is the largest number of bytes that the agent reads and
// ignores on a review stream after the request. The daemon sends nothing
// after the request.
const reviewDrainLimit = 1 << 20

func init() {
	registerFeature(guestproto.FeatureReview)
	registerFeature(guestproto.FeatureReviewScan)
}

// reviewList handles guestproto.OpReviewList.
func (a *agent) reviewList(req guestproto.Request, st net.Conn) {
	upper, userXattr, err := a.reviewUpper()
	if err != nil {
		_ = guestproto.WriteJSON(st, errResp("%v", err))
		return
	}
	if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
		return
	}
	ctx, cancel := a.reviewContext(st)
	defer cancel()
	o := overlay.ReviewOptions{UserXattr: userXattr, MaxEntries: reviewMaxEntries}
	if req.NoHash {
		o.HashBudget = -1
	}
	truncated, err := overlay.WriteReviewList(ctx, upper, o, st)
	switch {
	case err != nil && ctx.Err() != nil:
		a.log.printf("review.list: the stream closed before the end of the list")
	case err != nil:
		a.log.printf("review.list: %v", err)
	case truncated:
		a.log.printf("review.list: the upper layer has more than %d entries; the list stops there", reviewMaxEntries)
	}
}

// reviewBoot handles guestproto.OpReviewBoot. It sends the file of stage 0
// as it is: the file already has the frames of the stream.
func (a *agent) reviewBoot(st net.Conn) {
	f, err := a.openBootList()
	if err != nil {
		_ = guestproto.WriteJSON(st, errResp("%v", err))
		return
	}
	defer f.Close()
	if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
		return
	}
	ctx, cancel := a.reviewContext(st)
	defer cancel()
	if _, err := io.Copy(st, f); err != nil && ctx.Err() == nil {
		a.log.printf("review.boot: %v", err)
	}
}

// openBootList opens the list of stage 0. Only root can write its folder
// (guestproto.ReviewDir).
func (a *agent) openBootList() (*os.File, error) {
	if a.cfg.Review == nil {
		return nil, errors.New("this sandbox is not in review mode")
	}
	f, err := os.OpenFile(a.sys.path(path.Join(guestproto.ReviewDir, guestproto.ReviewBootName)), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, errors.New("this sandbox has no list of the upper layer of its start")
	case err != nil:
		return nil, fmt.Errorf("the list of the upper layer of the start: %w", err)
	}
	return f, nil
}

// reviewGet handles guestproto.OpReviewGet.
func (a *agent) reviewGet(req guestproto.Request, st net.Conn) {
	upper, userXattr, err := a.reviewUpper()
	if err == nil {
		err = checkReviewPaths(req.Paths)
	}
	if err != nil {
		_ = guestproto.WriteJSON(st, errResp("%v", err))
		return
	}
	if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
		return
	}
	ctx, cancel := a.reviewContext(st)
	defer cancel()
	err = overlay.ReviewTar(ctx, upper, req.Paths, userXattr, st)
	switch {
	case err != nil && ctx.Err() != nil:
		a.log.printf("review.get: the stream closed before the end of the tar stream")
	case err != nil:
		a.log.printf("review.get: %v", err)
	}
}

// reviewUpper returns the real path of the view of the upper layer, and
// the UserXattr setting. It refuses a sandbox that is not in review mode,
// and an upper layer that is not a folder.
func (a *agent) reviewUpper() (string, bool, error) {
	rc := a.cfg.Review
	if rc == nil {
		return "", false, errors.New("this sandbox is not in review mode")
	}
	p := rc.Upper
	if p == "" {
		p = guestproto.ReviewUpperDir
	}
	p, err := cleanGuestPath(p)
	if err != nil {
		return "", false, fmt.Errorf("the review configuration: %w", err)
	}
	upper := a.sys.path(p)
	fi, err := os.Stat(upper)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", false, fmt.Errorf("the upper layer of the review overlay is not at %s", p)
	case err != nil:
		return "", false, fmt.Errorf("the upper layer of the review overlay: %w", err)
	case !fi.IsDir():
		return "", false, fmt.Errorf("the upper layer of the review overlay at %s is not a folder", p)
	}
	return upper, rc.UserXattr, nil
}

// checkReviewPaths checks the paths of an OpReviewGet request before the
// OK answer. The errors do not quote the paths.
func checkReviewPaths(paths []string) error {
	if len(paths) > guestproto.MaxReviewGetPaths {
		return fmt.Errorf("the request has %d paths; the limit is %d", len(paths), guestproto.MaxReviewGetPaths)
	}
	for i, p := range paths {
		if _, err := guestproto.CleanReviewPath(p); err != nil {
			return fmt.Errorf("path %d of the request: %w", i, err)
		}
	}
	return nil
}

// reviewContext returns a context for a review call on the stream st, and
// a function that the call runs when it ends. The context ends when the
// daemon closes the stream or when the agent shuts down. The daemon sends
// nothing after the request, so a read that ends also ends the context.
// The stream then closes on this side too, so that a write that waits for
// the daemon stops. Thus a long list stops when the daemon no longer
// reads it.
func (a *agent) reviewContext(st net.Conn) (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(st, reviewDrainLimit))
		cancel()
	}()
	go func() {
		select {
		case <-a.quit:
			cancel()
		case <-ctx.Done():
		}
		_ = st.Close()
	}()
	return ctx, func() {
		cancel()
		// Stop the read of the first goroutine.
		_ = st.SetReadDeadline(time.Now())
	}
}
