package peercred

import (
	"errors"
	"net"
	"os"

	"golang.org/x/sys/unix"
)

func myUID() int { return os.Getuid() }

// xucredVersion is XUCRED_VERSION of <sys/ucred.h>.
const xucredVersion = 0

// get reads the credentials of the peer from LOCAL_PEERCRED (the user and
// the first group, as getpeereid gives them) and LOCAL_PEERPID. macOS
// takes the user and the group when the peer connects or listens, and
// keeps them after the peer closes the connection. It gives the process ID
// only while the peer is connected (ENOTCONN after that). PID is then 0.
// No peer check uses the PID: it is only for messages.
func get(c net.Conn) (Cred, error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return Cred{}, errors.New("not a Unix socket connection")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return Cred{}, err
	}
	var cred *unix.Xucred
	var pid int
	var serr, perr error
	if err := raw.Control(func(fd uintptr) {
		cred, serr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		pid, perr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	}); err != nil {
		return Cred{}, err
	}
	if serr != nil {
		return Cred{}, serr
	}
	if cred.Version != xucredVersion {
		return Cred{}, errors.New("unknown version of the peer credentials")
	}
	out := Cred{UID: int(cred.Uid)}
	if cred.Ngroups > 0 {
		out.GID = int(cred.Groups[0])
	}
	if perr == nil {
		out.PID = pid
	}
	return out, nil
}
