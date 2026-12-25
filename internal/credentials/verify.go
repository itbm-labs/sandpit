package credentials

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/itbm-labs/sandpit/internal/oauth"
)

// The check of a secret with the server of its service.
//
// Verify sends one request with the value to the API of the service. Each
// request reads something that costs nothing and changes nothing. The answer
// of the server stays in the daemon.

// Results of a Verification.
const (
	// VerifyAccepted tells that the server accepted the value.
	VerifyAccepted = "accepted"
	// VerifyRefused tells that the server refused the value.
	VerifyRefused = "refused"
	// VerifyUnknown tells that the server did not answer, or that its
	// answer does not tell.
	VerifyUnknown = "unknown"
)

// Verification is the result of Verify. It has no value and no text of the
// server.
type Verification struct {
	Result  string
	Message string
	// Host is the host that Verify asked.
	Host string
	// Status is the HTTP status of the answer, or 0.
	Status int
}

// ErrNoVerify tells that a service has no request for a check, or not for
// this kind of value.
var ErrNoVerify = errors.New("Sandpit cannot check this secret")

// verifyURLs are the requests of Verify: GET of the URL.
var verifyURLs = map[string]string{
	"anthropic":  "https://api.anthropic.com/v1/models?limit=1",
	"copilot":    "https://api.github.com/rate_limit",
	"github":     "https://api.github.com/rate_limit",
	"google":     "https://generativelanguage.googleapis.com/v1beta/models?pageSize=1",
	"groq":       "https://api.groq.com/openai/v1/models",
	"mistral":    "https://api.mistral.ai/v1/models",
	"openai":     "https://api.openai.com/v1/models",
	"openrouter": "https://openrouter.ai/api/v1/key",
	"xai":        "https://api.x.ai/v1/api-key",
}

const (
	// verifyTimeout limits the time of the request of Verify.
	verifyTimeout = 20 * time.Second
	// maxVerifyBody is the most of an answer that Verify reads, so that the
	// connection can be used again.
	maxVerifyBody = 64 << 10
	// maxVerifyText limits the text of a connection error.
	maxVerifyText = 200
)

// CanVerify tells if Verify has a request for the service.
func CanVerify(service string) bool { return verifyURLs[service] != "" }

// Verify asks the server of a built-in service if it accepts the value. The
// client gives the proxy and the root certificates; Verify follows no
// redirect. An error wraps ErrNoVerify when there is no check for the value.
// A server that does not answer is a result, not an error.
func Verify(ctx context.Context, client *http.Client, service string, val []byte) (Verification, error) {
	link := verifyURLs[service]
	real := bytes.TrimSpace(val)
	switch {
	case link == "":
		return Verification{}, fmt.Errorf("%w: the service %s has no request for it", ErrNoVerify, service)
	case oauth.IsToken(val):
		return Verification{}, fmt.Errorf("%w: it is a login, and the daemon refreshes it when a sandbox uses it", ErrNoVerify)
	case service == "anthropic" && bytes.HasPrefix(real, []byte("sk-ant-oat")):
		return Verification{}, fmt.Errorf("%w: it is a token of a Claude subscription, and the API has no request for such a token", ErrNoVerify)
	}
	ctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return Verification{}, err
	}
	r.Header.Set("User-Agent", "sandpit")
	r.Header.Set("Accept", "application/json")
	if service == "anthropic" {
		r.Header.Set("Anthropic-Version", "2023-06-01")
	}
	host := r.URL.Hostname()
	if err := inject(r, value{b: Binding{Service: service}, cs: compiled[service], real: real}, host, 443); err != nil {
		return Verification{}, err
	}
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	out := Verification{Result: VerifyUnknown, Host: host}
	resp, err := c.Do(r)
	if err != nil {
		out.Message = fmt.Sprintf("The daemon cannot connect to %s: %s.", host, verifyError(err))
		return out, nil
	}
	defer resp.Body.Close()
	out.Status = resp.StatusCode
	refused := refusedAnswer(resp, service)
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxVerifyBody))
	switch {
	case refused:
		out.Result = VerifyRefused
		out.Message = fmt.Sprintf("%s refused the credential with HTTP %d.", host, out.Status)
	case out.Status >= 200 && out.Status < 300:
		out.Result = VerifyAccepted
		out.Message = host + " accepted the credential."
		if service == "copilot" {
			out.Message += " This does not tell if the token has the permission Copilot Requests."
		}
	case out.Status == http.StatusForbidden:
		out.Message = fmt.Sprintf("%s answered HTTP 403. The credential can be correct, but with no right for this check.", host)
	default:
		out.Message = fmt.Sprintf("%s answered HTTP %d, which does not tell if the credential is correct.", host, out.Status)
	}
	return out, nil
}

// verifyError returns the text of a connection error with no URL and no
// control character: a server can write the names in its certificate.
func verifyError(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Sprintf("no answer in %s", verifyTimeout)
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	text := strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, err.Error())
	if len(text) > maxVerifyText {
		text = strings.ToValidUTF8(text[:maxVerifyText], "") + "..."
	}
	return text
}
