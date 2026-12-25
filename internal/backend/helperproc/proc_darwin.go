package helperproc

import (
	"context"
	"fmt"
	"net"
	"os"

	"golang.org/x/sys/unix"
)

// szomb is the state of a zombie process (SZOMB of <sys/proc.h>).
const szomb = 5

// IsHelper tells if pid is a running "sandpit-vmm <subcommand> --config
// <config>" process, for example "sandpit-vmm vz --config vmm.json". It
// reads the arguments of the process with the sysctl kern.procargs2, so it
// sees only processes of the same user (or all processes as root). It
// protects against a PID that the system used again. It does not check
// the name of the program (the first argument). A zombie process is not
// running.
func IsHelper(pid int, subcommand, config string) bool {
	c, ok := helperConfig(pid, subcommand)
	return ok && c == config
}

// helperConfig returns the config argument of the running "sandpit-vmm
// <subcommand> --config <config>" process pid. It returns false when pid is
// no such process.
func helperConfig(pid int, subcommand string) (string, bool) {
	if pid <= 1 {
		return "", false
	}
	data, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return "", false
	}
	args, err := parseProcArgs(data)
	if err != nil {
		return "", false
	}
	config, ok := helperArg(args, subcommand)
	if !ok {
		return "", false
	}
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(kp.Proc.P_pid) != pid {
		return "", false
	}
	return config, kp.Proc.P_stat != szomb
}

// DialUnixNoFollow connects to the Unix socket at p. It refuses a symbolic
// link and anything that is not a socket. macOS has no O_PATH, so the
// check of the file and the connection are two steps. After the
// connection, DialUnixNoFollow checks that the peer socket is bound to p
// and belongs to this user: a link that replaces the socket between the
// two steps leads to another socket, which is bound to another path.
func DialUnixNoFollow(ctx context.Context, p string) (net.Conn, error) {
	fi, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if fi.Mode().Type() != os.ModeSocket {
		return nil, fmt.Errorf("%s is not a socket", p)
	}
	var dialer net.Dialer
	c, err := dialer.DialContext(ctx, "unix", p)
	if err != nil {
		return nil, err
	}
	if err := checkPeer(c, p); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// checkPeer checks that the peer of the Unix connection c is bound to the
// path p and belongs to this user or to root.
func checkPeer(c net.Conn, p string) error {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return fmt.Errorf("%s: not a Unix connection", p)
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return err
	}
	var sa unix.Sockaddr
	var cred *unix.Xucred
	var serr, cerr error
	if err := raw.Control(func(fd uintptr) {
		sa, serr = unix.Getpeername(int(fd))
		cred, cerr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	}); err != nil {
		return err
	}
	if serr != nil {
		return fmt.Errorf("%s: read the peer address: %w", p, serr)
	}
	if cerr != nil {
		return fmt.Errorf("%s: read the peer user: %w", p, cerr)
	}
	if su, ok := sa.(*unix.SockaddrUnix); !ok || su.Name != p {
		return fmt.Errorf("%s: the peer socket is bound to another path", p)
	}
	if uid := int(cred.Uid); uid != os.Geteuid() && uid != 0 {
		return fmt.Errorf("%s: the peer socket belongs to the user %d", p, uid)
	}
	return nil
}
