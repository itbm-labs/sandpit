package sshagent

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"strings"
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
// LOCAL_PEERCRED (the data of getpeereid).
func peerUID(c *net.UnixConn) (int, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *unix.Xucred
	var serr error
	if err := raw.Control(func(fd uintptr) {
		cred, serr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if serr != nil {
		return 0, serr
	}
	return int(cred.Uid), nil
}

// runtimeDir returns $XDG_RUNTIME_DIR. macOS does not set it, so the list
// usually has no entries in the runtime folder.
func runtimeDir() string { return os.Getenv("XDG_RUNTIME_DIR") }

// launchctl is the path of the launchctl command. The path is fixed, so that
// PATH cannot change it.
const launchctl = "/bin/launchctl"

// maxLaunchdOutput limits the output of launchctl.
const maxLaunchdOutput = 4096

// launchdSocket returns the SSH_AUTH_SOCK value that launchd gives to the
// processes of the user session. It returns "" when launchd has no value.
var launchdSocket = func(ctx context.Context) (string, error) {
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, launchctl, "getenv", "SSH_AUTH_SOCK")
	cmd.Stdout = &limitWriter{w: &out, n: maxLaunchdOutput}
	if err := cmd.Run(); err != nil {
		return "", err
	}
	p := strings.TrimSpace(out.String())
	if strings.ContainsAny(p, "\x00\n") {
		return "", errors.New("launchctl gave a value that is not a path")
	}
	return p, nil
}

// limitWriter keeps at most n bytes and drops the rest.
type limitWriter struct {
	w *bytes.Buffer
	n int
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if room := l.n - l.w.Len(); room > 0 {
		l.w.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}
