package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/policy"
)

// In some company networks, only the upstream proxy resolves external
// names: the DNS servers of the host do not know them. The gateway then
// cannot check the addresses of a name before it sends the name to the
// proxy. By default it refuses such a name. With
// Options.UpstreamProxyResolves, it sends the name with no check, when the
// user trusts the name (see proxyMayResolve). The name can then lead to a
// private address in the network of the proxy: the check against DNS
// rebinding does not exist for it.

var (
	// proxyLookupTimeout is the time of a lookup on the host for a name that
	// the upstream proxy may resolve. In a network with no external DNS, a
	// lookup can end with no answer, so it is shorter than lookupTimeout.
	proxyLookupTimeout = 2 * time.Second
	// unresolvedTTL is the time that the gateway keeps the result that the
	// host cannot resolve a name.
	unresolvedTTL = time.Minute
)

// maxUnresolved limits the names of a nameCache.
const maxUnresolved = 1024

// errProxyResolves tells that the host cannot resolve a name, and that the
// upstream proxy resolves it with no check of the gateway.
var errProxyResolves = errors.New("the host cannot resolve the name, so the upstream proxy resolves it")

// proxyResolvesNote is the text for the reason of a decision for a name that
// the gateway did not check.
const proxyResolvesNote = " The host cannot resolve the name, so the upstream proxy resolves it, and the gateway did not check its addresses (network.upstream_proxy_resolves)."

// nameCache keeps the names that the host cannot resolve.
type nameCache struct {
	mu sync.Mutex
	m  map[string]time.Time // the name to the end of the entry
}

func (c *nameCache) has(name string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	end, ok := c.m[name]
	if ok && !end.After(now) {
		delete(c.m, name)
		return false
	}
	return ok
}

func (c *nameCache) add(name string, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]time.Time{}
	}
	if len(c.m) >= maxUnresolved {
		for k, end := range c.m {
			if !end.After(now) {
				delete(c.m, k)
			}
		}
		// All entries are new: remove one of them.
		for k := range c.m {
			if len(c.m) < maxUnresolved {
				break
			}
			delete(c.m, k)
		}
	}
	c.m[name] = now.Add(unresolvedTTL)
}

// proxyMayResolve tells if the upstream proxy may resolve a name that the
// host cannot resolve. The setting must be on, and the user must trust the
// name: a network allow rule must name the host, or approved tells that the
// user approved it. A rule for all hosts (**), the allow-all preset and the
// rules of a kit do not count, because an agent can then choose the name. Port 0
// means any port.
//
// The gateway cannot apply the deny rules for IP addresses to such a name.
// This is the choice of the user for the own rules, but not for the rules of
// the organisation: with such a rule, the gateway must check each name.
//
// When the proxy may not, the text tells the user what to do.
func (g *gw) proxyMayResolve(sb *Sandbox, host string, port uint16, approved bool) (bool, string) {
	if g.opts.UpstreamProxyResolves == nil || !g.opts.UpstreamProxyResolves() {
		return false, "If only the proxy can resolve names in your network, run on the host: sandpit settings set network.upstream_proxy_resolves true"
	}
	named := approved
	for _, r := range g.opts.Policy.HostRules(sb.Name) {
		if r.Kind != policy.KindNetwork {
			continue
		}
		for _, h := range r.Hosts {
			p, err := policy.ParsePattern(h)
			switch {
			case err != nil:
			case p.IsIP():
				if r.Source == policy.SourceOrg && r.Action == policy.Deny {
					return false, "network.upstream_proxy_resolves does not apply, because your organisation blocks IP addresses, and the gateway must check them. Ask your administrator."
				}
			case r.Action != policy.Allow || r.Source == policy.SourceKit || p.Wildcard == "**":
			case port == 0 && p.CouldMatchName(host), port != 0 && p.MatchHost(host, port):
				named = true
			}
		}
	}
	if !named {
		return false, "network.upstream_proxy_resolves applies only to a host that an allow rule names. Add a rule for the host."
	}
	return true, ""
}

// lookupUnlessProxy resolves a name on the host. When the host cannot
// resolve it, and the upstream proxy may (see proxyMayResolve), the error is
// errProxyResolves. The caller checked that the name goes to the proxy.
// Another error tells the user what to do.
func (g *gw) lookupUnlessProxy(ctx context.Context, sb *Sandbox, network, host string, port uint16, approved bool) ([]netip.Addr, error) {
	may, hint := g.proxyMayResolve(sb, host, port, approved)
	if !may {
		addrs, err := g.lookupHost(ctx, network, host)
		if err != nil {
			return nil, fmt.Errorf("resolve %s: %w. The gateway sends to the upstream proxy only names that it can check. %s", host, err, hint)
		}
		return addrs, nil
	}
	key := network + " " + host
	if g.unresolved.has(key, time.Now()) {
		return nil, errProxyResolves
	}
	lctx, cancel := context.WithTimeout(ctx, proxyLookupTimeout)
	defer cancel()
	addrs, err := g.lookupHost(lctx, network, host)
	switch {
	case err == nil:
		return addrs, nil
	case ctx.Err() != nil:
		// The connection ended, or its time: this tells nothing about the name.
		return nil, fmt.Errorf("resolve %s: %w", host, err)
	}
	g.unresolved.add(key, time.Now())
	return nil, errProxyResolves
}

// lookupGuest resolves name for an A query of the guest. When the upstream
// proxy resolves the name, the error is errProxyResolves.
func (g *gw) lookupGuest(ctx context.Context, sb *Sandbox, name string) ([]netip.Addr, error) {
	if g.proxied(name) {
		addrs, err := g.lookupUnlessProxy(ctx, sb, "ip4", name, 0, false)
		return onlyIPv4(addrs), err
	}
	return g.lookup(ctx, name)
}

// proxied tells if TLS or plain HTTP connections to name go to the upstream
// proxy.
func (g *gw) proxied(name string) bool {
	if g.opts.UpstreamProxyResolves == nil || !g.opts.UpstreamProxyResolves() {
		return false
	}
	for _, u := range []*upstream{{host: name, port: 443, tls: true}, {host: name, port: 80}} {
		if p, err := g.proxyFor(net.JoinHostPort(name, fmt.Sprint(u.port)), u); err == nil && p != nil {
			return true
		}
	}
	return false
}
