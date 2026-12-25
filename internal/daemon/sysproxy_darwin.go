package daemon

import (
	"bytes"
	"context"
	"os/exec"
	"time"
)

const (
	// scutilPath is the program of macOS that prints the proxy settings.
	scutilPath = "/usr/sbin/scutil"
	// scutilTimeout is the longest time of one call.
	scutilTimeout = 3 * time.Second
)

// upstreamProxyOS returns the proxy settings of the user on macOS, as
// "scutil --proxy" prints them. The gateway uses them when
// network.upstream_proxy and the proxy variables are empty, because launchd
// starts the daemon with no variables of a shell. The settings are read
// again after sysProxyTTL. The gateway does not run a proxy script (PAC).
func upstreamProxyOS() *sysProxyCache { return &sysProxyCache{read: readSystemProxy} }

// readSystemProxy reads the proxy settings. Settings that cannot be read
// give no proxy.
func readSystemProxy() sysProxy {
	ctx, cancel := context.WithTimeout(context.Background(), scutilTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, scutilPath, "--proxy")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.WaitDelay = time.Second
	if cmd.Run() != nil {
		return sysProxy{}
	}
	return parseMacProxy(out.String())
}
