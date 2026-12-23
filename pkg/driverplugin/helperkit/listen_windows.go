package helperkit

import "net"

// listenUnix listens on the Unix socket p. Windows has no file modes: the
// socket file gets the access list of its folder. Put the socket in a
// folder that only the user and LocalSystem can open, for example the
// runtime folder of the sandbox.
func listenUnix(p string) (*net.UnixListener, error) {
	return net.ListenUnix("unix", &net.UnixAddr{Name: p, Net: "unix"})
}
