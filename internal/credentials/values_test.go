package credentials

import (
	"errors"
	"io"
	"net/http"
	"net/textproto"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

func TestRedact(t *testing.T) {
	inj := NewInjector(newTestStore(t, map[string]string{"github": realGitHub, "anthropic": realAnthropic, "openai": "short"}))
	sb := newTestSandbox(t)
	v, err := inj.Load(sb)
	if err != nil {
		t.Fatal(err)
	}
	phG, phO := placeholder(sb, "github"), placeholder(sb, "openai")
	kelvin := strings.Replace(realAnthropic, "k", "K", 1) // KELVIN SIGN folds to "k"
	tests := []struct{ in, want string }{
		{"", ""},
		{"/no/secret", "/no/secret"},
		{"/steal/" + realGitHub + "/x", "/steal/[redacted]/x"},
		{"/a/" + realGitHub + "/b/" + realGitHub, "/a/[redacted]/b/[redacted]"},
		{"/" + realAnthropic + realGitHub, "/[redacted][redacted]"},
		{strings.ToLower(realGitHub) + ".evil.example", "[redacted].evil.example"},
		{strings.ToUpper(realGitHub) + ".evil.example:80", "[redacted].evil.example:80"},
		{"/p/" + phG, "/p/[redacted]"},
		{"/p/" + phO, "/p/[redacted]"}, // a placeholder of a value that is too short
		{"short", "short"},             // the value is too short to find
		{"/e/" + strings.Replace(realGitHub, "_", "%5F", 1), Redacted},
		{"/q?k=" + strings.Replace(realGitHub, "_", "%5f", 1), Redacted},
		{"/k/" + kelvin, Redacted},
		{"credential misuse: the real value of service github in the request url to " + strings.ToLower(realGitHub) + ".x.example:80",
			"credential misuse: the real value of service github in the request url to [redacted].x.example:80"},
	}
	for _, tt := range tests {
		if got := v.Redact(tt.in); got != tt.want {
			t.Errorf("Redact(%q) = %q, want %q", tt.in, got, tt.want)
		}
		if got := inj.Redact(sb, tt.in); got != tt.want {
			t.Errorf("Injector.Redact(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}

	// No bindings, or a nil *Values: nothing to redact.
	var none *Values
	if got := none.Redact("/" + realGitHub); got != "/"+realGitHub {
		t.Errorf("nil Values: %q", got)
	}
	if got := inj.Redact(nil, "/"+realGitHub); got != "/"+realGitHub {
		t.Errorf("no sandbox: %q", got)
	}
	// A failed store: the values are not known, so all text goes.
	fv, err := NewInjector(failStore{}).Load(sb)
	if err == nil {
		t.Fatal("Load gave no error for a failed store")
	}
	if got := fv.Redact("/any/text"); got != Redacted {
		t.Errorf("failed store: %q", got)
	}
	if got := fv.Redact(""); got != "" {
		t.Errorf("failed store, empty text: %q", got)
	}
	r := newRequest(t, "GET", "https://api.openai.com/", "")
	if _, err := fv.Prepare(r, "api.openai.com", true); err == nil {
		t.Error("Prepare with failed values gave no error")
	}
}

// flakyStore answers the first n reads of the sandbox scope of one
// service, then fails, like a keychain that stops answering.
type flakyStore struct {
	secrets.Store
	service string
	n       int32
	calls   atomic.Int32
}

func (f *flakyStore) Get(scope, name string) ([]byte, error) {
	if scope == "my-sandbox" && name == f.service && f.calls.Add(1) > f.n {
		return nil, errors.New("the keychain did not answer in time")
	}
	return f.Store.Get(scope, name)
}

func echoResponse(value string) *http.Response {
	body := "echo " + value
	return &http.Response{
		StatusCode: 200, ProtoMajor: 1, ProtoMinor: 1,
		Header:        http.Header{"X-Echo": {value}, "Content-Length": {"99"}},
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}

// TestScrubAfterStoreFailure checks that a store failure between the
// request and its response cannot let the injected value through (review
// finding: the scrub skipped all values when a store read failed).
func TestScrubAfterStoreFailure(t *testing.T) {
	sb := newTestSandbox(t)
	ph := placeholder(sb, "anthropic")
	newStore := func() *flakyStore {
		return &flakyStore{Store: newTestStore(t, allSecrets()), service: "openai", n: 1}
	}

	// The proxy path: one Load for the request and its response.
	inj := NewInjector(newStore())
	v, err := inj.Load(sb)
	if err != nil {
		t.Fatal(err)
	}
	r := newRequest(t, "POST", "https://api.anthropic.com/v1/messages", "{}")
	if m, err := v.Prepare(r, "api.anthropic.com:443", true); err != nil || m != nil {
		t.Fatalf("Prepare: %v %v", m, err)
	}
	if r.Header.Get("X-Api-Key") != realAnthropic {
		t.Fatal("no injection")
	}
	resp := echoResponse(realAnthropic)
	v.ScrubResponse(resp)
	b, _ := io.ReadAll(resp.Body)
	if resp.Header.Get("X-Echo") != ph || string(b) != "echo "+ph {
		t.Errorf("guest gets %q %q", resp.Header.Get("X-Echo"), b)
	}
	// The 1xx header too.
	h := textproto.MIMEHeader{"X-Echo": {realAnthropic}}
	v.ScrubResponse(&http.Response{StatusCode: 103, Header: http.Header(h)})
	if h.Get("X-Echo") != ph {
		t.Errorf("1xx header %q", h.Get("X-Echo"))
	}

	// ScrubResponse with its own read fails closed.
	inj = NewInjector(newStore())
	r = newRequest(t, "POST", "https://api.anthropic.com/v1/messages", "{}")
	if m, err := inj.Prepare(r, sb, "api.anthropic.com:443", true); err != nil || m != nil {
		t.Fatalf("Prepare: %v %v", m, err)
	}
	resp = echoResponse(realAnthropic)
	inj.ScrubResponse(resp, sb)
	b, _ = io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusBadGateway || resp.Header.Get("X-Echo") != "" || strings.Contains(string(b), realAnthropic) ||
		resp.ContentLength != int64(len(b)) || resp.Header.Get("Content-Length") == "99" {
		t.Errorf("failed store: %d %v %q", resp.StatusCode, resp.Header, b)
	}
	h = textproto.MIMEHeader{"X-Echo": {realAnthropic}}
	inj.ScrubResponse(&http.Response{StatusCode: 103, Header: http.Header(h)}, sb)
	if strings.Contains(strings.Join(h.Values("X-Echo"), ""), realAnthropic) {
		t.Errorf("failed store, 1xx header %v", h)
	}
}

// TestScrubAfterRotation checks that the response is scrubbed of the value
// that the request got, also when the secret changes in between (review
// finding).
func TestScrubAfterRotation(t *testing.T) {
	store := newTestStore(t, map[string]string{"anthropic": realAnthropic})
	inj := NewInjector(store)
	sb := newTestSandbox(t)
	ph := placeholder(sb, "anthropic")
	v, err := inj.Load(sb)
	if err != nil {
		t.Fatal(err)
	}
	r := newRequest(t, "POST", "https://api.anthropic.com/v1/messages", "{}")
	if m, err := v.Prepare(r, "api.anthropic.com:443", true); err != nil || m != nil {
		t.Fatalf("Prepare: %v %v", m, err)
	}
	for _, change := range []func() error{
		func() error {
			return store.Set(secrets.ScopeGlobal, "anthropic", []byte("sk-ant-api03-NEWNEWNEWNEWNEWNEW"))
		},
		func() error { return store.Delete(secrets.ScopeGlobal, "anthropic") },
	} {
		if err := change(); err != nil {
			t.Fatal(err)
		}
		resp := echoResponse(realAnthropic)
		v.ScrubResponse(resp)
		b, _ := io.ReadAll(resp.Body)
		if resp.Header.Get("X-Echo") != ph || string(b) != "echo "+ph {
			t.Errorf("guest gets %q %q", resp.Header.Get("X-Echo"), b)
		}
	}
}

// TestMisuseHostHasNoValue checks that the misuse error has no value when
// the value is in the host name (review finding).
func TestMisuseHostHasNoValue(t *testing.T) {
	inj := NewInjector(newTestStore(t, allSecrets()))
	sb := newTestSandbox(t)
	for _, label := range []string{strings.ToLower(realGitHub), placeholder(sb, "openai")} {
		host := label + ".evil.example:80"
		r := newRequest(t, "GET", "http://"+host+"/", "")
		m, err := inj.Prepare(r, sb, host, false)
		if err != nil || m == nil {
			t.Fatalf("%s: Prepare = %v, %v", label, m, err)
		}
		if m.Host != "[redacted].evil.example:80" || strings.Contains(strings.ToLower(m.Error()), strings.ToLower(label)) {
			t.Errorf("misuse host %q, error %q", m.Host, m.Error())
		}
	}
}
