package daemon

import (
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// The proxy settings of the user on macOS
//
// "scutil --proxy" prints the proxy settings of the network service that
// macOS uses now, as a dictionary:
//
//	<dictionary> {
//	  ExceptionsList : <array> {
//	    0 : *.local
//	    1 : 169.254/16
//	  }
//	  HTTPSEnable : 1
//	  HTTPSPort : 3128
//	  HTTPSProxy : proxy.example.com
//	  __SCOPED__ : <dictionary> { ... }
//	}
//
// This file reads the text. It runs no program, so that its tests run on
// each system. sysproxy_darwin.go runs scutil.

// maxMacProxyText is the largest output of scutil that is read.
const maxMacProxyText = 64 << 10

// parseMacProxy reads the output of "scutil --proxy". It ignores a line that
// it cannot read, and the settings of single interfaces (__SCOPED__). The
// proxy for HTTPS and the proxy for HTTP apply to their scheme, and a SOCKS
// proxy to a scheme with no proxy of its own. A proxy with a password has no
// password here, because macOS keeps it in the keychain.
func parseMacProxy(out string) sysProxy {
	var s sysProxy
	if len(out) > maxMacProxyText {
		return s
	}
	top := map[string]string{}
	var exceptions []string
	// open has the key of each dictionary and list that is open now. The
	// outer dictionary has an empty key.
	var open []string
	for line := range strings.Lines(out) {
		line = strings.TrimSpace(line)
		if line == "}" {
			if len(open) > 0 {
				open = open[:len(open)-1]
			}
			continue
		}
		key, value, _ := strings.Cut(line, " : ")
		if strings.HasSuffix(line, "{") {
			if len(open) == 0 {
				key = ""
			}
			open = append(open, strings.TrimSpace(key))
			continue
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		switch {
		case len(open) == 1:
			top[key] = value
		case len(open) == 2 && open[1] == "ExceptionsList" && len(exceptions) < maxWinProxyEntries:
			exceptions = append(exceptions, value)
		}
	}
	server := func(name, scheme string) *url.URL {
		if top[name+"Enable"] != "1" {
			return nil
		}
		host := strings.Trim(top[name+"Proxy"], "[]")
		port, err := strconv.ParseUint(top[name+"Port"], 10, 16)
		if err != nil || port == 0 || host == "" || strings.ContainsAny(host, " %/@?#") {
			return nil
		}
		return &url.URL{Scheme: scheme, Host: net.JoinHostPort(host, strconv.FormatUint(port, 10))}
	}
	// macOS connects to the proxy for HTTPS with plain HTTP and CONNECT.
	s.proxy.http, s.proxy.https, s.proxy.all = server("HTTP", "http"), server("HTTPS", "http"), server("SOCKS", "socks5h")
	s.proxy.local = top["ExcludeSimpleHostnames"] == "1"
	for _, e := range exceptions {
		e = strings.ToLower(e)
		if p, ok := macPrefix(e); ok {
			s.proxy.nets = append(s.proxy.nets, p)
		} else if e != "" {
			s.proxy.bypass = append(s.proxy.bypass, bypassEntry{pattern: e})
		}
	}
	s.script = top["ProxyAutoConfigEnable"] == "1" || top["ProxyAutoDiscoveryEnable"] == "1"
	return s
}

// macPrefix reads a block of addresses. macOS also writes it with fewer
// parts, for example 169.254/16.
func macPrefix(s string) (netip.Prefix, bool) {
	addr, bits, ok := strings.Cut(s, "/")
	if !ok {
		return netip.Prefix{}, false
	}
	if !strings.Contains(addr, ":") {
		for strings.Count(addr, ".") < 3 {
			addr += ".0"
		}
	}
	p, err := netip.ParsePrefix(addr + "/" + bits)
	return p.Masked(), err == nil
}
