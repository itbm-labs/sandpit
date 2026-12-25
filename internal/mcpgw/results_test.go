package mcpgw

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestStatusLastResult checks that the result of a temporary state stays
// for the later status requests, and goes with the sandbox and the
// definition.
func TestStatusLastResult(t *testing.T) {
	bad := &fakeUpstream{listErr: errors.New("exit code 3\x1b[2J" + strings.Repeat("x", 4*maxErrorText))}
	good := &fakeUpstream{tools: []*mcp.Tool{tool("a"), tool("b")}}
	h := newHarness(t, map[string]*fakeUpstream{"bad": bad, "good": good}, def("bad"), def("good"))
	ctx := context.Background()
	if st := h.broker.Status(ctx, h.sb, false); st.Servers[0].Last != nil {
		t.Fatalf("a result before the first request: %+v", st.Servers[0].Last)
	}
	if st := h.broker.Status(ctx, h.sb, true); st.Servers[0].State != StateFailed || st.Servers[0].Last != nil {
		t.Fatalf("status with tools = %+v", st.Servers)
	}
	st := h.broker.Status(ctx, h.sb, false)
	last := st.Servers[0].Last
	if st.Servers[0].State != StateStopped || last == nil || last.State != StateFailed || last.At.IsZero() ||
		!strings.HasPrefix(last.Error, "exit code 3") || strings.Contains(last.Error, "\x1b") || len(last.Error) > maxErrorText+8 {
		t.Fatalf("last result of bad = %+v", last)
	}
	if last = st.Servers[1].Last; last == nil || last.State != StateReady || last.Tools != 2 || last.Error != "" {
		t.Errorf("last result of good = %+v", last)
	}
	// Another sandbox with the same name has no result.
	other := h.sb
	other.ID = "other"
	if st := h.broker.Status(ctx, other, false); st.Servers[0].Last != nil {
		t.Errorf("another sandbox has the result %+v", st.Servers[0].Last)
	}
	// A changed definition is a new server.
	changed := def("bad")
	changed.URL += "/v2"
	h.defs.set(changed, def("good"))
	st = h.broker.Status(ctx, h.sb, false)
	if st.Servers[0].Last != nil || st.Servers[1].Last == nil {
		t.Errorf("after a change: %+v, %+v", st.Servers[0].Last, st.Servers[1].Last)
	}
	h.broker.Forget(h.sb.Name)
	if st := h.broker.Status(ctx, h.sb, false); st.Servers[1].Last != nil {
		t.Errorf("a result after Forget: %+v", st.Servers[1].Last)
	}
}

// TestResultsLimit checks that the broker keeps a limited number of
// sandboxes, and that the oldest one goes first.
func TestResultsLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &Broker{}
		for i := range maxResultSandboxes + 2 {
			s := newSandboxState(b, Sandbox{ID: "id", Name: fmt.Sprintf("s%d", i)})
			s.servers["srv"] = &serverState{def: def("srv"), served: true, state: StateFailed, err: "x"}
			b.results.keep(s)
			time.Sleep(time.Second)
		}
		if n := len(b.results.m); n != maxResultSandboxes {
			t.Errorf("results of %d sandboxes, want %d", n, maxResultSandboxes)
		}
		for i, want := range map[int]bool{0: false, 1: false, 2: true, maxResultSandboxes + 1: true} {
			got := b.results.get(Sandbox{ID: "id", Name: fmt.Sprintf("s%d", i)}) != nil
			if got != want {
				t.Errorf("sandbox %d has a result: %v, want %v", i, got, want)
			}
		}
	})
}

// slowUpstream lists its tools only at the end of the context.
type slowUpstream struct{ fakeUpstream }

func (u *slowUpstream) ListTools(ctx context.Context, _ string) (*mcp.ListToolsResult, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// TestStatusSlowServer checks that one server that does not answer in the
// time of the caller does not hide the tools of the other servers, and that
// it gets an error.
func TestStatusSlowServer(t *testing.T) {
	h := newHarness(t, map[string]*fakeUpstream{"good": {tools: []*mcp.Tool{tool("a")}}, "slow": {}}, def("good"), def("slow"))
	next := h.broker.opts.Connect
	h.broker.opts.Connect = func(ctx context.Context, sb Sandbox, srv mcpdef.Server) (Upstream, error) {
		if srv.Name == "slow" {
			return &slowUpstream{}, nil
		}
		return next(ctx, sb, srv)
	}
	// The good server always answers before the end of the time.
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		st := h.broker.Status(ctx, h.sb, true)
		if len(st.Tools) != 1 || st.Servers[0].State != StateReady {
			t.Errorf("status = %+v", st)
		}
		if s := st.Servers[1]; s.State != StateFailed || !strings.Contains(s.Error, "did not answer the request tools/list in") {
			t.Errorf("slow = %+v", s)
		}
	})
}
