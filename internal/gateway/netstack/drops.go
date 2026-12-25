package netstack

import (
	"context"
	"net/netip"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/helperproto"
)

// Transports of a dropped packet.
const (
	transportUDP  = "udp"
	transportICMP = "icmp"
)

// Limits of the reports of dropped packets. The guest makes the packets at
// no cost, so the reports are bounded: one for each destination in
// dropInterval, for at most maxDropDests destinations.
const (
	maxDropDests = 256
	dropQueue    = 64
)

// dropInterval is the time between two reports for one destination. It is a
// variable so that tests can change it.
var dropInterval = time.Minute

// dropReporter tells the daemon which destinations the guest cannot reach.
type dropReporter struct {
	mu    sync.Mutex
	dests map[dropDest]*dropCount
	// reports are the reports that wait for sendDrops.
	reports chan helperproto.StreamHeader
}

type dropDest struct {
	transport string
	dst       netip.AddrPort
}

type dropCount struct {
	// last is the time of the last report, and n the packets since then.
	last time.Time
	n    uint64
}

// add counts a dropped packet. It returns the count for a report, or 0 when
// no report is due.
func (d *dropReporter) add(k dropDest, now time.Time) uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	c := d.dests[k]
	if c == nil {
		if len(d.dests) >= maxDropDests {
			for x, y := range d.dests {
				if now.Sub(y.last) >= dropInterval {
					delete(d.dests, x)
				}
			}
			if len(d.dests) >= maxDropDests {
				return 0
			}
		}
		if d.dests == nil {
			d.dests = map[dropDest]*dropCount{}
		}
		d.dests[k] = &dropCount{last: now}
		return 1
	}
	c.n++
	if now.Sub(c.last) < dropInterval {
		return 0
	}
	n := c.n
	c.n, c.last = 0, now
	return n
}

// dropped reports a dropped packet to dst. It runs in the packet path, so it
// never blocks: a report that finds a full queue is lost.
func (s *stack) dropped(transport string, src, dst netip.AddrPort) {
	ip := dst.Addr()
	if !ip.IsValid() || ip.IsMulticast() || ip.IsUnspecified() || ip == broadcast || ip == netconf.GuestPrefix.Masked().Addr() || ip == guestBroadcast {
		// Discovery protocols of the guest system send these packets. They
		// go to no host.
		return
	}
	sess := s.opts.Session()
	if sess == nil || !sess.PeerHas(helperproto.FeatureDropReport) {
		return
	}
	n := s.drops.add(dropDest{transport: transport, dst: dst}, time.Now())
	if n == 0 {
		return
	}
	select {
	case s.drops.reports <- helperproto.StreamHeader{Type: helperproto.TypeDrop, Src: src, Dst: dst, Transport: transport, Count: n}:
	default:
	}
}

var (
	broadcast = netip.AddrFrom4([4]byte{255, 255, 255, 255})
	// guestBroadcast is the last address of netconf.GuestPrefix, a /30.
	guestBroadcast = netconf.GuestIP.Next()
)

// sendDrops sends the reports to the daemon until ctx ends.
func (s *stack) sendDrops(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case h := <-s.drops.reports:
			sess := s.opts.Session()
			if sess == nil || !sess.PeerHas(helperproto.FeatureDropReport) {
				continue
			}
			st, err := sess.Open(h)
			if err != nil {
				s.log.Debug("netstack: drop report", "err", err)
				continue
			}
			_ = st.Close()
		}
	}
}
