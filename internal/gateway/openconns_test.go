package gateway

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// waitConn waits for an open connection that matches.
func (h *harness) waitConn(desc string, match func(audit.Record) bool) audit.Record {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		list := h.gw.Connections("")
		for _, r := range list {
			if match(r) {
				return r
			}
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("no open connection: %s; the list: %+v", desc, list)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// waitNoConns waits until no connection is open. It calls the functions
// closeIdle again and again: a client can find that an HTTP/2 connection is
// idle some time after the end of the last response.
func (h *harness) waitNoConns(closeIdle ...func()) {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		for _, fn := range closeIdle {
			fn()
		}
		if len(h.gw.Connections("")) == 0 {
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("open connections: %+v", h.gw.Connections(""))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestConnectionsRaw(t *testing.T) {
	h := newHarness(t, serverFirstPolicy, withDialRemote())
	rawServer(t, h, ipDB+":3306", banner)
	h.res.set("db.example", ipDB)
	h.guestLookup("db.example")
	before := time.Now()
	conn := h.open(ipDB + ":3306")
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	// The first byte is not the start of a TLS or HTTP message.
	const query, answer = "\x00query", "5.7.44 ready\r\n\x00query"
	if _, err := io.WriteString(conn, query); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(conn, make([]byte, len(answer))); err != nil {
		t.Fatal(err)
	}
	r := h.waitConn("database", func(r audit.Record) bool {
		return r.BytesSent == int64(len(query)) && r.BytesReceived == int64(len(answer))
	})
	if r.Sandbox != sandboxName || r.Host != "db.example" || r.IP != ipDB || r.Port != 3306 || r.PathType != audit.PathTCP ||
		r.RuleID != "db" || r.Decision != "allow" || r.Time.Before(before) || r.Time.After(time.Now()) {
		t.Errorf("connection %+v", r)
	}
	time.Sleep(20*time.Millisecond + waittest.ClockStep)
	if r := h.gw.Connections(sandboxName); len(r) != 1 || r[0].DurationMS < 20 {
		t.Errorf("connections of the sandbox: %+v", r)
	}
	if r := h.gw.Connections("other-box"); r == nil || len(r) != 0 {
		t.Errorf("connections of another sandbox: %+v", r)
	}
	if n := len(h.records(func(r audit.Record) bool { return r.PathType == audit.PathTCP })); n != 0 {
		t.Errorf("%d records while the connection is open", n)
	}
	conn.Close()
	h.waitRecord("closed", func(r audit.Record) bool { return r.PathType == audit.PathTCP && r.Host == "db.example" })
	h.waitNoConns()
}

// A response that streams is in the list while it runs, with the bytes
// until now, and with no secret value.
func TestConnectionsRequest(t *testing.T) {
	h := newHarness(t, testPolicy, withDialRemote())
	release := make(chan struct{})
	h.upstreamTLS(ipGitHubAPI, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = io.WriteString(w, "part")
		_ = http.NewResponseController(w).Flush()
		<-release
	}), "api.github.com")
	req, err := http.NewRequest(http.MethodPost, "https://api.github.com/own/"+realGitHub, strings.NewReader("body"))
	if err != nil {
		t.Fatal(err)
	}
	c := h.proxyClient()
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	r := h.waitConn("request", func(r audit.Record) bool { return r.PathType == audit.PathIntercepted && r.BytesReceived == 4 })
	if r.Host != "api.github.com" || r.IP != ipGitHubAPI || r.Method != http.MethodPost || r.Path != "/own/[redacted]" || r.BytesSent != 4 {
		t.Errorf("request %+v", r)
	}
	// The TLS connection of the request is in the list too.
	r = h.waitConn("tunnel", func(r audit.Record) bool { return r.PathType == audit.PathForward })
	if r.Host != "api.github.com" || r.BytesSent == 0 || r.BytesReceived == 0 || r.Method != "" {
		t.Errorf("tunnel %+v", r)
	}
	close(release)
	if _, err := io.ReadAll(resp.Body); err != nil {
		t.Fatal(err)
	}
	h.waitRecord("request", func(r audit.Record) bool { return r.PathType == audit.PathIntercepted && r.BytesReceived == 4 })
	h.waitNoConns(c.CloseIdleConnections)
}

func TestConnectionsWebSocket(t *testing.T) {
	h := newHarness(t, testPolicy)
	h.upstreamHTTP(ipPlain, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			typ, b, err := c.Read(r.Context())
			if err != nil || c.Write(r.Context(), typ, b) != nil {
				return
			}
		}
	}), "plain.example")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws://plain.example/socket", &websocket.DialOptions{HTTPClient: h.client(false)})
	if err != nil {
		t.Fatal(err)
	}
	var last int64
	for range 3 {
		if err := ws.Write(ctx, websocket.MessageText, []byte("hello")); err != nil {
			t.Fatal(err)
		}
		if _, _, err := ws.Read(ctx); err != nil {
			t.Fatal(err)
		}
		r := h.waitConn("WebSocket", func(r audit.Record) bool { return r.Path == "/socket" && r.BytesReceived > last && r.BytesSent > last })
		last = r.BytesReceived
	}
	ws.Close(websocket.StatusNormalClosure, "")
	h.waitNoConns()
}

func TestConnectionsUpstreamTransport(t *testing.T) {
	h := newHarness(t, "default: deny-all\n", withDialRemote())
	h.upstreamTLS(ipMCP, http.HandlerFunc(echo), mcpHost)
	tr := h.gw.UpstreamTransport(h.sb, "", implicitFor(mcpHost, 443, mcpRuleID))
	if _, _, err := upstreamDo(t, upstreamClient(t, tr), http.MethodGet, "https://"+mcpHost+secretPath, nil); err != nil {
		t.Fatal(err)
	}
	r := h.waitConn("MCP", func(r audit.Record) bool { return r.PathType == audit.PathMCP })
	if r.Host != mcpHost || r.IP != ipMCP || r.BytesSent == 0 || r.BytesReceived == 0 || r.Path != "" || r.RuleID != mcpRuleID {
		t.Errorf("connection %+v", r)
	}
	h.waitNoConns(tr.CloseIdleConnections)
}

// The connections of a session that ends leave the list.
func TestConnectionsSessionEnd(t *testing.T) {
	h := newHarness(t, serverFirstPolicy)
	rawServer(t, h, ipDB+":3306", func(c *net.TCPConn) { _, _ = io.Copy(io.Discard, c) })
	h.res.set("db.example", ipDB)
	h.guestLookup("db.example")
	conn := h.open(ipDB + ":3306")
	if _, err := io.WriteString(conn, "\x00"); err != nil {
		t.Fatal(err)
	}
	h.waitConn("database", func(audit.Record) bool { return true })
	_ = h.helper.Close()
	h.waitNoConns()
}

func TestOpenConnsList(t *testing.T) {
	var o openConns
	now := time.Now()
	f := &flow{sb: &Sandbox{Name: "box"}, st: &sbState{}, g: &gw{}, hdr: helperproto.StreamHeader{}}
	rec := f.record(audit.PathTCP, "db.example", netipMust(ipDB), 1, policy.Decision{Action: policy.Allow})
	list := func(now time.Time) []audit.Record { return o.list("", now, f.g.redactValues) }
	var removes []func()
	for i := range 2 * MaxOpenListed {
		// The oldest connections are last.
		removes = append(removes, o.add(rec, now.Add(-time.Duration(i)*time.Second), nil, func(r *audit.Record) { r.Port = uint16(i) }))
	}
	all := list(now)
	if len(all) != MaxOpenListed || all[0].Port != 2*MaxOpenListed-1 || all[0].DurationMS != (2*MaxOpenListed-1)*1000 {
		t.Fatalf("%d connections, the first is %+v", len(all), all[0])
	}
	// The clock went back: no negative duration.
	if all := list(now.Add(-24 * time.Hour)); all[0].DurationMS != 0 {
		t.Fatalf("duration %d", all[0].DurationMS)
	}
	for _, remove := range removes {
		remove()
		remove()
	}
	if len(list(now)) != 0 || len(o.m) != 0 {
		t.Fatal("connections stay in the list")
	}
}

// countingStore counts the reads of the secret values.
type countingStore struct {
	secrets.Store
	gets atomic.Int64
}

func (s *countingStore) Get(scope, name string) ([]byte, error) {
	s.gets.Add(1)
	return s.Store.Get(scope, name)
}

// One list reads the values of a sandbox one time, and not one time for each
// connection: a value can come from a credential helper with no cache.
func TestConnectionsLoadOnce(t *testing.T) {
	var store *countingStore
	h := newHarness(t, serverFirstPolicy, func(h *harness, o *Options) {
		store = &countingStore{Store: h.store}
		o.Injector = credentials.NewInjector(store)
	})
	rawServer(t, h, ipDB+":3306", banner)
	h.res.set("db.example", ipDB)
	h.guestLookup("db.example")
	const n = 8
	for range n {
		conn := h.open(ipDB + ":3306")
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		if _, err := conn.Read(make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
	}
	count := func(sandbox string, want int) int64 {
		t.Helper()
		before := store.gets.Load()
		if got := len(h.gw.Connections(sandbox)); got != want {
			t.Fatalf("%d connections, want %d", got, want)
		}
		return store.gets.Load() - before
	}
	perLoad := store.gets.Load()
	if _, err := credentials.NewInjector(store).Load(h.sb.Creds); err != nil {
		t.Fatal(err)
	}
	perLoad = store.gets.Load() - perLoad
	if got := count("", n); perLoad == 0 || got != perLoad {
		t.Errorf("a list with %d connections read %d values, want %d", n, got, perLoad)
	}
	if got := count("other-box", 0); got != 0 {
		t.Errorf("a list of another sandbox read %d values", got)
	}
}
