package sinks

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	grpcstatus "google.golang.org/grpc/status"
)

// grpcCall is an Export call that the fake gRPC collector got.
type grpcCall struct {
	md      metadata.MD
	records []*logspb.LogRecord
}

// fakeGRPCCollector is a gRPC server with the OTLP logs service. Its
// answer function gives the answer to each call.
type fakeGRPCCollector struct {
	collogspb.UnimplementedLogsServiceServer
	addr string
	srv  *grpc.Server

	mu     sync.Mutex
	got    []grpcCall
	answer func(c grpcCall) (*collogspb.ExportLogsServiceResponse, error)
}

// newFakeGRPCCollector starts a fake gRPC collector on 127.0.0.1. With
// cfg, it uses TLS with these settings.
func newFakeGRPCCollector(t *testing.T, cfg *tls.Config) *fakeGRPCCollector {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return startGRPCCollector(t, ln, cfg)
}

func startGRPCCollector(t *testing.T, ln net.Listener, cfg *tls.Config) *fakeGRPCCollector {
	t.Helper()
	c := &fakeGRPCCollector{addr: ln.Addr().String()}
	var opts []grpc.ServerOption
	if cfg != nil {
		opts = append(opts, grpc.Creds(credentials.NewTLS(cfg.Clone())))
	}
	c.srv = grpc.NewServer(opts...)
	collogspb.RegisterLogsServiceServer(c.srv, c)
	go func() { _ = c.srv.Serve(ln) }()
	t.Cleanup(c.srv.Stop)
	return c
}

func (c *fakeGRPCCollector) Export(ctx context.Context, req *collogspb.ExportLogsServiceRequest) (*collogspb.ExportLogsServiceResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	call := grpcCall{md: md}
	for _, rl := range req.ResourceLogs {
		for _, sl := range rl.ScopeLogs {
			call.records = append(call.records, sl.LogRecords...)
		}
	}
	c.mu.Lock()
	c.got = append(c.got, call)
	answer := c.answer
	c.mu.Unlock()
	if answer != nil {
		return answer(call)
	}
	return &collogspb.ExportLogsServiceResponse{}, nil
}

func (c *fakeGRPCCollector) setAnswer(f func(c grpcCall) (*collogspb.ExportLogsServiceResponse, error)) {
	c.mu.Lock()
	c.answer = f
	c.mu.Unlock()
}

func (c *fakeGRPCCollector) calls() []grpcCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]grpcCall(nil), c.got...)
}

func TestOTLPGRPC(t *testing.T) {
	c := newFakeGRPCCollector(t, nil)
	creds := staticCredentials{headers: map[string]map[string]string{"otel": {"Authorization": "Bearer g-123", "X-Scope-OrgID": "team-a"}}}
	s := newTestSender(t, otlpSpec("otel", config.OTLPGRPC, "http://"+c.addr), SenderOptions{Credentials: creds, Hostname: "testhost"})
	if n, err := s.Send(context.Background(), []Record{rec(1), rec(2)}); n != 2 || err != nil {
		t.Fatalf("Send() = %d, %v", n, err)
	}
	calls := c.calls()
	if len(calls) != 1 || len(calls[0].records) != 2 || calls[0].records[1].Body.GetStringValue() != `{"seq":2}` {
		t.Fatalf("calls %+v", calls)
	}
	md := calls[0].md
	if fmt.Sprint(md.Get("authorization")) != "[Bearer g-123]" || fmt.Sprint(md.Get("x-scope-orgid")) != "[team-a]" {
		t.Errorf("metadata %v", md)
	}
	if ua := md.Get("user-agent"); len(ua) != 1 || !strings.HasPrefix(ua[0], "sandpitd/") {
		t.Errorf("user agent %v", ua)
	}
	// A second send uses the same connection.
	if n, err := s.Send(context.Background(), []Record{rec(3)}); n != 1 || err != nil {
		t.Fatalf("Send() = %d, %v", n, err)
	}
}

func TestOTLPGRPCTLS(t *testing.T) {
	cfg, caFile := testCA(t)
	c := newFakeGRPCCollector(t, cfg)

	untrusted := newTestSender(t, otlpSpec("otel", config.OTLPGRPC, "https://"+c.addr), SenderOptions{})
	_, err := untrusted.Send(context.Background(), []Record{rec(1)})
	if err == nil || !strings.Contains(err.Error(), "TLS handshake") || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("Send() to an untrusted server: %v", err)
	}
	if len(c.calls()) != 0 {
		t.Fatal("the untrusted server got a call")
	}

	sp := otlpSpec("otel", config.OTLPGRPC, "https://"+c.addr)
	sp.TLSCAFile = caFile
	s := newTestSender(t, sp, SenderOptions{})
	if n, err := s.Send(context.Background(), []Record{rec(1)}); n != 1 || err != nil {
		t.Fatalf("Send() = %d, %v", n, err)
	}
	if len(c.calls()) != 1 {
		t.Error("no call")
	}
}

func TestOTLPGRPCStatus(t *testing.T) {
	c := newFakeGRPCCollector(t, nil)
	s := newTestSender(t, otlpSpec("otel", config.OTLPGRPC, "http://"+c.addr), SenderOptions{})
	for _, tc := range []struct {
		code codes.Code
		want string
	}{
		{codes.Unauthenticated, "refused the credential (gRPC status Unauthenticated)"},
		{codes.PermissionDenied, "refused the credential (gRPC status PermissionDenied)"},
		{codes.Unimplemented, "OTLP logs service"},
		{codes.InvalidArgument, "gRPC status InvalidArgument"},
		{codes.Internal, "gRPC status Internal"},
		{codes.Unavailable, "Unavailable"},
		{codes.ResourceExhausted, "gRPC status ResourceExhausted"},
	} {
		t.Run(tc.code.String(), func(t *testing.T) {
			c.setAnswer(func(grpcCall) (*collogspb.ExportLogsServiceResponse, error) {
				return nil, grpcstatus.Error(tc.code, "message-of-the-collector")
			})
			n, err := s.Send(context.Background(), []Record{rec(1)})
			if n != 0 || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Send() = %d, %v; want an error with %q", n, err, tc.want)
			}
			if strings.Contains(err.Error(), "message-of-the-collector") {
				t.Errorf("the error has the message of the collector: %v", err)
			}
		})
	}
}

func TestOTLPGRPCSplitsResourceExhausted(t *testing.T) {
	c := newFakeGRPCCollector(t, nil)
	s := newTestSender(t, otlpSpec("otel", config.OTLPGRPC, "http://"+c.addr), SenderOptions{})
	var got []string
	c.setAnswer(func(call grpcCall) (*collogspb.ExportLogsServiceResponse, error) {
		if len(call.records) > 1 {
			return nil, grpcstatus.Error(codes.ResourceExhausted, "too large")
		}
		got = append(got, call.records[0].Body.GetStringValue())
		return &collogspb.ExportLogsServiceResponse{}, nil
	})
	if n, err := s.Send(context.Background(), []Record{rec(1), rec(2), rec(3)}); n != 3 || err != nil {
		t.Fatalf("Send() = %d, %v", n, err)
	}
	if fmt.Sprint(got) != `[{"seq":1} {"seq":2} {"seq":3}]` {
		t.Errorf("the collector got %v", got)
	}
}

func TestOTLPGRPCLargeBatch(t *testing.T) {
	// The fake collector has the default limit of a gRPC server: 4 MiB.
	c := newFakeGRPCCollector(t, nil)
	s := newTestSender(t, otlpSpec("otel", config.OTLPGRPC, "http://"+c.addr), SenderOptions{})
	pad := strings.Repeat("z", 60<<10)
	batch := make([]Record, MaxBatch)
	for i := range batch {
		batch[i] = Record{Seq: int64(i), JSON: []byte(fmt.Sprintf(`{"seq":%d,"pad":"%s"}`, i, pad))}
	}
	if n, err := s.Send(context.Background(), batch); n != len(batch) || err != nil {
		t.Fatalf("Send() = %d, %v", n, err)
	}
	total := 0
	for _, call := range c.calls() {
		total += len(call.records)
	}
	if total != len(batch) || len(c.calls()) < 2 {
		t.Errorf("%d records in %d calls", total, len(c.calls()))
	}
}

func TestOTLPGRPCPartialSuccess(t *testing.T) {
	c := newFakeGRPCCollector(t, nil)
	c.setAnswer(func(grpcCall) (*collogspb.ExportLogsServiceResponse, error) {
		return &collogspb.ExportLogsServiceResponse{PartialSuccess: &collogspb.ExportLogsPartialSuccess{
			RejectedLogRecords: 1, ErrorMessage: "message-of-the-collector",
		}}, nil
	})
	log, logs := testLogger()
	s := newTestSender(t, otlpSpec("otel", config.OTLPGRPC, "http://"+c.addr), SenderOptions{Log: log})
	if n, err := s.Send(context.Background(), []Record{rec(1)}); n != 1 || err != nil {
		t.Fatalf("Send() = %d, %v", n, err)
	}
	if out := logs.String(); !strings.Contains(out, `"records":1`) || strings.Contains(out, "message-of-the-collector") {
		t.Errorf("log %s", out)
	}
}

func TestOTLPGRPCReconnect(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	s := newTestSender(t, otlpSpec("otel", config.OTLPGRPC, "http://"+addr), SenderOptions{})
	_, err = s.Send(context.Background(), []Record{rec(1)})
	if err == nil || !strings.Contains(err.Error(), "Unavailable") {
		t.Fatalf("Send() with no collector: %v", err)
	}
	// The collector starts. The next send connects again at once, with
	// no wait for the reconnect backoff of gRPC.
	ln, err = net.Listen("tcp", addr)
	if err != nil {
		t.Skipf("cannot listen on %s again: %v", addr, err)
	}
	c := startGRPCCollector(t, ln, nil)
	start := time.Now()
	if n, err := s.Send(context.Background(), []Record{rec(2)}); n != 1 || err != nil {
		t.Fatalf("Send() = %d, %v", n, err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the send took %s", d)
	}
	if len(c.calls()) != 1 {
		t.Error("no call")
	}
}

func TestOTLPGRPCStops(t *testing.T) {
	c := newFakeGRPCCollector(t, nil)
	release := make(chan struct{})
	defer close(release)
	c.setAnswer(func(grpcCall) (*collogspb.ExportLogsServiceResponse, error) {
		<-release
		return &collogspb.ExportLogsServiceResponse{}, nil
	})
	s := newTestSender(t, otlpSpec("otel", config.OTLPGRPC, "http://"+c.addr), SenderOptions{})
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	start := time.Now()
	if n, err := s.Send(ctx, []Record{rec(1)}); n != 0 || err == nil {
		t.Errorf("Send() = %d, %v", n, err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Send() took %s after the context ended", d)
	}
}
