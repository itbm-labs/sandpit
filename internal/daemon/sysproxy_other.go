//go:build !windows

package daemon

import "net/url"

// upstreamProxyOS returns the proxy function of the system proxy settings
// of the user. Linux and macOS have no such setting for a daemon: the
// gateway uses network.upstream_proxy or the proxy variables of the daemon
// environment. So it returns nil.
func upstreamProxyOS() func(*url.URL) (*url.URL, error) { return nil }
