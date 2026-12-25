// Package portfwd publishes TCP ports of a sandbox on the host. It has no
// code of a backend: the guest streams come through a Dialer, which the
// daemon implements with the OpPortForward call of the guest agent.
//
// # Mappings
//
// A Mapping forwards a host address and port to a guest port.
// Mapping.Validate gives the normal form of a mapping:
//
//   - The host address is an IP address. The default is 127.0.0.1, so a
//     published port listens on loopback only unless the user gives
//     another address. An IPv4-mapped IPv6 address becomes the IPv4
//     address. An IPv6 zone, a multicast address and an IPv6 link-local
//     address are not correct. ParseHostIP parses the address from the
//     user. localhost is always 127.0.0.1, and another host name is not
//     correct.
//   - The ports are from 1 to 65535. Registry.ReserveFree selects a free
//     host port for a mapping with the host port 0, so a mapping in the
//     Registry always has a host port.
//   - The protocol is tcp. UDP is not supported.
//
// ParseSpec parses a port spec of the user, for example "8080:3000" or
// "127.0.0.1:8080:3000/tcp", in the form
// [[HOST_IP:]HOST_PORT:]GUEST_PORT[/tcp]. An IPv6 HOST_IP is in brackets.
// With no HOST_PORT, or with 0, the daemon selects a free host port. The
// ports can be ranges, so a spec gives one or more ports. ParseHostSpec
// parses [HOST_IP:]HOST_PORT[:GUEST_PORT], for the removal of a port. The
// CLI and package envfile use them, so that a spec has the same rules
// everywhere. Their errors are of the kind ErrInvalid, and quote the spec
// with at most MaxSpec bytes.
//
// Two mappings overlap (Mapping.Overlaps) when they have the same host port
// and their host addresses overlap. 0.0.0.0 overlaps each IPv4 address. ::
// overlaps each IPv6 address and each IPv4 address, because a listener on
// :: also accepts IPv4 connections (dual stack).
//
// # Registry
//
// The daemon has one Registry. It records the mappings of all sandboxes,
// of the running ones and of the stopped ones. A host address and port
// belongs to one sandbox only: Reserve refuses a mapping that overlaps a
// mapping of another sandbox, or another mapping of the same sandbox. The
// same mapping again is not an error. Release and ReleaseAll remove
// mappings. Lookup tells the gateway that a guest connection goes to a
// published listener, so that the gateway can refuse it. This keeps the
// sandboxes apart. ReserveTransient holds a host address for a mapping
// that the daemon does not save, for example the redirect port of an
// OAuth login in a sandbox. A transient mapping never joins another
// mapping, and its release func removes it.
//
// ReserveFree selects a free host port: the number of the guest port when
// it is free, else a port from the system. The daemon stores the port, so
// a sandbox keeps it over a restart.
//
// # Forwarder
//
// The daemon makes one Forwarder for each start of a sandbox. Open binds
// the listener at once, so that the caller gets the error of the bind.
// Then the Forwarder accepts connections, and opens one guest stream
// (GuestConn) for each connection. A Forwarder can also hold a mapping
// that the daemon does not save (OpenTransient), for example the redirect
// port of a login.
//
// The Forwarder copies the data in both directions:
//
//   - When one side closes its write side, the Forwarder closes the write
//     side of the other side (CloseWrite). The other direction continues.
//   - When the guest stream aborts, the Forwarder resets the host
//     connection (SO_LINGER 0), so that the client sees an error and not
//     a normal end of the data. A failed guest dial also resets the host
//     connection. The listener stays open.
//   - When the host connection fails, the Forwarder closes the guest
//     stream, so that the guest sees the abort.
//   - Close and CloseAll reset the open connections of their mappings.
//
// # Limits
//
//   - MaxMappings (32) mappings for each sandbox, and MaxTransient (4)
//     transient mappings in addition.
//   - MaxConns (256) open connections for each sandbox. The Forwarder
//     accepts a connection over the limit and resets it at once. It
//     writes a warning at most one time in 10 seconds.
//   - DialTimeout (30 s) to open a guest stream.
//   - No idle time limit, because the connections of a development server
//     (for example a WebSocket) can stay open for a long time without
//     data. The accepted connections use TCP keepalive.
//
// # Errors
//
// An *Error has a kind, a message and a hint for the user. errors.Is finds
// the kind and the errno of a bind:
//
//   - ErrInvalid (HTTP 400): a mapping that is not correct, EADDRNOTAVAIL
//     (the host has no such address) and EAFNOSUPPORT (the host has no
//     IPv6).
//   - ErrConflict (HTTP 409): an overlap, a full limit, and EADDRINUSE
//     (another program uses the address).
//   - ErrForbidden (HTTP 403): EACCES and EPERM. The hint tells about ports
//     below 1024 and the sysctl net.ipv4.ip_unprivileged_port_start.
//
// # Data
//
// The Forwarder does not read the data of a connection. Each connection
// gives one debug log line with the host address, the guest port, the
// number of bytes in each direction, the duration and the reason of the
// end. Text from the guest, for example the error of a guest dial, goes
// through cleanText and has a length limit. No log line, error or Status
// contains data of a connection.
package portfwd
