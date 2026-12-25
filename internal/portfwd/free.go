package portfwd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"syscall"

	"github.com/itbm-labs/sandpit/internal/neterr"
)

// MinFreePort is the lowest guest port that ReserveFree tries as the host
// port. A host port below it needs privileges on most hosts, and a port
// that listens only on some hosts would be a surprise.
const MinFreePort = 1024

// freeTries is the number of ports from the system that ReserveFree tries.
// A port from the system is free at that moment, so only a mapping of a
// stopped sandbox can refuse it.
const freeTries = 32

// ListenFunc opens a TCP listener, as Options.Listen does. Nil means the
// Listen method of a zero net.ListenConfig.
type ListenFunc func(ctx context.Context, network, address string) (net.Listener, error)

// ReserveFree selects a free host port for m and records the mapping for
// the sandbox owner, as Reserve does. The host port of m must be 0. The
// other rules of Mapping.Validate apply.
//
// ReserveFree first tries the same number as the guest port, when that is
// not below 1024. When another program or another sandbox uses it, the
// system selects a port. ReserveFree binds each port before it takes it,
// and closes the listener again. So another program can take the port
// before the caller opens its listener: the caller then releases the
// mapping and calls ReserveFree again. listen opens the listeners.
//
// The errors are those of Reserve and of a bind (see Forwarder.Open).
func (r *Registry) ReserveFree(ctx context.Context, owner Owner, m Mapping, listen ListenFunc) (Mapping, error) {
	if m.HostPort != 0 {
		return Mapping{}, errInvalid("", "a free host port needs a mapping with no host port")
	}
	m.HostPort = 1
	m, err := m.Validate()
	if err != nil {
		return Mapping{}, err
	}
	// take reserves the port of ln. It returns false when a mapping of a
	// sandbox has the port.
	take := func(ln net.Listener, port uint16) (Mapping, bool, error) {
		defer ln.Close()
		m := m
		m.HostPort = port
		rec, _, err := r.Reserve(owner, m)
		switch {
		case err == nil:
			return rec, true, nil
		case errors.Is(err, errFull):
			return Mapping{}, false, err
		}
		return Mapping{}, false, nil
	}
	if m.GuestPort >= MinFreePort {
		if ln, err := bindProbe(ctx, listen, m.HostIP, m.GuestPort); err == nil {
			if rec, ok, err := take(ln, m.GuestPort); ok || err != nil {
				return rec, err
			}
		}
	}
	for range freeTries {
		ln, err := bindProbe(ctx, listen, m.HostIP, 0)
		if InUse(err) {
			continue
		}
		if err != nil {
			return Mapping{}, err
		}
		ta, ok := ln.Addr().(*net.TCPAddr)
		if !ok || ta.Port == 0 {
			ln.Close()
			return Mapping{}, fmt.Errorf("the system gave no host port on %s", m.HostIP)
		}
		port := uint16(ta.Port)
		if rec, ok, err := take(ln, port); ok || err != nil {
			return rec, err
		}
	}
	return Mapping{}, errConflict("Give a host port, for example 8080:3000.", "the daemon found no free host port on %s", m.HostIP)
}

// CheckFree binds the host address of m and closes the listener again. The
// error tells why a listener on the address cannot open now, as the error
// of Forwarder.Open does. listen opens the listener.
func CheckFree(ctx context.Context, m Mapping, listen ListenFunc) error {
	m, err := m.Validate()
	if err != nil {
		return err
	}
	ln, err := bindProbe(ctx, listen, m.HostIP, m.HostPort)
	if err != nil {
		return err
	}
	return ln.Close()
}

// probeWildcard is wildcardInUse. Tests replace it.
var probeWildcard = wildcardInUse

// bindProbe opens a listener on ip and port. Port 0 is a port from the
// system.
//
// On macOS and Windows, the bind of a port on one address succeeds also when
// another program listens on that port on all addresses. The new listener
// then takes the connections to that address from the other program. So
// bindProbe also looks for a listener on all addresses (wildcardInUse).
func bindProbe(ctx context.Context, listen ListenFunc, ip netip.Addr, port uint16) (net.Listener, error) {
	addr := netip.AddrPortFrom(ip, port)
	if port != 0 {
		if err := checkWildcard(addr); err != nil {
			return nil, err
		}
	}
	if listen == nil {
		var lc net.ListenConfig
		listen = lc.Listen
	}
	ln, err := listen(ctx, listenNetwork(ip), addr.String())
	if err != nil {
		return nil, listenError(addr, err)
	}
	if ta, ok := ln.Addr().(*net.TCPAddr); port == 0 && ok {
		if err := checkWildcard(netip.AddrPortFrom(ip, uint16(ta.Port))); err != nil {
			ln.Close()
			return nil, err
		}
	}
	return ln, nil
}

// checkWildcard returns the error of a port in use when another program
// listens on the port of addr on all addresses.
func checkWildcard(addr netip.AddrPort) error {
	if addr.Addr().IsUnspecified() || !probeWildcard(addr.Addr().Is4(), addr.Port()) {
		return nil
	}
	return listenError(addr, syscall.EADDRINUSE)
}

// InUse tells if err is the error of a bind of an address that another
// program uses.
func InUse(err error) bool { return neterr.Is(err, syscall.EADDRINUSE) }
