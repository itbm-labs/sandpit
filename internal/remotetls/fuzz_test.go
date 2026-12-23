package remotetls

import (
	"crypto/x509"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// testBundle makes a client bundle as the daemon does: a token, a client
// certificate with the URI SAN of the token, and the CA of the server
// certificate.
func testBundle(t testing.TB, m *Manager, name string) api.TLSClientBundle {
	t.Helper()
	store, err := tokens.Open("", nil)
	if err != nil {
		t.Fatal(err)
	}
	tok, value, err := store.Create(tokens.CreateOptions{Name: name, Scope: tokens.ScopeRun})
	if err != nil {
		t.Fatal(err)
	}
	cc, err := m.IssueClient(name, tok.ID, tok.ExpiresAt)
	if err != nil {
		t.Fatal(err)
	}
	return api.TLSClientBundle{
		Format:   api.TLSClientBundleFormatV1,
		Name:     name,
		Host:     "tcp://" + m.HostName() + ":7443",
		CaPem:    string(m.CAPEM()),
		CertPem:  string(cc.CertPEM),
		KeyPem:   string(cc.KeyPEM),
		NotAfter: cc.NotAfter,
		Token: api.TokenCreated{
			Token: api.Token{Id: tok.ID, Name: tok.Name, Scope: api.TokenScope(tok.Scope), CreatedAt: tok.CreatedAt},
			Value: value,
		},
	}
}

// checkNoSecrets fails when msg has a line of the private key or the token
// value of the bundle in data. A text that is also in another field of the
// bundle does not count: the error can repeat that field.
func checkNoSecrets(t *testing.T, data []byte, msg string) {
	t.Helper()
	var in api.TLSClientBundle
	if json.Unmarshal(data, &in) != nil {
		return
	}
	others := strings.Join([]string{string(in.Format), in.Name, in.Host, in.CaPem, in.CertPem, in.Token.Token.Id, in.Token.Token.Name}, "\n")
	secrets := []string{in.Token.Value}
	for _, line := range strings.Split(in.KeyPem, "\n") {
		if line = strings.TrimSpace(line); !strings.HasPrefix(line, "-----") {
			secrets = append(secrets, line)
		}
	}
	for _, s := range secrets {
		if len(s) >= 16 && !strings.Contains(others, s) && strings.Contains(msg, s) {
			t.Fatalf("the error has secret data: %v", msg)
		}
	}
}

// TestBundleParses checks that the client reads a bundle of the Manager.
func TestBundleParses(t *testing.T) {
	m, err := New(Options{Store: secrets.NewMemory(), Dir: t.TempDir(), Settings: config.RemoteTLS{Names: []string{"build.example"}}})
	if err != nil {
		t.Fatal(err)
	}
	b := testBundle(t, m, "laptop")
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.ParseTLSBundle(data)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := client.TLSBundleConfig(got)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(cfg.Certificates[0].Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if id, found, err := TokenIDFromCert(leaf); !found || err != nil || id != b.Token.Token.Id {
		t.Errorf("token ID %q %v %v", id, found, err)
	}

	// A certificate of another token does not parse.
	other := testBundle(t, m, "other")
	b.CertPem, b.KeyPem = other.CertPem, other.KeyPem
	data, _ = json.Marshal(b)
	if _, err := client.ParseTLSBundle(data); err == nil || !strings.Contains(err.Error(), "another token") {
		t.Errorf("a certificate of another token: %v", err)
	}
}

// FuzzParseClientBundle reads client bundles with the parser of the
// client. When the parser accepts a bundle and the certificate comes from
// the CA of the Manager, the token of the bundle must be the token of the
// URI SAN of the certificate. No error has a line of the private key or
// the token value of the input. An error can repeat the other fields, for
// example the format.
func FuzzParseClientBundle(f *testing.F) {
	m, err := New(Options{Store: secrets.NewMemory(), Dir: f.TempDir(), Settings: config.RemoteTLS{Names: []string{"build.example"}}})
	if err != nil {
		f.Fatal(err)
	}
	good := testBundle(f, m, "laptop")
	other := testBundle(f, m, "other")
	seed := func(b api.TLSClientBundle) {
		data, err := json.Marshal(b)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data)
	}
	seed(good)
	swapped := good
	swapped.CertPem, swapped.KeyPem = other.CertPem, other.KeyPem
	seed(swapped)
	noCA := good
	noCA.CaPem = ""
	seed(noCA)
	badHost := good
	badHost.Host = "unix:///run/sandpit.sock"
	seed(badHost)
	badFormat := good
	badFormat.Format = "sandpit-tls-client/2"
	seed(badFormat)
	data, _ := json.Marshal(good)
	f.Add(data[:len(data)/2])
	f.Add([]byte(`{}`))
	f.Add([]byte(`not json`))

	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(m.CAPEM())

	f.Fuzz(func(t *testing.T, data []byte) {
		b, err := client.ParseTLSBundle(data)
		if err != nil {
			checkNoSecrets(t, data, err.Error())
			return
		}
		cfg, err := client.TLSBundleConfig(b)
		if err != nil {
			t.Fatalf("an accepted bundle has no TLS configuration: %v", err)
		}
		if len(cfg.Certificates) != 1 || len(cfg.Certificates[0].Certificate) == 0 {
			t.Fatal("an accepted bundle has no client certificate")
		}
		leaf, err := x509.ParseCertificate(cfg.Certificates[0].Certificate[0])
		if err != nil {
			t.Fatalf("the client certificate does not parse: %v", err)
		}
		if _, err := leaf.Verify(x509.VerifyOptions{Roots: pool, CurrentTime: time.Now(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
			return
		}
		id, found, err := TokenIDFromCert(leaf)
		if found && err == nil && id != b.Token.Token.Id {
			t.Fatalf("the bundle has the token %q and a certificate of the token %q", b.Token.Token.Id, id)
		}
	})
}
