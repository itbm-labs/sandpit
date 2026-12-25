package clienttest

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"strings"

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
	sum := sha256.Sum256([]byte(socket))
	pipe := pipePrefix + "sandpit-clienttest-" + hex.EncodeToString(sum[:8])
	ln, err := Listen(pipe)
	if err != nil {
		return nil, "", err
	}
	return ln, pipeHost(pipe), nil
}

// pipePrefix is the start of the path of each named pipe of this computer.
const pipePrefix = `\\.\pipe\`

// Listen listens on the socket of a daemon (paths.Socket). On Windows, that
// is a named pipe. For another path, Listen makes a Unix socket.
func Listen(socket string) (net.Listener, error) {
	if !strings.HasPrefix(socket, pipePrefix) {
		return net.Listen("unix", socket)
	}
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		return nil, err
	}
	return winio.ListenPipe(socket, &winio.PipeConfig{
		SecurityDescriptor: winsec.OwnerOnlySDDL(sid),
		InputBufferSize:    64 << 10,
		OutputBufferSize:   64 << 10,
	})
}

// pipeHost returns the host value of a named pipe, or "" for another path.
func pipeHost(socket string) string {
	if name, ok := strings.CutPrefix(socket, pipePrefix); ok {
		return "npipe:////./pipe/" + name
	}
	return ""
}
