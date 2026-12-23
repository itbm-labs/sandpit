package sshagent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Microsoft/go-winio"
	"golang.org/x/crypto/ssh/agent"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

var pipeCount atomic.Int64

// listenEndpoint listens at a new path that the checks of this system
// accept: a named pipe that only the user can open.
func listenEndpoint(t testing.TB) (net.Listener, string) {
	t.Helper()
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	p := fmt.Sprintf(`\\.\pipe\sandpit-sshagent-test-%d-%d`, os.Getpid(), pipeCount.Add(1))
	ln, err := winio.ListenPipe(p, &winio.PipeConfig{SecurityDescriptor: winsec.OwnerOnlySDDL(sid)})
	if err != nil {
		t.Fatal(err)
	}
	return ln, p
}

// needSocketAgent skips a test of Unix agent sockets. Windows gives no user
// ID for a socket, so the daemon refuses each one (see the package
// documentation), and no socket there can pass. TestWindowsAgent has the
// tests of the agent pipe and of the refused socket.
func needSocketAgent(t testing.TB) {
	t.Helper()
	t.Skip("Windows has no agent socket that can pass the checks; see TestWindowsAgent")
}

// TestWindowsAgent checks the discovery on Windows: the agent pipe comes
// first, a pipe that does not exist is skipped, and a Unix socket is refused
// with a clear reason.
func TestWindowsAgent(t *testing.T) {
	ctx := context.Background()
	e := testEnv(t)
	sock := listenAgent(t, filepath.Join(e.home, ".1password"), agent.NewKeyring())

	// Only the socket: no agent. The error names the pipe to use.
	_, err := e.discover(ctx, "")
	var de *DiscoverError
	if !errors.As(err, &de) || !strings.Contains(err.Error(), OpenSSHPipe) || strings.Contains(err.Error(), "uid") {
		t.Fatalf("only a socket: %v", err)
	}
	_, err = e.discover(ctx, sock)
	wantSocketError(t, err, "cannot be checked")
	_, err = e.discover(ctx, "~/.1password/agent.sock")
	wantSocketError(t, err, "cannot be checked")

	pipe := serveAgent(t, agent.NewKeyring())
	e.first = []Candidate{{Path: pipe + "-missing", Source: SourceOpenSSH}, {Path: pipe, Source: SourceOpenSSH}}
	s, err := e.discover(ctx, "")
	if err != nil || s.Path != pipe || s.Source != SourceOpenSSH {
		t.Fatalf("pipe: %+v, %v", s, err)
	}
	_, err = e.discover(ctx, pipe+"-missing")
	wantSocketError(t, err, "does not exist")
}
