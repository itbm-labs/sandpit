package ca

import (
	"container/list"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

// Lifetimes.
const (
	caValidity = 10 * 365 * 24 * time.Hour
	// caRenewBefore makes a new CA certificate (with the same key) when the
	// old one ends in less than this time.
	caRenewBefore = 30 * 24 * time.Hour
	leafValidity  = 24 * time.Hour
	// backdate allows for clocks that are a little slow.
	backdate = time.Hour
	// leafRefresh is the age after which the cache makes a new leaf.
	leafRefresh = 12 * time.Hour
	// maxLeaves limits the cache. The oldest leaf goes first.
	maxLeaves = 4096
)

// clockFloor is a time in the past of each host that runs this code. A
// clock before it is wrong: for example, a computer with no battery for its
// clock starts in the year 1970, and gets the time from the network after
// the daemon starts.
var clockFloor = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// authority is the CA implementation.
type authority struct {
	key      *ecdsa.PrivateKey
	cert     *x509.Certificate
	pemBytes []byte

	now        func() time.Time
	maxEntries int
	// made counts the leaves made, for tests.
	made int

	mu    sync.Mutex
	cache map[string]*list.Element // of *leafEntry
	order *list.List               // the front is the oldest
	calls map[string]*leafCall
}

type leafEntry struct {
	host string
	cert *tls.Certificate
	made time.Time
}

// leafCall is one leaf creation in progress. Other callers for the same
// host wait for it.
type leafCall struct {
	done chan struct{}
	cert *tls.Certificate
	err  error
}

func newAuthority(key *ecdsa.PrivateKey, cert *x509.Certificate) *authority {
	return &authority{
		key:        key,
		cert:       cert,
		pemBytes:   pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}),
		now:        time.Now,
		maxEntries: maxLeaves,
		cache:      make(map[string]*list.Element),
		order:      list.New(),
		calls:      make(map[string]*leafCall),
	}
}

func loadOrCreate(store secrets.Store, certPath string) (*CA, error) {
	a, err := loadOrCreateAt(store, certPath, time.Now())
	if err != nil {
		return nil, err
	}
	return &CA{impl: a}, nil
}

func loadOrCreateAt(store secrets.Store, certPath string, now time.Time) (*authority, error) {
	if store == nil {
		return nil, errors.New("ca: no secret store")
	}
	if certPath == "" {
		return nil, errors.New("ca: no certificate path")
	}
	var key *ecdsa.PrivateKey
	raw, err := store.Get(secrets.ScopeSystem, SecretName)
	switch {
	case err == nil:
		key, err = parseKey(raw)
		clear(raw)
		if err != nil {
			return nil, fmt.Errorf("ca: the CA key in the secret store is not valid: %w", err)
		}
	case errors.Is(err, secrets.ErrNotFound):
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, fmt.Errorf("ca: make key: %w", err)
		}
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return nil, fmt.Errorf("ca: encode key: %w", err)
		}
		p := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
		clear(der)
		err = store.Set(secrets.ScopeSystem, SecretName, p)
		clear(p)
		if err != nil {
			return nil, fmt.Errorf("ca: keep the CA key in the secret store: %w", err)
		}
	default:
		return nil, fmt.Errorf("ca: read the CA key: %w", err)
	}

	cert := readMatchingCert(certPath, key, now)
	if cert == nil {
		cert, err = makeCACert(key, now)
		if err != nil {
			return nil, err
		}
		a := newAuthority(key, cert)
		if err := writeCertFile(certPath, a.pemBytes); err != nil {
			return nil, err
		}
		return a, nil
	}
	return newAuthority(key, cert), nil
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

// readMatchingCert returns the certificate in path if it is a valid CA
// certificate for key. It returns nil if the file is missing or does not
// match.
func readMatchingCert(path string, key *ecdsa.PrivateKey, now time.Time) *x509.Certificate {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	block, _ := pem.Decode(b)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil
	}
	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	if !ok || !pub.Equal(&key.PublicKey) {
		return nil
	}
	if !cert.IsCA || !cert.BasicConstraintsValid || cert.KeyUsage&x509.KeyUsageCertSign == 0 {
		return nil
	}
	if now.Add(caRenewBefore).After(cert.NotAfter) {
		return nil
	}
	if now.Before(cert.NotBefore) && !now.Before(clockFloor) {
		// The clock was in the future when the daemon made the
		// certificate. With a clock before clockFloor, the clock is wrong
		// now, and the certificate stays.
		return nil
	}
	if cert.CheckSignatureFrom(cert) != nil {
		return nil
	}
	return cert
}

func makeCACert(key *ecdsa.PrivateKey, now time.Time) (*x509.Certificate, error) {
	serial, err := randomSerial()
	if err != nil {
		return nil, err
	}
	// With a wrong clock, the certificate must still be valid after the
	// clock is right: the daemon reads it only at its start.
	from := now
	if from.Before(clockFloor) {
		from = clockFloor
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "Sandpit Local CA " + hostUser(),
			Organization: []string{"Sandpit"},
		},
		NotBefore:             now.Add(-backdate),
		NotAfter:              from.Add(caValidity),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
		// SubjectKeyId comes from the public key (Go makes it for a CA),
		// so a new certificate for the same key has the same ID.
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("ca: make CA certificate: %w", err)
	}
	return x509.ParseCertificate(der)
}

// hostUser returns the name of the user for the CA name.
func hostUser() string {
	name := ""
	if u, err := user.Current(); err == nil {
		name = u.Username
	}
	if name == "" {
		name = os.Getenv("USER")
	}
	if name == "" {
		name = strconv.Itoa(os.Getuid())
	}
	// Keep the name printable and short.
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, name)
	if len(name) > 40 {
		name = name[:40]
	}
	return name
}

func randomSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 127)
	n, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return nil, fmt.Errorf("ca: make serial number: %w", err)
	}
	return n.Add(n, big.NewInt(1)), nil
}

// writeCertFile writes the public certificate atomically with mode 0644.
// It makes the folder with mode 0700 if necessary.
func writeCertFile(path string, data []byte) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("ca: make folder %s: %w", dir, err)
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("ca: write certificate: %w", err)
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	if _, err = f.Write(data); err != nil {
		return fmt.Errorf("ca: write certificate: %w", err)
	}
	if err = f.Chmod(0o644); err != nil {
		return fmt.Errorf("ca: write certificate: %w", err)
	}
	if err = f.Sync(); err != nil {
		return fmt.Errorf("ca: write certificate: %w", err)
	}
	if err = f.Close(); err != nil {
		return fmt.Errorf("ca: write certificate: %w", err)
	}
	if err = os.Rename(tmp, path); err != nil {
		return fmt.Errorf("ca: write certificate: %w", err)
	}
	return nil
}

func (a *authority) certPEM() []byte {
	out := make([]byte, len(a.pemBytes))
	copy(out, a.pemBytes)
	return out
}

// normalizeLeafHost checks a host name or IP address from a client (for
// example a TLS server name) and returns its canonical form.
func normalizeLeafHost(host string) (name string, ip net.IP, err error) {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		h = h[1 : len(h)-1]
	}
	if h == "" {
		return "", nil, errors.New("ca: empty host name")
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		if addr.Zone() != "" {
			return "", nil, errors.New("ca: IP address with a zone")
		}
		addr = addr.Unmap()
		return addr.String(), net.IP(addr.AsSlice()), nil
	}
	if len(h) > 253 {
		return "", nil, errors.New("ca: host name is too long")
	}
	for _, l := range strings.Split(h, ".") {
		if l == "" || len(l) > 63 {
			return "", nil, fmt.Errorf("ca: bad host name %q", truncate(host))
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return "", nil, fmt.Errorf("ca: bad host name %q", truncate(host))
			}
		}
	}
	return h, nil, nil
}

func truncate(s string) string {
	if len(s) > 64 {
		return s[:64] + "..."
	}
	return s
}

func (a *authority) leaf(host string) (*tls.Certificate, error) {
	name, ip, err := normalizeLeafHost(host)
	if err != nil {
		return nil, err
	}
	now := a.now()

	a.mu.Lock()
	if el, ok := a.cache[name]; ok {
		e := el.Value.(*leafEntry)
		age := now.Sub(e.made)
		// The age comes from the monotonic clock, so it does not see that
		// the clock of the host went back. A guest refuses a certificate
		// that is not valid yet.
		if age >= 0 && age < leafRefresh && now.Before(e.cert.Leaf.NotAfter) && !now.Before(e.cert.Leaf.NotBefore) {
			a.mu.Unlock()
			return e.cert, nil
		}
	}
	if c, ok := a.calls[name]; ok {
		a.mu.Unlock()
		<-c.done
		return c.cert, c.err
	}
	c := &leafCall{done: make(chan struct{})}
	a.calls[name] = c
	a.made++
	a.mu.Unlock()

	c.cert, c.err = a.makeLeaf(name, ip, now)

	a.mu.Lock()
	delete(a.calls, name)
	if c.err == nil {
		if el, ok := a.cache[name]; ok {
			a.order.Remove(el)
		}
		a.cache[name] = a.order.PushBack(&leafEntry{host: name, cert: c.cert, made: now})
		for a.order.Len() > a.maxEntries {
			old := a.order.Front()
			a.order.Remove(old)
			delete(a.cache, old.Value.(*leafEntry).host)
		}
	}
	a.mu.Unlock()
	close(c.done)
	return c.cert, c.err
}

func (a *authority) makeLeaf(name string, ip net.IP, now time.Time) (*tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("ca: make leaf key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, err
	}
	notAfter := now.Add(leafValidity)
	if notAfter.After(a.cert.NotAfter) {
		notAfter = a.cert.NotAfter
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		NotBefore:             now.Add(-backdate),
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	if len(name) <= 64 {
		tmpl.Subject.CommonName = name
	}
	if ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{name}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, a.cert, &key.PublicKey, a.key)
	if err != nil {
		return nil, fmt.Errorf("ca: make leaf certificate: %w", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("ca: read leaf certificate: %w", err)
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, nil
}

func (a *authority) serverConfig(host string, h2 bool) (*tls.Config, error) {
	if host != "" {
		if _, _, err := normalizeLeafHost(host); err != nil {
			return nil, err
		}
	}
	protos := []string{"http/1.1"}
	if h2 {
		protos = []string{"h2", "http/1.1"}
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: protos,
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			name := hello.ServerName
			if name == "" {
				name = host
			}
			if name == "" {
				return nil, errors.New("ca: the client sent no server name")
			}
			return a.leaf(name)
		},
	}, nil
}
