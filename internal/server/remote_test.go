package server

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/remotetls"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// fakeRemote is a RemoteAccess with a remotetls.Manager.
type fakeRemote struct {
	mu       sync.Mutex
	state    RemoteState
	m        *remotetls.Manager
	issueErr error
	issued   []string
}

func (f *fakeRemote) RemoteState() RemoteState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state
}

func (f *fakeRemote) IssueTLSClient(name, tokenID string, notAfter time.Time) (TLSClientCert, error) {
	f.mu.Lock()
	f.issued = append(f.issued, tokenID)
	err := f.issueErr
	f.mu.Unlock()
	if err != nil {
		return TLSClientCert{}, err
	}
	cc, err := f.m.IssueClient(name, tokenID, notAfter)
	if err != nil {
		return TLSClientCert{}, err
	}
	return TLSClientCert{CAPEM: f.m.CAPEM(), CertPEM: cc.CertPEM, KeyPEM: cc.KeyPEM, NotAfter: cc.NotAfter}, nil
}

// newFakeRemote makes a fakeRemote with the TLS listener on.
func newFakeRemote(t *testing.T) *fakeRemote {
	t.Helper()
	m, err := remotetls.New(remotetls.Options{Store: secrets.NewMemory(), Dir: t.TempDir(), Settings: config.RemoteTLS{Names: []string{"build.example"}}})
	if err != nil {
		t.Fatal(err)
	}
	info := m.Info()
	return &fakeRemote{m: m, state: RemoteState{
		SSH: true, Socket: "/run/user/1000/sandpit/sandpitd-remote.sock",
		TLS: true, Listen: "0.0.0.0:7443", Host: "tcp://build.example:7443",
		Names: info.Names, ClientCASHA256: info.ClientCASHA256, ServerNotAfter: info.ServerNotAfter, ServerSHA256: info.ServerSHA256,
		CanIssue: true,
		HTTP:     true, HTTPListen: "127.0.0.1:7780",
	}}
}

func TestGetRemoteAccess(t *testing.T) {
	// No remote access.
	th := newTokenHarness(t)
	var ra api.RemoteAccess
	th.expect(http.StatusOK, "GET", "/v1/system/remote", nil, &ra)
	if ra.Ssh.Enabled || ra.Ssh.Socket != nil || ra.Tls.Enabled || ra.Tls.Listen != nil || ra.Tls.Custom ||
		ra.Http == nil || ra.Http.Enabled || ra.Http.Listen != nil {
		t.Errorf("no remote access: %+v", ra)
	}

	f := newFakeRemote(t)
	th = newTokenHarness(t, func(o *Options) { o.Remote = f })
	_, read := th.token("reader", tokens.ScopeRead)
	a := th.send(TransportSSH, "GET", "/v1/system/remote", read, nil)
	if a.status != http.StatusOK {
		t.Fatalf("status %d: %s", a.status, a.body)
	}
	if err := json.Unmarshal(a.body, &ra); err != nil {
		t.Fatal(err)
	}
	st := f.RemoteState()
	if !ra.Ssh.Enabled || deref(ra.Ssh.Socket) != st.Socket || !ra.Tls.Enabled || deref(ra.Tls.Listen) != "0.0.0.0:7443" ||
		deref(ra.Tls.CaSha256) != st.ClientCASHA256 || ra.Tls.Names == nil || (*ra.Tls.Names)[0] != "build.example" ||
		ra.Tls.ServerNotAfter == nil || !ra.Tls.ServerNotAfter.Equal(st.ServerNotAfter) || ra.Tls.Custom ||
		len(st.ServerSHA256) != 64 || deref(ra.Tls.ServerFingerprint) != st.ServerSHA256 ||
		ra.Http == nil || !ra.Http.Enabled || deref(ra.Http.Listen) != "127.0.0.1:7780" {
		t.Errorf("remote access %+v", ra)
	}

	f.mu.Lock()
	f.state.SSH, f.state.TLS, f.state.HTTP, f.state.Custom = false, false, false, true
	f.mu.Unlock()
	ra = api.RemoteAccess{}
	th.expect(http.StatusOK, "GET", "/v1/system/remote", nil, &ra)
	if ra.Ssh.Enabled || ra.Ssh.Socket != nil || ra.Tls.Enabled || ra.Tls.Listen != nil || ra.Tls.CaSha256 != nil ||
		ra.Tls.ServerFingerprint != nil || ra.Tls.Custom || ra.Http == nil || ra.Http.Enabled || ra.Http.Listen != nil {
		t.Errorf("all off: %+v", ra)
	}
}

func TestCreateTLSClient(t *testing.T) {
	f := newFakeRemote(t)
	th := newTokenHarness(t, func(o *Options) { o.Remote = f })
	ev, stop := th.bus.Subscribe(events.Filter{Types: []string{events.TypeToken}})
	defer stop()

	var b api.TLSClientBundle
	th.expect(http.StatusCreated, "POST", "/v1/system/remote/tls-clients", map[string]any{"name": "laptop", "scope": "run", "expires_in": 86400}, &b)
	if b.Format != api.TLSClientBundleFormatV1 || b.Name != "laptop" || b.Host != "tcp://build.example:7443" ||
		b.Token.Token.Name != "laptop" || b.Token.Token.Scope != api.TokenScopeRun || deref(b.Token.Token.Description) != tlsClientDescription {
		t.Errorf("bundle %+v", b.Token.Token)
	}
	if b.Token.Token.ExpiresAt == nil || !b.NotAfter.Equal(b.Token.Token.ExpiresAt.Truncate(time.Second)) {
		t.Errorf("the certificate ends at %v, the token at %v", b.NotAfter, b.Token.Token.ExpiresAt)
	}
	// The client reads the bundle: the format, the host, the token and
	// the URI SAN of the token in the certificate.
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.ParseTLSBundle(data)
	if err != nil {
		t.Fatalf("the client cannot read the bundle: %v", err)
	}
	cfg, err := client.TLSBundleConfig(got)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(cfg.Certificates[0].Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if id, found, err := remotetls.TokenIDFromCert(leaf); !found || err != nil || id != b.Token.Token.Id {
		t.Errorf("the certificate is for %q %v %v", id, found, err)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: cfg.RootCAs, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Errorf("the client certificate does not come from the CA of the bundle: %v", err)
	}
	if !strings.HasPrefix(b.KeyPem, "-----BEGIN PRIVATE KEY-----") {
		t.Error("the bundle has no key")
	}
	if _, err := tls.X509KeyPair([]byte(b.CertPem), []byte(b.KeyPem)); err != nil {
		t.Errorf("the key does not match: %v", err)
	}
	// The token works.
	if tok, err := th.store.Verify(b.Token.Value); err != nil || tok.ID != b.Token.Token.Id {
		t.Errorf("verify the token: %v", err)
	}
	// No key and no token value in the log or the events.
	logs := th.logs.String()
	if strings.Contains(logs, "PRIVATE KEY") || strings.Contains(logs, b.Token.Value) || strings.Contains(logs, "BEGIN CERTIFICATE") {
		t.Error("the log has the key, the certificate or the token value")
	}
	if !strings.Contains(logs, "created a TLS client bundle") {
		t.Error("no log line")
	}
	select {
	case e := <-ev:
		te, ok := e.Data.(events.TokenEvent)
		if !ok || te.Action != events.TokenCreated || te.ID != b.Token.Token.Id {
			t.Errorf("event %+v", e)
		}
		js, _ := json.Marshal(e)
		if strings.Contains(string(js), b.Token.Value) || strings.Contains(string(js), "PRIVATE KEY") {
			t.Error("the event has a secret")
		}
	case <-time.After(5 * time.Second):
		t.Error("no token event")
	}

	// No expiry: the certificate ends with the CA.
	b = api.TLSClientBundle{}
	th.expect(http.StatusCreated, "POST", "/v1/system/remote/tls-clients", map[string]any{"name": "forever", "scope": "read", "expires_in": 0}, &b)
	if b.Token.Token.ExpiresAt != nil || b.NotAfter.Before(time.Now().Add(9*365*24*time.Hour)) {
		t.Errorf("no expiry: token %v, certificate %v", b.Token.Token.ExpiresAt, b.NotAfter)
	}

	for _, tc := range []struct {
		name   string
		body   map[string]any
		status int
		code   string
	}{
		{"bad scope", map[string]any{"name": "x", "scope": "root"}, http.StatusBadRequest, "invalid_argument"},
		{"bad name", map[string]any{"name": "Bad Name", "scope": "read"}, http.StatusBadRequest, "invalid_argument"},
		{"negative expiry", map[string]any{"name": "x", "scope": "read", "expires_in": -1}, http.StatusBadRequest, "invalid_argument"},
		{"unknown field", map[string]any{"name": "x", "scope": "read", "key_pem": "v"}, http.StatusBadRequest, "invalid_argument"},
		{"name taken", map[string]any{"name": "laptop", "scope": "read"}, http.StatusConflict, "conflict"},
	} {
		e := th.expectError(tc.status, tc.code, "POST", "/v1/system/remote/tls-clients", tc.body)
		if e.Message == "" {
			t.Errorf("%s: %+v", tc.name, e)
		}
	}
}

func TestCreateTLSClientNeedsAdmin(t *testing.T) {
	f := newFakeRemote(t)
	th := newTokenHarness(t, func(o *Options) { o.Remote = f })
	_, run := th.token("runner", tokens.ScopeRun)
	_, admin := th.token("admin", tokens.ScopeAdmin)
	body := map[string]any{"name": "laptop", "scope": "read"}
	if a := th.send(TransportSSH, "POST", "/v1/system/remote/tls-clients", run, body); a.status != http.StatusForbidden {
		t.Errorf("run token: status %d", a.status)
	}
	if a := th.send(TransportSSH, "POST", "/v1/system/remote/tls-clients", "", body); a.status != http.StatusUnauthorized {
		t.Errorf("no token: status %d", a.status)
	}
	if a := th.send(TransportTLS, "POST", "/v1/system/remote/tls-clients", admin, body); a.status != http.StatusCreated {
		t.Errorf("admin token over TLS: status %d %s", a.status, a.body)
	}
}

func TestCreateTLSClientConflict(t *testing.T) {
	body := map[string]any{"name": "laptop", "scope": "read"}

	// No remote access at all.
	th := newTokenHarness(t)
	e := th.expectError(http.StatusConflict, "conflict", "POST", "/v1/system/remote/tls-clients", body)
	if e.Message != "the TLS listener is off" || !strings.Contains(deref(e.Hint), "remote.tls.listen") {
		t.Errorf("error %+v", e)
	}

	// Your own client CA.
	f := newFakeRemote(t)
	f.state.CanIssue, f.state.Custom = false, true
	th = newTokenHarness(t, func(o *Options) { o.Remote = f })
	e = th.expectError(http.StatusConflict, "conflict", "POST", "/v1/system/remote/tls-clients", body)
	if !strings.Contains(e.Message, "remote.tls.client_ca_file") || !strings.Contains(deref(e.Hint), "sandpit token create") {
		t.Errorf("error %+v", e)
	}
	if len(th.store.List()) != 0 || len(f.issued) != 0 {
		t.Error("a refused request made a token or a certificate")
	}

	// No token store.
	f = newFakeRemote(t)
	h := newHarness(t, func(o *Options) { o.Remote = f })
	h.expectError(http.StatusServiceUnavailable, "unavailable", "POST", "/v1/system/remote/tls-clients", body)
}

func TestCreateTLSClientIssueFails(t *testing.T) {
	f := newFakeRemote(t)
	f.issueErr = errors.New("the disk is full")
	th := newTokenHarness(t, func(o *Options) { o.Remote = f })
	e := th.expectError(http.StatusInternalServerError, "internal", "POST", "/v1/system/remote/tls-clients", map[string]any{"name": "laptop", "scope": "read"})
	if e.Message != "cannot make the client certificate" {
		t.Errorf("error %+v", e)
	}
	if len(f.issued) != 1 {
		t.Fatalf("issued %v", f.issued)
	}
	if list := th.store.List(); len(list) != 0 {
		t.Errorf("the token of the failed bundle stays: %+v", list)
	}
	if !strings.Contains(th.logs.String(), "cannot make a client certificate") {
		t.Error("no log line")
	}
}
