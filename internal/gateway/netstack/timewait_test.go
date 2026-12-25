//go:build unix

package netstack

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"

	"github.com/itbm-labs/sandpit/internal/helperproto"
)

// TestSourcePortReuse checks that a guest can use a source port again
// directly after the daemon closed the connection. The connection is then in
// TIME_WAIT in the stack under test. With the 60 s of gVisor, the new
// connection waits for 60 s and more.
func TestSourcePortReuse(t *testing.T) { forEachLink(t, testSourcePortReuse) }

func testSourcePortReuse(t *testing.T, link LinkKind) {
	h := newHarness(t, link)
	h.connect(streamBye)
	checkSourcePortReuse(t, h.guestStack())
}

// TestCloseKeepsGuestData checks that the daemon gets all bytes that the
// guest sent before it closed, when the daemon closed its side first. The
// TIME_WAIT of the connection ends at once, and the daemon has not read the
// bytes then.
func TestCloseKeepsGuestData(t *testing.T) { forEachLink(t, testCloseKeepsGuestData) }

func testCloseKeepsGuestData(t *testing.T, link LinkKind) {
	h := newHarness(t, link)
	const size = 768 << 10
	read := make(chan int64, 1)
	h.connect(func(hdr helperproto.StreamHeader, c net.Conn) {
		_ = c.Close() // The daemon closes its side, and reads later.
		time.Sleep(300 * time.Millisecond)
		n, _, _ := streamEnd(c, 10*time.Second)
		read <- n
	})
	gs := h.guestStack()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := gonet.DialContextTCP(ctx, gs, fullAddr("1.2.3.4:80"), ipv4.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadAll(c); err != nil { // The end from the daemon.
		t.Fatal(err)
	}
	if _, err := c.Write(make([]byte, size)); err != nil {
		t.Fatal(err)
	}
	c.Close()
	select {
	case n := <-read:
		if n != size {
			t.Fatalf("the daemon read %d bytes, want %d", n, size)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the stream did not end")
	}
}
