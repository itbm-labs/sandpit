package driverplugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"google.golang.org/grpc"

	"github.com/itbm-labs/sandpit/pkg/driverplugin/internal/driverpb"
)

// Client is the daemon side of the protocol: a Driver over the gRPC
// connection to a plug-in. It also implements the optional interfaces.
// Call Info first to learn which optional methods the plug-in supports;
// the others fail with an error that wraps ErrUnsupported.
//
// Client checks each request before it sends it, and checks and cleans
// each reply: it refuses a message above MaxReplySize, a field above its
// limit, and a reply that the protocol does not allow. Text from the
// plug-in (Check, Status.Message, errors and ExportStats.Skipped) is
// clean: no control characters, at most the limit of the field. The
// daemon must still check the endpoint paths before it connects to them.
//
// A Client is safe for concurrent use.
type Client struct {
	rpc  driverpb.DriverServiceClient
	opts []grpc.CallOption
}

// NewClient returns a client on the connection conn to a plug-in. The
// go-plugin client makes one with Dispense(PluginName); a test can make
// one on its own connection.
func NewClient(conn grpc.ClientConnInterface) *Client {
	return &Client{
		rpc: driverpb.NewDriverServiceClient(conn),
		opts: []grpc.CallOption{
			grpc.MaxCallRecvMsgSize(MaxReplySize),
			grpc.MaxCallSendMsgSize(MaxRequestSize),
		},
	}
}

var (
	_ Driver         = (*Client)(nil)
	_ ChangeExporter = (*Client)(nil)
	_ ReviewReader   = (*Client)(nil)
	_ DiskBuilder    = (*Client)(nil)
	_ TreeRemover    = (*Client)(nil)
	_ DiskMover      = (*Client)(nil)
)

// errBadID is the error of a sandbox ID that is not valid.
func errBadID() error { return invalidf("the sandbox ID must be 12 lower-case hex digits") }

// Info gives the plug-in the host information, and returns the checked
// information of the plug-in. It fails when the plug-in has another
// protocol version.
func (c *Client) Info(ctx context.Context, host Host) (Info, error) {
	req, err := hostToProto(host)
	if err != nil {
		return Info{}, err
	}
	r, err := c.rpc.Info(ctx, req, c.opts...)
	if err != nil {
		return Info{}, fromStatus(ctx, err)
	}
	return infoFromProto(r)
}

// Check asks the plug-in if the backend works. When the call fails, the
// result is not available, and Reason tells why.
func (c *Client) Check(ctx context.Context) Check {
	r, err := c.rpc.Check(ctx, &driverpb.CheckRequest{}, c.opts...)
	if err != nil {
		return Check{Reason: cleanText("the driver plug-in did not answer the check: "+fromStatus(ctx, err).Error(), MaxText)}
	}
	return checkFromProto(r)
}

// Prepare makes the disk of a new sandbox.
func (c *Client) Prepare(ctx context.Context, spec *Spec) error {
	p, err := specToProto(spec)
	if err != nil {
		return err
	}
	_, err = c.rpc.Prepare(ctx, &driverpb.PrepareRequest{Spec: p}, c.opts...)
	return fromStatus(ctx, err)
}

// Start starts the helper and the guest of a sandbox.
func (c *Client) Start(ctx context.Context, spec *Spec) error {
	p, err := specToProto(spec)
	if err != nil {
		return err
	}
	_, err = c.rpc.Start(ctx, &driverpb.StartRequest{Spec: p}, c.opts...)
	return fromStatus(ctx, err)
}

// Stop stops a sandbox. The timeout is at most MaxStopTimeout.
func (c *Client) Stop(ctx context.Context, id string, timeout time.Duration) error {
	if !ValidID(id) {
		return errBadID()
	}
	if timeout < 0 || timeout > MaxStopTimeout {
		return invalidf("the stop timeout must be 0 to %s", MaxStopTimeout)
	}
	_, err := c.rpc.Stop(ctx, &driverpb.StopRequest{Id: id, TimeoutMs: timeout.Milliseconds()}, c.opts...)
	return fromStatus(ctx, err)
}

// Remove deletes the disk of a stopped sandbox.
func (c *Client) Remove(ctx context.Context, id string) error {
	if !ValidID(id) {
		return errBadID()
	}
	_, err := c.rpc.Remove(ctx, &driverpb.RemoveRequest{Id: id}, c.opts...)
	return fromStatus(ctx, err)
}

// Status returns the run status of a sandbox.
func (c *Client) Status(ctx context.Context, id string) (Status, error) {
	if !ValidID(id) {
		return Status{}, errBadID()
	}
	r, err := c.rpc.Status(ctx, &driverpb.StatusRequest{Id: id}, c.opts...)
	if err != nil {
		return Status{}, fromStatus(ctx, err)
	}
	return statusFromProto(r)
}

// Endpoints returns the sockets of a running sandbox. The paths are
// absolute and have no control character. The caller must check that they
// are in the runtime folder of the sandbox.
func (c *Client) Endpoints(ctx context.Context, id string) (Endpoints, error) {
	if !ValidID(id) {
		return Endpoints{}, errBadID()
	}
	r, err := c.rpc.Endpoints(ctx, &driverpb.EndpointsRequest{Id: id}, c.opts...)
	if err != nil {
		return Endpoints{}, fromStatus(ctx, err)
	}
	return endpointsFromProto(r)
}

// DiskUsage returns the bytes that the disk of a sandbox uses.
func (c *Client) DiskUsage(ctx context.Context, id string) (int64, error) {
	if !ValidID(id) {
		return 0, errBadID()
	}
	r, err := c.rpc.DiskUsage(ctx, &driverpb.DiskUsageRequest{Id: id}, c.opts...)
	if err != nil {
		return 0, fromStatus(ctx, err)
	}
	if r.GetBytes() < 0 {
		return 0, invalidf("the plug-in sent a negative disk usage")
	}
	return r.GetBytes(), nil
}

// UnpackLayers unpacks image layers into dst.
func (c *Client) UnpackLayers(ctx context.Context, layers []string, dst string) error {
	if err := checkLayers(layers, dst); err != nil {
		return err
	}
	_, err := c.rpc.UnpackLayers(ctx, &driverpb.UnpackLayersRequest{Layers: layers, Dst: dst}, c.opts...)
	return fromStatus(ctx, err)
}

// ExportChanges writes the changes of a stopped sandbox to w. It stops
// with an error that wraps ErrLimit when the plug-in sends more than
// o.MaxBytes bytes. It returns the counts that the plug-in sends, also
// with an error.
func (c *Client) ExportChanges(ctx context.Context, id string, o ExportOptions, w io.Writer) (ExportStats, error) {
	req, err := exportToProto(id, o)
	if err != nil {
		return ExportStats{}, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	st, err := c.rpc.ExportChanges(ctx, req, c.opts...)
	if err != nil {
		return ExportStats{}, fromStatus(ctx, err)
	}
	var (
		stats    ExportStats
		gotStats bool
		n        int64
	)
	for {
		m, err := st.Recv()
		if errors.Is(err, io.EOF) {
			if !gotStats {
				return stats, invalidf("the plug-in sent no export counts")
			}
			return stats, nil
		}
		if err != nil {
			return stats, fromStatus(ctx, err)
		}
		switch p := m.GetPart().(type) {
		case *driverpb.ExportChangesResponse_Data:
			if gotStats {
				return stats, invalidf("the plug-in sent data after the export counts")
			}
			if len(p.Data) > ChunkSize {
				return stats, invalidf("the plug-in sent a part of %d bytes; the limit is %d", len(p.Data), ChunkSize)
			}
			n += int64(len(p.Data))
			if o.MaxBytes > 0 && n > o.MaxBytes {
				return stats, fmt.Errorf("the plug-in sent more than %d bytes of changes: %w", o.MaxBytes, ErrLimit)
			}
			if _, err := w.Write(p.Data); err != nil {
				return stats, err
			}
		case *driverpb.ExportChangesResponse_Stats:
			if gotStats {
				return stats, invalidf("the plug-in sent the export counts twice")
			}
			if stats, err = statsFromProto(p.Stats); err != nil {
				return ExportStats{}, err
			}
			gotStats = true
		default:
			return stats, invalidf("the plug-in sent an export message that is not known")
		}
	}
}

// ReviewList writes the entries of the review overlay of a stopped
// sandbox to w.
func (c *Client) ReviewList(ctx context.Context, id string, w io.Writer) error {
	if !ValidID(id) {
		return errBadID()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	st, err := c.rpc.ReviewList(ctx, &driverpb.ReviewListRequest{Id: id}, c.opts...)
	if err != nil {
		return fromStatus(ctx, err)
	}
	return copyStream(ctx, w, func() ([]byte, error) {
		m, err := st.Recv()
		return m.GetData(), err
	})
}

// ReviewGet writes a tar stream of the named entries of the review
// overlay of a stopped sandbox to w.
func (c *Client) ReviewGet(ctx context.Context, id string, paths []string, w io.Writer) error {
	if !ValidID(id) {
		return errBadID()
	}
	if err := checkReviewPaths(paths); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	st, err := c.rpc.ReviewGet(ctx, &driverpb.ReviewGetRequest{Id: id, Paths: paths}, c.opts...)
	if err != nil {
		return fromStatus(ctx, err)
	}
	return copyStream(ctx, w, func() ([]byte, error) {
		m, err := st.Recv()
		return m.GetData(), err
	})
}

// copyStream writes the data of each message of a stream to w until the
// end of the stream.
func copyStream(ctx context.Context, w io.Writer, recv func() ([]byte, error)) error {
	for {
		b, err := recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fromStatus(ctx, err)
		}
		if len(b) > ChunkSize {
			return invalidf("the plug-in sent a part of %d bytes; the limit is %d", len(b), ChunkSize)
		}
		if _, err := w.Write(b); err != nil {
			return err
		}
	}
}

// BuildDisk makes the base disk of a template.
func (c *Client) BuildDisk(ctx context.Context, layers []Layer, dst string) error {
	req, err := layersToProto(layers, dst)
	if err != nil {
		return err
	}
	_, err = c.rpc.BuildDisk(ctx, req, c.opts...)
	return fromStatus(ctx, err)
}

// RemoveTree removes a folder that can hold files of subordinate IDs.
func (c *Client) RemoveTree(ctx context.Context, dir string) error {
	if err := checkHostPath("the folder", dir, false); err != nil {
		return err
	}
	_, err := c.rpc.RemoveTree(ctx, &driverpb.RemoveTreeRequest{Dir: dir}, c.opts...)
	return fromStatus(ctx, err)
}

// DiskFile returns the path of the disk image file of a sandbox.
func (c *Client) DiskFile(ctx context.Context, id string) (string, error) {
	if !ValidID(id) {
		return "", errBadID()
	}
	r, err := c.rpc.DiskFile(ctx, &driverpb.DiskFileRequest{Id: id}, c.opts...)
	if err != nil {
		return "", fromStatus(ctx, err)
	}
	if err := checkReplyPath("the disk file", r.GetPath()); err != nil {
		return "", err
	}
	return r.GetPath(), nil
}
