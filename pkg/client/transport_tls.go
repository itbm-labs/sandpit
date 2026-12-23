package client

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has the transport of a tcp:// host: mutual TLS 1.3 to the TLS
// listener of the daemon.

// MaxTLSBundleSize is the largest client bundle file that the client reads.
const MaxTLSBundleSize = 64 << 10

// tlsDialTimeout limits the connection and the TLS handshake.
const tlsDialTimeout = 15 * time.Second

// tokenURIPrefix starts the URI SAN of a client certificate that the
// Sandpit CA signs: sandpit:token:<token ID>.
const tokenURIPrefix = "sandpit:token:"

// WithTLSBundle sets the client bundle file for a tcp:// host. The daemon
// makes the bundle (CreateTLSClient, or sandpit system tls client create).
// The file has the format sandpit-tls-client/1: the CA certificate of the
// daemon, the client certificate, its private key and a token. On Unix,
// only the owner of the file can have access to it (mode 0600), as for an
// SSH key.
//
// The client trusts only the CA of the bundle, and sends the token of the
// bundle when WithToken gives no token. New reads the file, and refuses a
// certificate that has expired. The last of WithTLSBundle and
// WithTLSConfig wins. The variable SANDPIT_TLS_BUNDLE does the same in
// NewFromEnv. Other hosts ignore the bundle.
func WithTLSBundle(path string) Option {
	return func(c *Client) {
		c.tlsBundle = path
		c.tlsConfig = nil
	}
}

// WithTLSConfig sets the TLS configuration for a tcp:// host, for a client
// certificate that is not in a bundle file. cfg must have a client
// certificate (Certificates or GetClientCertificate). With no RootCAs, the
// client trusts the CAs of the system. The client uses a copy of cfg, with
// TLS 1.3 as the lowest version and HTTP/1.1; New refuses a cfg with
// InsecureSkipVerify or with a highest version below TLS 1.3. The last of
// WithTLSBundle and WithTLSConfig wins. Other hosts ignore cfg.
func WithTLSConfig(cfg *tls.Config) Option {
	return func(c *Client) {
		c.tlsConfig = cfg
		c.tlsBundle = ""
	}
}

// tlsClientConfig returns the TLS configuration of a tcp:// host, and the
// token of the bundle, from the options. It returns a nil config when no
// TLS option is set.
func (c *Client) tlsClientConfig() (*tls.Config, string, error) {
	switch {
	case c.tlsBundle != "":
		b, err := readTLSBundle(c.tlsBundle, time.Now())
		if err != nil {
			return nil, "", err
		}
		cfg, err := TLSBundleConfig(b)
		if err != nil {
			return nil, "", err
		}
		return cfg, b.Token.Value, nil
	case c.tlsConfig != nil:
		cfg := c.tlsConfig
		if cfg.InsecureSkipVerify {
			return nil, "", errors.New("the TLS configuration has InsecureSkipVerify: the client must check the server certificate; give the CA of the daemon in RootCAs")
		}
		if cfg.MaxVersion != 0 && cfg.MaxVersion < tls.VersionTLS13 {
			return nil, "", errors.New("the TLS configuration allows no TLS 1.3: the daemon accepts only TLS 1.3")
		}
		if len(cfg.Certificates) == 0 && cfg.GetClientCertificate == nil {
			return nil, "", errors.New("the TLS configuration has no client certificate: the daemon asks for one")
		}
		return cfg, "", nil
	}
	return nil, "", nil
}

// readTLSBundle reads and checks a client bundle file.
func readTLSBundle(path string, now time.Time) (*api.TLSClientBundle, error) {
	// Check the type before the open, because the open of a FIFO waits
	// for a writer.
	before, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("read the TLS bundle: %w", err)
	}
	if !before.Mode().IsRegular() {
		return nil, fmt.Errorf("the TLS bundle %s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read the TLS bundle: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("read the TLS bundle: %w", err)
	}
	if !fi.Mode().IsRegular() || !os.SameFile(before, fi) {
		return nil, fmt.Errorf("the TLS bundle %s changed while the client opened it", path)
	}
	if err := checkBundleMode(fi); err != nil {
		return nil, fmt.Errorf("the TLS bundle %s: %w", path, err)
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxTLSBundleSize+1))
	if err != nil {
		return nil, fmt.Errorf("read the TLS bundle: %w", err)
	}
	b, err := ParseTLSBundle(data)
	if err != nil {
		return nil, fmt.Errorf("the TLS bundle %s: %w", path, err)
	}
	leaf, err := bundleLeaf(b)
	if err != nil {
		return nil, fmt.Errorf("the TLS bundle %s: %w", path, err)
	}
	if now.After(leaf.NotAfter) {
		return nil, fmt.Errorf("the client certificate of the TLS bundle %s expired at %s; make a new bundle on the server", path, leaf.NotAfter.UTC().Format(time.RFC3339))
	}
	return b, nil
}

// ParseTLSBundle reads a client bundle (format sandpit-tls-client/1) and
// checks it: the size (at most MaxTLSBundleSize), the format, the
// tcp:// host, the token value, the CA certificate, the client certificate
// and its key, and that the token ID is the ID in the URI SAN
// sandpit:token:<id> of the certificate. The errors never have the key or
// the token.
//
// The bundle has a private key and a token value. Do not log it.
func ParseTLSBundle(data []byte) (*api.TLSClientBundle, error) {
	if len(data) > MaxTLSBundleSize {
		return nil, fmt.Errorf("the bundle is larger than %d bytes", MaxTLSBundleSize)
	}
	var b api.TLSClientBundle
	if err := json.Unmarshal(data, &b); err != nil {
		// The error of the JSON parser can quote a part of the key.
		return nil, errors.New("the bundle is not a valid JSON object")
	}
	if b.Format != api.TLSClientBundleFormatV1 {
		return nil, fmt.Errorf("the bundle has the format %q; this client reads %s", cleanText(string(b.Format), 64), api.TLSClientBundleFormatV1)
	}
	// parseTCPHost, not parseHost: an empty host must not make the parser
	// read the environment for the local daemon.
	if !strings.HasPrefix(b.Host, "tcp://") {
		return nil, errors.New("the host of the bundle is not a valid tcp://host:port address")
	}
	if _, err := parseTCPHost(b.Host); err != nil {
		return nil, errors.New("the host of the bundle is not a valid tcp://host:port address")
	}
	if b.Token.Value == "" {
		return nil, errors.New("the bundle has no token")
	}
	if err := checkToken(b.Token.Value); err != nil {
		return nil, err
	}
	if _, err := TLSBundleConfig(&b); err != nil {
		return nil, err
	}
	leaf, err := bundleLeaf(&b)
	if err != nil {
		return nil, err
	}
	for _, u := range leaf.URIs {
		if id, ok := strings.CutPrefix(u.String(), tokenURIPrefix); ok && id != b.Token.Token.Id {
			return nil, errors.New("the client certificate of the bundle is for another token")
		}
	}
	return &b, nil
}

// bundleLeaf returns the client certificate of a bundle.
func bundleLeaf(b *api.TLSClientBundle) (*x509.Certificate, error) {
	cert, err := tls.X509KeyPair([]byte(b.CertPem), []byte(b.KeyPem))
	if err != nil {
		return nil, errors.New("the client certificate or its key is not valid")
	}
	if cert.Leaf != nil {
		return cert.Leaf, nil
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return nil, errors.New("the client certificate is not valid")
	}
	return leaf, nil
}

// TLSBundleConfig returns the TLS configuration of a client bundle: the CA
// of the bundle as the only trusted CA, the client certificate, TLS 1.3 and
// HTTP/1.1. It does not check the other fields; use ParseTLSBundle for a
// bundle from a file.
func TLSBundleConfig(b *api.TLSClientBundle) (*tls.Config, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(b.CaPem)) {
		return nil, errors.New("the bundle has no valid CA certificate")
	}
	cert, err := tls.X509KeyPair([]byte(b.CertPem), []byte(b.KeyPem))
	if err != nil {
		// The error of crypto/tls tells only what is wrong, not the key.
		return nil, fmt.Errorf("the client certificate or its key is not valid: %w", err)
	}
	return &tls.Config{
		RootCAs:      pool,
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS13,
		NextProtos:   []string{"http/1.1"},
	}, nil
}

// tlsTransport is the transport of a tcp:// host. It connects only to the
// address of the host, whatever the URL of a request. It does not send a
// request over plain HTTP.
func tlsTransport(h daemonHost, cfg *tls.Config) *http.Transport {
	cfg = cfg.Clone()
	if cfg.ServerName == "" {
		cfg.ServerName = h.hostname
	}
	if cfg.MinVersion < tls.VersionTLS13 {
		cfg.MinVersion = tls.VersionTLS13
	}
	cfg.NextProtos = []string{"http/1.1"}
	addr, display := h.addr(), h.String()
	return &http.Transport{
		DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			d := &tls.Dialer{NetDialer: &net.Dialer{Timeout: dialTimeout}, Config: cfg}
			dctx, cancel := context.WithTimeout(ctx, tlsDialTimeout)
			defer cancel()
			conn, err := d.DialContext(dctx, "tcp", addr)
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, &UnreachableError{Socket: display, Err: err}
			}
			return conn, nil
		},
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("a tcp:// daemon host takes only https:// requests; build the URL from Client.BaseURL")
		},
		DisableCompression: true,
		MaxIdleConns:       8,
		IdleConnTimeout:    30 * time.Second,
		ForceAttemptHTTP2:  false,
	}
}
