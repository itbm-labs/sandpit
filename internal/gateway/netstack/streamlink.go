package netstack

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"

	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/link/ethernet"
	tstack "gvisor.dev/gvisor/pkg/tcpip/stack"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// Limits of the stream link. Variables, so that tests can change them.
var (
	// streamQueueLen is the number of frames that wait for the write pump.
	// It is the same as dgramQueueLen: it holds more full frames than one
	// TCP receive window.
	streamQueueLen = 1024
	// streamReadBuffer is the read buffer of each connection. A read of
	// the connection can then get many frames.
	streamReadBuffer = 64 << 10
	// streamWriteBuffer is the write buffer of the write pump.
	streamWriteBuffer = 64 << 10
	// streamBatch is the largest number of frames that the write pump puts
	// in its buffer before it writes the buffer to the connection.
	streamBatch = 32
)

// errStreamStopped tells that the stream link stopped. It takes no new
// connection.
var errStreamStopped = errors.New("netstack: the stream link stopped")

// streamLink is a link endpoint on a stream connection to the guest, for
// example a vsock connection. The connection carries one Ethernet frame
// after another, each with a 2-byte length before it (see
// guestproto.WriteNetFrame). The link works on all systems.
//
// The link is a gVisor channel endpoint with pumps. The write pump takes
// the frames that the stack queued and writes them to the current
// connection. When the queue is full, the link drops new frames and counts
// them. When there is no connection, the write pump drops the frames and
// counts them. Each connection has a read pump that reads its frames,
// checks their length and gives them to the stack.
//
// The link owns each connection that it gets. A new connection replaces
// the current connection, and the link closes the old one. The link also
// closes a connection when the guest closes it, when the guest sends a
// frame with a bad length, when a write fails, and when the link stops.
//
// The pumps start when the stack attaches the link. They stop when the
// stack detaches the link, and they do not start again. Close stops the
// pumps and waits for them.
type streamLink struct {
	*channel.Endpoint

	mtu     uint32 // The network MTU. The largest frame is mtu + 14 bytes.
	dropped *atomic.Uint64
	log     *slog.Logger

	// rxFrames and rxDropped count the frames from the guest that the link
	// gave to the stack and the frames from the guest that it dropped.
	// The tests use them.
	rxFrames  atomic.Uint64
	rxDropped atomic.Uint64

	mu      sync.Mutex
	conn    *streamConn // The current connection, or nil.
	started bool
	stopped bool
	cancel  context.CancelFunc
	wg      sync.WaitGroup

	// warned is set after the first warning about a failed write, so that
	// a guest that does not read cannot fill the log.
	warned atomic.Bool

	closeOnce sync.Once
}

// streamConn is a connection of the stream link.
type streamConn struct {
	net.Conn
	// closed is set before the link closes the connection. A read or write
	// error after that is not a problem of the connection.
	closed atomic.Bool
	once   sync.Once
}

// close closes the connection one time.
func (c *streamConn) close() {
	c.once.Do(func() {
		c.closed.Store(true)
		_ = c.Conn.Close()
	})
}

// newStreamLink makes the stream link with no connection. The link counts
// the frames that it drops in dropped.
func newStreamLink(mtu uint32, mac tcpip.LinkAddress, dropped *atomic.Uint64, log *slog.Logger) *streamLink {
	return &streamLink{
		Endpoint: channel.New(streamQueueLen, mtu, mac),
		mtu:      mtu,
		dropped:  dropped,
		log:      log,
	}
}

// endpoint returns the endpoint for the NIC: the link inside an Ethernet
// endpoint. The Ethernet endpoint adds and removes the Ethernet header.
func (l *streamLink) endpoint() tstack.LinkEndpoint {
	return ethernet.NewWithNetworkMTU(l)
}

// maxFrame is the largest frame in bytes, with the Ethernet header.
func (l *streamLink) maxFrame() int {
	return int(l.mtu) + header.EthernetMinimumSize
}

// attach makes c the current connection of the link, and closes the
// connection that the link used before. When the link stopped, attach
// closes c and returns an error.
func (l *streamLink) attach(c net.Conn) error {
	sc := &streamConn{Conn: c}
	l.mu.Lock()
	if l.stopped {
		l.mu.Unlock()
		sc.close()
		return errStreamStopped
	}
	old := l.conn
	l.conn = sc
	if l.started {
		l.startReader(sc)
	}
	l.mu.Unlock()
	if old != nil {
		old.close()
		l.log.Info("network link: a new guest connection replaces the old one")
	}
	return nil
}

// current returns the current connection, or nil.
func (l *streamLink) current() *streamConn {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.conn
}

// detach closes sc. When sc is the current connection, the link then has
// no connection.
func (l *streamLink) detach(sc *streamConn) {
	l.mu.Lock()
	if l.conn == sc {
		l.conn = nil
	}
	l.mu.Unlock()
	sc.close()
}

// Attach implements stack.LinkEndpoint. A dispatcher starts the pumps. A nil
// dispatcher stops them.
func (l *streamLink) Attach(d tstack.NetworkDispatcher) {
	l.Endpoint.Attach(d)
	if d == nil {
		l.stop()
		return
	}
	l.start()
}

// start starts the write pump and the read pump of the current connection,
// one time only.
func (l *streamLink) start() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.started || l.stopped {
		return
	}
	l.started = true
	ctx, cancel := context.WithCancel(context.Background())
	l.cancel = cancel
	l.wg.Add(1)
	go l.writePump(ctx)
	if l.conn != nil {
		l.startReader(l.conn)
	}
}

// startReader starts the read pump of sc. The caller holds l.mu.
func (l *streamLink) startReader(sc *streamConn) {
	l.wg.Add(1)
	go l.readPump(sc)
}

// stop tells the pumps to stop and closes the current connection. It does
// not wait for the pumps, because the stack can hold its own lock when it
// calls stop, and a read pump can wait for that lock while it gives a frame
// to the stack.
func (l *streamLink) stop() {
	l.mu.Lock()
	if l.stopped {
		l.mu.Unlock()
		return
	}
	l.stopped = true
	if l.cancel != nil {
		l.cancel()
	}
	sc := l.conn
	l.conn = nil
	l.mu.Unlock()
	if sc != nil {
		sc.close()
	}
}

// Wait implements stack.LinkEndpoint. It does not wait, because the stack
// holds its own lock when it calls Wait (see stop). Close waits for the
// pumps.
func (*streamLink) Wait() {}

// Close implements stack.LinkEndpoint. It stops the pumps, closes the
// current connection and waits for the pumps. Frames that wait in the
// queue are dropped. It is safe to call Close more than one time.
func (l *streamLink) Close() {
	l.stop()
	l.wg.Wait()
	l.closeOnce.Do(l.Endpoint.Close)
}

// WritePackets implements stack.LinkEndpoint. It queues the frames for the
// write pump. It counts the frames that do not fit in the queue.
func (l *streamLink) WritePackets(pkts tstack.PacketBufferList) (int, tcpip.Error) {
	n, err := l.Endpoint.WritePackets(pkts)
	if lost := pkts.Len() - n; lost > 0 {
		l.dropped.Add(uint64(lost))
	}
	return n, err
}

// readPump reads the frames of sc until the connection ends or the link
// closes it.
func (l *streamLink) readPump(sc *streamConn) {
	defer l.wg.Done()
	r := bufio.NewReaderSize(sc, streamReadBuffer)
	buf := make([]byte, guestproto.MaxNetFrame)
	for {
		n, err := guestproto.ReadNetFrame(r, buf)
		if err != nil {
			l.endRead(sc, err)
			return
		}
		l.deliver(buf[:n])
	}
}

// endRead closes sc after its read pump got err. It counts a frame with a
// bad length and a frame that the end of the connection cuts, as one
// dropped frame. It counts before it closes sc, so that a test that waits
// for the close sees the count.
func (l *streamLink) endRead(sc *streamConn, err error) {
	if sc.closed.Load() {
		// The link closed the connection: the error is not a problem of
		// the guest.
		l.detach(sc)
		return
	}
	badLength := errors.Is(err, guestproto.ErrNetFrameLength)
	cut := errors.Is(err, io.ErrUnexpectedEOF)
	if badLength || cut {
		l.countRxDrop()
	}
	l.detach(sc)
	switch {
	case errors.Is(err, io.EOF):
		l.log.Info("network link: the guest closed the connection")
	case badLength:
		// The error gives only the length, never frame data.
		l.log.Warn("network link: the guest sent a frame with a bad length; the link closes the connection", "err", err)
	case cut:
		l.log.Info("network link: the connection to the guest ended in a frame")
	default:
		l.log.Info("network link: a read from the guest failed; the link closes the connection", "err", err)
	}
}

func (l *streamLink) countRxDrop() {
	l.rxDropped.Add(1)
	l.dropped.Add(1)
}

// deliver gives one frame from the guest to the stack. ReadNetFrame checked
// the length against the protocol limits. The frame comes from the guest,
// so deliver also checks it against the MTU of the link. The Ethernet
// endpoint and the filter check the headers.
func (l *streamLink) deliver(frame []byte) {
	if len(frame) < header.EthernetMinimumSize || len(frame) > l.maxFrame() {
		l.countRxDrop()
		return
	}
	pkt := tstack.NewPacketBuffer(tstack.PacketBufferOptions{Payload: buffer.MakeWithData(frame)})
	// The Ethernet endpoint reads the protocol from the frame header.
	l.InjectInbound(0, pkt)
	pkt.DecRef()
	l.rxFrames.Add(1)
}

// writePump writes the frames that the stack queued until ctx ends. It puts
// up to streamBatch frames in its buffer, and writes the buffer when the
// queue is empty or the batch is full.
func (l *streamLink) writePump(ctx context.Context) {
	defer l.wg.Done()
	w := bufio.NewWriterSize(io.Discard, streamWriteBuffer)
	buf := make([]byte, 0, l.maxFrame())
	for {
		pkt := l.ReadContext(ctx)
		if pkt == nil {
			return
		}
		sc := l.current()
		if sc == nil {
			// No guest connection: there is nobody to send the frame to.
			pkt.DecRef()
			l.dropped.Add(1)
			continue
		}
		w.Reset(sc)
		var err error
		batch := 0
		for pkt != nil {
			frame, ok := packetBytes(buf, pkt, l.maxFrame())
			pkt.DecRef()
			if !ok {
				l.dropped.Add(1)
			} else {
				batch++
				if err = guestproto.WriteNetFrame(w, frame); err != nil {
					break
				}
			}
			if batch >= streamBatch {
				break
			}
			pkt = l.Read()
		}
		if err == nil {
			err = w.Flush()
		}
		if err == nil {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		// Some frames of the batch can be on the connection. Count them all,
		// as the link cannot tell which ones the guest got.
		l.dropped.Add(uint64(batch))
		byLink := sc.closed.Load()
		// A part of a frame can be on the connection, so the guest cannot
		// read the next frame. Close the connection.
		l.detach(sc)
		if byLink {
			continue
		}
		if l.warned.CompareAndSwap(false, true) {
			l.log.Warn("network link: a write to the guest failed; the link closes the connection", "err", err)
		} else {
			l.log.Debug("network link: a write to the guest failed; the link closes the connection", "err", err)
		}
	}
}

// packetBytes copies the frame in pkt into buf. It returns false when the
// frame is shorter than an Ethernet header or longer than maxFrame.
func packetBytes(buf []byte, pkt *tstack.PacketBuffer, maxFrame int) ([]byte, bool) {
	if n := pkt.Size(); n < header.EthernetMinimumSize || n > maxFrame {
		return nil, false
	}
	b := buf[:0]
	for _, s := range pkt.AsSlices() {
		b = append(b, s...)
	}
	return b, true
}

// attachConn gives the stream link of the stack a new connection.
func (s *stack) attachConn(c net.Conn) error {
	if c == nil {
		return errors.New("netstack: AttachConn needs a connection")
	}
	if s.stream == nil {
		c.Close()
		return errors.New("netstack: AttachConn needs the stream link (LinkStream)")
	}
	return s.stream.attach(c)
}
