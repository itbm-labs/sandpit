//go:build unix

package netstack

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/link/ethernet"
	tstack "gvisor.dev/gvisor/pkg/tcpip/stack"
)

// Limits of the datagram link. Variables, so that tests can change them.
var (
	// dgramQueueLen is the number of frames that wait for the write pump.
	// It holds more full frames than one TCP receive window.
	dgramQueueLen = 1024
	// A full socket buffer gives ENOBUFS on macOS. Linux waits instead. On
	// ENOBUFS, the write pump waits and tries again: first for
	// dgramRetryWait, then for twice as long each time, up to
	// dgramMaxRetryWait. After dgramRetries tries, it drops the frame.
	dgramRetryWait    = 50 * time.Microsecond
	dgramMaxRetryWait = time.Millisecond
	dgramRetries      = 20
	// dgramReadPause is the pause after a read error that can go away,
	// for example ENOBUFS when the system is short of memory.
	dgramReadPause = 10 * time.Millisecond
)

// dgramLink is a link endpoint on a connected Unix socket of type SOCK_DGRAM
// or SOCK_SEQPACKET. Each datagram holds one Ethernet frame, with no
// virtio-net header and no frame check sequence.
//
// The link is a gVisor channel endpoint with two pumps. The read pump reads
// each datagram, checks its length and gives it to the stack. The write pump
// takes the frames that the stack queued and writes each one as one
// datagram. The gVisor fdbased endpoint does the same, but it needs Linux.
// This link works on all Unix systems, so the file handle network attachment
// of Virtualization.framework on macOS can use it.
//
// The link uses a copy of the file descriptor, so it never closes the file
// descriptor of the caller. The socket is in non-blocking mode after
// newDgramLink. The pumps start when the stack attaches the link. They stop
// when the stack detaches the link, and they do not start again. Close
// stops the pumps, waits for them and closes the copy.
type dgramLink struct {
	*channel.Endpoint

	conn    *net.UnixConn
	mtu     uint32 // The network MTU. The largest frame is mtu + 14 bytes.
	dropped *atomic.Uint64
	log     *slog.Logger
	// write writes one datagram. It is conn.Write; tests replace it.
	write func([]byte) (int, error)

	mu      sync.Mutex
	started bool
	stopped bool
	cancel  context.CancelFunc
	wg      sync.WaitGroup

	closeOnce sync.Once
}

// checkDgramFD checks that fd is a socket that keeps the frame boundaries,
// and that its buffers can hold one frame of the MTU.
func checkDgramFD(fd int, mtu uint32) error {
	typ, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_TYPE)
	if err != nil {
		return fmt.Errorf("netstack: the link file descriptor %d is not a socket: %w", fd, err)
	}
	if typ != unix.SOCK_DGRAM && typ != unix.SOCK_SEQPACKET {
		return errors.New("netstack: the datagram link needs a SOCK_DGRAM or SOCK_SEQPACKET socket")
	}
	frame := int(mtu) + header.EthernetMinimumSize
	for _, b := range []struct {
		name string
		opt  int
	}{{"SO_SNDBUF", unix.SO_SNDBUF}, {"SO_RCVBUF", unix.SO_RCVBUF}} {
		n, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, b.opt)
		if err != nil {
			return fmt.Errorf("netstack: read %s of the link socket: %w", b.name, err)
		}
		if n < frame {
			return fmt.Errorf("netstack: %s of the link socket is %d bytes, less than one frame of %d bytes; set a larger buffer or a smaller MTU", b.name, n, frame)
		}
	}
	return nil
}

// newDgramLink makes the datagram link on a copy of fd. The caller keeps fd.
// The link counts the frames that it drops in dropped.
func newDgramLink(fd int, mtu uint32, mac tcpip.LinkAddress, dropped *atomic.Uint64, log *slog.Logger) (*dgramLink, error) {
	if err := checkDgramFD(fd, mtu); err != nil {
		return nil, err
	}
	nfd, err := dupCloseOnExec(fd)
	if err != nil {
		return nil, fmt.Errorf("netstack: copy the link file descriptor: %w", err)
	}
	f := os.NewFile(uintptr(nfd), "netstack-link")
	c, err := net.FileConn(f)
	f.Close() // FileConn uses its own copy.
	if err != nil {
		return nil, fmt.Errorf("netstack: datagram link: %w", err)
	}
	conn, ok := c.(*net.UnixConn)
	if !ok {
		c.Close()
		return nil, errors.New("netstack: the datagram link needs a Unix socket")
	}
	l := &dgramLink{
		Endpoint: channel.New(dgramQueueLen, mtu, mac),
		conn:     conn,
		mtu:      mtu,
		dropped:  dropped,
		log:      log,
		write:    conn.Write,
	}
	return l, nil
}

// dupCloseOnExec returns a copy of fd that has the close-on-exec flag.
func dupCloseOnExec(fd int) (int, error) {
	if syscall.F_DUPFD_CLOEXEC != 0 {
		return unix.FcntlInt(uintptr(fd), syscall.F_DUPFD_CLOEXEC, 0)
	}
	// Some systems (AIX) have no F_DUPFD_CLOEXEC. The fork lock stops a new
	// process from getting the copy between the two calls.
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	nfd, err := unix.Dup(fd)
	if err != nil {
		return -1, err
	}
	unix.CloseOnExec(nfd)
	return nfd, nil
}

// endpoint returns the endpoint for the NIC: the link inside an Ethernet
// endpoint. The Ethernet endpoint adds and removes the Ethernet header.
func (l *dgramLink) endpoint() tstack.LinkEndpoint {
	return ethernet.NewWithNetworkMTU(l)
}

// maxFrame is the largest frame in bytes, with the Ethernet header.
func (l *dgramLink) maxFrame() int {
	return int(l.mtu) + header.EthernetMinimumSize
}

// Attach implements stack.LinkEndpoint. A dispatcher starts the pumps. A nil
// dispatcher stops them.
func (l *dgramLink) Attach(d tstack.NetworkDispatcher) {
	l.Endpoint.Attach(d)
	if d == nil {
		l.stop()
		return
	}
	l.start()
}

// start starts the pumps, one time only.
func (l *dgramLink) start() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.started || l.stopped {
		return
	}
	l.started = true
	ctx, cancel := context.WithCancel(context.Background())
	l.cancel = cancel
	l.wg.Add(2)
	go l.readPump(ctx)
	go l.writePump(ctx)
}

// stop tells the pumps to stop. It does not wait for them, because the stack
// can hold its own lock when it calls stop, and the read pump can wait for
// that lock while it gives a frame to the stack.
func (l *dgramLink) stop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped {
		return
	}
	l.stopped = true
	if l.cancel != nil {
		l.cancel()
	}
	// A deadline in the past ends a read or a write that waits now.
	_ = l.conn.SetDeadline(time.Now())
}

// Wait implements stack.LinkEndpoint. It does not wait, because the stack
// holds its own lock when it calls Wait (see stop). The stack calls Close
// after it releases the lock, and Close waits for the pumps.
func (*dgramLink) Wait() {}

// Close implements stack.LinkEndpoint. It stops the pumps, waits for them and
// closes the copy of the file descriptor. Frames that wait in the queue are
// dropped. It is safe to call Close more than one time.
func (l *dgramLink) Close() {
	l.stop()
	l.wg.Wait()
	l.closeOnce.Do(func() {
		l.conn.Close()
		l.Endpoint.Close()
	})
}

// WritePackets implements stack.LinkEndpoint. It queues the frames for the
// write pump. It counts the frames that do not fit in the queue.
func (l *dgramLink) WritePackets(pkts tstack.PacketBufferList) (int, tcpip.Error) {
	n, err := l.Endpoint.WritePackets(pkts)
	if lost := pkts.Len() - n; lost > 0 {
		l.dropped.Add(uint64(lost))
	}
	return n, err
}

// readPump reads the frames from the socket until ctx ends.
func (l *dgramLink) readPump(ctx context.Context) {
	defer l.wg.Done()
	// One byte more than the largest frame shows a frame that is too long.
	// A read of a datagram that is longer than buf gives len(buf) bytes.
	buf := make([]byte, l.maxFrame()+1)
	for {
		n, err := l.conn.Read(buf)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			switch {
			case errors.Is(err, io.EOF), errors.Is(err, syscall.ECONNRESET):
				l.log.Info("network link: the guest side of the socket closed")
				return
			case errors.Is(err, syscall.ENOBUFS), errors.Is(err, syscall.ENOMEM):
				if !sleepCtx(ctx, dgramReadPause) {
					return
				}
				continue
			}
			l.log.Warn("network link: read failed; the link stops reading", "err", err)
			return
		}
		l.deliver(buf[:n])
	}
}

// deliver gives one frame from the guest to the stack. The frame comes from
// the guest, so deliver checks its length first. The Ethernet endpoint and
// the filter check the headers.
func (l *dgramLink) deliver(frame []byte) {
	if len(frame) < header.EthernetMinimumSize || len(frame) > l.maxFrame() {
		l.dropped.Add(1)
		return
	}
	pkt := tstack.NewPacketBuffer(tstack.PacketBufferOptions{Payload: buffer.MakeWithData(frame)})
	// The Ethernet endpoint reads the protocol from the frame header.
	l.InjectInbound(0, pkt)
	pkt.DecRef()
}

// writePump writes the frames that the stack queued until ctx ends.
func (l *dgramLink) writePump(ctx context.Context) {
	defer l.wg.Done()
	buf := make([]byte, 0, l.maxFrame())
	warned := false
	for {
		pkt := l.ReadContext(ctx)
		if pkt == nil {
			return
		}
		frame, ok := flatten(buf, pkt, l.maxFrame())
		pkt.DecRef()
		if !ok {
			l.dropped.Add(1)
			continue
		}
		err := l.send(ctx, frame)
		if err == nil {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		l.dropped.Add(1)
		if !warned {
			// One warning only: a guest that does not read would fill the log.
			warned = true
			l.log.Warn("network link: write failed; the link drops the frame", "err", err)
		} else {
			l.log.Debug("network link: write failed; the link drops the frame", "err", err)
		}
	}
}

// flatten copies the frame in pkt into buf. It returns false when the frame
// is shorter than an Ethernet header or longer than maxFrame.
func flatten(buf []byte, pkt *tstack.PacketBuffer, maxFrame int) ([]byte, bool) {
	if n := pkt.Size(); n < header.EthernetMinimumSize || n > maxFrame {
		return nil, false
	}
	b := buf[:0]
	for _, s := range pkt.AsSlices() {
		b = append(b, s...)
	}
	return b, true
}

// send writes one frame as one datagram. It tries again on ENOBUFS (see
// dgramRetries).
func (l *dgramLink) send(ctx context.Context, frame []byte) error {
	wait := dgramRetryWait
	for try := 0; ; try++ {
		_, err := l.write(frame)
		if err == nil || !errors.Is(err, syscall.ENOBUFS) || try >= dgramRetries {
			return err
		}
		if !sleepCtx(ctx, wait) {
			return ctx.Err()
		}
		wait = min(2*wait, dgramMaxRetryWait)
	}
}

// sleepCtx waits for d. It returns false when ctx ends first.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
