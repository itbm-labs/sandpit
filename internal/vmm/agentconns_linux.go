package vmm

import (
	"fmt"
	"log/slog"
	"net"
	"os"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/connpass"
	"github.com/itbm-labs/sandpit/internal/peercred"
)

// agentConns gives the connections of the daemon to the guest agent of a
// gVisor sandbox. The helper listens on the agent socket
// (vmmconf.Config.AgentSocketPath), accepts each connection, and sends it
// to sandpit-init over a socket pair (package connpass). runsc gives the
// other end of the pair to sandpit-init (--pass-fd). The guest thus has no
// folder of the host for its socket, and it can only answer on the
// connections that it gets.
//
// The helper makes the sockets before its jail, which refuses new sockets.
// The jail permits accept, and the send of a file descriptor on the pair.
type agentConns struct {
	ln net.Listener
	// relay is the end of the helper.
	relay *net.UnixConn
	// guest is the end of the guest. startRunsc closes it when runsc has
	// its copy.
	guest *os.File
	log   *slog.Logger
}

// listenAgent makes the agent socket at path and the socket pair. Only the
// host user (UID 0 in the user namespace) and root can connect.
func listenAgent(path string, log *slog.Logger) (*agentConns, error) {
	_ = os.Remove(path)
	old := unix.Umask(0o077)
	ln, err := net.Listen("unix", path)
	unix.Umask(old)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", path, err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(true)
	relay, guest, err := connpass.Pair()
	if err != nil {
		ln.Close()
		return nil, err
	}
	return &agentConns{
		ln: &peercred.Listener{Listener: ln, OnReject: func(err error) {
			log.Warn("connection to the guest agent refused", "err", err)
		}},
		relay: relay,
		guest: guest,
		log:   log,
	}, nil
}

// serve sends the connections to the guest until close. While the guest
// agent does not read them, for example before its start, they wait.
func (a *agentConns) serve() {
	err := connpass.Relay(a.ln, a.relay, func(err error) {
		a.log.Warn("cannot give a connection to the guest agent", "err", err)
	})
	if err != nil {
		a.log.Error("the connections to the guest agent stopped", "err", err)
	}
}

func (a *agentConns) close() {
	a.ln.Close()
	a.relay.Close()
	a.guest.Close()
}
