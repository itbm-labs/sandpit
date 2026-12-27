package mcpgw

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/itbm-labs/sandpit/internal/waittest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// scriptProc is a fake stdio server that a script writes: answer gives the
// line for each request, or "" for no answer.
type scriptProc struct {
	*fakeProc
	mu      sync.Mutex
	methods []string
}

// newScriptProc starts a fake process. ready closes when the process reads
// its first request. Nil means at once.
func newScriptProc(ready <-chan struct{}, answer func(method string, id json.RawMessage) string) *scriptProc {
	p := &scriptProc{fakeProc: newFakeProc()}
	go func() {
		if ready != nil {
			select {
			case <-ready:
			case <-p.done:
				return
			}
		}
		sc := bufio.NewScanner(p.stdinR)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			if json.Unmarshal(sc.Bytes(), &req) != nil {
				continue
			}
			p.mu.Lock()
			p.methods = append(p.methods, req.Method)
			p.mu.Unlock()
			if len(req.ID) == 0 {
				continue
			}
			if line := answer(req.Method, req.ID); line != "" {
				if _, err := io.WriteString(p.stdoutW, line+"\n"); err != nil {
					return
				}
			}
		}
	}()
	return p
}

// got returns the methods that the process read, as one text.
func (p *scriptProc) got() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(p.methods, " ")
}

// legacyAnswer answers as a simple server of an earlier protocol. An unknown
// method gets unknown, a format with the ID.
func legacyAnswer(unknown string) func(string, json.RawMessage) string {
	return func(method string, id json.RawMessage) string {
		switch method {
		case "initialize":
			return fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"old","version":"1"}}}`, id)
		case "tools/list":
			return fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"old","inputSchema":{"type":"object"}}]}}`, id)
		}
		if unknown == "" {
			return ""
		}
		return fmt.Sprintf(unknown, id)
	}
}

// startProcs lets the harness start the processes of make.
func (h *stdioHarness) startProcs(make func(n int) *scriptProc) func(n int) *scriptProc {
	var mu sync.Mutex
	var list []*scriptProc
	h.setStart(func(_ context.Context, n int) (StdioProcess, error) {
		p := make(n)
		mu.Lock()
		list = append(list, p)
		mu.Unlock()
		return p, nil
	})
	return func(n int) *scriptProc {
		mu.Lock()
		defer mu.Unlock()
		return list[n]
	}
}

// handshakeUpstream returns an upstream with a short limit for
// server/discover.
func (h *stdioHarness) handshakeUpstream(known *handshakes, wait time.Duration) *stdioUpstream {
	u := h.upstream()
	u.r.opts.handshakes, u.r.opts.discoverWait = known, wait
	return u
}

func oneTool(t *testing.T, u Upstream) {
	t.Helper()
	res, err := u.ListTools(testCtx(t), "")
	if err != nil || len(res.Tools) != 1 {
		t.Fatalf("tools = %+v, %v", res, err)
	}
}

// TestHandshakeIgnoredDiscover checks a server that does not answer the
// methods that it does not know: the session starts on the same process, and
// the next session sends no server/discover.
func TestHandshakeIgnoredDiscover(t *testing.T) {
	h := newStdioHarness(t)
	proc := h.startProcs(func(int) *scriptProc { return newScriptProc(nil, legacyAnswer("")) })
	known := &handshakes{}
	oneTool(t, h.handshakeUpstream(known, 20*time.Millisecond))
	if got := proc(0).got(); !strings.HasPrefix(got, "server/discover initialize notifications/initialized") {
		t.Errorf("methods = %q", got)
	}
	if hs := known.get(stdioDef()); hs != handshakeLegacy {
		t.Errorf("handshake = %d", hs)
	}
	oneTool(t, h.handshakeUpstream(known, time.Hour))
	if got := proc(1).got(); !strings.HasPrefix(got, "initialize notifications/initialized") {
		t.Errorf("methods of the second session = %q", got)
	}
	if h.starts() != 2 {
		t.Errorf("starts = %d, want 2", h.starts())
	}
	changed := stdioDef()
	changed.Command = []string{"other"}
	if hs := known.get(changed); hs != handshakeUnknown {
		t.Errorf("handshake of a changed definition = %d", hs)
	}
}

// TestHandshakeSlowLegacy checks a server that starts slowly and then
// refuses server/discover: its late answer goes nowhere, and the process
// stays.
func TestHandshakeSlowLegacy(t *testing.T) {
	h := newStdioHarness(t)
	ready := make(chan struct{})
	proc := h.startProcs(func(int) *scriptProc {
		return newScriptProc(ready, legacyAnswer(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"no"}}`))
	})
	known := &handshakes{}
	u := h.handshakeUpstream(known, time.Millisecond)
	time.AfterFunc(50*time.Millisecond, func() { close(ready) })
	oneTool(t, u)
	if h.starts() != 1 || u.r.failures() != 0 {
		t.Errorf("starts = %d, failures = %d", h.starts(), u.r.failures())
	}
	if got := proc(0).got(); !strings.HasPrefix(got, "server/discover initialize") {
		t.Errorf("methods = %q", got)
	}
	if hs := known.get(stdioDef()); hs != handshakeUnknown {
		t.Errorf("handshake = %d", hs)
	}
}

// TestHandshakeSlowModern checks a server of the present protocol that
// starts slowly. Mostly it refuses initialize: the upstream then connects one
// more time and waits for its answer.
func TestHandshakeSlowModern(t *testing.T) {
	h := newStdioHarness(t)
	ready := make(chan struct{})
	h.setStart(func(context.Context, int) (StdioProcess, error) {
		p := newFakeProc()
		go func() {
			<-ready
			ss, err := h.srv.Connect(context.Background(), &mcp.IOTransport{Reader: p.stdinR, Writer: p.stdoutW}, nil)
			if err != nil {
				p.end(2, false)
				return
			}
			_ = ss.Wait()
			p.end(0, false)
		}()
		return p, nil
	})
	known := &handshakes{}
	u := h.handshakeUpstream(known, time.Millisecond)
	time.AfterFunc(50*time.Millisecond, func() { close(ready) })
	res, err := u.ListTools(testCtx(t), "")
	if err != nil || len(res.Tools) == 0 {
		t.Fatalf("tools = %+v, %v", res, err)
	}
	// The server works on the two requests at the same time. When it does
	// initialize first, it accepts it, and the session starts with the earlier
	// protocol. Its answer to server/discover then comes a moment later.
	waittest.Until(t, "the handshake of the present protocol", func() bool {
		return known.get(stdioDef()) == handshakeModern
	})
	if u.r.failures() != 0 {
		t.Errorf("failures = %d", u.r.failures())
	}
}

// TestHandshakeRefusalFirst checks a slow server of the present protocol
// whose refusal of initialize comes before its answer to server/discover.
func TestHandshakeRefusalFirst(t *testing.T) {
	h := newStdioHarness(t)
	var discover json.RawMessage
	h.setStart(func(_ context.Context, n int) (StdioProcess, error) {
		if n == 0 {
			return newScriptProc(nil, func(method string, id json.RawMessage) string {
				switch method {
				case methodDiscover:
					discover = slices.Clone(id)
				case methodInitialize:
					return fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32600,"message":"no"}}`+"\n"+`{"jsonrpc":"2.0","id":%s,"result":{}}`, id, discover)
				}
				return ""
			}), nil
		}
		p := newFakeProc()
		go func() {
			ss, err := h.srv.Connect(context.Background(), &mcp.IOTransport{Reader: p.stdinR, Writer: p.stdoutW}, nil)
			if err == nil {
				_ = ss.Wait()
			}
			p.end(0, false)
		}()
		return p, nil
	})
	known := &handshakes{}
	res, err := h.handshakeUpstream(known, 20*time.Millisecond).ListTools(testCtx(t), "")
	if err != nil || len(res.Tools) == 0 {
		t.Fatalf("tools = %+v, %v", res, err)
	}
	if hs := known.get(stdioDef()); hs != handshakeModern {
		t.Errorf("handshake = %d", hs)
	}
}

// TestHandshakeForget checks that a remembered handshake that a server
// refuses goes, and that the next session looks at the server again.
func TestHandshakeForget(t *testing.T) {
	h := newStdioHarness(t)
	h.startProcs(func(int) *scriptProc {
		return newScriptProc(nil, func(_ string, id json.RawMessage) string {
			return fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32022,"message":"no"}}`, id)
		})
	})
	known := &handshakes{}
	known.set(stdioDef(), handshakeLegacy)
	if _, err := h.handshakeUpstream(known, time.Hour).ListTools(testCtx(t), ""); err == nil {
		t.Fatal("a refused session worked")
	}
	if hs := known.get(stdioDef()); hs != handshakeUnknown {
		t.Errorf("handshake = %d", hs)
	}
}

// TestHandshakeNoAnswer checks that the error of a silent server names the
// method.
func TestHandshakeNoAnswer(t *testing.T) { synctest.Test(t, testHandshakeNoAnswer) }

func testHandshakeNoAnswer(t *testing.T) {
	h := newStdioHarness(t)
	h.startProcs(func(int) *scriptProc {
		return newScriptProc(nil, func(string, json.RawMessage) string { return "" })
	})
	u := h.handshakeUpstream(&handshakes{}, time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err := u.ListTools(ctx, "")
	if err == nil {
		t.Fatal("a silent server answered")
	}
	if got := noAnswer("The MCP server", err, time.Minute); got != "The MCP server did not answer the request initialize in 1m0s." {
		t.Errorf("text = %q", got)
	}
}
