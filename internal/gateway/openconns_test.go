package gateway

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/policy"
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
	time.Sleep(20 * time.Millisecond)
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
	var removes []func()
	for i := range 2 * MaxOpenListed {
		// The oldest connections are last.
		removes = append(removes, o.add(rec, now.Add(-time.Duration(i)*time.Second), func(r *audit.Record) { r.Port = uint16(i) }))
	}
	list := o.list(now)
	if len(list) != MaxOpenListed || list[0].Port != 2*MaxOpenListed-1 || list[0].DurationMS != (2*MaxOpenListed-1)*1000 {
		t.Fatalf("%d connections, the first is %+v", len(list), list[0])
	}
	// The clock went back: no negative duration.
	if list := o.list(now.Add(-24 * time.Hour)); list[0].DurationMS != 0 {
		t.Fatalf("duration %d", list[0].DurationMS)
	}
	for _, remove := range removes {
		remove()
		remove()
	}
	if len(o.list(now)) != 0 || len(o.m) != 0 {
		t.Fatal("connections stay in the list")
	}
}
