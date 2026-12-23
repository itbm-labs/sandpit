package credentials

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// fakeClock is a clock that moves only when the test moves it.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// liveSettings are settings that a test changes while the limiter runs.
type liveSettings struct {
	mu     sync.Mutex
	limits map[string]config.RateLimit
}

func (s *liveSettings) set(limits map[string]string) {
	m := make(map[string]config.RateLimit, len(limits))
	for k, v := range limits {
		r, err := config.ParseRateLimit(v)
		if err != nil {
			panic(err)
		}
		m[k] = r
	}
	s.mu.Lock()
	s.limits = m
	s.mu.Unlock()
}

func (s *liveSettings) get() config.Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return config.Settings{Credentials: config.Credentials{RateLimits: s.limits}}
}

// alertLog keeps the alerts that the limiter sends.
type alertLog struct {
	mu     sync.Mutex
	alerts []events.Alert
	boxes  []string
}

func (a *alertLog) Alert(sandbox string, al events.Alert) {
	a.mu.Lock()
	a.alerts = append(a.alerts, al)
	a.boxes = append(a.boxes, sandbox)
	a.mu.Unlock()
}

func (a *alertLog) all() []events.Alert {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]events.Alert(nil), a.alerts...)
}

// newTestLimiter returns a limiter with the limits, a fake clock and an
// alert log.
func newTestLimiter(limits map[string]string) (*RateLimiter, *liveSettings, *fakeClock, *alertLog) {
	ls := &liveSettings{}
	ls.set(limits)
	clock := newFakeClock()
	alerts := &alertLog{}
	l := NewRateLimiter(RateLimitOptions{Settings: ls.get, Alerts: alerts, Now: clock.Now})
	return l, ls, clock, alerts
}

// rateErr returns the *RateLimitError of err, or nil.
func rateErr(err error) *RateLimitError {
	var e *RateLimitError
	if errors.As(err, &e) {
		return e
	}
	return nil
}

func TestParseBindingKey(t *testing.T) {
	tests := []struct {
		in   string
		want BindingKey
		ok   bool
	}{
		{"*", BindingKey{Kind: BindingAny}, true},
		{"anthropic", BindingKey{Kind: BindingName, Name: "anthropic"}, true},
		{"my.secret_1-x", BindingKey{Kind: BindingName, Name: "my.secret_1-x"}, true},
		{"kit:acme-token", BindingKey{Kind: BindingKit, Name: "acme-token"}, true},
		{"mcp:github", BindingKey{Kind: BindingMCP, Name: "github"}, true},
		{"0abc", BindingKey{Kind: BindingName, Name: "0abc"}, true},
		{strings.Repeat("a", config.MaxBindingName), BindingKey{Kind: BindingName, Name: strings.Repeat("a", config.MaxBindingName)}, true},
		{"", BindingKey{}, false},
		{"**", BindingKey{}, false},
		{"kit:", BindingKey{}, false},
		{"mcp:", BindingKey{}, false},
		{"kit:mcp:x", BindingKey{}, false},
		{"MCP:x", BindingKey{}, false},
		{"-abc", BindingKey{}, false},
		{".abc", BindingKey{}, false},
		{"kit:-abc", BindingKey{}, false},
		{"a b", BindingKey{}, false},
		{"a/b", BindingKey{}, false},
		{"global/github", BindingKey{}, false},
		{"é", BindingKey{}, false},
		{strings.Repeat("a", config.MaxBindingName+1), BindingKey{}, false},
		{"kit:" + strings.Repeat("a", config.MaxBindingName-3), BindingKey{}, false},
	}
	for _, tt := range tests {
		got, err := ParseBindingKey(tt.in)
		if (err == nil) != tt.ok {
			t.Errorf("ParseBindingKey(%.20q) error = %v, want ok %v", tt.in, err, tt.ok)
			continue
		}
		if !tt.ok {
			if len(err.Error()) > 300 {
				t.Errorf("ParseBindingKey(%.20q): the error has %d bytes", tt.in, len(err.Error()))
			}
			continue
		}
		if got != tt.want {
			t.Errorf("ParseBindingKey(%q) = %+v, want %+v", tt.in, got, tt.want)
		}
		if got.String() != tt.in {
			t.Errorf("String() = %q, want %q", got.String(), tt.in)
		}
	}
	if MCPBindingName("github") != "mcp:github" || KitBindingName("acme") != "kit:acme" {
		t.Error("the binding names of MCP servers and kit credentials changed")
	}
}

// FuzzBindingKey checks that ParseBindingKey accepts the keys that
// Settings.Validate accepts, that a key comes back the same from String,
// and that an error is short and printable.
func FuzzBindingKey(f *testing.F) {
	for _, s := range []string{"*", "anthropic", "tok", "kit:acme", "mcp:github", "kit:", "mcp:", "-x",
		"a b", strings.Repeat("a", 65), "kit:mcp:x", "MCP:x", "x.y_z-1", "a\x00b", "\xff", "kit:\n",
		strings.Repeat("\x00", 46), strings.Repeat("\U0001F600", 16)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		k, err := ParseBindingKey(s)
		set := config.Defaults()
		set.Credentials.RateLimits = map[string]config.RateLimit{s: {N: 1, Per: time.Minute}}
		verr := set.Validate()
		if (err == nil) != (verr == nil) {
			t.Fatalf("ParseBindingKey(%q) error %v, but Validate error %v", s, err, verr)
		}
		if err != nil {
			msg := err.Error()
			if len(msg) > 300 || !utf8.ValidString(msg) || strings.ContainsAny(msg, "\x00\r\n") {
				t.Fatalf("error text %q", msg)
			}
			return
		}
		if k.String() != s {
			t.Fatalf("String() = %q, want %q", k.String(), s)
		}
		if k2, err := ParseBindingKey(k.String()); err != nil || k2 != k {
			t.Fatalf("parse of String() = %+v, %v", k2, err)
		}
		switch k.Kind {
		case BindingAny:
			if k.Name != "" {
				t.Fatalf("any key with the name %q", k.Name)
			}
		case BindingName, BindingKit, BindingMCP:
			if !validBindingName(k.Name) {
				t.Fatalf("name %q of a valid key", k.Name)
			}
		default:
			t.Fatalf("kind %q", k.Kind)
		}
	})
}

// TestRateLimitBucket checks the token bucket with a fake clock.
func TestRateLimitBucket(t *testing.T) {
	type step struct {
		advance time.Duration
		ok      bool
		retry   time.Duration // for a refused take
	}
	tests := []struct {
		name  string
		limit string
		steps []step
	}{
		{"per minute", "2/m", []step{
			{0, true, 0},
			{0, true, 0},
			{0, false, 30 * time.Second},
			{15 * time.Second, false, 15 * time.Second},
			{15 * time.Second, true, 0},
			{0, false, 30 * time.Second},
			// A long pause fills the bucket only up to its size.
			{time.Hour, true, 0},
			{0, true, 0},
			{0, false, 30 * time.Second},
		}},
		{"per second", "5/s", []step{
			{0, true, 0}, {0, true, 0}, {0, true, 0}, {0, true, 0}, {0, true, 0},
			// The wait is 200 ms; Retry-After has whole seconds.
			{0, false, time.Second},
			{200 * time.Millisecond, true, 0},
			{0, false, time.Second},
		}},
		{"per hour", "1/h", []step{
			{0, true, 0},
			{0, false, time.Hour},
			{59 * time.Minute, false, time.Minute},
			{time.Minute, true, 0},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l, _, clock, _ := newTestLimiter(map[string]string{"tok": tt.limit})
			for i, s := range tt.steps {
				clock.Add(s.advance)
				err := l.Take("box", "api.example.com", "tok")
				if (err == nil) != s.ok {
					t.Fatalf("step %d: Take = %v, want ok %v", i, err, s.ok)
				}
				if s.ok {
					continue
				}
				e := rateErr(err)
				if e == nil {
					t.Fatalf("step %d: error %T", i, err)
				}
				if e.RetryAfter < s.retry-time.Millisecond || e.RetryAfter > s.retry+time.Millisecond {
					t.Errorf("step %d: RetryAfter = %s, want %s", i, e.RetryAfter, s.retry)
				}
				if e.Sandbox != "box" || e.Binding != "tok" || e.Limit.String() != tt.limit {
					t.Errorf("step %d: error %+v", i, e)
				}
				if e.RetryAfterSeconds() < 1 {
					t.Errorf("step %d: RetryAfterSeconds = %d", i, e.RetryAfterSeconds())
				}
			}
		})
	}
}

func TestRateLimitErrorText(t *testing.T) {
	e := &RateLimitError{Sandbox: "box", Binding: "kit:acme", Limit: config.RateLimit{N: 2, Per: time.Minute}, RetryAfter: 1500 * time.Millisecond}
	if got, want := e.Error(), "the credential kit:acme is over its rate limit of 2/m; try again in 2 seconds"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if e.RetryAfterSeconds() != 2 {
		t.Errorf("RetryAfterSeconds = %d", e.RetryAfterSeconds())
	}
	e.RetryAfter = 0
	if e.RetryAfterSeconds() != 1 {
		t.Errorf("RetryAfterSeconds of 0 = %d", e.RetryAfterSeconds())
	}
	if got, want := e.Error(), "the credential kit:acme is over its rate limit of 2/m; try again in 1 second"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

// TestRateLimitScope checks the limits of own keys and of "*", and that
// each sandbox and binding has a bucket of its own.
func TestRateLimitScope(t *testing.T) {
	l, _, _, _ := newTestLimiter(map[string]string{"anthropic": "1/h", "*": "2/h", "mcp:github": "3/h"})
	counts := map[string]int{}
	for _, b := range []string{"anthropic", "tok", "kit:acme", "mcp:github", "mcp:other"} {
		for l.Take("box", "", b) == nil {
			counts[b]++
			if counts[b] > 10 {
				t.Fatalf("%s has no limit", b)
			}
		}
	}
	want := map[string]int{"anthropic": 1, "tok": 2, "kit:acme": 2, "mcp:github": 3, "mcp:other": 2}
	for b, n := range want {
		if counts[b] != n {
			t.Errorf("%s: %d requests, want %d", b, counts[b], n)
		}
	}
	// Another sandbox has its own buckets.
	if err := l.Take("other-box", "", "anthropic"); err != nil {
		t.Errorf("another sandbox: %v", err)
	}
	// A binding name that is not a valid key gets the limit of "*".
	long := strings.Repeat("x", config.MaxBindingName+1)
	for i := 0; i < 2; i++ {
		if err := l.Take("box", "", long); err != nil {
			t.Fatalf("long name, request %d: %v", i, err)
		}
	}
	if l.Take("box", "", long) == nil {
		t.Error("a long name has no limit")
	}
	// No bindings: nothing to take.
	if err := l.Take("box", ""); err != nil {
		t.Errorf("Take with no bindings: %v", err)
	}
	// A nil limiter and a limiter with no settings have no limit.
	var nilL *RateLimiter
	if err := nilL.Take("box", "", "anthropic"); err != nil {
		t.Errorf("nil limiter: %v", err)
	}
	if err := NewRateLimiter(RateLimitOptions{}).Take("box", "", "anthropic"); err != nil {
		t.Errorf("limiter with no settings: %v", err)
	}
}

// TestRateLimitAllOrNothing: a request of more than one binding takes
// from all buckets or from none, and a binding counts once.
func TestRateLimitAllOrNothing(t *testing.T) {
	l, _, _, _ := newTestLimiter(map[string]string{"a": "2/h", "b": "1/h"})
	if err := l.Take("box", "", "a", "b", "a"); err != nil {
		t.Fatal(err)
	}
	// b is empty: the request takes nothing from a.
	for i := 0; i < 3; i++ {
		e := rateErr(l.Take("box", "", "a", "b"))
		if e == nil || e.Binding != "b" {
			t.Fatalf("take %d: %+v", i, e)
		}
	}
	if err := l.Take("box", "", "a"); err != nil {
		t.Errorf("a lost a request to a refused take: %v", err)
	}
	if l.Take("box", "", "a") == nil {
		t.Error("a counted the same binding twice in one request")
	}
}

// TestRateLimitLiveSettings checks a change of the settings between
// requests.
func TestRateLimitLiveSettings(t *testing.T) {
	l, ls, clock, _ := newTestLimiter(map[string]string{"tok": "2/m"})
	take := func() bool { return l.Take("box", "", "tok") == nil }
	count := func() int {
		n := 0
		for take() {
			n++
			if n > 100 {
				t.Fatal("no limit")
			}
		}
		return n
	}
	if n := count(); n != 2 {
		t.Fatalf("2/m: %d requests", n)
	}
	// A larger limit keeps the used requests: 5 - 2 = 3.
	ls.set(map[string]string{"tok": "5/m"})
	if n := count(); n != 3 {
		t.Fatalf("5/m after 2: %d requests", n)
	}
	// A smaller limit leaves the bucket empty.
	ls.set(map[string]string{"tok": "1/m"})
	if take() {
		t.Fatal("1/m after 5: the request passed")
	}
	clock.Add(time.Minute)
	if n := count(); n != 1 {
		t.Fatalf("1/m after one minute: %d requests", n)
	}
	// The limit of "*" applies when the own limit goes.
	ls.set(map[string]string{"*": "3/m"})
	if n := count(); n != 2 {
		t.Fatalf("*: 3/m after 1: %d requests", n)
	}
	// A new period with the same count: the bucket fills at the new
	// rate.
	ls.set(map[string]string{"*": "3/s"})
	if take() {
		t.Fatal("3/s at once: the request passed")
	}
	clock.Add(time.Second)
	if n := count(); n != 3 {
		t.Fatalf("3/s after one second: %d requests", n)
	}
	// No limit.
	ls.set(nil)
	for i := 0; i < 50; i++ {
		if !take() {
			t.Fatal("no limit: a request was refused")
		}
	}
}

// TestRateLimitAlerts: at most one alert a minute for each sandbox and
// binding, with no secret in it.
func TestRateLimitAlerts(t *testing.T) {
	l, _, clock, alerts := newTestLimiter(map[string]string{"*": "1/h"})
	_ = l.Take("box", "api.example.com", "tok")
	for i := 0; i < 5; i++ {
		if l.Take("box", "api.example.com", "tok") == nil {
			t.Fatal("the request passed")
		}
	}
	if n := len(alerts.all()); n != 1 {
		t.Fatalf("alerts = %d, want 1", n)
	}
	a := alerts.all()[0]
	if a.Kind != events.AlertCredentialRate || a.Details["sandbox"] != "box" || a.Details["binding"] != "tok" ||
		a.Details["limit"] != "1/h" || a.Details["host"] != "api.example.com" {
		t.Errorf("alert = %+v", a)
	}
	if !strings.Contains(a.Message, "tok") || !strings.Contains(a.Message, "1/h") {
		t.Errorf("message = %q", a.Message)
	}
	if alerts.boxes[0] != "box" {
		t.Errorf("alert sandbox = %q", alerts.boxes[0])
	}
	clock.Add(30 * time.Second)
	_ = l.Take("box", "api.example.com", "tok")
	if n := len(alerts.all()); n != 1 {
		t.Fatalf("after 30 s: alerts = %d, want 1", n)
	}
	// Another binding and another sandbox get their own alert.
	_ = l.Take("box", "", "other")
	_ = l.Take("box", "", "other")
	_ = l.Take("box2", "", "tok")
	_ = l.Take("box2", "", "tok")
	if n := len(alerts.all()); n != 3 {
		t.Fatalf("other binding and sandbox: alerts = %d, want 3", n)
	}
	clock.Add(31 * time.Second)
	_ = l.Take("box", "api.example.com", "tok")
	if n := len(alerts.all()); n != 4 {
		t.Fatalf("after one minute: alerts = %d, want 4", n)
	}
}

// TestRateLimitForget checks Forget, Watch and the sweep.
func TestRateLimitForget(t *testing.T) {
	l, _, clock, _ := newTestLimiter(map[string]string{"*": "1/h"})
	drain := func(sb string) {
		_ = l.Take(sb, "", "tok")
		if l.Take(sb, "", "tok") == nil {
			t.Fatalf("%s: no limit", sb)
		}
	}
	drain("a")
	l.Forget("a")
	if err := l.Take("a", "", "tok"); err != nil {
		t.Errorf("after Forget: %v", err)
	}

	// Watch forgets a removed sandbox, and only a removed one.
	bus := events.NewBus(64)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		l.Watch(ctx, bus)
		close(done)
	}()
	drain("b")
	drain("c")
	bus.Publish(events.Event{Type: events.TypeSandboxState, Sandbox: "c", Data: map[string]string{"id": "1", "name": "c", "state": "stopped"}})
	deadline := time.Now().Add(10 * time.Second)
	for l.has("b") {
		if time.Now().After(deadline) {
			t.Fatal("Watch did not forget the removed sandbox")
		}
		bus.Publish(events.Event{Type: events.TypeSandboxState, Sandbox: "b", Data: map[string]string{"id": "2", "name": "b", "state": "removed"}})
		time.Sleep(10 * time.Millisecond)
	}
	if !l.has("c") {
		t.Error("Watch forgot a stopped sandbox")
	}
	cancel()
	<-done

	// The sweep drops the buckets that are full again.
	clock.Add(2 * time.Hour)
	_ = l.Take("d", "", "tok")
	if l.has("a") || l.has("c") || !l.has("d") {
		t.Errorf("after the sweep: a %v, c %v, d %v", l.has("a"), l.has("c"), l.has("d"))
	}
}

// has tells if the limiter has a bucket of the sandbox.
func (l *RateLimiter) has(sandbox string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for k := range l.buckets {
		if k.sandbox == sandbox {
			return true
		}
	}
	return false
}

// TestRateLimitConcurrent: concurrent requests take exactly the limit.
func TestRateLimitConcurrent(t *testing.T) {
	l, _, _, _ := newTestLimiter(map[string]string{"tok": "100/s"})
	var ok atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if l.Take("box", "", "tok") == nil {
					ok.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	if n := ok.Load(); n != 100 {
		t.Errorf("%d requests passed, want 100", n)
	}
}

// rateCase is a request for TestPrepareRateLimit.
type rateCase struct {
	name string
	// req returns a new request to host.
	req  func(t *testing.T) *http.Request
	host string
	// tls is false for a plain HTTP request.
	tls bool
	// binding is the binding that the request counts for, or "" when
	// the request counts for no binding.
	binding string
	// misuse is true when Prepare blocks the request as a misuse.
	misuse bool
}

// checkRateCase runs a case twice with the limit 1/h for each binding.
// The second request gets a *RateLimitError for the binding when the
// first one counted.
func checkRateCase(t *testing.T, inj *Injector, sb *Sandbox, c rateCase) {
	t.Helper()
	l, _, _, _ := newTestLimiter(map[string]string{"*": "1/h"})
	inj.limits = l
	defer func() { inj.limits = nil }()
	for i := 0; i < 2; i++ {
		r := c.req(t)
		m, err := inj.Prepare(r, sb, c.host, c.tls)
		if c.misuse {
			if m == nil || err != nil {
				t.Errorf("%s: request %d: misuse %v, error %v", c.name, i, m, err)
			}
			continue
		}
		if i == 1 && c.binding != "" {
			e := rateErr(err)
			if e == nil || e.Binding != c.binding || e.Sandbox != sb.Name {
				t.Errorf("%s: second request: misuse %v, error %v, want the rate limit of %s", c.name, m, err, c.binding)
			}
			continue
		}
		if err != nil || m != nil {
			t.Errorf("%s: request %d: misuse %v, error %v", c.name, i, m, err)
		}
		closeBody(r)
	}
	// After a misuse, the bindings still have their whole limit.
	if c.misuse && l.has(sb.Name) {
		t.Errorf("%s: a blocked request took from a rate limit", c.name)
	}
}

// TestPrepareRateLimit checks which requests count for which binding.
func TestPrepareRateLimit(t *testing.T) {
	t.Run("services", func(t *testing.T) {
		store := newTestStore(t, allSecrets())
		_ = store.Delete(secrets.ScopeGlobal, "mistral")
		inj := NewInjector(store)
		sb := newTestSandbox(t)
		ph := placeholder(sb, "anthropic")
		for _, c := range []rateCase{
			{name: "anthropic", host: "api.anthropic.com:443", tls: true, binding: "anthropic", req: func(t *testing.T) *http.Request {
				r := newRequest(t, "POST", "https://api.anthropic.com/v1/messages", "{}")
				r.Header.Set("X-Api-Key", ph)
				return r
			}},
			{name: "github with no placeholder", host: "api.github.com:443", tls: true, binding: "github", req: func(t *testing.T) *http.Request {
				return newRequest(t, "GET", "https://api.github.com/user", "")
			}},
			{name: "service with no secret", host: "api.mistral.ai:443", tls: true, req: func(t *testing.T) *http.Request {
				return newRequest(t, "GET", "https://api.mistral.ai/v1/models", "")
			}},
			{name: "plain HTTP", host: "api.anthropic.com:80", tls: false, req: func(t *testing.T) *http.Request {
				return newRequest(t, "GET", "http://api.anthropic.com/v1/models", "")
			}},
			{name: "host with no binding", host: "example.com:443", tls: true, req: func(t *testing.T) *http.Request {
				return newRequest(t, "GET", "https://example.com/", "")
			}},
			{name: "misuse", host: "example.net:443", tls: true, misuse: true, req: func(t *testing.T) *http.Request {
				r := newRequest(t, "GET", "https://example.net/", "")
				r.Header.Set("Authorization", "Bearer "+ph)
				return r
			}},
		} {
			checkRateCase(t, inj, sb, c)
		}

		// Over the limit, Prepare writes no value.
		inj.limits, _, _, _ = newTestLimiter(map[string]string{"anthropic": "1/h"})
		for i := 0; i < 2; i++ {
			r := newRequest(t, "POST", "https://api.anthropic.com/v1/messages", "{}")
			r.Header.Set("X-Api-Key", ph)
			_, err := inj.Prepare(r, sb, "api.anthropic.com:443", true)
			if i == 1 && (rateErr(err) == nil || r.Header.Get("X-Api-Key") != ph) {
				t.Errorf("over the limit: error %v, X-Api-Key %.12q", err, r.Header.Get("X-Api-Key"))
			}
		}
		// The limit of each binding is its own.
		r := newRequest(t, "GET", "https://api.github.com/user", "")
		if m, err := inj.Prepare(r, sb, "api.github.com:443", true); m != nil || err != nil {
			t.Errorf("github with no limit: misuse %v, error %v", m, err)
		}
		inj.limits = nil
	})

	t.Run("custom", func(t *testing.T) {
		sb, _, _, inj := customSetup(t)
		ph := customPlaceholder(t, sb, "tok")
		for _, c := range []rateCase{
			{name: "header", host: customDest, tls: true, binding: "tok", req: func(t *testing.T) *http.Request {
				return guestRequest(t, "GET", "/", [][2]string{{"Authorization", "Bearer " + ph}}, "", customDest)
			}},
			{name: "basic", host: customDest, tls: true, binding: "tok", req: func(t *testing.T) *http.Request {
				return guestRequest(t, "GET", "/", [][2]string{{"Authorization", "Basic " + b64("u:"+ph)}}, "", customDest)
			}},
			{name: "query", host: customDest, tls: true, binding: "tok", req: func(t *testing.T) *http.Request {
				return guestRequest(t, "GET", "/?key="+ph, nil, "", customDest)
			}},
			{name: "escaped query", host: customDest, tls: true, binding: "tok", req: func(t *testing.T) *http.Request {
				return guestRequest(t, "GET", "/?key=%"+strings.ToUpper(hexByte(ph[0]))+ph[1:], nil, "", customDest)
			}},
			{name: "body", host: customDest, tls: true, binding: "tok", req: func(t *testing.T) *http.Request {
				return guestRequest(t, "POST", "/", [][2]string{{"Content-Type", "text/plain"}}, "no placeholder here", customDest)
			}},
			{name: "no placeholder", host: customDest, tls: true, req: func(t *testing.T) *http.Request {
				return guestRequest(t, "GET", "/", [][2]string{{"Authorization", "Bearer other"}}, "", customDest)
			}},
			{name: "compressed body", host: customDest, tls: true, req: func(t *testing.T) *http.Request {
				return guestRequest(t, "POST", "/", [][2]string{{"Content-Encoding", "gzip"}}, "xx", customDest)
			}},
		} {
			checkRateCase(t, inj, sb, c)
		}
	})

	t.Run("kit", func(t *testing.T) {
		sb, _, inj := kitSetup(t)
		if err := sb.ActivateKit(kitDefs(t, "runtime")); err != nil {
			t.Fatal(err)
		}
		checkRateCase(t, inj, sb, rateCase{name: "kit header", host: "up.example.com:443", tls: true, binding: "kit:acme-token",
			req: func(t *testing.T) *http.Request {
				return guestRequest(t, "PUT", "/f", nil, "", "up.example.com:443")
			}})
	})

	t.Run("kit oauth", func(t *testing.T) {
		sb, _, store, inj := kitOAuthSetup(t, nil)
		if err := store.Set(sb.Name, "acme-oauth", kitOAuthRecord(t)); err != nil {
			t.Fatal(err)
		}
		access, refresh := oauth.DefaultKitSentinels("acme-oauth")
		for _, c := range []rateCase{
			{name: "kit resource host", host: "api.example.com:443", tls: true, binding: "kit:acme-oauth", req: func(t *testing.T) *http.Request {
				return guestRequest(t, "POST", "/v1/x", [][2]string{{"Authorization", "Bearer " + access}}, "{}", "api.example.com:443")
			}},
			{name: "kit token endpoint", host: "auth.example.com:443", tls: true, binding: "kit:acme-oauth", req: func(t *testing.T) *http.Request {
				return guestRequest(t, "POST", "/oauth/token", [][2]string{{"Content-Type", "application/x-www-form-urlencoded"}},
					"grant_type=refresh_token&refresh_token="+refresh, "auth.example.com:443")
			}},
		} {
			checkRateCase(t, inj, sb, c)
		}
	})

	t.Run("oauth", func(t *testing.T) {
		fx := newOAuthFixture(t, false)
		for _, c := range []rateCase{
			{name: "API host", host: "api.anthropic.com:443", tls: true, binding: "anthropic", req: func(t *testing.T) *http.Request {
				r := newRequest(t, "POST", "https://api.anthropic.com/v1/messages", "{}")
				r.Header.Set("Authorization", "Bearer "+fx.gens[1].Access)
				return r
			}},
			{name: "token endpoint", host: "platform.claude.com:443", tls: true, binding: "anthropic", req: func(t *testing.T) *http.Request {
				return newRequest(t, "POST", "https://platform.claude.com/v1/oauth/token", `{"grant_type":"refresh_token","refresh_token":"`+fx.gens[1].Refresh+`"}`)
			}},
			{name: "GET of the token endpoint", host: "platform.claude.com:443", tls: true, req: func(t *testing.T) *http.Request {
				return newRequest(t, "GET", "https://platform.claude.com/v1/oauth/token", "")
			}},
			{name: "blocked endpoint", host: "api.anthropic.com:443", tls: true, req: func(t *testing.T) *http.Request {
				return newRequest(t, "POST", "https://api.anthropic.com/api/oauth/claude_cli/create_api_key", "{}")
			}},
		} {
			checkRateCase(t, fx.inj, fx.sb, c)
		}
	})

	t.Run("sigv4", func(t *testing.T) {
		sb, store := awsSandbox(t, awsToken)
		b := awsBinding(t, sb)
		inj := NewInjector(store)
		checkRateCase(t, inj, sb, rateCase{name: "bedrock", host: awsDest, tls: true, binding: "aws",
			req: func(t *testing.T) *http.Request {
				return bedrockRequest(t, context.Background(), b, `{"prompt":"hi"}`)
			}})
	})
}

// TestPrepareRate checks the extra bindings of PrepareRate: they count
// together with the bindings that Prepare writes, all or nothing, also
// in a sandbox with no bindings, and never after a misuse.
func TestPrepareRate(t *testing.T) {
	store := newTestStore(t, allSecrets())
	inj := NewInjector(store)
	sb := newTestSandbox(t)
	l, ls, _, _ := newTestLimiter(map[string]string{"github": "2/h", "mcp:gh": "1/h"})
	inj.limits = l
	prepare := func() (*Misuse, error) {
		r := newRequest(t, "POST", "https://api.github.com/mcp", "{}")
		vals, err := inj.LoadContext(context.Background(), sb)
		if err != nil {
			t.Fatal(err)
		}
		defer closeBody(r)
		return vals.PrepareRate(r, "api.github.com:443", true, MCPBindingName("gh"))
	}
	if m, err := prepare(); m != nil || err != nil {
		t.Fatalf("first request: misuse %v, error %v", m, err)
	}
	// mcp:gh is empty: the request takes nothing from github.
	for i := 0; i < 3; i++ {
		if _, err := prepare(); rateErr(err) == nil || rateErr(err).Binding != "mcp:gh" {
			t.Fatalf("request over mcp:gh: %v", err)
		}
	}
	ls.set(map[string]string{"github": "2/h"})
	if m, err := prepare(); m != nil || err != nil {
		t.Fatalf("github lost a request to a refused request: misuse %v, error %v", m, err)
	}
	if _, err := prepare(); rateErr(err) == nil || rateErr(err).Binding != "github" {
		t.Errorf("third github request: %v", err)
	}

	// A misuse takes nothing from the extra bindings.
	ls.set(map[string]string{"mcp:other": "1/h"})
	for i := 0; i < 2; i++ {
		r := newRequest(t, "POST", "https://example.net/mcp", "{}")
		r.Header.Set("Authorization", "Bearer "+placeholder(sb, "github"))
		vals, err := inj.LoadContext(context.Background(), sb)
		if err != nil {
			t.Fatal(err)
		}
		if m, err := vals.PrepareRate(r, "example.net:443", true, MCPBindingName("other")); m == nil || err != nil {
			t.Fatalf("misuse %d: misuse %v, error %v", i, m, err)
		}
	}
	if err := l.Take(sb.Name, "", MCPBindingName("other")); err != nil {
		t.Errorf("a blocked request took from mcp:other: %v", err)
	}

	// A sandbox with no bindings counts only the extra bindings.
	empty, err := NewSandbox("empty", nil)
	if err != nil {
		t.Fatal(err)
	}
	ls.set(map[string]string{"mcp:gh": "1/h"})
	for i := 0; i < 2; i++ {
		vals, err := inj.LoadContext(context.Background(), empty)
		if err != nil {
			t.Fatal(err)
		}
		r := newRequest(t, "POST", "https://mcp.example.com/mcp", "{}")
		_, err = vals.PrepareRate(r, "mcp.example.com:443", true, MCPBindingName("gh"))
		closeBody(r)
		if (i == 0) != (err == nil) {
			t.Errorf("request %d with no bindings: %v", i, err)
		}
	}
}

func TestInjectorTakeRate(t *testing.T) {
	l, _, _, alerts := newTestLimiter(map[string]string{"mcp:github": "1/h"})
	inj := NewInjectorOptions(InjectorOptions{Store: secrets.NewMemory(), RateLimits: l})
	if err := inj.TakeRate("box", "mcp.example.com", MCPBindingName("github")); err != nil {
		t.Fatal(err)
	}
	e := rateErr(inj.TakeRate("box", "mcp.example.com", MCPBindingName("github")))
	if e == nil || e.Binding != "mcp:github" {
		t.Fatalf("second request: %+v", e)
	}
	if a := alerts.all(); len(a) != 1 || a[0].Details["host"] != "mcp.example.com" {
		t.Errorf("alerts = %+v", a)
	}
	var nilInj *Injector
	if err := nilInj.TakeRate("box", "", "x"); err != nil {
		t.Errorf("nil injector: %v", err)
	}
	if err := NewInjector(secrets.NewMemory()).TakeRate("box", "", "x"); err != nil {
		t.Errorf("injector with no limits: %v", err)
	}
}

// TestRateLimitAlertRedactsHost: the host of the alert has no value.
func TestRateLimitAlertRedactsHost(t *testing.T) {
	store := newTestStore(t, allSecrets())
	inj := NewInjector(store)
	sb := newTestSandbox(t)
	l, _, _, alerts := newTestLimiter(map[string]string{"*": "1/h"})
	inj.limits = l
	for i := 0; i < 2; i++ {
		r := newRequest(t, "GET", "https://api.github.com/user", "")
		_, _ = inj.Prepare(r, sb, "api.github.com:443", true)
	}
	a := alerts.all()
	if len(a) != 1 || a[0].Details["host"] != "api.github.com:443" || a[0].Details["binding"] != "github" {
		t.Errorf("alerts = %+v", a)
	}
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func hexByte(c byte) string {
	const digits = "0123456789abcdef"
	return string([]byte{digits[c>>4], digits[c&15]})
}
