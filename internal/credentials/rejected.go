package credentials

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// Rejected credentials.
//
// A server can refuse a credential that the gateway wrote into a request,
// for example with HTTP 401 for a key that the user revoked. The guest has
// only a placeholder, so the agent and the user cannot see the cause from
// the sandbox. The gateway gives each answer to Injector.Answered. A
// Rejections keeps the last refusal of each secret in memory, and sends an
// alert. The server shows the refusal with the secret until the secret has
// a new value, or until a server accepts a request with it.
//
// An answer of a server is not a proof that the value is wrong: a server
// can ask for a second factor, and an open page answers 200 for each
// request. So the state is information for the user, and it never changes
// what the gateway writes, except for Git reads (see DropForGitRead).

// Use is a secret whose value Prepare wrote into a request.
type Use struct {
	// Scope and Name are the entry of the secret store.
	Scope string
	Name  string
	// Custom is true for a custom secret, and Login for an OAuth login.
	Custom bool
	Login  bool
	// service is the built-in service of the binding.
	service string
	// sum is a hash of the value, to see if two uses have the same value.
	sum [sha256.Size]byte
}

// use returns the Use of v.
func (v *value) use() Use {
	u := Use{Scope: v.scope, Name: v.b.Service, Custom: v.b.Custom, Login: v.format == ValueOAuth, service: v.b.Service, sum: sha256.Sum256(v.real)}
	if v.b.Kit != nil {
		u.Name, u.service = v.b.Kit.Secret, ""
	}
	return u
}

// Rejection is the last refusal of a secret.
type Rejection struct {
	Scope   string
	Name    string
	Custom  bool
	Login   bool
	Sandbox string
	// Host is the host and the port that refused the secret, with no
	// secret value in it.
	Host string
	// Status is the HTTP status of the answer.
	Status int
	Time   time.Time

	// loaded is the time when the gateway read the value.
	loaded time.Time
	sum    [sha256.Size]byte
}

// Text tells what the server did, with no advice.
func (r Rejection) Text() string {
	return fmt.Sprintf("%s refused the credential with HTTP %d", r.Host, r.Status)
}

// Advice tells how to correct the secret. helper is the credential helper
// of the secret, or "".
func (r Rejection) Advice(helper string) string {
	switch {
	case helper != "":
		return "The credential helper " + helper + " gives this value. Correct the value there."
	case r.Login:
		return "To log in again, run: sandpit secret login " + r.Name + secrets.ScopeFlag(r.Scope)
	default:
		return "To set a new value, run: sandpit secret set " + r.Name + secrets.ScopeFlag(r.Scope)
	}
}

// rejectedAlertEvery is the shortest time between two alerts for the same
// value of a secret.
const rejectedAlertEvery = 5 * time.Minute

// maxRejections limits the secrets of a Rejections. There are fewer
// secrets than this in a normal store; a removed secret stays until the
// daemon stops.
const maxRejections = 4096

// RejectionOptions configure NewRejections.
type RejectionOptions struct {
	// Bus gets the alerts of kind events.AlertCredentialRejected. Nil
	// means no alerts.
	Bus *events.Bus
	// Logger logs the refusals. Nil means no log.
	Logger *slog.Logger
	// Helper returns the credential helper of a secret, or "". Nil means
	// that no secret has one.
	Helper func(scope, name string) string
}

// Rejections keeps the last refusal of each secret. A nil *Rejections
// keeps nothing. It is safe for concurrent use.
type Rejections struct {
	o   RejectionOptions
	now func() time.Time

	mu      sync.Mutex
	last    map[[2]string]Rejection
	alerted map[[2]string]Rejection
	// verified are the secrets that a server accepted in a check.
	verified map[[2]string]verified
}

// verified is a value that a server accepted in a check (Verify).
type verified struct {
	host   string
	time   time.Time
	loaded time.Time
}

// NewRejections returns an empty Rejections.
func NewRejections(o RejectionOptions) *Rejections {
	return &Rejections{o: o, now: time.Now, last: map[[2]string]Rejection{}, alerted: map[[2]string]Rejection{}, verified: map[[2]string]verified{}}
}

// Get returns the last refusal of a secret whose entry in the store changed
// at updated. A refusal of a value that the gateway read before that time
// does not count.
func (x *Rejections) Get(scope, name string, updated time.Time) (Rejection, bool) {
	if x == nil {
		return Rejection{}, false
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	r, ok := x.last[[2]string{scope, name}]
	if !ok || r.loaded.Before(updated) {
		return Rejection{}, false
	}
	return r, true
}

// Verified keeps the result of a check of a secret (Verify). loaded is the
// time when the caller read the value. It sends no alert: the caller tells
// the user the result.
func (x *Rejections) Verified(scope, name string, v Verification, value []byte, loaded time.Time) {
	if x == nil {
		return
	}
	k := [2]string{scope, name}
	switch v.Result {
	case VerifyAccepted:
		x.accepted(scope, name, loaded)
		x.mu.Lock()
		defer x.mu.Unlock()
		if _, ok := x.verified[k]; ok || len(x.verified) < maxRejections {
			x.verified[k] = verified{host: v.Host, time: x.now(), loaded: loaded}
		}
	case VerifyRefused:
		x.mu.Lock()
		defer x.mu.Unlock()
		if _, ok := x.last[k]; !ok && len(x.last) >= maxRejections {
			return
		}
		r := Rejection{Scope: scope, Name: name, Host: v.Host, Status: v.Status, Time: x.now(), loaded: loaded, sum: sha256.Sum256(bytes.TrimSpace(value))}
		x.last[k], x.alerted[k] = r, r
		delete(x.verified, k)
	}
}

// Accepted returns the host and the time of the last check in which a server
// accepted the secret. updated is as for Get. A later refusal counts more:
// call Get first.
func (x *Rejections) Accepted(scope, name string, updated time.Time) (host string, at time.Time, ok bool) {
	if x == nil {
		return "", time.Time{}, false
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	v, ok := x.verified[[2]string{scope, name}]
	if !ok || v.loaded.Before(updated) {
		return "", time.Time{}, false
	}
	return v.host, v.time, true
}

// helper returns the credential helper of a secret, or "".
func (x *Rejections) helper(scope, name string) string {
	if x.o.Helper == nil {
		return ""
	}
	return x.o.Helper(scope, name)
}

// refused keeps a refusal, and sends an alert when it is the first one for
// this value in rejectedAlertEvery. An OAuth login gets no alert: an access
// token can end at any time, and the agent then asks for a new one. The
// alert events.AlertOAuthNeedsLogin tells when the login itself ended.
func (x *Rejections) refused(r Rejection) {
	k := [2]string{r.Scope, r.Name}
	x.mu.Lock()
	if old, ok := x.last[k]; ok && r.loaded.Before(old.loaded) {
		// The answer to an older request came late.
		x.mu.Unlock()
		return
	}
	if _, ok := x.last[k]; !ok && len(x.last) >= maxRejections {
		x.mu.Unlock()
		return
	}
	x.last[k] = r
	delete(x.verified, k)
	a, had := x.alerted[k]
	send := !r.Login && (!had || a.sum != r.sum || r.Time.Sub(a.Time) >= rejectedAlertEvery)
	if send {
		x.alerted[k] = r
	}
	x.mu.Unlock()
	if !send {
		return
	}
	helper := x.helper(r.Scope, r.Name)
	if x.o.Logger != nil {
		x.o.Logger.Warn("credentials: a server refused a secret", "scope", r.Scope, "name", r.Name, "host", r.Host, "status", r.Status, "sandbox", r.Sandbox)
	}
	if x.o.Bus == nil {
		return
	}
	x.o.Bus.Alert(r.Sandbox, events.Alert{
		Kind:    events.AlertCredentialRejected,
		Message: fmt.Sprintf("The secret %s (%s) did not work: %s. %s", r.Name, secrets.ScopeText(r.Scope), r.Text(), r.Advice(helper)),
		Details: map[string]string{
			"sandbox": r.Sandbox,
			"host":    r.Host,
			"scope":   r.Scope,
			"name":    r.Name,
			"status":  fmt.Sprint(r.Status),
		},
	})
}

// accepted removes the refusal of a secret after a server accepted a value
// that the gateway read at the time loaded.
func (x *Rejections) accepted(scope, name string, loaded time.Time) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if len(x.last) == 0 {
		return
	}
	k := [2]string{scope, name}
	if r, ok := x.last[k]; ok && !loaded.Before(r.loaded) {
		delete(x.last, k)
	}
}

// refuses tells if the last refusal was for the same value as u.
func (x *Rejections) refuses(u Use) bool {
	if x == nil {
		return false
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	r, ok := x.last[[2]string{u.Scope, u.Name}]
	return ok && r.sum == u.sum
}

// maxErrorPeek is the largest error body that Answered reads to find a
// refused key.
const maxErrorPeek = 16 << 10

// badKeyTexts are the services that refuse a key with HTTP 400, and a text
// of the error body that is only there for a bad key.
var badKeyTexts = map[string]string{
	"google": "API_KEY_INVALID",
	"xai":    "Incorrect API key",
}

// awsBadKeys are the error types of AWS for a key that does not exist, that
// expired, or that has another secret key. AWS answers 400 or 403.
var awsBadKeys = []string{
	"UnrecognizedClientException", "InvalidClientTokenId", "ExpiredTokenException", "ExpiredToken", "InvalidSignatureException",
}

// refusedAnswer tells if resp refuses the credential of service. It can
// read a short error body, and puts it back.
func refusedAnswer(resp *http.Response, service string) bool {
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return true
	case http.StatusBadRequest, http.StatusForbidden:
	default:
		return false
	}
	if service == "aws" {
		t, _, _ := strings.Cut(resp.Header.Get("X-Amzn-Errortype"), ":")
		for _, bad := range awsBadKeys {
			if t == bad {
				return true
			}
		}
		return false
	}
	text, ok := badKeyTexts[service]
	if !ok || resp.StatusCode != http.StatusBadRequest || resp.Body == nil || resp.Header.Get("Content-Encoding") != "" {
		return false
	}
	head, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorPeek))
	rest := io.Reader(resp.Body)
	if err != nil {
		// The next reader gets the same error after the same bytes.
		rest = bodyError{err}
	}
	resp.Body = &peekedBody{Reader: io.MultiReader(bytes.NewReader(head), rest), Closer: resp.Body}
	return bytes.Contains(head, []byte(text))
}

type bodyError struct{ err error }

func (r bodyError) Read([]byte) (int, error) { return 0, r.err }

type peekedBody struct {
	io.Reader
	io.Closer
}

// Answered tells the Rejections of the injector (InjectorOptions.Rejections)
// what a server answered to a request that Prepare changed with these
// values. host is the host and the port of the request. When the server
// refused a credential, Answered returns a text for the record of the
// request, else "". The text has no secret value.
//
// The proxy calls it for the final answer of a server, before
// ScrubResponse, and not for an answer that the gateway made.
func (v *Values) Answered(resp *http.Response, host string) string {
	if v == nil || resp == nil || len(v.used) == 0 {
		return ""
	}
	var texts []string
	for _, u := range v.used {
		if !refusedAnswer(resp, u.service) {
			if resp.StatusCode < 400 && v.rejections != nil {
				v.rejections.accepted(u.Scope, u.Name, v.loaded)
			}
			continue
		}
		r := Rejection{Scope: u.Scope, Name: u.Name, Custom: u.Custom, Login: u.Login, Sandbox: v.sandbox,
			Host: v.redact(host), Status: resp.StatusCode, loaded: v.loaded, sum: u.sum}
		helper := ""
		if x := v.rejections; x != nil {
			r.Time = x.now()
			x.refused(r)
			helper = x.helper(u.Scope, u.Name)
		}
		texts = append(texts, fmt.Sprintf("The server refused the secret %s (%s) with HTTP %d. %s", u.Name, secrets.ScopeText(u.Scope), r.Status, r.Advice(helper)))
	}
	return strings.Join(texts, " ")
}

// Git reads of public repositories.
//
// The gateway writes the github secret into each request to github.com. When
// GitHub refuses the secret, a clone of a public repository fails, but it
// works with no secret. A Git fetch starts with a GET of info/refs, then it
// sends one or more POST requests to git-upload-pack. GitReadRetry gives the
// GET a second try with no secret, and DropForGitRead sends the POST
// requests with no secret while the refusal of the value counts. So the
// gateway never holds the body of a POST request.

// gitService is the service whose Git reads can go with no secret.
const gitService = "github"

// gitReadPath tells if r is a request of a Git fetch: the GET of info/refs
// (first is true), or a POST to git-upload-pack.
func gitReadPath(r *http.Request) (first, ok bool) {
	p := r.URL.EscapedPath()
	switch r.Method {
	case http.MethodGet:
		return true, strings.HasSuffix(p, "/info/refs") && r.URL.Query().Get("service") == "git-upload-pack"
	case http.MethodPost:
		return false, strings.HasSuffix(p, "/git-upload-pack")
	}
	return false, false
}

// gitUse returns the use of the github secret when it is the only secret of
// the request.
func (v *Values) gitUse() (Use, bool) {
	if v == nil || len(v.used) != 1 || v.used[0].service != gitService {
		return Use{}, false
	}
	return v.used[0], true
}

// GitReadRetry returns the request for the second try of a Git read with no
// credential, after the server answered 401 to r. ok is false when there is
// no second try. r is the request after Prepare.
func (v *Values) GitReadRetry(r *http.Request) (*http.Request, bool) {
	if _, ok := v.gitUse(); !ok {
		return nil, false
	}
	if first, ok := gitReadPath(r); !ok || !first || r.Body != nil && r.Body != http.NoBody {
		return nil, false
	}
	n := r.Clone(r.Context())
	n.Header.Del("Authorization")
	return n, true
}

// DropForGitRead removes the github credential from a POST request of a Git
// fetch when GitHub refused this value before, and tells if it did. Call it
// after Prepare. The request then counts as a request with no secret.
func (v *Values) DropForGitRead(r *http.Request) bool {
	u, ok := v.gitUse()
	if !ok || !v.rejections.refuses(u) {
		return false
	}
	if first, ok := gitReadPath(r); !ok || first {
		return false
	}
	r.Header.Del("Authorization")
	v.used = nil
	return true
}

// SecretError tells that the daemon could not get the value of a secret
// from its credential helper, for a request to a host of the secret. The
// text has no detail of the helper, so the proxy can show it to the guest.
type SecretError struct {
	Scope string
	Name  string
	// Helper is the name of the credential helper.
	Helper string
	Err    error
}

func (e *SecretError) Error() string {
	return fmt.Sprintf("the credential helper %s did not give the secret %s (%s), so the gateway did not send the request", e.Helper, e.Name, secrets.ScopeText(e.Scope))
}

// Unwrap returns the cause.
func (e *SecretError) Unwrap() error { return e.Err }

// Hint tells the user what to do.
func (e *SecretError) Hint() string {
	return "To see the error of the helper, run on the host: sandpit secret ls"
}

// helperFailure returns the *SecretError for an error of a credential
// helper, or nil for each other error. An error of one helper stops only
// the requests to the hosts of its secret. Another error of the store stops
// each request, because the gateway then knows no value.
func helperFailure(err error) *SecretError {
	var he *secrets.HelperError
	if !errors.As(err, &he) {
		return nil
	}
	return &SecretError{Scope: he.Scope, Name: he.Name, Helper: he.Helper, Err: err}
}

// helperFailed tells if err is an error of a credential helper that has the
// secret, or can have it. A helper with no value for the key gives
// secrets.ErrNotFound.
func helperFailed(err error) bool {
	return !errors.Is(err, secrets.ErrNotFound) && helperFailure(err) != nil
}
