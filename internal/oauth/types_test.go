package oauth

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/approvals"
)

func TestParseLoginMethod(t *testing.T) {
	for _, m := range []string{"browser", "manual", "device"} {
		if got, err := ParseLoginMethod(m); err != nil || string(got) != m {
			t.Errorf("ParseLoginMethod(%q) = %q, %v", m, got, err)
		}
	}
	for _, m := range []string{"", "Browser", "password"} {
		if _, err := ParseLoginMethod(m); err == nil || (m != "" && strings.Contains(err.Error(), m)) {
			t.Errorf("ParseLoginMethod(%q) error = %v", m, err)
		}
	}
}

func TestCleanText(t *testing.T) {
	cases := []struct{ in, want string }{
		{"plain", "plain"},
		{"a\nb\tc", "a b c"},
		{"x\u202ey\u2066z", "x y z"},
		{"bad\xffutf8", "bad utf8"},
		{"  trim  ", "trim"},
		{strings.Repeat("a", 20), strings.Repeat("a", 10) + "..."},
		{strings.Repeat("é", 6), strings.Repeat("é", 5) + "..."},
	}
	for _, c := range cases {
		if got := cleanText(c.in, 10); got != c.want {
			t.Errorf("cleanText(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestGuestTokens(t *testing.T) {
	g := GuestTokens{Access: "a-ph", ID: "i-ph", ExpiresAt: time.Unix(100, 0), Account: Account{Email: "e@x"}}
	if got := g.Placeholders(); len(got) != 2 || got[0] != "a-ph" || got[1] != "i-ph" {
		t.Fatalf("Placeholders = %v", got)
	}
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "tokens", g)
	if strings.Contains(buf.String(), "a-ph") || !strings.Contains(buf.String(), "e@x") {
		t.Fatalf("LogValue = %s", buf.String())
	}
	b, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	var back GuestTokens
	if err := json.Unmarshal(b, &back); err != nil || back.Access != g.Access || !back.ExpiresAt.Equal(g.ExpiresAt) {
		t.Fatalf("JSON round trip = %+v, %v", back, err)
	}
	// The shared types compile with the fields that the other packages use.
	_ = BrowserRequest{Sandbox: "s", Services: []string{"anthropic"}, URL: "https://x", Process: approvals.ProcessInfo{PID: 1}}
	_ = BrowserResult{Opened: true}
	_ = HostLogin{ID: "op", Method: LoginDevice, ExpiresAt: time.Now()}
	_ = LoginResult{Account: Account{Email: "e"}}
	var _ Redirector = fakeRedirector{}
}

type fakeRedirector struct{}

func (fakeRedirector) OpenRedirect(context.Context, string, uint16, bool) (func(), error) {
	return func() {}, nil
}

func TestLogValuesHaveNoState(t *testing.T) {
	state := NewState()
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	r := BrowserRequest{
		Sandbox: "sb",
		URL:     "https://claude.com/cai/oauth/authorize?state=" + state + "&code_challenge=c",
	}
	l := HostLogin{
		ID: "op-1", Scope: "global", Service: "anthropic", Method: LoginBrowser,
		AuthorizeURL: "https://claude.com/cai/oauth/authorize?state=" + state,
		UserCode:     "USER-CODE",
	}
	log.Info("x", "request", r, "login", l)
	out := buf.String()
	if strings.Contains(out, state) || strings.Contains(out, "USER-CODE") || strings.Contains(out, "code_challenge") {
		t.Fatalf("a log value has a secret: %s", out)
	}
	for _, s := range []string{`"host":"claude.com"`, `"path":"/cai/oauth/authorize"`, `"id":"op-1"`, `"method":"browser"`} {
		if !strings.Contains(out, s) {
			t.Errorf("the log has no %s: %s", s, out)
		}
	}
}
