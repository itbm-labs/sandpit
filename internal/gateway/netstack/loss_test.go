//go:build unix

package netstack

import (
	"context"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/link/nested"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	tstack "gvisor.dev/gvisor/pkg/tcpip/stack"

	"github.com/itbm-labs/sandpit/internal/helperproto"
)

// busyLink delivers the frames to the guest as the packet socket of runsc
// does while the host is busy: it holds at most queueBytes, drops the
// frames that do not fit, and the guest takes some frames each millisecond.
type busyLink struct {
	nested.Endpoint
	queue        chan queuedFrame
	bytes        atomic.Int64
	frames, lost atomic.Int64
}

type queuedFrame struct {
	protocol tcpip.NetworkProtocolNumber
	pkt      *tstack.PacketBuffer
}

const (
	// busyQueueBytes is the receive buffer of a packet socket with the
	// default net.core.rmem_max, and busyFrameCost is about what the kernel
	// counts for a frame in addition to its bytes.
	busyQueueBytes = 425984
	busyFrameCost  = 800
	// busyBatch is the number of frames that the guest takes at a time.
	busyBatch = 64
)

func newBusyLink(ctx context.Context, child tstack.LinkEndpoint) *busyLink {
	l := &busyLink{queue: make(chan queuedFrame, busyQueueBytes/busyFrameCost)}
	l.Endpoint.Init(child, l)
	go func() {
		for n := 0; ; n++ {
			if n%busyBatch == 0 {
				time.Sleep(time.Millisecond)
			}
			select {
			case <-ctx.Done():
				return
			case f := <-l.queue:
				l.bytes.Add(-int64(f.pkt.Size() + busyFrameCost))
				l.Endpoint.DeliverNetworkPacket(f.protocol, f.pkt)
				f.pkt.DecRef()
			}
		}
	}()
	return l
}

// DeliverNetworkPacket implements stack.NetworkDispatcher.
func (l *busyLink) DeliverNetworkPacket(protocol tcpip.NetworkProtocolNumber, pkt *tstack.PacketBuffer) {
	l.frames.Add(1)
	size := int64(pkt.Size() + busyFrameCost)
	if l.bytes.Add(size) > busyQueueBytes {
		l.bytes.Add(-size)
		l.lost.Add(1)
		return
	}
	select {
	case l.queue <- queuedFrame{protocol, pkt.IncRef()}:
	default:
		l.bytes.Add(-size)
		l.lost.Add(1)
		pkt.DecRef()
	}
}

// TestTCPBusyGuest checks that downloads go on when a busy guest loses
// bursts of frames. With the RACK recovery of gVisor, almost each recovery
// waits for retransmission timeouts, and the test takes 4 to 20 s in place
// of 2 s.
func TestTCPBusyGuest(t *testing.T) { forEachLink(t, testTCPBusyGuest) }

func testTCPBusyGuest(t *testing.T, link LinkKind) {
	h := newHarness(t, link)
	const conns, size = 8, 8 << 20
	h.connect(func(hdr helperproto.StreamHeader, c net.Conn) {
		defer c.Close()
		block := make([]byte, 64<<10)
		for range size / len(block) {
			if _, err := c.Write(block); err != nil {
				return
			}
		}
	})
	busy := newBusyLink(t.Context(), newGuestLink(t, h.link, h.guestFD))
	gs := h.guestStackOn(busy)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	var wg sync.WaitGroup
	for range conns {
		wg.Go(func() {
			c, err := gonet.DialContextTCP(ctx, gs, fullAddr("1.2.3.4:80"), ipv4.ProtocolNumber)
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close()
			_ = c.SetReadDeadline(start.Add(2 * time.Minute))
			if n, err := io.Copy(io.Discard, c); err != nil || n != size {
				t.Errorf("read %d bytes, want %d: %v", n, size, err)
			}
		})
	}
	wg.Wait()
	took := time.Since(start)
	st := h.st.impl.ts.Load().Stats().TCP
	timeouts, recoveries := st.Timeouts.Value(), st.SACKRecovery.Value()
	t.Logf("%s, with %d of %d frames lost, %d recoveries and %d timeouts",
		took.Round(time.Millisecond), busy.lost.Load(), busy.frames.Load(), recoveries, timeouts)
	// The time alone shows only a slow test machine.
	if took > 4*time.Second && timeouts > recoveries/3 {
		t.Fatalf("the downloads took %s, and %d of %d recoveries waited for a timeout", took, timeouts, recoveries)
	}
}
