package peercred

import (
	"errors"
	"fmt"
	"math"
	"net"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

func init() { currentSID = winsec.CurrentUserSID }

// myUID is -1 on Windows, as os.Getuid gives it. A peer always has a SID
// on Windows, so checkCred never compares user IDs.
func myUID() int { return -1 }

// sioAFUnixGetPeerPID is SIO_AF_UNIX_GETPEERPID: the process ID of the
// peer of an AF_UNIX socket.
const sioAFUnixGetPeerPID = windows.IOC_OUT | windows.IOC_VENDOR | 256

// get finds the process at the other end of c and reads its access token.
// For a named pipe, the process is the client when c is the server end,
// and the server when c is the client end. A peer process that this
// process may not open, for example a process of another user with a
// stricter access list, gives an error, so the check fails closed.
func get(c net.Conn) (Cred, error) {
	pid, err := peerPID(c)
	if err != nil {
		return Cred{}, err
	}
	info, err := winsec.TokenInfo(pid)
	if err != nil {
		return Cred{}, fmt.Errorf("read the token of the peer process %d: %w", pid, err)
	}
	return Cred{
		PID:          pid,
		UID:          -1,
		GID:          -1,
		SID:          info.SID,
		Restricted:   info.Restricted,
		AppContainer: info.AppContainer,
		Integrity:    info.Integrity,
	}, nil
}

// peerPID returns the process ID of the peer of an AF_UNIX connection or
// of a named pipe connection of go-winio.
func peerPID(c net.Conn) (int, error) {
	if uc, ok := c.(*net.UnixConn); ok {
		return unixPeerPID(uc)
	}
	f, ok := c.(interface{ Fd() uintptr })
	if !ok {
		return 0, errors.New("not a named pipe or AF_UNIX connection")
	}
	h := windows.Handle(f.Fd())
	var flags uint32
	if err := windows.GetNamedPipeInfo(h, &flags, nil, nil, nil); err != nil {
		return 0, fmt.Errorf("not a named pipe connection: %w", err)
	}
	var id uint32
	var err error
	if flags&windows.PIPE_SERVER_END != 0 {
		err = windows.GetNamedPipeClientProcessId(h, &id)
	} else {
		err = windows.GetNamedPipeServerProcessId(h, &id)
	}
	if err != nil {
		return 0, fmt.Errorf("read the process at the other end of the named pipe: %w", err)
	}
	return checkPID(id)
}

// checkAnswerLen checks the length that Windows gives for the answer of
// SIO_AF_UNIX_GETPEERPID. Windows writes the process ID, but some versions
// give the length 0 (https://github.com/microsoft/WSL/issues/4676). So 0 is
// not an error here: the buffer starts at 0, and checkPID refuses process
// ID 0, which is the value when Windows wrote nothing.
func checkAnswerLen(err error, n uint32) error {
	if err == nil && n != 0 && n != 4 {
		return fmt.Errorf("the answer has %d bytes, want 4", n)
	}
	return err
}

// unixPeerPID returns the process ID of the peer of an AF_UNIX connection.
func unixPeerPID(uc *net.UnixConn) (int, error) {
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0, err
	}
	var id uint32
	var ierr error
	if err := raw.Control(func(fd uintptr) {
		var n uint32
		ierr = windows.WSAIoctl(windows.Handle(fd), sioAFUnixGetPeerPID, nil, 0,
			(*byte)(unsafe.Pointer(&id)), uint32(unsafe.Sizeof(id)), &n, nil, 0)
		ierr = checkAnswerLen(ierr, n)
	}); err != nil {
		return 0, err
	}
	if ierr != nil {
		return 0, fmt.Errorf("read the peer process of the socket: %w", ierr)
	}
	return checkPID(id)
}

// UnixPeerPID returns the process ID of the peer of an AF_UNIX connection.
// It does not check the user of the peer. It never returns 0.
func UnixPeerPID(uc *net.UnixConn) (int, error) { return unixPeerPID(uc) }

// checkPID refuses process ID 0 (the idle process), which Windows gives
// when it does not know the peer.
func checkPID(id uint32) (int, error) {
	if id == 0 || uint64(id) > math.MaxInt32 {
		return 0, fmt.Errorf("bad peer process ID %d", id)
	}
	return int(id), nil
}
