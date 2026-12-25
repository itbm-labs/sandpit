//go:build unix

package netstack

import (
	"context"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/nested"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	tstack "gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"

	"github.com/itbm-labs/sandpit/internal/helperproto"
)

// burstLink loses bursts of frames of one download, as the packet socket of
// runsc does when a busy guest does not read it in time. It loses the first
// copy of a segment in the last burstBytes of each burstEvery bytes. A
// segment that comes again arrives, so the loss does not depend on the speed
// of the test machine.
type burstLink struct {
	nested.Endpoint
	started atomic.Bool
	// first is the number of the first byte, and next is the one after the
	// last byte so far. Only the reader of the link uses them.
	first, next uint32
	lost        atomic.Int64
}

const (
	burstEvery = 1 << 20
	// burstBytes is about a third of the bytes on the way to the guest.
	burstBytes = 80_000
)

// DeliverNetworkPacket implements stack.NetworkDispatcher.
func (l *burstLink) DeliverNetworkPacket(protocol tcpip.NetworkProtocolNumber, pkt *tstack.PacketBuffer) {
	if l.loses(protocol, pkt) {
		l.lost.Add(1)
		return
	}
	l.Endpoint.DeliverNetworkPacket(protocol, pkt)
}

func (l *burstLink) loses(protocol tcpip.NetworkProtocolNumber, pkt *tstack.PacketBuffer) bool {
	ip := header.IPv4(pkt.Data().AsRange().ToSlice())
	if protocol != ipv4.ProtocolNumber || ip.TransportProtocol() != tcp.ProtocolNumber {
		return false
	}
	seg := header.TCP(ip.Payload())
	n := uint32(len(seg.Payload()))
	if n == 0 {
		return false
	}
	seq := seg.SequenceNumber()
	if l.started.CompareAndSwap(false, true) {
		l.first, l.next = seq, seq
	}
	if int32(seq-l.next) < 0 {
		return false // It comes again.
	}
	l.next = seq + n
	return (seq-l.first)%burstEvery >= burstEvery-burstBytes
}

// TestTCPBurstLoss checks that a download goes on at once when the link
// loses a burst of frames. The recovery of RFC 6675 needs about 2
// retransmission timeouts for each burst. The RACK recovery of gVisor needs
// about 20. The time depends on the speed of the test machine, so the test
// counts the timeouts only.
func TestTCPBurstLoss(t *testing.T) { forEachLink(t, testTCPBurstLoss) }

func testTCPBurstLoss(t *testing.T, link LinkKind) {
	h := newHarness(t, link)
	const bursts, size = 15, 15<<20 + 512<<10
	h.connect(func(hdr helperproto.StreamHeader, c net.Conn) {
		defer c.Close()
		block := make([]byte, 64<<10)
		for range size / len(block) {
			if _, err := c.Write(block); err != nil {
				return
			}
		}
	})
	l := &burstLink{}
	l.Endpoint.Init(newGuestLink(t, h.link, h.guestFD), l)
	gs := h.guestStackOn(l)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	c, err := gonet.DialContextTCP(ctx, gs, fullAddr("1.2.3.4:80"), ipv4.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetReadDeadline(start.Add(2 * time.Minute))
	if n, err := io.Copy(io.Discard, c); err != nil || n != size {
		t.Errorf("read %d bytes, want %d: %v", n, size, err)
	}
	st := h.st.impl.ts.Load().Stats().TCP
	timeouts, lost := st.Timeouts.Value(), l.lost.Load()
	t.Logf("%s, with %d frames lost, %d recoveries and %d timeouts",
		time.Since(start).Round(time.Millisecond), lost, st.SACKRecovery.Value(), timeouts)
	if lost < bursts*40 {
		t.Fatalf("the link lost only %d frames", lost)
	}
	if timeouts > bursts*10 {
		t.Fatalf("the download waited for %d timeouts after %d bursts", timeouts, bursts)
	}
}
