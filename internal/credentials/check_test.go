package credentials

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/oauth"
)

func TestCheckValue(t *testing.T) {
	const x = "SECRETSECRETSECRETSECRET"
	const r32 = "abcdefghijABCDEFGHIJ0123456789xy"
	rec, err := oauth.Token{Provider: "anthropic", AccessToken: "a", RefreshToken: "b"}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ service, value, want string }{
		{"anthropic", "sk-ant-api03-" + x, ""},
		{"anthropic", " sk-ant-oat01-" + x + "\n", ""},
		{"anthropic", string(rec), ""},
		{"anthropic", "sk-proj-" + x, "starts with sk-ant-. It looks like a key of openai."},
		{"anthropic", x, "starts with sk-ant-."},
		{"anthropic", "ANTHROPIC_API_KEY=sk-ant-" + x, "the variable ANTHROPIC_API_KEY"},
		{"anthropic", "export ANTHROPIC_API_KEY=sk-ant-" + x, "the variable ANTHROPIC_API_KEY"},
		{"anthropic", `"sk-ant-` + x + `"`, "quotes"},
		{"anthropic", "sk-ant- " + x, "space"},
		{"openai", "sk-proj-" + x, ""},
		{"openai", "sk-ant-" + x, "It looks like a key of anthropic."},
		{"openai", "sk-or-v1-" + x, "It looks like a key of openrouter."},
		{"openrouter", "sk-or-v1-" + x, ""},
		{"github", "ghp_" + x, ""},
		{"github", "github_pat_" + x, ""},
		{"github", strings.Repeat("0a", 20), ""},
		{"github", "gsk_" + x, "starts with ghp_, github_pat_, gho_, ghu_ or ghs_. It looks like a key of groq."},
		{"copilot", "github_pat_" + x, ""},
		{"copilot", "ghp_" + x, "classic GitHub token"},
		{"copilot", "xai-" + x, "It looks like a key of xai."},
		{"google", "AIza" + x, ""},
		{"google", "AQ." + x, ""},
		{"mistral", x, ""},
		{"mistral", "a b", "space"},
		{"aws", `{"access_key_id":"x"}`, ""},
		{"my-custom", "any\nthing", ""},
		{"xai", "", ""},
	} {
		w, err := CheckValue(tt.service, []byte(tt.value))
		got := strings.Join(w, " ")
		if err != nil || (tt.want == "") != (got == "") || !strings.Contains(got, tt.want) {
			t.Errorf("%s %q: %q, %v; want %q", tt.service, tt.value, got, err, tt.want)
		}
		if strings.Contains(got, x) {
			t.Errorf("%s: the warning has the value: %s", tt.service, got)
		}
	}
	for _, v := range []string{"sk-ant-" + x + "\nsk-ant-" + x, "sk\x00" + x, "sk-ant-\t" + x} {
		if _, err := CheckValue("anthropic", []byte(v)); !errors.Is(err, errValueLines) {
			t.Errorf("%q: %v", v, err)
		}
	}
	for _, v := range []string{"sk-ant-sandpit-" + r32, "ghp_sandpit" + r32, "sandpit-cs-" + r32, "sandpit-aws-" + r32} {
		if _, err := CheckValue("mistral", []byte(v)); !errors.Is(err, errValuePlaceholder) {
			t.Errorf("%q: %v", v, err)
		}
	}
	// A new placeholder of each service is a placeholder.
	for _, svc := range Services() {
		if b := newBinding(svc); svc.Available() && !isPlaceholder(b.Placeholder) {
			t.Errorf("%s: %q is not a placeholder", svc.Name, b.Placeholder)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestVerify(t *testing.T) {
	const key = "the-real-key-of-the-test"
	answer := func(status int, body string) (*http.Client, *http.Request) {
		seen := new(http.Request)
		return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			*seen = *r
			return &http.Response{StatusCode: status, Header: http.Header{"Location": {"https://evil.example/"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		})}, seen
	}
	for service, header := range map[string]string{
		"anthropic": "X-Api-Key", "copilot": "Authorization", "github": "Authorization", "google": "X-Goog-Api-Key", "groq": "Authorization",
		"mistral": "Authorization", "openai": "Authorization", "openrouter": "Authorization", "xai": "Authorization",
	} {
		if !CanVerify(service) {
			t.Errorf("%s: no check", service)
		}
		c, r := answer(200, "{}")
		v, err := Verify(context.Background(), c, service, []byte(key+"\n"))
		if err != nil || v.Result != VerifyAccepted || v.Status != 200 || v.Host != r.URL.Hostname() {
			t.Errorf("%s: %+v, %v", service, v, err)
		}
		if got := strings.TrimPrefix(r.Header.Get(header), "Bearer "); got != key || strings.Contains(r.URL.String(), key) {
			t.Errorf("%s: header %s = %q, URL %s", service, header, got, r.URL)
		}
		if cs := compiled[service]; !cs.matchHost(r.URL.Hostname(), 443) || r.URL.Scheme != "https" || r.Method != "GET" {
			t.Errorf("%s: %s %s is not a request to the service", service, r.Method, r.URL)
		}
	}
	for _, tt := range []struct {
		service string
		status  int
		body    string
		want    string
	}{
		{"openai", 401, "{}", VerifyRefused},
		{"google", 400, `{"error":{"details":[{"reason":"API_KEY_INVALID"}]}}`, VerifyRefused},
		{"google", 400, `{}`, VerifyUnknown},
		{"openai", 403, "{}", VerifyUnknown},
		{"openai", 302, "", VerifyUnknown},
		{"openai", 503, "", VerifyUnknown},
	} {
		c, _ := answer(tt.status, tt.body)
		if v, err := Verify(context.Background(), c, tt.service, []byte(key)); err != nil || v.Result != tt.want || v.Status != tt.status || strings.Contains(v.Message, key) {
			t.Errorf("%s %d: %+v, %v; want %s", tt.service, tt.status, v, err, tt.want)
		}
	}
	c := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("bad\x1b[31m name") })}
	if v, err := Verify(context.Background(), c, "openai", []byte(key)); err != nil || v.Result != VerifyUnknown || v.Message != "The daemon cannot connect to api.openai.com: bad[31m name." {
		t.Errorf("no connection: %+v, %v", v, err)
	}
	rec, err := oauth.Token{Provider: "openai", AccessToken: "a", RefreshToken: "b"}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	for service, v := range map[string]string{"aws": key, "kiro": key, "my-custom": key, "anthropic": "sk-ant-oat01-" + key, "openai": string(rec)} {
		if _, err := Verify(context.Background(), c, service, []byte(v)); !errors.Is(err, ErrNoVerify) {
			t.Errorf("%s: %v", service, err)
		}
	}
}

// TestVerifiedState checks the state that a check gives a secret.
func TestVerifiedState(t *testing.T) {
	x := NewRejections(RejectionOptions{})
	t0 := time.Now()
	x.Verified("global", "openai", Verification{Result: VerifyAccepted, Host: "h"}, []byte("v"), t0)
	if host, _, ok := x.Accepted("global", "openai", t0); !ok || host != "h" {
		t.Errorf("accepted: %q, %v", host, ok)
	}
	if _, _, ok := x.Accepted("global", "openai", t0.Add(time.Second)); ok {
		t.Error("the state of an old value counts")
	}
	x.Verified("global", "openai", Verification{Result: VerifyUnknown}, []byte("v"), t0)
	if _, _, ok := x.Accepted("global", "openai", t0); !ok {
		t.Error("an unknown result removed the state")
	}
	x.Verified("global", "openai", Verification{Result: VerifyRefused, Host: "h", Status: 401}, []byte("v"), t0)
	if r, ok := x.Get("global", "openai", t0); !ok || r.Status != 401 {
		t.Errorf("refused: %+v, %v", r, ok)
	}
	if _, _, ok := x.Accepted("global", "openai", t0); ok {
		t.Error("the secret is accepted and refused")
	}
	x.Verified("global", "openai", Verification{Result: VerifyAccepted, Host: "h"}, []byte("v"), t0)
	if r, ok := x.Get("global", "openai", t0); ok {
		t.Errorf("the refusal %+v stays after a check", r)
	}
	var none *Rejections
	none.Verified("a", "b", Verification{Result: VerifyRefused}, nil, t0)
	if _, _, ok := none.Accepted("a", "b", t0); ok {
		t.Error("a nil Rejections has a state")
	}
}

func TestNearService(t *testing.T) {
	for name, want := range map[string]string{
		"anthropic": "anthropic", "antropic": "anthropic", "anthropci": "anthropic", "Github": "github", "githib": "github",
		"claude": "anthropic", "gemini": "google", "gh": "github", "opena": "openai", "openrouterr": "openrouter", "aw": "aws",
		"stripe": "", "my-token": "", "": "", "db": "", "npm": "", strings.Repeat("a", 200): "",
	} {
		if got := NearService(name); got != want {
			t.Errorf("%q: %q, want %q", name, got, want)
		}
	}
}
