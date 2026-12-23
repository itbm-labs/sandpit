package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// ocsfRecord returns an OCSF record as one line. A seq of 0 gives a record
// with no metadata.sequence.
func ocsfRecord(seq int, msg string) string {
	meta := map[string]any{"version": "1.10.0", "product": map[string]any{"name": "Sandpit"}}
	if seq > 0 {
		meta["sequence"] = seq
	}
	b, _ := json.Marshal(map[string]any{"class_uid": 4001, "message": msg, "metadata": meta})
	return string(b) + "\n"
}

// TestPolicyLogOCSF checks the request of PolicyLogOCSF and that it
// streams the answer.
func TestPolicyLogOCSF(t *testing.T) {
	var (
		mu     sync.Mutex
		accept []string
	)
	body := ocsfRecord(0, "allow example.com") + ocsfRecord(0, "deny evil.example")
	c, requests := newShapeClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		accept = append(accept, r.Header.Get("Accept"))
		mu.Unlock()
		if r.URL.Query().Get("limit") == "0" {
			writeTestJSON(w, http.StatusBadRequest, api.Error{Code: CodeInvalid, Message: "limit must be at least 1"})
			return
		}
		w.Header().Set("Content-Type", ndjsonType)
		_, _ = io.WriteString(w, body)
	})
	ctx := context.Background()
	since := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	decision := api.GetPolicyLogOCSFParamsDecisionDeny
	rc, err := c.PolicyLogOCSF(ctx, &api.GetPolicyLogOCSFParams{Sandbox: ptr("sb1"), Decision: &decision, Since: &since, Limit: ptr(10)})
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || string(got) != body {
		t.Fatalf("body %q (%v), want %q", got, err, body)
	}
	rc, err = c.PolicyLogOCSF(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()
	_, err = c.PolicyLogOCSF(ctx, &api.GetPolicyLogOCSFParams{Limit: ptr(0)})
	var e *Error
	if !errors.As(err, &e) || e.Code != CodeInvalid || e.Status != http.StatusBadRequest {
		t.Errorf("error %#v, want invalid_argument", err)
	}
	reqs := requests()
	if len(reqs) != 3 {
		t.Fatalf("%d requests, want 3", len(reqs))
	}
	if r := reqs[0]; r.method != http.MethodGet || r.path != "/v1/policy/log/ocsf" ||
		!sameQuery(t, r.query, "sandbox=sb1&decision=deny&since=2026-12-01T10%3A00%3A00Z&limit=10") {
		t.Errorf("request %s %s?%s", r.method, r.path, r.query)
	}
	if reqs[1].query != "" {
		t.Errorf("query %q, want none", reqs[1].query)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, a := range accept {
		if a != ndjsonType {
			t.Errorf("Accept %q, want %s", a, ndjsonType)
		}
	}
}

// TestOCSFEvents checks the request of OCSFEvents, how Next reads the
// lines, and that the stream connects again with the last sequence
// number.
func TestOCSFEvents(t *testing.T) {
	var (
		conns   atomic.Int32
		mu      sync.Mutex
		lastIDs []string
	)
	c, requests := newShapeClient(t, func(w http.ResponseWriter, r *http.Request) {
		n := conns.Add(1)
		mu.Lock()
		lastIDs = append(lastIDs, r.Header.Get("Last-Event-ID"))
		mu.Unlock()
		w.Header().Set("Content-Type", ndjsonType+"; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		if n == 1 {
			_, _ = io.WriteString(w, "\n"+ocsfRecord(6, "first")+"  \r\n"+"not json\n"+ocsfRecord(0, "no sequence")+
				`{"metadata":{"sequence":"9"}}`+"\n"+`{"metadata":` /* cut */ +"\n"+ocsfRecord(7, "last"))
			return
		}
		_, _ = io.WriteString(w, ocsfRecord(8, "after the reconnect"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	var reconnects atomic.Int32
	ctx := context.Background()
	s, err := c.OCSFEvents(ctx, EventFilter{
		Types: []string{"network.decision", "sandbox.state"}, Sandbox: "sb1", LastEventID: "5",
		OnReconnect: func(error) { reconnects.Add(1) },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	want := []struct {
		msg string
		bad bool
		id  string
	}{
		{msg: "first", id: "6"},
		{bad: true, id: "6"},
		{msg: "no sequence", id: "6"},
		{msg: "", id: "6"}, // a sequence as a string is not a sequence number
		{bad: true, id: "6"},
		{msg: "last", id: "7"},
		{msg: "after the reconnect", id: "8"},
	}
	for i, w := range want {
		rec, err := s.Next()
		if w.bad {
			if !errors.Is(err, errBadOCSFRecord) {
				t.Fatalf("record %d: error %v, want a bad record", i, err)
			}
		} else {
			if err != nil {
				t.Fatalf("record %d: %v", i, err)
			}
			var m struct {
				Message string `json:"message"`
			}
			if err := json.Unmarshal(rec, &m); err != nil || m.Message != w.msg {
				t.Fatalf("record %d: %s, want the message %q", i, rec, w.msg)
			}
		}
		if got := s.LastEventID(); got != w.id {
			t.Errorf("record %d: LastEventID %q, want %q", i, got, w.id)
		}
	}
	if reconnects.Load() != 1 {
		t.Errorf("%d reconnects, want 1", reconnects.Load())
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.Next()
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	s.Close()
	select {
	case err := <-done:
		if !errors.Is(err, ErrStreamClosed) {
			t.Errorf("Next after Close: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not stop Next")
	}
	if _, err := s.Next(); !errors.Is(err, ErrStreamClosed) {
		t.Errorf("Next after Close: %v", err)
	}
	reqs := requests()
	if len(reqs) != 2 {
		t.Fatalf("%d requests, want 2", len(reqs))
	}
	for _, r := range reqs {
		if r.method != http.MethodGet || r.path != "/v1/events" ||
			!sameQuery(t, r.query, "format=ocsf&types=network.decision%2Csandbox.state&sandbox=sb1") {
			t.Errorf("request %s %s?%s", r.method, r.path, r.query)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(lastIDs, ",") != "5,7" {
		t.Errorf("Last-Event-ID headers %q, want 5 and 7", lastIDs)
	}
}

// TestOCSFEventsEnd checks NoReconnect, a wrong media type, an error on
// the first connection, and a refused reconnect.
func TestOCSFEventsEnd(t *testing.T) {
	var (
		mode  atomic.Value
		conns atomic.Int32
	)
	mode.Store("ok")
	c, _ := newShapeClient(t, func(w http.ResponseWriter, _ *http.Request) {
		n := conns.Add(1)
		switch mode.Load().(string) {
		case "sse":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {}\n\n")
		case "denied":
			writeTestJSON(w, http.StatusForbidden, api.Error{Code: CodeForbidden, Message: "the token has the scope read", Reason: ptr(ReasonInsufficientScope)})
		case "second denied":
			if n%2 == 0 {
				writeTestJSON(w, http.StatusForbidden, api.Error{Code: CodeForbidden, Message: "the token was revoked"})
				return
			}
			fallthrough
		case "second sse":
			if n%2 == 0 {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {}\n\n")
				return
			}
			fallthrough
		default:
			w.Header().Set("Content-Type", ndjsonType)
			_, _ = io.WriteString(w, ocsfRecord(1, "one"))
		}
	})
	ctx := context.Background()

	s, err := c.OCSFEvents(ctx, EventFilter{NoReconnect: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Next(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Next(); err == nil || !errors.Is(err, io.EOF) || !strings.Contains(err.Error(), "event stream ended") {
		t.Errorf("end with NoReconnect: %v", err)
	}
	s.Close()

	mode.Store("sse")
	if _, err := c.OCSFEvents(ctx, EventFilter{}); err == nil || !strings.Contains(err.Error(), "text/event-stream") {
		t.Errorf("wrong media type: %v", err)
	}

	mode.Store("denied")
	_, err = c.OCSFEvents(ctx, EventFilter{})
	var e *Error
	if !errors.As(err, &e) || !IsForbidden(err) || e.Reason != ReasonInsufficientScope {
		t.Errorf("first connection: %#v", err)
	}

	conns.Store(0)
	mode.Store("second denied")
	s, err = c.OCSFEvents(ctx, EventFilter{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Next(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Next(); !IsForbidden(err) {
		t.Errorf("refused reconnect: %v", err)
	}

	// A reconnect to a daemon that does not send OCSF records ends the
	// stream: the stream does not connect again and again.
	conns.Store(0)
	mode.Store("second sse")
	s2, err := c.OCSFEvents(ctx, EventFilter{})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if _, err := s2.Next(); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.Next(); !errors.Is(err, errNotOCSF) || !strings.Contains(err.Error(), "text/event-stream") {
		t.Errorf("reconnect to a daemon with no OCSF stream: %v", err)
	}
	if n := conns.Load(); n != 2 {
		t.Errorf("%d connections, want 2", n)
	}
}

// TestOCSFEventsContext checks that the end of the context stops Next.
func TestOCSFEventsContext(t *testing.T) {
	c, _ := newShapeClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", ndjsonType)
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	ctx, cancel := context.WithCancel(context.Background())
	s, err := c.OCSFEvents(ctx, EventFilter{})
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(50*time.Millisecond, cancel)
	if _, err := s.Next(); !errors.Is(err, context.Canceled) {
		t.Errorf("Next after the end of the context: %v", err)
	}
	if _, err := s.Next(); !errors.Is(err, ErrStreamClosed) {
		t.Errorf("second Next: %v", err)
	}
}

// TestNDJSONReaderLimit checks that a line that is larger than the limit
// gives an error, and that the reader goes on with the next line.
func TestNDJSONReaderLimit(t *testing.T) {
	big := `{"pad":"` + strings.Repeat("x", maxOCSFRecord) + `"}` + "\n"
	exact := `{"pad":"` + strings.Repeat("y", maxOCSFRecord-10) + `"}` + "\n"
	in := big + ocsfRecord(3, "after") + exact + big[:len(big)-1]
	r := newNDJSONReader(strings.NewReader(in))
	if _, _, err := r.next(); !errors.Is(err, errBadOCSFRecord) || !strings.Contains(err.Error(), "4 MiB") {
		t.Fatalf("large line: %v", err)
	}
	rec, seq, err := r.next()
	if err != nil || seq != "3" || !bytes.Contains(rec, []byte("after")) {
		t.Fatalf("record after a large line: %s %q %v", rec, seq, err)
	}
	rec, _, err = r.next()
	if err != nil || len(rec) != maxOCSFRecord {
		t.Fatalf("line of the largest size: %d bytes, %v", len(rec), err)
	}
	if _, _, err := r.next(); !errors.Is(err, errBadOCSFRecord) {
		t.Fatalf("large last line with no line end: %v", err)
	}
	if _, _, err := r.next(); !errors.Is(err, io.EOF) {
		t.Fatalf("end: %v", err)
	}
}

// TestSequenceOf checks which values of metadata.sequence give a
// Last-Event-ID.
func TestSequenceOf(t *testing.T) {
	for in, want := range map[string]string{
		`{"sequence":12}`:                  "12",
		`{"sequence":9223372036854775807}`: "9223372036854775807",
		`{"sequence":9223372036854775808}`: "",
		`{"sequence":"12"}`:                "",
		`{"sequence":0}`:                   "",
		`{"sequence":-3}`:                  "",
		`{"sequence":1.5}`:                 "",
		`{"sequence":1e3}`:                 "",
		`{"sequence":null}`:                "",
		`{"version":"1.10.0"}`:             "",
		`[1,2]`:                            "",
		`"text"`:                           "",
		`{"sequence":"12\r\nX-Header: v"}`: "",
	} {
		if got := sequenceOf(json.RawMessage(in)); got != want {
			t.Errorf("sequenceOf(%s) = %q, want %q", in, got, want)
		}
	}
}

// FuzzOCSFStream checks that the OCSF line reader never returns a record
// that is not one valid JSON object of at most maxOCSFRecord bytes, that a
// sequence is a positive decimal number, and that the reader always ends.
func FuzzOCSFStream(f *testing.F) {
	f.Add([]byte(ocsfRecord(1, "one") + ocsfRecord(0, "two")))
	f.Add([]byte("\n\n  \r\n" + `{"metadata":{"sequence":"7"}}`))
	f.Add([]byte(`{"a":1} {"b":2}` + "\n"))
	f.Add([]byte(`[1]` + "\n" + `{"metadata":[]}` + "\n" + `{"metadata":{"sequence":-1}}`))
	f.Add([]byte("{\"metadata\":{\"sequence\":12}}\r\n{"))
	f.Add([]byte("\xff\xfe{\"x\":\"\xc3\"}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		r := newNDJSONReader(bytes.NewReader(data))
		// Each call reads at least one line, so the loop ends within
		// len(data)+1 calls.
		for i := 0; ; i++ {
			if i > len(data)+1 {
				t.Fatalf("the reader did not end after %d calls", i)
			}
			rec, seq, err := r.next()
			if errors.Is(err, errBadOCSFRecord) {
				if rec != nil || seq != "" {
					t.Fatalf("a bad record returned data: %q %q", rec, seq)
				}
				continue
			}
			if err != nil {
				if !errors.Is(err, io.EOF) {
					t.Fatalf("error %v, want io.EOF", err)
				}
				return
			}
			if len(rec) == 0 || rec[0] != '{' || len(rec) > maxOCSFRecord || !json.Valid(rec) {
				t.Fatalf("record %q is not one JSON object", rec)
			}
			if bytes.ContainsAny(rec, "\n") {
				t.Fatalf("record %q has a line end", rec)
			}
			if seq != "" {
				if n, err := strconv.ParseInt(seq, 10, 64); err != nil || n <= 0 || strconv.FormatInt(n, 10) != seq {
					t.Fatalf("sequence %q is not a positive decimal number", seq)
				}
			}
		}
	})
}
