package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/neterr"
	"github.com/itbm-labs/sandpit/internal/peercred"
	"github.com/itbm-labs/sandpit/internal/winsec"
)

// dialStdioTimeout limits the connection to the socket of the daemon.
const dialStdioTimeout = 5 * time.Second

// noDaemonMessage starts the error of dial-stdio when no daemon listens on
// the socket. A client shows the last line of the stderr of ssh, so the
// message is one line.
const noDaemonMessage = "cannot connect to the Sandpit daemon on this server"

func (a *app) dialStdioCmd() *cobra.Command {
	var socket string
	cmd := &cobra.Command{
		Use:   "dial-stdio [--socket PATH]",
		Short: "Connect stdin and stdout to the daemon, for a client over SSH",
		Long: `Dial-stdio connects its stdin and its stdout to the socket of the daemon
on this computer. A client with --host ssh://USER@SERVER runs
"sandpit system dial-stdio" on the server through ssh, for each connection.
You do not run this command yourself.

The default socket is the remote socket of the daemon (sandpitd-remote.sock
in the runtime folder). The daemon makes it when the setting remote.ssh is
on, which is the default. Each request on the remote socket needs a token.
When remote.ssh is off, dial-stdio uses the local socket of the daemon,
which needs no token. --socket selects another socket.

Dial-stdio ignores --host and SANDPIT_HOST, so a remote host cannot chain
to another host. It connects only to a daemon of the same user, or of root.
It refuses to run in a terminal.

To let an SSH key run only this command, put this text before the key in
~/.ssh/authorized_keys on the server:

  command="sandpit system dial-stdio",restrict`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if a.term.StdinIsTerminal() || a.term.StdoutIsTerminal() {
				return &sandpitError{
					msg:  "dial-stdio connects stdin and stdout to the daemon for a client over SSH, so it does not run in a terminal",
					hint: "On the client computer, use: sandpit --host ssh://USER@SERVER ls",
				}
			}
			if socket == "" {
				p, err := a.d.Paths()
				if err != nil {
					return &cmdError{msg: noDaemonMessage + ": " + err.Error()}
				}
				socket = p.RemoteSocket()
				// With remote.ssh off, the daemon has no remote socket, and
				// the clients over SSH use the local socket. A settings file
				// that cannot be read keeps the remote socket, which needs a
				// token.
				if s, err := config.Load(p.SettingsFile()); err == nil && !s.RemoteSSHEnabled() {
					socket = p.Socket()
				}
			}
			return a.dialStdio(cmd.Context(), socket)
		},
	}
	cmd.Flags().StringVar(&socket, "socket", "", "the socket of the daemon (the default is the remote socket, or the local socket when remote.ssh is off)")
	return cmd
}

// dialStdio connects to the daemon socket and copies the bytes between the
// socket and stdin and stdout. At the end of stdin, it closes the write side
// of the connection and waits for the daemon to close the connection. It
// returns when the daemon closes the connection.
func (a *app) dialStdio(ctx context.Context, socket string) error {
	conn, err := dialDaemonSocket(ctx, socket)
	if err != nil {
		return &cmdError{msg: fmt.Sprintf("%s (%s: %s); start it with: sandpit daemon start", noDaemonMessage, socket, dialCause(err))}
	}
	defer conn.Close()
	if err := checkSocketPeer(conn); err != nil {
		return &cmdError{msg: fmt.Sprintf("%s: %s: %v", noDaemonMessage, socket, err)}
	}
	go func() {
		_, _ = io.Copy(conn, a.stdin)
		if cw, ok := conn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()
	// An error here means that the client or the daemon closed the
	// connection. Both are a normal end.
	_, _ = io.Copy(a.out, conn)
	return nil
}

// dialCause returns the reason of a dial error in a few words.
func dialCause(err error) string {
	switch {
	case errors.Is(err, os.ErrNotExist), errors.Is(err, syscall.ENOENT):
		return "the socket does not exist"
	case neterr.Is(err, syscall.ECONNREFUSED):
		return "connection refused"
	case errors.Is(err, os.ErrPermission), errors.Is(err, syscall.EACCES):
		return "permission denied"
	case errors.Is(err, context.DeadlineExceeded):
		return "no answer"
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Err != nil {
		return op.Err.Error()
	}
	return err.Error()
}

// checkSocketPeer checks that the process on the socket is the daemon of
// this user, or root, as the SDK does.
func checkSocketPeer(conn net.Conn) error {
	cr, err := peercred.Get(conn)
	if err != nil {
		return fmt.Errorf("check the owner of the socket: %w", err)
	}
	if err := cr.CheckSameUser(); err != nil {
		if runtime.GOOS == "windows" {
			var pe *winsec.PeerError
			if errors.As(err, &pe) {
				return fmt.Errorf("the process on the socket %s (SID %s, PID %d), so it is not your daemon", pe.Reason, cr.SID, cr.PID)
			}
			return fmt.Errorf("the process on the socket belongs to another user (SID %s, PID %d), so it is not your daemon", cr.SID, cr.PID)
		}
		return fmt.Errorf("the process on the socket is another user (uid %d, PID %d), not your daemon", cr.UID, cr.PID)
	}
	return nil
}
