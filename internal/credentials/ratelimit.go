package credentials

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
)

// Rate limits of the credential bindings.
//
// The settings key credentials.rate_limits gives a rate limit to a
// binding, or to each binding with "*". A binding is a service (for
// example "anthropic"), a custom secret, a kit credential
// ("kit:<name>", see KitBindingName) or the credential of an MCP server
// ("mcp:<server>", see MCPBindingName). A RateLimiter keeps a token
// bucket for each sandbox and binding. A bucket holds N requests and
// fills again at N requests in each period of the limit. It starts full.
//
// One request into which the gateway writes the value of a binding takes
// one request from the bucket of that binding, also when the gateway
// writes the value in more than one place. For a request of more than one
// binding, all buckets must have a request, else the request takes from
// no bucket. A request over the limit gets a *RateLimitError, and the
// gateway does not send it.
//
// The limiter reads the settings for each request, so a change of the
// settings file has an effect at the next request. A bucket keeps its
// used requests when its limit changes. The buckets are in memory only:
// a restart of the daemon fills them, and a removed sandbox loses them
// (see Watch).

// maxKeyQuote is the largest number of bytes of a bad key in the error of
// ParseBindingKey.
const maxKeyQuote = 32

// MCPPrefix starts the binding name of the credential of an MCP server.
const MCPPrefix = "mcp:"

// MCPBindingName returns the binding name of the credential of the MCP
// server with the name server: MCPPrefix and the name.
func MCPBindingName(server string) string { return MCPPrefix + server }

// Kinds of a BindingKey.
const (
	// BindingAny is the key "*" (config.AnyBinding): the limit of each
	// binding that has no limit of its own.
	BindingAny = "any"
	// BindingName is the name of a service or of a custom secret.
	BindingName = "name"
	// BindingKit is "kit:<name>", a kit credential.
	BindingKit = "kit"
	// BindingMCP is "mcp:<server>", the credential of an MCP server.
	BindingMCP = "mcp"
)

// BindingKey is a key of credentials.rate_limits.
type BindingKey struct {
	// Kind is BindingAny, BindingName, BindingKit or BindingMCP.
	Kind string
	// Name is the name after the prefix, or "" for BindingAny.
	Name string
}

// String returns the key as the settings file has it.
func (k BindingKey) String() string {
	switch k.Kind {
	case BindingAny:
		return config.AnyBinding
	case BindingKit:
		return KitPrefix + k.Name
	case BindingMCP:
		return MCPPrefix + k.Name
	}
	return k.Name
}

// ParseBindingKey reads a key of credentials.rate_limits: "*", a name, or
// "kit:" or "mcp:" and a name. A name has letters, digits, ".", "_" and
// "-", and starts with a letter or a digit. The whole key has at most
// config.MaxBindingName characters. Settings.Validate accepts the same
// keys.
func ParseBindingKey(s string) (BindingKey, error) {
	if s == config.AnyBinding {
		return BindingKey{Kind: BindingAny}, nil
	}
	bad := func() (BindingKey, error) {
		// The error shows at most maxKeyQuote bytes of the key, so that
		// the quoted text stays short.
		q, more := s, ""
		if len(q) > maxKeyQuote {
			q, more = q[:maxKeyQuote], "..."
		}
		return BindingKey{}, fmt.Errorf("%s%s is not a binding name; use \"*\", a service, a custom secret, kit:<name> or mcp:<server>, with at most %d characters",
			strconv.QuoteToASCII(q), more, config.MaxBindingName)
	}
	if len(s) > config.MaxBindingName {
		return bad()
	}
	k := BindingKey{Kind: BindingName, Name: s}
	switch {
	case len(s) >= len(KitPrefix) && s[:len(KitPrefix)] == KitPrefix:
		k = BindingKey{Kind: BindingKit, Name: s[len(KitPrefix):]}
	case len(s) >= len(MCPPrefix) && s[:len(MCPPrefix)] == MCPPrefix:
		k = BindingKey{Kind: BindingMCP, Name: s[len(MCPPrefix):]}
	}
	if !validBindingName(k.Name) {
		return bad()
	}
	return k, nil
}

// validBindingName tells if s is a name of a binding key: letters,
// digits, ".", "_" and "-", with a letter or a digit first.
func validBindingName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case (c == '.' || c == '_' || c == '-') && i > 0:
		default:
			return false
		}
	}
	return true
}

// RateLimitError is the error of a request over the rate limit of a
// binding. Its text has no secret and no request data, so the gateway
// can show it to the guest.
type RateLimitError struct {
	// Sandbox is the name of the sandbox.
	Sandbox string
	// Binding is the name of the binding over its limit.
	Binding string
	// Limit is the rate limit of the binding.
	Limit config.RateLimit
	// RetryAfter is the time until the bucket of the binding has a
	// request again. It is at least one second.
	RetryAfter time.Duration
}

// Error tells which binding is over which limit, and when to try again.
func (e *RateLimitError) Error() string {
	n, unit := e.RetryAfterSeconds(), "seconds"
	if n == 1 {
		unit = "second"
	}
	return fmt.Sprintf("the credential %s is over its rate limit of %s; try again in %d %s",
		e.Binding, e.Limit, n, unit)
}

// RetryAfterSeconds returns RetryAfter in whole seconds, rounded up, for
// the Retry-After header. It is at least 1.
func (e *RateLimitError) RetryAfterSeconds() int {
	s := int(math.Ceil(e.RetryAfter.Seconds()))
	return max(s, 1)
}

// Times of the limiter.
const (
	// rateAlertGap is the shortest time between two credential-rate
	// alerts for one binding of one sandbox.
	rateAlertGap = time.Minute
	// rateSweepGap is the time between two sweeps of the buckets.
	rateSweepGap = time.Minute
	// rateWatchBuffer is the buffer of the subscription of Watch.
	rateWatchBuffer = 256
)

// RateLimitOptions configure NewRateLimiter.
type RateLimitOptions struct {
	// Settings returns the settings in force. The limiter reads
	// credentials.rate_limits from them for each request. With nil, no
	// binding has a limit.
	Settings func() config.Settings
	// Alerts gets the credential-rate alerts. *events.Bus satisfies it.
	// Nil sends no alert.
	Alerts interface {
		Alert(sandbox string, a events.Alert)
	}
	// Logger gets a warning with each alert. Nil means no log.
	Logger *slog.Logger
	// Now returns the time. Nil means time.Now. Tests set it.
	Now func() time.Time
}

// RateLimiter keeps the rate limits of the credential bindings of each
// sandbox. Its methods are safe for concurrent use. A nil *RateLimiter
// has no limit.
type RateLimiter struct {
	opts RateLimitOptions
	log  *slog.Logger

	mu      sync.Mutex
	buckets map[rateKey]*rateBucket
	// alerted is the time of the last alert of each bucket.
	alerted map[rateKey]time.Time
	swept   time.Time
}

// rateKey selects the bucket of one binding of one sandbox.
type rateKey struct {
	sandbox string
	binding string
}

// rateBucket is the token bucket of one binding of one sandbox.
type rateBucket struct {
	limit  config.RateLimit
	tokens float64
	at     time.Time
}

// NewRateLimiter returns a limiter with the options.
func NewRateLimiter(opts RateLimitOptions) *RateLimiter {
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &RateLimiter{opts: opts, log: log, buckets: map[rateKey]*rateBucket{}, alerted: map[rateKey]time.Time{}}
}

// Take takes one request from the bucket of each binding of the sandbox.
// A binding name that is in the list more than once counts once. It
// returns nil, or a *RateLimitError when a bucket is empty: then it takes
// from no bucket, and it sends a credential-rate alert, at most once a
// minute for each sandbox and binding. host is the host of the request
// for the alert; the caller removes each secret value from it.
func (l *RateLimiter) Take(sandbox, host string, bindings ...string) error {
	if e := l.take(sandbox, func() string { return host }, bindings); e != nil {
		return e
	}
	return nil
}

// take is Take with a typed result. host returns the host for the
// alert; take calls it only for an alert.
func (l *RateLimiter) take(sandbox string, host func() string, bindings []string) *RateLimitError {
	if l == nil || l.opts.Settings == nil || len(bindings) == 0 {
		return nil
	}
	s := l.opts.Settings()
	if len(s.Credentials.RateLimits) == 0 {
		return nil
	}
	now := l.opts.Now()

	l.mu.Lock()
	l.sweepLocked(now)
	var took []*rateBucket
	var over *RateLimitError
	var alerts []*RateLimitError
	seen := make(map[string]bool, len(bindings))
	for _, b := range bindings {
		if seen[b] {
			continue
		}
		seen[b] = true
		limit, ok := limitFor(s, b)
		if !ok {
			continue
		}
		k := rateKey{sandbox: sandbox, binding: b}
		bk := l.buckets[k]
		if bk == nil {
			bk = &rateBucket{limit: limit, tokens: float64(limit.N), at: now}
			l.buckets[k] = bk
		}
		bk.refill(now)
		bk.setLimit(limit)
		if bk.tokens >= 1 {
			took = append(took, bk)
			continue
		}
		e := &RateLimitError{Sandbox: sandbox, Binding: b, Limit: limit, RetryAfter: bk.wait()}
		if over == nil || e.RetryAfter > over.RetryAfter {
			over = e
		}
		if last, ok := l.alerted[k]; !ok || now.Sub(last) >= rateAlertGap || now.Before(last) {
			l.alerted[k] = now
			alerts = append(alerts, e)
		}
	}
	if over == nil {
		for _, bk := range took {
			bk.tokens--
		}
	}
	l.mu.Unlock()

	if len(alerts) > 0 {
		h := host()
		for _, e := range alerts {
			l.alert(e, h)
		}
	}
	return over
}

// alert logs a warning and sends a credential-rate alert for e.
func (l *RateLimiter) alert(e *RateLimitError, host string) {
	l.log.Warn("credentials: a credential binding is over its rate limit; the gateway refuses its requests",
		"sandbox", e.Sandbox, "binding", e.Binding, "limit", e.Limit.String())
	if l.opts.Alerts == nil {
		return
	}
	details := map[string]string{
		"sandbox": e.Sandbox,
		"binding": e.Binding,
		"limit":   e.Limit.String(),
	}
	if host != "" {
		details["host"] = host
	}
	l.opts.Alerts.Alert(e.Sandbox, events.Alert{
		Kind: events.AlertCredentialRate,
		Message: fmt.Sprintf("The sandbox %s sent more requests with the credential %s than its rate limit of %s allows. The gateway refuses these requests until the limit allows them again.",
			e.Sandbox, e.Binding, e.Limit),
		Details: details,
	})
}

// limitFor returns the rate limit of a binding in the settings: the limit
// of its own key, else the limit of config.AnyBinding. A limit with no
// requests or no period is no limit.
func limitFor(s config.Settings, binding string) (config.RateLimit, bool) {
	r, ok := s.CredentialRateLimit(binding)
	if !ok || r.N <= 0 || r.Per <= 0 {
		return config.RateLimit{}, false
	}
	return r, true
}

// refill adds the requests of the time since the last refill, up to the
// limit.
func (b *rateBucket) refill(now time.Time) {
	if !now.After(b.at) {
		return
	}
	n := float64(b.limit.N)
	b.tokens = min(n, b.tokens+n*now.Sub(b.at).Seconds()/b.limit.Per.Seconds())
	b.at = now
}

// setLimit changes the limit of the bucket. The bucket keeps its used
// requests: a larger limit gives the new requests at once, and a smaller
// limit can leave the bucket empty.
func (b *rateBucket) setLimit(r config.RateLimit) {
	if b.limit == r {
		return
	}
	used := float64(b.limit.N) - b.tokens
	b.limit = r
	b.tokens = min(max(float64(r.N)-used, 0), float64(r.N))
}

// wait returns the time until the bucket has one request.
func (b *rateBucket) wait() time.Duration {
	need := 1 - b.tokens
	if need <= 0 {
		return 0
	}
	d := time.Duration(need * float64(b.limit.Per) / float64(b.limit.N))
	return max(d, time.Second)
}

// sweepLocked drops the buckets that are full again and the old alert
// times, at most once in rateSweepGap. A full bucket is the same as no
// bucket. The caller holds l.mu.
func (l *RateLimiter) sweepLocked(now time.Time) {
	if !l.swept.IsZero() && now.Sub(l.swept) < rateSweepGap && !now.Before(l.swept) {
		return
	}
	l.swept = now
	for k, bk := range l.buckets {
		bk.refill(now)
		if bk.tokens >= float64(bk.limit.N) {
			delete(l.buckets, k)
		}
	}
	for k, t := range l.alerted {
		if now.Sub(t) >= rateAlertGap || now.Before(t) {
			delete(l.alerted, k)
		}
	}
}

// Forget drops the buckets and the alert times of a sandbox. A new
// sandbox with the same name then starts with full buckets.
func (l *RateLimiter) Forget(sandbox string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for k := range l.buckets {
		if k.sandbox == sandbox {
			delete(l.buckets, k)
		}
	}
	for k := range l.alerted {
		if k.sandbox == sandbox {
			delete(l.alerted, k)
		}
	}
}

// Watch calls Forget for each sandbox that the bus reports as removed (a
// sandbox.state event with the state "removed"), until ctx ends. Run it
// in a goroutine of its own. When the subscription loses an event, the
// sweep still drops the buckets of the sandbox once they are full again.
func (l *RateLimiter) Watch(ctx context.Context, bus *events.Bus) {
	if l == nil || bus == nil {
		return
	}
	sub := bus.SubscribeBuffered(events.Filter{Types: []string{events.TypeSandboxState}}, rateWatchBuffer)
	defer sub.Close()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-sub.C:
			if !ok {
				return
			}
			if name, ok := removedSandbox(ev); ok {
				l.Forget(name)
			}
		}
	}
}

// removedSandbox returns the name of the sandbox of a sandbox.state event
// with the state "removed".
func removedSandbox(ev events.Event) (string, bool) {
	data, err := json.Marshal(ev.Data)
	if err != nil {
		return "", false
	}
	var st struct {
		Name  string `json:"name"`
		State string `json:"state"`
	}
	if err := json.Unmarshal(data, &st); err != nil || st.State != "removed" {
		return "", false
	}
	if st.Name == "" {
		st.Name = ev.Sandbox
	}
	return st.Name, st.Name != ""
}

// TakeRate takes one request from the rate limit of each binding of the
// sandbox, as Prepare does for the bindings that it writes. The MCP
// gateway calls it for the credential of an MCP server (MCPBindingName)
// in a sandbox with no bindings, before it writes the credential. With
// bindings, it uses Values.PrepareRate. TakeRate returns nil, or a
// *RateLimitError for a request over the limit, which the caller must not
// send. host is the host of the request for the alert, with no secret
// value in it. An injector with no RateLimiter
// (InjectorOptions.RateLimits) has no limit.
func (i *Injector) TakeRate(sandbox, host string, bindings ...string) error {
	if i == nil {
		return nil
	}
	return i.limits.Take(sandbox, host, bindings...)
}

// PrepareRate is Prepare with more bindings in extra, for example the
// binding of the credential of an MCP server (MCPBindingName), which the
// caller writes into the request after Prepare. Each one takes one request
// from its rate limit together with the bindings that Prepare writes: all
// or nothing, after the misuse check. Over a limit, PrepareRate writes no
// value and returns a *RateLimitError. The caller must not send the
// request then. With no bindings of the sandbox, only extra count.
func (v *Values) PrepareRate(r *http.Request, host string, tls bool, extra ...string) (*Misuse, error) {
	return v.prepare(r, host, tls, extra...)
}

// takeRate takes one request from the rate limit of each binding, for a
// request to host. The values remove the secret values from host for the
// alert.
func (v *Values) takeRate(host string, bindings []string) error {
	if v == nil || v.limits == nil || len(bindings) == 0 {
		return nil
	}
	if e := v.limits.take(v.sandbox, func() string { return v.redact(host) }, bindings); e != nil {
		return e
	}
	return nil
}

// oauthUsed tells if the OAuth record of v goes into the request: the
// access token into a request to an API host of the provider (see
// injectOAuth), or the record into the answer of the gateway to a POST
// to a token endpoint of the provider.
func (v value) oauthUsed(r *http.Request, host string, port uint16) bool {
	if v.prov == nil {
		return false
	}
	path := r.URL.EscapedPath()
	if v.prov.p.IsTokenURL(host, path) {
		return r.Method == http.MethodPost
	}
	return v.prov.isAPIHost(host, port) && v.tokErr == nil && !v.prov.p.IsBlocked(r.Method, host, path)
}

// customUsed tells if the custom secret owner o can write its value into
// the request (see replaceCustom): its placeholder is in a header value,
// also in the decoded credentials of a Basic auth value, or in the query,
// also escaped. A body with no content coding can also have the
// placeholder, and the gateway changes it while it sends it, so a request
// with such a body counts too.
func customUsed(r *http.Request, o value) bool {
	if o.b.Placeholder == "" {
		return false
	}
	return customInHead(r, o) || slices.Contains(o.places, PlaceBody) && customBody(r)
}

// customBody tells if the request has a body in which the gateway can find
// a placeholder.
func customBody(r *http.Request) bool {
	return r.Body != nil && r.Body != http.NoBody && identityBody(r.Header)
}

// customInHead tells if the gateway replaces the placeholder of the custom
// secret owner o in a header value or in the query.
func customInHead(r *http.Request, o value) bool {
	return slices.Contains(o.places, PlaceHeader) && customInHeader(r, o) ||
		slices.Contains(o.places, PlaceQuery) && customInQuery(r, o)
}

// customInHeader tells if the placeholder of the custom secret owner o is in
// a header value, as customUsed looks for it.
func customInHeader(r *http.Request, o value) bool {
	p := o.b.Placeholder
	if p == "" {
		return false
	}
	for _, vs := range r.Header {
		for _, hv := range vs {
			if strings.Contains(hv, p) || strings.Contains(basicAuth(hv), p) {
				return true
			}
		}
	}
	return false
}

// customInQuery tells if the placeholder of the custom secret owner o is in
// the query, as customUsed looks for it.
func customInQuery(r *http.Request, o value) bool {
	p := o.b.Placeholder
	if p == "" {
		return false
	}
	if q := r.URL.RawQuery; q != "" {
		if strings.Contains(q, p) {
			return true
		}
		for _, part := range strings.Split(q, "&") {
			for _, t := range strings.SplitN(part, "=", 2) {
				if strings.Contains(unescape(t), p) {
					return true
				}
			}
		}
	}
	return false
}
