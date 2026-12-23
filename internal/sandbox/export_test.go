package sandbox

import (
	"testing"

	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The names in this file are for the tests of the package sandbox_test.
// Those tests can import packages that import this package, for example
// internal/mcpgw.

// HelperTestEnv is a test environment with a fake driver and a running
// parent sandbox.
type HelperTestEnv struct {
	te *testEnv
	// Parent is the running parent sandbox.
	Parent *Sandbox
}

// NewHelperTestEnv returns a test environment with a running parent
// sandbox.
func NewHelperTestEnv(t *testing.T) *HelperTestEnv {
	te := newTestEnv(t)
	return &HelperTestEnv{te: te, Parent: runningParent(te)}
}

// Manager returns the sandbox manager of the environment.
func (e *HelperTestEnv) Manager() *Manager { return e.te.m }

// Get returns a sandbox. The test fails when it does not exist.
func (e *HelperTestEnv) Get(key string) *Sandbox { return e.te.get(key) }

// MustOp waits for an operation. The test fails when it fails.
func (e *HelperTestEnv) MustOp(op *Operation, err error) *Operation { return e.te.mustOp(op, err) }

// ServeMCP makes the guest of the sandbox with the ID id run srv for each
// process that starts in it.
func (e *HelperTestEnv) ServeMCP(id string, srv *mcp.Server) {
	g := e.te.drv.guest(id)
	g.mu.Lock()
	g.attach = mcpAttach(srv)
	g.mu.Unlock()
}

// StdioServerForTest returns a valid definition of a stdio server.
func StdioServerForTest(name string) mcpdef.Server { return stdioServer(name) }

// Eventually waits until f is true. The test fails after a time.
func Eventually(t *testing.T, what string, f func() bool) { eventually(t, what, f) }
