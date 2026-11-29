package sshagent

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

// openNoWait is the open flag that stops a wait for the writer of a named
// pipe.
const openNoWait = unix.O_NONBLOCK

// fileOwner returns the user ID of the owner of a file.
func fileOwner(fi os.FileInfo) (int, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Uid), true
}

// peerUID returns the user ID of the process that serves the socket, from
// SO_PEERCRED.
func peerUID(c *net.UnixConn) (int, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *unix.Ucred
	var serr error
	if err := raw.Control(func(fd uintptr) {
		cred, serr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if serr != nil {
		return 0, serr
	}
	return int(cred.Uid), nil
}

// userRuntimeBase is the folder of the runtime folders of systemd-logind.
const userRuntimeBase = "/run/user"

// runtimeDir returns $XDG_RUNTIME_DIR. With no value, it returns
// /run/user/<uid> when that folder exists.
func runtimeDir() string {
	if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" {
		return d
	}
	d := filepath.Join(userRuntimeBase, strconv.Itoa(os.Getuid()))
	if fi, err := os.Stat(d); err == nil && fi.IsDir() {
		return d
	}
	return ""
}

// launchdSocket is nil on Linux: there is no launchd.
var launchdSocket func(context.Context) (string, error)
