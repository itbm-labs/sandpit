package client

import (
	"errors"
	"net/http"
)

// This file has the API token of the client.

// maxTokenLength limits a token value. A token of the daemon is
// sandpit_<16 characters>_<43 characters>.
const maxTokenLength = 512

// WithToken sets the API token of the client, for example
// "sandpit_abcdefghijklmnop_...". The client sends it as
// "Authorization: Bearer <token>" on each request to the daemon: the API
// calls, the event stream and the WebSocket upgrades of attach and SSH. It
// never puts the token in a URL.
//
// A remote daemon (ssh:// or tcp://) refuses a request with no token. The
// local daemon accepts a request with no token, and gives a request with a
// token the scope of the token. An empty token sends no token. With
// WithTLSBundle, a token from WithToken comes before the token of the
// bundle.
//
// New refuses a token that has a character other than a visible ASCII
// character. The error does not have the token.
func WithToken(token string) Option { return func(c *Client) { c.token = token } }

// checkToken checks a token before the client puts it in a header. The
// errors never have the token.
func checkToken(token string) error {
	if len(token) > maxTokenLength {
		return errors.New("the API token is too long")
	}
	for i := 0; i < len(token); i++ {
		if b := token[i]; b <= ' ' || b >= 0x7f {
			return errors.New("the API token has a character that is not allowed: a token has only visible ASCII characters, with no space or line break")
		}
	}
	return nil
}

// withTokenClient returns a copy of hc whose transport adds the token to
// each request to host. It does not change hc.
func withTokenClient(hc *http.Client, token, host string) *http.Client {
	out := *hc
	base := hc.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	out.Transport = &tokenTransport{base: base, header: "Bearer " + token, host: host}
	return &out
}

// tokenTransport adds the Authorization header to the requests to the
// daemon. A request to another host, for example after a redirect, gets no
// token. A request that has an Authorization header keeps it.
type tokenTransport struct {
	base   http.RoundTripper
	header string
	host   string
}

// RoundTrip implements http.RoundTripper. It does not change req: it adds
// the header to a copy.
func (t *tokenTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL == nil || req.URL.Host != t.host || req.Header.Get("Authorization") != "" {
		return t.base.RoundTrip(req)
	}
	r := req.Clone(req.Context())
	r.Header.Set("Authorization", t.header)
	return t.base.RoundTrip(r)
}

// CloseIdleConnections closes the idle connections of the transport below.
func (t *tokenTransport) CloseIdleConnections() {
	if ci, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		ci.CloseIdleConnections()
	}
}
