package approvals

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// BrowserPort is the port of each browser approval. A URL from the BROWSER
// shim always uses https on port 443.
const BrowserPort = 443

// ErrInvalidBrowserRequest is returned by AskBrowser for a request with no
// sandbox or with no valid URL. It contains no guest data.
var ErrInvalidBrowserRequest = errors.New("the browser request has no sandbox or no valid https URL")

// BrowserRequest describes a URL that a program in a sandbox wants to open
// in the browser of the host. The fields have the names of the API model
// BrowserApproval. The URL comes from the guest, so it is untrusted. The
// user must see the full URL before an allow, because the daemon opens
// exactly this URL.
type BrowserRequest struct {
	// URL is the canonical URL that the daemon opens after an allow (see
	// oauth.ParseBrowserURL). AskBrowser needs it.
	URL string `json:"url"`
	// Host is the host of URL. AskBrowser sets it from URL.
	Host string `json:"host"`
	// Path is the escaped path of URL, with no query. AskBrowser sets it
	// from URL.
	Path string `json:"path"`
	// Login tells that the URL is a login URL of a known OAuth provider.
	// Such a URL needs an approval only when no network rule allows its
	// host.
	Login bool `json:"login"`
}

// Warning texts of a browser approval.
const (
	warnBrowserGuest = "The URL comes from the sandbox. Open it only if you expect it."
	warnBrowserLogin = "It is not a login URL of a known provider."
	warnBrowserScope = "The scope sandbox also opens later URLs to %s from this sandbox, with no question, until the sandbox stops."
)

// AskBrowser asks the user before the daemon opens a URL from the BROWSER
// shim of a sandbox in the browser of the host. It holds the caller until
// the user answers, the timeout ends or ctx ends. It uses req.Sandbox,
// req.Process and req.Browser, and it ignores the other fields.
//
// The URL must be an https URL with a host, no user information, no port
// other than 443, and at most guestproto.MaxBrowserURL bytes of valid
// UTF-8 with no control character.
// AskBrowser never cuts or changes the URL: the user must see the URL that
// opens. It sets Browser.Host and Browser.Path from the URL. The approval
// has the host of the URL and the port BrowserPort.
//
// It never joins requests: each call is one approval. The approval counts
// in the limit of approvals that wait for the sandbox. It adds no rule.
//
// An answer gives true or false, and the scope ScopeOnce or ScopeSandbox.
// With ScopeSandbox, the caller keeps a grant for the host until the
// sandbox stops. A deny or the timeout gives false and ScopeOnce. An error
// is also a deny: ErrInvalidBrowserRequest, ErrTooManyPending, or the
// error of ctx. When ctx ends, the approval ends with the state "expired".
func (m *Manager) AskBrowser(ctx context.Context, req Request) (bool, string, error) {
	return m.impl.askBrowser(ctx, req)
}

func (m *manager) askBrowser(ctx context.Context, req Request) (bool, string, error) {
	if req.Sandbox == "" || req.Browser == nil {
		return false, ScopeOnce, ErrInvalidBrowserRequest
	}
	b, ok := checkBrowser(req.Browser)
	if !ok {
		return false, ScopeOnce, ErrInvalidBrowserRequest
	}
	if err := ctx.Err(); err != nil {
		return false, ScopeOnce, err
	}
	// Only the sandbox, the process and the URL count.
	return m.askAlone(ctx, Request{
		Kind:    KindBrowser,
		Sandbox: req.Sandbox,
		Host:    b.Host,
		Port:    BrowserPort,
		Process: req.Process,
		Browser: b,
	})
}

// checkBrowser checks the URL of a browser request, and returns a copy
// with the host and the path of the URL.
func checkBrowser(b *BrowserRequest) (*BrowserRequest, bool) {
	if guestproto.CheckBrowserURL(b.URL) != nil {
		return nil, false
	}
	u, err := url.Parse(b.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Opaque != "" || u.User != nil {
		return nil, false
	}
	host := u.Host
	if port := u.Port(); port != "" || strings.HasSuffix(host, ":") {
		// An empty port ("example.com:") is not valid either.
		if port != "443" {
			return nil, false
		}
		host = strings.TrimSuffix(host, ":"+port)
	}
	return &BrowserRequest{
		URL:   b.URL,
		Host:  cleanText(strings.ToLower(host)),
		Path:  cleanBrowserPath(u.EscapedPath()),
		Login: b.Login,
	}, true
}

// cleanBrowserPath cleans a path as cleanText does, with the limit of a
// URL.
func cleanBrowserPath(p string) string {
	if len(p) > guestproto.MaxBrowserURL {
		p = p[:guestproto.MaxBrowserURL]
	}
	p = strings.ToValidUTF8(p, "?")
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return '?'
		}
		return r
	}, p)
}

// copyBrowser returns a copy of a browser request.
func copyBrowser(b *BrowserRequest) *BrowserRequest {
	if b == nil {
		return nil
	}
	c := *b
	return &c
}

// browserWarning returns the warning of a browser approval.
func browserWarning(b *BrowserRequest) string {
	parts := []string{warnBrowserGuest}
	host := ""
	if b != nil {
		if !b.Login {
			parts = append(parts, warnBrowserLogin)
		}
		host = b.Host
	}
	return strings.Join(append(parts, fmt.Sprintf(warnBrowserScope, host)), " ")
}
