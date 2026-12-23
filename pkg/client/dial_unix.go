//go:build !windows

package client

import (
	"context"
	"fmt"
	"net"
	"os"
	"syscall"
)

// dialDaemon connects to the Unix socket of the daemon.
func dialDaemon(ctx context.Context, socket string) (net.Conn, error) {
	d := &net.Dialer{Timeout: dialTimeout}
	return d.DialContext(ctx, "unix", socket)
}

// pipeHost refuses a named pipe host: named pipes exist only on Windows.
func pipeHost(host, _ string) (string, error) {
	return "", fmt.Errorf("bad host %q: a named pipe (npipe://) works only on Windows; use unix:///path", host)
}

// sshSysProcAttr puts each ssh process in its own process group. So a
// Ctrl-C in the terminal goes to the program, which can then end its
// requests, and not straight to its ssh connections.
func sshSysProcAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setpgid: true} }

// killSSH stops an ssh process and each other process of its process
// group. A wrapper of WithSSHCommand that starts ssh as a child process
// then does not leave that ssh process behind.
func killSSH(p *os.Process) {
	// The process group has the ID of the ssh process (Setpgid).
	_ = syscall.Kill(-p.Pid, syscall.SIGKILL)
	_ = p.Kill()
}

// checkBundleMode refuses a client bundle file that other users can have
// access to, as ssh does for a private key: the bundle has a private key
// and a token.
func checkBundleMode(fi os.FileInfo) error {
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("other users can have access to the file (mode %04o); run chmod 600 on it", perm)
	}
	return nil
}
