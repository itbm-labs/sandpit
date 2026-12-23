package driverplugin

import (
	"bytes"
	"context"
	"errors"
	"math"
	"net"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/itbm-labs/sandpit/pkg/driverplugin/internal/driverpb"
)

// bigSpec returns a valid spec whose request is larger than
// MaxRequestSize. The environment items share one string, so the spec
// itself is small.
func bigSpec() *Spec {
	s := testSpec()
	s.GuestConfigJSON = []byte("{" + strings.Repeat(" ", MaxGuestConfig-2) + "}")
	item := "BIG=" + strings.Repeat("v", MaxEnvItem-4)
	n := (MaxRequestSize-MaxGuestConfig)/MaxEnvItem + 2
	s.Image.Env = make([]string, n)
	for i := range s.Image.Env {
		s.Image.Env[i] = item
	}
	return s
}

func TestRequestSizeLimit(t *testing.T) {
	d := &fakeDriver{info: Info{Kind: KindMicroVM}}
	p := startPlugin(t, d)
	ctx := context.Background()
	spec := bigSpec()
	if err := spec.Validate(); err != nil {
		t.Fatalf("the big spec is not valid: %v", err)
	}

	// The daemon side refuses to send the request.
	err := p.client.Start(ctx, spec)
	errorsIs(t, err, ErrLimit)

	// The plug-in refuses the request also from a client with no limit.
	raw := driverpb.NewDriverServiceClient(p.raw.Conn)
	req := &driverpb.StartRequest{Spec: mustSpecProto(t, spec)}
	_, err = raw.Start(ctx, req, grpc.MaxCallSendMsgSize(math.MaxInt32))
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("a request above MaxRequestSize gave %v, want RESOURCE_EXHAUSTED", err)
	}
	if d.spec != nil {
		t.Error("the driver got the request above the limit")
	}

	// A request just below the limit works.
	spec.Image.Env = spec.Image.Env[:len(spec.Image.Env)-4]
	if err := p.client.Start(ctx, spec); err != nil {
		t.Fatalf("a request below MaxRequestSize: %v", err)
	}
	if d.spec == nil || len(d.spec.Image.Env) != len(spec.Image.Env) {
		t.Error("the driver did not get the request below the limit")
	}
}

// rawServer is a plug-in server that sends replies that the protocol does
// not allow, to test the daemon side.
type rawServer struct {
	driverpb.UnimplementedDriverServiceServer
	diskFile string
	chunks   [][]byte
	stats    []*driverpb.ExportStats
	// statsFirst sends the counts before the data.
	statsFirst bool
	check      *driverpb.CheckResponse
}

func (r *rawServer) DiskFile(context.Context, *driverpb.DiskFileRequest) (*driverpb.DiskFileResponse, error) {
	return &driverpb.DiskFileResponse{Path: r.diskFile}, nil
}

func (r *rawServer) Check(context.Context, *driverpb.CheckRequest) (*driverpb.CheckResponse, error) {
	return r.check, nil
}

func (r *rawServer) ReviewList(_ *driverpb.ReviewListRequest, st grpc.ServerStreamingServer[driverpb.ReviewListResponse]) error {
	for _, c := range r.chunks {
		if err := st.Send(&driverpb.ReviewListResponse{Data: c}); err != nil {
			return err
		}
	}
	return nil
}

func (r *rawServer) ExportChanges(_ *driverpb.ExportChangesRequest, st grpc.ServerStreamingServer[driverpb.ExportChangesResponse]) error {
	sendStats := func() error {
		for _, s := range r.stats {
			if err := st.Send(&driverpb.ExportChangesResponse{Part: &driverpb.ExportChangesResponse_Stats{Stats: s}}); err != nil {
				return err
			}
		}
		return nil
	}
	if r.statsFirst {
		if err := sendStats(); err != nil {
			return err
		}
	}
	for _, c := range r.chunks {
		if err := st.Send(&driverpb.ExportChangesResponse{Part: &driverpb.ExportChangesResponse_Data{Data: c}}); err != nil {
			return err
		}
	}
	if !r.statsFirst {
		return sendStats()
	}
	return nil
}

// serveRaw serves srv over an in-memory connection and returns the
// connection of the client.
func serveRaw(t *testing.T, srv driverpb.DriverServiceServer, opts ...grpc.ServerOption) *grpc.ClientConn {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	s := grpc.NewServer(opts...)
	driverpb.RegisterDriverServiceServer(s, srv)
	go func() { _ = s.Serve(lis) }()
	t.Cleanup(s.Stop)
	conn, err := grpc.NewClient("passthrough:///plugin",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func TestReplySizeLimit(t *testing.T) {
	ctx := context.Background()
	big := "/" + strings.Repeat("p", MaxReplySize+10)

	// The daemon side refuses a reply above MaxReplySize.
	c := NewClient(serveRaw(t, &rawServer{diskFile: big}))
	_, err := c.DiskFile(ctx, testID)
	errorsIs(t, err, ErrLimit)

	// The plug-in side does not send a reply above MaxReplySize.
	conn := serveRaw(t, &rawServer{diskFile: big}, ServerOptions()...)
	_, err = driverpb.NewDriverServiceClient(conn).DiskFile(ctx, &driverpb.DiskFileRequest{Id: testID}, grpc.MaxCallRecvMsgSize(math.MaxInt32))
	if status.Code(err) != codes.ResourceExhausted {
		t.Errorf("a reply above MaxReplySize gave %v, want RESOURCE_EXHAUSTED", err)
	}

	// A reply with a path above MaxPath is not valid.
	c = NewClient(serveRaw(t, &rawServer{diskFile: "/" + strings.Repeat("p", MaxPath)}))
	_, err = c.DiskFile(ctx, testID)
	errorsIs(t, err, ErrInvalid)

	// A reply path with a control character is not valid: the client
	// cannot clean a path.
	c = NewClient(serveRaw(t, &rawServer{diskFile: "/var/lib/disk\n.img"}))
	_, err = c.DiskFile(ctx, testID)
	errorsIs(t, err, ErrInvalid)
}

func TestStreamLimits(t *testing.T) {
	ctx := context.Background()
	var buf bytes.Buffer

	// A stream part above ChunkSize.
	c := NewClient(serveRaw(t, &rawServer{chunks: [][]byte{make([]byte, ChunkSize+1)}}))
	errorsIs(t, c.ReviewList(ctx, testID, &buf), ErrInvalid)

	stats := []*driverpb.ExportStats{{Entries: 1, Bytes: 10}}
	for _, tc := range []struct {
		name string
		srv  *rawServer
		o    ExportOptions
		want error
	}{
		{"part above ChunkSize", &rawServer{chunks: [][]byte{make([]byte, ChunkSize+1)}, stats: stats}, ExportOptions{}, ErrInvalid},
		{"above MaxBytes", &rawServer{chunks: [][]byte{make([]byte, 600), make([]byte, 600)}, stats: stats}, ExportOptions{MaxBytes: 1000}, ErrLimit},
		{"no counts", &rawServer{chunks: [][]byte{[]byte("x")}}, ExportOptions{}, ErrInvalid},
		{"counts twice", &rawServer{stats: append(stats, stats[0])}, ExportOptions{}, ErrInvalid},
		{"data after counts", &rawServer{chunks: [][]byte{[]byte("x")}, stats: stats, statsFirst: true}, ExportOptions{}, ErrInvalid},
		{"negative counts", &rawServer{stats: []*driverpb.ExportStats{{Entries: -1}}}, ExportOptions{}, ErrInvalid},
	} {
		buf.Reset()
		c := NewClient(serveRaw(t, tc.srv))
		_, err := c.ExportChanges(ctx, testID, tc.o, &buf)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: ExportChanges = %v, want %v", tc.name, err, tc.want)
		}
		if tc.o.MaxBytes > 0 && int64(buf.Len()) > tc.o.MaxBytes {
			t.Errorf("%s: ExportChanges wrote %d bytes, more than MaxBytes", tc.name, buf.Len())
		}
	}

	// A good export with the limit just reached.
	buf.Reset()
	c = NewClient(serveRaw(t, &rawServer{chunks: [][]byte{make([]byte, 500), make([]byte, 500)}, stats: stats}))
	if st, err := c.ExportChanges(ctx, testID, ExportOptions{MaxBytes: 1000}, &buf); err != nil || st.Entries != 1 || buf.Len() != 1000 {
		t.Errorf("ExportChanges at the limit = %+v, %v, %d bytes", st, err, buf.Len())
	}
}

func TestCheckReplyLimits(t *testing.T) {
	ctx := context.Background()
	details := map[string]string{}
	var limited []string
	for i := range 500 {
		k := strings.Repeat("k", 10) + string(rune('a'+i%26)) + strings.Repeat("z", i/26)
		details[k] = strings.Repeat("\x1bv", 600)
		limited = append(limited, k)
	}
	c := NewClient(serveRaw(t, &rawServer{check: &driverpb.CheckResponse{
		Available: true,
		Reason:    strings.Repeat("r\n", 2000),
		Limited:   limited,
		Details:   details,
	}}))
	chk := c.Check(ctx)
	if !chk.Available || len(chk.Reason) > MaxText || len(chk.Limited) > MaxLimited || len(chk.Details) > MaxDetails {
		t.Fatalf("Check: reason %d bytes, %d limited, %d details", len(chk.Reason), len(chk.Limited), len(chk.Details))
	}
	for k, v := range chk.Details {
		if len(k) > maxWord || len(v) > MaxText || strings.ContainsRune(v, 0x1b) {
			t.Errorf("Check detail %q has %d bytes or a control character", k, len(v))
		}
	}

	// A plug-in that does not answer gives a result that is not
	// available, with the reason.
	conn := serveRaw(t, &rawServer{})
	c = NewClient(conn)
	if chk = c.Check(ctx); chk.Available {
		t.Errorf("Check with an empty result = %+v", chk)
	}
	if chk := checkFromProto(nil); chk.Available || chk.Reason == "" {
		t.Errorf("checkFromProto(nil) = %+v", chk)
	}
	conn.Close()
	chk = c.Check(ctx)
	if chk.Available || !strings.Contains(chk.Reason, "did not answer") {
		t.Errorf("Check on a closed connection = %+v", chk)
	}
}
