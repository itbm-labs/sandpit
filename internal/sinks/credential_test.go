package sinks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/secrets"
	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func TestValidateCredentialHeaders(t *testing.T) {
	many := map[string]string{}
	for i := 0; i <= MaxCredentialHeaders; i++ {
		many[fmt.Sprintf("X-H%d", i)] = "v"
	}
	big := map[string]string{}
	for i := 0; i < 5; i++ {
		big[fmt.Sprintf("X-Big%d", i)] = strings.Repeat("v", MaxCredentialHeaderValue)
	}
	for _, tc := range []struct {
		name    string
		headers map[string]string
		err     string
	}{
		{"none", nil, ""},
		{"empty", map[string]string{}, ""},
		{"usual", map[string]string{"Authorization": "Bearer a.b-c_d=", "X-Api-Key": "k", "x_dd.key": "v v"}, ""},
		{"too many", many, "the limit is 16"},
		{"too large", big, "more than"},
		{"bad name", map[string]string{"X Key": "v"}, "header name"},
		{"name with colon", map[string]string{":authority": "v"}, "header name"},
		{"name starts with dash", map[string]string{"-x": "v"}, "header name"},
		{"long name", map[string]string{strings.Repeat("a", 65): "v"}, "header name"},
		{"reserved", map[string]string{"content-type": "text/plain"}, "Content-Type is not allowed"},
		{"reserved host", map[string]string{"Host": "evil.example"}, "not allowed"},
		{"reserved user agent", map[string]string{"User-Agent": "x"}, "not allowed"},
		{"grpc name", map[string]string{"grpc-timeout": "1S"}, "not allowed"},
		{"binary name", map[string]string{"x-data-bin": "AAAA"}, "not allowed"},
		{"twice", map[string]string{"X-Key": "a", "x-key": "b"}, "more than once"},
		{"empty value", map[string]string{"X-Key": ""}, "value of the header X-Key"},
		{"line break", map[string]string{"X-Key": "a\r\nX-Other: b"}, "value of the header X-Key"},
		{"space at end", map[string]string{"X-Key": "a "}, "value of the header X-Key"},
		{"not ASCII", map[string]string{"X-Key": "caf\u00e9"}, "value of the header X-Key"},
		{"long value", map[string]string{"X-Key": strings.Repeat("v", MaxCredentialHeaderValue+1)}, "value of the header X-Key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateCredentialHeaders(tc.headers)
			if tc.err == "" {
				if err != nil {
					t.Fatalf("error %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), strings.Replace(tc.err, "Content-Type", "content-type", 1)) {
				t.Fatalf("error %v, want %q", err, tc.err)
			}
			for _, v := range tc.headers {
				if len(v) >= 3 && strings.Contains(err.Error(), v) {
					t.Errorf("the error %q holds a value", err)
				}
			}
		})
	}
}

func TestCredentialEncodeDecode(t *testing.T) {
	h := map[string]string{"Authorization": "Bearer abc", "X-Api-Key": "k"}
	b, err := EncodeCredential(h)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"headers":{"Authorization":"Bearer abc","X-Api-Key":"k"}}` {
		t.Errorf("stored form %s", b)
	}
	got, err := DecodeCredential(b)
	if err != nil || fmt.Sprint(got) != fmt.Sprint(h) {
		t.Errorf("DecodeCredential() = %v, %v", got, err)
	}
	if got, err := DecodeCredential([]byte(`{"headers":{}}`)); err != nil || got == nil || len(got) != 0 {
		t.Errorf("empty credential: %v, %v", got, err)
	}
	if _, err := EncodeCredential(map[string]string{"Host": "x"}); err == nil {
		t.Error("EncodeCredential() took a reserved header")
	}
	const secret = "s3cr3t-value"
	for name, in := range map[string]string{
		"not JSON":      `{"headers":{"X-Key":"` + secret,
		"unknown field": `{"headers":{"X-Key":"v"},"token":"` + secret + `"}`,
		"wrong type":    `{"headers":{"X-Key":["` + secret + `"]}}`,
		"trailing data": `{"headers":{}} "` + secret + `"`,
		"bad value":     `{"headers":{"X-Key":"` + secret + `\n"}}`,
		"too large":     `{"headers":{"X-Key":"` + strings.Repeat("v", maxCredentialJSON) + secret + `"}}`,
	} {
		_, err := DecodeCredential([]byte(in))
		if err == nil {
			t.Errorf("%s: no error", name)
		} else if strings.Contains(err.Error(), secret) {
			t.Errorf("%s: the error %q holds the value", name, err)
		}
	}
}

// TestCredentialStoredSize checks that each credential that
// EncodeCredential accepts fits in the secret store and decodes again,
// also with values of characters that JSON escapes.
func TestCredentialStoredSize(t *testing.T) {
	for _, c := range []string{"<", ">", "&", "a"} {
		h := map[string]string{}
		for i := 0; i < 4; i++ {
			h[fmt.Sprintf("X-K%d", i)] = strings.Repeat(c, MaxCredentialHeaderValue-8)
		}
		if err := ValidateCredentialHeaders(h); err != nil {
			t.Fatal(err)
		}
		store := secrets.NewMemory()
		if err := SetCredential(store, "otel", false, h); err != nil {
			t.Fatalf("%q: SetCredential() = %v", c, err)
		}
		got, err := StoreCredentials(store).SinkHeaders(context.Background(), "otel", false)
		if err != nil || fmt.Sprint(got) != fmt.Sprint(h) {
			t.Errorf("%q: SinkHeaders() = %d headers, %v", c, len(got), err)
		}
	}
	// Quotes double in JSON: 32 KiB of names and quotes do not fit in
	// 64 KiB. The error is clear and has no value.
	h := map[string]string{}
	for i := 0; i < 4; i++ {
		h[fmt.Sprintf("X-K%d", i)] = strings.Repeat(`"`, MaxCredentialHeaderValue-4)
	}
	if err := ValidateCredentialHeaders(h); err != nil {
		t.Fatal(err)
	}
	_, err := EncodeCredential(h)
	if err == nil || !strings.Contains(err.Error(), "shorter header values") || strings.Contains(err.Error(), `""`) {
		t.Errorf("EncodeCredential() of %d quotes: %v", 4*(MaxCredentialHeaderValue-4), err)
	}
}

func TestStoreCredentials(t *testing.T) {
	store := secrets.NewMemory()
	src := StoreCredentials(store)
	ctx := context.Background()
	if h, err := src.SinkHeaders(ctx, "otel", false); h != nil || err != nil {
		t.Errorf("no credential: %v, %v", h, err)
	}
	if err := SetCredential(store, "otel", false, map[string]string{"authorization": "Bearer abc", "X-Api-Key": "k"}); err != nil {
		t.Fatal(err)
	}
	if b, err := store.Get(secrets.ScopeSystem, "sink-otel"); err != nil || !strings.Contains(string(b), "Bearer abc") {
		t.Errorf("stored %s, %v", b, err)
	}
	h, err := src.SinkHeaders(ctx, "otel", false)
	if err != nil || h["authorization"] != "Bearer abc" || h["X-Api-Key"] != "k" {
		t.Errorf("SinkHeaders() = %v, %v", h, err)
	}
	names, err := CredentialHeaderNames(ctx, src, "otel", false)
	if err != nil || fmt.Sprint(names) != "[Authorization X-Api-Key]" {
		t.Errorf("CredentialHeaderNames() = %v, %v", names, err)
	}
	// The credential of another sink is separate.
	if h, _ := src.SinkHeaders(ctx, "other", false); h != nil {
		t.Errorf("sink other: %v", h)
	}
	// A bad credential is refused, and the stored one stays.
	err = SetCredential(store, "otel", false, map[string]string{"X-Key": "bad\nvalue"})
	if err == nil || strings.Contains(err.Error(), "bad") {
		t.Errorf("SetCredential() with a bad value: %v", err)
	}
	if h, _ := src.SinkHeaders(ctx, "otel", false); h["X-Api-Key"] != "k" {
		t.Errorf("the stored credential changed: %v", h)
	}
	if err := SetCredential(store, "Bad Name", false, map[string]string{"X-Key": "v"}); err == nil {
		t.Error("SetCredential() took a bad sink name")
	}
	// No headers remove the credential, also when there is none.
	for i := 0; i < 2; i++ {
		if err := SetCredential(store, "otel", false, nil); err != nil {
			t.Fatal(err)
		}
	}
	if h, err := src.SinkHeaders(ctx, "otel", false); h != nil || err != nil {
		t.Errorf("removed credential: %v, %v", h, err)
	}
	if names, err := CredentialHeaderNames(ctx, src, "otel", false); len(names) != 0 || err != nil {
		t.Errorf("CredentialHeaderNames() = %v, %v", names, err)
	}
	// A stored value that is not valid gives an error with no value.
	if err := store.Set(secrets.ScopeSystem, "sink-otel", []byte(`{"headers":{"X-Key":"s3cr3t`)); err != nil {
		t.Fatal(err)
	}
	if _, err := src.SinkHeaders(ctx, "otel", false); err == nil || strings.Contains(err.Error(), "s3cr3t") || !strings.Contains(err.Error(), "set it again") {
		t.Errorf("bad stored credential: %v", err)
	}
}

// TestCredentialOwner checks that a sink of the settings and an
// organisation sink with the same name have separate credentials, and
// that each sender sends only the credential of its own sink.
func TestCredentialOwner(t *testing.T) {
	if CredentialName("siem") != "sink-siem" || OrgCredentialName("siem") != "org-sink-siem" {
		t.Fatalf("secret names %q and %q", CredentialName("siem"), OrgCredentialName("siem"))
	}
	ctx := context.Background()
	store := secrets.NewMemory()
	src := StoreCredentials(store)
	const user, org = "Bearer user-token-123", "Bearer org-token-456"
	if err := SetCredential(store, "siem", false, map[string]string{"Authorization": user}); err != nil {
		t.Fatal(err)
	}
	if h, err := src.SinkHeaders(ctx, "siem", true); h != nil || err != nil {
		t.Errorf("the organisation sink has the credential of the sink of the settings: %v, %v", h, err)
	}
	if names, err := CredentialHeaderNames(ctx, src, "siem", true); len(names) != 0 || err != nil {
		t.Errorf("CredentialHeaderNames() of the organisation sink = %v, %v", names, err)
	}

	c := newFakeCollector(t, nil)
	g := newFakeGRPCCollector(t, nil)
	specs := []Spec{
		httpSpec("siem", c.srv.URL+"/http"),
		otlpSpec("siem", config.OTLPHTTPProtobuf, c.srv.URL+"/otlp"),
		otlpSpec("siem", config.OTLPGRPC, "http://"+g.addr),
	}
	// send sends one record with the sender of sp, and returns the
	// Authorization header that the collector got.
	send := func(sp Spec, locked bool) string {
		t.Helper()
		sp.Locked = locked
		s := newTestSender(t, sp, SenderOptions{Credentials: src, Hostname: "testhost"})
		if _, err := s.Send(ctx, []Record{rec(1)}); err != nil {
			t.Fatalf("%s %s locked %v: %v", sp.Type, sp.Protocol, locked, err)
		}
		if sp.Protocol == config.OTLPGRPC {
			calls := g.calls()
			return strings.Join(calls[len(calls)-1].md.Get("authorization"), ",")
		}
		reqs := c.requests()
		return reqs[len(reqs)-1].header.Get("Authorization")
	}
	for _, sp := range specs {
		if got := send(sp, true); got != "" {
			t.Errorf("%s %s: the organisation sink sent the credential of the sink of the settings: %q", sp.Type, sp.Protocol, got)
		}
		if got := send(sp, false); got != user {
			t.Errorf("%s %s: the sink of the settings sent %q", sp.Type, sp.Protocol, got)
		}
	}

	if err := SetCredential(store, "siem", true, map[string]string{"Authorization": org}); err != nil {
		t.Fatal(err)
	}
	if b, err := store.Get(secrets.ScopeSystem, "org-sink-siem"); err != nil || !strings.Contains(string(b), org) {
		t.Errorf("stored %s, %v", b, err)
	}
	for _, sp := range specs {
		if got := send(sp, true); got != org {
			t.Errorf("%s %s: the organisation sink sent %q", sp.Type, sp.Protocol, got)
		}
		if got := send(sp, false); got != user {
			t.Errorf("%s %s: the sink of the settings sent %q", sp.Type, sp.Protocol, got)
		}
	}

	// A remove removes only the credential of its owner.
	if err := SetCredential(store, "siem", true, nil); err != nil {
		t.Fatal(err)
	}
	if h, _ := src.SinkHeaders(ctx, "siem", true); h != nil {
		t.Errorf("the organisation credential after the remove: %v", h)
	}
	if h, _ := src.SinkHeaders(ctx, "siem", false); h["Authorization"] != user {
		t.Errorf("the credential of the sink of the settings after the remove of the organisation credential: %v", h)
	}
	if err := SetCredential(store, "Bad Name", true, map[string]string{"X-Key": "v"}); err == nil {
		t.Error("SetCredential() took a bad name for an organisation sink")
	}
}

func TestScrub(t *testing.T) {
	h := map[string]string{"A": "Bearer abc123", "B": "xyz", "C": "token-9"}
	got := scrub("got Bearer abc123 and token-9 and xyz", h)
	if got != "got [redacted] and [redacted] and xyz" {
		t.Errorf("scrub() = %q", got)
	}
}

// TestNoHeaderValueInLogs is the grep test of the sink credentials: each
// collector refuses the requests and repeats the credential values in
// all the text that it sends back. Then it takes the records and repeats
// the values in its partial success message. No log message, status,
// alert or record of the sinks may hold a value.
func TestNoHeaderValueInLogs(t *testing.T) {
	const secret = "s3cr3t-HEADER-v4lue-0123456789"
	const key = "k3y-0f-the-c0llect0r"
	var ok atomic.Bool
	var n atomic.Int64
	var gotHTTP atomic.Value
	statuses := []int{http.StatusUnauthorized, http.StatusBadRequest, http.StatusServiceUnavailable, http.StatusTemporaryRedirect, http.StatusInternalServerError}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		auth, apiKey := r.Header.Get("Authorization"), r.Header.Get("X-Api-Key")
		gotHTTP.Store(auth + " " + apiKey)
		echo := "you sent " + auth + " and " + apiKey
		if ok.Load() {
			resp := &collogspb.ExportLogsServiceResponse{PartialSuccess: &collogspb.ExportLogsPartialSuccess{RejectedLogRecords: 1, ErrorMessage: echo}}
			var b []byte
			if r.Header.Get("Content-Type") == "application/json" {
				b, _ = protojson.Marshal(resp)
			} else {
				b, _ = proto.Marshal(resp)
			}
			_, _ = w.Write(b)
			return
		}
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token", error_description="`+echo+`"`)
		w.Header().Set("Location", "https://other.example/?k="+apiKey)
		w.WriteHeader(statuses[n.Add(1)%int64(len(statuses))])
		_, _ = io.WriteString(w, echo)
	}))
	defer srv.Close()
	grpcC := newFakeGRPCCollector(t, nil)
	var gotGRPC atomic.Value
	grpcC.setAnswer(func(c grpcCall) (*collogspb.ExportLogsServiceResponse, error) {
		echo := fmt.Sprint("you sent ", c.md.Get("authorization"), c.md.Get("x-api-key"))
		gotGRPC.Store(echo)
		if ok.Load() {
			return &collogspb.ExportLogsServiceResponse{PartialSuccess: &collogspb.ExportLogsPartialSuccess{RejectedLogRecords: 1, ErrorMessage: echo}}, nil
		}
		code := []codes.Code{codes.Unauthenticated, codes.InvalidArgument, codes.Unavailable}[n.Add(1)%3]
		return nil, grpcstatus.Error(code, echo)
	})

	store := secrets.NewMemory()
	specs := []Spec{
		otlpSpec("pb", config.OTLPHTTPProtobuf, srv.URL),
		otlpSpec("json", config.OTLPHTTPJSON, srv.URL),
		otlpSpec("grpc", config.OTLPGRPC, "http://"+grpcC.addr),
		httpSpec("hook", srv.URL),
	}
	for _, sp := range specs {
		if err := SetCredential(store, sp.Name, sp.Locked, map[string]string{"Authorization": "Bearer " + secret, "X-Api-Key": key}); err != nil {
			t.Fatal(err)
		}
	}
	log, logs := testLogger()
	clock := &fakeClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	bus := events.NewBus(1000)
	alerts := bus.SubscribeBuffered(events.Filter{Types: []string{events.TypeAlert}}, 1000)
	defer alerts.Close()
	m, err := New(Options{
		Bus:     bus,
		Log:     log,
		Senders: Senders(SenderOptions{Credentials: StoreCredentials(store), Log: log, Hostname: "testhost"}),
		timing:  fastTiming(clock.Now),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close(context.Background())
	m.Apply(specs)
	bus.Publish(events.Event{Type: events.TypeOperation, Data: map[string]any{"id": "op"}})
	waitFor(t, "failed sends in each sink", func() bool {
		for _, st := range m.Status() {
			if st.Failed < 6 {
				return false
			}
		}
		return true
	})
	clock.Add(6 * time.Minute)
	var got []events.Alert
	waitFor(t, "an alert for each sink", func() bool {
		got = append(got, drainAlerts(alerts)...)
		seen := map[string]bool{}
		for _, a := range got {
			if a.Kind == events.AlertEventSink {
				seen[a.Details["sink"]] = true
			}
		}
		return len(seen) == len(specs)
	})
	failing := m.Status()
	ok.Store(true)
	waitFor(t, "each sink works", func() bool {
		for _, st := range m.Status() {
			if st.State != StateOK || st.Delivered == 0 {
				return false
			}
		}
		return true
	})

	// The collectors got the values: the test checks a real flow.
	if s, _ := gotHTTP.Load().(string); !strings.Contains(s, secret) || !strings.Contains(s, key) {
		t.Fatalf("the HTTP collector got %q", s)
	}
	if s, _ := gotGRPC.Load().(string); !strings.Contains(s, secret) || !strings.Contains(s, key) {
		t.Fatalf("the gRPC collector got %q", s)
	}
	var texts []string
	texts = append(texts, logs.String())
	for _, st := range append(failing, m.Status()...) {
		if st.LastError == "" {
			t.Errorf("sink %s has no last error", st.Name)
		}
		texts = append(texts, st.Name+": "+st.LastError)
	}
	for _, a := range append(got, drainAlerts(alerts)...) {
		texts = append(texts, a.Message+fmt.Sprint(a.Details))
	}
	if !strings.Contains(logs.String(), "partial success") || !strings.Contains(logs.String(), "failed for a long time") {
		t.Errorf("the log does not tell about the failures:\n%s", logs.String())
	}
	for _, text := range texts {
		for _, v := range []string{secret, key, "s3cr3t"} {
			if strings.Contains(text, v) {
				t.Errorf("a header value is in the text %q", text)
			}
		}
	}
}

func TestHeadersNilSource(t *testing.T) {
	h, err := headers(context.Background(), nil, "x", false)
	if h != nil || err != nil {
		t.Errorf("headers() = %v, %v", h, err)
	}
	_, err = headers(context.Background(), staticCredentials{err: errors.New("locked")}, "x", false)
	if err == nil || !strings.Contains(err.Error(), "locked") {
		t.Errorf("headers() error %v", err)
	}
}
