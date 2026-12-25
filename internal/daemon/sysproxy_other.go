//go:build !windows && !darwin

package daemon

// upstreamProxyOS returns the proxy settings of the system. Linux has no
// such setting for a daemon: the gateway uses network.upstream_proxy or the
// proxy variables of the daemon environment. So it returns nil.
func upstreamProxyOS() *sysProxyCache { return nil }
