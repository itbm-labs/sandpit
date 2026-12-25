//go:build linux

package agent

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

func testCAPEM(t *testing.T, cn string) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func newTestAgent(root string) *agent {
	return &agent{sys: sysRoot(root), log: newLogger(io.Discard)}
}

func TestInstallCADebian(t *testing.T) {
	root := t.TempDir()
	a := newTestAgent(root)
	ca := testCAPEM(t, "Sandpit test CA")
	other := testCAPEM(t, "Public CA")
	writeTestFile(t, a.sys.path(guestproto.CACertPath), string(ca), 0o644)
	writeTestFile(t, a.sys.path("/etc/ssl/certs/ca-certificates.crt"), string(other), 0o644)
	if err := os.MkdirAll(a.sys.path("/usr/local/share/ca-certificates"), 0o755); err != nil {
		t.Fatal(err)
	}
	bundle, _, err := a.installCA()
	if err != nil {
		t.Fatal(err)
	}
	if bundle != "/etc/ssl/certs/ca-certificates.crt" {
		t.Fatalf("bundle %q", bundle)
	}
	if got := readTestFile(t, a.sys.path("/usr/local/share/ca-certificates/sandpit.crt")); got != string(ca) {
		t.Fatal("sandpit.crt has the wrong content")
	}
	first := readTestFile(t, a.sys.path(bundle))
	if !strings.HasPrefix(first, string(other)) || !bundleHas([]byte(first), caCertBlocks(ca)) {
		t.Fatalf("bad bundle:\n%s", first)
	}
	// A second boot does not add the CA again.
	if _, _, err := a.installCA(); err != nil {
		t.Fatal(err)
	}
	if again := readTestFile(t, a.sys.path(bundle)); again != first {
		t.Fatal("the second run changed the bundle")
	}
	// A new CA replaces the old one.
	ca2 := testCAPEM(t, "Sandpit test CA 2")
	writeTestFile(t, a.sys.path(guestproto.CACertPath), string(ca2), 0o644)
	if _, _, err := a.installCA(); err != nil {
		t.Fatal(err)
	}
	third := readTestFile(t, a.sys.path(bundle))
	if bundleHas([]byte(third), caCertBlocks(ca)) || !bundleHas([]byte(third), caCertBlocks(ca2)) || strings.Count(third, caMarkBegin) != 1 {
		t.Fatalf("bad bundle after the CA change:\n%s", third)
	}
}

func TestInstallCARHEL(t *testing.T) {
	root := t.TempDir()
	a := newTestAgent(root)
	ca := testCAPEM(t, "Sandpit test CA")
	writeTestFile(t, a.sys.path(guestproto.CACertPath), string(ca), 0o644)
	writeTestFile(t, a.sys.path("/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem"), string(testCAPEM(t, "Public")), 0o644)
	if err := os.MkdirAll(a.sys.path("/etc/pki/ca-trust/source/anchors"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(a.sys.path("/etc/pki/tls/certs"), 0o755); err != nil {
		t.Fatal(err)
	}
	// RHEL links ca-bundle.crt to the extracted bundle.
	if err := os.Symlink("../../ca-trust/extracted/pem/tls-ca-bundle.pem", a.sys.path("/etc/pki/tls/certs/ca-bundle.crt")); err != nil {
		t.Fatal(err)
	}
	bundle, _, err := a.installCA()
	if err != nil {
		t.Fatal(err)
	}
	if bundle != "/etc/pki/tls/certs/ca-bundle.crt" {
		t.Fatalf("bundle %q", bundle)
	}
	if got := readTestFile(t, a.sys.path("/etc/pki/ca-trust/source/anchors/sandpit.pem")); got != string(ca) {
		t.Fatal("bad anchor")
	}
	data := readTestFile(t, a.sys.path("/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem"))
	if strings.Count(data, caMarkBegin) != 1 {
		t.Fatalf("the CA is not in the bundle once:\n%s", data)
	}
	if fi, err := os.Lstat(a.sys.path("/etc/pki/tls/certs/ca-bundle.crt")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the link was replaced")
	}
}

func TestInstallCAAlpineLinkedBundles(t *testing.T) {
	root := t.TempDir()
	a := newTestAgent(root)
	ca := testCAPEM(t, "Sandpit test CA")
	writeTestFile(t, a.sys.path(guestproto.CACertPath), string(ca), 0o644)
	writeTestFile(t, a.sys.path("/etc/ssl/certs/ca-certificates.crt"), string(testCAPEM(t, "Public")), 0o644)
	if err := os.Symlink("certs/ca-certificates.crt", a.sys.path("/etc/ssl/cert.pem")); err != nil {
		t.Fatal(err)
	}
	bundle, _, err := a.installCA()
	if err != nil {
		t.Fatal(err)
	}
	if bundle != "/etc/ssl/certs/ca-certificates.crt" {
		t.Fatalf("bundle %q", bundle)
	}
	if data := readTestFile(t, a.sys.path(bundle)); strings.Count(data, caMarkBegin) != 1 {
		t.Fatalf("the CA is not in the bundle once:\n%s", data)
	}
}

func TestInstallCANoBundle(t *testing.T) {
	root := t.TempDir()
	a := newTestAgent(root)
	ca := testCAPEM(t, "Sandpit test CA")
	writeTestFile(t, a.sys.path(guestproto.CACertPath), string(ca), 0o644)
	bundle, _, err := a.installCA()
	if err != nil {
		t.Fatal(err)
	}
	if bundle != "/etc/ssl/certs/ca-certificates.crt" {
		t.Fatalf("bundle %q", bundle)
	}
	data := readTestFile(t, a.sys.path(bundle))
	if certs := caCertBlocks([]byte(data)); len(certs) != 1 || !bundleHas([]byte(data), caCertBlocks(ca)) {
		t.Fatalf("bad bundle:\n%s", data)
	}
}

func TestInstallCABadPEM(t *testing.T) {
	root := t.TempDir()
	a := newTestAgent(root)
	writeTestFile(t, a.sys.path(guestproto.CACertPath), "not a certificate", 0o644)
	if _, _, err := a.installCA(); err == nil {
		t.Fatal("no error")
	}
}

func TestCAEnv(t *testing.T) {
	m := caEnv("/etc/ssl/certs/ca-certificates.crt")
	if m["NODE_EXTRA_CA_CERTS"] != guestproto.CACertPath || m["SSL_CERT_FILE"] != "/etc/ssl/certs/ca-certificates.crt" ||
		m["REQUESTS_CA_BUNDLE"] == "" || m["CURL_CA_BUNDLE"] == "" || m["GIT_SSL_CAINFO"] == "" {
		t.Fatalf("bad env %v", m)
	}
	if m := caEnv(""); len(m) != 1 {
		t.Fatalf("bad env with no bundle %v", m)
	}
}
