package gateway

import (
	"net/http"

	"github.com/itbm-labs/sandpit/internal/oauth"
)

// The token endpoints of kit credentials.
//
// A kit credential with the oauth form of credential@1 names a token
// endpoint (oauth.KitProvider). While its binding is active, the gateway
// gives each TLS request of the sandbox to that endpoint to the OAuth
// endpoints of the gateway (kitOAuthEndpoints, which *oauth.Proxy
// satisfies). They give the guest the sentinels of the kit in the place of
// the real tokens, and they refresh the record on the host. The request
// goes there after the credential check, as the requests to the OAuth
// endpoints of the built-in providers do.
//
// When the URL is also an OAuth endpoint of a built-in provider of a
// service that the sandbox binds, a request with no sentinel of the kit
// goes to that endpoint (Options.OAuth.RoundTrip). So an agent that logs
// in through the built-in service gets its placeholders as before.
//
// A gateway with no such OAuth endpoints refuses each request to the
// token endpoint of a kit: with no proxy, the real tokens of a login would
// go to the guest.

// kitOAuthEndpoints handle the token endpoints of kit credentials.
// *oauth.Proxy satisfies it. The methods must be safe for concurrent use.
type kitOAuthEndpoints interface {
	// KitRoundTrip handles a request to the token endpoint of the kit
	// credential kp in the sandbox. next sends a request upstream. other,
	// when it is not nil, handles a request with no sentinel of the kit.
	KitRoundTrip(r *http.Request, sandbox string, kp *oauth.KitProvider, next, other func(*http.Request) (*http.Response, error)) (*http.Response, error)
}

// kitOAuthEndpoint returns the oauth form of the active kit credential of
// the sandbox whose token endpoint the request goes to, or nil. Only a
// TLS request of a sandbox with credential bindings can go there.
func (p *httpProxy) kitOAuthEndpoint(ri *reqInfo, req *http.Request) *oauth.KitProvider {
	creds := p.f.sb.Creds
	if !ri.tls || creds == nil || p.f.g.opts.Injector == nil || req == nil || req.URL == nil {
		return nil
	}
	kp, ok := creds.KitOAuthEndpoint(ri.credHost, req.URL.EscapedPath())
	if !ok {
		return nil
	}
	return kp
}

// kitOAuthRoundTrip gives a request to the token endpoint of the kit
// credential kp to the OAuth endpoints of the gateway. send sends a
// request upstream.
func (p *httpProxy) kitOAuthRoundTrip(req *http.Request, ri *reqInfo, kp *oauth.KitProvider, send func(*http.Request) (*http.Response, error)) (*http.Response, error) {
	h, ok := p.f.g.opts.OAuth.(kitOAuthEndpoints)
	if !ok || h == nil {
		if req.Body != nil && req.Body != http.NoBody {
			_ = req.Body.Close()
		}
		p.f.log.Debug("gateway: the token endpoint of a kit credential has no OAuth endpoints", "host", ri.u.label())
		return nil, &oauth.BlockedError{
			Status: http.StatusForbidden,
			Body:   oauth.RenderTokenError("access_denied", "Sandpit cannot handle the token endpoint of this kit credential."),
			Reason: "The gateway refused a request to the token endpoint of a kit credential, because it has no OAuth endpoints.",
		}
	}
	var other func(*http.Request) (*http.Response, error)
	if osb := p.oauthSandbox(ri); osb != nil && p.f.g.opts.OAuth.Match(osb, ri.credHost, req) {
		other = func(r *http.Request) (*http.Response, error) {
			return p.f.g.opts.OAuth.RoundTrip(r, osb, ri.credHost, send)
		}
	}
	return h.KitRoundTrip(req, p.f.sb.Name, kp, send, other)
}
