package remotetls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

// authority is the Sandpit remote CA. Its key never changes. Its
// certificate changes at a renewal.
type authority struct {
	key *ecdsa.PrivateKey

	mu   sync.Mutex
	cert *x509.Certificate
}

// loadOrCreateCA loads the key of the CA from the store, or makes a new
// key and keeps it in the store. It loads the CA certificate of the
// folder, or makes a new one for the key when the file is missing, does
// not match the key, or has less than RenewBefore left.
func loadOrCreateCA(store secrets.Store, dir string, now time.Time) (*authority, error) {
	key, err := loadKey(store, CAKeyName)
	if err != nil {
		// Do not replace the key: a new key stops all client bundles.
		return nil, fmt.Errorf("remote TLS: the key of the Sandpit remote CA in the secret store (%s) is not valid: %w; remove it to make a new CA, then make new client bundles", CAKeyName, err)
	}
	if key == nil {
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, fmt.Errorf("remote TLS: make the key of the CA: %w", err)
		}
		if err := storeKey(store, CAKeyName, key); err != nil {
			return nil, err
		}
	}
	a := &authority{key: key}
	if cert := readCACert(joinPath(dir, CAFile), key, now); cert != nil {
		a.cert = cert
		return a, nil
	}
	if err := a.renew(dir, now); err != nil {
		return nil, err
	}
	return a, nil
}

// readCACert returns the CA certificate in path when it is a valid CA
// certificate for key with at least RenewBefore left, or nil.
func readCACert(path string, key *ecdsa.PrivateKey, now time.Time) *x509.Certificate {
	certs, err := readCertFile(path, CAFile)
	if err != nil {
		return nil
	}
	cert := certs[0]
	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	if !ok || !pub.Equal(&key.PublicKey) {
		return nil
	}
	if !cert.IsCA || !cert.BasicConstraintsValid || cert.KeyUsage&x509.KeyUsageCertSign == 0 {
		return nil
	}
	if now.Before(cert.NotBefore) || cert.NotAfter.Before(now.Add(RenewBefore)) {
		return nil
	}
	if cert.CheckSignatureFrom(cert) != nil {
		return nil
	}
	return cert
}

// current returns the CA certificate.
func (a *authority) current() *x509.Certificate {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cert
}

// certPEM returns the CA certificate in PEM form.
func (a *authority) certPEM() []byte {
	return certsPEM([]*x509.Certificate{a.current()})
}

// renew makes a new CA certificate for the same key and the same name,
// and writes it to the folder. The certificates that the old one signed
// stay valid with the new one.
func (a *authority) renew(dir string, now time.Time) error {
	serial, err := randomSerial()
	if err != nil {
		return err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "Sandpit Remote CA " + keyTag(&a.key.PublicKey),
			Organization: []string{"Sandpit"},
		},
		NotBefore:             now.Add(-backdate),
		NotAfter:              now.Add(CAValidity),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
		// Go makes the SubjectKeyId from the public key, so a new
		// certificate for the same key has the same ID.
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &a.key.PublicKey, a.key)
	if err != nil {
		return fmt.Errorf("remote TLS: make the CA certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return fmt.Errorf("remote TLS: make the CA certificate: %w", err)
	}
	if err := writeCertFile(joinPath(dir, CAFile), certsPEM([]*x509.Certificate{cert})); err != nil {
		return err
	}
	a.mu.Lock()
	a.cert = cert
	a.mu.Unlock()
	return nil
}

// issueServer makes a server certificate for names with a new key. The
// certificate is valid for ServerValidity, but not after the end of the
// CA certificate.
func (a *authority) issueServer(names []string, now time.Time) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	if len(names) == 0 {
		return nil, nil, errors.New("remote TLS: the server certificate has no names")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("remote TLS: make the key of the server certificate: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, nil, err
	}
	notAfter := now.Add(ServerValidity)
	if caEnd := a.current().NotAfter; notAfter.After(caEnd) {
		notAfter = caEnd
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: names[0], Organization: []string{"Sandpit"}},
		NotBefore:    now.Add(-backdate),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	for _, n := range names {
		if ip, err := netip.ParseAddr(n); err == nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, net.IP(ip.Unmap().AsSlice()))
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, n)
		}
	}
	cert, err := a.sign(tmpl, &key.PublicKey)
	if err != nil {
		return nil, nil, fmt.Errorf("remote TLS: make the server certificate: %w", err)
	}
	return cert, key, nil
}

// issueClient makes a client certificate with the URI SAN of the token.
func (a *authority) issueClient(name, tokenID string, now, notAfter time.Time) (ClientCert, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return ClientCert{}, fmt.Errorf("remote TLS: make the key of the client certificate: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return ClientCert{}, err
	}
	caEnd := a.current().NotAfter
	if notAfter.IsZero() || notAfter.After(caEnd) {
		notAfter = caEnd
	}
	if !notAfter.After(now) {
		return ClientCert{}, errors.New("remote TLS: the end of the client certificate is not in the future")
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: name, Organization: []string{"Sandpit"}},
		NotBefore:    now.Add(-backdate),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		URIs:         []*url.URL{TokenURI(tokenID)},
	}
	cert, err := a.sign(tmpl, &key.PublicKey)
	if err != nil {
		return ClientCert{}, fmt.Errorf("remote TLS: make the client certificate: %w", err)
	}
	keyPEM, err := encodeKey(key)
	if err != nil {
		return ClientCert{}, err
	}
	return ClientCert{CertPEM: certsPEM([]*x509.Certificate{cert}), KeyPEM: keyPEM, NotAfter: cert.NotAfter}, nil
}

// sign signs tmpl for pub with the CA.
func (a *authority) sign(tmpl *x509.Certificate, pub *ecdsa.PublicKey) (*x509.Certificate, error) {
	parent := a.current()
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, pub, a.key)
	if err != nil {
		return nil, err
	}
	return x509.ParseCertificate(der)
}

// keyTag returns a short tag of a public key for the name of the CA, so
// that the CAs of two hosts have different names.
func keyTag(pub *ecdsa.PublicKey) string {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return "0"
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:4])
}

// randomSerial returns a random positive serial number of 127 bits.
func randomSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 127)
	n, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return nil, fmt.Errorf("remote TLS: make a serial number: %w", err)
	}
	return n.Add(n, big.NewInt(1)), nil
}

// loadKey reads a key from the store. It returns nil and no error when
// the store has no key with the name.
func loadKey(store secrets.Store, name string) (*ecdsa.PrivateKey, error) {
	raw, err := store.Get(secrets.ScopeSystem, name)
	if errors.Is(err, secrets.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s from the secret store: %w", name, err)
	}
	defer clear(raw)
	return parseKey(raw)
}

// storeKey keeps a key in the store, in PKCS#8 PEM form.
func storeKey(store secrets.Store, name string, key *ecdsa.PrivateKey) error {
	p, err := encodeKey(key)
	if err != nil {
		return err
	}
	err = store.Set(secrets.ScopeSystem, name, p)
	clear(p)
	if err != nil {
		return fmt.Errorf("remote TLS: keep %s in the secret store: %w", name, err)
	}
	return nil
}

// encodeKey returns key in PKCS#8 PEM form.
func encodeKey(key *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, errors.New("remote TLS: cannot encode a key")
	}
	p := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	clear(der)
	return p, nil
}

// parseKey reads a PKCS#8 PEM ECDSA P-256 key. Its errors never contain
// key bytes.
func parseKey(raw []byte) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(raw)
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, errors.New("not a PKCS#8 PEM block")
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	clear(block.Bytes)
	if err != nil {
		return nil, errors.New("not a PKCS#8 private key")
	}
	ek, ok := k.(*ecdsa.PrivateKey)
	if !ok || ek.Curve != elliptic.P256() {
		return nil, errors.New("not an ECDSA P-256 key")
	}
	return ek, nil
}

// maxCerts is the largest number of certificates in one file.
const maxCerts = 64

// parseCerts reads the CERTIFICATE blocks of PEM data. It skips the
// blocks of other types, so that it never reads a key. It needs at least
// one certificate.
func parseCerts(data []byte) ([]*x509.Certificate, error) {
	var out []*x509.Certificate
	rest := data
	for len(rest) > 0 {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			clear(block.Bytes)
			continue
		}
		if len(out) == maxCerts {
			return nil, fmt.Errorf("the file has more than %d certificates", maxCerts)
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("certificate %d is not valid", len(out)+1)
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil, errors.New("the file has no PEM certificate")
	}
	return out, nil
}

// certsPEM returns certs in PEM form.
func certsPEM(certs []*x509.Certificate) []byte {
	var out []byte
	for _, c := range certs {
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})...)
	}
	return out
}

// serverNames returns the names of the server certificate: the names of
// the settings, or the host name. It makes each name canonical and
// removes the copies.
func serverNames(names []string, hostname func() (string, error)) ([]string, error) {
	var out []string
	add := func(n string) {
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	for _, n := range names {
		if ip, err := netip.ParseAddr(n); err == nil && ip.Zone() == "" {
			add(ip.Unmap().String())
			continue
		}
		n = strings.TrimSuffix(strings.ToLower(n), ".")
		if !validDNSName(n) {
			return nil, fmt.Errorf("remote TLS: remote.tls.names has a name that is not a DNS name or an IP address: %q", shortText(n))
		}
		add(n)
	}
	if len(out) > 0 {
		return out, nil
	}
	if hostname == nil {
		hostname = os.Hostname
	}
	h, err := hostname()
	h = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
	if err != nil || !validDNSName(h) {
		return []string{"localhost"}, nil
	}
	return []string{h}, nil
}

// serverCertNames returns the DNS names and the IP addresses of a
// certificate.
func serverCertNames(c *x509.Certificate) []string {
	out := slices.Clone(c.DNSNames)
	for _, ip := range c.IPAddresses {
		if a, ok := netip.AddrFromSlice(ip); ok {
			out = append(out, a.Unmap().String())
		}
	}
	return out
}

// sameNames tells if a and b have the same names, in any order.
func sameNames(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(slices.Compact(a), slices.Compact(b))
}

// hasServerAuth tells if a certificate can be a TLS server certificate.
func hasServerAuth(c *x509.Certificate) bool {
	if len(c.ExtKeyUsage) == 0 {
		return true
	}
	return slices.Contains(c.ExtKeyUsage, x509.ExtKeyUsageServerAuth) || slices.Contains(c.ExtKeyUsage, x509.ExtKeyUsageAny)
}

// validDNSName tells if s is a DNS name: labels of 1 to 63 letters,
// digits and "-" that do not start or end with "-", at most 253
// characters, and a last label that is not all digits.
func validDNSName(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	labels := strings.Split(s, ".")
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return strings.Trim(labels[len(labels)-1], "0123456789") != ""
}

// shortText makes a text safe to show in an error: printable ASCII only,
// at most 64 characters.
func shortText(s string) string {
	var b strings.Builder
	for _, c := range s {
		if b.Len() >= 64 {
			b.WriteString("...")
			break
		}
		if c < 0x20 || c >= 0x7f {
			c = '?'
		}
		b.WriteRune(c)
	}
	return b.String()
}
