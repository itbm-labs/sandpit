//go:build !windows

package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
)

// listen makes the API socket with mode 0600.
func listen(sock string) (net.Listener, error) {
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", sock, err)
	}
	// The runtime folder has mode 0700 and the listener checks the peer, so
	// the short time before the chmod is not a risk. No connection is
	// accepted before the chmod.
	if err := os.Chmod(sock, 0o600); err != nil {
		ln.Close()
		return nil, fmt.Errorf("set the mode of %s: %w", sock, err)
	}
	return ln, nil
}

// listenRemote makes the remote socket with mode 0600. Only one daemon
// runs for the runtime folder (acquireInstance), so a socket that is at
// the path is from a daemon that stopped: listenRemote removes it first.
// It refuses a file that is not a socket.
func listenRemote(sock string, log *slog.Logger) (net.Listener, error) {
	if err := removeStaleSocket(sock, 0, log); err != nil {
		return nil, err
	}
	return listen(sock)
}

// dialAPI connects to the API socket sock, for the health check of another
// daemon. A missing socket fails at once.
func dialAPI(ctx context.Context, sock string) (net.Conn, error) {
	if _, err := os.Lstat(sock); err != nil {
		return nil, err
	}
	var d net.Dialer
	return d.DialContext(ctx, "unix", sock)
}

// removeStaleSocket removes the socket of a daemon that does not answer.
// pid is the process in the PID file, or 0. It refuses a file that is not
// a socket.
func removeStaleSocket(sock string, pid int, log *slog.Logger) error {
	fi, err := os.Lstat(sock)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check the socket %s: %w", sock, err)
	}
	if fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("%s exists and is not a socket; remove it", sock)
	}
	if pid > 0 && pid != os.Getpid() && processAlive(pid) {
		log.Warn("the process of the PID file runs, but it does not answer on the socket", "pid", pid)
	}
	if err := os.Remove(sock); err != nil {
		return fmt.Errorf("remove the stale socket %s: %w", sock, err)
	}
	log.Info("removed a stale socket", "socket", sock)
	return nil
}

// removeSocket removes the API socket at a stop.
func removeSocket(sock string) error { return os.Remove(sock) }
