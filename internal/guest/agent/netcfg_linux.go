package agent

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// guestInterface is the name of the network card when the boot
// configuration gives no MAC address.
const guestInterface = "eth0"

// configureNet configures the network of a microVM with rtnetlink. It
// sets the loopback link up. When n has an address, it also finds the
// network card (by its MAC address, or by the name eth0), sets its MTU,
// sets it up, adds the address and adds the default route to the gateway.
// sandpit-init uses no ip program, because the template can have none.
func configureNet(n guestproto.NetConfig) error {
	nl, err := dialNetlink()
	if err != nil {
		return err
	}
	defer nl.close()
	lo, err := net.InterfaceByName("lo")
	if err != nil {
		return fmt.Errorf("find the loopback link: %w", err)
	}
	if err := nl.setLink(lo.Index, 0); err != nil {
		return fmt.Errorf("set the loopback link up: %w", err)
	}
	if n.Address == "" {
		return nil
	}
	pfx, err := netip.ParsePrefix(n.Address)
	if err != nil || !pfx.Addr().Is4() {
		return errors.New("the network address is not an IPv4 address with a prefix length")
	}
	gw, err := netip.ParseAddr(n.Gateway)
	if err != nil || !gw.Is4() {
		return errors.New("the gateway is not an IPv4 address")
	}
	ifc, err := findInterface(n.MAC)
	if err != nil {
		return err
	}
	if err := nl.setLink(ifc.Index, n.MTU); err != nil {
		return fmt.Errorf("set %s up: %w", ifc.Name, err)
	}
	if err := nl.addAddr(ifc.Index, pfx); err != nil {
		return fmt.Errorf("add the address %s to %s: %w", pfx, ifc.Name, err)
	}
	if err := nl.addDefaultRoute(ifc.Index, gw); err != nil {
		return fmt.Errorf("add the default route through %s: %w", gw, err)
	}
	return nil
}

// findInterface returns the link with the MAC address mac, or the link
// eth0 when mac is empty.
func findInterface(mac string) (*net.Interface, error) {
	if mac == "" {
		ifc, err := net.InterfaceByName(guestInterface)
		if err != nil {
			return nil, fmt.Errorf("find the network card %s: %w", guestInterface, err)
		}
		return ifc, nil
	}
	hw, err := net.ParseMAC(mac)
	if err != nil {
		return nil, errors.New("the MAC address of the network card is not valid")
	}
	ifcs, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("list the network links: %w", err)
	}
	for i := range ifcs {
		if ifcs[i].Flags&net.FlagLoopback == 0 && string(ifcs[i].HardwareAddr) == string(hw) {
			return &ifcs[i], nil
		}
	}
	return nil, fmt.Errorf("no network card has the MAC address %s", hw)
}

// netlinkConn is a NETLINK_ROUTE socket that sends requests and reads the
// acknowledgements of the kernel.
type netlinkConn struct {
	fd  int
	seq uint32
	buf []byte
}

func dialNetlink() (*netlinkConn, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_ROUTE)
	if err != nil {
		return nil, os.NewSyscallError("socket", err)
	}
	if err := unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		_ = unix.Close(fd)
		return nil, os.NewSyscallError("bind", err)
	}
	return &netlinkConn{fd: fd, buf: make([]byte, 64<<10)}, nil
}

func (c *netlinkConn) close() { _ = unix.Close(c.fd) }

// setLink sets the link up. A positive mtu also sets the MTU.
func (c *netlinkConn) setLink(index, mtu int) error {
	msg := make([]byte, unix.SizeofIfInfomsg)
	msg[0] = unix.AF_UNSPEC
	binary.NativeEndian.PutUint32(msg[4:], uint32(index))
	binary.NativeEndian.PutUint32(msg[8:], unix.IFF_UP)  // flags
	binary.NativeEndian.PutUint32(msg[12:], unix.IFF_UP) // change
	if mtu > 0 {
		msg = appendAttr(msg, unix.IFLA_MTU, u32(uint32(mtu)))
	}
	return c.request(unix.RTM_NEWLINK, 0, msg)
}

// addAddr adds an IPv4 address with its prefix length to the link. It
// replaces the same address.
func (c *netlinkConn) addAddr(index int, pfx netip.Prefix) error {
	msg := make([]byte, unix.SizeofIfAddrmsg)
	msg[0] = unix.AF_INET
	msg[1] = byte(pfx.Bits())
	msg[3] = unix.RT_SCOPE_UNIVERSE
	binary.NativeEndian.PutUint32(msg[4:], uint32(index))
	a := pfx.Addr().As4()
	msg = appendAttr(msg, unix.IFA_LOCAL, a[:])
	msg = appendAttr(msg, unix.IFA_ADDRESS, a[:])
	return c.request(unix.RTM_NEWADDR, unix.NLM_F_CREATE|unix.NLM_F_REPLACE, msg)
}

// addDefaultRoute adds or replaces the IPv4 default route through gw on
// the link.
func (c *netlinkConn) addDefaultRoute(index int, gw netip.Addr) error {
	msg := make([]byte, unix.SizeofRtMsg)
	msg[0] = unix.AF_INET
	msg[4] = unix.RT_TABLE_MAIN
	msg[5] = unix.RTPROT_BOOT
	msg[6] = unix.RT_SCOPE_UNIVERSE
	msg[7] = unix.RTN_UNICAST
	g := gw.As4()
	msg = appendAttr(msg, unix.RTA_GATEWAY, g[:])
	msg = appendAttr(msg, unix.RTA_OIF, u32(uint32(index)))
	return c.request(unix.RTM_NEWROUTE, unix.NLM_F_CREATE|unix.NLM_F_REPLACE, msg)
}

// request sends one request and waits for its acknowledgement. It returns
// the error of the kernel.
func (c *netlinkConn) request(typ uint16, flags uint16, body []byte) error {
	c.seq++
	msg := make([]byte, unix.SizeofNlMsghdr, unix.SizeofNlMsghdr+len(body))
	msg = append(msg, body...)
	binary.NativeEndian.PutUint32(msg[0:], uint32(len(msg)))
	binary.NativeEndian.PutUint16(msg[4:], typ)
	binary.NativeEndian.PutUint16(msg[6:], unix.NLM_F_REQUEST|unix.NLM_F_ACK|flags)
	binary.NativeEndian.PutUint32(msg[8:], c.seq)
	if err := unix.Sendto(c.fd, msg, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return os.NewSyscallError("sendto", err)
	}
	for {
		n, from, err := unix.Recvfrom(c.fd, c.buf, 0)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return os.NewSyscallError("recvfrom", err)
		}
		if sa, ok := from.(*unix.SockaddrNetlink); !ok || sa.Pid != 0 {
			continue // not from the kernel
		}
		msgs, err := syscall.ParseNetlinkMessage(c.buf[:n])
		if err != nil {
			return fmt.Errorf("read the netlink answer: %w", err)
		}
		for _, m := range msgs {
			if m.Header.Seq != c.seq || m.Header.Type != unix.NLMSG_ERROR {
				continue
			}
			if len(m.Data) < 4 {
				return errors.New("short netlink answer")
			}
			if code := int32(binary.NativeEndian.Uint32(m.Data)); code != 0 {
				return syscall.Errno(-code)
			}
			return nil
		}
	}
}

// appendAttr appends a route attribute, padded to 4 bytes.
func appendAttr(b []byte, typ uint16, data []byte) []byte {
	l := unix.SizeofRtAttr + len(data)
	var hdr [unix.SizeofRtAttr]byte
	binary.NativeEndian.PutUint16(hdr[0:], uint16(l))
	binary.NativeEndian.PutUint16(hdr[2:], typ)
	b = append(b, hdr[:]...)
	b = append(b, data...)
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	return b
}

func u32(v uint32) []byte {
	b := make([]byte, 4)
	binary.NativeEndian.PutUint32(b, v)
	return b
}
