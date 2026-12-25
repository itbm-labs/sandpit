package gateway

import (
	"bufio"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/usage"
)

// usageHarness makes a gateway with a usage store and the budget b.
func usageHarness(t *testing.T, b config.Budget) (*harness, *usage.Store) {
	t.Helper()
	st, err := usage.Open(t.TempDir(), usage.Options{Settings: func() config.Usage { return config.Usage{Budget: b} }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return newHarness(t, testPolicy, func(_ *harness, o *Options) { o.Usage = st }), st
}

func usageLines(t *testing.T, st *usage.Store) (out []string) {
	t.Helper()
	r, err := st.Report(usage.Query{By: usage.ByModel})
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range r.Items {
		k := i.Tokens
		out = append(out, fmt.Sprintf("%s %s req=%d/%d in=%d out=%d read=%d sub=%d", i.Provider, i.Model, i.Requests, i.Incomplete, k.Input, k.Output, k.CacheRead, i.SubscriptionTokens))
	}
	for _, u := range r.Unread {
		out = append(out, "unread "+u.Provider)
	}
	return out
}

// TestUsageOfStream shows that the gateway counts a stream, and that the
// guest gets each event at once and with no change.
func TestUsageOfStream(t *testing.T) {
	h, st := usageHarness(t, config.Budget{})
	const (
		start = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"test-large-1\",\"usage\":{\"input_tokens\":25,\"cache_read_input_tokens\":4000,\"output_tokens\":1}}}\n\n"
		end   = "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":150}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	)
	next := make(chan struct{})
	h.upstreamTLS(ipAnthropic, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if e := r.Header.Get("Accept-Encoding"); strings.Contains(e, "br") {
			t.Errorf("the server can compress with %q", e)
		}
		switch r.URL.Path {
		case "/v1/messages/count_tokens":
			_, _ = io.WriteString(w, `{"input_tokens":5000}`)
		case "/v1/error/v1/messages":
			w.WriteHeader(529)
			_, _ = io.WriteString(w, `{"usage":{"input_tokens":5000}}`)
		default:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, start)
			w.(http.Flusher).Flush()
			<-next
			_, _ = io.WriteString(w, end)
		}
	}), "api.anthropic.com")
	c := h.client(true)
	header := map[string]string{"X-Api-Key": placeholder(h.sb, "anthropic"), "Accept-Encoding": "gzip, br"}

	req, _ := http.NewRequest("POST", "https://api.anthropic.com/v1/messages?beta=true", strings.NewReader("{}"))
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got := make([]byte, len(start))
	if _, err := io.ReadFull(resp.Body, got); err != nil || string(got) != start {
		t.Fatalf("first event: %q, %v", got, err) // before the server sends the next one
	}
	close(next)
	if rest, err := io.ReadAll(resp.Body); err != nil || string(rest) != end {
		t.Fatalf("last events: %q, %v", rest, err)
	}
	get(t, c, "POST", "https://api.anthropic.com/v1/messages/count_tokens", nil, header)
	get(t, c, "POST", "https://api.anthropic.com/v1/error/v1/messages", nil, header)
	if got, want := fmt.Sprint(usageLines(t, st)), "[anthropic test-large-1 req=1/0 in=25 out=150 read=4000 sub=0]"; got != want {
		t.Errorf("usage %s, want %s", got, want)
	}
}

func TestUsageBudgetBlocks(t *testing.T) {
	h, st := usageHarness(t, config.Budget{Tokens: 100, Action: config.BudgetBlock})
	requests := 0
	answer := func(w http.ResponseWriter, r *http.Request) {
		requests++
		_, _ = io.WriteString(w, `{"model":"test-large-1","usage":{"input_tokens":90,"output_tokens":10}}`)
	}
	h.upstreamTLS(ipAnthropic, http.HandlerFunc(answer), "api.anthropic.com")
	h.res.set("plain.example", ipPlain)
	c := h.client(false)
	anthropic := map[string]string{"X-Api-Key": placeholder(h.sb, "anthropic")}
	if resp, body := get(t, c, "POST", "https://api.anthropic.com/v1/messages", nil, anthropic); resp.StatusCode != 200 {
		t.Fatalf("first request: %d %s", resp.StatusCode, body)
	}
	for _, tt := range []struct{ url, kind string }{
		{"https://api.anthropic.com/v1/messages", `"type":"error"`},
		{"http://plain.example/v1/responses", `"code":"sandpit_budget_used"`},
	} {
		resp, body := get(t, c, "POST", tt.url, nil, anthropic)
		var e struct {
			Error struct{ Type, Message string }
		}
		if err := json.Unmarshal([]byte(body), &e); err != nil || resp.StatusCode != 400 || e.Error.Type != "invalid_request_error" ||
			!strings.Contains(body, tt.kind) || !strings.Contains(e.Error.Message, "used its budget (100 of 100 tokens)") ||
			!strings.Contains(e.Error.Message, "sandpit usage budget "+h.sb.Name) || resp.Header.Get("X-Should-Retry") != "false" {
			t.Errorf("%s: %d %s", tt.url, resp.StatusCode, body)
		}
	}
	// Other requests go on.
	if resp, _ := get(t, c, "GET", "https://api.anthropic.com/v1/models", nil, anthropic); resp.StatusCode != 200 || requests != 2 {
		t.Errorf("status %d after %d requests", resp.StatusCode, requests)
	}
	rec := h.waitRecord("budget deny", func(r audit.Record) bool { return r.RuleID == policy.RuleUsageBudget })
	if rec.Decision != string(policy.Deny) || rec.Status != 400 || !strings.Contains(rec.Reason, "used its budget") {
		t.Errorf("record %+v", rec)
	}
	if got, want := fmt.Sprint(usageLines(t, st)), "[anthropic test-large-1 req=1/0 in=90 out=10 read=0 sub=0]"; got != want {
		t.Errorf("usage %s, want %s", got, want)
	}
}

// TestUsageOfWebSocket shows that the gateway counts the answers in a
// WebSocket, and ends it when the budget is used.
func TestUsageOfWebSocket(t *testing.T) {
	h, st := usageHarness(t, config.Budget{Tokens: 100, Action: config.BudgetBlock})
	const msg = `{"type":"response.completed","response":{"model":"test-mini","usage":{"input_tokens":50,"output_tokens":10}}}`
	extensions := make(chan string, 1)
	h.upstreamTLS(ipWS, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		extensions <- r.Header.Get("Sec-Websocket-Extensions")
		conn, brw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		for {
			if _, err := brw.ReadByte(); err != nil {
				return
			}
			_, _ = conn.Write(append([]byte{0x81, byte(len(msg))}, msg...))
		}
	}), "ws.example")
	c := tls.Client(h.open(ipWS+":443"), &tls.Config{ServerName: "ws.example", RootCAs: h.gwRoots})
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	_, _ = io.WriteString(c, "GET /v1/responses HTTP/1.1\r\nHost: ws.example\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Extensions: permessage-deflate\r\n\r\n")
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != 101 {
		t.Fatalf("upgrade: %v, %v", resp, err)
	}
	if e := <-extensions; e != "" {
		t.Errorf("the server can use the extension %q", e)
	}
	for i := range 2 {
		if _, err := c.Write([]byte{'x'}); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, 2+len(msg))
		if _, err := io.ReadFull(br, got); err != nil || string(got[2:]) != msg {
			t.Fatalf("answer %d: %q, %v", i, got, err)
		}
	}
	_, _ = c.Write([]byte{'x'}) // over the budget
	if data, _ := io.ReadAll(br); len(data) > 0 {
		t.Errorf("an answer after the budget: %q", data)
	}
	if got, want := fmt.Sprint(usageLines(t, st)), "[other test-mini req=2/0 in=100 out=20 read=0 sub=0]"; got != want {
		t.Errorf("usage %s, want %s", got, want)
	}
}

// TestUsageUnread shows that the store knows about a connection to a model
// API that the gateway does not decrypt.
func TestUsageUnread(t *testing.T) {
	h, st := usageHarness(t, config.Budget{})
	h.sb.Creds = nil
	h.upstreamTLS(ipAnthropic, http.HandlerFunc(echo), "api.anthropic.com")
	get(t, h.client(false), "POST", "https://api.anthropic.com/v1/messages", nil, nil)
	if got, want := fmt.Sprint(usageLines(t, st)), "[unread anthropic]"; got != want {
		t.Errorf("usage %s, want %s", got, want)
	}
}
