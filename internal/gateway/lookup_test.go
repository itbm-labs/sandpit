package gateway

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/miekg/dns"
)

// lookupFunc is a Resolver that gives the number of the call, from 1.
type lookupFunc struct {
	calls int
	f     func(ctx context.Context, call int) ([]netip.Addr, error)
}

func (l *lookupFunc) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	l.calls++
	return l.f(ctx, l.calls)
}

// waitAnswer gives an answer after d, or the timeout error of net.Resolver
// when ctx ends first.
func waitAnswer(ctx context.Context, d time.Duration) ([]netip.Addr, error) {
	select {
	case <-time.After(d):
		return []netip.Addr{netip.MustParseAddr("192.0.2.1")}, nil
	case <-ctx.Done():
		return nil, &net.DNSError{Err: "i/o timeout", Name: "example.com", IsTimeout: true}
	}
}

// One lost DNS packet does not fail a lookup, a slow DNS server still gets
// five seconds, and an answer is never asked for again.
func TestLookupHostRetry(t *testing.T) {
	const never = time.Hour
	notFound := &net.DNSError{Err: "no such host", Name: "example.com", IsNotFound: true}
	for _, c := range []struct {
		name string
		f    func(ctx context.Context, call int) ([]netip.Addr, error)
		// cancel is the time at which the caller gives up, or zero.
		cancel time.Duration
		calls  int
		took   time.Duration
		ok     bool
	}{
		{name: "answer", calls: 1, took: time.Second, ok: true,
			f: func(ctx context.Context, _ int) ([]netip.Addr, error) { return waitAnswer(ctx, time.Second) }},
		{name: "lost packet", calls: 2, took: 2*time.Second + 10*time.Millisecond, ok: true,
			f: func(ctx context.Context, call int) ([]netip.Addr, error) {
				if call == 1 {
					return waitAnswer(ctx, never)
				}
				return waitAnswer(ctx, 10*time.Millisecond)
			}},
		{name: "slow server", calls: 2, took: 6900 * time.Millisecond, ok: true,
			f: func(ctx context.Context, _ int) ([]netip.Addr, error) { return waitAnswer(ctx, 4900*time.Millisecond) }},
		{name: "no server", calls: 2, took: 7 * time.Second,
			f: func(ctx context.Context, _ int) ([]netip.Addr, error) { return waitAnswer(ctx, never) }},
		{name: "no such host", calls: 1,
			f: func(context.Context, int) ([]netip.Addr, error) { return nil, notFound }},
		{name: "caller gives up", calls: 1, took: time.Second, cancel: time.Second,
			f: func(ctx context.Context, _ int) ([]netip.Addr, error) { return waitAnswer(ctx, never) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				res := &lookupFunc{f: c.f}
				g := &gw{res: res}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if c.cancel > 0 {
					time.AfterFunc(c.cancel, cancel)
				}
				start := time.Now()
				addrs, err := g.lookupHost(ctx, "ip", "example.com")
				if took := time.Since(start); took != c.took {
					t.Errorf("the lookup took %v, want %v", took, c.took)
				}
				if res.calls != c.calls {
					t.Errorf("%d lookups, want %d", res.calls, c.calls)
				}
				if (err == nil) != c.ok || (len(addrs) == 1) != c.ok {
					t.Errorf("addresses %v, error %v", addrs, err)
				}
				var de *net.DNSError
				if err != nil && !errors.As(err, &de) {
					t.Errorf("error %v is not a DNS error", err)
				}
			})
		})
	}
	if lookupTimeout >= dnsTimeout {
		t.Errorf("lookupTimeout %v is not shorter than dnsTimeout %v", lookupTimeout, dnsTimeout)
	}
}

// The second try sends a new query, also with the resolver of Go, which
// joins lookups of the same name that run at the same time. The DNS server
// of the test loses each query that comes before the second try.
func TestLookupHostNetResolver(t *testing.T) {
	old := lookupRetry
	lookupRetry = 200 * time.Millisecond
	defer func() { lookupRetry = old }()

	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	var tries atomic.Int32
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			if tries.Load() < 2 {
				continue
			}
			var req, resp dns.Msg
			if req.Unpack(buf[:n]) != nil {
				continue
			}
			resp.SetReply(&req)
			resp.Answer = []dns.RR{&dns.A{
				Hdr: dns.RR_Header{Name: req.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
				A:   net.IPv4(192, 0, 2, 1),
			}}
			if b, err := resp.Pack(); err == nil {
				_, _ = pc.WriteTo(b, from)
			}
		}
	}()
	res := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "udp", pc.LocalAddr().String())
	}}
	g := &gw{res: &lookupFunc{f: func(ctx context.Context, call int) ([]netip.Addr, error) {
		tries.Store(int32(call))
		return res.LookupNetIP(ctx, "ip4", "example.com.")
	}}}
	start := time.Now()
	addrs, err := g.lookupHost(t.Context(), "ip4", "example.com.")
	if err != nil || len(addrs) != 1 || addrs[0].Unmap() != netip.MustParseAddr("192.0.2.1") {
		t.Fatalf("addresses %v, error %v", addrs, err)
	}
	// The DNS client of Go asks again only after 5 seconds.
	if took := time.Since(start); took > 4*time.Second {
		t.Errorf("the lookup took %v: there was no new query", took)
	}
}
