// Package ca is the Sandpit certificate authority. The proxy uses it to
// decrypt TLS for bound hosts and for hosts with HTTP rules.
//
// The CA private key stays in the secret store (scope "system", name
// "ca-key"). The public certificate goes to paths.CACertFile(), and the guest
// installs it. Leaf certificates are short-lived and kept only in memory.
package ca

import (
	"crypto/tls"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

// SecretName is the name of the CA key in the secret store.
const SecretName = "ca-key"

// CA signs leaf certificates. It is safe for concurrent use.
type CA struct{ impl *authority }

// LoadOrCreate loads the CA key from the store, or makes a new ECDSA P-256
// CA (valid 10 years, name "Sandpit Local CA <host user>") and stores it.
// It writes the public certificate PEM to certPath with mode 0644.
func LoadOrCreate(store secrets.Store, certPath string) (*CA, error) {
	return loadOrCreate(store, certPath)
}

// CertPEM returns the public CA certificate in PEM form.
func (c *CA) CertPEM() []byte { return c.impl.certPEM() }

// Leaf returns a certificate for host (a DNS name or an IP). It caches each
// leaf in memory. A leaf is valid for 24 hours, and the cache makes a new one
// after 12 hours.
func (c *CA) Leaf(host string) (*tls.Certificate, error) { return c.impl.leaf(host) }

// ServerConfig returns a TLS config for the proxy side of an intercepted
// connection to host. It offers ALPN "h2" and "http/1.1" (only "http/1.1"
// when h2 is false).
func (c *CA) ServerConfig(host string, h2 bool) (*tls.Config, error) {
	return c.impl.serverConfig(host, h2)
}
