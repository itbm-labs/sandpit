package daemon

import (
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// The proxy settings of the user on Windows
//
// Windows keeps the proxy of the user as two texts: the proxy list and the
// bypass list (WinHttpGetIEProxyConfigForCurrentUser gives both). This file
// reads the two texts and gives the proxy for a URL. It has no Windows
// call, so that its tests run on each system. sysproxy_windows.go reads the
// texts from Windows.
//
// The proxy list has entries such as "proxy.corp:8080" (for all schemes)
// or "http=proxy.corp:8080;https=proxy.corp:8443" (one entry for each
// scheme). The bypass list has host patterns such as "*.corp.example",
// "10.*" and "<local>".

// Limits of the proxy texts. The texts come from the settings of the user,
// but a size limit keeps the work small for each connection.
const (
	// maxWinProxyText is the longest proxy or bypass text. A longer text
	// gives no proxy.
	maxWinProxyText = 32 << 10
	// maxWinProxyEntries is the largest number of bypass entries that are
	// used. The entries after it are ignored.
	maxWinProxyEntries = 512
)

// winProxy is a parsed proxy setting of Windows. The zero value gives no
// proxy for each URL.
type winProxy struct {
	// all is the proxy for all schemes, or nil.
	all *url.URL
	// http and https are the proxies for one scheme, or nil. A scheme
	// with no entry uses all. When all is nil too, it gets no proxy.
	http, https *url.URL
	// bypass are the host patterns of the bypass list, in lower case.
	bypass []bypassEntry
	// local tells that the bypass list has "<local>": a host name with no
	// dot gets no proxy.
	local bool
	// nets are blocks of addresses that get no proxy. Only macOS has them.
	nets []netip.Prefix
	// noLoopback tells that the bypass list has "<-loopback>": loopback
	// hosts then go through the proxy too.
	noLoopback bool
}

// bypassEntry is one host pattern of the bypass list.
type bypassEntry struct {
	// scheme is the scheme of the pattern, or "" for all schemes.
	scheme string
	// pattern is the host pattern, in lower case. "*" matches any text.
	pattern string
}

// parseWinProxy reads the proxy list and the bypass list of the Windows
// proxy settings. It ignores an entry that it cannot read, an entry for a
// SOCKS proxy and an entry for a scheme other than http and https. A text
// longer than maxWinProxyText gives no proxy.
func parseWinProxy(proxy, bypass string) winProxy {
	var w winProxy
	if len(proxy) > maxWinProxyText || len(bypass) > maxWinProxyText {
		return w
	}
	for _, e := range splitWinList(proxy) {
		scheme, server := "", e
		if i := strings.IndexByte(e, '='); i >= 0 && !strings.Contains(e[:i], "://") {
			scheme, server = strings.ToLower(strings.TrimSpace(e[:i])), strings.TrimSpace(e[i+1:])
		}
		u, ok := parseWinProxyServer(server)
		if !ok {
			continue
		}
		switch scheme {
		case "":
			if w.all == nil {
				w.all = u
			}
		case "http":
			if w.http == nil {
				w.http = u
			}
		case "https":
			if w.https == nil {
				w.https = u
			}
		}
	}
	for _, e := range splitWinList(bypass) {
		if len(w.bypass) >= maxWinProxyEntries {
			break
		}
		e = strings.ToLower(e)
		switch e {
		case "<local>":
			w.local = true
			continue
		case "<-loopback>":
			w.noLoopback = true
			continue
		}
		var b bypassEntry
		if s, rest, ok := strings.Cut(e, "://"); ok {
			b.scheme, e = s, rest
		}
		e = strings.TrimSuffix(e, "/")
		if e == "" {
			continue
		}
		b.pattern = e
		w.bypass = append(w.bypass, b)
	}
	return w
}

// splitWinList splits a proxy or bypass list. Windows separates the
// entries with semicolons. Spaces and commas also separate them.
func splitWinList(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ';' || r == ',' || unicode.IsSpace(r) })
}

// parseWinProxyServer reads one proxy server: "host", "host:port",
// "http://host:port" or "https://host:port". A server with no scheme is
// an HTTP proxy. A server with no port uses port 80 for http and 443 for
// https. A SOCKS server, a path, a query and a bad port give false.
func parseWinProxyServer(s string) (*url.URL, bool) {
	if s == "" {
		return nil, false
	}
	raw := s
	if !strings.Contains(s, "://") {
		raw = "http://" + s
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, false
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, false
	}
	host := u.Hostname()
	if host == "" || strings.ContainsAny(host, " %") {
		return nil, false
	}
	port := u.Port()
	switch {
	case port == "" && strings.HasSuffix(u.Host, ":"):
		return nil, false
	case port == "" && u.Scheme == "https":
		port = "443"
	case port == "":
		port = "80"
	default:
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, false
		}
	}
	return &url.URL{Scheme: u.Scheme, User: u.User, Host: net.JoinHostPort(host, port)}, true
}

// proxyFor returns the proxy for the URL u, or nil for no proxy. Only the
// schemes http and https use a proxy.
func (w winProxy) proxyFor(u *url.URL) *url.URL {
	if u == nil {
		return nil
	}
	scheme := strings.ToLower(u.Scheme)
	var p *url.URL
	switch scheme {
	case "http":
		p = w.http
	case "https":
		p = w.https
	default:
		return nil
	}
	if p == nil {
		p = w.all
	}
	if p == nil || w.bypassed(scheme, u) {
		return nil
	}
	c := *p
	return &c
}

// bypassed tells if the URL u gets no proxy.
func (w winProxy) bypassed(scheme string, u *url.URL) bool {
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return true
	}
	ip := net.ParseIP(host)
	if !w.noLoopback && (host == "localhost" || strings.HasSuffix(host, ".localhost") || (ip != nil && ip.IsLoopback())) {
		return true
	}
	if w.local && ip == nil && !strings.Contains(host, ".") {
		return true
	}
	if a, err := netip.ParseAddr(host); err == nil && slices.ContainsFunc(w.nets, func(p netip.Prefix) bool { return p.Contains(a.Unmap()) }) {
		return true
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if scheme == "https" {
			port = "443"
		}
	}
	names := []string{host, host + ":" + port}
	if ip != nil && ip.To4() == nil {
		names = append(names, "["+host+"]", "["+host+"]:"+port)
	}
	for _, b := range w.bypass {
		if b.scheme != "" && b.scheme != scheme {
			continue
		}
		for _, n := range names {
			if globMatch(b.pattern, n) {
				return true
			}
		}
	}
	return false
}

// sysProxyTTL is the time for which the gateway uses the proxy settings
// that it read. After it, the next connection reads them again.
const sysProxyTTL = 30 * time.Second

// sysProxy are the proxy settings of the system.
type sysProxy struct {
	// proxy has the proxies and the hosts with no proxy.
	proxy winProxy
	// script tells that the settings have a proxy script (PAC), or that the
	// system searches for one. The gateway does not run it.
	script bool
}

// sysProxyCache keeps the parsed proxy settings of the system for
// sysProxyTTL.
type sysProxyCache struct {
	// read reads and parses the settings.
	read func() sysProxy
	// now is time.Now, or the clock of a test.
	now func() time.Time

	mu     sync.Mutex
	at     time.Time
	loaded bool
	p      sysProxy
}

// proxyFor returns the proxy for u from the settings, or nil. It never
// returns an error: settings that cannot be read give no proxy.
func (c *sysProxyCache) proxyFor(u *url.URL) (*url.URL, error) {
	return c.get().proxy.proxyFor(u), nil
}

// get returns the settings of the last sysProxyTTL. A nil c has none.
func (c *sysProxyCache) get() sysProxy {
	if c == nil {
		return sysProxy{}
	}
	now := time.Now
	if c.now != nil {
		now = c.now
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if t := now(); !c.loaded || t.Sub(c.at) > sysProxyTTL || t.Before(c.at) {
		c.p = c.read()
		c.at = t
		c.loaded = true
	}
	return c.p
}

// describe returns the proxy for an HTTPS connection, with no password, or
// "", and tells if the system has a proxy script.
func (c *sysProxyCache) describe() (string, bool) {
	s := c.get()
	p := s.proxy.https
	if p == nil {
		p = s.proxy.all
	}
	if p == nil {
		return "", s.script
	}
	return p.Redacted(), s.script
}

// globMatch tells if name matches pattern, in which "*" matches any text,
// also an empty text. Other bytes match only themselves. It goes back only
// to the last "*", so the time is at most the product of the two lengths.
func globMatch(pattern, name string) bool {
	px, nx := 0, 0
	nextPx, nextNx := 0, 0
	for px < len(pattern) || nx < len(name) {
		if px < len(pattern) {
			c := pattern[px]
			if c == '*' {
				nextPx, nextNx = px, nx+1
				px++
				continue
			}
			if nx < len(name) && name[nx] == c {
				px++
				nx++
				continue
			}
		}
		if 0 < nextNx && nextNx <= len(name) {
			px, nx = nextPx, nextNx
			continue
		}
		return false
	}
	return true
}
