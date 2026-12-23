package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

// pipeBufferSize is the size of the input and the output buffer of each
// instance of the API pipe.
const pipeBufferSize = 64 << 10

// pipeProbeTimeout limits the connection to a pipe that exists, to find
// the process that owns it.
const pipeProbeTimeout = 2 * time.Second

// listen makes the named pipe of the API (paths.PipeName):
//
//   - The access list gives access only to the user of the daemon and to
//     LocalSystem (winsec.OwnerOnlySDDL), and it takes no entries from
//     elsewhere.
//   - Windows refuses clients on other computers
//     (PIPE_REJECT_REMOTE_CLIENTS).
//   - The first instance is made with FILE_CREATE, which is the
//     first-instance flag (FILE_FLAG_FIRST_PIPE_INSTANCE): when a pipe
//     with the name exists, listen fails. So a second daemon cannot listen
//     on the pipe of a daemon that runs, and a process that made the pipe
//     first cannot get the API connections of the daemon.
//
// The access list also lets a process of the same user with a restricted
// token open the pipe. The peer check of each connection
// (peercred.Listener) refuses such a process.
func listen(name string) (net.Listener, error) {
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", name, err)
	}
	ln, err := winio.ListenPipe(name, &winio.PipeConfig{
		SecurityDescriptor: winsec.OwnerOnlySDDL(sid),
		InputBufferSize:    pipeBufferSize,
		OutputBufferSize:   pipeBufferSize,
	})
	if err != nil {
		return nil, pipeListenError(name, err)
	}
	return ln, nil
}

// listenRemote makes the named pipe of the remote socket
// (paths.RemotePipeName) as listen does for the API pipe. A pipe goes
// away with its last handle, so no pipe of a daemon that stopped is left.
func listenRemote(name string, _ *slog.Logger) (net.Listener, error) {
	return listen(name)
}

// pipeListenError makes the error of a failed listen. When the pipe exists,
// the error names the process that owns it, if this process can see it.
func pipeListenError(name string, err error) error {
	if !pipeExists(err) {
		return fmt.Errorf("listen on %s: %w", name, err)
	}
	pid, sid := pipeOwner(name)
	switch {
	case pid > 0 && sid != "":
		return fmt.Errorf("another process (PID %d, SID %s) owns the named pipe %s; stop it first (sandpit daemon stop)", pid, sid, name)
	case pid > 0:
		return fmt.Errorf("another process (PID %d) owns the named pipe %s; stop it first (sandpit daemon stop)", pid, name)
	}
	return fmt.Errorf("another process owns the named pipe %s, and this daemon cannot see which process; stop it first (sandpit daemon stop): %w", name, err)
}

// pipeExists tells if a listen error says that a pipe with the name
// exists. NtCreateNamedPipeFile with FILE_CREATE gives access denied for a
// pipe that exists, or a name collision.
func pipeExists(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_ALREADY_EXISTS) ||
		errors.Is(err, windows.ERROR_PIPE_BUSY) || errors.Is(err, windows.ERROR_FILE_EXISTS)
}

// pipeOwner returns the process ID and the user SID of the server of the
// named pipe name, or zero values when this process cannot connect to it
// or read its token.
func pipeOwner(name string) (pid int, sid string) {
	ctx, cancel := context.WithTimeout(context.Background(), pipeProbeTimeout)
	defer cancel()
	c, err := winio.DialPipeContext(ctx, name)
	if err != nil {
		return 0, ""
	}
	defer c.Close()
	f, ok := c.(interface{ Fd() uintptr })
	if !ok {
		return 0, ""
	}
	var id uint32
	if err := windows.GetNamedPipeServerProcessId(windows.Handle(f.Fd()), &id); err != nil || id == 0 {
		return 0, ""
	}
	pid = int(id)
	if info, err := winsec.TokenInfo(pid); err == nil {
		sid = info.SID
	}
	return pid, sid
}

// dialAPI connects to the API pipe name, for the health check of another
// daemon. A missing pipe fails at once.
func dialAPI(ctx context.Context, name string) (net.Conn, error) {
	return winio.DialPipeContext(ctx, name)
}

// removeStaleSocket does nothing on Windows: a named pipe goes away when
// the last handle to it closes, also after a crash. When a process holds a
// pipe with the name, listen fails and names that process.
func removeStaleSocket(string, int, *slog.Logger) error { return nil }

// removeSocket does nothing on Windows: the pipe goes away when the
// listener closes.
func removeSocket(string) error { return nil }
