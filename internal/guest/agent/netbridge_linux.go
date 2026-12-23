package agent

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The guest network over vsock.
//
// When guestproto.NetConfig.Transport is guestproto.NetTransportVsock, the
// VMM has no network card for the guest. startNetBridge then makes the TAP
// device eth0 with the MAC address of the boot configuration, configures
// it as configureNet does, and listens on vsock port
// guestproto.NetVsockPort. The helper connects to this port. The bridge
// copies each Ethernet frame between the TAP device and the connection
// (see guestproto/netframe.go). The network stack of the helper is the
// only peer of the TAP device, so the gateway is still the only peer of
// the guest.
//
// The bridge serves one connection at a time. A new connection replaces
// the old one, for example after a restart of the helper. The bridge
// takes only connections from the host (vsock context ID 2), so that a
// guest process cannot get the frames through the vsock loopback.

const (
	// tunDevice is the device that makes TAP devices.
	tunDevice = "/dev/net/tun"
	// bridgeReadBuffer is the read buffer of the connection to the host.
	// One read of the connection can then get many frames.
	bridgeReadBuffer = 64 << 10
	// tapReadBuffer is the read buffer of the TAP device. With no
	// virtio-net header, the kernel gives one frame of at most the MTU and
	// 14 bytes in each read. A larger buffer shows a longer frame, which
	// the bridge then drops.
	tapReadBuffer = 64 << 10
	// bridgePause is the pause after an error that can go away, for
	// example an accept error when the guest has no free file descriptor.
	bridgePause = 100 * time.Millisecond
	// minEthernetFrame is the shortest Ethernet frame: the 14-byte header.
	minEthernetFrame = 14
)

// startNetBridge configures the guest network for Ethernet frames over
// vsock, and starts the bridge. The bridge runs until the VM powers off.
func startNetBridge(n guestproto.NetConfig) error {
	// The bridge makes a network device. It must not change the network
	// of another system, for example when a test calls it.
	if os.Getpid() != 1 {
		return errors.New("the network bridge runs only as PID 1 of a microVM")
	}
	_, err := newNetBridge(n, bridgeSys{
		openTAP:   openTAP,
		setMAC:    setLinkMAC,
		configure: configureNet,
		listen:    func() (net.Listener, error) { return listenVsock(guestproto.NetVsockPort) },
		accept:    fromHost,
	}, newLogger(os.Stderr))
	return err
}

// bridgeSys are the system parts of the bridge. Tests replace them.
type bridgeSys struct {
	// openTAP makes the TAP device with the name and opens it.
	openTAP func(name string) (*os.File, error)
	// setMAC sets the MAC address of the network link with the name.
	setMAC func(name string, hw net.HardwareAddr) error
	// configure configures the network link (configureNet).
	configure func(guestproto.NetConfig) error
	// listen makes the listener for the connections of the host.
	listen func() (net.Listener, error)
	// accept tells if the bridge takes a connection.
	accept func(net.Conn) bool
}

// netBridge copies the Ethernet frames between a TAP device and the
// current connection to the host.
type netBridge struct {
	tap    *os.File
	ln     net.Listener
	log    *logger
	accept func(net.Conn) bool

	mu     sync.Mutex
	conn   *bridgeConn // The current connection, or nil.
	closed bool
	wg     sync.WaitGroup

	// dropped counts the frames that the bridge dropped. Tests read it.
	dropped atomic.Uint64
	// refused is set after the bridge logged a refused connection, so
	// that a guest process cannot fill the log.
	refused atomic.Bool
}

// bridgeConn is a connection of the bridge.
type bridgeConn struct {
	net.Conn
	// closed is set before the bridge closes the connection. A read or
	// write error after that is not a problem of the connection.
	closed atomic.Bool
	once   sync.Once
}

// close closes the connection one time.
func (c *bridgeConn) close() {
	c.once.Do(func() {
		c.closed.Store(true)
		_ = c.Conn.Close()
	})
}

// newNetBridge makes the TAP device eth0, sets its MAC address, configures
// it, listens for the host, and starts the bridge. On an error, it removes
// the TAP device.
func newNetBridge(n guestproto.NetConfig, sys bridgeSys, log *logger) (*netBridge, error) {
	hw, err := net.ParseMAC(n.MAC)
	if err != nil || len(hw) != 6 {
		return nil, errors.New("the network bridge needs the MAC address of the network card")
	}
	tap, err := sys.openTAP(guestInterface)
	if err != nil {
		return nil, err
	}
	// The kernel removes the TAP device when its last file closes.
	fail := func(err error) (*netBridge, error) {
		tap.Close()
		return nil, err
	}
	if err := sys.setMAC(guestInterface, hw); err != nil {
		return fail(fmt.Errorf("set the MAC address of %s: %w", guestInterface, err))
	}
	if err := sys.configure(n); err != nil {
		return fail(err)
	}
	ln, err := sys.listen()
	if err != nil {
		return fail(fmt.Errorf("listen on vsock port %d: %w", guestproto.NetVsockPort, err))
	}
	b := &netBridge{tap: tap, ln: ln, log: log, accept: sys.accept}
	b.wg.Add(2)
	go b.acceptLoop()
	go b.tapLoop()
	log.printf("network bridge: %s is up; waiting for the host on vsock port %d", guestInterface, guestproto.NetVsockPort)
	return b, nil
}

// openTAP makes the TAP device name and opens it. The device must not
// exist yet (IFF_TUN_EXCL). The file is in non-blocking mode, so that a
// read uses the poller of the Go runtime and Close stops it.
func openTAP(name string) (*os.File, error) {
	fd, err := unix.Open(tunDevice, unix.O_RDWR|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s (the guest kernel needs CONFIG_TUN): %w", tunDevice, err)
	}
	ifr, err := unix.NewIfreq(name)
	if err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	// No packet information and no virtio-net header: each read and each
	// write is one Ethernet frame.
	ifr.SetUint16(unix.IFF_TAP | unix.IFF_NO_PI | unix.IFF_TUN_EXCL)
	if err := unix.IoctlIfreq(fd, unix.TUNSETIFF, ifr); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("make the TAP device %s: %w", name, os.NewSyscallError("ioctl TUNSETIFF", err))
	}
	return os.NewFile(uintptr(fd), tunDevice), nil
}

// setLinkMAC sets the MAC address of the network link name with rtnetlink.
func setLinkMAC(name string, hw net.HardwareAddr) error {
	ifc, err := net.InterfaceByName(name)
	if err != nil {
		return err
	}
	nl, err := dialNetlink()
	if err != nil {
		return err
	}
	defer nl.close()
	msg := make([]byte, unix.SizeofIfInfomsg)
	msg[0] = unix.AF_UNSPEC
	binary.NativeEndian.PutUint32(msg[4:], uint32(ifc.Index))
	msg = appendAttr(msg, unix.IFLA_ADDRESS, hw)
	return nl.request(unix.RTM_NEWLINK, 0, msg)
}

// fromHost tells if c comes from the host: vsock context ID 2. A guest
// process can reach a port of the guest through the vsock loopback, with
// another context ID.
func fromHost(c net.Conn) bool {
	a, ok := c.RemoteAddr().(vsockAddr)
	return ok && a.cid == unix.VMADDR_CID_HOST
}

// acceptLoop takes the connections of the host until the bridge closes.
func (b *netBridge) acceptLoop() {
	defer b.wg.Done()
	for {
		c, err := b.ln.Accept()
		if err != nil {
			if b.isClosed() || errors.Is(err, net.ErrClosed) {
				return
			}
			b.log.printf("network bridge: accept a connection: %v", err)
			time.Sleep(bridgePause)
			continue
		}
		if !b.accept(c) {
			if b.refused.CompareAndSwap(false, true) {
				b.log.printf("network bridge: refused a connection from %s, which is not the host; the bridge logs no more refused connections", c.RemoteAddr())
			}
			c.Close()
			continue
		}
		b.attach(c)
	}
}

// attach makes c the current connection, closes the old connection, and
// starts to copy the frames from c to the TAP device.
func (b *netBridge) attach(c net.Conn) {
	bc := &bridgeConn{Conn: c}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		bc.close()
		return
	}
	old := b.conn
	b.conn = bc
	b.wg.Add(1)
	b.mu.Unlock()
	if old != nil {
		// Log before the close, so the log line comes before the end of
		// the old connection.
		b.log.printf("network bridge: a new host connection replaces the old one")
		old.close()
	} else {
		b.log.printf("network bridge: the host connected")
	}
	go b.connLoop(bc)
}

func (b *netBridge) current() *bridgeConn {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.conn
}

func (b *netBridge) isClosed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.closed
}

// endConn closes c after a read or a write of c failed with err. When c is
// the current connection, the bridge then has no connection until the
// host connects again.
func (b *netBridge) endConn(c *bridgeConn, err error) {
	// After the bridge closed c, the error is not a problem of c.
	if !c.closed.Load() {
		switch {
		case errors.Is(err, io.EOF):
			b.log.printf("network bridge: the host closed the connection")
		case errors.Is(err, guestproto.ErrNetFrameLength):
			// The error gives only the length, never frame data.
			b.log.printf("network bridge: %v; the bridge closes the connection", err)
		default:
			b.log.printf("network bridge: the connection to the host failed: %v", err)
		}
	}
	b.mu.Lock()
	if b.conn == c {
		b.conn = nil
	}
	b.mu.Unlock()
	c.close()
}

// connLoop copies the frames from c to the TAP device until c ends.
func (b *netBridge) connLoop(c *bridgeConn) {
	defer b.wg.Done()
	r := bufio.NewReaderSize(c, bridgeReadBuffer)
	buf := make([]byte, guestproto.MaxNetFrame)
	for {
		n, err := guestproto.ReadNetFrame(r, buf)
		if err != nil {
			b.endConn(c, err)
			return
		}
		if _, err := b.tap.Write(buf[:n]); err != nil {
			if b.isClosed() {
				return
			}
			// The kernel refused the frame, for example because it is
			// not a good Ethernet frame. Drop it.
			b.dropped.Add(1)
		}
	}
}

// tapLoop copies the frames from the TAP device to the current connection
// until the bridge closes. With no connection, it drops the frames.
func (b *netBridge) tapLoop() {
	defer b.wg.Done()
	buf := make([]byte, tapReadBuffer)
	warned := false
	for {
		n, err := b.tap.Read(buf)
		if err != nil {
			if b.isClosed() || errors.Is(err, os.ErrClosed) {
				return
			}
			if !warned {
				warned = true
				b.log.printf("network bridge: read %s: %v; the bridge logs no more read errors", guestInterface, err)
			}
			time.Sleep(bridgePause)
			continue
		}
		if n < minEthernetFrame || n > guestproto.MaxNetFrame {
			b.dropped.Add(1)
			continue
		}
		c := b.current()
		if c == nil {
			b.dropped.Add(1)
			continue
		}
		// A write waits while the host does not read. The kernel then
		// drops the frames that do not fit in the queue of the device.
		if err := guestproto.WriteNetFrame(c, buf[:n]); err != nil {
			b.dropped.Add(1)
			b.endConn(c, err)
		}
	}
}

// close stops the bridge: it closes the listener, the connection and the
// TAP device, and waits for the copy loops. Only tests close a bridge.
func (b *netBridge) close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	c := b.conn
	b.conn = nil
	b.mu.Unlock()
	b.ln.Close()
	if c != nil {
		c.close()
	}
	b.tap.Close()
	b.wg.Wait()
}
