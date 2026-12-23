package client

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"

	"github.com/itbm-labs/sandpit/internal/paths"
)

// noPipeError keeps the dial error of a missing pipe, with a clear text.
type noPipeError struct{ err error }

func (e *noPipeError) Error() string { return errNoPipe.Error() }

func (e *noPipeError) Unwrap() []error { return []error{errNoPipe, e.err} }

// dialDaemon connects to the daemon: to a named pipe (\\.\pipe\NAME), or
// to an AF_UNIX socket for any other path. The client connects to a pipe
// at the anonymous impersonation level, so the server cannot act as the
// user of the client. The caller then checks the process at the other end
// (checkDaemonPeer): a process of the same user with less access, for
// example a jailed helper, can make an instance of the pipe while the
// daemon restarts.
func dialDaemon(ctx context.Context, socket string) (net.Conn, error) {
	if !isPipe(socket) {
		d := &net.Dialer{Timeout: dialTimeout}
		c, err := d.DialContext(ctx, "unix", socket)
		if err != nil {
			return nil, socketError(socket, err)
		}
		return c, nil
	}
	dctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	c, err := winio.DialPipeContext(dctx, socket)
	if errors.Is(err, os.ErrNotExist) {
		return nil, &noPipeError{err: err}
	}
	return c, err
}

// socketError adds the portable error of a failed dial of an AF_UNIX
// socket. Windows gives a Winsock error that syscall.ENOENT and
// syscall.ECONNREFUSED do not match, and the error of a missing socket file
// does not tell that the file is missing.
func socketError(socket string, err error) error {
	if _, serr := os.Lstat(socket); errors.Is(serr, os.ErrNotExist) {
		return fmt.Errorf("%w: %w", syscall.ENOENT, err)
	}
	if errors.Is(err, windows.WSAECONNREFUSED) {
		return fmt.Errorf("%w: %w", syscall.ECONNREFUSED, err)
	}
	return err
}

// isPipe tells if socket is the name of a named pipe on this computer.
func isPipe(socket string) bool {
	return len(socket) > len(paths.PipePrefix) && strings.EqualFold(socket[:len(paths.PipePrefix)], paths.PipePrefix)
}

// pipeHost accepts the named pipe name of an npipe:// host.
func pipeHost(_, name string) (string, error) { return name, nil }

// sshSysProcAttr starts each ssh process in a new process group, so a
// Ctrl-C in the console goes to the program, which can then end its
// requests, and not straight to its ssh connections.
func sshSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

// killSSH stops an ssh process.
func killSSH(p *os.Process) { _ = p.Kill() }

// checkBundleMode accepts each client bundle file on Windows. The mode bits
// of a file do not tell who has access on Windows. Keep the file in a
// folder of your user profile.
func checkBundleMode(os.FileInfo) error { return nil }
