package openvmm

import "net"

// listenUnix listens on the Unix socket p. Windows has no file modes: the
// socket file gets the access list of its folder in the runtime folder of
// the user, which only the owner and LocalSystem can open.
func listenUnix(p string) (net.Listener, error) {
	return net.Listen("unix", p)
}
