package clienttest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"sync"
	"time"
	"weak"

	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The remote access of the fake daemon. By default the remote socket is
// on and the TLS listener is off, as in a daemon with no remote.tls
// settings. SetRemoteAccess sets the answer of GetRemoteAccess.
//
// With the TLS listener on, CreateTLSClient makes a token of the fake and
// a client certificate with the URI SAN sandpit:token:<token ID>. A CA of
// the fake signs the certificate (RemoteCAPEM). As the API describes,
// CreateTLSClient answers 409 conflict when the TLS listener is off or
// when the settings give your own certificate files (Tls.Custom). The
// fake has no TLS listener.

// remoteFakeState is the remote access data of one fake daemon.
type remoteFakeState struct {
	mu     sync.Mutex
	access api.RemoteAccess
	caKey  *ecdsa.PrivateKey
	ca     *x509.Certificate
}

// remoteFakeStates holds the remote access data of each fake daemon, as
// tokenFakeStates does.
var remoteFakeStates struct {
	mu sync.Mutex
	m  map[weak.Pointer[Server]]*remoteFakeState
}

// remoteState returns the remote access data of s. It makes the data on
// the first call.
func (s *Server) remoteState() *remoteFakeState {
	wp := weak.Make(s)
	remoteFakeStates.mu.Lock()
	defer remoteFakeStates.mu.Unlock()
	if st := remoteFakeStates.m[wp]; st != nil {
		return st
	}
	if remoteFakeStates.m == nil {
		remoteFakeStates.m = map[weak.Pointer[Server]]*remoteFakeState{}
	}
	st := &remoteFakeState{access: api.RemoteAccess{Ssh: api.RemoteSSHAccess{Enabled: true}}}
	remoteFakeStates.m[wp] = st
	runtime.AddCleanup(s, func(wp weak.Pointer[Server]) {
		remoteFakeStates.mu.Lock()
		delete(remoteFakeStates.m, wp)
		remoteFakeStates.mu.Unlock()
	}, wp)
	return st
}

// SetRemoteAccess sets the answer of GetRemoteAccess. Tls.Enabled turns
// on CreateTLSClient. The bundles of CreateTLSClient have the first name
// of Tls.Names (or localhost) and the port of Tls.Listen (or 7443) as
// their host.
func (s *Server) SetRemoteAccess(ra api.RemoteAccess) {
	st := s.remoteState()
	st.mu.Lock()
	st.access = ra
	st.mu.Unlock()
}

// RemoteCAPEM returns the CA certificate of the fake in PEM form. It signs
// the client certificates of CreateTLSClient.
func (s *Server) RemoteCAPEM() ([]byte, error) {
	st := s.remoteState()
	st.mu.Lock()
	defer st.mu.Unlock()
	if err := st.ensureCALocked(); err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: st.ca.Raw}), nil
}

// ensureCALocked makes the CA of the fake on the first call.
func (st *remoteFakeState) ensureCALocked() error {
	if st.ca != nil {
		return nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Sandpit fake remote CA", Organization: []string{"Sandpit"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(10 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	ca, err := x509.ParseCertificate(der)
	if err != nil {
		return err
	}
	st.caKey, st.ca = key, ca
	return nil
}

// issueLocked makes a client certificate for the token tokenID. It returns
// the certificate and its key in PEM form.
func (st *remoteFakeState) issueLocked(name, tokenID string, notAfter time.Time) (certPEM, keyPEM []byte, end time.Time, err error) {
	if err := st.ensureCALocked(); err != nil {
		return nil, nil, time.Time{}, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 64))
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	if notAfter.IsZero() || notAfter.After(st.ca.NotAfter) {
		notAfter = st.ca.NotAfter
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial.Add(serial, big.NewInt(2)),
		Subject:      pkix.Name{CommonName: name, Organization: []string{"Sandpit"}},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		URIs:         []*url.URL{{Scheme: "sandpit", Opaque: "token:" + tokenID}},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, st.ca, &key.PublicKey, st.caKey)
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	kd, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kd}), cert.NotAfter, nil
}

// bundleHost returns the tcp:// host of the bundles of ra.
func bundleHost(ra api.RemoteAccess) string {
	host, port := "localhost", "7443"
	if ra.Tls.Names != nil {
		for _, n := range *ra.Tls.Names {
			if n != "" && n[0] != '*' {
				host = n
				break
			}
		}
	}
	if ra.Tls.Listen != nil {
		if _, p, err := net.SplitHostPort(*ra.Tls.Listen); err == nil && p != "" && p != "0" {
			port = p
		}
	}
	return "tcp://" + net.JoinHostPort(host, port)
}

// GetRemoteAccess implements api.ServerInterface.
func (s *Server) GetRemoteAccess(w http.ResponseWriter, _ *http.Request) {
	st := s.remoteState()
	st.mu.Lock()
	ra := st.access
	st.mu.Unlock()
	writeJSON(w, http.StatusOK, ra)
}

// CreateTLSClient implements api.ServerInterface. It gives the token value
// and the private key only in this answer, as the daemon does.
func (s *Server) CreateTLSClient(w http.ResponseWriter, r *http.Request, _ api.CreateTLSClientParams) {
	var body api.TLSClientCreate
	if !decodeKitBody(w, r, &body) {
		return
	}
	rs := s.remoteState()
	rs.mu.Lock()
	ra := rs.access
	rs.mu.Unlock()
	if !ra.Tls.Enabled {
		writeError(w, http.StatusConflict, "conflict", "the TLS listener is off",
			"Set remote.tls.listen in the settings, for example 0.0.0.0:7443. Then restart the daemon. If it is set, look at the daemon log.")
		return
	}
	if ra.Tls.Custom {
		writeError(w, http.StatusConflict, "conflict", "the daemon uses your own client CA (remote.tls.client_ca_file), so it cannot make client certificates",
			"Sign a client certificate with your own CA. Then make a token for it with: sandpit token create NAME")
		return
	}
	scope, err := tokens.ParseScope(string(body.Scope))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "scope must be read, run or admin",
			`For example {"name": "laptop", "scope": "run"}.`)
		return
	}
	expiresIn, err := tokens.ExpiryFromSeconds(body.ExpiresIn)
	if err != nil {
		writeAPIError(w, tokenAPIError(err))
		return
	}
	ts := s.tokenState()
	ts.mu.Lock()
	tok, value, err := ts.store.Create(tokens.CreateOptions{
		Name:        body.Name,
		Scope:       scope,
		Description: "TLS client bundle",
		ExpiresIn:   expiresIn,
		Roots:       deref(body.Roots),
	})
	if err == nil {
		ts.issued[tok.ID] = true
	}
	ts.mu.Unlock()
	if err != nil {
		writeAPIError(w, tokenAPIError(err))
		return
	}
	rs.mu.Lock()
	certPEM, keyPEM, end, err := rs.issueLocked(tok.Name, tok.ID, tok.ExpiresAt)
	var caPEM []byte
	if err == nil {
		caPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: rs.ca.Raw})
	}
	rs.mu.Unlock()
	if err != nil {
		ts.mu.Lock()
		_, _ = ts.store.Revoke(tok.ID)
		ts.mu.Unlock()
		writeError(w, http.StatusInternalServerError, "internal", fmt.Sprintf("cannot make the client certificate: %v", err), "")
		return
	}
	writeJSON(w, http.StatusCreated, api.TLSClientBundle{
		Format:   api.TLSClientBundleFormatV1,
		Name:     tok.Name,
		Host:     bundleHost(ra),
		CaPem:    string(caPEM),
		CertPem:  string(certPEM),
		KeyPem:   string(keyPEM),
		NotAfter: end,
		Token:    api.TokenCreated{Token: fakeAPIToken(tok), Value: value},
	})
}
