package remotetls

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// t0 is the start time of the tests.
var t0 = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

// testID is a valid token ID.
const testID = "abcdefghijklmnop"

// recordStore is a memory store that records the names of each Set.
type recordStore struct {
	secrets.Store
	mu   sync.Mutex
	sets []string
}

func newRecordStore() *recordStore { return &recordStore{Store: secrets.NewMemory()} }

func (s *recordStore) Set(scope, name string, value []byte) error {
	s.mu.Lock()
	s.sets = append(s.sets, scope+"/"+name)
	s.mu.Unlock()
	return s.Store.Set(scope, name, value)
}

func (s *recordStore) names() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sets)
}

// clock is a test clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
}

// newTestManager makes a Manager with a memory store in a new folder.
func newTestManager(t testing.TB, s config.RemoteTLS) (*Manager, *recordStore, string) {
	t.Helper()
	store := newRecordStore()
	dir := filepath.Join(t.TempDir(), "remote-tls")
	m, err := New(Options{Store: store, Dir: dir, Settings: s, Now: func() time.Time { return t0 }})
	if err != nil {
		t.Fatal(err)
	}
	return m, store, dir
}

// readPEMCert reads the first certificate of a PEM file.
func readPEMCert(t *testing.T, path string) *x509.Certificate {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	certs, err := parseCerts(b)
	if err != nil {
		t.Fatal(err)
	}
	return certs[0]
}

// checkNoKeyFiles fails when a file in dir has a private key or a PEM
// block that is not a certificate.
func checkNoKeyFiles(t *testing.T, dir string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(b, []byte("PRIVATE KEY")) {
			t.Errorf("%s has a private key", path)
		}
		for rest := b; ; {
			var block *pem.Block
			block, rest = pem.Decode(rest)
			if block == nil {
				break
			}
			if block.Type != "CERTIFICATE" {
				t.Errorf("%s has a PEM block of type %q", path, block.Type)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestNewMakesCAAndServer(t *testing.T) {
	m, store, dir := newTestManager(t, config.RemoteTLS{Listen: ":7443", Names: []string{"Sandpit.Example.", "10.0.0.5", "::ffff:10.0.0.6", "sandpit.example"}})

	if got := store.names(); !slices.Equal(got, []string{"system/" + CAKeyName, "system/" + ServerKeyName}) {
		t.Errorf("store writes %v", got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, e := range entries {
		files = append(files, e.Name())
	}
	if !slices.Equal(files, []string{CAFile, ServerFile}) {
		t.Errorf("files %v", files)
	}
	checkNoKeyFiles(t, dir)
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
			t.Errorf("folder mode %v", fi.Mode().Perm())
		}
		for _, f := range files {
			if fi, _ := os.Stat(filepath.Join(dir, f)); fi.Mode().Perm() != 0o644 {
				t.Errorf("%s mode %v", f, fi.Mode().Perm())
			}
		}
	}

	ca := readPEMCert(t, filepath.Join(dir, CAFile))
	if !ca.IsCA || !ca.MaxPathLenZero || ca.NotAfter != t0.Add(CAValidity).Truncate(time.Second) {
		t.Errorf("CA %v %v %v", ca.IsCA, ca.MaxPathLenZero, ca.NotAfter)
	}
	if !strings.HasPrefix(ca.Subject.CommonName, "Sandpit Remote CA ") {
		t.Errorf("CA name %q", ca.Subject.CommonName)
	}
	if _, ok := ca.PublicKey.(*ecdsa.PublicKey); !ok || ca.PublicKeyAlgorithm != x509.ECDSA {
		t.Errorf("CA key %T", ca.PublicKey)
	}
	srv := readPEMCert(t, filepath.Join(dir, ServerFile))
	if !slices.Equal(srv.DNSNames, []string{"sandpit.example"}) || len(srv.IPAddresses) != 2 ||
		!srv.IPAddresses[0].Equal(net.ParseIP("10.0.0.5")) || !srv.IPAddresses[1].Equal(net.ParseIP("10.0.0.6")) {
		t.Errorf("SANs %v %v", srv.DNSNames, srv.IPAddresses)
	}
	if srv.NotAfter != t0.Add(ServerValidity).Truncate(time.Second) {
		t.Errorf("server end %v", srv.NotAfter)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	for _, name := range []string{"sandpit.example", "10.0.0.5", "10.0.0.6"} {
		if _, err := srv.Verify(x509.VerifyOptions{DNSName: name, Roots: roots, CurrentTime: t0, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
			t.Errorf("verify the server certificate for %s: %v", name, err)
		}
	}
	if _, err := srv.Verify(x509.VerifyOptions{DNSName: "other.example", Roots: roots, CurrentTime: t0}); err == nil {
		t.Error("the server certificate is valid for other.example")
	}
	if _, err := srv.Verify(x509.VerifyOptions{DNSName: "sandpit.example", Roots: roots, CurrentTime: t0, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err == nil {
		t.Error("the server certificate is valid as a client certificate")
	}

	info := m.Info()
	sum := sha256.Sum256(ca.Raw)
	srvSum := sha256.Sum256(srv.Raw)
	if !slices.Equal(info.Names, []string{"sandpit.example", "10.0.0.5", "10.0.0.6"}) || info.ClientCASHA256 != hex.EncodeToString(sum[:]) ||
		!info.ServerNotAfter.Equal(srv.NotAfter) || info.ServerSHA256 != hex.EncodeToString(srvSum[:]) || info.Custom || !info.CanIssue {
		t.Errorf("info %+v", info)
	}
	if h := m.HostName(); h != "sandpit.example" {
		t.Errorf("host name %q", h)
	}
	if !bytes.Equal(m.CAPEM(), certsPEM([]*x509.Certificate{ca})) {
		t.Error("CAPEM is not the CA certificate")
	}
	got, err := m.ServerConfig().GetCertificate(&tls.ClientHelloInfo{})
	if err != nil || !bytes.Equal(got.Certificate[0], srv.Raw) {
		t.Errorf("GetCertificate: %v", err)
	}
	if k, ok := got.PrivateKey.(*ecdsa.PrivateKey); !ok || !k.PublicKey.Equal(srv.PublicKey) {
		t.Error("the key of the server certificate does not match")
	}
}

func TestServerConfig(t *testing.T) {
	m, _, _ := newTestManager(t, config.RemoteTLS{Names: []string{"localhost"}})
	cfg := m.ServerConfig()
	if cfg.MinVersion != tls.VersionTLS13 || cfg.ClientAuth != tls.RequireAndVerifyClientCert ||
		!slices.Equal(cfg.NextProtos, []string{"http/1.1"}) || cfg.ClientCAs == nil || cfg.GetConfigForClient == nil {
		t.Errorf("config %+v", cfg)
	}
	c, err := cfg.GetConfigForClient(&tls.ClientHelloInfo{})
	if err != nil || c.MinVersion != tls.VersionTLS13 || c.ClientAuth != tls.RequireAndVerifyClientCert || c.ClientCAs == nil || c.GetConfigForClient != nil {
		t.Errorf("config for a client %+v: %v", c, err)
	}
}

func TestDefaultNames(t *testing.T) {
	cases := []struct {
		host string
		err  error
		want string
	}{
		{"Build-Box.Example.", nil, "build-box.example"},
		{"box", nil, "box"},
		{"bad_name", nil, "localhost"},
		{"", errors.New("no name"), "localhost"},
		{"1234", nil, "localhost"},
	}
	for _, tc := range cases {
		got, err := serverNames(nil, func() (string, error) { return tc.host, tc.err })
		if err != nil || !slices.Equal(got, []string{tc.want}) {
			t.Errorf("%q: %v %v, want %s", tc.host, got, err, tc.want)
		}
	}
	if _, err := serverNames([]string{"bad name\x00"}, nil); err == nil || strings.Contains(err.Error(), "\x00") {
		t.Errorf("bad name: %v", err)
	}
}

func TestNewKeepsCertificates(t *testing.T) {
	_, store, dir := newTestManager(t, config.RemoteTLS{Names: []string{"a.example"}})
	ca1, _ := os.ReadFile(filepath.Join(dir, CAFile))
	srv1, _ := os.ReadFile(filepath.Join(dir, ServerFile))
	before := len(store.names())

	m, err := New(Options{Store: store, Dir: dir, Settings: config.RemoteTLS{Names: []string{"a.example"}}, Now: func() time.Time { return t0.Add(48 * time.Hour) }})
	if err != nil {
		t.Fatal(err)
	}
	ca2, _ := os.ReadFile(filepath.Join(dir, CAFile))
	srv2, _ := os.ReadFile(filepath.Join(dir, ServerFile))
	if !bytes.Equal(ca1, ca2) || !bytes.Equal(srv1, srv2) || len(store.names()) != before {
		t.Error("a second start made new certificates")
	}
	if m.Info().ServerNotAfter != t0.Add(ServerValidity).Truncate(time.Second) {
		t.Errorf("server end %v", m.Info().ServerNotAfter)
	}
}

// renewCase changes the folder or the settings before a second start.
type renewCase struct {
	name   string
	at     time.Time
	names  []string
	change func(t *testing.T, store secrets.Store, dir string)
}

func TestServerRenewalAtStart(t *testing.T) {
	cases := []renewCase{
		{name: "29 days left", at: t0.Add(ServerValidity - 29*24*time.Hour), names: []string{"a.example"}},
		{name: "expired", at: t0.Add(ServerValidity + time.Hour), names: []string{"a.example"}},
		{name: "other names", at: t0.Add(time.Hour), names: []string{"a.example", "b.example"}},
		{name: "file removed", at: t0.Add(time.Hour), names: []string{"a.example"}, change: func(t *testing.T, _ secrets.Store, dir string) {
			if err := os.Remove(filepath.Join(dir, ServerFile)); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "file not valid", at: t0.Add(time.Hour), names: []string{"a.example"}, change: func(t *testing.T, _ secrets.Store, dir string) {
			if err := os.WriteFile(filepath.Join(dir, ServerFile), []byte("not a certificate"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "key removed", at: t0.Add(time.Hour), names: []string{"a.example"}, change: func(t *testing.T, store secrets.Store, _ string) {
			if err := store.Delete(secrets.ScopeSystem, ServerKeyName); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "key not valid", at: t0.Add(time.Hour), names: []string{"a.example"}, change: func(t *testing.T, store secrets.Store, _ string) {
			if err := store.Set(secrets.ScopeSystem, ServerKeyName, []byte("bad")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "other CA", at: t0.Add(time.Hour), names: []string{"a.example"}, change: func(t *testing.T, store secrets.Store, dir string) {
			// A server certificate of another CA, for the key in the store.
			other := &authority{key: mustKey(t)}
			if err := other.renew(t.TempDir(), t0); err != nil {
				t.Fatal(err)
			}
			key, err := loadKey(store, ServerKeyName)
			if err != nil {
				t.Fatal(err)
			}
			tmpl := &x509.Certificate{SerialNumber: big.NewInt(7), DNSNames: []string{"a.example"}, NotBefore: t0, NotAfter: t0.Add(ServerValidity),
				ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
			c, err := other.sign(tmpl, &key.PublicKey)
			if err != nil {
				t.Fatal(err)
			}
			if err := writeCertFile(filepath.Join(dir, ServerFile), certsPEM([]*x509.Certificate{c})); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, store, dir := newTestManager(t, config.RemoteTLS{Names: []string{"a.example"}})
			ca1 := readPEMCert(t, filepath.Join(dir, CAFile))
			srv1 := readPEMCert(t, filepath.Join(dir, ServerFile))
			if tc.change != nil {
				tc.change(t, store, dir)
			}
			m, err := New(Options{Store: store, Dir: dir, Settings: config.RemoteTLS{Names: tc.names}, Now: func() time.Time { return tc.at }})
			if err != nil {
				t.Fatal(err)
			}
			ca2 := readPEMCert(t, filepath.Join(dir, CAFile))
			srv2 := readPEMCert(t, filepath.Join(dir, ServerFile))
			if !bytes.Equal(ca1.Raw, ca2.Raw) {
				t.Error("the CA certificate changed")
			}
			if srv2.SerialNumber.Cmp(srv1.SerialNumber) == 0 {
				t.Fatal("no new server certificate")
			}
			if pub := srv2.PublicKey.(*ecdsa.PublicKey); pub.Equal(srv1.PublicKey) {
				t.Error("the new server certificate has the old key")
			}
			if srv2.NotAfter != tc.at.Add(ServerValidity).Truncate(time.Second) || !sameNames(serverCertNames(srv2), tc.names) {
				t.Errorf("new certificate: %v %v", srv2.NotAfter, serverCertNames(srv2))
			}
			if err := srv2.CheckSignatureFrom(ca2); err != nil {
				t.Error(err)
			}
			key, err := loadKey(store, ServerKeyName)
			if err != nil || key == nil || !key.PublicKey.Equal(srv2.PublicKey) {
				t.Errorf("the store does not have the new key: %v", err)
			}
			got, _ := m.ServerConfig().GetCertificate(&tls.ClientHelloInfo{})
			if !bytes.Equal(got.Certificate[0], srv2.Raw) {
				t.Error("GetCertificate gives the old certificate")
			}
			checkNoKeyFiles(t, dir)
		})
	}
}

func mustKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestGetCertificateRenews(t *testing.T) {
	store := newRecordStore()
	dir := t.TempDir()
	clk := &clock{t: t0}
	var logs bytes.Buffer
	m, err := New(Options{Store: store, Dir: dir, Settings: config.RemoteTLS{Names: []string{"a.example"}}, Now: clk.now,
		Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	cfg := m.ServerConfig()
	first, _ := cfg.GetCertificate(&tls.ClientHelloInfo{})
	clk.set(t0.Add(ServerValidity - 31*24*time.Hour))
	if c, _ := cfg.GetCertificate(&tls.ClientHelloInfo{}); !bytes.Equal(c.Certificate[0], first.Certificate[0]) {
		t.Error("a renewal with 31 days left")
	}
	at := t0.Add(ServerValidity - 10*24*time.Hour)
	clk.set(at)
	c, err := cfg.GetCertificate(&tls.ClientHelloInfo{})
	if err != nil || bytes.Equal(c.Certificate[0], first.Certificate[0]) {
		t.Fatalf("no renewal with 10 days left: %v", err)
	}
	if c.Leaf.NotAfter != at.Add(ServerValidity).Truncate(time.Second) {
		t.Errorf("new end %v", c.Leaf.NotAfter)
	}
	if srv := readPEMCert(t, filepath.Join(dir, ServerFile)); !bytes.Equal(srv.Raw, c.Certificate[0]) {
		t.Error("the file does not have the new certificate")
	}
	if m.Info().ServerNotAfter != c.Leaf.NotAfter {
		t.Error("Info does not have the new end")
	}
	if strings.Contains(logs.String(), "PRIVATE KEY") {
		t.Error("the log has a key")
	}

	// A failed renewal keeps the old certificate, and the next attempt
	// comes after retryRenew.
	clk.set(at.Add(ServerValidity - 10*24*time.Hour))
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if os.Geteuid() != 0 && runtime.GOOS != "windows" {
		c2, err := cfg.GetCertificate(&tls.ClientHelloInfo{})
		if err != nil || !bytes.Equal(c2.Certificate[0], c.Certificate[0]) {
			t.Errorf("a failed renewal changed the certificate: %v", err)
		}
		if !strings.Contains(logs.String(), "cannot make a new server certificate") {
			t.Errorf("log %s", logs.String())
		}
	}
}

func TestCARenewal(t *testing.T) {
	m1, store, dir := newTestManager(t, config.RemoteTLS{Names: []string{"a.example"}})
	ca1 := readPEMCert(t, filepath.Join(dir, CAFile))
	cc, err := m1.IssueClient("laptop", testID, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if !cc.NotAfter.Equal(ca1.NotAfter) {
		t.Errorf("a client certificate with no end gets %v, want the CA end %v", cc.NotAfter, ca1.NotAfter)
	}
	client := pemCert(t, cc.CertPEM)

	at := ca1.NotAfter.Add(-20 * 24 * time.Hour)
	m2, err := New(Options{Store: store, Dir: dir, Settings: config.RemoteTLS{Names: []string{"a.example"}}, Now: func() time.Time { return at }})
	if err != nil {
		t.Fatal(err)
	}
	ca2 := readPEMCert(t, filepath.Join(dir, CAFile))
	if ca2.SerialNumber.Cmp(ca1.SerialNumber) == 0 || ca2.NotAfter != at.Add(CAValidity).Truncate(time.Second) {
		t.Fatalf("no new CA certificate: %v", ca2.NotAfter)
	}
	if !ca2.PublicKey.(*ecdsa.PublicKey).Equal(ca1.PublicKey) || ca2.Subject.String() != ca1.Subject.String() ||
		!bytes.Equal(ca2.SubjectKeyId, ca1.SubjectKeyId) {
		t.Error("the new CA certificate has another key or name")
	}
	// The old client certificate is valid with the new CA certificate.
	pool := x509.NewCertPool()
	pool.AddCert(ca2)
	if _, err := client.Verify(x509.VerifyOptions{Roots: pool, CurrentTime: at, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Errorf("the old client certificate: %v", err)
	}
	srv := readPEMCert(t, filepath.Join(dir, ServerFile))
	if err := srv.CheckSignatureFrom(ca2); err != nil {
		t.Error(err)
	}
	if !bytes.Equal(m2.CAPEM(), certsPEM([]*x509.Certificate{ca2})) {
		t.Error("CAPEM has the old CA certificate")
	}
}

func TestCARenewalWhileRunning(t *testing.T) {
	store := newRecordStore()
	dir := t.TempDir()
	clk := &clock{t: t0}
	m, err := New(Options{Store: store, Dir: dir, Settings: config.RemoteTLS{Names: []string{"a.example"}}, Now: clk.now})
	if err != nil {
		t.Fatal(err)
	}
	cfg := m.ServerConfig()
	ca1 := readPEMCert(t, filepath.Join(dir, CAFile))
	clk.set(ca1.NotAfter.Add(-10 * 24 * time.Hour))
	if _, err := cfg.GetCertificate(&tls.ClientHelloInfo{}); err != nil {
		t.Fatal(err)
	}
	ca2 := readPEMCert(t, filepath.Join(dir, CAFile))
	if ca2.SerialNumber.Cmp(ca1.SerialNumber) == 0 {
		t.Fatal("no new CA certificate")
	}
	c, _ := cfg.GetConfigForClient(&tls.ClientHelloInfo{})
	for _, ca := range []*x509.Certificate{ca1, ca2} {
		if _, err := ca.Verify(x509.VerifyOptions{Roots: c.ClientCAs, CurrentTime: clk.now()}); err != nil {
			t.Errorf("the pool of the client CAs: %v", err)
		}
	}
}

// pemCert parses the first certificate of PEM data.
func pemCert(t *testing.T, b []byte) *x509.Certificate {
	t.Helper()
	certs, err := parseCerts(b)
	if err != nil {
		t.Fatal(err)
	}
	return certs[0]
}

func TestIssueClient(t *testing.T) {
	m, store, dir := newTestManager(t, config.RemoteTLS{Names: []string{"a.example"}})
	before := store.names()
	end := t0.Add(90 * 24 * time.Hour)
	cc, err := m.IssueClient("laptop", testID, end)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(store.names(), before) {
		t.Error("IssueClient wrote to the secret store")
	}
	checkNoKeyFiles(t, dir)
	if !bytes.HasPrefix(cc.KeyPEM, []byte("-----BEGIN PRIVATE KEY-----")) {
		t.Error("the key is not PKCS#8 PEM")
	}
	pair, err := tls.X509KeyPair(cc.CertPEM, cc.KeyPEM)
	if err != nil {
		t.Fatal(err)
	}
	c := pair.Leaf
	if c.Subject.CommonName != "laptop" || !cc.NotAfter.Equal(end) || !c.NotAfter.Equal(end) {
		t.Errorf("certificate %q %v", c.Subject.CommonName, c.NotAfter)
	}
	if len(c.URIs) != 1 || c.URIs[0].String() != "sandpit:token:"+testID {
		t.Errorf("URIs %v", c.URIs)
	}
	if id, found, err := TokenIDFromCert(c); id != testID || !found || err != nil {
		t.Errorf("TokenIDFromCert %q %v %v", id, found, err)
	}
	if len(c.DNSNames) != 0 || len(c.IPAddresses) != 0 {
		t.Errorf("SANs %v %v", c.DNSNames, c.IPAddresses)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(m.CAPEM())
	if _, err := c.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: t0, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Errorf("verify the client certificate: %v", err)
	}
	if _, err := c.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: t0, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err == nil {
		t.Error("the client certificate is valid as a server certificate")
	}
	if _, err := c.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: end.Add(time.Minute), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err == nil {
		t.Error("the client certificate is valid after its end")
	}
	// Two certificates have two keys.
	cc2, err := m.IssueClient("laptop", testID, end)
	if err != nil || bytes.Equal(cc2.KeyPEM, cc.KeyPEM) {
		t.Errorf("a second certificate: %v", err)
	}
	// After the end of the CA, the certificate ends with the CA.
	ca := readPEMCert(t, filepath.Join(dir, CAFile))
	if cc3, err := m.IssueClient("x", testID, ca.NotAfter.Add(time.Hour)); err != nil || !cc3.NotAfter.Equal(ca.NotAfter) {
		t.Errorf("an end after the CA: %v %v", cc3.NotAfter, err)
	}
	for _, bad := range []struct{ name, id string }{{"x", "ABCDEFGHIJKLMNOP"}, {"x", "short"}, {"", testID}, {strings.Repeat("n", 65), testID}} {
		if _, err := m.IssueClient(bad.name, bad.id, end); err == nil {
			t.Errorf("IssueClient(%q, %q) works", bad.name, bad.id)
		}
	}
	if _, err := m.IssueClient("x", testID, t0.Add(-time.Hour)); err == nil {
		t.Error("an end in the past works")
	}
}

func TestTokenIDFromCert(t *testing.T) {
	u := func(s string) *url.URL {
		v, err := url.Parse(s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	cases := []struct {
		name  string
		uris  []*url.URL
		id    string
		found bool
		bad   bool
	}{
		{"none", nil, "", false, false},
		{"other scheme", []*url.URL{u("https://example.com/token:" + testID)}, "", false, false},
		{"one", []*url.URL{TokenURI(testID)}, testID, true, false},
		{"upper-case scheme", []*url.URL{u("SANDPIT:token:" + testID)}, testID, true, false},
		{"two", []*url.URL{TokenURI(testID), TokenURI("bbbbbbbbbbbbbbbb")}, "", true, true},
		{"two same", []*url.URL{TokenURI(testID), TokenURI(testID)}, "", true, true},
		{"bad ID", []*url.URL{TokenURI("ABCDEFGHIJKLMNOP")}, "", true, true},
		{"no prefix", []*url.URL{u("sandpit:" + testID)}, "", true, true},
		{"nil", []*url.URL{nil, TokenURI(testID)}, testID, true, false},
	}
	for _, tc := range cases {
		id, found, err := TokenIDFromCert(&x509.Certificate{URIs: tc.uris})
		if id != tc.id || found != tc.found || (err != nil) != tc.bad {
			t.Errorf("%s: %q %v %v", tc.name, id, found, err)
		}
	}
}

// ownPKI is a CA and a server certificate of the user, in files.
type ownPKI struct {
	dir                     string
	certFile, keyFile       string
	ca                      *x509.Certificate
	caKey                   *ecdsa.PrivateKey
	leaf                    *x509.Certificate
	clientCAFile            string
	clientCA                *x509.Certificate
	chainFile, chainKeyFile string
	intermediate            *x509.Certificate
}

// makeCert signs tmpl with parent and parentKey, or makes it
// self-signed when parent is nil.
func makeCert(t *testing.T, tmpl, parent *x509.Certificate, parentKey *ecdsa.PrivateKey) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key := mustKey(t)
	if parent == nil {
		parent, parentKey = tmpl, key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, parentKey)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c, key
}

func writeKey(t *testing.T, path string, key *ecdsa.PrivateKey, mode os.FileMode) {
	t.Helper()
	p, err := encodeKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, p, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func newOwnPKI(t *testing.T) *ownPKI {
	t.Helper()
	p := &ownPKI{dir: t.TempDir()}
	caTmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "My CA"}, NotBefore: t0.Add(-time.Hour), NotAfter: t0.Add(5 * 365 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	p.ca, p.caKey = makeCert(t, caTmpl, nil, nil)
	leafTmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "server"}, NotBefore: t0.Add(-time.Hour), NotAfter: t0.Add(200 * 24 * time.Hour),
		DNSNames: []string{"*.example.org", "build.example.org"}, IPAddresses: []net.IP{net.ParseIP("192.0.2.7")}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	var leafKey *ecdsa.PrivateKey
	p.leaf, leafKey = makeCert(t, leafTmpl, p.ca, p.caKey)
	p.certFile = filepath.Join(p.dir, "server.crt")
	p.keyFile = filepath.Join(p.dir, "server.key")
	if err := os.WriteFile(p.certFile, certsPEM([]*x509.Certificate{p.leaf}), 0o644); err != nil {
		t.Fatal(err)
	}
	writeKey(t, p.keyFile, leafKey, 0o600)

	// A chain: leaf, intermediate, in one file.
	interTmpl := &x509.Certificate{SerialNumber: big.NewInt(3), Subject: pkix.Name{CommonName: "My intermediate"}, NotBefore: t0.Add(-time.Hour), NotAfter: t0.Add(365 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	var interKey *ecdsa.PrivateKey
	p.intermediate, interKey = makeCert(t, interTmpl, p.ca, p.caKey)
	chainLeafTmpl := &x509.Certificate{SerialNumber: big.NewInt(4), Subject: pkix.Name{CommonName: "chain"}, NotBefore: t0.Add(-time.Hour), NotAfter: t0.Add(100 * 24 * time.Hour),
		DNSNames: []string{"chain.example.org"}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	chainLeaf, chainKey := makeCert(t, chainLeafTmpl, p.intermediate, interKey)
	p.chainFile = filepath.Join(p.dir, "chain.crt")
	p.chainKeyFile = filepath.Join(p.dir, "chain.key")
	if err := os.WriteFile(p.chainFile, certsPEM([]*x509.Certificate{chainLeaf, p.intermediate}), 0o644); err != nil {
		t.Fatal(err)
	}
	writeKey(t, p.chainKeyFile, chainKey, 0o600)

	clientCATmpl := &x509.Certificate{SerialNumber: big.NewInt(5), Subject: pkix.Name{CommonName: "My client CA"}, NotBefore: t0.Add(-time.Hour), NotAfter: t0.Add(5 * 365 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	p.clientCA, _ = makeCert(t, clientCATmpl, nil, nil)
	p.clientCAFile = filepath.Join(p.dir, "clients.crt")
	if err := os.WriteFile(p.clientCAFile, certsPEM([]*x509.Certificate{p.clientCA}), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestOwnServerCertificate(t *testing.T) {
	p := newOwnPKI(t)
	m, store, dir := newTestManager(t, config.RemoteTLS{CertFile: p.certFile, KeyFile: p.keyFile})
	if got := store.names(); !slices.Equal(got, []string{"system/" + CAKeyName}) {
		t.Errorf("store writes %v", got)
	}
	if _, err := os.Stat(filepath.Join(dir, ServerFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the daemon wrote %s: %v", ServerFile, err)
	}
	checkNoKeyFiles(t, dir)
	info := m.Info()
	ca := readPEMCert(t, filepath.Join(dir, CAFile))
	sum := sha256.Sum256(ca.Raw)
	leafSum := sha256.Sum256(p.leaf.Raw)
	if !info.Custom || !info.CanIssue || !info.ServerNotAfter.Equal(p.leaf.NotAfter) || info.ClientCASHA256 != hex.EncodeToString(sum[:]) ||
		info.ServerSHA256 != hex.EncodeToString(leafSum[:]) ||
		!slices.Equal(info.Names, []string{"*.example.org", "build.example.org", "192.0.2.7"}) {
		t.Errorf("info %+v", info)
	}
	if h := m.HostName(); h != "build.example.org" {
		t.Errorf("host name %q", h)
	}
	// With no chain in the file, the bundle trusts the certificate
	// itself.
	if !bytes.Equal(m.CAPEM(), certsPEM([]*x509.Certificate{p.leaf})) {
		t.Error("CAPEM is not the server certificate")
	}
	c, _ := m.ServerConfig().GetCertificate(&tls.ClientHelloInfo{})
	if !bytes.Equal(c.Certificate[0], p.leaf.Raw) {
		t.Error("GetCertificate does not give the certificate of the file")
	}
	// No renewal for your own certificate.
	m.now = func() time.Time { return p.leaf.NotAfter.Add(-time.Hour) }
	if c2, _ := m.ServerConfig().GetCertificate(&tls.ClientHelloInfo{}); !bytes.Equal(c2.Certificate[0], p.leaf.Raw) {
		t.Error("the daemon replaced your own certificate")
	}
	if _, err := m.IssueClient("laptop", testID, time.Time{}); err != nil {
		t.Errorf("IssueClient with your own server certificate: %v", err)
	}

	// A chain: the bundle trusts the last certificate of the chain.
	m2, _, _ := newTestManager(t, config.RemoteTLS{CertFile: p.chainFile, KeyFile: p.chainKeyFile})
	if !bytes.Equal(m2.CAPEM(), certsPEM([]*x509.Certificate{p.intermediate})) {
		t.Error("CAPEM is not the last certificate of the chain")
	}
	c3, _ := m2.ServerConfig().GetCertificate(&tls.ClientHelloInfo{})
	if len(c3.Certificate) != 2 {
		t.Errorf("the server sends %d certificates, want the chain", len(c3.Certificate))
	}
	if h := m2.HostName(); h != "chain.example.org" {
		t.Errorf("host name %q", h)
	}
}

func TestOwnClientCA(t *testing.T) {
	p := newOwnPKI(t)
	m, _, dir := newTestManager(t, config.RemoteTLS{ClientCAFile: p.clientCAFile, Names: []string{"a.example"}})
	info := m.Info()
	sum := sha256.Sum256(p.clientCA.Raw)
	if !info.Custom || info.CanIssue || info.ClientCASHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("info %+v", info)
	}
	if _, err := m.IssueClient("laptop", testID, time.Time{}); !errors.Is(err, ErrOwnClientCA) {
		t.Errorf("IssueClient: %v", err)
	}
	// The daemon still makes the server certificate.
	srv := readPEMCert(t, filepath.Join(dir, ServerFile))
	ca := readPEMCert(t, filepath.Join(dir, CAFile))
	if err := srv.CheckSignatureFrom(ca); err != nil {
		t.Error(err)
	}
	if _, err := p.clientCA.Verify(x509.VerifyOptions{Roots: m.ServerConfig().ClientCAs, CurrentTime: t0}); err != nil {
		t.Errorf("the pool does not have your own client CA: %v", err)
	}
	if _, err := ca.Verify(x509.VerifyOptions{Roots: m.ServerConfig().ClientCAs, CurrentTime: t0}); err == nil {
		t.Error("the pool has the Sandpit remote CA")
	}
}

// TestOwnClientCAAfterCARenewal checks that a renewal of the Sandpit
// remote CA while the daemon runs keeps your own client CA as the only
// client CA.
func TestOwnClientCAAfterCARenewal(t *testing.T) {
	p := newOwnPKI(t)
	clk := &clock{t: t0}
	dir := t.TempDir()
	m, err := New(Options{Store: secrets.NewMemory(), Dir: dir, Settings: config.RemoteTLS{ClientCAFile: p.clientCAFile, Names: []string{"a.example"}}, Now: clk.now})
	if err != nil {
		t.Fatal(err)
	}
	cfg := m.ServerConfig()
	ca1 := readPEMCert(t, filepath.Join(dir, CAFile))
	clk.set(ca1.NotAfter.Add(-10 * 24 * time.Hour))
	if _, err := cfg.GetCertificate(&tls.ClientHelloInfo{}); err != nil {
		t.Fatal(err)
	}
	ca2 := readPEMCert(t, filepath.Join(dir, CAFile))
	if ca2.SerialNumber.Cmp(ca1.SerialNumber) == 0 {
		t.Fatal("no new CA certificate")
	}
	c, _ := cfg.GetConfigForClient(&tls.ClientHelloInfo{})
	for _, ca := range []*x509.Certificate{ca1, ca2} {
		if _, err := ca.Verify(x509.VerifyOptions{Roots: c.ClientCAs, CurrentTime: clk.now()}); err == nil {
			t.Errorf("the pool of the client CAs has the Sandpit remote CA %v", ca.SerialNumber)
		}
	}
	if _, err := p.clientCA.Verify(x509.VerifyOptions{Roots: c.ClientCAs, CurrentTime: t0}); err != nil {
		t.Errorf("the pool does not have your own client CA: %v", err)
	}
	sum := sha256.Sum256(p.clientCA.Raw)
	if info := m.Info(); info.ClientCASHA256 != hex.EncodeToString(sum[:]) || info.CanIssue {
		t.Errorf("info %+v", info)
	}
	if !bytes.Equal(m.CAPEM(), certsPEM([]*x509.Certificate{ca2})) {
		t.Error("CAPEM does not have the new CA certificate")
	}
}

func TestAllOwnFilesNeedNoStore(t *testing.T) {
	p := newOwnPKI(t)
	dir := filepath.Join(t.TempDir(), "remote-tls")
	m, err := New(Options{Dir: dir, Settings: config.RemoteTLS{CertFile: p.certFile, KeyFile: p.keyFile, ClientCAFile: p.clientCAFile}, Now: func() time.Time { return t0 }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the folder exists: %v", err)
	}
	if info := m.Info(); !info.Custom || info.CanIssue {
		t.Errorf("info %+v", info)
	}
	if _, err := New(Options{Dir: dir, Settings: config.RemoteTLS{ClientCAFile: p.clientCAFile}}); err == nil {
		t.Error("New with no store works")
	}
	if _, err := New(Options{Store: secrets.NewMemory()}); err == nil {
		t.Error("New with no folder works")
	}
}

func TestOwnFileErrors(t *testing.T) {
	p := newOwnPKI(t)
	bigFile := filepath.Join(p.dir, "big.crt")
	if err := os.WriteFile(bigFile, bytes.Repeat([]byte("A"), MaxFileSize+1), 0o644); err != nil {
		t.Fatal(err)
	}
	expiredTmpl := &x509.Certificate{SerialNumber: big.NewInt(9), DNSNames: []string{"old.example"}, NotBefore: t0.Add(-48 * time.Hour), NotAfter: t0.Add(-time.Hour)}
	expired, expiredKey := makeCert(t, expiredTmpl, p.ca, p.caKey)
	expiredFile := filepath.Join(p.dir, "expired.crt")
	expiredKeyFile := filepath.Join(p.dir, "expired.key")
	if err := os.WriteFile(expiredFile, certsPEM([]*x509.Certificate{expired}), 0o644); err != nil {
		t.Fatal(err)
	}
	writeKey(t, expiredKeyFile, expiredKey, 0o600)
	keyText, _ := os.ReadFile(p.keyFile)

	cases := []struct {
		name string
		s    config.RemoteTLS
		want string
	}{
		{"key of another certificate", config.RemoteTLS{CertFile: p.certFile, KeyFile: p.chainKeyFile}, "not a valid pair"},
		{"key as certificate", config.RemoteTLS{CertFile: p.keyFile, KeyFile: p.keyFile}, "not a valid pair"},
		{"missing certificate", config.RemoteTLS{CertFile: filepath.Join(p.dir, "none"), KeyFile: p.keyFile}, "remote.tls.cert_file"},
		{"missing key", config.RemoteTLS{CertFile: p.certFile, KeyFile: filepath.Join(p.dir, "none")}, "remote.tls.key_file"},
		{"folder", config.RemoteTLS{CertFile: p.dir, KeyFile: p.keyFile}, "not a regular file"},
		{"too large", config.RemoteTLS{CertFile: bigFile, KeyFile: p.keyFile}, "larger than"},
		{"expired", config.RemoteTLS{CertFile: expiredFile, KeyFile: expiredKeyFile}, "expired"},
		{"client CA is a key", config.RemoteTLS{ClientCAFile: p.keyFile}, "no PEM certificate"},
		{"client CA too large", config.RemoteTLS{ClientCAFile: bigFile}, "larger than"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(Options{Store: secrets.NewMemory(), Dir: t.TempDir(), Settings: tc.s, Now: func() time.Time { return t0 }})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "PRIVATE KEY") || strings.Contains(err.Error(), string(keyText[30:60])) {
				t.Errorf("the error has the key: %v", err)
			}
		})
	}
}

func TestKeyFileModeWarning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no file modes")
	}
	p := newOwnPKI(t)
	if err := os.Chmod(p.keyFile, 0o644); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	_, err := New(Options{Store: secrets.NewMemory(), Dir: t.TempDir(), Settings: config.RemoteTLS{CertFile: p.certFile, KeyFile: p.keyFile},
		Now: func() time.Time { return t0 }, Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "other users can read") || strings.Contains(logs.String(), "PRIVATE KEY") {
		t.Errorf("log %s", logs.String())
	}
}

func TestBadCAKeyStops(t *testing.T) {
	store := secrets.NewMemory()
	if err := store.Set(secrets.ScopeSystem, CAKeyName, []byte("-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n")); err != nil {
		t.Fatal(err)
	}
	_, err := New(Options{Store: store, Dir: t.TempDir(), Settings: config.RemoteTLS{Names: []string{"a.example"}}})
	if err == nil || !strings.Contains(err.Error(), CAKeyName) || strings.Contains(err.Error(), "AAAA") {
		t.Fatalf("error %v", err)
	}
	raw, _ := store.Get(secrets.ScopeSystem, CAKeyName)
	if !bytes.Contains(raw, []byte("AAAA")) {
		t.Error("New replaced the CA key")
	}
}

// handshake connects a TLS client with cfg to a listener with the
// configuration of m. It returns the error of the client after the
// handshake and one read, and the certificates that the server saw.
func handshake(t *testing.T, m *Manager, cfg *tls.Config) ([]*x509.Certificate, error) {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", m.ServerConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	seen := make(chan []*x509.Certificate, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			seen <- nil
			return
		}
		defer c.Close()
		tc := c.(*tls.Conn)
		_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
		if err := tc.Handshake(); err != nil {
			seen <- nil
			return
		}
		_, _ = tc.Write([]byte("ok"))
		seen <- tc.ConnectionState().PeerCertificates
	}()
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: 10 * time.Second}, "tcp", ln.Addr().String(), cfg)
	if err == nil {
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		_, err = io.ReadFull(c, make([]byte, 2))
		c.Close()
	}
	return <-seen, err
}

func TestHandshake(t *testing.T) {
	// Real time: the TLS stack checks the certificates at the time now.
	m, err := New(Options{Store: secrets.NewMemory(), Dir: t.TempDir(), Settings: config.RemoteTLS{Names: []string{"127.0.0.1"}}})
	if err != nil {
		t.Fatal(err)
	}
	cc, err := m.IssueClient("laptop", testID, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair(cc.CertPEM, cc.KeyPEM)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(m.CAPEM())
	good := &tls.Config{RootCAs: roots, Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS13, ServerName: m.HostName(), NextProtos: []string{"http/1.1"}}

	peers, err := handshake(t, m, good)
	if err != nil || len(peers) != 1 {
		t.Fatalf("handshake: %v", err)
	}
	if id, found, err := TokenIDFromCert(peers[0]); id != testID || !found || err != nil {
		t.Errorf("the server sees %q %v %v", id, found, err)
	}

	noCert := good.Clone()
	noCert.Certificates = nil
	if _, err := handshake(t, m, noCert); err == nil {
		t.Error("a client with no certificate connects")
	}

	other, err := New(Options{Store: secrets.NewMemory(), Dir: t.TempDir(), Settings: config.RemoteTLS{Names: []string{"127.0.0.1"}}})
	if err != nil {
		t.Fatal(err)
	}
	occ, err := other.IssueClient("laptop", testID, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	opair, _ := tls.X509KeyPair(occ.CertPEM, occ.KeyPEM)
	otherCA := good.Clone()
	otherCA.Certificates = []tls.Certificate{opair}
	if _, err := handshake(t, m, otherCA); err == nil {
		t.Error("a client certificate of another CA connects")
	}

	tls12 := good.Clone()
	tls12.MinVersion, tls12.MaxVersion = tls.VersionTLS12, tls.VersionTLS12
	if _, err := handshake(t, m, tls12); err == nil {
		t.Error("a TLS 1.2 client connects")
	}

	wrongName := good.Clone()
	wrongName.ServerName = "other.example"
	if _, err := handshake(t, m, wrongName); err == nil {
		t.Error("the client accepts the server certificate for another name")
	}
}
