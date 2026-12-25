//go:build !darwin && !windows

package portfwd

// wildcardInUse tells if a program listens on the port on all addresses. On
// this system, the bind of the port on one address already fails then.
func wildcardInUse(bool, uint16) bool { return false }
