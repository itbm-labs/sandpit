package daemon

import (
	"bytes"
	"crypto/tls"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"log/slog"
	"net"
	"net/netip"
	"strconv"
	"sync/atomic"
	"time"

	"golang.org/x/net/netutil"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/peercred"
	"github.com/itbm-labs/sandpit/internal/remotetls"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/server"
)

// The remote access of the daemon: the remote socket for SSH, the TLS
// listener with client certificates and the HTTP listener on a loopback
// address. The daemon reads remote.ssh, remote.tls and remote.http only at
// its start (restartKeys).
//
// The remote socket (paths.Paths.RemoteSocket) exists when remote.ssh is
// on, which is the default. It has mode 0600 and the same peer check as
// the API socket. Over SSH, sshd starts "sandpit system dial-stdio" as the
// user of the daemon, and that command connects to the remote socket.
// Each request on it needs an API token (server.TransportSSH).
//
// The TLS listener runs when remote.tls.listen is set. It accepts only
// TLS 1.3 and a client certificate that the client CA signed. Each request
// on it also needs an API token (server.TransportTLS). It has at most
// maxTLSConns open connections. The remotetls package keeps the
// certificates and the private keys.
//
// The HTTP listener runs when remote.http.listen is set. The settings
// accept only a loopback address, because the listener has no encryption. A
// tunnel or a reverse proxy on the same computer brings the requests of
// other computers to it. Each program on the computer, also of another
// user, can connect to it, so each request needs an API token
// (server.TransportHTTP). It has at most maxHTTPConns open connections.
//
// The gateway refuses each connection from a sandbox to the TLS listener
// and to the HTTP listener (reserved, policy.RuleDaemonAPI). With the TLS
// listener on all addresses, it refuses the port on the loopback addresses,
// on the unspecified address and on each address of a host interface. With
// the TLS listener on one address, it refuses only that address. It refuses
// the port of the HTTP listener on each loopback address and on the
// unspecified address, which also leads to this computer.
//
// A remote part that does not start does not stop the daemon: the log
// tells why at the error level, and the local socket works. The API then
// shows that part as off.

// maxTLSConns is the largest number of open connections of the TLS
// listener. The listener waits with each new connection until another
// connection closes.
const maxTLSConns = 64

// maxHTTPConns is the largest number of open connections of the HTTP
// listener. It is higher than maxTLSConns, because all clients can come
// through one tunnel, which keeps idle connections open. The limit protects
// the file descriptors of the daemon from other programs on the computer.
const maxHTTPConns = 256

// remote is the remote access of the daemon. It implements
// server.RemoteAccess.
type remote struct {
	log *slog.Logger
	// ssh is remote.ssh at the start, and socket is the remote socket.
	ssh    bool
	socket string
	// listen is remote.tls.listen at the start, or "".
	listen string
	// tls makes the certificates of the TLS listener. It is nil when
	// remote.tls.listen is empty, or when the certificates do not load.
	tls *remotetls.Manager

	// socketUp is true while the remote socket listens. socketMade is
	// true when the daemon made the remote socket; only serve reads it.
	socketUp   atomic.Bool
	socketMade bool
	// bound is the address of the TLS listener while it listens.
	bound atomic.Pointer[netip.AddrPort]
	// res is the address that the gateway refuses, or nil.
	res atomic.Pointer[reservedAddr]
	// http is remote.http.listen at the start, or "".
	http string
	// httpBound is the address of the HTTP listener while it listens.
	httpBound atomic.Pointer[netip.AddrPort]
	// httpPort is the port of the HTTP listener that the gateway refuses,
	// or 0. It stays when the listener does not start, because the settings
	// reserve the port for the daemon.
	httpPort atomic.Uint32
	// interfaceAddrs returns the addresses of the host interfaces. Nil
	// means net.InterfaceAddrs. Tests replace it.
	interfaceAddrs func() ([]net.Addr, error)
}

// reservedAddr is the address of the TLS listener for the gateway.
type reservedAddr struct {
	port uint16
	// all is true when the listener is on all addresses of the host, or
	// when the daemon does not know the address yet.
	all bool
	// ip is the one address of the listener when all is false.
	ip netip.Addr
}

var _ server.RemoteAccess = (*remote)(nil)

// newRemote reads the remote settings. With remote.tls.listen set, it
// loads or makes the certificates of the TLS listener. The private keys
// are in store. When the certificates do not load, it logs the error and
// the TLS listener stays off. The gateway refuses the listen port also
// then, because the settings reserve it for the daemon.
func newRemote(s config.Settings, p paths.Paths, store secrets.Store, log *slog.Logger) *remote {
	r := &remote{
		log:    log,
		ssh:    s.RemoteSSHEnabled(),
		socket: p.RemoteSocket(),
		listen: s.Remote.TLS.Listen,
		http:   s.Remote.HTTP.Listen,
	}
	if ap, err := netip.ParseAddrPort(r.http); err == nil {
		r.httpPort.Store(uint32(ap.Port()))
	}
	if r.listen == "" {
		return r
	}
	r.res.Store(reservationFor(r.listen))
	m, err := remotetls.New(remotetls.Options{
		Store:    store,
		Dir:      p.RemoteTLSDir(),
		Settings: s.Remote.TLS,
		Logger:   log,
	})
	if err != nil {
		log.Error("the TLS listener does not start: its certificates do not load; fix the remote.tls settings or the files, then restart the daemon",
			"listen", r.listen, "error", err)
		return r
	}
	r.tls = m
	return r
}

// reservationFor returns the address that the gateway refuses for the
// listen address of the settings, before the listener starts. A host name
// gives all addresses until the listener has its real address. Port 0
// gives nil: the real port is not known yet.
func reservationFor(listen string) *reservedAddr {
	host, portText, err := net.SplitHostPort(listen)
	if err != nil {
		return nil
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil || port == 0 {
		return nil
	}
	res := &reservedAddr{port: uint16(port), all: true}
	if ip, err := netip.ParseAddr(host); err == nil && !ip.IsUnspecified() {
		res.all, res.ip = false, ip.WithZone("").Unmap()
	}
	return res
}

// reserved tells if a connection to ip and port goes to the TLS listener or
// to the HTTP listener of the daemon. It is the ReservedPort function of the
// gateway. When the host interfaces cannot be read, it refuses the port of a
// TLS listener on all addresses for each address.
func (r *remote) reserved(ip netip.Addr, port uint16) bool {
	if !ip.IsValid() || port == 0 {
		return false
	}
	ip = ip.WithZone("").Unmap()
	if uint32(port) == r.httpPort.Load() && (ip.IsLoopback() || ip.IsUnspecified()) {
		return true
	}
	res := r.res.Load()
	if res == nil || port != res.port {
		return false
	}
	if !res.all {
		return ip == res.ip
	}
	if ip.IsLoopback() || ip.IsUnspecified() {
		return true
	}
	list := r.interfaceAddrs
	if list == nil {
		list = net.InterfaceAddrs
	}
	addrs, err := list()
	if err != nil {
		return true
	}
	for _, a := range addrs {
		var raw net.IP
		switch v := a.(type) {
		case *net.IPNet:
			raw = v.IP
		case *net.IPAddr:
			raw = v.IP
		default:
			continue
		}
		if x, ok := netip.AddrFromSlice(raw); ok && x.Unmap() == ip {
			return true
		}
	}
	return false
}

// reservedHostAddr tells if a sandbox cannot publish a port on ip and port,
// because the TLS listener or the HTTP listener of the daemon has the address.
// It is reserved, but an unspecified ip also covers a TLS listener on one
// address.
func (r *remote) reservedHostAddr(ip netip.Addr, port uint16) bool {
	if res := r.res.Load(); res != nil && port == res.port && ip.IsUnspecified() {
		return true
	}
	return r.reserved(ip, port)
}

// apiListener is a listener of the API with the transport of its
// connections.
type apiListener struct {
	ln        net.Listener
	transport string
	// tls is true for the TLS listener. Its server uses tlsErrorLog.
	tls bool
}

// tlsErrorLog returns the error log of the server of the TLS listener.
// Other computers can cause many failed handshakes, for example with a
// port scan or with no client certificate. These go to the log at the
// debug level. The other errors go to the log at the warn level.
func tlsErrorLog(h slog.Handler) *log.Logger {
	debug := slog.NewLogLogger(h, slog.LevelDebug)
	warn := slog.NewLogLogger(h, slog.LevelWarn)
	return log.New(writerFunc(func(p []byte) (int, error) {
		if bytes.Contains(p, []byte("TLS handshake error")) {
			debug.Print(string(p))
		} else {
			warn.Print(string(p))
		}
		return len(p), nil
	}), "", 0)
}

// writerFunc is an io.Writer from a function.
type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// listeners starts the remote socket, the TLS listener and the HTTP
// listener, as the settings tell. A listener that does not start is not in the result; the
// log tells why.
func (r *remote) listeners() []apiListener {
	var out []apiListener
	if r.ssh {
		if ln, err := r.listenSocket(); err != nil {
			r.log.Error("the remote socket does not start; SSH access to the daemon does not work until a restart",
				"socket", r.socket, "error", err)
		} else {
			out = append(out, apiListener{ln: ln, transport: server.TransportSSH})
		}
	}
	if r.tls != nil {
		if ln, err := r.listenTLS(); err != nil {
			r.log.Error("the TLS listener does not start; TLS access to the daemon does not work until a restart",
				"listen", r.listen, "error", err)
		} else {
			out = append(out, apiListener{ln: ln, transport: server.TransportTLS, tls: true})
		}
	}
	if r.http != "" {
		if ln, err := r.listenHTTP(); err != nil {
			r.log.Error("the HTTP listener does not start; HTTP access to the daemon does not work until a restart",
				"listen", r.http, "error", err)
		} else {
			out = append(out, apiListener{ln: ln, transport: server.TransportHTTP})
		}
	}
	return out
}

// listenSocket makes the remote socket with mode 0600 and the peer check.
func (r *remote) listenSocket() (net.Listener, error) {
	ln, err := listenRemote(r.socket, r.log)
	if err != nil {
		return nil, err
	}
	r.socketMade = true
	r.socketUp.Store(true)
	r.log.Info("the remote socket listens", "socket", r.socket)
	return &peercred.Listener{Listener: &upListener{Listener: ln, up: &r.socketUp}, OnReject: func(err error) {
		r.log.Warn("refused a connection on the remote socket: the peer is not this user with full access", "error", err)
	}}, nil
}

// listenTLS starts the TLS listener with the connection limit.
func (r *remote) listenTLS() (net.Listener, error) {
	ln, err := net.Listen("tcp", r.listen)
	if err != nil {
		return nil, err
	}
	addr, err := netip.ParseAddrPort(ln.Addr().String())
	if err != nil {
		ln.Close()
		return nil, fmt.Errorf("read the address of the listener: %w", err)
	}
	addr = netip.AddrPortFrom(addr.Addr().WithZone("").Unmap(), addr.Port())
	res := &reservedAddr{port: addr.Port(), all: addr.Addr().IsUnspecified()}
	if !res.all {
		res.ip = addr.Addr()
	}
	r.res.Store(res)
	r.bound.Store(&addr)
	info := r.tls.Info()
	r.log.Info("the TLS listener listens", "address", addr.String(), "names", info.Names,
		"client_ca_sha256", info.ClientCASHA256, "server_not_after", info.ServerNotAfter.UTC().Format(time.RFC3339))
	limited := netutil.LimitListener(ln, maxTLSConns)
	return tls.NewListener(&boundListener{Listener: limited, bound: &r.bound}, r.tls.ServerConfig()), nil
}

// listenHTTP starts the HTTP listener with the connection limit. It checks
// the real address again: the listener has no encryption, so it must never be
// open to other computers.
func (r *remote) listenHTTP() (net.Listener, error) {
	ln, err := net.Listen("tcp", r.http)
	if err != nil {
		return nil, err
	}
	addr, err := netip.ParseAddrPort(ln.Addr().String())
	if err != nil {
		ln.Close()
		return nil, fmt.Errorf("read the address of the listener: %w", err)
	}
	if !addr.Addr().IsLoopback() {
		ln.Close()
		return nil, fmt.Errorf("%s is not a loopback address", addr)
	}
	r.httpPort.Store(uint32(addr.Port()))
	r.httpBound.Store(&addr)
	r.log.Info("the HTTP listener listens", "address", addr.String())
	return &boundListener{Listener: netutil.LimitListener(ln, maxHTTPConns), bound: &r.httpBound}, nil
}

// upListener sets up to false when the listener closes.
type upListener struct {
	net.Listener
	up *atomic.Bool
}

func (l *upListener) Close() error {
	l.up.Store(false)
	return l.Listener.Close()
}

// boundListener clears the address of the TLS listener or of the HTTP
// listener when it closes.
// The gateway keeps refusing the port.
type boundListener struct {
	net.Listener
	bound *atomic.Pointer[netip.AddrPort]
}

func (l *boundListener) Close() error {
	l.bound.Store(nil)
	return l.Listener.Close()
}

// close removes the remote socket file, if the daemon made it and it is
// left. A Unix listener removes its file when it closes, so this is only
// a second check. A file that the daemon did not make stays.
func (r *remote) close() {
	if !r.socketMade {
		return
	}
	if err := removeSocket(r.socket); err != nil && !errors.Is(err, fs.ErrNotExist) {
		r.log.Warn("remove the remote socket", "socket", r.socket, "error", err)
	}
}

// RemoteState implements server.RemoteAccess.
func (r *remote) RemoteState() server.RemoteState {
	st := server.RemoteState{SSH: r.socketUp.Load()}
	if st.SSH {
		st.Socket = r.socket
	}
	if a := r.httpBound.Load(); a != nil {
		st.HTTP, st.HTTPListen = true, a.String()
	}
	addr := r.bound.Load()
	if r.tls == nil || addr == nil {
		return st
	}
	info := r.tls.Info()
	st.TLS = true
	st.Listen = addr.String()
	st.Host = "tcp://" + net.JoinHostPort(r.tls.HostName(), strconv.Itoa(int(addr.Port())))
	st.Names = info.Names
	st.ClientCASHA256 = info.ClientCASHA256
	st.ServerNotAfter = info.ServerNotAfter
	st.ServerSHA256 = info.ServerSHA256
	st.Custom = info.Custom
	st.CanIssue = info.CanIssue
	return st
}

// IssueTLSClient implements server.RemoteAccess. The result has the
// private key of the certificate: the daemon does not keep it.
func (r *remote) IssueTLSClient(name, tokenID string, notAfter time.Time) (server.TLSClientCert, error) {
	if r.tls == nil || r.bound.Load() == nil {
		return server.TLSClientCert{}, errors.New("the TLS listener is off")
	}
	c, err := r.tls.IssueClient(name, tokenID, notAfter)
	if err != nil {
		return server.TLSClientCert{}, err
	}
	return server.TLSClientCert{CAPEM: r.tls.CAPEM(), CertPEM: c.CertPEM, KeyPEM: c.KeyPEM, NotAfter: c.NotAfter}, nil
}
