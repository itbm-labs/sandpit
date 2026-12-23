package sinks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync/atomic"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	grpcstatus "google.golang.org/grpc/status"
)

// OTLP over gRPC (protocol grpc of a sink of type otlp).
//
// The endpoint is https://host[:port] (TLS), or http://host[:port] for a
// loopback address (no TLS). With no port, the port is 443 for https and
// 80 for http; the usual OTLP gRPC port is 4317. The sender calls Export
// of the service opentelemetry.proto.collector.logs.v1.LogsService with
// requests of at most maxRequest bytes, the default limit of a gRPC
// server. The credential headers of the sink go as gRPC metadata, with
// the names in lower case.
//
// The sender trusts only the status code of an answer: the message of a
// gRPC status can come from the collector, so it never goes into an error
// or a log. With the status ResourceExhausted, the sender sends the
// records again in two smaller requests. Each other status is a failure,
// and the manager sends the batch again later. After the status
// Unavailable or DeadlineExceeded, the sender closes the connection, and
// the next send connects again and reads tls_ca_file again.

// otlpGRPCSender is the Sender of a sink of type otlp with the protocol
// grpc.
type otlpGRPCSender struct {
	sink string
	// org tells that the sink is a sink of the organisation policy. It
	// selects the credential of the sink.
	org    bool
	ep     endpoint
	caFile string
	creds  CredentialSource
	enc    *otlpEncoder
	log    *slog.Logger

	conn   *grpc.ClientConn
	client collogspb.LogsServiceClient
	// handshake holds the text of the last failed TLS handshake of conn.
	// crypto/tls makes this text, not the collector.
	handshake *atomic.Pointer[string]
}

// newOTLPGRPC makes the sender of a sink of type otlp with the protocol
// grpc. It connects at the first send.
func newOTLPGRPC(s Spec, o SenderOptions, enc *otlpEncoder) (Sender, error) {
	ep, err := parseEndpoint(s.Endpoint, endpointGRPC)
	if err != nil {
		return nil, err
	}
	return &otlpGRPCSender{sink: s.Name, org: s.Locked, ep: ep, caFile: s.TLSCAFile, creds: o.Credentials, enc: enc, log: o.Log}, nil
}

// dial makes the client connection. gRPC connects at the first call.
func (s *otlpGRPCSender) dial() error {
	rec := new(atomic.Pointer[string])
	var tc credentials.TransportCredentials
	if s.ep.secure {
		cfg, err := clientTLS(s.ep.host, s.caFile)
		if err != nil {
			return err
		}
		tc = handshakeRecorder{TransportCredentials: credentials.NewTLS(cfg), last: rec}
	} else {
		tc = insecure.NewCredentials()
	}
	// The scheme dns:/// makes gRPC read the target as host:port, also
	// for a host name such as "unix".
	conn, err := grpc.NewClient("dns:///"+s.ep.target,
		grpc.WithTransportCredentials(tc),
		grpc.WithUserAgent(userAgent()),
		// No service configuration from DNS: it could change retries.
		grpc.WithDisableServiceConfig(),
		grpc.WithMaxHeaderListSize(maxResponse),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxResponse), grpc.MaxCallSendMsgSize(maxRequest+maxResponse)),
	)
	if err != nil {
		return errors.New("cannot set up a gRPC connection to the endpoint")
	}
	s.conn, s.client, s.handshake = conn, collogspb.NewLogsServiceClient(conn), rec
	return nil
}

// Send calls Export with the records, in requests of at most maxRequest
// bytes.
func (s *otlpGRPCSender) Send(ctx context.Context, batch []Record) (int, error) {
	h, err := headers(ctx, s.creds, s.sink, s.org)
	if err != nil {
		return 0, err
	}
	if s.conn == nil {
		if err := s.dial(); err != nil {
			return 0, err
		}
	}
	md := make(metadata.MD, len(h))
	for k, v := range h {
		md.Set(strings.ToLower(k), v)
	}
	lrs, sizes := s.enc.records(batch)
	done, dropped, err := sendParts(ctx, sizes, maxRequest-s.enc.base, func(ctx context.Context, lo, hi int) (result, error) {
		return s.export(ctx, md, lrs[lo:hi])
	})
	n, err := finish(s.log, s.sink, done, dropped, err)
	if err != nil {
		// The text of a failed TLS handshake can hold names from the
		// certificate of the collector. Remove the header values from the
		// text, as the HTTP senders do.
		err = errors.New(scrub(err.Error(), h))
	}
	return n, err
}

// export makes one Export call.
func (s *otlpGRPCSender) export(ctx context.Context, md metadata.MD, lrs []*logspb.LogRecord) (result, error) {
	cctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	if len(md) > 0 {
		cctx = metadata.NewOutgoingContext(cctx, md)
	}
	resp, err := s.client.Export(cctx, s.enc.request(lrs))
	if err == nil {
		logRejected(s.log, s.sink, resp.GetPartialSuccess().GetRejectedLogRecords())
		return resultSent, nil
	}
	if ctx.Err() != nil {
		return resultFailed, ctx.Err()
	}
	code := grpcstatus.Code(err)
	if code == codes.ResourceExhausted && len(lrs) > 1 {
		return resultTooLarge, nil
	}
	err = s.statusError(code)
	if code == codes.Unavailable || code == codes.DeadlineExceeded {
		s.reset()
	}
	return resultFailed, err
}

// statusError returns the error of a gRPC status. It uses only the code,
// because the message can come from the collector.
func (s *otlpGRPCSender) statusError(code codes.Code) error {
	switch code {
	case codes.Unavailable:
		if p := s.handshake.Load(); p != nil {
			return fmt.Errorf("cannot connect to the collector (gRPC status Unavailable): the TLS handshake failed: %s", *p)
		}
		return errors.New("cannot connect to the collector, or the collector is not available (gRPC status Unavailable)")
	case codes.DeadlineExceeded:
		return fmt.Errorf("the collector did not answer in %s (gRPC status DeadlineExceeded)", sendTimeout)
	case codes.Unauthenticated, codes.PermissionDenied:
		return fmt.Errorf("the collector refused the credential (gRPC status %s); check the sink credential", code)
	case codes.Unimplemented:
		return errors.New("the collector does not have the OTLP logs service (gRPC status Unimplemented); check the endpoint and the protocol")
	}
	return fmt.Errorf("the collector answered with the gRPC status %s", code)
}

// reset closes the connection. The next send connects again.
func (s *otlpGRPCSender) reset() {
	if s.conn != nil {
		_ = s.conn.Close()
		s.conn, s.client = nil, nil
	}
}

// Close closes the connection.
func (s *otlpGRPCSender) Close() error {
	s.reset()
	return nil
}

// handshakeRecorder keeps the text of the last TLS handshake that failed,
// so that an error can tell why gRPC could not connect.
type handshakeRecorder struct {
	credentials.TransportCredentials
	last *atomic.Pointer[string]
}

// ClientHandshake implements credentials.TransportCredentials.
func (h handshakeRecorder) ClientHandshake(ctx context.Context, authority string, raw net.Conn) (net.Conn, credentials.AuthInfo, error) {
	conn, info, err := h.TransportCredentials.ClientHandshake(ctx, authority, raw)
	switch {
	case err == nil:
		h.last.Store(nil)
	case ctx.Err() == nil:
		msg := cleanText(err.Error(), 200)
		h.last.Store(&msg)
	}
	return conn, info, err
}

// Clone implements credentials.TransportCredentials. The clone keeps the
// same record of the last failure.
func (h handshakeRecorder) Clone() credentials.TransportCredentials {
	return handshakeRecorder{TransportCredentials: h.TransportCredentials.Clone(), last: h.last}
}
