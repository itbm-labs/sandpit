package gateway

import (
	"context"
	"net/netip"
	"sync"
	"time"
)

// addrPin is the checked set of addresses of one host name and port, for
// the requests and the upstream connections of one guest connection.
type addrPin struct {
	key   string
	addrs []netip.Addr
	// proxyCheck is upstream.proxyCheck for addrs.
	proxyCheck time.Time
	// refs counts the requests and the upstream connections that use the
	// set. pins guards it.
	refs int
}

// pins holds the address sets of the host names that the gateway dials by
// name for one guest connection (one httpProxy).
//
// The policy decides each request with the addresses of its host (see
// policy.Engine.DecideAddrs), and the transport keeps upstream connections
// for later requests to the same host and port. So each upstream
// connection must go to an address that the policy checked for each
// request that can use it. A request takes the set of its host (it
// resolves the name when there is no set), each new upstream connection
// for the host goes to an address of that set, and the set stays while a
// request or an upstream connection uses it. When nothing uses it, the
// next request resolves the name again. The number of sets is bounded by
// the requests and the upstream connections of the guest connection.
type pins struct {
	mu sync.Mutex
	m  map[string]*addrPin
}

// take returns the set for key, and resolves it with resolve when there is
// none. resolve also gives upstream.proxyCheck. The caller must release the
// set.
func (ps *pins) take(key string, resolve func() ([]netip.Addr, time.Time, error)) (*addrPin, error) {
	if p := ps.use(key); p != nil {
		return p, nil
	}
	addrs, proxyCheck, err := resolve()
	if err != nil {
		return nil, err
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if p := ps.m[key]; p != nil {
		// Another request resolved the name first: all use one set.
		p.refs++
		return p, nil
	}
	if ps.m == nil {
		ps.m = map[string]*addrPin{}
	}
	p := &addrPin{key: key, addrs: addrs, proxyCheck: proxyCheck, refs: 1}
	ps.m[key] = p
	return p, nil
}

// use returns the set for key, or nil, and counts the use. A dial calls it:
// with no set, no request waits for the connection.
func (ps *pins) use(key string) *addrPin {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	p := ps.m[key]
	if p != nil {
		p.refs++
	}
	return p
}

// seed keeps the addresses of u as the set of its host when there is none,
// for the first request. An intercepted connection resolved its name for the decision of
// the connection.
func (ps *pins) seed(u *upstream) {
	key := u.hostPort()
	if len(u.addrs) == 0 {
		return
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.m == nil {
		ps.m = map[string]*addrPin{}
	}
	if ps.m[key] == nil {
		ps.m[key] = &addrPin{key: key, addrs: u.addrs, proxyCheck: u.proxyCheck}
	}
}

// release ends one use of the set. The last use removes it.
func (ps *pins) release(p *addrPin) {
	if p == nil {
		return
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	p.refs--
	if p.refs <= 0 && ps.m[p.key] == p {
		delete(ps.m, p.key)
	}
}

// takePin returns the address set of an allowed request that the gateway
// dials by name. ctx limits the lookup.
func (p *httpProxy) takePin(ctx context.Context, u *upstream) (*addrPin, error) {
	return p.pins.take(u.hostPort(), func() ([]netip.Addr, time.Time, error) {
		addrs, err := p.f.g.checkedAddrs(ctx, p.f.sb, u)
		return addrs, u.proxyCheck, err
	})
}
