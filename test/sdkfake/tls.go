package main

import (
	"bytes"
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
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has the TLS listener of the fake. It acts as the TLS listener
// of the daemon: TLS 1.3 only, a client certificate from the CA of the
// fake, and a token in each request. A client certificate has the URI SAN
// sandpit:token:<id>, and the token of a request must have that ID. The
// listener passes each request to the Unix socket of the fake, which
// checks the token and its scope.
//
// The fake makes a new CA, a server certificate and one client
// certificate at each start. They are valid for certLifetime. The client
// bundle (format sandpit-tls-client/1) has the CA certificate, the client
// certificate, its key and the token of the fake.

// certLifetime is how long the certificates of the fake are valid. They
// are valid from one hour before the start, for a clock that is slow.
const certLifetime = 7 * 24 * time.Hour

// maxInfoBody is the largest answer of GET /v1/system/info that the TLS
// listener reads to set the client access.
const maxInfoBody = 1 << 20

// The URI SAN of a client certificate: sandpit:token:<id>.
const (
	certURIScheme      = "sandpit"
	certURITokenPrefix = "token:"
)

// checkTLSAddr checks the --tls address: a loopback IP address or
// localhost, and a port. The fake is a test tool, so it never listens on
// an address that other computers can reach.
func checkTLSAddr(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("the --tls address must be HOST:PORT, for example 127.0.0.1:0")
	}
	if n, err := strconv.Atoi(port); err != nil || n < 0 || n > 65535 {
		return fmt.Errorf("the --tls port must be a number from 0 to 65535")
	}
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("the --tls host must be a loopback address, for example 127.0.0.1, or localhost")
	}
	return nil
}

// testCA is the certificate authority of one run of the fake.
type testCA struct {
	key     *ecdsa.PrivateKey
	cert    *x509.Certificate
	certPEM []byte
}

// randomSerial returns a random serial number of 128 bits.
func randomSerial() (*big.Int, error) {
	return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
}

// newTestCA makes a new ECDSA P-256 CA.
func newTestCA(now time.Time) (*testCA, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "Sandpit SDK fake CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(certLifetime),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &testCA{key: key, cert: cert, certPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}, nil
}

// issue makes a certificate with a new ECDSA P-256 key from tmpl. It
// returns the certificate and the key in PEM form (PKCS #8).
func (ca *testCA) issue(tmpl *x509.Certificate, now time.Time) (certPEM, keyPEM []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	if tmpl.SerialNumber, err = randomSerial(); err != nil {
		return nil, nil, err
	}
	tmpl.NotBefore = now.Add(-time.Hour)
	tmpl.NotAfter = now.Add(certLifetime)
	tmpl.KeyUsage = x509.KeyUsageDigitalSignature
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		return nil, nil, err
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}), nil
}

// serverCert makes the server certificate for localhost, 127.0.0.1, ::1
// and the IP address of the listener.
func (ca *testCA) serverCert(ip net.IP, now time.Time) (tls.Certificate, error) {
	ips := []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback}
	if ip != nil && !ip.Equal(ips[0]) && !ip.Equal(ips[1]) {
		ips = append(ips, ip)
	}
	certPEM, keyPEM, err := ca.issue(&x509.Certificate{
		Subject:     pkix.Name{CommonName: "localhost"},
		DNSNames:    []string{"localhost"},
		IPAddresses: ips,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, now)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.X509KeyPair(certPEM, keyPEM)
}

// clientCert makes the client certificate of the token with this ID.
func (ca *testCA) clientCert(tokenID string, now time.Time) (certPEM, keyPEM []byte, err error) {
	u := &url.URL{Scheme: certURIScheme, Opaque: certURITokenPrefix + tokenID}
	return ca.issue(&x509.Certificate{
		Subject:     pkix.Name{CommonName: fakeTokenName},
		URIs:        []*url.URL{u},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, now)
}

// tlsFront is the TLS listener of the fake.
type tlsFront struct {
	srv *http.Server
	tr  *http.Transport
	// host is the tcp:// host of the listener.
	host string
	// bundle is the client bundle in JSON form. It has a private key and
	// the token value.
	bundle []byte
	errLog *log.Logger
}

// subjectKey is the context key of the subject of the client certificate
// of a request.
type subjectKey struct{}

// startTLS starts the TLS listener on addr. It passes the requests to the
// Unix socket. tok and value are the token of the fake. stderr gets the
// errors of the listener, such as a failed TLS handshake.
func startTLS(addr, socket string, tok api.Token, value string, stderr io.Writer) (*tlsFront, error) {
	now := time.Now()
	ca, err := newTestCA(now)
	if err != nil {
		return nil, fmt.Errorf("make the test CA: %w", err)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	tcpAddr, _ := ln.Addr().(*net.TCPAddr)
	if tcpAddr == nil {
		ln.Close()
		return nil, errors.New("the TLS listener has no TCP address")
	}
	serverCert, err := ca.serverCert(tcpAddr.IP, now)
	if err != nil {
		ln.Close()
		return nil, fmt.Errorf("make the server certificate: %w", err)
	}
	certPEM, keyPEM, err := ca.clientCert(tok.Id, now)
	if err != nil {
		ln.Close()
		return nil, fmt.Errorf("make the client certificate: %w", err)
	}
	f := &tlsFront{
		host:   "tcp://" + net.JoinHostPort(tcpAddr.IP.String(), strconv.Itoa(tcpAddr.Port)),
		errLog: log.New(stderr, "sandpit-sdk-fake: ", 0),
	}
	f.bundle, err = json.MarshalIndent(api.TLSClientBundle{
		Format:   api.TLSClientBundleFormatV1,
		Name:     fakeTokenName,
		Host:     f.host,
		CaPem:    string(ca.certPEM),
		CertPem:  string(certPEM),
		KeyPem:   string(keyPEM),
		NotAfter: now.Add(certLifetime).UTC().Truncate(time.Second),
		Token:    api.TokenCreated{Token: tok, Value: value},
	}, "", "  ")
	if err != nil {
		ln.Close()
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca.cert)
	cfg := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{serverCert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    pool,
		NextProtos:   []string{"http/1.1"},
	}
	f.tr = &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
		DisableCompression:  true,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     30 * time.Second,
	}
	backend := &url.URL{Scheme: "http", Host: "sandpitd"}
	proxy := &httputil.ReverseProxy{
		Rewrite:        func(pr *httputil.ProxyRequest) { pr.SetURL(backend) },
		Transport:      f.tr,
		FlushInterval:  -1,
		ModifyResponse: setClientAccess,
		ErrorLog:       f.errLog,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			f.errLog.Printf("the TLS listener cannot pass a request to the fake daemon: %v", err)
			writeAPIError(w, http.StatusBadGateway, api.Error{Code: "internal", Message: "the TLS listener of the fake cannot reach the fake daemon"})
		},
	}
	f.srv = &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			subject, aerr := checkCertToken(r)
			if aerr != nil {
				writeAPIError(w, http.StatusUnauthorized, *aerr)
				return
			}
			// A request can send its body while the answer streams, for
			// example an import with a progress stream.
			_ = http.NewResponseController(w).EnableFullDuplex()
			proxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), subjectKey{}, subject)))
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ErrorLog:          f.errLog,
		// No HTTP/2: the WebSocket streams of the API need HTTP/1.1.
		TLSNextProto: map[string]func(*http.Server, *tls.Conn, http.Handler){},
	}
	go func() { _ = f.srv.Serve(tls.NewListener(ln, cfg)) }()
	return f, nil
}

// close stops the TLS listener.
func (f *tlsFront) close() {
	_ = f.srv.Close()
	f.tr.CloseIdleConnections()
}

// errNotCertToken is the error of the daemon for a token that does not
// belong to the client certificate.
var errNotCertToken = api.Error{
	Code:    "unauthenticated",
	Message: "the token does not belong to the client certificate",
	Hint:    ptr("Use the token of the client bundle of this certificate."),
}

// checkCertToken checks the URI SAN of the client certificate of r against
// the ID of the token of r. It returns the subject of the certificate.
// The fake daemon behind the listener checks the token itself: a missing,
// bad or unknown token gets its 401 answer.
func checkCertToken(r *http.Request) (string, *api.Error) {
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		// The TLS configuration asks for a certificate, so this does not
		// happen.
		return "", &errNotCertToken
	}
	cert := r.TLS.PeerCertificates[0]
	subject := cert.Subject.String()
	id, found, valid := certTokenID(cert)
	if !valid {
		return "", &errNotCertToken
	}
	values := r.Header.Values("Authorization")
	if !found || len(values) != 1 {
		return subject, nil
	}
	scheme, value, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return subject, nil
	}
	tokenID, _, err := tokens.Parse(strings.TrimLeft(value, " "))
	if err != nil {
		return subject, nil
	}
	if tokenID != id {
		return "", &errNotCertToken
	}
	return subject, nil
}

// certTokenID returns the token ID of the URI SAN sandpit:token:<id> of a
// client certificate, with the rules of the daemon: found is false when
// the certificate has no such URI, and valid is false when it has a bad
// one or more than one.
func certTokenID(cert *x509.Certificate) (id string, found, valid bool) {
	for _, u := range cert.URIs {
		if u == nil || !strings.EqualFold(u.Scheme, certURIScheme) {
			continue
		}
		v, ok := strings.CutPrefix(u.Opaque, certURITokenPrefix)
		if found || !ok || !validTokenID(v) {
			return "", true, false
		}
		id, found = v, true
	}
	return id, found, true
}

// validTokenID tells if s has the form of a token ID: tokens.IDLength
// characters of lower-case base32.
func validTokenID(s string) bool {
	if len(s) != tokens.IDLength {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !('a' <= c && c <= 'z' || '2' <= c && c <= '7') {
			return false
		}
	}
	return true
}

// setClientAccess changes the client access of the answer of GET
// /v1/system/info to the TLS listener, as the daemon shows it: the
// transport tls and the subject of the client certificate. The fake daemon
// behind the listener sees each request as a request on its local socket.
func setClientAccess(resp *http.Response) error {
	req := resp.Request
	if req == nil || req.Method != http.MethodGet || req.URL.Path != "/v1/system/info" || resp.StatusCode != http.StatusOK {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxInfoBody+1))
	resp.Body.Close()
	if err != nil {
		return err
	}
	if len(body) > maxInfoBody {
		return errors.New("the system information is too large")
	}
	var info map[string]any
	if err := json.Unmarshal(body, &info); err != nil {
		return fmt.Errorf("the system information is not valid JSON: %w", err)
	}
	if c, ok := info["client"].(map[string]any); ok {
		c["transport"] = string(api.ClientAccessTransportTLS)
		if s, _ := req.Context().Value(subjectKey{}).(string); s != "" {
			c["certificate_subject"] = s
		}
	}
	out, err := json.Marshal(info)
	if err != nil {
		return err
	}
	resp.Body = io.NopCloser(bytes.NewReader(out))
	resp.ContentLength = int64(len(out))
	resp.TransferEncoding = nil
	resp.Header.Set("Content-Length", strconv.Itoa(len(out)))
	return nil
}

// writeAPIError writes an error answer of the API.
func writeAPIError(w http.ResponseWriter, status int, e api.Error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(e)
}
