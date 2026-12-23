// Package remotetls keeps the certificates of the TLS listener of the
// daemon (the remote.tls settings).
//
// The TLS listener uses TLS 1.3 only, and each client must send a client
// certificate. A Manager gives the TLS configuration of the listener
// (ServerConfig), and makes the client certificates of the client bundles
// (IssueClient).
//
// By default the daemon has its own CA: the Sandpit remote CA, with an
// ECDSA P-256 key. It signs the server certificate of the listener and the
// client certificates. The CA certificate is valid for 10 years. The server
// certificate is valid for one year, and has the names of the settings
// (remote.tls.names), or the host name. The Manager makes a new server
// certificate, with a new key, when the old one has less than RenewBefore
// left, or when the names change. It makes a new CA certificate with the
// same key when the old one has less than RenewBefore left, so that the
// client certificates stay valid.
//
// The private keys stay in the secret store (scope secrets.ScopeSystem,
// names CAKeyName and ServerKeyName). The folder of the Manager
// (paths.Paths.RemoteTLSDir) holds only the public certificates: CAFile
// and ServerFile. The private key of a client certificate goes only into
// the result of IssueClient. The Manager does not keep it.
//
// The settings can give your own files: a server certificate and its key
// (remote.tls.cert_file and remote.tls.key_file), and a CA for the client
// certificates (remote.tls.client_ca_file). With your own client CA, the
// daemon cannot make client certificates: IssueClient returns
// ErrOwnClientCA.
//
// A client certificate that the daemon makes has the URI SAN
// sandpit:token:<token ID> (TokenURI). The daemon then accepts only the
// token with this ID on a connection with the certificate.
//
// No error and no log message of this package has a private key.
package remotetls

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// Names of the private keys in the secret store (scope
// secrets.ScopeSystem).
const (
	// CAKeyName is the name of the key of the Sandpit remote CA.
	CAKeyName = "remote-tls-ca-key"
	// ServerKeyName is the name of the key of the server certificate
	// that the daemon makes.
	ServerKeyName = "remote-tls-server-key"
)

// Names of the files in the folder of the Manager. Each file holds one
// public certificate in PEM form, with mode 0644.
const (
	// CAFile is the certificate of the Sandpit remote CA.
	CAFile = "ca.pem"
	// ServerFile is the server certificate that the daemon makes.
	ServerFile = "server.pem"
)

// Lifetimes and limits.
const (
	// CAValidity is the lifetime of the certificate of the Sandpit
	// remote CA.
	CAValidity = 10 * 365 * 24 * time.Hour
	// ServerValidity is the lifetime of the server certificate that the
	// daemon makes.
	ServerValidity = 365 * 24 * time.Hour
	// RenewBefore is the time before its end when the Manager makes a
	// new certificate.
	RenewBefore = 30 * 24 * time.Hour
	// MaxFileSize is the largest certificate or key file that the
	// Manager reads.
	MaxFileSize = 1 << 20
	// backdate allows for clocks that are a little slow.
	backdate = time.Hour
	// retryRenew is the time between two attempts to make a server
	// certificate after a failure, while the daemon runs.
	retryRenew = time.Hour
)

// The URI SAN of a client certificate: TokenURIScheme:TokenURIPrefix<id>.
const (
	TokenURIScheme = "sandpit"
	TokenURIPrefix = "token:"
)

// tokenIDLength is the length of a token ID (tokens.IDLength).
const tokenIDLength = 16

// ErrOwnClientCA tells that the settings give your own client CA, so the
// daemon cannot make client certificates.
var ErrOwnClientCA = errors.New("the daemon uses your own client CA (remote.tls.client_ca_file), so it cannot make client certificates")

// Options configure a Manager.
type Options struct {
	// Store keeps the private keys of the Sandpit remote CA and of the
	// server certificate, in the scope secrets.ScopeSystem. It is not
	// necessary when the settings give your own server certificate and
	// your own client CA.
	Store secrets.Store
	// Dir is the folder of the public certificates
	// (paths.Paths.RemoteTLSDir). The Manager makes it with mode 0700.
	Dir string
	// Settings are the remote.tls settings. The daemon reads them only
	// at its start.
	Settings config.RemoteTLS
	// Now returns the time. Nil means time.Now.
	Now func() time.Time
	// Hostname returns the name of the host, for the server certificate
	// when Settings has no names. Nil means os.Hostname.
	Hostname func() (string, error)
	// Logger gets the messages of the Manager. Nil means no messages.
	Logger *slog.Logger
}

// Info describes the certificates of the TLS listener.
type Info struct {
	// Names are the DNS names and the IP addresses of the server
	// certificate.
	Names []string
	// ClientCASHA256 is the SHA-256 fingerprint of the client CA
	// certificate (the first one of your own client CA file), in
	// lower-case hexadecimal.
	ClientCASHA256 string
	// ServerNotAfter is the end of the server certificate.
	ServerNotAfter time.Time
	// ServerSHA256 is the SHA-256 fingerprint of the server certificate
	// (the leaf certificate), in lower-case hexadecimal. A client can
	// compare it with the certificate that the TLS listener shows.
	ServerSHA256 string
	// Custom is true when the settings give your own certificate files.
	Custom bool
	// CanIssue is true when the daemon can make client certificates.
	CanIssue bool
}

// ClientCert is a client certificate that IssueClient made.
type ClientCert struct {
	// CertPEM is the client certificate.
	CertPEM []byte
	// KeyPEM is its private key, in PKCS#8 PEM form. Do not log it.
	KeyPEM []byte
	// NotAfter is the end of the certificate.
	NotAfter time.Time
}

// Manager keeps the certificates of the TLS listener. It is safe for
// concurrent use.
type Manager struct {
	opts Options
	now  func() time.Time
	log  *slog.Logger

	// names are the names of the server certificate.
	names []string
	// custom is true when the settings give your own files.
	custom bool

	// ca is the Sandpit remote CA, or nil when the settings give your
	// own server certificate and your own client CA.
	ca *authority
	// clientCAs verify the client certificates.
	clientCAs *x509.CertPool
	// clientCA is the client CA certificate of the fingerprint.
	clientCA *x509.Certificate
	// ownClientCA is true with remote.tls.client_ca_file.
	ownClientCA bool

	mu sync.Mutex
	// server is the server certificate, with its Leaf.
	server *tls.Certificate
	// serverCAPEM is the CA of the server certificate, for the client
	// bundles.
	serverCAPEM []byte
	// ownServer is true with remote.tls.cert_file.
	ownServer bool
	// nextRenew is the earliest time for a new attempt after a failed
	// renewal.
	nextRenew time.Time
}

// New loads the certificates, and makes the missing ones. It makes a new
// server certificate or CA certificate when the old one has less than
// RenewBefore left.
func New(opts Options) (*Manager, error) {
	if opts.Dir == "" {
		return nil, errors.New("remote TLS: no certificate folder")
	}
	m := &Manager{opts: opts, now: opts.Now, log: opts.Logger}
	if m.now == nil {
		m.now = time.Now
	}
	if m.log == nil {
		m.log = slog.New(slog.DiscardHandler)
	}
	s := opts.Settings
	m.custom = s.CertFile != "" || s.KeyFile != "" || s.ClientCAFile != ""
	m.ownServer = s.CertFile != ""
	m.ownClientCA = s.ClientCAFile != ""
	now := m.now()

	if !m.ownServer || !m.ownClientCA {
		if opts.Store == nil {
			return nil, errors.New("remote TLS: no secret store for the keys of the Sandpit remote CA")
		}
		if err := ensureDir(opts.Dir); err != nil {
			return nil, err
		}
		ca, err := loadOrCreateCA(opts.Store, opts.Dir, now)
		if err != nil {
			return nil, err
		}
		m.ca = ca
	}

	if m.ownClientCA {
		certs, err := readCertFile(s.ClientCAFile, "remote.tls.client_ca_file")
		if err != nil {
			return nil, err
		}
		m.clientCAs = x509.NewCertPool()
		for _, c := range certs {
			m.clientCAs.AddCert(c)
		}
		m.clientCA = certs[0]
	} else {
		m.clientCAs = x509.NewCertPool()
		m.clientCAs.AddCert(m.ca.current())
		m.clientCA = m.ca.current()
	}

	if m.ownServer {
		if err := m.loadOwnServer(s.CertFile, s.KeyFile); err != nil {
			return nil, err
		}
		return m, nil
	}
	names, err := serverNames(s.Names, opts.Hostname)
	if err != nil {
		return nil, err
	}
	m.names = names
	m.serverCAPEM = m.ca.certPEM()
	if err := m.loadOrMakeServer(now); err != nil {
		return nil, err
	}
	return m, nil
}

// ServerConfig returns the TLS configuration of the listener: TLS 1.3
// only, HTTP/1.1, and a client certificate that the client CA signed. A
// server certificate that the daemon made and that has less than
// RenewBefore left is renewed at the next handshake.
func (m *Manager) ServerConfig() *tls.Config {
	cfg := &tls.Config{
		MinVersion:     tls.VersionTLS13,
		NextProtos:     []string{"http/1.1"},
		ClientAuth:     tls.RequireAndVerifyClientCert,
		ClientCAs:      m.clientPool(),
		GetCertificate: m.getCertificate,
	}
	// A renewal of the CA certificate changes the pool of the client
	// CAs. Each handshake gets the pool of the time.
	base := cfg.Clone()
	cfg.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) {
		c := base.Clone()
		c.ClientCAs = m.clientPool()
		return c, nil
	}
	return cfg
}

// clientPool returns the pool of the client CAs.
func (m *Manager) clientPool() *x509.CertPool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.clientCAs
}

// getCertificate is the GetCertificate function of ServerConfig.
func (m *Manager) getCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if !m.ownServer && m.server.Leaf.NotAfter.Before(now.Add(RenewBefore)) && !now.Before(m.nextRenew) {
		if err := m.renewServerLocked(now); err != nil {
			m.nextRenew = now.Add(retryRenew)
			m.log.Error("cannot make a new server certificate for the TLS listener; the old one stays", "not_after", m.server.Leaf.NotAfter, "error", err)
		}
	}
	return m.server, nil
}

// CAPEM returns the CA of the server certificate in PEM form, for the
// field ca_pem of a client bundle. With your own server certificate, it
// is the last certificate of the chain in remote.tls.cert_file, or the
// server certificate itself when the file has no chain.
func (m *Manager) CAPEM() []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]byte(nil), m.serverCAPEM...)
}

// Info describes the certificates.
func (m *Manager) Info() Info {
	m.mu.Lock()
	defer m.mu.Unlock()
	sum := sha256.Sum256(m.clientCA.Raw)
	server := sha256.Sum256(m.server.Leaf.Raw)
	names := slices.Clone(m.names)
	if m.ownServer {
		names = serverCertNames(m.server.Leaf)
	}
	return Info{
		Names:          names,
		ClientCASHA256: hex.EncodeToString(sum[:]),
		ServerNotAfter: m.server.Leaf.NotAfter,
		ServerSHA256:   hex.EncodeToString(server[:]),
		Custom:         m.custom,
		CanIssue:       !m.ownClientCA,
	}
}

// HostName returns the name for the tcp:// host of a client bundle: the
// first name of the server certificate, or with your own server
// certificate, its first name that is not a wildcard name.
func (m *Manager) HostName() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.ownServer {
		return m.names[0]
	}
	for _, n := range serverCertNames(m.server.Leaf) {
		if !strings.HasPrefix(n, "*") {
			return n
		}
	}
	return "localhost"
}

// IssueClient makes a client certificate for the token with the ID
// tokenID. name is the common name of the certificate. The certificate
// ends at notAfter, or at the end of the CA certificate when that is
// earlier or when notAfter is zero. The result has the private key: the
// Manager does not keep it. With your own client CA, IssueClient returns
// ErrOwnClientCA.
func (m *Manager) IssueClient(name, tokenID string, notAfter time.Time) (ClientCert, error) {
	if m.ownClientCA {
		return ClientCert{}, ErrOwnClientCA
	}
	if !validTokenID(tokenID) {
		return ClientCert{}, errors.New("remote TLS: the token ID is not valid")
	}
	if name == "" || len(name) > 64 {
		return ClientCert{}, errors.New("remote TLS: the name of a client certificate has 1 to 64 characters")
	}
	m.mu.Lock()
	ca := m.ca
	m.mu.Unlock()
	return ca.issueClient(name, tokenID, m.now(), notAfter)
}

// TokenURI returns the URI SAN of a client certificate for the token
// with the ID id: sandpit:token:<id>.
func TokenURI(id string) *url.URL {
	return &url.URL{Scheme: TokenURIScheme, Opaque: TokenURIPrefix + id}
}

// TokenIDFromCert returns the token ID in the URI SAN sandpit:token:<id>
// of a client certificate. found is false when the certificate has no
// URI SAN with the scheme sandpit. A certificate with more than one such
// URI SAN, or with one that has no valid token ID, gives an error: it
// must not authenticate.
func TokenIDFromCert(cert *x509.Certificate) (id string, found bool, err error) {
	for _, u := range cert.URIs {
		if u == nil || !strings.EqualFold(u.Scheme, TokenURIScheme) {
			continue
		}
		v, ok := strings.CutPrefix(u.Opaque, TokenURIPrefix)
		if found {
			return "", true, errors.New("the certificate has more than one sandpit URI")
		}
		if !ok || !validTokenID(v) {
			return "", true, errors.New("the sandpit URI of the certificate has no valid token ID")
		}
		id, found = v, true
	}
	return id, found, nil
}

// validTokenID tells if s has the form of a token ID: 16 characters of
// lower-case base32.
func validTokenID(s string) bool {
	if len(s) != tokenIDLength {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('a' <= c && c <= 'z' || '2' <= c && c <= '7') {
			return false
		}
	}
	return true
}

// loadOwnServer reads your own server certificate and its key.
func (m *Manager) loadOwnServer(certFile, keyFile string) error {
	certPEM, err := readLimited(certFile, "remote.tls.cert_file")
	if err != nil {
		return err
	}
	keyPEM, err := readKeyFile(keyFile, m.log)
	if err != nil {
		return err
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	clear(keyPEM)
	if err != nil {
		// The errors of crypto/tls tell what is wrong, never the key.
		return fmt.Errorf("remote TLS: remote.tls.cert_file and remote.tls.key_file are not a valid pair: %w", err)
	}
	chain, err := parseCerts(certPEM)
	if err != nil {
		return fmt.Errorf("remote TLS: remote.tls.cert_file: %w", err)
	}
	cert.Leaf = chain[0]
	now := m.now()
	if now.After(cert.Leaf.NotAfter) {
		return fmt.Errorf("remote TLS: the certificate in remote.tls.cert_file expired at %s", cert.Leaf.NotAfter.UTC().Format(time.RFC3339))
	}
	if cert.Leaf.NotAfter.Before(now.Add(RenewBefore)) {
		m.log.Warn("the certificate in remote.tls.cert_file ends soon; replace it, then restart the daemon", "not_after", cert.Leaf.NotAfter)
	}
	m.server = &cert
	m.serverCAPEM = certsPEM(chain[len(chain)-1:])
	return nil
}

// loadOrMakeServer loads the server certificate of the folder, or makes
// a new one when it is missing, not valid, does not match its key, was
// not signed by the CA, has other names, or has less than RenewBefore
// left.
func (m *Manager) loadOrMakeServer(now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key, err := loadKey(m.opts.Store, ServerKeyName)
	if err == nil && key != nil {
		if cert := m.readServerCert(key, now); cert != nil {
			m.server = cert
			return nil
		}
	}
	if err != nil {
		m.log.Warn("the key of the server certificate in the secret store is not valid; the daemon makes a new one", "error", err)
	}
	return m.renewServerLocked(now)
}

// readServerCert returns the server certificate of the folder when it is
// valid for key, the CA and the names, or nil.
func (m *Manager) readServerCert(key *ecdsa.PrivateKey, now time.Time) *tls.Certificate {
	certs, err := readCertFile(m.serverPath(), ServerFile)
	if err != nil {
		return nil
	}
	leaf := certs[0]
	pub, ok := leaf.PublicKey.(*ecdsa.PublicKey)
	if !ok || !pub.Equal(&key.PublicKey) {
		return nil
	}
	if leaf.CheckSignatureFrom(m.ca.current()) != nil {
		return nil
	}
	if now.Before(leaf.NotBefore) || leaf.NotAfter.Before(now.Add(RenewBefore)) {
		return nil
	}
	if !sameNames(serverCertNames(leaf), m.names) {
		return nil
	}
	if !hasServerAuth(leaf) {
		return nil
	}
	return &tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: leaf}
}

// renewServerLocked makes a new server certificate with a new key. It
// keeps the key in the store before it writes the certificate, so that
// the file never has a certificate of a key that the store does not
// have.
func (m *Manager) renewServerLocked(now time.Time) error {
	if old := m.ca.current(); old.NotAfter.Before(now.Add(RenewBefore)) {
		if err := m.ca.renew(m.opts.Dir, now); err != nil {
			return err
		}
		m.serverCAPEM = m.ca.certPEM()
		// With your own client CA, the Sandpit remote CA signs only the
		// server certificate: the pool of the client CAs stays.
		if !m.ownClientCA {
			// The old certificate stays in the pool until it ends.
			// The client bundles have it, and it has the same key.
			pool := x509.NewCertPool()
			pool.AddCert(old)
			pool.AddCert(m.ca.current())
			m.clientCAs = pool
			m.clientCA = m.ca.current()
		}
	}
	cert, key, err := m.ca.issueServer(m.names, now)
	if err != nil {
		return err
	}
	if err := storeKey(m.opts.Store, ServerKeyName, key); err != nil {
		return err
	}
	if err := writeCertFile(m.serverPath(), certsPEM([]*x509.Certificate{cert})); err != nil {
		return err
	}
	m.server = &tls.Certificate{Certificate: [][]byte{cert.Raw}, PrivateKey: key, Leaf: cert}
	m.log.Info("made a new server certificate for the TLS listener", "names", m.names, "not_after", cert.NotAfter)
	return nil
}

// serverPath returns the path of ServerFile.
func (m *Manager) serverPath() string { return joinPath(m.opts.Dir, ServerFile) }
