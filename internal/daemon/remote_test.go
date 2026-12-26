package daemon

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/remotetls"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/server"
	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// TestReservedPort checks the addresses that the gateway refuses for the
// TLS listener: with the listener on all addresses, the loopback
// addresses, the unspecified address and each interface address; with
// the listener on one address, only that address.
func TestReservedPort(t *testing.T) {
	ifaces := func() ([]net.Addr, error) {
		return []net.Addr{
			&net.IPNet{IP: net.ParseIP("10.1.2.3"), Mask: net.CIDRMask(24, 32)},
			&net.IPNet{IP: net.ParseIP("fe80::1"), Mask: net.CIDRMask(64, 128)},
			&net.IPAddr{IP: net.ParseIP("192.0.2.7")},
		}, nil
	}
	broken := func() ([]net.Addr, error) { return nil, errors.New("no interfaces") }
	type check struct {
		addr string
		want bool
	}
	cases := []struct {
		name   string
		listen string
		ifaces func() ([]net.Addr, error)
		checks []check
	}{
		{"all", "0.0.0.0:7443", ifaces, []check{
			{"127.0.0.1:7443", true}, {"127.5.5.5:7443", true}, {"[::1]:7443", true},
			{"0.0.0.0:7443", true}, {"[::]:7443", true},
			{"10.1.2.3:7443", true}, {"[::ffff:10.1.2.3]:7443", true}, {"[fe80::1]:7443", true}, {"192.0.2.7:7443", true},
			{"10.1.2.4:7443", false}, {"8.8.8.8:7443", false},
			{"127.0.0.1:7444", false}, {"10.1.2.3:443", false},
		}},
		{"empty host", ":7443", ifaces, []check{{"127.0.0.1:7443", true}, {"10.1.2.3:7443", true}, {"8.8.8.8:7443", false}}},
		{"all IPv6", "[::]:7443", ifaces, []check{{"127.0.0.1:7443", true}, {"10.1.2.3:7443", true}}},
		{"no interfaces", "0.0.0.0:7443", broken, []check{{"8.8.8.8:7443", true}, {"8.8.8.8:7444", false}}},
		{"loopback", "127.0.0.1:7443", ifaces, []check{
			{"127.0.0.1:7443", true}, {"127.0.0.2:7443", false}, {"10.1.2.3:7443", false}, {"[::1]:7443", false},
		}},
		{"one address", "10.1.2.3:7443", ifaces, []check{
			{"10.1.2.3:7443", true}, {"[::ffff:10.1.2.3]:7443", true}, {"127.0.0.1:7443", false}, {"192.0.2.7:7443", false},
		}},
		// A name gives all addresses until the listener has its address.
		{"name", "localhost:7443", ifaces, []check{{"127.0.0.1:7443", true}, {"10.1.2.3:7443", true}, {"8.8.8.8:7443", false}}},
		{"port 0", "127.0.0.1:0", ifaces, []check{{"127.0.0.1:0", false}, {"127.0.0.1:7443", false}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &remote{listen: tc.listen, interfaceAddrs: tc.ifaces}
			r.res.Store(reservationFor(tc.listen))
			for _, c := range tc.checks {
				ap := netip.MustParseAddrPort(c.addr)
				if got := r.reserved(ap.Addr(), ap.Port()); got != c.want {
					t.Errorf("reserved(%s) = %v, want %v", c.addr, got, c.want)
				}
			}
		})
	}
	// A sandbox cannot publish a port on all addresses when the listener has
	// one of them.
	one := &remote{}
	one.res.Store(reservationFor("10.1.2.3:7443"))
	for addr, want := range map[string]bool{
		"0.0.0.0:7443": true, "[::]:7443": true, "10.1.2.3:7443": true, "127.0.0.1:7443": false, "0.0.0.0:7444": false,
	} {
		ap := netip.MustParseAddrPort(addr)
		if got := one.reservedHostAddr(ap.Addr(), ap.Port()); got != want {
			t.Errorf("reservedHostAddr(%s) = %v, want %v", addr, got, want)
		}
	}
	// With no TLS listener, nothing is reserved.
	r := &remote{}
	if r.reservedHostAddr(netip.MustParseAddr("0.0.0.0"), 7443) {
		t.Error("a host address is reserved with no TLS listener")
	}
	if r.reserved(netip.MustParseAddr("127.0.0.1"), 7443) {
		t.Error("reserved with no TLS listener")
	}
	if r.reserved(netip.Addr{}, 7443) {
		t.Error("reserved for no address")
	}
}

// TestReservedPortHTTP checks the addresses that the gateway refuses for the
// HTTP listener: each loopback address and the unspecified address, together
// with the addresses of the TLS listener. The port stays reserved when the
// listener does not run.
func TestReservedPortHTTP(t *testing.T) {
	for _, listen := range []string{"127.0.0.1:7780", "[::1]:7780"} {
		var s config.Settings
		s.Remote.HTTP.Listen = listen
		r := newRemote(s, testPaths(t), secrets.NewMemory(), slog.New(slog.DiscardHandler))
		for addr, want := range map[string]bool{
			"127.0.0.1:7780": true, "127.5.5.5:7780": true, "[::1]:7780": true, "[::ffff:127.0.0.1]:7780": true,
			"0.0.0.0:7780": true, "[::]:7780": true,
			"10.1.2.3:7780": false, "8.8.8.8:7780": false, "127.0.0.1:7781": false, "127.0.0.1:0": false, "127.0.0.1:7443": false,
		} {
			ap := netip.MustParseAddrPort(addr)
			if got := r.reserved(ap.Addr(), ap.Port()); got != want {
				t.Errorf("listen %s: reserved(%s) = %v, want %v", listen, addr, got, want)
			}
		}
		if r.reserved(netip.Addr{}, 7780) {
			t.Error("reserved for no address")
		}
		// The TLS listener on another port is reserved too.
		r.res.Store(reservationFor("127.0.0.1:7443"))
		if !r.reserved(netip.MustParseAddr("127.0.0.1"), 7443) || !r.reserved(netip.MustParseAddr("127.0.0.1"), 7780) {
			t.Error("the gateway does not refuse both listeners")
		}
	}
}

// TestHTTPListener checks the HTTP listener and its state, and that it never
// listens on an address that other computers can reach.
func TestHTTPListener(t *testing.T) {
	r := &remote{log: slog.New(slog.DiscardHandler), http: "127.0.0.1:0"}
	if st := r.RemoteState(); st.HTTP || st.HTTPListen != "" {
		t.Fatalf("state before the listen %+v", st)
	}
	ls := r.listeners()
	if len(ls) != 1 || ls[0].transport != server.TransportHTTP || ls[0].tls {
		t.Fatalf("listeners %+v", ls)
	}
	st := r.RemoteState()
	ap, err := netip.ParseAddrPort(st.HTTPListen)
	if err != nil || !st.HTTP || ap.Port() == 0 || !ap.Addr().IsLoopback() || st.TLS || st.SSH {
		t.Fatalf("state %+v", st)
	}
	if !r.reserved(ap.Addr(), ap.Port()) {
		t.Error("the gateway does not refuse the real port of the listener")
	}
	if err := ls[0].ln.Close(); err != nil {
		t.Fatal(err)
	}
	if st := r.RemoteState(); st.HTTP || st.HTTPListen != "" {
		t.Errorf("state after the close %+v", st)
	}
	if !r.reserved(ap.Addr(), ap.Port()) {
		t.Error("the port is not reserved after the close")
	}

	// The settings refuse such an address already.
	open := &remote{log: slog.New(slog.DiscardHandler), http: "0.0.0.0:0"}
	if ls := open.listeners(); len(ls) != 0 || open.RemoteState().HTTP {
		t.Errorf("the HTTP listener is open to other computers: %+v", ls)
	}
}

// newTestRemote returns the remote access of a daemon with a TLS
// listener on a free port of 127.0.0.1, and the store of its keys.
func newTestRemote(t *testing.T, tlsSettings config.RemoteTLS) (*remote, secrets.Store, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "remote-tls")
	store := secrets.NewMemory()
	if tlsSettings.Listen == "" {
		tlsSettings.Listen = "127.0.0.1:0"
	}
	if tlsSettings.Names == nil {
		tlsSettings.Names = []string{"localhost", "127.0.0.1"}
	}
	m, err := remotetls.New(remotetls.Options{Store: store, Dir: dir, Settings: tlsSettings})
	if err != nil {
		t.Fatal(err)
	}
	r := &remote{log: slog.New(slog.DiscardHandler), listen: tlsSettings.Listen, tls: m}
	r.res.Store(reservationFor(r.listen))
	return r, store, dir
}

// serveTLS serves h on the TLS listener of r until the test ends.
func serveTLS(t *testing.T, r *remote, h http.Handler) {
	t.Helper()
	ln, err := r.listenTLS()
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          slog.NewLogLogger(slog.DiscardHandler, slog.LevelDebug),
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
}

// testBundle makes a client bundle of r for a new token.
func testBundle(t *testing.T, r *remote, name string) *api.TLSClientBundle {
	t.Helper()
	ts, err := tokens.Open("", nil)
	if err != nil {
		t.Fatal(err)
	}
	tok, value, err := ts.Create(tokens.CreateOptions{Name: name, Scope: tokens.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	c, err := r.IssueTLSClient(name, tok.ID, tok.ExpiresAt)
	if err != nil {
		t.Fatal(err)
	}
	return &api.TLSClientBundle{
		Format:   api.TLSClientBundleFormatV1,
		Name:     name,
		Host:     r.RemoteState().Host,
		CaPem:    string(c.CAPEM),
		CertPem:  string(c.CertPEM),
		KeyPem:   string(c.KeyPEM),
		NotAfter: c.NotAfter,
		Token:    api.TokenCreated{Token: api.Token{Id: tok.ID, Name: name, Scope: api.TokenScopeRead, CreatedAt: tok.CreatedAt}, Value: value},
	}
}

// bundleConfig returns the client TLS configuration of a bundle with the
// server name of its host.
func bundleConfig(t *testing.T, b *api.TLSClientBundle) *tls.Config {
	t.Helper()
	cfg, err := client.TLSBundleConfig(b)
	if err != nil {
		t.Fatal(err)
	}
	host, _, err := net.SplitHostPort(strings.TrimPrefix(b.Host, "tcp://"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ServerName = host
	return cfg
}

// TestTLSListener checks the TLS listener and its state: a client with the
// bundle connects, a client with no certificate does not, the gateway
// refuses the real address, and the folder of the certificates holds no
// private key.
func TestTLSListener(t *testing.T) {
	r, store, dir := newTestRemote(t, config.RemoteTLS{})
	if st := r.RemoteState(); st.TLS {
		t.Fatalf("state before the listen %+v", st)
	}
	serveTLS(t, r, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.WriteString(w, "ok "+req.TLS.PeerCertificates[0].Subject.CommonName)
	}))
	st := r.RemoteState()
	addr := netip.MustParseAddrPort(st.Listen)
	if !st.TLS || addr.Addr().String() != "127.0.0.1" || addr.Port() == 0 || st.SSH ||
		st.Host != "tcp://localhost:"+strconv.Itoa(int(addr.Port())) ||
		len(st.ClientCASHA256) != 64 || len(st.ServerSHA256) != 64 || !st.CanIssue || st.Custom || st.ServerNotAfter.Before(time.Now().Add(300*24*time.Hour)) {
		t.Fatalf("state %+v", st)
	}
	// The gateway refuses the real address, and only it.
	if !r.reserved(addr.Addr(), addr.Port()) || r.reserved(netip.MustParseAddr("127.0.0.2"), addr.Port()) ||
		r.reserved(addr.Addr(), addr.Port()+1) {
		t.Error("reserved does not follow the real address of the listener")
	}

	b := testBundle(t, r, "laptop")
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.ParseTLSBundle(data); err != nil {
		t.Fatalf("ParseTLSBundle: %v", err)
	}
	cfg := bundleConfig(t, b)
	hc := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: cfg}}
	resp, err := hc.Get("https://" + st.Listen + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "ok laptop" {
		t.Errorf("body %q", body)
	}

	// No client certificate: the handshake fails at the first read.
	noCert := cfg.Clone()
	noCert.Certificates = nil
	hc2 := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: noCert}}
	if resp, err := hc2.Get("https://" + st.Listen + "/"); err == nil {
		resp.Body.Close()
		t.Fatal("a client with no certificate got an answer")
	}
	// TLS 1.2 is refused.
	old := cfg.Clone()
	old.MinVersion, old.MaxVersion = tls.VersionTLS12, tls.VersionTLS12
	if c, err := tls.Dial("tcp", st.Listen, old); err == nil {
		c.Close()
		t.Fatal("TLS 1.2 handshake worked")
	}

	// The folder has only certificates. The keys are in the store.
	checkNoPrivateKeys(t, dir)
	for _, name := range []string{remotetls.CAKeyName, remotetls.ServerKeyName} {
		if _, err := store.Get(secrets.ScopeSystem, name); err != nil {
			t.Errorf("key %s is not in the store: %v", name, err)
		}
	}

	// With no TLS manager, the daemon issues nothing.
	if _, err := (&remote{}).IssueTLSClient("x", tokensTestID, time.Time{}); err == nil {
		t.Error("IssueTLSClient with no TLS listener")
	}
}

// tokensTestID is a valid token ID.
const tokensTestID = "abcdefghijklmnop"

// checkNoPrivateKeys fails when a file in dir has a private key.
func checkNoPrivateKeys(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("the folder of the certificates is empty")
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "PRIVATE KEY") {
			t.Errorf("%s has a private key", e.Name())
		}
		if e.Name() != remotetls.CAFile && e.Name() != remotetls.ServerFile {
			t.Errorf("unexpected file %s in the folder of the certificates", e.Name())
		}
	}
}

// TestTLSListenerLimit checks the connection limit of the TLS listener:
// with maxTLSConns open connections, a new client waits until one of them
// closes.
func TestTLSListenerLimit(t *testing.T) {
	r, _, _ := newTestRemote(t, config.RemoteTLS{})
	serveTLS(t, r, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
	st := r.RemoteState()
	cfg := bundleConfig(t, testBundle(t, r, "laptop"))

	get := func(timeout time.Duration) error {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		tr := &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true}
		defer tr.CloseIdleConnections()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+st.Listen+"/", nil)
		resp, err := (&http.Client{Transport: tr}).Do(req)
		if err != nil {
			return err
		}
		resp.Body.Close()
		return nil
	}
	if err := get(10 * time.Second); err != nil {
		t.Fatalf("first request: %v", err)
	}

	// Fill the listener with connections that send nothing. The server
	// waits for their handshakes for up to 10 s.
	var held []net.Conn
	for range maxTLSConns {
		c, err := net.Dial("tcp", st.Listen)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, c)
	}
	t.Cleanup(func() {
		for _, c := range held {
			c.Close()
		}
	})
	// The server accepts the connections in their order, so the held ones
	// have their places before this request.
	if err := get(1500 * time.Millisecond); err == nil {
		t.Fatalf("a request got an answer with %d open connections", maxTLSConns)
	}
	held[0].Close()
	if err := get(5 * time.Second); err != nil {
		t.Fatalf("request after a connection closed: %v", err)
	}
}

// TestTLSListenerOwnClientCA checks the state with your own client CA:
// the daemon cannot make client certificates.
func TestTLSListenerOwnClientCA(t *testing.T) {
	caFile := filepath.Join(t.TempDir(), "client-ca.pem")
	if err := os.WriteFile(caFile, testCertPEM(t), 0o600); err != nil {
		t.Fatal(err)
	}
	r, _, _ := newTestRemote(t, config.RemoteTLS{ClientCAFile: caFile})
	serveTLS(t, r, http.NotFoundHandler())
	st := r.RemoteState()
	if !st.TLS || st.CanIssue || !st.Custom {
		t.Fatalf("state %+v", st)
	}
	_, err := r.IssueTLSClient("laptop", tokensTestID, time.Time{})
	if !errors.Is(err, remotetls.ErrOwnClientCA) {
		t.Fatalf("IssueTLSClient: %v, want ErrOwnClientCA", err)
	}
}

// TestNewRemoteBadFiles checks that certificate files that do not load
// leave the TLS listener off, and that the gateway still refuses the
// listen port.
func TestNewRemoteBadFiles(t *testing.T) {
	p := testPaths(t)
	s := config.Defaults()
	off := false
	s.Remote.SSH = &off
	s.Remote.TLS = config.RemoteTLS{
		Listen:   "127.0.0.1:7443",
		CertFile: filepath.Join(t.TempDir(), "missing.pem"),
		KeyFile:  filepath.Join(t.TempDir(), "missing-key.pem"),
	}
	var logBuf strings.Builder
	r := newRemote(s, p, secrets.NewMemory(), slog.New(slog.NewTextHandler(&logBuf, nil)))
	if r.tls != nil {
		t.Fatal("the TLS manager started with missing files")
	}
	if ls := r.listeners(); len(ls) != 0 {
		for _, l := range ls {
			l.ln.Close()
		}
		t.Fatalf("listeners %+v, want none", ls)
	}
	if !strings.Contains(logBuf.String(), "the TLS listener does not start") {
		t.Errorf("log %q", logBuf.String())
	}
	if st := r.RemoteState(); st.TLS {
		t.Errorf("state %+v", st)
	}
	if !r.reserved(netip.MustParseAddr("127.0.0.1"), 7443) {
		t.Error("the gateway does not refuse the listen port")
	}
}

// TestTLSErrorLog checks that failed handshakes go to the debug level and
// other server errors to the warn level.
func TestTLSErrorLog(t *testing.T) {
	var buf strings.Builder
	l := tlsErrorLog(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	l.Printf("http: TLS handshake error from 192.0.2.1:5000: tls: client didn't provide a certificate")
	l.Printf("http: panic serving 192.0.2.1:5000: boom")
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"level":"DEBUG"`) || !strings.Contains(lines[1], `"level":"WARN"`) {
		t.Fatalf("log %q", buf.String())
	}
}
