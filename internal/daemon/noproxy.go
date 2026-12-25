package daemon

import (
	"net/netip"
	"net/url"
	"strings"
	"sync"

	"golang.org/x/net/http/httpproxy"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/registrymap"
)

// noProxyList tells which hosts get no proxy (network.no_proxy). It keeps
// the parsed form of the last list, because the gateway asks for each
// connection.
type noProxyList struct {
	mu   sync.Mutex
	text string
	fn   func(*url.URL) (*url.URL, error)
}

// loopbackURL tells if the host of u is a loopback address. A proxy on
// another computer would connect to itself in place of this computer.
func loopbackURL(u *url.URL) bool {
	if u == nil {
		return false
	}
	ip, err := netip.ParseAddr(u.Hostname())
	return err == nil && ip.Unmap().IsLoopback()
}

// has tells if u gets no proxy with the entries list.
func (l *noProxyList) has(list []string, u *url.URL) bool {
	if len(list) == 0 || u == nil {
		return false
	}
	text := strings.Join(list, ",")
	l.mu.Lock()
	if l.fn == nil || text != l.text {
		const probe = "http://proxy.invalid:1" // Only "nil or not nil" counts.
		c := httpproxy.Config{HTTPProxy: probe, HTTPSProxy: probe, NoProxy: text}
		l.text, l.fn = text, c.ProxyFunc()
	}
	fn := l.fn
	l.mu.Unlock()
	p, err := fn(u)
	return err == nil && p == nil
}

// mirrorUpstreams returns the function that gives mirror.upstreams to the
// pulls and to the registry mirror. The settings refuse a bad value, so a
// value that does not parse gives no targets.
func mirrorUpstreams(settings func() config.Settings) func() registrymap.Map {
	return func() registrymap.Map {
		m, err := registrymap.Parse(settings().Mirror.Upstreams)
		if err != nil {
			return nil
		}
		return m
	}
}
