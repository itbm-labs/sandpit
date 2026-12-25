package ca

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

func newTestCA(t *testing.T) (*CA, secrets.Store, string) {
	t.Helper()
	store := secrets.NewMemory()
	certPath := filepath.Join(t.TempDir(), "new", "ca.pem")
	c, err := LoadOrCreate(store, certPath)
	if err != nil {
		t.Fatal(err)
	}
	return c, store, certPath
}

func pool(t *testing.T, pemBytes []byte) *x509.CertPool {
	t.Helper()
	p := x509.NewCertPool()
	if !p.AppendCertsFromPEM(pemBytes) {
		t.Fatal("bad CA PEM")
	}
	return p
}

func parseCert(t *testing.T, pemBytes []byte) *x509.Certificate {
	t.Helper()
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		t.Fatal("no PEM block")
	}
	c, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestLoadOrCreate(t *testing.T) {
	c, store, certPath := newTestCA(t)

	fi, err := os.Stat(certPath)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Errorf("certificate mode = %o", fi.Mode().Perm())
	}
	di, _ := os.Stat(filepath.Dir(certPath))
	if di.Mode().Perm() != 0o700 {
		t.Errorf("folder mode = %o", di.Mode().Perm())
	}
	file, _ := os.ReadFile(certPath)
	if !bytes.Equal(file, c.CertPEM()) {
		t.Error("the file differs from CertPEM")
	}
	if bytes.Contains(file, []byte("PRIVATE")) {
		t.Fatal("the certificate file has the private key")
	}

	cert := parseCert(t, c.CertPEM())
	if !cert.IsCA || !strings.HasPrefix(cert.Subject.CommonName, "Sandpit Local CA ") {
		t.Errorf("CA cert: IsCA %v, CN %q", cert.IsCA, cert.Subject.CommonName)
	}
	if pub, ok := cert.PublicKey.(*ecdsa.PublicKey); !ok || pub.Curve != elliptic.P256() {
		t.Error("CA key is not ECDSA P-256")
	}
	if life := cert.NotAfter.Sub(cert.NotBefore); life < 9*365*24*time.Hour {
		t.Errorf("CA lifetime = %s", life)
	}

	// The key is in the store as PKCS#8 PEM, in the system scope.
	raw, err := store.Get(secrets.ScopeSystem, SecretName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseKey(raw); err != nil {
		t.Fatal(err)
	}
	if list, _ := store.List(); len(list) != 0 {
		t.Errorf("List shows %v", list)
	}

	// CertPEM returns a copy.
	p := c.CertPEM()
	p[0] = 'X'
	if c.CertPEM()[0] == 'X' {
		t.Error("CertPEM returns shared bytes")
	}
}

func TestReload(t *testing.T) {
	c1, store, certPath := newTestCA(t)
	leaf1, err := c1.Leaf("example.com")
	if err != nil {
		t.Fatal(err)
	}

	// Same store and file: the same certificate.
	c2, err := LoadOrCreate(store, certPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(c1.CertPEM(), c2.CertPEM()) {
		t.Fatal("reload made a new certificate")
	}

	// The file is gone: a new certificate for the same key. Old leaves
	// still verify with it.
	if err := os.Remove(certPath); err != nil {
		t.Fatal(err)
	}
	c3, err := LoadOrCreate(store, certPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(certPath); err != nil {
		t.Fatal("the certificate file was not written again")
	}
	if _, err := leaf1.Leaf.Verify(x509.VerifyOptions{DNSName: "example.com", Roots: pool(t, c3.CertPEM())}); err != nil {
		t.Fatalf("old leaf with the new certificate: %v", err)
	}
	if parseCert(t, c3.CertPEM()).PublicKey.(*ecdsa.PublicKey).Equal(parseCert(t, c1.CertPEM()).PublicKey) == false {
		t.Fatal("new certificate has another key")
	}

	// The file has another CA: it is replaced.
	other, _, otherPath := newTestCA(t)
	if err := os.WriteFile(certPath, other.CertPEM(), 0o644); err != nil {
		t.Fatal(err)
	}
	c4, err := LoadOrCreate(store, certPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(c4.CertPEM(), other.CertPEM()) {
		t.Fatal("the certificate of another key was kept")
	}
	file, _ := os.ReadFile(certPath)
	if !bytes.Equal(file, c4.CertPEM()) {
		t.Fatal("the file was not replaced")
	}
	_ = otherPath

	// Garbage in the file: it is replaced.
	if err := os.WriteFile(certPath, []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreate(store, certPath); err != nil {
		t.Fatal(err)
	}
	if file, _ := os.ReadFile(certPath); !bytes.HasPrefix(file, []byte("-----BEGIN CERTIFICATE-----")) {
		t.Fatal("garbage file was not replaced")
	}
}

func TestReloadNearExpiry(t *testing.T) {
	store := secrets.NewMemory()
	certPath := filepath.Join(t.TempDir(), "ca.pem")
	start := time.Now()
	a, err := loadOrCreateAt(store, certPath, start)
	if err != nil {
		t.Fatal(err)
	}
	later := a.cert.NotAfter.Add(-caRenewBefore / 2)
	b, err := loadOrCreateAt(store, certPath, later)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(a.certPEM(), b.certPEM()) {
		t.Fatal("a certificate near its end was kept")
	}
	if !b.cert.NotAfter.After(a.cert.NotAfter) {
		t.Fatal("the new certificate does not last longer")
	}
}

// A daemon that starts with a wrong clock keeps the certificate, and makes
// one that is valid also after the clock is right.
func TestWrongClock(t *testing.T) {
	store := secrets.NewMemory()
	certPath := filepath.Join(t.TempDir(), "ca.pem")
	epoch := time.Date(1970, 1, 1, 0, 0, 20, 0, time.UTC)
	verify := func(a *authority, at time.Time) {
		t.Helper()
		leaf, err := a.makeLeaf("example.com", nil, at)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := leaf.Leaf.Verify(x509.VerifyOptions{DNSName: "example.com", Roots: pool(t, a.certPEM()), CurrentTime: at}); err != nil {
			t.Errorf("a leaf of %s: %v", at.Format(time.DateOnly), err)
		}
	}

	// The first start of the daemon has the wrong clock.
	a, err := loadOrCreateAt(store, certPath, epoch)
	if err != nil {
		t.Fatal(err)
	}
	verify(a, epoch)
	verify(a, time.Now())

	// The daemon made the certificate with the right clock, and starts
	// again with the wrong clock.
	if err := os.Remove(certPath); err != nil {
		t.Fatal(err)
	}
	if a, err = loadOrCreateAt(store, certPath, time.Now()); err != nil {
		t.Fatal(err)
	}
	b, err := loadOrCreateAt(store, certPath, epoch)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a.certPEM(), b.certPEM()) {
		t.Error("a start with a wrong clock replaced the certificate")
	}
	verify(b, time.Now())

	// The clock was in the future when the daemon made the certificate.
	if err := os.Remove(certPath); err != nil {
		t.Fatal(err)
	}
	if a, err = loadOrCreateAt(store, certPath, time.Now().AddDate(50, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if b, err = loadOrCreateAt(store, certPath, time.Now()); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(a.certPEM(), b.certPEM()) {
		t.Error("a certificate that is not valid yet stays")
	}
	verify(b, time.Now())
}

// The cache gives no leaf that is not valid yet after the clock went back.
func TestLeafClockBack(t *testing.T) {
	a, err := loadOrCreateAt(secrets.NewMemory(), filepath.Join(t.TempDir(), "ca.pem"), time.Now().AddDate(-1, 0, 0))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	a.now = func() time.Time { return now }
	first, err := a.leaf("example.com")
	if err != nil {
		t.Fatal(err)
	}
	// The monotonic clock goes on when the clock goes back, so the age of
	// the entry stays positive.
	now = now.Add(-3 * time.Hour)
	a.cache["example.com"].Value.(*leafEntry).made = now.Add(-time.Second)
	second, err := a.leaf("example.com")
	if err != nil {
		t.Fatal(err)
	}
	if now.Before(second.Leaf.NotBefore) || first == second {
		t.Errorf("the leaf starts at %s, and the clock is %s", second.Leaf.NotBefore, now)
	}
}

func TestBadKey(t *testing.T) {
	store := secrets.NewMemory()
	certPath := filepath.Join(t.TempDir(), "ca.pem")
	for _, v := range []string{"not pem", "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n"} {
		if err := store.Set(secrets.ScopeSystem, SecretName, []byte(v)); err != nil {
			t.Fatal(err)
		}
		_, err := LoadOrCreate(store, certPath)
		if err == nil {
			t.Fatalf("no error for key %q", v)
		}
		if strings.Contains(err.Error(), "AAAA") {
			t.Fatal("error shows key bytes")
		}
	}
	// An RSA or P-384 key is refused.
	k, _ := ecdsa.GenerateKey(elliptic.P384(), nil)
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	_ = store.Set(secrets.ScopeSystem, SecretName, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	if _, err := LoadOrCreate(store, certPath); err == nil {
		t.Fatal("P-384 key accepted")
	}
	if _, err := LoadOrCreate(nil, certPath); err == nil {
		t.Fatal("nil store accepted")
	}
}

type failingStore struct{ secrets.Store }

func (failingStore) Get(string, string) ([]byte, error) { return nil, errors.New("locked") }

func TestStoreError(t *testing.T) {
	if _, err := LoadOrCreate(failingStore{secrets.NewMemory()}, filepath.Join(t.TempDir(), "ca.pem")); err == nil {
		t.Fatal("no error")
	}
}

func TestLeafVerify(t *testing.T) {
	c, _, _ := newTestCA(t)
	roots := pool(t, c.CertPEM())
	tests := []struct {
		host, verifyName string
		ok               bool
	}{
		{"api.anthropic.com", "api.anthropic.com", true},
		{"API.Anthropic.com.", "api.anthropic.com", true},
		{"api.anthropic.com", "evil.com", false},
		{"api.anthropic.com", "x.api.anthropic.com", false},
		{"10.1.2.3", "10.1.2.3", true},
		{"10.1.2.3", "10.1.2.4", false},
		{"[2001:db8::1]", "2001:db8::1", true},
	}
	for _, tt := range tests {
		leaf, err := c.Leaf(tt.host)
		if err != nil {
			t.Fatalf("Leaf(%q): %v", tt.host, err)
		}
		_, err = leaf.Leaf.Verify(x509.VerifyOptions{DNSName: tt.verifyName, Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
		if (err == nil) != tt.ok {
			t.Errorf("Leaf(%q) verify for %q: err = %v, want ok %v", tt.host, tt.verifyName, err, tt.ok)
		}
	}
	leaf, _ := c.Leaf("example.org")
	l := leaf.Leaf
	if l.IsCA {
		t.Error("leaf is a CA")
	}
	if d := l.NotAfter.Sub(l.NotBefore); d != leafValidity+backdate {
		t.Errorf("leaf lifetime = %s", d)
	}
	if time.Until(l.NotAfter) > leafValidity || time.Until(l.NotAfter) < leafValidity-time.Minute {
		t.Errorf("leaf ends at %s", l.NotAfter)
	}
	if time.Since(l.NotBefore) < backdate-time.Minute {
		t.Errorf("leaf starts at %s", l.NotBefore)
	}
	// Another CA does not verify the leaf.
	other, _, _ := newTestCA(t)
	if _, err := l.Verify(x509.VerifyOptions{DNSName: "example.org", Roots: pool(t, other.CertPEM())}); err == nil {
		t.Error("leaf verifies with another CA")
	}
}

func TestLeafBadHost(t *testing.T) {
	c, _, _ := newTestCA(t)
	for _, h := range []string{"", " ", "a b.com", "*.example.com", "exa\x00mple.com", "a..b", strings.Repeat("a", 64) + ".com", strings.Repeat("a.", 130) + "com", "bücher.de", "fe80::1%eth0"} {
		if _, err := c.Leaf(h); err == nil {
			t.Errorf("Leaf(%q): no error", h)
		}
	}
}

func TestLeafCache(t *testing.T) {
	c, _, _ := newTestCA(t)
	a := c.impl
	now := time.Now()
	a.now = func() time.Time { return now }

	l1, err := c.Leaf("example.com")
	if err != nil {
		t.Fatal(err)
	}
	l2, _ := c.Leaf("EXAMPLE.com.")
	if l1 != l2 {
		t.Fatal("cache miss for the same host")
	}
	now = now.Add(leafRefresh - time.Minute)
	if l3, _ := c.Leaf("example.com"); l3 != l1 {
		t.Fatal("new leaf before the refresh time")
	}
	now = now.Add(2 * time.Minute)
	l4, _ := c.Leaf("example.com")
	if l4 == l1 {
		t.Fatal("no new leaf after the refresh time")
	}
	// A clock that goes back makes a new leaf too.
	now = now.Add(-48 * time.Hour)
	if l5, _ := c.Leaf("example.com"); l5 == l4 {
		t.Fatal("no new leaf after the clock went back")
	}
}

func TestLeafCacheLimit(t *testing.T) {
	c, _, _ := newTestCA(t)
	a := c.impl
	a.maxEntries = 3
	first, _ := c.Leaf("h0.example")
	for i := 1; i <= 3; i++ {
		if _, err := c.Leaf("h" + string(rune('0'+i)) + ".example"); err != nil {
			t.Fatal(err)
		}
	}
	a.mu.Lock()
	n := a.order.Len()
	_, has0 := a.cache["h0.example"]
	a.mu.Unlock()
	if n != 3 || has0 {
		t.Fatalf("cache has %d entries, h0 there: %v", n, has0)
	}
	again, _ := c.Leaf("h0.example")
	if again == first {
		t.Fatal("evicted leaf came back from the cache")
	}
}

func TestLeafSingleflight(t *testing.T) {
	c, _, _ := newTestCA(t)
	a := c.impl
	const n = 32
	var wg sync.WaitGroup
	got := make([]*tls.Certificate, n)
	start := make(chan struct{})
	for i := range n {
		wg.Go(func() {
			<-start
			l, err := c.Leaf("same.example")
			if err != nil {
				t.Error(err)
			}
			got[i] = l
		})
	}
	close(start)
	wg.Wait()
	for i := range got {
		if got[i] != got[0] {
			t.Fatal("callers got different leaves")
		}
	}
	a.mu.Lock()
	made := a.made
	a.mu.Unlock()
	if made != 1 {
		t.Fatalf("made %d leaves, want 1", made)
	}
}

func handshake(t *testing.T, c *CA, cfgHost string, h2 bool, client *tls.Config) (tls.ConnectionState, error) {
	t.Helper()
	srvCfg, err := c.ServerConfig(cfgHost, h2)
	if err != nil {
		t.Fatal(err)
	}
	cConn, sConn := net.Pipe()
	defer cConn.Close()
	defer sConn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	srvErr := make(chan error, 1)
	go func() {
		s := tls.Server(sConn, srvCfg)
		err := s.HandshakeContext(ctx)
		// Close the pipe, not the TLS connection: a TLS close waits for the
		// peer to read the close alert.
		_ = sConn.Close()
		srvErr <- err
	}()
	cl := tls.Client(cConn, client)
	err = cl.HandshakeContext(ctx)
	state := cl.ConnectionState()
	_ = cConn.Close()
	<-srvErr
	return state, err
}

func TestServerConfig(t *testing.T) {
	c, _, _ := newTestCA(t)
	roots := pool(t, c.CertPEM())

	st, err := handshake(t, c, "api.example.com", true, &tls.Config{ServerName: "api.example.com", RootCAs: roots, NextProtos: []string{"h2", "http/1.1"}})
	if err != nil {
		t.Fatal(err)
	}
	if st.NegotiatedProtocol != "h2" {
		t.Errorf("ALPN = %q, want h2", st.NegotiatedProtocol)
	}

	st, err = handshake(t, c, "api.example.com", false, &tls.Config{ServerName: "api.example.com", RootCAs: roots, NextProtos: []string{"h2", "http/1.1"}})
	if err != nil {
		t.Fatal(err)
	}
	if st.NegotiatedProtocol != "http/1.1" {
		t.Errorf("ALPN = %q, want http/1.1", st.NegotiatedProtocol)
	}

	// No SNI (the client dials an IP address): the leaf is for the host.
	_, err = handshake(t, c, "10.0.0.7", true, &tls.Config{ServerName: "10.0.0.7", RootCAs: roots})
	if err != nil {
		t.Fatalf("IP host: %v", err)
	}

	// TLS 1.1 is refused.
	_, err = handshake(t, c, "api.example.com", true, &tls.Config{ServerName: "api.example.com", RootCAs: roots, MinVersion: tls.VersionTLS10, MaxVersion: tls.VersionTLS11})
	if err == nil {
		t.Fatal("TLS 1.1 handshake worked")
	}

	cfg, _ := c.ServerConfig("api.example.com", true)
	if cfg.MinVersion != tls.VersionTLS12 {
		t.Errorf("MinVersion = %x", cfg.MinVersion)
	}
	if _, err := c.ServerConfig("bad host", true); err == nil {
		t.Error("ServerConfig accepted a bad host")
	}
	cfg, _ = c.ServerConfig("", true)
	if _, err := cfg.GetCertificate(&tls.ClientHelloInfo{}); err == nil {
		t.Error("no host and no SNI: no error")
	}
	if l, err := cfg.GetCertificate(&tls.ClientHelloInfo{ServerName: "sni.example"}); err != nil || l.Leaf.DNSNames[0] != "sni.example" {
		t.Errorf("SNI leaf = %v, %v", l, err)
	}
}

func FuzzLeafHost(f *testing.F) {
	for _, s := range []string{"example.com", "10.0.0.1", "[::1]", "a..b", "*.x", "EXAMPLE.com.", "x_y.example"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, host string) {
		name, ip, err := normalizeLeafHost(host)
		if err != nil {
			return
		}
		if name == "" {
			t.Fatal("empty name with no error")
		}
		// The canonical form is stable.
		name2, ip2, err := normalizeLeafHost(name)
		if err != nil || name2 != name || !ip.Equal(ip2) {
			t.Fatalf("not stable: %q -> %q -> %q (%v)", host, name, name2, err)
		}
	})
}

func TestLeafUnderscoreAndLongName(t *testing.T) {
	c, _, _ := newTestCA(t)
	roots := pool(t, c.CertPEM())
	long := strings.Repeat("a", 60) + "." + strings.Repeat("b", 60) + ".example"
	for _, h := range []string{"x_y.example", long} {
		l, err := c.Leaf(h)
		if err != nil {
			t.Fatalf("Leaf(%q): %v", h, err)
		}
		if _, err := l.Leaf.Verify(x509.VerifyOptions{DNSName: h, Roots: roots}); err != nil {
			t.Errorf("verify %q: %v", h, err)
		}
	}
}
