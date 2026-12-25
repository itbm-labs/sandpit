package server

import (
	"fmt"
	"net"
	"os"
	"sync/atomic"
	"testing"

	"github.com/Microsoft/go-winio"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

var pipeCount atomic.Int64

// listenLocal listens where the daemon listens on this system, on a named
// pipe, and returns the address for an SDK client. A Unix socket of Windows
// is not a replacement: when the server drops a connection there, the read
// of the client does not always end.
func listenLocal(t *testing.T) (net.Listener, string) {
	t.Helper()
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("sandpit-server-test-%d-%d", os.Getpid(), pipeCount.Add(1))
	ln, err := winio.ListenPipe(`\\.\pipe\`+name, &winio.PipeConfig{
		SecurityDescriptor: winsec.OwnerOnlySDDL(sid),
		InputBufferSize:    64 << 10,
		OutputBufferSize:   64 << 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	return ln, "npipe:////./pipe/" + name
}
