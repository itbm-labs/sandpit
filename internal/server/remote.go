package server

import (
	"net/http"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The remote access of the daemon: the remote socket for SSH, the TLS
// listener with client certificates, and the HTTP listener on a loopback
// address. GET /v1/system/remote describes them. POST /v1/system/remote/tls-clients makes a token and a client
// certificate for it, and gives both once in a client bundle.

// RemoteAccess gives the remote access of the daemon (Options.Remote).
// The daemon implements it. The methods must be safe for concurrent use.
type RemoteAccess interface {
	// RemoteState returns the state of the remote socket, of the TLS
	// listener and of the HTTP listener.
	RemoteState() RemoteState
	// IssueTLSClient makes a client certificate with the URI SAN
	// sandpit:token:<tokenID>. The certificate ends at notAfter, or
	// earlier at the end of the CA. A zero notAfter means the end of the
	// CA. The result has the private key: do not log it, and do not keep
	// it.
	IssueTLSClient(name, tokenID string, notAfter time.Time) (TLSClientCert, error)
}

// RemoteState is the state of the remote access of the daemon.
type RemoteState struct {
	// SSH is true when the remote socket exists (remote.ssh).
	SSH bool
	// Socket is the path of the remote socket, or the name of its pipe
	// on Windows.
	Socket string
	// TLS is true when the TLS listener runs (remote.tls.listen).
	TLS bool
	// Listen is the address of the TLS listener.
	Listen string
	// Host is the address of the TLS listener for a client bundle:
	// tcp://HOST:PORT.
	Host string
	// Names are the DNS names and IP addresses of the server
	// certificate.
	Names []string
	// ClientCASHA256 is the SHA-256 fingerprint of the client CA
	// certificate, in lower-case hexadecimal.
	ClientCASHA256 string
	// ServerNotAfter is the end of the server certificate.
	ServerNotAfter time.Time
	// ServerSHA256 is the SHA-256 fingerprint of the server certificate,
	// in lower-case hexadecimal.
	ServerSHA256 string
	// Custom is true when the settings give your own certificate files.
	Custom bool
	// CanIssue is true when the daemon can make client certificates:
	// the settings give no client CA of your own.
	CanIssue bool
	// HTTP is true when the HTTP listener runs (remote.http.listen).
	HTTP bool
	// HTTPListen is the address of the HTTP listener.
	HTTPListen string
}

// TLSClientCert is a client certificate that RemoteAccess.IssueTLSClient
// made.
type TLSClientCert struct {
	// CAPEM is the CA of the server certificate, for the client.
	CAPEM []byte
	// CertPEM is the client certificate.
	CertPEM []byte
	// KeyPEM is its private key. Do not log it.
	KeyPEM []byte
	// NotAfter is the end of the certificate.
	NotAfter time.Time
}

// remoteState returns the state of the remote access. With no
// Options.Remote, all parts are off.
func (s *server) remoteState() RemoteState {
	if s.opts.Remote == nil {
		return RemoteState{}
	}
	return s.opts.Remote.RemoteState()
}

// GetRemoteAccess implements api.ServerInterface.
func (s *server) GetRemoteAccess(w http.ResponseWriter, _ *http.Request) {
	st := s.remoteState()
	out := api.RemoteAccess{Ssh: api.RemoteSSHAccess{Enabled: st.SSH}, Http: &api.RemoteHTTPAccess{Enabled: st.HTTP}}
	if st.SSH {
		out.Ssh.Socket = ptrIf(st.Socket)
	}
	if st.HTTP {
		out.Http.Listen = ptrIf(st.HTTPListen)
	}
	if st.TLS {
		out.Tls = api.RemoteTLSAccess{
			Enabled:           true,
			Listen:            ptrIf(st.Listen),
			Names:             slicePtr(st.Names),
			CaSha256:          ptrIf(st.ClientCASHA256),
			ServerNotAfter:    timePtr(st.ServerNotAfter),
			ServerFingerprint: ptrIf(st.ServerSHA256),
			Custom:            st.Custom,
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// tlsClientDescription is the description of the token of a client
// bundle, so that "sandpit token ls" tells it apart.
const tlsClientDescription = "TLS client bundle"

// CreateTLSClient implements api.ServerInterface. It makes a token and a
// client certificate with the URI SAN of the token, and gives them once
// in a client bundle with the private key of the certificate. The daemon
// keeps neither the key nor the token value, and the idempotency cache
// does not keep the answer.
func (s *server) CreateTLSClient(w http.ResponseWriter, r *http.Request, _ api.CreateTLSClientParams) {
	st := s.remoteState()
	if !st.TLS {
		s.writeError(w, r, conflict("the TLS listener is off").
			withHint("Set remote.tls.listen in the settings, for example 0.0.0.0:7443. Then restart the daemon. If it is set, look at the daemon log."))
		return
	}
	if !st.CanIssue {
		s.writeError(w, r, conflict("the daemon uses your own client CA (remote.tls.client_ca_file), so it cannot make client certificates").
			withHint("Sign a client certificate with your own CA. Then make a token for it with: sandpit token create NAME"))
		return
	}
	store, ok := s.tokenStore(w)
	if !ok {
		return
	}
	var body api.TLSClientCreate
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	scope, err := tokens.ParseScope(string(body.Scope))
	if err != nil {
		s.writeError(w, r, invalid("scope must be read, run or admin").
			withHint(`For example {"name": "laptop", "scope": "run"}.`))
		return
	}
	expiresIn, err := tokens.ExpiryFromSeconds(body.ExpiresIn)
	if err != nil {
		s.writeError(w, r, tokenError(err))
		return
	}
	tok, value, err := store.Create(tokens.CreateOptions{
		Name:        body.Name,
		Scope:       scope,
		Description: tlsClientDescription,
		ExpiresIn:   expiresIn,
		Roots:       deref(body.Roots),
	})
	if err != nil {
		s.writeError(w, r, tokenError(err))
		return
	}
	caller := callerOf(r)
	cert, err := s.opts.Remote.IssueTLSClient(tok.Name, tok.ID, tok.ExpiresAt)
	if err != nil {
		// Remove the token: nobody has its value.
		if _, rerr := store.Revoke(tok.ID); rerr != nil {
			s.log.Error("cannot remove the token of a client bundle that failed", "token_id", tok.ID, "error", rerr)
		}
		s.log.Error("cannot make a client certificate", "token_id", tok.ID, "token_name", tok.Name, "error", err)
		s.writeError(w, r, newError(http.StatusInternalServerError, sandbox.CodeInternal, "cannot make the client certificate").
			withHint("Look at the daemon log."))
		return
	}
	defer clear(cert.KeyPEM)
	s.log.Info("created a TLS client bundle", "token_id", tok.ID, "token_name", tok.Name, "scope", string(tok.Scope),
		"not_after", cert.NotAfter, "transport", caller.transport, "by_token_id", caller.tokenID)
	s.publishToken(events.TokenCreated, tok, caller.transport)
	writeJSON(w, http.StatusCreated, api.TLSClientBundle{
		Format:   api.TLSClientBundleFormatV1,
		Name:     tok.Name,
		Host:     st.Host,
		CaPem:    string(cert.CAPEM),
		CertPem:  string(cert.CertPEM),
		KeyPem:   string(cert.KeyPEM),
		NotAfter: cert.NotAfter,
		Token:    api.TokenCreated{Token: apiToken(tok), Value: value},
	})
}
