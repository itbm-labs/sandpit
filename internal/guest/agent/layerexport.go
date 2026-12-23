//go:build linux

package agent

import (
	"archive/tar"
	"errors"
	"net"
	"sync"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/overlay"
)

// The layer export of an export VM.
//
// In an export VM, stage 0 mounts the read-write disk of a stopped sandbox
// read-only (see vminit_export_linux.go). guestproto.OpLayerExport then
// writes the changes of the disk as one OCI layer: overlay.WriteLayer reads
// the upper layer of the root overlay with the "trusted.overlay."
// attributes, because stage 0 of the sandbox mounted the overlay as root
// with no "userxattr" option. The tar stream goes to the daemon in
// guestproto.FrameLayerData frames (guestproto.LayerWriter), and a
// guestproto.FrameLayerEnd frame ends it with the counts or the error.
//
// The owners in the layer are the owners on the disk, which are guest IDs.
// The parser of the disk thus runs in the VM, and the daemon gets only a
// tar stream, which it parses again. Only an export VM lists
// guestproto.FeatureLayerExport (see featureList). A sandbox refuses the
// call.
//
// The request names the guest paths to leave out (Request.Exclude). The
// agent checks them with guestproto.CheckLayerExclude before the OK
// answer. The request has no size limits: the daemon stops the copy at its
// own byte limit, and it checks the entry count of the end frame. The
// guest has a fixed entry limit, exportMaxEntries.

// exportMaxEntries is the largest number of tar entries of a layer. It is
// the same as savelayer.DefaultMaxEntries, the limit of the daemon. It is a
// variable for the tests.
var exportMaxEntries int64 = 2_000_000

// layerExport handles guestproto.OpLayerExport.
func (a *agent) layerExport(req guestproto.Request, st net.Conn) {
	t := a.opts.export
	if t == nil {
		_ = guestproto.WriteJSON(st, notSupported(guestproto.OpLayerExport))
		return
	}
	if err := guestproto.CheckLayerExclude(req.Exclude); err != nil {
		_ = guestproto.WriteJSON(st, errResp("%v", err))
		return
	}
	upper, err := t.upper()
	if err != nil {
		_ = guestproto.WriteJSON(st, errResp("%v", err))
		return
	}
	if !t.begin() {
		_ = guestproto.WriteJSON(st, errResp("an export already runs in this export VM"))
		return
	}
	// The export VM is free again before the end frame goes out, so that
	// the daemon can start the next export as soon as it reads the end.
	var once sync.Once
	release := func() { once.Do(t.end) }
	defer release()
	if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
		return
	}
	// The daemon sends nothing after the request, so the context of the
	// review calls also fits here: it ends when the daemon closes the
	// stream, or when the agent shuts down.
	ctx, cancel := a.reviewContext(st)
	defer cancel()
	lw := guestproto.NewLayerWriter(st)
	var stats overlay.LayerStats
	if upper == "" {
		// The sandbox made no changes: the layer is an empty tar stream.
		a.log.printf("layer.export: the disk has no upper layer; the layer is empty")
		err = tar.NewWriter(lw).Close()
	} else {
		a.log.printf("layer.export: writing the layer with %d exclusions", len(req.Exclude))
		stats, err = overlay.WriteLayer(ctx, upper, overlay.LayerOptions{
			Exclude:    req.Exclude,
			MaxEntries: exportMaxEntries,
		}, lw)
	}
	if ctx.Err() != nil {
		a.log.printf("layer.export: the stream closed before the end of the layer")
		return
	}
	end := guestproto.LayerEnd{OK: err == nil, Entries: stats.Entries, Skipped: stats.Skipped}
	if err != nil {
		a.log.printf("layer.export: %v", err)
		end.Error = err.Error()
		switch {
		case errors.Is(err, overlay.ErrRedirect):
			end.Code = guestproto.LayerCodeRedirect
		case errors.Is(err, overlay.ErrLimit):
			end.Code = guestproto.LayerCodeLimit
		}
	}
	release()
	if err := lw.End(end); err != nil {
		a.log.printf("layer.export: write the end of the layer: %v", err)
		return
	}
	if end.OK {
		a.log.printf("layer.export: wrote %d entries and %d bytes; skipped %d entries", stats.Entries, lw.Bytes(), len(stats.Skipped))
	}
}
