package sinks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/version"
	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// The otlp sink (type otlp) sends the records as OpenTelemetry logs
// (OTLP). The protocol of the sink sets the transport:
//
//   - http/protobuf (the default): an HTTP POST of a protobuf
//     ExportLogsServiceRequest (Content-Type application/x-protobuf).
//   - http/json: the same request in the JSON form of OTLP
//     (Content-Type application/json).
//   - grpc: the Export call of the gRPC service LogsService (otlp_grpc.go).
//
// For HTTP, an endpoint with no path gets the path /v1/logs. The HTTP rules
// are in http.go.
//
// Each request has one resource with the attributes service.name
// (sandpitd), service.version and host.name, and one scope (sandpit). Each
// record becomes one LogRecord:
//
//   - The body is the record (the JSON object of the sandpit or ocsf
//     format), as a string.
//   - time_unix_nano is the time of the event. observed_time_unix_nano is
//     the time of the send.
//   - The severity comes from the severity of the record: error, warning,
//     notice or info (SEVERITY_NUMBER_ERROR, WARN, INFO2 or INFO).
//   - The attributes are sandpit.event.type, sandpit.event.seq,
//     sandpit.format and, for an event of a sandbox, sandpit.sandbox.
//
// The collector can tell in its answer that it did not keep some records
// (partial success). The sender logs the number of these records, and
// does not send them again. It does not use the message of the collector.

// Values of the OTLP requests.
const (
	// otlpService is the service.name of the resource.
	otlpService = "sandpitd"
	// otlpScope is the name of the instrumentation scope.
	otlpScope = "sandpit"
	// protobufType and jsonType are the content types of OTLP over HTTP.
	protobufType = "application/x-protobuf"
	jsonType     = "application/json"
	// recordOverhead is more than the bytes that a LogRecord adds to a
	// request around its own size: the field tag and the length.
	recordOverhead = 8
)

// otlpJSON is the JSON form of OTLP: enum values are numbers.
var otlpJSON = protojson.MarshalOptions{UseEnumNumbers: true}

// otlpEncoder makes the OTLP requests of one sink.
type otlpEncoder struct {
	resource *resourcepb.Resource
	scope    *commonpb.InstrumentationScope
	format   string
	// base is more than the size of a request with no records.
	base int
	// now is the clock of observed_time_unix_nano. Tests replace it.
	now func() time.Time
}

// newOTLPEncoder returns the encoder of a sink with this record format.
// hostname is the host.name of the resource. Empty means os.Hostname.
func newOTLPEncoder(format, hostname string) *otlpEncoder {
	if hostname == "" {
		hostname, _ = os.Hostname()
	}
	attrs := []*commonpb.KeyValue{
		stringAttr("service.name", otlpService),
		stringAttr("service.version", validText(version.Version)),
	}
	if hostname != "" {
		attrs = append(attrs, stringAttr("host.name", validText(hostname)))
	}
	e := &otlpEncoder{
		resource: &resourcepb.Resource{Attributes: attrs},
		scope:    &commonpb.InstrumentationScope{Name: otlpScope, Version: validText(version.Version)},
		format:   validText(format),
		now:      time.Now,
	}
	e.base = proto.Size(e.request(nil)) + 64
	return e
}

// request returns the request with these log records.
func (e *otlpEncoder) request(lrs []*logspb.LogRecord) *collogspb.ExportLogsServiceRequest {
	return &collogspb.ExportLogsServiceRequest{ResourceLogs: []*logspb.ResourceLogs{{
		Resource:  e.resource,
		ScopeLogs: []*logspb.ScopeLogs{{Scope: e.scope, LogRecords: lrs}},
	}}}
}

// records returns the log records of a batch and their sizes in a
// request.
func (e *otlpEncoder) records(batch []Record) ([]*logspb.LogRecord, []int) {
	now := e.now()
	lrs := make([]*logspb.LogRecord, len(batch))
	sizes := make([]int, len(batch))
	for i, r := range batch {
		lrs[i] = e.record(r, now)
		sizes[i] = proto.Size(lrs[i]) + recordOverhead
	}
	return lrs, sizes
}

// record returns the log record of a record. observed is the time of the
// send.
func (e *otlpEncoder) record(r Record, observed time.Time) *logspb.LogRecord {
	sev := min(max(int(r.Severity), 0), 7)
	attrs := []*commonpb.KeyValue{
		stringAttr("sandpit.event.type", validText(r.Type)),
		{Key: "sandpit.event.seq", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: r.Seq}}},
		stringAttr("sandpit.format", e.format),
	}
	if r.Sandbox != "" {
		attrs = append(attrs, stringAttr("sandpit.sandbox", validText(r.Sandbox)))
	}
	return &logspb.LogRecord{
		TimeUnixNano:         unixNano(r.Time),
		ObservedTimeUnixNano: unixNano(observed),
		SeverityNumber:       otlpSeverities[sev],
		SeverityText:         severityNames[sev],
		Body:                 &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: validText(string(r.JSON))}},
		Attributes:           attrs,
	}
}

// otlpSeverities map the syslog severities 0 to 7 of a record to the
// OpenTelemetry severity numbers, as the example mapping of the
// OpenTelemetry log data model does.
var otlpSeverities = [8]logspb.SeverityNumber{
	logspb.SeverityNumber_SEVERITY_NUMBER_FATAL,  // emergency
	logspb.SeverityNumber_SEVERITY_NUMBER_ERROR3, // alert
	logspb.SeverityNumber_SEVERITY_NUMBER_ERROR2, // critical
	logspb.SeverityNumber_SEVERITY_NUMBER_ERROR,
	logspb.SeverityNumber_SEVERITY_NUMBER_WARN,
	logspb.SeverityNumber_SEVERITY_NUMBER_INFO2, // notice
	logspb.SeverityNumber_SEVERITY_NUMBER_INFO,
	logspb.SeverityNumber_SEVERITY_NUMBER_DEBUG,
}

// severityNames are the names of the syslog severities 0 to 7, for
// severity_text.
var severityNames = [8]string{"emergency", "alert", "critical", "error", "warning", "notice", "info", "debug"}

// stringAttr returns an attribute with a string value.
func stringAttr(key, value string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: key, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: value}}}
}

// validText returns s with each byte that is not valid UTF-8 replaced by
// U+FFFD. A protobuf string must be valid UTF-8.
func validText(s string) string { return strings.ToValidUTF8(s, "\uFFFD") }

// unixNano returns t in nanoseconds since 1970, or 0 (unknown) for the
// zero time and for a time that OTLP cannot hold.
func unixNano(t time.Time) uint64 {
	if t.IsZero() || t.Unix() < 0 || t.Unix() >= math.MaxInt64/int64(time.Second) {
		return 0
	}
	return uint64(t.UnixNano())
}

// newOTLP makes the sender of a sink of type otlp.
func newOTLP(s Spec, o SenderOptions) (Sender, error) {
	enc := newOTLPEncoder(s.RecordFormat(), o.Hostname)
	switch p := s.OTLPProtocol(); p {
	case config.OTLPGRPC:
		return newOTLPGRPC(s, o, enc)
	case config.OTLPHTTPProtobuf, config.OTLPHTTPJSON:
		ep, err := parseEndpoint(s.Endpoint, endpointOTLPHTTP)
		if err != nil {
			return nil, err
		}
		return &otlpHTTPSender{
			p:    poster{sink: s.Name, org: s.Locked, ep: ep, caFile: s.TLSCAFile, creds: o.Credentials},
			enc:  enc,
			json: p == config.OTLPHTTPJSON,
			log:  o.Log,
		}, nil
	default:
		return nil, fmt.Errorf("the protocol of an otlp sink must be http/protobuf, http/json or grpc, not %q", cleanText(p, 32))
	}
}

// otlpHTTPSender is the Sender of a sink of type otlp with the protocol
// http/protobuf or http/json.
type otlpHTTPSender struct {
	p    poster
	enc  *otlpEncoder
	json bool
	log  *slog.Logger
}

// Send sends the records in requests of at most maxRequest bytes.
func (s *otlpHTTPSender) Send(ctx context.Context, batch []Record) (int, error) {
	h, err := headers(ctx, s.p.creds, s.p.sink, s.p.org)
	if err != nil {
		return 0, err
	}
	lrs, sizes := s.enc.records(batch)
	limit := maxRequest - s.enc.base
	if s.json {
		// The JSON form of a record is larger than the protobuf form:
		// about two times for a body with many quotes.
		limit /= 2
	}
	done, dropped, err := sendParts(ctx, sizes, limit, func(ctx context.Context, lo, hi int) (result, error) {
		body, ctype, err := s.encode(s.enc.request(lrs[lo:hi]))
		if err != nil {
			return resultFailed, err
		}
		// Send a request that is still too large in two parts.
		if len(body) > maxRequest && hi-lo > 1 {
			return resultTooLarge, nil
		}
		res, answer, err := s.p.post(ctx, h, ctype, body)
		if res == resultSent {
			s.partial(answer)
		}
		return res, err
	})
	return finish(s.log, s.p.sink, done, dropped, err)
}

// encode returns the body and the content type of a request.
func (s *otlpHTTPSender) encode(req *collogspb.ExportLogsServiceRequest) ([]byte, string, error) {
	if s.json {
		b, err := otlpJSON.Marshal(req)
		if err != nil {
			return nil, "", errors.New("encode the OTLP request as JSON")
		}
		return b, jsonType, nil
	}
	b, err := proto.Marshal(req)
	if err != nil {
		return nil, "", errors.New("encode the OTLP request")
	}
	return b, protobufType, nil
}

// partial logs the records that the collector did not keep, from the
// answer to a request. It uses only the number of these records.
func (s *otlpHTTPSender) partial(answer []byte) {
	if len(answer) == 0 {
		return
	}
	var resp collogspb.ExportLogsServiceResponse
	var err error
	if s.json {
		err = protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(bytes.TrimSpace(answer), &resp)
	} else {
		err = proto.Unmarshal(answer, &resp)
	}
	if err != nil {
		return
	}
	logRejected(s.log, s.p.sink, resp.GetPartialSuccess().GetRejectedLogRecords())
}

// logRejected logs the number of records that the collector did not
// keep.
func logRejected(log *slog.Logger, sink string, n int64) {
	if n > 0 {
		log.Warn("event sinks: the collector did not keep some records (partial success)", "sink", sink, "records", n)
	}
}

// Close closes the connections.
func (s *otlpHTTPSender) Close() error {
	s.p.reset()
	return nil
}
