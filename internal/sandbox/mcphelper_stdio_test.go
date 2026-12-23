package sandbox_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/internal/mcpgw"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The tests in this file use internal/mcpgw, which imports this package.
// So they are in the package sandbox_test.

// HelperProcess is the process of a stdio server of the broker.
var _ mcpgw.StdioProcess = (*sandbox.HelperProcess)(nil)

// TestHelperStdioUpstream runs the stdio upstream of the broker on a
// helper: the start function makes sure that the helper runs, and starts
// the server in it. The stop of the helper is not a failure: the next
// request starts the helper and the server again.
func TestHelperStdioUpstream(t *testing.T) {
	te := sandbox.NewHelperTestEnv(t)
	m, parent := te.Manager(), te.Parent
	server := mcp.NewServer(&mcp.Implementation{Name: "fs", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "echo", InputSchema: map[string]any{"type": "object"}},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "echo:" + string(req.Params.Arguments)}}}, nil
		})
	var mu sync.Mutex
	var procs []*sandbox.HelperProcess
	start := func(ctx context.Context, sb mcpgw.Sandbox, srv mcpdef.Server) (mcpgw.StdioProcess, error) {
		name, err := m.EnsureHelper(ctx, sb.Name, srv)
		if err != nil {
			return nil, err
		}
		te.ServeMCP(te.Get(name).ID, server)
		p, err := m.StartHelperProcess(ctx, name, srv.Command, nil)
		if err != nil {
			return nil, err
		}
		mu.Lock()
		procs = append(procs, p)
		mu.Unlock()
		return p, nil
	}
	srv := sandbox.StdioServerForTest("fs")
	u, err := mcpgw.NewStdioUpstream(mcpgw.Sandbox{ID: parent.ID, Name: parent.Name, Agent: parent.Agent}, srv,
		mcpgw.StdioOptions{Start: start, Redact: func(s string) string { return s }})
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	call := func() (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		r, err := u.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{"a": 1}})
		if err != nil {
			return "", err
		}
		return r.Content[0].(*mcp.TextContent).Text, nil
	}
	if got, err := call(); err != nil || got != `echo:{"a":1}` {
		t.Fatalf("call: %q %v", got, err)
	}
	h := te.Get(m.HelperName(parent.Name, srv.Key()))
	if h.Helper == nil || h.State != sandbox.StateRunning {
		t.Fatalf("helper %s: %s", h.Name, h.State)
	}

	te.MustOp(m.Stop(context.Background(), h.ID, 0))
	mu.Lock()
	first := procs[0]
	mu.Unlock()
	if code := first.Wait(); code != -1 || !first.StoppedByHost() {
		t.Errorf("after the stop of the helper: exit code %d, stopped by host %v", code, first.StoppedByHost())
	}
	sandbox.Eventually(t, "a call after the stop of the helper", func() bool {
		got, err := call()
		return err == nil && got == `echo:{"a":1}`
	})
	if sb := te.Get(h.ID); sb.State != sandbox.StateRunning {
		t.Errorf("the helper did not start again: %s", sb.State)
	}

	// Close stops the server in the helper. The helper keeps running.
	mu.Lock()
	last := procs[len(procs)-1]
	mu.Unlock()
	_ = u.Close()
	select {
	case <-last.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not stop the server")
	}
	if sb := te.Get(h.ID); sb.State != sandbox.StateRunning {
		t.Errorf("Close changed the helper: %s", sb.State)
	}
}
