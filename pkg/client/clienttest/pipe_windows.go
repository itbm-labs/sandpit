package clienttest

import (
	"crypto/sha256"
	"encoding/hex"
	"net"

	"github.com/Microsoft/go-winio"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

// listenPipe makes the named pipe of the fake daemon, as the daemon does,
// and returns its host value. The name comes from the socket path, so a
// fake that starts again on the same path has the same host.
//
// A client on a Unix socket is not reliable on Windows: when the server
// closes the connection early, the client sometimes gets no end of the
// stream and waits with no limit.
func listenPipe(socket string) (net.Listener, string, error) {
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256([]byte(socket))
	name := "sandpit-clienttest-" + hex.EncodeToString(sum[:8])
	ln, err := winio.ListenPipe(`\\.\pipe\`+name, &winio.PipeConfig{
		SecurityDescriptor: winsec.OwnerOnlySDDL(sid),
		InputBufferSize:    64 << 10,
		OutputBufferSize:   64 << 10,
	})
	if err != nil {
		return nil, "", err
	}
	return ln, "npipe:////./pipe/" + name, nil
}
