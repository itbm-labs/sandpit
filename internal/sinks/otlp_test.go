package sinks

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/version"
	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func otlpSpec(name, protocol, endpoint string) Spec {
	return Spec{EventSink: config.EventSink{Name: name, Type: config.SinkOTLP, Protocol: protocol, Endpoint: endpoint}}
}

// decodeOTLP decodes the body of an OTLP request over HTTP, with the
// encoding of its content type.
func decodeOTLP(t *testing.T, r collectorRequest) *collogspb.ExportLogsServiceRequest {
	t.Helper()
	var req collogspb.ExportLogsServiceRequest
	var err error
	switch ct := r.header.Get("Content-Type"); ct {
	case "application/x-protobuf":
		err = proto.Unmarshal(r.body, &req)
	case "application/json":
		err = protojson.Unmarshal(r.body, &req)
	default:
		t.Fatalf("Content-Type %q", ct)
	}
	if err != nil {
		t.Fatalf("decode the OTLP request: %v", err)
	}
	return &req
}

// logRecords returns the log records of a request, and checks the
// resource and the scope.
func logRecords(t *testing.T, req *collogspb.ExportLogsServiceRequest) []*logspb.LogRecord {
	t.Helper()
	if len(req.ResourceLogs) != 1 || len(req.ResourceLogs[0].ScopeLogs) != 1 {
		t.Fatalf("request %v", req)
	}
	attrs := attrMap(req.ResourceLogs[0].Resource.GetAttributes())
	if attrs["service.name"] != "sandpitd" || attrs["service.version"] != version.Version || attrs["host.name"] != "testhost" {
		t.Errorf("resource attributes %v", attrs)
	}
	sl := req.ResourceLogs[0].ScopeLogs[0]
	if sl.Scope.GetName() != "sandpit" {
		t.Errorf("scope %v", sl.Scope)
	}
	return sl.LogRecords
}

// attrMap returns attributes as text.
func attrMap(kvs []*commonpb.KeyValue) map[string]string {
	m := make(map[string]string, len(kvs))
	for _, kv := range kvs {
		switch v := kv.Value.GetValue().(type) {
		case *commonpb.AnyValue_StringValue:
			m[kv.Key] = v.StringValue
		case *commonpb.AnyValue_IntValue:
			m[kv.Key] = fmt.Sprint(v.IntValue)
		default:
			m[kv.Key] = fmt.Sprint(v)
		}
	}
	return m
}

func TestOTLPRecord(t *testing.T) {
	enc := newOTLPEncoder(config.SinkFormatOCSF, "testhost")
	at := time.Date(2026, 3, 4, 5, 6, 7, 8, time.UTC)
	observed := at.Add(time.Second)
	lr := enc.record(Record{Seq: 42, Time: at, Type: events.TypeNetworkDecision, Sandbox: "box", Severity: SeverityNotice, JSON: []byte(`{"a":1}`)}, observed)
	if lr.TimeUnixNano != uint64(at.UnixNano()) || lr.ObservedTimeUnixNano != uint64(observed.UnixNano()) {
		t.Errorf("times %d, %d", lr.TimeUnixNano, lr.ObservedTimeUnixNano)
	}
	if lr.SeverityNumber != logspb.SeverityNumber_SEVERITY_NUMBER_INFO2 || lr.SeverityText != "notice" {
		t.Errorf("severity %v %q", lr.SeverityNumber, lr.SeverityText)
	}
	if lr.Body.GetStringValue() != `{"a":1}` {
		t.Errorf("body %v", lr.Body)
	}
	want := map[string]string{"sandpit.event.type": "network.decision", "sandpit.event.seq": "42", "sandpit.format": "ocsf", "sandpit.sandbox": "box"}
	if got := attrMap(lr.Attributes); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("attributes %v, want %v", got, want)
	}

	// No sandbox, no time, bad UTF-8 and a severity out of range.
	lr = enc.record(Record{Type: "t\xff", Severity: 42, JSON: []byte("{\"a\":\"\xff\"}")}, observed)
	if lr.TimeUnixNano != 0 || lr.SeverityNumber != logspb.SeverityNumber_SEVERITY_NUMBER_DEBUG {
		t.Errorf("record %v", lr)
	}
	if _, ok := attrMap(lr.Attributes)["sandpit.sandbox"]; ok {
		t.Error("a record with no sandbox has the attribute sandpit.sandbox")
	}
	if b := lr.Body.GetStringValue(); !utf8.ValidString(b) || b != "{\"a\":\"\uFFFD\"}" {
		t.Errorf("body %q", b)
	}
	if _, err := proto.Marshal(enc.request([]*logspb.LogRecord{lr})); err != nil {
		t.Errorf("marshal: %v", err)
	}

	for sev, want := range map[Severity]logspb.SeverityNumber{
		SeverityError:   logspb.SeverityNumber_SEVERITY_NUMBER_ERROR,
		SeverityWarning: logspb.SeverityNumber_SEVERITY_NUMBER_WARN,
		SeverityInfo:    logspb.SeverityNumber_SEVERITY_NUMBER_INFO,
		-1:              logspb.SeverityNumber_SEVERITY_NUMBER_FATAL,
	} {
		if got := enc.record(Record{Severity: sev}, observed).SeverityNumber; got != want {
			t.Errorf("severity %d: %v, want %v", sev, got, want)
		}
	}
}

func TestOTLPRequestSize(t *testing.T) {
	enc := newOTLPEncoder(config.SinkFormatSandpit, "testhost")
	batch := make([]Record, 3000)
	for i := range batch {
		batch[i] = Record{Seq: int64(i), Type: events.TypeAlert, Sandbox: "box", Time: time.Now(), JSON: []byte(strings.Repeat("y", i))}
	}
	lrs, sizes := enc.records(batch)
	if got, limit := proto.Size(enc.request(lrs)), enc.base+sizeOf(sizes); got > limit {
		t.Errorf("request of %d bytes; the estimate is %d", got, limit)
	}
}

func TestOTLPHTTP(t *testing.T) {
	for _, protocol := range []string{config.OTLPHTTPProtobuf, config.OTLPHTTPJSON} {
		t.Run(protocol, func(t *testing.T) {
			c := newFakeCollector(t, nil)
			creds := staticCredentials{headers: map[string]map[string]string{"otel": {"Authorization": "Bearer xyz789"}}}
			s := newTestSender(t, otlpSpec("otel", protocol, c.srv.URL), SenderOptions{Credentials: creds, Hostname: "testhost"})
			at := time.Unix(1700000000, 0)
			batch := []Record{
				{Seq: 1, Time: at, Type: events.TypeAlert, Severity: SeverityWarning, JSON: []byte(`{"seq":1}`)},
				{Seq: 2, Time: at, Type: events.TypeNetworkDecision, Sandbox: "box", Severity: SeverityNotice, JSON: []byte(`{"seq":2}`)},
			}
			if n, err := s.Send(context.Background(), batch); n != 2 || err != nil {
				t.Fatalf("Send() = %d, %v", n, err)
			}
			reqs := c.requests()
			if len(reqs) != 1 {
				t.Fatalf("%d requests", len(reqs))
			}
			r := reqs[0]
			if r.path != "/v1/logs" {
				t.Errorf("path %q", r.path)
			}
			if r.header.Get("Authorization") != "Bearer xyz789" || r.header.Get("User-Agent") != "sandpitd/"+version.Version {
				t.Errorf("headers %v", r.header)
			}
			lrs := logRecords(t, decodeOTLP(t, r))
			if len(lrs) != 2 || lrs[0].Body.GetStringValue() != `{"seq":1}` || lrs[1].Body.GetStringValue() != `{"seq":2}` {
				t.Fatalf("records %v", lrs)
			}
			if a := attrMap(lrs[1].Attributes); a["sandpit.sandbox"] != "box" || a["sandpit.event.type"] != events.TypeNetworkDecision || a["sandpit.format"] != "sandpit" {
				t.Errorf("attributes %v", a)
			}
			if lrs[0].TimeUnixNano != uint64(at.UnixNano()) || lrs[0].SeverityNumber != logspb.SeverityNumber_SEVERITY_NUMBER_WARN {
				t.Errorf("record %v", lrs[0])
			}
			// OTLP JSON has enum values as numbers.
			if protocol == config.OTLPHTTPJSON && !regexp.MustCompile(`"severityNumber":\s*13`).Match(r.body) {
				t.Errorf("JSON body %s", r.body)
			}
		})
	}
}

func TestOTLPHTTPPartialSuccess(t *testing.T) {
	for _, protocol := range []string{config.OTLPHTTPProtobuf, config.OTLPHTTPJSON} {
		t.Run(protocol, func(t *testing.T) {
			c := newFakeCollector(t, nil)
			c.setAnswer(func(collectorRequest) (int, []byte) {
				resp := &collogspb.ExportLogsServiceResponse{PartialSuccess: &collogspb.ExportLogsPartialSuccess{
					RejectedLogRecords: 2, ErrorMessage: "message-of-the-collector",
				}}
				var b []byte
				if protocol == config.OTLPHTTPJSON {
					b, _ = protojson.Marshal(resp)
				} else {
					b, _ = proto.Marshal(resp)
				}
				return http.StatusOK, b
			})
			log, logs := testLogger()
			s := newTestSender(t, otlpSpec("otel", protocol, c.srv.URL+"/"), SenderOptions{Log: log})
			if n, err := s.Send(context.Background(), []Record{rec(1), rec(2), rec(3)}); n != 3 || err != nil {
				t.Fatalf("Send() = %d, %v", n, err)
			}
			out := logs.String()
			if !strings.Contains(out, "partial success") || !strings.Contains(out, `"records":2`) {
				t.Errorf("log %s", out)
			}
			if strings.Contains(out, "message-of-the-collector") {
				t.Errorf("the log has the message of the collector: %s", out)
			}
		})
	}
}

func TestOTLPHTTPSplitsTooLarge(t *testing.T) {
	c := newFakeCollector(t, nil)
	s := newTestSender(t, otlpSpec("otel", config.OTLPHTTPProtobuf, c.srv.URL), SenderOptions{Hostname: "testhost"})
	var seqs []string
	c.setAnswer(func(r collectorRequest) (int, []byte) {
		var req collogspb.ExportLogsServiceRequest
		if err := proto.Unmarshal(r.body, &req); err != nil {
			return http.StatusBadRequest, nil
		}
		lrs := req.ResourceLogs[0].ScopeLogs[0].LogRecords
		if len(lrs) > 1 {
			return http.StatusRequestEntityTooLarge, nil
		}
		seqs = append(seqs, lrs[0].Body.GetStringValue())
		return http.StatusOK, nil
	})
	if n, err := s.Send(context.Background(), []Record{rec(1), rec(2), rec(3)}); n != 3 || err != nil {
		t.Fatalf("Send() = %d, %v", n, err)
	}
	if fmt.Sprint(seqs) != `[{"seq":1} {"seq":2} {"seq":3}]` {
		t.Errorf("the collector got %v", seqs)
	}
}

func TestOTLPHTTPLargeBatch(t *testing.T) {
	for _, protocol := range []string{config.OTLPHTTPProtobuf, config.OTLPHTTPJSON} {
		t.Run(protocol, func(t *testing.T) {
			c := newFakeCollector(t, nil)
			s := newTestSender(t, otlpSpec("otel", protocol, c.srv.URL), SenderOptions{Hostname: "testhost"})
			// Quotes double in the JSON form of the body.
			pad := strings.Repeat(`"`, 30<<10)
			batch := make([]Record, 200)
			for i := range batch {
				batch[i] = Record{Seq: int64(i), JSON: []byte(fmt.Sprintf(`{"seq":%d,"pad":%q}`, i, pad))}
			}
			if n, err := s.Send(context.Background(), batch); n != len(batch) || err != nil {
				t.Fatalf("Send() = %d, %v", n, err)
			}
			reqs := c.requests()
			next := int64(0)
			for _, r := range reqs {
				if len(r.body) > maxRequest {
					t.Errorf("request of %d bytes", len(r.body))
				}
				for _, lr := range logRecords(t, decodeOTLP(t, r)) {
					if a := attrMap(lr.Attributes); a["sandpit.event.seq"] != fmt.Sprint(next) {
						t.Fatalf("record seq %s, want %d", a["sandpit.event.seq"], next)
					}
					next++
				}
			}
			if next != int64(len(batch)) || len(reqs) < 2 {
				t.Errorf("%d records in %d requests", next, len(reqs))
			}
		})
	}
}

func TestNewOTLPErrors(t *testing.T) {
	for _, sp := range []Spec{
		otlpSpec("otel", "http/xml", "https://otel.example.com"),
		otlpSpec("otel", "", "http://10.0.0.1:4318"),
		otlpSpec("otel", config.OTLPGRPC, "https://otel.example.com:4317/v1/logs"),
	} {
		if _, err := Senders(SenderOptions{})[config.SinkOTLP](sp); err == nil {
			t.Errorf("spec %+v: no error", sp)
		}
	}
}

// TestManagerSenders runs the manager with the senders of Senders and a
// fake collector for each protocol: OTLP over HTTP with protobuf and
// JSON, OTLP over gRPC, and the http sink.
func TestManagerSenders(t *testing.T) {
	httpC := newFakeCollector(t, nil)
	grpcC := newFakeGRPCCollector(t, nil)
	creds := staticCredentials{headers: map[string]map[string]string{
		"pb": {"X-Key": "pb-key"}, "json": {"X-Key": "json-key"}, "grpc": {"X-Key": "grpc-key"}, "hook": {"X-Key": "hook-key"},
	}}
	bus := events.NewBus(100)
	m, err := New(Options{
		Bus:     bus,
		Senders: Senders(SenderOptions{Credentials: creds, Hostname: "testhost"}),
		timing:  fastTiming(time.Now),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close(context.Background())
	pb := otlpSpec("pb", config.OTLPHTTPProtobuf, httpC.srv.URL+"/pb")
	js := otlpSpec("json", config.OTLPHTTPJSON, httpC.srv.URL+"/json")
	gr := otlpSpec("grpc", config.OTLPGRPC, "http://"+grpcC.addr)
	hook := httpSpec("hook", httpC.srv.URL+"/hook")
	m.Apply([]Spec{pb, js, gr, hook})
	bus.Publish(events.Event{Type: events.TypeNetworkDecision, Sandbox: "box", Data: audit.Record{Sandbox: "box", Host: "example.com", Port: 443, Decision: "deny"}})
	bus.Alert("", events.Alert{Kind: events.AlertDiskLimit, Message: "full"})
	waitFor(t, "two records in each sink", func() bool {
		for _, st := range m.Status() {
			if st.Delivered != 2 {
				return false
			}
		}
		return true
	})
	for _, st := range m.Status() {
		if st.State != StateOK || st.Failed != 0 {
			t.Errorf("status %+v", st)
		}
	}
	paths := map[string]string{}
	for _, r := range httpC.requests() {
		paths[r.path] = r.header.Get("X-Key")
		if r.path == "/hook" {
			if got := lines(r.body); len(got) != 2 || !strings.Contains(got[0], `"type":"network.decision"`) {
				t.Errorf("http sink body %q", r.body)
			}
			continue
		}
		lrs := logRecords(t, decodeOTLP(t, r))
		if len(lrs) != 2 || !strings.Contains(lrs[0].Body.GetStringValue(), `"host":"example.com"`) {
			t.Errorf("%s: records %v", r.path, lrs)
		}
	}
	if fmt.Sprint(paths) != "map[/hook:hook-key /json:json-key /pb:pb-key]" {
		t.Errorf("credentials by path %v", paths)
	}
	calls := grpcC.calls()
	if len(calls) != 1 || len(calls[0].records) != 2 || calls[0].md.Get("x-key")[0] != "grpc-key" {
		t.Errorf("gRPC calls %+v", calls)
	}
}

// TestManagerRetryAndDrop checks a collector that fails: the sink sends
// the batch again until the collector takes it, and a full queue drops
// the oldest events and counts them.
func TestManagerRetryAndDrop(t *testing.T) {
	c := newFakeCollector(t, nil)
	down := make(chan struct{})
	c.setAnswer(func(collectorRequest) (int, []byte) {
		select {
		case <-down:
			return http.StatusOK, nil
		default:
			return http.StatusServiceUnavailable, nil
		}
	})
	bus := events.NewBus(100)
	m, err := New(Options{Bus: bus, Senders: Senders(SenderOptions{Hostname: "testhost"}), timing: fastTiming(time.Now)})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close(context.Background())
	sp := otlpSpec("otel", config.OTLPHTTPProtobuf, c.srv.URL)
	sp.Queue = config.MinSinkQueue
	m.Apply([]Spec{sp})
	first := bus.Publish(events.Event{Type: events.TypeOperation, Data: map[string]any{"id": "first"}})
	waitFor(t, "failed sends", func() bool { return status(t, m, "otel").Failed >= 2 })
	st := status(t, m, "otel")
	if st.State != StateFailing || !strings.Contains(st.LastError, "503") || st.Delivered != 0 {
		t.Errorf("status %+v", st)
	}
	var last int64
	for i := 0; i < 150; i++ {
		last = bus.Publish(events.Event{Type: events.TypeOperation}).Seq
	}
	waitFor(t, "a full queue", func() bool {
		st := status(t, m, "otel")
		return st.Dropped == 50 && st.Queued == 101
	})
	close(down)
	waitFor(t, "all records", func() bool { return status(t, m, "otel").Delivered == 101 })
	st = status(t, m, "otel")
	if st.State != StateOK || st.Dropped != 50 || st.Queued != 0 {
		t.Errorf("status %+v", st)
	}
	var seqs []int64
	for _, r := range c.requests() {
		var req collogspb.ExportLogsServiceRequest
		if proto.Unmarshal(r.body, &req) != nil {
			t.Fatal("bad request")
		}
		if len(req.ResourceLogs) == 0 {
			continue
		}
		for _, lr := range req.ResourceLogs[0].ScopeLogs[0].LogRecords {
			var seq int64
			fmt.Sscan(attrMap(lr.Attributes)["sandpit.event.seq"], &seq)
			seqs = append(seqs, seq)
		}
	}
	// The collector saw the first event in each failed send, and then
	// the first event and the 100 newest events once.
	delivered := seqs[len(seqs)-101:]
	if delivered[0] != first.Seq || delivered[1] != last-99 || delivered[100] != last {
		t.Errorf("delivered seqs %v ... %v, want %d, %d ... %d", delivered[:2], delivered[100], first.Seq, last-99, last)
	}
}

// FuzzOTLPRecord checks that any record gives a log record that encodes
// as protobuf and as OTLP JSON and decodes to the same request, with the
// text of the record as valid UTF-8, and that the size estimate of the
// senders is an upper bound.
func FuzzOTLPRecord(f *testing.F) {
	f.Add("network.decision", "box", []byte(`{"seq":1}`), int64(1), int64(1700000000), 6, "sandpit", "host")
	f.Add("\xff", "a\x00b", []byte("\xff\xfe{"), int64(-1), int64(-5), -3, "ocsf", "h\xffst")
	f.Add("", "", []byte{}, int64(0), int64(0), 99, "", "")
	f.Add("alert", "s", []byte(strings.Repeat("\"\\\x01", 1000)), int64(1<<62), int64(1<<40), 3, "x", "y")
	f.Fuzz(func(t *testing.T, typ, sandbox string, body []byte, seq, unix int64, sev int, format, host string) {
		r := Record{Seq: seq, Type: typ, Sandbox: sandbox, Severity: Severity(sev), JSON: body}
		if unix != 0 {
			r.Time = time.Unix(unix, 0)
		}
		enc := newOTLPEncoder(format, host)
		lr := enc.record(r, time.Unix(1, 0))
		req := enc.request([]*logspb.LogRecord{lr})
		b, err := proto.Marshal(req)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if limit := enc.base + proto.Size(lr) + recordOverhead; len(b) > limit {
			t.Fatalf("request of %d bytes; the estimate is %d", len(b), limit)
		}
		var back collogspb.ExportLogsServiceRequest
		if err := proto.Unmarshal(b, &back); err != nil || !proto.Equal(req, &back) {
			t.Fatalf("protobuf round trip: %v", err)
		}
		j, err := otlpJSON.Marshal(req)
		if err != nil {
			t.Fatalf("JSON: %v", err)
		}
		var backJ collogspb.ExportLogsServiceRequest
		if err := protojson.Unmarshal(j, &backJ); err != nil || !proto.Equal(req, &backJ) {
			t.Fatalf("JSON round trip: %v", err)
		}
		got := back.ResourceLogs[0].ScopeLogs[0].LogRecords[0]
		if s := got.Body.GetStringValue(); s != strings.ToValidUTF8(string(body), "\uFFFD") {
			t.Fatalf("body %q", s)
		}
		a := attrMap(got.Attributes)
		if a["sandpit.event.type"] != strings.ToValidUTF8(typ, "\uFFFD") || a["sandpit.event.seq"] != fmt.Sprint(seq) {
			t.Fatalf("attributes %v", a)
		}
		if _, ok := a["sandpit.sandbox"]; ok != (sandbox != "") {
			t.Fatalf("attributes %v for sandbox %q", a, sandbox)
		}
		if want := otlpSeverities[min(max(sev, 0), 7)]; got.SeverityNumber != want {
			t.Fatalf("severity %v, want %v", got.SeverityNumber, want)
		}
		if !r.Time.IsZero() && unix > 0 && unix < 1<<33 && got.TimeUnixNano != uint64(r.Time.UnixNano()) {
			t.Fatalf("time %d for %d", got.TimeUnixNano, unix)
		}
	})
}
