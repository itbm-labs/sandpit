package daemon

import "net/url"

// upstreamProxyOS returns the proxy function of the proxy settings of the
// user on Windows (WinHttpGetIEProxyConfigForCurrentUser). The gateway
// uses it when network.upstream_proxy and the proxy variables are empty,
// because the start-up entry starts the daemon with no proxy variables.
//
// It returns nil for now: the gateway then connects directly. A later
// change reads the settings of the user.
func upstreamProxyOS() func(*url.URL) (*url.URL, error) { return nil }
