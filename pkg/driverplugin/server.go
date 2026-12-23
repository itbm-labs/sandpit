package driverplugin

import (
	"context"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/itbm-labs/sandpit/pkg/driverplugin/internal/driverpb"
)

// server is the plug-in side of the protocol: it checks each request,
// calls the driver, and limits each reply.
type server struct {
	driverpb.UnimplementedDriverServiceServer
	d Driver
	// panicOut gets the stack of a panic of the driver. Nil means
	// os.Stderr.
	panicOut io.Writer
}

func newServer(d Driver) *server { return &server{d: d} }

// recoverTo turns a panic of the driver into the error INTERNAL, so that
// one bad call does not stop the plug-in and the sandboxes of the other
// calls. The stack goes to the standard error of the plug-in, which the
// daemon logs. The panic value does not go into the reply.
func (s *server) recoverTo(method string, err *error) {
	r := recover()
	if r == nil {
		return
	}
	out := s.panicOut
	if out == nil {
		out = os.Stderr
	}
	fmt.Fprintf(out, "driver plug-in: panic in %s\n%s", method, debug.Stack())
	*err = status.Errorf(codes.Internal, "the driver plug-in failed in %s", method)
}

// replyError is the error of a reply of the driver that the protocol
// does not allow: a bug of the driver.
func replyError(err error) error {
	return status.Error(codes.Internal, limitUTF8(err.Error(), maxStatusText))
}

// unsupported is the error of an optional method that the driver does not
// implement.
func unsupported(method string) error {
	return status.Errorf(codes.Unimplemented, "the driver plug-in does not support %s", method)
}

func badID() error {
	return status.Error(codes.InvalidArgument, "the sandbox ID must be 12 lower-case hex digits")
}

func (s *server) Info(ctx context.Context, r *driverpb.InfoRequest) (_ *driverpb.InfoResponse, err error) {
	defer s.recoverTo("Info", &err)
	h, err := hostFromProto(r)
	if err != nil {
		return nil, toStatus(err)
	}
	info, err := s.d.Info(ctx, h)
	if err != nil {
		return nil, toStatus(err)
	}
	p, err := infoToProto(info, s.d)
	if err != nil {
		return nil, replyError(err)
	}
	return p, nil
}

func (s *server) Check(ctx context.Context, _ *driverpb.CheckRequest) (_ *driverpb.CheckResponse, err error) {
	defer s.recoverTo("Check", &err)
	return checkToProto(s.d.Check(ctx)), nil
}

func (s *server) Prepare(ctx context.Context, r *driverpb.PrepareRequest) (_ *driverpb.PrepareResponse, err error) {
	defer s.recoverTo("Prepare", &err)
	spec, err := specFromProto(r.GetSpec())
	if err != nil {
		return nil, toStatus(err)
	}
	if err := s.d.Prepare(ctx, spec); err != nil {
		return nil, toStatus(err)
	}
	return &driverpb.PrepareResponse{}, nil
}

func (s *server) Start(ctx context.Context, r *driverpb.StartRequest) (_ *driverpb.StartResponse, err error) {
	defer s.recoverTo("Start", &err)
	spec, err := specFromProto(r.GetSpec())
	if err != nil {
		return nil, toStatus(err)
	}
	if err := s.d.Start(ctx, spec); err != nil {
		return nil, toStatus(err)
	}
	return &driverpb.StartResponse{}, nil
}

func (s *server) Stop(ctx context.Context, r *driverpb.StopRequest) (_ *driverpb.StopResponse, err error) {
	defer s.recoverTo("Stop", &err)
	if !ValidID(r.GetId()) {
		return nil, badID()
	}
	ms := r.GetTimeoutMs()
	if ms < 0 || ms > MaxStopTimeout.Milliseconds() {
		return nil, status.Errorf(codes.InvalidArgument, "the stop timeout must be 0 to %d milliseconds", MaxStopTimeout.Milliseconds())
	}
	if err := s.d.Stop(ctx, r.GetId(), time.Duration(ms)*time.Millisecond); err != nil {
		return nil, toStatus(err)
	}
	return &driverpb.StopResponse{}, nil
}

func (s *server) Remove(ctx context.Context, r *driverpb.RemoveRequest) (_ *driverpb.RemoveResponse, err error) {
	defer s.recoverTo("Remove", &err)
	if !ValidID(r.GetId()) {
		return nil, badID()
	}
	if err := s.d.Remove(ctx, r.GetId()); err != nil {
		return nil, toStatus(err)
	}
	return &driverpb.RemoveResponse{}, nil
}

func (s *server) Status(ctx context.Context, r *driverpb.StatusRequest) (_ *driverpb.StatusResponse, err error) {
	defer s.recoverTo("Status", &err)
	if !ValidID(r.GetId()) {
		return nil, badID()
	}
	st, err := s.d.Status(ctx, r.GetId())
	if err != nil {
		return nil, toStatus(err)
	}
	p, err := statusToProto(st)
	if err != nil {
		return nil, replyError(err)
	}
	return p, nil
}

func (s *server) Endpoints(ctx context.Context, r *driverpb.EndpointsRequest) (_ *driverpb.EndpointsResponse, err error) {
	defer s.recoverTo("Endpoints", &err)
	if !ValidID(r.GetId()) {
		return nil, badID()
	}
	e, err := s.d.Endpoints(ctx, r.GetId())
	if err != nil {
		return nil, toStatus(err)
	}
	p, err := endpointsToProto(e)
	if err != nil {
		return nil, replyError(err)
	}
	return p, nil
}

func (s *server) DiskUsage(ctx context.Context, r *driverpb.DiskUsageRequest) (_ *driverpb.DiskUsageResponse, err error) {
	defer s.recoverTo("DiskUsage", &err)
	if !ValidID(r.GetId()) {
		return nil, badID()
	}
	n, err := s.d.DiskUsage(ctx, r.GetId())
	if err != nil {
		return nil, toStatus(err)
	}
	if n < 0 {
		return nil, status.Error(codes.Internal, "the driver gives a negative disk usage")
	}
	return &driverpb.DiskUsageResponse{Bytes: n}, nil
}

func (s *server) UnpackLayers(ctx context.Context, r *driverpb.UnpackLayersRequest) (_ *driverpb.UnpackLayersResponse, err error) {
	defer s.recoverTo("UnpackLayers", &err)
	if err := checkLayers(r.GetLayers(), r.GetDst()); err != nil {
		return nil, toStatus(err)
	}
	if err := s.d.UnpackLayers(ctx, r.GetLayers(), r.GetDst()); err != nil {
		return nil, toStatus(err)
	}
	return &driverpb.UnpackLayersResponse{}, nil
}

func (s *server) ExportChanges(r *driverpb.ExportChangesRequest, st grpc.ServerStreamingServer[driverpb.ExportChangesResponse]) (err error) {
	defer s.recoverTo("ExportChanges", &err)
	ex, ok := s.d.(ChangeExporter)
	if !ok {
		return unsupported("ExportChanges")
	}
	if !ValidID(r.GetId()) {
		return badID()
	}
	o, err := exportFromProto(r)
	if err != nil {
		return toStatus(err)
	}
	w := newChunkWriter(func(b []byte) error {
		return st.Send(&driverpb.ExportChangesResponse{Part: &driverpb.ExportChangesResponse_Data{Data: b}})
	})
	stats, derr := ex.ExportChanges(st.Context(), r.GetId(), o, w)
	if ferr := w.Flush(); derr == nil {
		derr = ferr
	}
	// The counts come last, also before an error, as the driver gives
	// them with an error.
	_ = st.Send(&driverpb.ExportChangesResponse{Part: &driverpb.ExportChangesResponse_Stats{Stats: statsToProto(stats)}})
	return toStatus(derr)
}

func (s *server) ReviewList(r *driverpb.ReviewListRequest, st grpc.ServerStreamingServer[driverpb.ReviewListResponse]) (err error) {
	defer s.recoverTo("ReviewList", &err)
	rr, ok := s.d.(ReviewReader)
	if !ok {
		return unsupported("ReviewList")
	}
	if !ValidID(r.GetId()) {
		return badID()
	}
	w := newChunkWriter(func(b []byte) error { return st.Send(&driverpb.ReviewListResponse{Data: b}) })
	derr := rr.ReviewList(st.Context(), r.GetId(), w)
	if ferr := w.Flush(); derr == nil {
		derr = ferr
	}
	return toStatus(derr)
}

func (s *server) ReviewGet(r *driverpb.ReviewGetRequest, st grpc.ServerStreamingServer[driverpb.ReviewGetResponse]) (err error) {
	defer s.recoverTo("ReviewGet", &err)
	rr, ok := s.d.(ReviewReader)
	if !ok {
		return unsupported("ReviewGet")
	}
	if !ValidID(r.GetId()) {
		return badID()
	}
	if err := checkReviewPaths(r.GetPaths()); err != nil {
		return toStatus(err)
	}
	w := newChunkWriter(func(b []byte) error { return st.Send(&driverpb.ReviewGetResponse{Data: b}) })
	derr := rr.ReviewGet(st.Context(), r.GetId(), r.GetPaths(), w)
	if ferr := w.Flush(); derr == nil {
		derr = ferr
	}
	return toStatus(derr)
}

func (s *server) BuildDisk(ctx context.Context, r *driverpb.BuildDiskRequest) (_ *driverpb.BuildDiskResponse, err error) {
	defer s.recoverTo("BuildDisk", &err)
	b, ok := s.d.(DiskBuilder)
	if !ok {
		return nil, unsupported("BuildDisk")
	}
	layers, dst, err := layersFromProto(r)
	if err != nil {
		return nil, toStatus(err)
	}
	if err := b.BuildDisk(ctx, layers, dst); err != nil {
		return nil, toStatus(err)
	}
	return &driverpb.BuildDiskResponse{}, nil
}

func (s *server) RemoveTree(ctx context.Context, r *driverpb.RemoveTreeRequest) (_ *driverpb.RemoveTreeResponse, err error) {
	defer s.recoverTo("RemoveTree", &err)
	tr, ok := s.d.(TreeRemover)
	if !ok {
		return nil, unsupported("RemoveTree")
	}
	if err := checkHostPath("the folder", r.GetDir(), false); err != nil {
		return nil, toStatus(err)
	}
	if err := tr.RemoveTree(ctx, r.GetDir()); err != nil {
		return nil, toStatus(err)
	}
	return &driverpb.RemoveTreeResponse{}, nil
}

func (s *server) DiskFile(ctx context.Context, r *driverpb.DiskFileRequest) (_ *driverpb.DiskFileResponse, err error) {
	defer s.recoverTo("DiskFile", &err)
	dm, ok := s.d.(DiskMover)
	if !ok {
		return nil, unsupported("DiskFile")
	}
	if !ValidID(r.GetId()) {
		return nil, badID()
	}
	p, err := dm.DiskFile(ctx, r.GetId())
	if err != nil {
		return nil, toStatus(err)
	}
	if err := checkReplyPath("the disk file", p); err != nil {
		return nil, replyError(err)
	}
	return &driverpb.DiskFileResponse{Path: p}, nil
}

// chunkWriter collects the bytes of a stream and sends them in parts of at
// most ChunkSize bytes. It is safe for concurrent use. After a failed
// send, each write fails.
type chunkWriter struct {
	mu   sync.Mutex
	send func([]byte) error
	buf  []byte
	err  error
}

func newChunkWriter(send func([]byte) error) *chunkWriter {
	return &chunkWriter{send: send}
}

func (w *chunkWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for len(p) > 0 {
		if w.err != nil {
			return n, w.err
		}
		if w.buf == nil {
			w.buf = make([]byte, 0, ChunkSize)
		}
		k := min(len(p), ChunkSize-len(w.buf))
		w.buf = append(w.buf, p[:k]...)
		n += k
		p = p[k:]
		if len(w.buf) == ChunkSize {
			w.flushLocked()
		}
	}
	return n, w.err
}

// Flush sends the bytes that the writer still holds.
func (w *chunkWriter) Flush() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err == nil && len(w.buf) > 0 {
		w.flushLocked()
	}
	return w.err
}

func (w *chunkWriter) flushLocked() {
	// The message owns its bytes: the next write fills a new buffer.
	b := w.buf
	w.buf = nil
	w.err = w.send(b)
}
