package daemon

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// The calls of the proxy settings. winhttp.dll and kernel32.dll load from
// the system folder only.
var (
	modWinHTTP        = windows.NewLazySystemDLL("winhttp.dll")
	procIEProxyConfig = modWinHTTP.NewProc("WinHttpGetIEProxyConfigForCurrentUser")
	modKernel32       = windows.NewLazySystemDLL("kernel32.dll")
	procGlobalFree    = modKernel32.NewProc("GlobalFree")
)

// ieProxyConfig is WINHTTP_CURRENT_USER_IE_PROXY_CONFIG. Windows makes the
// strings with GlobalAlloc, and the caller frees them with GlobalFree.
type ieProxyConfig struct {
	autoDetect    int32 // BOOL
	autoConfigURL *uint16
	proxy         *uint16
	proxyBypass   *uint16
}

// upstreamProxyOS returns the proxy settings of the user on Windows (WinHttpGetIEProxyConfigForCurrentUser). The gateway
// uses it when network.upstream_proxy and the proxy variables are empty,
// because the start-up entry starts the daemon with no proxy variables.
//
// The function reads the proxy list and the bypass list of the settings
// again after sysProxyTTL, so a change of the settings applies with no
// restart of the daemon. It uses no proxy for a URL when the settings have
// no proxy or cannot be read. It also uses no proxy when the settings have
// only a proxy script (PAC) or automatic detection, because the gateway
// does not run proxy scripts. Set network.upstream_proxy for such a
// network.
//
// It returns nil only when the system has no WinHTTP.
func upstreamProxyOS() *sysProxyCache {
	if procIEProxyConfig.Find() != nil || procGlobalFree.Find() != nil {
		return nil
	}
	return &sysProxyCache{read: readSystemProxy}
}

// readSystemProxy reads the proxy settings of the user. Settings that
// cannot be read give the zero sysProxy (no proxy).
func readSystemProxy() sysProxy {
	var cfg ieProxyConfig
	r, _, _ := procIEProxyConfig.Call(uintptr(unsafe.Pointer(&cfg)))
	defer func() {
		for _, p := range []*uint16{cfg.autoConfigURL, cfg.proxy, cfg.proxyBypass} {
			if p != nil {
				procGlobalFree.Call(uintptr(unsafe.Pointer(p))) //nolint:errcheck // Nothing to do when the free fails.
			}
		}
	}()
	if r == 0 {
		return sysProxy{}
	}
	proxy, ok := boundedUTF16(cfg.proxy, maxWinProxyText)
	if !ok {
		return sysProxy{}
	}
	bypass, ok := boundedUTF16(cfg.proxyBypass, maxWinProxyText)
	if !ok {
		return sysProxy{}
	}
	// autoDetect does not count: it is on by default, also in a network with
	// no proxy.
	return sysProxy{proxy: parseWinProxy(proxy, bypass), script: cfg.autoConfigURL != nil}
}

// boundedUTF16 returns the NUL-terminated UTF-16 text at p. It reads at
// most limit characters: a longer text gives false. A nil p gives "".
func boundedUTF16(p *uint16, limit int) (string, bool) {
	if p == nil {
		return "", true
	}
	n := 0
	for ptr := unsafe.Pointer(p); *(*uint16)(ptr) != 0; ptr = unsafe.Add(ptr, 2) {
		n++
		if n > limit {
			return "", false
		}
	}
	return windows.UTF16ToString(unsafe.Slice(p, n)), true
}
