package client

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// testCA is a CA for the TLS tests.
type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  string
}

var serialSeq int64

func newTestCA(t testing.TB) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serialSeq++
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(serialSeq),
		Subject:               pkix.Name{CommonName: "Sandpit test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &testCA{cert: cert, key: key, pem: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))}
}

// issue makes a certificate. A server certificate is for 127.0.0.1 and
// localhost; a client certificate has the URI SAN sandpit:token:<tokenID>
// when tokenID is set.
func (ca *testCA) issue(t testing.TB, server bool, tokenID string, notAfter time.Time) (certPEM, keyPEM string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serialSeq++
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serialSeq),
		Subject:      pkix.Name{CommonName: "test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	if server {
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		tmpl.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
		tmpl.DNSNames = []string{"localhost"}
	} else {
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
		if tokenID != "" {
			u, _ := url.Parse(tokenURIPrefix + tokenID)
			tmpl.URIs = []*url.URL{u}
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}))
}

// tlsListener is a TLS listener in front of the socket of a fake daemon, as
// the TLS listener of the daemon. It asks for a client certificate from ca.
func tlsListener(t *testing.T, ca *testCA, srv *clienttest.Server, maxVersion uint16) string {
	t.Helper()
	certPEM, keyPEM := ca.issue(t, true, "", time.Now().Add(time.Hour))
	cert, err := tls.X509KeyPair([]byte(certPEM), []byte(keyPEM))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca.cert)
	cfg := &tls.Config{
		Certificates: []tls.Certificate{cert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    pool,
		MaxVersion:   maxVersion,
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				if err := c.(*tls.Conn).Handshake(); err != nil {
					return
				}
				d, err := net.Dial("unix", srv.Socket)
				if err != nil {
					return
				}
				defer d.Close()
				go func() {
					_, _ = io.Copy(d, c)
					_ = d.(*net.UnixConn).CloseWrite()
				}()
				_, _ = io.Copy(c, d)
			}()
		}
	}()
	return "tcp://" + ln.Addr().String()
}

// testBundle returns a bundle for host, with a client certificate of ca.
func testBundle(t testing.TB, ca *testCA, host string) api.TLSClientBundle {
	t.Helper()
	notAfter := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	certPEM, keyPEM := ca.issue(t, false, "abcdefghijklmnop", notAfter)
	return api.TLSClientBundle{
		Format:   api.TLSClientBundleFormatV1,
		Name:     "laptop",
		Host:     host,
		CaPem:    ca.pem,
		CertPem:  certPEM,
		KeyPem:   keyPEM,
		NotAfter: notAfter,
		Token: api.TokenCreated{
			Token: api.Token{Id: "abcdefghijklmnop", Name: "laptop", Scope: api.TokenScopeRun, CreatedAt: time.Now().UTC()},
			Value: testToken,
		},
	}
}

func writeBundle(t *testing.T, b any, mode os.FileMode) string {
	t.Helper()
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "bundle.json")
	if err := os.WriteFile(p, data, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

// The TLS transport carries the API calls, the event stream and the attach
// WebSocket (wss://), each with the token of the bundle.
func TestTLSTransport(t *testing.T) {
	ca := newTestCA(t)
	srv := clienttest.New(t)
	host := tlsListener(t, ca, srv, 0)
	path := writeBundle(t, testBundle(t, ca, host), 0o600)
	c, err := New(host, WithTLSBundle(path))
	if err != nil {
		t.Fatal(err)
	}
	addr := strings.TrimPrefix(host, "tcp://")
	if !c.Remote() || c.Socket() != "" || c.Host() != host || c.BaseURL() != "https://"+addr || c.wsURL("/x") != "wss://"+addr+"/x" {
		t.Errorf("remote %v, socket %q, host %q, base %q", c.Remote(), c.Socket(), c.Host(), c.BaseURL())
	}
	checkTokenOnAllKinds(t, c, srv, testToken)

	// A token from WithToken comes before the token of the bundle.
	other := strings.Replace(testToken, "abcdefghijklmnop", "qrstuvwxyz234567", 1)
	c, err = New(host, WithTLSBundle(path), WithToken(other))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Health(context.Background()); err != nil {
		t.Fatal(err)
	}
	reqs := srv.RequestsTo("GET", "/v1/system/health")
	if got := reqs[len(reqs)-1].Header.Get("Authorization"); got != "Bearer "+other {
		t.Errorf("Authorization %q", got)
	}

	// The transport sends nothing over plain HTTP.
	if _, err := c.HTTPClient().Get("http://sandpitd/v1/system/health"); err == nil || !strings.Contains(err.Error(), "https://") {
		t.Errorf("plain HTTP: %v", err)
	}
}

// The client speaks only TLS 1.3.
func TestTLS12Refused(t *testing.T) {
	ca := newTestCA(t)
	srv := clienttest.New(t)
	host := tlsListener(t, ca, srv, tls.VersionTLS12)
	b := testBundle(t, ca, host)
	c, err := New(host, WithTLSBundle(writeBundle(t, b, 0o600)))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Health(context.Background())
	var u *UnreachableError
	if !errors.As(err, &u) || !strings.Contains(err.Error(), "protocol version") {
		t.Errorf("TLS 1.2 server: %v", err)
	}
	// A configuration that allows TLS 1.2 still speaks only TLS 1.3.
	cfg, err := TLSBundleConfig(&b)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MinVersion = tls.VersionTLS12
	c, err = New(host, WithTLSConfig(cfg))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Health(context.Background()); !errors.As(err, &u) {
		t.Errorf("TLS 1.2 server with MinVersion 1.2: %v", err)
	}
	cfg.MaxVersion = tls.VersionTLS12
	if _, err := New(host, WithTLSConfig(cfg)); err == nil || !strings.Contains(err.Error(), "TLS 1.3") {
		t.Errorf("MaxVersion 1.2: %v", err)
	}
	if len(srv.RequestsTo("GET", "/v1/system/health")) != 0 {
		t.Error("a request reached the daemon")
	}
}

// The client trusts only the CA of the bundle.
func TestTLSWrongCARefused(t *testing.T) {
	ca, other := newTestCA(t), newTestCA(t)
	srv := clienttest.New(t)
	host := tlsListener(t, ca, srv, 0)
	b := testBundle(t, ca, host)
	b.CaPem = other.pem
	c, err := New(host, WithTLSBundle(writeBundle(t, b, 0o600)))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Health(context.Background())
	var u *UnreachableError
	var ua x509.UnknownAuthorityError
	if !errors.As(err, &u) || !errors.As(err, &ua) {
		t.Errorf("wrong CA: %v", err)
	}
	if strings.Contains(err.Error(), testToken) {
		t.Error("the error has the token")
	}
	// The system CAs do not trust the test CA either.
	cfg, err := TLSBundleConfig(&b)
	if err != nil {
		t.Fatal(err)
	}
	cfg.RootCAs = nil
	c, err = New(host, WithTLSConfig(cfg))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Health(context.Background()); !errors.As(err, &u) {
		t.Errorf("system CAs: %v", err)
	}
	// A client certificate of another CA: the server refuses it.
	b = testBundle(t, other, host)
	b.CaPem = ca.pem
	c, err = New(host, WithTLSBundle(writeBundle(t, b, 0o600)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Health(context.Background()); err == nil {
		t.Error("a client certificate of another CA is accepted")
	}
	if len(srv.RequestsTo("GET", "/v1/system/health")) != 0 {
		t.Error("a request reached the daemon")
	}
}

func TestWithTLSConfigChecks(t *testing.T) {
	ca := newTestCA(t)
	b := testBundle(t, ca, "tcp://127.0.0.1:1")
	cfg, err := TLSBundleConfig(&b)
	if err != nil {
		t.Fatal(err)
	}
	bad := cfg.Clone()
	bad.InsecureSkipVerify = true
	if _, err := New("tcp://127.0.0.1:1", WithTLSConfig(bad)); err == nil || !strings.Contains(err.Error(), "InsecureSkipVerify") {
		t.Errorf("InsecureSkipVerify: %v", err)
	}
	bad = cfg.Clone()
	bad.Certificates = nil
	if _, err := New("tcp://127.0.0.1:1", WithTLSConfig(bad)); err == nil || !strings.Contains(err.Error(), "client certificate") {
		t.Errorf("no certificate: %v", err)
	}
	// The last TLS option wins.
	if _, err := New("tcp://127.0.0.1:1", WithTLSBundle("/nonexistent"), WithTLSConfig(cfg)); err != nil {
		t.Errorf("config after bundle: %v", err)
	}
	if _, err := New("tcp://127.0.0.1:1", WithTLSConfig(cfg), WithTLSBundle("/nonexistent")); err == nil {
		t.Error("bundle after config: no error")
	}
	// Other hosts ignore the TLS options.
	if _, err := New("unix:///x.sock", WithTLSBundle("/nonexistent")); err != nil {
		t.Errorf("unix host: %v", err)
	}
	// The client does not change the configuration of the caller.
	c, err := New("tcp://127.0.0.1:1", WithTLSConfig(cfg))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = c.Health(context.Background())
	if cfg.ServerName != "" {
		t.Error("New changed the configuration of the caller")
	}
}

// New checks the bundle file: its mode, size, format and certificate.
func TestTLSBundleFile(t *testing.T) {
	ca := newTestCA(t)
	host := "tcp://127.0.0.1:7443"
	good := testBundle(t, ca, host)
	if _, err := New(host, WithTLSBundle(writeBundle(t, good, 0o600))); err != nil {
		t.Fatalf("good bundle: %v", err)
	}
	if runtime.GOOS != "windows" {
		_, err := New(host, WithTLSBundle(writeBundle(t, good, 0o644)))
		if err == nil || !strings.Contains(err.Error(), "chmod 600") {
			t.Errorf("mode 0644: %v", err)
		}
	}
	expired := good
	expired.CertPem, expired.KeyPem = ca.issue(t, false, "abcdefghijklmnop", time.Now().Add(-time.Minute))
	if _, err := New(host, WithTLSBundle(writeBundle(t, expired, 0o600))); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Errorf("expired: %v", err)
	}
	big := filepath.Join(t.TempDir(), "big.json")
	if err := os.WriteFile(big, make([]byte, MaxTLSBundleSize+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(host, WithTLSBundle(big)); err == nil || !strings.Contains(err.Error(), "larger") {
		t.Errorf("large file: %v", err)
	}
	if _, err := New(host, WithTLSBundle(t.TempDir())); err == nil {
		t.Error("a folder is accepted")
	}
	// A FIFO is refused before the open, which would wait for a writer.
	if mkfifo, err := exec.LookPath("mkfifo"); err == nil && runtime.GOOS != "windows" {
		fifo := filepath.Join(t.TempDir(), "fifo.json")
		if err := exec.Command(mkfifo, "-m", "600", fifo).Run(); err != nil {
			t.Fatal(err)
		}
		errc := make(chan error, 1)
		go func() {
			_, err := New(host, WithTLSBundle(fifo))
			errc <- err
		}()
		select {
		case err := <-errc:
			if err == nil || !strings.Contains(err.Error(), "not a regular file") {
				t.Errorf("FIFO: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("New waits on a FIFO")
		}
	}
	if _, err := New(host, WithTLSBundle(filepath.Join(t.TempDir(), "none.json"))); err == nil {
		t.Error("a missing file is accepted")
	}
}

func TestParseTLSBundle(t *testing.T) {
	ca, other := newTestCA(t), newTestCA(t)
	good := testBundle(t, ca, "tcp://server.example:7443")
	data, _ := json.Marshal(good)
	b, err := ParseTLSBundle(data)
	if err != nil || b.Token.Value != testToken || b.Name != "laptop" {
		t.Fatalf("good bundle: %+v, %v", b, err)
	}
	_, otherKey := other.issue(t, false, "abcdefghijklmnop", time.Now().Add(time.Hour))
	tests := []struct {
		name string
		edit func(*api.TLSClientBundle)
		want string
	}{
		{"format", func(b *api.TLSClientBundle) { b.Format = "sandpit-tls-client/2" }, "format"},
		{"host", func(b *api.TLSClientBundle) { b.Host = "ssh://server" }, "tcp://"},
		{"no host", func(b *api.TLSClientBundle) { b.Host = "" }, "tcp://"},
		{"no token", func(b *api.TLSClientBundle) { b.Token.Value = "" }, "no token"},
		{"bad token", func(b *api.TLSClientBundle) { b.Token.Value = "sandpit_x\ny" }, "token"},
		{"no CA", func(b *api.TLSClientBundle) { b.CaPem = "" }, "CA"},
		{"key", func(b *api.TLSClientBundle) { b.KeyPem = otherKey }, "key"},
	}
	for _, tt := range tests {
		b := good
		tt.edit(&b)
		data, _ := json.Marshal(b)
		_, err := ParseTLSBundle(data)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		if strings.Contains(err.Error(), "PRIVATE KEY") || strings.Contains(err.Error(), testToken) {
			t.Errorf("%s: the error has the key or the token: %v", tt.name, err)
		}
	}
	// A certificate with the URI SAN of another token.
	b2 := good
	b2.CertPem, b2.KeyPem = ca.issue(t, false, "qrstuvwxyz234567", time.Now().Add(time.Hour))
	data, _ = json.Marshal(b2)
	if _, err := ParseTLSBundle(data); err == nil || !strings.Contains(err.Error(), "another token") {
		t.Errorf("token ID: %v", err)
	}
	for _, data := range [][]byte{nil, []byte("{"), []byte(`"x"`), make([]byte, MaxTLSBundleSize+1)} {
		if _, err := ParseTLSBundle(data); err == nil {
			t.Errorf("bundle %q is accepted", data[:min(len(data), 8)])
		}
	}
}

// FuzzParseTLSBundle checks that ParseTLSBundle never panics, and that an
// accepted bundle gives a TLS configuration with TLS 1.3.
func FuzzParseTLSBundle(f *testing.F) {
	ca := newTestCA(f)
	good, _ := json.Marshal(testBundle(f, ca, "tcp://server.example:7443"))
	f.Add(good)
	f.Add([]byte(`{"format":"sandpit-tls-client/1","host":"tcp://h:1","token":{"value":"sandpit_x"}}`))
	f.Add([]byte(`{}`))
	f.Add([]byte(`null`))
	f.Fuzz(func(t *testing.T, data []byte) {
		b, err := ParseTLSBundle(data)
		if err != nil {
			return
		}
		cfg, err := TLSBundleConfig(b)
		if err != nil || cfg.MinVersion != tls.VersionTLS13 || len(cfg.Certificates) != 1 {
			t.Fatalf("accepted bundle: config %v, %v", cfg, err)
		}
		if b.Format != api.TLSClientBundleFormatV1 || checkToken(b.Token.Value) != nil || b.Token.Value == "" {
			t.Fatalf("accepted bundle with format %q", b.Format)
		}
	})
}
