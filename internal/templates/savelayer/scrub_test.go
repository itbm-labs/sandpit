package savelayer

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"strings"
	"testing"
	"time"
)

type testCA struct {
	der []byte
	pem string
}

// newTestCA makes a self-signed CA certificate with the common name cn.
func newTestCA(t testing.TB, cn string) testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(42),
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
	return testCA{der: der, pem: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))}
}

// realBundle reads the CA bundle of the host. It skips the test when the
// host has none.
func realBundle(t *testing.T) []byte {
	t.Helper()
	for _, p := range []string{"/etc/ssl/certs/ca-certificates.crt", "/etc/pki/tls/certs/ca-bundle.crt", "/etc/ssl/cert.pem"} {
		b, err := os.ReadFile(p)
		if err == nil && bytes.Count(b, []byte("-----BEGIN CERTIFICATE-----")) > 10 {
			return b
		}
	}
	t.Skip("this host has no CA bundle")
	return nil
}

// addSection adds the CA as sandpit-init does (addToBundle in the guest
// agent).
func addSection(bundle []byte, caPEM string) []byte {
	out := bytes.Clone(bundle)
	if len(out) > 0 && out[len(out)-1] != '\n' {
		out = append(out, '\n')
	}
	return append(out, "# BEGIN Sandpit CA (written by sandpit-init)\n"+caPEM+"# END Sandpit CA\n"...)
}

// insertAt puts text before the n-th PEM block of the bundle, as
// update-ca-certificates does when it makes the bundle from all
// certificates.
func insertAt(bundle []byte, n int, text string) []byte {
	idx := 0
	for i := 0; i < n; i++ {
		k := bytes.Index(bundle[idx:], []byte("-----END CERTIFICATE-----\n"))
		if k < 0 {
			break
		}
		idx += k + len("-----END CERTIFICATE-----\n")
	}
	return append(append(bytes.Clone(bundle[:idx]), text...), bundle[idx:]...)
}

func TestCABundleScrubberReal(t *testing.T) {
	bundle := realBundle(t)
	ca := newTestCA(t, "Sandpit Local CA agent")
	other := newTestCA(t, "Upstream proxy CA")
	s := CABundleScrubber([][]byte{ca.der, other.der})
	trusted := pem.EncodeToMemory(&pem.Block{Type: "TRUSTED CERTIFICATE", Bytes: append(bytes.Clone(ca.der), 0x30, 0x00)})
	tests := []struct {
		name string
		in   []byte
	}{
		{"sandpit-init section", addSection(bundle, ca.pem)},
		{"two CAs in the section", addSection(bundle, ca.pem+other.pem)},
		{"update-ca-certificates", insertAt(bundle, 7, ca.pem)},
		{"fedora label", insertAt(bundle, 3, "# Sandpit Local CA agent\n"+ca.pem)},
		{"both", addSection(insertAt(bundle, 12, ca.pem), ca.pem)},
		{"trusted certificate", insertAt(bundle, 5, string(trusted))},
		{"section with no end", append(bytes.Clone(bundle), "# BEGIN Sandpit CA (written by sandpit-init)\n"+ca.pem...)},
		{"unchanged", bundle},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if !s.Match("/etc/ssl/certs/ca-certificates.crt") {
				t.Fatal("no match")
			}
			out, drop := s.Scrub("/etc/ssl/certs/ca-certificates.crt", tc.in)
			if drop {
				t.Fatal("the bundle was dropped")
			}
			if !bytes.Equal(out, bundle) {
				t.Errorf("the scrubbed bundle is not the original bundle (%d bytes, want %d)", len(out), len(bundle))
			}
		})
	}
	// Scrub does not change its input.
	in := addSection(bundle, ca.pem)
	keep := bytes.Clone(in)
	s.Scrub("/etc/ssl/cert.pem", in)
	if !bytes.Equal(in, keep) {
		t.Error("Scrub changed its input")
	}
}

func TestCABundleScrubberDrops(t *testing.T) {
	ca := newTestCA(t, "Sandpit Local CA agent")
	s := CABundleScrubber([][]byte{ca.der})
	// A bundle with only the Sandpit CA, which sandpit-init made.
	only := addSection(nil, ca.pem)
	if _, drop := s.Scrub("/etc/ssl/certs/ca-certificates.crt", only); !drop {
		t.Error("a bundle with only the CA was not dropped")
	}
	// A Java key store holds the DER bytes.
	jks := append(append([]byte("\xfe\xed\xfe\xed\x00\x00\x00\x02"), ca.der...), 0, 1, 2)
	if _, drop := s.Scrub("/etc/ssl/certs/java/cacerts", jks); !drop {
		t.Error("a key store with the CA was not dropped")
	}
	// An empty file stays.
	if out, drop := s.Scrub("/etc/ssl/certs/empty.pem", nil); drop || len(out) != 0 {
		t.Errorf("empty file: %q, %v", out, drop)
	}
	// Other certificates stay.
	other := newTestCA(t, "Other")
	if out, drop := s.Scrub("/etc/ssl/cert.pem", []byte(other.pem)); drop || string(out) != other.pem {
		t.Errorf("other certificate: %q, %v", out, drop)
	}
	// A label line of another certificate stays.
	in := "# Other\n" + other.pem + "# Not the label\n" + ca.pem
	if out, _ := s.Scrub("/etc/ssl/cert.pem", []byte(in)); string(out) != "# Other\n"+other.pem+"# Not the label\n" {
		t.Errorf("labels: %q", out)
	}
	// A broken PEM block stays.
	broken := "-----BEGIN CERTIFICATE-----\nnot base64 !!\n-----END CERTIFICATE-----\n-----BEGIN CERTIFICATE-----\n"
	if out, _ := s.Scrub("/etc/ssl/cert.pem", []byte(broken)); string(out) != broken {
		t.Errorf("broken PEM: %q", out)
	}
}

func TestCABundleMatch(t *testing.T) {
	s := CABundleScrubber(nil)
	for p, want := range map[string]bool{
		"/etc/ssl/certs/ca-certificates.crt":                true,
		"/etc/pki/tls/certs/ca-bundle.crt":                  true,
		"/etc/ssl/cert.pem":                                 true,
		"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem": true,
		"/etc/pki/ca-trust/extracted/java/cacerts":          true,
		"/etc/ssl/certs/java/cacerts":                       true,
		"/opt/venv/lib/certifi/cert.pem":                    true,
		"/home/agent/ca-bundle.crt":                         true,
		"/etc/ssl/private/key.pem":                          false,
		"/home/agent/notes.txt":                             false,
		"/etc/ssl/certsx/a":                                 false,
	} {
		if got := s.Match(p); got != want {
			t.Errorf("Match(%q) = %v, want %v", p, got, want)
		}
	}
	l := s.(LinkScrubber)
	for _, tc := range []struct {
		path, link string
		want       bool
	}{
		{"/etc/ssl/certs/0a1b2c3d.0", "sandpit.pem", true},
		{"/etc/ssl/certs/sandpit.pem", "/usr/local/share/ca-certificates/sandpit.crt", true},
		{"/etc/pki/ca-trust/extracted/pem/directory-hash/1234abcd.0", "../../../source/anchors/sandpit.pem", true},
		{"/etc/ssl/certs/0a1b2c3d.0", "ca-cert-sandpit.pem", true},
		{"/etc/ssl/certs/0a1b2c3d.0", "ISRG_Root_X1.pem", false},
		{"/home/agent/link", "sandpit.pem", false},
	} {
		if got := l.DropLink(tc.path, tc.link); got != tc.want {
			t.Errorf("DropLink(%q, %q) = %v, want %v", tc.path, tc.link, got, tc.want)
		}
	}
}

func TestGitIdentityScrubber(t *testing.T) {
	s := GitIdentityScrubber("/home/agent/", "Host User", "host@example.com")
	if !s.Match("/home/agent/.gitconfig") || s.Match("/root/.gitconfig") || s.Match("/home/agent/.gitconfig2") {
		t.Fatal("Match")
	}
	const ident = "[user]\n\tname = \"Host User\"\n\temail = \"host@example.com\"\n"
	tests := []struct {
		name, in, want string
		drop           bool
	}{
		{"only the identity", ident, "", true},
		{"after a template file", "[core]\n\tautocrlf = false\n" + ident, "[core]\n\tautocrlf = false\n", false},
		{"after a file with no new line", "[core]\n\tx = 1\n" + ident, "[core]\n\tx = 1\n", false},
		{"other user values stay", "[user]\n\tname = Other\n\temail = host@example.com\n", "[user]\n\tname = Other\n", false},
		{"other keys stay", "[user]\n\tsigningkey = ABC\n\tname = \"Host User\"\n", "[user]\n\tsigningkey = ABC\n", false},
		{"no identity", "[core]\n\tx = 1\n", "[core]\n\tx = 1\n", false},
		{"other section", "[author]\n\tname = \"Host User\"\n", "[author]\n\tname = \"Host User\"\n", false},
		{"subsection", "[user \"x\"]\n\tname = Host User\n", "[user \"x\"]\n\tname = Host User\n", false},
		{"case and spaces", "[User]\n  NAME=Host User   \n  Email = host@example.com # comment\n[alias]\n\tco = checkout\n",
			"[alias]\n\tco = checkout\n", false},
		{"escapes", "[user]\n\tname = \"Host \\\"User\\\"\"\n", "[user]\n\tname = \"Host \\\"User\\\"\"\n", false},
		{"empty user section stays when nothing changed", "[user]\n[core]\n", "[user]\n[core]\n", false},
		{"two identities", ident + "[core]\n\tx = 1\n" + ident, "[core]\n\tx = 1\n", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out, drop := s.Scrub("/home/agent/.gitconfig", []byte(tc.in))
			if drop != tc.drop || (!drop && string(out) != tc.want) {
				t.Errorf("Scrub = %q, %v; want %q, %v", out, drop, tc.want, tc.drop)
			}
		})
	}
	// Control characters: sandpit-init drops them when it writes the
	// value.
	s = GitIdentityScrubber("/home/agent", "Host\nUser", "")
	if _, drop := s.Scrub("/home/agent/.gitconfig", []byte("[user]\n\tname = \"HostUser\"\n")); !drop {
		t.Error("a name with a control character was not removed")
	}
	// No identity, or a home that is not absolute: no file.
	if GitIdentityScrubber("/home/agent", "", "").Match("/home/agent/.gitconfig") {
		t.Error("Match with no identity")
	}
	if GitIdentityScrubber("home/agent", "a", "b").Match("/home/agent/.gitconfig") {
		t.Error("Match with a relative home")
	}
}

func TestMarkerFileScrubber(t *testing.T) {
	const p = "/etc/docker/certs.d/_default/hosts.toml"
	s := MarkerFileScrubber(p, "# sandpit-init mirror")
	if !s.Match(p) || s.Match("/etc/docker/certs.d/other/hosts.toml") {
		t.Fatal("Match")
	}
	if _, drop := s.Scrub(p, []byte("# sandpit-init mirror\nserver = \"http://x\"\n")); !drop {
		t.Error("the marked file was not dropped")
	}
	in := []byte("server = \"https://mine\"\n")
	if out, drop := s.Scrub(p, in); drop || !bytes.Equal(out, in) {
		t.Errorf("unmarked file: %q, %v", out, drop)
	}
	if _, drop := MarkerFileScrubber(p, "").Scrub(p, in); !drop {
		t.Error("an empty marker did not drop the file")
	}
	if MarkerFileScrubber("relative/path", "x").Match("/relative/path") {
		t.Error("Match with a relative path")
	}
	if !MarkerFileScrubber("/etc//x/../hosts", "m").Match("/etc/hosts") {
		t.Error("the path is not clean")
	}
}

func TestGitValue(t *testing.T) {
	for in, want := range map[string]string{
		` plain `:              " plain ",
		` "quoted # not" # c`:  " quoted # not ",
		`a\tb\nc`:              "a\tb\nc",
		`"x\"y\\z"`:            `x"y\z`,
		`semi;colon`:           "semi",
		strings.Repeat("a", 5): "aaaaa",
	} {
		if got := gitValue(in); got != want {
			t.Errorf("gitValue(%q) = %q, want %q", in, got, want)
		}
	}
}
