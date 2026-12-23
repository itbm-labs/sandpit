package clienttest

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// TestRemoteAccess checks the default answer of GetRemoteAccess and the
// answer after SetRemoteAccess.
func TestRemoteAccess(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	ra, err := c.RemoteAccess(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !ra.Ssh.Enabled || ra.Tls.Enabled || ra.Tls.Custom {
		t.Errorf("default RemoteAccess = %+v, want the remote socket on and the TLS listener off", ra)
	}

	notAfter := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	want := api.RemoteAccess{
		Ssh: api.RemoteSSHAccess{Enabled: true},
		Tls: api.RemoteTLSAccess{
			Enabled:        true,
			Listen:         ptr("0.0.0.0:7443"),
			Names:          &[]string{"build.example.org"},
			CaSha256:       ptr(strings.Repeat("ab", 32)),
			ServerNotAfter: &notAfter,
		},
	}
	srv.SetRemoteAccess(want)
	ra, err = c.RemoteAccess(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(ra)
	exp, _ := json.Marshal(want)
	if string(got) != string(exp) {
		t.Errorf("RemoteAccess = %s, want %s", got, exp)
	}
}

// TestCreateTLSClientFake checks the client bundle of the fake: the SDK
// reads it, the CA of the fake signs the certificate, the certificate
// names the token, and the token works.
func TestCreateTLSClientFake(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	srv.SetRemoteAccess(api.RemoteAccess{Tls: api.RemoteTLSAccess{
		Enabled: true,
		Listen:  ptr("0.0.0.0:9443"),
		Names:   &[]string{"*.example.org", "build.example.org"},
	}})
	b, err := c.CreateTLSClient(ctx, api.TLSClientCreate{Name: "laptop", Scope: api.TokenScopeRun, Roots: &[]string{hostRoot(t, "/srv/work")}})
	if err != nil {
		t.Fatal(err)
	}
	if b.Host != "tcp://build.example.org:9443" || b.Name != "laptop" || b.Format != api.TLSClientBundleFormatV1 {
		t.Errorf("bundle host %q, name %q, format %q", b.Host, b.Name, b.Format)
	}
	if b.Token.Token.Scope != api.TokenScopeRun || b.Token.Token.Description == nil ||
		*b.Token.Token.Description != "TLS client bundle" || b.Token.Token.Roots == nil {
		t.Errorf("bundle token %+v", b.Token.Token)
	}

	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := client.ParseTLSBundle(data)
	if err != nil {
		t.Fatalf("ParseTLSBundle: %v", err)
	}
	if _, err := client.TLSBundleConfig(parsed); err != nil {
		t.Fatalf("TLSBundleConfig: %v", err)
	}

	caPEM, err := srv.RemoteCAPEM()
	if err != nil {
		t.Fatal(err)
	}
	if string(caPEM) != b.CaPem {
		t.Error("the bundle has another CA than RemoteCAPEM")
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	cert := parsePEMCert(t, b.CertPem)
	if _, err := cert.Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Errorf("the client certificate does not verify: %v", err)
	}
	if len(cert.URIs) != 1 || cert.URIs[0].String() != "sandpit:token:"+b.Token.Token.Id {
		t.Errorf("certificate URIs %v, want sandpit:token:%s", cert.URIs, b.Token.Token.Id)
	}
	if b.Token.Token.ExpiresAt == nil || !cert.NotAfter.Equal(b.NotAfter) || cert.NotAfter.After(b.Token.Token.ExpiresAt.Add(time.Second)) {
		t.Errorf("certificate ends %v, bundle %v, token %v", cert.NotAfter, b.NotAfter, b.Token.Token.ExpiresAt)
	}

	// The token of the bundle works, and has the run scope.
	srv.SetRequireToken(true)
	tc := tokenClient(t, srv, b.Token.Value)
	info, err := tc.SystemInfo(ctx)
	if err != nil {
		t.Fatalf("SystemInfo with the bundle token: %v", err)
	}
	if info.Client == nil || info.Client.Scope != api.TokenScopeRun || info.Client.TokenId == nil || *info.Client.TokenId != b.Token.Token.Id {
		t.Errorf("SystemInfo client %+v, want the run token of the bundle", info.Client)
	}
	_, err = tc.CreateTLSClient(ctx, api.TLSClientCreate{Name: "other", Scope: api.TokenScopeRead})
	expectAPIError(t, err, http.StatusForbidden, "forbidden")
}

// TestCreateTLSClientFakeNoExpiry checks that a bundle with a token that
// never expires has a certificate that ends with the CA.
func TestCreateTLSClientFakeNoExpiry(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	srv.SetRemoteAccess(api.RemoteAccess{Tls: api.RemoteTLSAccess{Enabled: true}})
	never := int64(0)
	b, err := c.CreateTLSClient(ctx, api.TLSClientCreate{Name: "laptop", Scope: api.TokenScopeAdmin, ExpiresIn: &never})
	if err != nil {
		t.Fatal(err)
	}
	if b.Host != "tcp://localhost:7443" {
		t.Errorf("bundle host %q, want tcp://localhost:7443", b.Host)
	}
	if b.Token.Token.ExpiresAt != nil {
		t.Errorf("token expires at %v, want never", b.Token.Token.ExpiresAt)
	}
	caPEM, err := srv.RemoteCAPEM()
	if err != nil {
		t.Fatal(err)
	}
	ca := parsePEMCert(t, string(caPEM))
	if !b.NotAfter.Equal(ca.NotAfter) {
		t.Errorf("certificate ends %v, want the end of the CA %v", b.NotAfter, ca.NotAfter)
	}
}

// TestCreateTLSClientFakeErrors checks the errors of CreateTLSClient.
func TestCreateTLSClientFakeErrors(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	_, err := c.CreateTLSClient(ctx, api.TLSClientCreate{Name: "laptop", Scope: api.TokenScopeAdmin})
	e := expectAPIError(t, err, http.StatusConflict, "conflict")
	if !strings.Contains(e.Message, "TLS listener is off") || e.Hint == "" {
		t.Errorf("error %+v, want the text for a TLS listener that is off", e)
	}

	srv.SetRemoteAccess(api.RemoteAccess{Tls: api.RemoteTLSAccess{Enabled: true, Custom: true}})
	_, err = c.CreateTLSClient(ctx, api.TLSClientCreate{Name: "laptop", Scope: api.TokenScopeAdmin})
	e = expectAPIError(t, err, http.StatusConflict, "conflict")
	if !strings.Contains(e.Message, "client_ca_file") {
		t.Errorf("error %+v, want the text for your own client CA", e)
	}

	srv.SetRemoteAccess(api.RemoteAccess{Tls: api.RemoteTLSAccess{Enabled: true}})
	_, err = c.CreateTLSClient(ctx, api.TLSClientCreate{Name: "laptop", Scope: "root"})
	expectAPIError(t, err, http.StatusBadRequest, "invalid_argument")
	_, err = c.CreateTLSClient(ctx, api.TLSClientCreate{Name: "", Scope: api.TokenScopeRead})
	expectAPIError(t, err, http.StatusBadRequest, "invalid_argument")

	if _, err := c.CreateTLSClient(ctx, api.TLSClientCreate{Name: "laptop", Scope: api.TokenScopeRead}); err != nil {
		t.Fatal(err)
	}
	_, err = c.CreateTLSClient(ctx, api.TLSClientCreate{Name: "laptop", Scope: api.TokenScopeRead})
	expectAPIError(t, err, http.StatusConflict, "conflict")
}

// parsePEMCert parses the first certificate of a PEM text.
func parsePEMCert(t *testing.T, text string) *x509.Certificate {
	t.Helper()
	block, _ := pem.Decode([]byte(text))
	if block == nil || block.Type != "CERTIFICATE" {
		t.Fatal("no PEM certificate")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}
