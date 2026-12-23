//go:build linux

package agent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/portfwd"
)

// Reverse ports (host-port@1, see guestproto/kit.go and portfwd/reverse.go).
//
// The daemon keeps one guestproto.OpPortReverse call open for each host
// port of the kits of the sandbox. For each call, the guest agent:
//
//  1. Listens on 127.0.0.1:GuestPort with the protocol of the request.
//     All the calls of the same protocol and port use one listener. The
//     guest agent answers OK at once. It answers OK false when it cannot
//     listen, for example because another guest program uses the port.
//  2. Waits until a guest program connects (TCP), or until a datagram
//     comes from a new source address (UDP). Then it writes a second OK
//     Response frame, and the stream carries that one connection or flow.
//
// A TCP connection uses forward frames, as a port forward does
// (spliceForward). A UDP flow uses datagram frames (portfwd.ReadDatagram
// and portfwd.WriteDatagram). The guest agent sends each datagram of the
// guest program to the daemon, and sends each datagram of the daemon to
// the source address of the flow from the listener socket. Thus the
// guest program gets the replies from 127.0.0.1:GuestPort. The daemon
// ends an idle flow.
//
// A connection or a flow waits in a queue until a call takes it, for at
// most reverseMaxWait. Then the guest agent resets the connection or
// drops the flow. It also does that when the queue is full. The daemon
// writes nothing before the second Response frame, so data or EOF from
// the daemon before that frame ends the call. The listeners stay until
// the guest agent stops.

const (
	// reverseQueue is the largest number of guest connections or new UDP
	// flows of one port that wait for a call of the daemon.
	reverseQueue = 16
	// maxReverseListeners is the largest number of reverse ports of one
	// guest agent.
	maxReverseListeners = portfwd.MaxReverseMappings
	// maxReverseFlows is the largest number of UDP flows of one port,
	// waiting and open.
	maxReverseFlows = 256
	// reverseFlowQueue is the largest number of datagrams of the guest
	// program that wait for the daemon, for each flow. The guest agent
	// drops the datagrams over the limit.
	reverseFlowQueue = 64
)

// reverseMaxWait is the longest time that a guest connection or a new UDP
// flow waits for a call of the daemon. Tests change it before the guest
// starts.
var reverseMaxWait = 30 * time.Second

func init() { registerFeature(guestproto.FeaturePortReverse) }

// reverseKey is a reverse port: a protocol and a port.
type reverseKey struct {
	proto string
	port  uint16
}

func (k reverseKey) String() string { return fmt.Sprintf("%d/%s", k.port, k.proto) }

// reversePorts holds the reverse port state of each running agent. The
// agent struct is in main.go, and each optional feature keeps its state in
// its own file. Tests run more than one agent in a process.
var reversePorts = struct {
	mu sync.Mutex
	m  map[*agent]*reverseState
}{m: make(map[*agent]*reverseState)}

// reverseState is the reverse port state of one agent.
type reverseState struct {
	// ctx is cancelled when the agent quits. Then the open connections
	// abort.
	ctx context.Context
	log *logger

	mu     sync.Mutex
	closed bool
	ls     map[reverseKey]*reverseListener
}

// reverseState returns the reverse port state of the agent. It makes the
// state on the first call. When the agent quits, it closes the listeners
// and removes the state.
func (a *agent) reverseState() *reverseState {
	reversePorts.mu.Lock()
	defer reversePorts.mu.Unlock()
	if s := reversePorts.m[a]; s != nil {
		return s
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &reverseState{ctx: ctx, log: a.log, ls: make(map[reverseKey]*reverseListener)}
	reversePorts.m[a] = s
	go func() {
		<-a.quit
		cancel()
		reversePorts.mu.Lock()
		if reversePorts.m[a] == s {
			delete(reversePorts.m, a)
		}
		reversePorts.mu.Unlock()
		s.close()
	}()
	return s
}

// listener returns the listener of key. It listens on the first call, and
// again after the listener failed.
func (s *reverseState) listener(key reverseKey) (*reverseListener, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.New("the guest is shutting down")
	}
	if l := s.ls[key]; l != nil && !l.isClosed() {
		return l, nil
	}
	delete(s.ls, key)
	if len(s.ls) >= maxReverseListeners {
		return nil, fmt.Errorf("the guest agent has %d reverse ports, which is the limit", maxReverseListeners)
	}
	l, err := listenReverse(key, s.log, reverseMaxWait)
	if err != nil {
		return nil, err
	}
	s.ls[key] = l
	go l.run()
	return l, nil
}

// close closes all listeners.
func (s *reverseState) close() {
	s.mu.Lock()
	s.closed = true
	ls := s.ls
	s.ls = nil
	s.mu.Unlock()
	for _, l := range ls {
		l.close()
	}
}

// listenReverse listens on 127.0.0.1 and the port of key.
func listenReverse(key reverseKey, lg *logger, maxWait time.Duration) (*reverseListener, error) {
	l := &reverseListener{key: key, log: lg, maxWait: maxWait, wake: make(chan struct{})}
	addr := netip.AddrPortFrom(loopback4, key.port)
	var err error
	switch key.proto {
	case guestproto.ReverseTCP:
		l.tcp, err = net.ListenTCP("tcp4", net.TCPAddrFromAddrPort(addr))
	case guestproto.ReverseUDP:
		l.udp, err = net.ListenUDP("udp4", net.UDPAddrFromAddrPort(addr))
		l.flows = make(map[netip.AddrPort]*udpFlow)
	default:
		return nil, fmt.Errorf("the protocol %q is not tcp or udp", key.proto)
	}
	if err != nil {
		var errno syscall.Errno
		switch {
		case errors.Is(err, syscall.EADDRINUSE):
			return nil, fmt.Errorf("listen on %s/%s in the guest: another guest program uses the port", addr, key.proto)
		case errors.As(err, &errno):
			return nil, fmt.Errorf("listen on %s/%s in the guest: %s", addr, key.proto, errno.Error())
		}
		return nil, fmt.Errorf("listen on %s/%s in the guest: the listen failed", addr, key.proto)
	}
	return l, nil
}

// portReverse handles guestproto.OpPortReverse. It returns when the call
// ends.
func (a *agent) portReverse(req guestproto.Request, st net.Conn) {
	if err := req.Reverse.Validate(); err != nil {
		_ = guestproto.WriteJSON(st, errResp("%v", err))
		_ = st.Close()
		return
	}
	s := a.reverseState()
	l, err := s.listener(reverseKey{proto: req.Reverse.Proto, port: req.Reverse.GuestPort})
	if err != nil {
		_ = guestproto.WriteJSON(st, errResp("%v", err))
		_ = st.Close()
		return
	}
	if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
		closeStream(st)
		return
	}
	first := make(chan streamRead, 1)
	go func() {
		buf := make([]byte, 32<<10)
		n, err := st.Read(buf)
		first <- streamRead{buf: buf[:n], err: err}
	}()
	w := l.take(first, a.quit)
	if w == nil {
		closeStream(st)
		return
	}
	select {
	case <-first:
		// The daemon ended the call at the same time. Another call can
		// take the connection.
		l.requeue(w)
		closeStream(st)
		return
	default:
	}
	if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
		l.requeue(w)
		closeStream(st)
		return
	}
	pc := &prefixConn{Conn: st, first: first}
	if w.conn != nil {
		sc := &closeNotifyConn{Conn: pc, closed: make(chan struct{})}
		spliceForward(s.ctx, a.log, guestproto.NewForwardConn(sc), sc.closed, w.conn)
		return
	}
	l.serveFlow(w.flow, pc)
}

// closeStream closes a stream. A yamux stream that this side closed still
// gives the data of the peer to Read, so the deadline stops a Read that
// waits.
func closeStream(st net.Conn) {
	_ = st.SetReadDeadline(time.Now())
	_ = st.Close()
}

// prefixConn is a stream whose first Read gives the first read of the
// accept call (streamRead) before the next data of the stream.
type prefixConn struct {
	net.Conn
	first <-chan streamRead

	mu   sync.Mutex
	done bool // the first read came
	buf  []byte
	err  error // the error of the first read
}

func (c *prefixConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.done {
		r := <-c.first
		c.done, c.buf, c.err = true, r.buf, r.err
	}
	if len(c.buf) > 0 {
		n := copy(p, c.buf)
		c.buf = c.buf[n:]
		return n, nil
	}
	if c.err != nil {
		return 0, c.err
	}
	return c.Conn.Read(p)
}

// reverseWaiting is a guest connection or a new UDP flow in the queue.
type reverseWaiting struct {
	conn  *net.TCPConn // TCP
	flow  *udpFlow     // UDP
	timer *time.Timer
}

// udpFlow is the datagrams of one source address of a UDP port.
type udpFlow struct {
	src netip.AddrPort
	// in has the datagrams of the guest program for the daemon.
	in chan []byte
	// done is closed when the flow ends.
	done chan struct{}
	once sync.Once
}

// queue adds a datagram for the daemon. It returns false when the queue is
// full or the flow ended. Then the datagram is dropped.
func (f *udpFlow) queue(d []byte) bool {
	select {
	case <-f.done:
		return false
	default:
	}
	select {
	case f.in <- d:
		return true
	default:
		return false
	}
}

// reverseListener is the listener of one reverse port. It keeps at most
// reverseQueue connections or new flows until accept calls take them.
type reverseListener struct {
	key     reverseKey
	log     *logger
	maxWait time.Duration
	tcp     *net.TCPListener // for TCP
	udp     *net.UDPConn     // for UDP
	// The rate limits of the log lines.
	refused, expired, acceptErr, dropped rateLog

	mu      sync.Mutex
	waiting []*reverseWaiting
	// flows are the waiting and open UDP flows by source address.
	flows map[netip.AddrPort]*udpFlow
	// wake is closed and replaced when an item goes into the queue. It is
	// also closed when the listener closes.
	wake   chan struct{}
	closed bool
}

// run accepts the guest connections or reads the datagrams until the
// listener closes.
func (l *reverseListener) run() {
	defer l.close()
	defer recoverLog(l.log, "reverse port "+l.key.String())
	if l.tcp != nil {
		l.acceptLoop()
		return
	}
	l.readLoop()
}

// acceptLoop accepts TCP connections until the listener closes.
func (l *reverseListener) acceptLoop() {
	for {
		c, err := l.tcp.AcceptTCP()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			l.acceptErr.printf(l.log, "reverse port %s: accept: %v", l.key, err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		l.push(&reverseWaiting{conn: c}, false)
	}
}

// readLoop reads UDP datagrams until the listener closes. A datagram of a
// known source goes to its flow. A datagram of a new source starts a flow
// in the queue.
func (l *reverseListener) readLoop() {
	buf := make([]byte, guestproto.MaxReverseFrame)
	for {
		n, src, err := l.udp.ReadFromUDPAddrPort(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			l.acceptErr.printf(l.log, "reverse port %s: read: %v", l.key, err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		src = netip.AddrPortFrom(src.Addr().Unmap(), src.Port())
		l.datagram(src, slices.Clone(buf[:n]))
	}
}

// datagram gives a datagram of the guest program at src to its flow. It
// starts a new flow for a new source, when the limits let it.
func (l *reverseListener) datagram(src netip.AddrPort, d []byte) {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	f := l.flows[src]
	if f == nil {
		if len(l.flows) >= maxReverseFlows || len(l.waiting) >= reverseQueue {
			l.mu.Unlock()
			l.refused.printf(l.log, "reverse port %s: too many flows wait for the daemon; dropped a datagram of a new flow", l.key)
			return
		}
		f = &udpFlow{src: src, in: make(chan []byte, reverseFlowQueue), done: make(chan struct{})}
		f.in <- d
		l.flows[src] = f
		l.pushLocked(&reverseWaiting{flow: f}, false)
		l.mu.Unlock()
		return
	}
	l.mu.Unlock()
	if !f.queue(d) {
		l.dropped.printf(l.log, "reverse port %s: a flow has %d datagrams that wait for the daemon; dropped a datagram", l.key, reverseFlowQueue)
	}
}

// endFlow ends f and removes it from the flows.
func (l *reverseListener) endFlow(f *udpFlow) {
	l.mu.Lock()
	if l.flows[f.src] == f {
		delete(l.flows, f.src)
	}
	l.mu.Unlock()
	f.once.Do(func() { close(f.done) })
}

// serveFlow carries the UDP flow f on the stream st until the daemon ends
// it, the stream fails, or the listener closes.
func (l *reverseListener) serveFlow(f *udpFlow, st net.Conn) {
	readDone := make(chan struct{})
	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		defer recoverLog(l.log, "reverse port "+l.key.String())
		for {
			select {
			case d := <-f.in:
				if err := portfwd.WriteDatagram(st, d); err != nil {
					closeStream(st)
					return
				}
			case <-readDone:
				return
			case <-f.done:
				// The listener closed: end the flow on the stream.
				_ = st.SetWriteDeadline(time.Now().Add(time.Second))
				_ = portfwd.WriteDatagramEnd(st)
				closeStream(st)
				return
			}
		}
	}()
	buf := make([]byte, guestproto.MaxReverseFrame)
	for {
		d, err := portfwd.ReadDatagram(st, buf)
		if err != nil {
			break
		}
		// A send error, for example when the guest program closed its
		// socket, drops the datagram, as UDP does.
		_, _ = l.udp.WriteToUDPAddrPort(d, f.src)
	}
	close(readDone)
	l.endFlow(f)
	<-writeDone
	closeStream(st)
}

// drop resets the connection or ends the flow of w.
func (l *reverseListener) drop(w *reverseWaiting) {
	if w.conn != nil {
		resetTCP(w.conn)
		return
	}
	l.endFlow(w.flow)
}

// push adds w to the queue: at the start when front is set, otherwise at
// the end. It drops w when the queue is full or when the listener is
// closed.
func (l *reverseListener) push(w *reverseWaiting, front bool) {
	l.mu.Lock()
	ok := l.pushLocked(w, front)
	l.mu.Unlock()
	if !ok {
		l.drop(w)
	}
}

// pushLocked is push with l.mu held. It returns false when w cannot go in
// the queue. Then the caller drops w after it unlocks l.mu.
func (l *reverseListener) pushLocked(w *reverseWaiting, front bool) bool {
	if l.closed {
		return false
	}
	if len(l.waiting) >= reverseQueue {
		l.refused.printf(l.log, "reverse port %s: %d connections wait for the daemon; refused a new one", l.key, reverseQueue)
		return false
	}
	w.timer = time.AfterFunc(l.maxWait, func() { l.expire(w) })
	if front {
		l.waiting = slices.Insert(l.waiting, 0, w)
	} else {
		l.waiting = append(l.waiting, w)
	}
	close(l.wake)
	l.wake = make(chan struct{})
	return true
}

// requeue puts an item that an accept call took back at the start of the
// queue.
func (l *reverseListener) requeue(w *reverseWaiting) {
	// Use a new item, so that the timer of the old item cannot remove it.
	l.push(&reverseWaiting{conn: w.conn, flow: w.flow}, true)
}

// take removes the first item from the queue and returns it. It waits
// until an item comes. It returns nil when cancel gives a value, when
// quit is closed, or when the listener closes.
func (l *reverseListener) take(cancel <-chan streamRead, quit <-chan struct{}) *reverseWaiting {
	for {
		// A call that ended does not take an item.
		select {
		case <-cancel:
			return nil
		case <-quit:
			return nil
		default:
		}
		l.mu.Lock()
		if l.closed {
			l.mu.Unlock()
			return nil
		}
		if len(l.waiting) > 0 {
			w := l.waiting[0]
			l.waiting[0] = nil
			l.waiting = l.waiting[1:]
			l.mu.Unlock()
			w.timer.Stop()
			return w
		}
		wake := l.wake
		l.mu.Unlock()
		select {
		case <-wake:
		case <-cancel:
			return nil
		case <-quit:
			return nil
		}
	}
}

// expire drops w when it is still in the queue after maxWait.
func (l *reverseListener) expire(w *reverseWaiting) {
	l.mu.Lock()
	i := slices.Index(l.waiting, w)
	if i < 0 {
		l.mu.Unlock()
		return
	}
	l.waiting = slices.Delete(l.waiting, i, i+1)
	l.mu.Unlock()
	l.drop(w)
	l.expired.printf(l.log, "reverse port %s: a connection waited %v for the daemon; closed it", l.key, l.maxWait)
}

// isClosed tells if the listener is closed.
func (l *reverseListener) isClosed() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.closed
}

// close stops the listener, drops the items in the queue and ends the UDP
// flows.
func (l *reverseListener) close() {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.closed = true
	waiting := l.waiting
	l.waiting = nil
	flows := make([]*udpFlow, 0, len(l.flows))
	for _, f := range l.flows {
		flows = append(flows, f)
	}
	close(l.wake)
	l.mu.Unlock()
	if l.tcp != nil {
		_ = l.tcp.Close()
	}
	if l.udp != nil {
		_ = l.udp.Close()
	}
	for _, w := range waiting {
		w.timer.Stop()
		l.drop(w)
	}
	for _, f := range flows {
		l.endFlow(f)
	}
}
