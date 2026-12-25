//go:build linux

package agent

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/cryptobyte"
	"golang.org/x/crypto/cryptobyte/asn1"
)

// nameAttr is one attribute of a test name.
type nameAttr struct {
	oid   []byte // the content of the object identifier
	tag   asn1.Tag
	value string
}

var (
	oidCN     = []byte{0x55, 0x04, 0x03}
	oidOrg    = []byte{0x55, 0x04, 0x0a}
	oidOU     = []byte{0x55, 0x04, 0x0b}
	oidSerial = []byte{0x55, 0x04, 0x05}
)

// testName makes a DER name. Each item of rdns is one RDN set.
func testName(t testing.TB, rdns ...[]nameAttr) []byte {
	t.Helper()
	var b cryptobyte.Builder
	b.AddASN1(asn1.SEQUENCE, func(b *cryptobyte.Builder) {
		for _, rdn := range rdns {
			b.AddASN1(asn1.SET, func(b *cryptobyte.Builder) {
				for _, a := range rdn {
					b.AddASN1(asn1.SEQUENCE, func(b *cryptobyte.Builder) {
						b.AddASN1(asn1.OBJECT_IDENTIFIER, func(b *cryptobyte.Builder) { b.AddBytes(a.oid) })
						b.AddASN1(a.tag, func(b *cryptobyte.Builder) { b.AddBytes([]byte(a.value)) })
					})
				}
			})
		}
	})
	der, err := b.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return der
}

// testNames are names with each rule of the canonical form, and the value
// of "openssl x509 -subject_hash" (OpenSSL 3.0.13) for each one.
func testNames(t testing.TB) map[string]struct {
	name []byte
	hash string
} {
	type row = struct {
		name []byte
		hash string
	}
	return map[string]row{
		"the CA of Sandpit": {testName(t,
			[]nameAttr{{oidOrg, asn1.PrintableString, "Sandpit"}},
			[]nameAttr{{oidCN, asn1.PrintableString, "Sandpit Local CA dev"}}), "d1b6b96a"},
		"no ASCII": {testName(t,
			[]nameAttr{{oidOrg, asn1.PrintableString, "Sandpit"}},
			[]nameAttr{{oidCN, asn1.UTF8String, "Sandpit Local CA Zo\u00eb \u00c4"}}), "266c8b12"},
		"white space and case": {testName(t,
			[]nameAttr{{oidCN, asn1.UTF8String, " \t My   ROOT\n\vCA  "}}), "5f7a059f"},
		"other string types": {testName(t,
			[]nameAttr{{oidCN, asn1.T61String, "Caf\xe9 CA"}},
			[]nameAttr{{oidOrg, asn1BMPString, "\x00A\x00 \x00 \x04\x10"}},
			[]nameAttr{{oidOU, asn1UniversalString, "\x00\x00\x00B\x00\x01\xf6\x00"}},
			[]nameAttr{{oidSerial, asn1.Tag(18), "12  34"}}), "e7864c68"},
		"a set with more values": {testName(t,
			[]nameAttr{{oidCN, asn1.PrintableString, "Zeta"}, {oidOU, asn1.PrintableString, "A"}, {oidOrg, asn1.IA5String, "BB"}}), "b6b26c86"},
	}
}

// testNameCert makes a self-signed certificate with the DER name.
func testNameCert(t testing.TB, name []byte) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), RawSubject: name,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func opensslSubjectHash(t *testing.T, certPEM []byte) string {
	t.Helper()
	cmd := exec.Command("openssl", "x509", "-noout", "-subject_hash")
	cmd.Stdin = strings.NewReader(string(certPEM))
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("openssl x509 -subject_hash: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func TestSubjectHash(t *testing.T) {
	_, noOpenSSL := exec.LookPath("openssl")
	for what, tc := range testNames(t) {
		h, err := subjectHash(tc.name)
		if err != nil {
			t.Errorf("%s: %v", what, err)
			continue
		}
		if got := fmt.Sprintf("%08x", h); got != tc.hash {
			t.Errorf("%s: hash %s, want %s", what, got, tc.hash)
		}
		if noOpenSSL == nil {
			if want := opensslSubjectHash(t, testNameCert(t, tc.name)); fmt.Sprintf("%08x", h) != want {
				t.Errorf("%s: hash %08x, openssl gives %s", what, h, want)
			}
		}
	}
}

// TestSubjectHashSystemCAs compares the hash of each CA certificate of the
// host with the hash of openssl.
func TestSubjectHashSystemCAs(t *testing.T) {
	if testing.Short() {
		t.Skip("runs openssl for each CA of the host")
	}
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("no openssl")
	}
	data, err := os.ReadFile("/etc/ssl/certs/ca-certificates.crt")
	if err != nil {
		t.Skip("no CA bundle on the host")
	}
	n := 0
	for _, der := range caCertBlocks(data) {
		c, err := x509.ParseCertificate(der)
		if err != nil {
			continue
		}
		h, err := subjectHash(c.RawSubject)
		if err != nil {
			t.Errorf("%s: %v", c.Subject, err)
			continue
		}
		if want := opensslSubjectHash(t, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})); fmt.Sprintf("%08x", h) != want {
			t.Errorf("%s: hash %08x, openssl gives %s", c.Subject, h, want)
		}
		n++
	}
	t.Logf("compared %d certificates", n)
}

func TestSubjectHashBadName(t *testing.T) {
	good := testName(t, []nameAttr{{oidCN, asn1.PrintableString, "x"}})
	for what, name := range map[string][]byte{
		"empty":         nil,
		"cut":           good[:len(good)-1],
		"trailing data": append(append([]byte{}, good...), 0),
		"empty set":     testName(t, []nameAttr{}),
		"bad UTF-8":     testName(t, []nameAttr{{oidCN, asn1.UTF8String, "\xff"}}),
		"half a BMP":    testName(t, []nameAttr{{oidCN, asn1BMPString, "\x00A\x00"}}),
		"a surrogate":   testName(t, []nameAttr{{oidCN, asn1BMPString, "\xd8\x00"}}),
	} {
		if h, err := subjectHash(name); err == nil {
			t.Errorf("%s: hash %08x, want an error", what, h)
		}
	}
}
