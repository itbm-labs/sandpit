package oauth

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

const (
	testAccess  = "sk-ant-oat01-REALACCESSTOKENVALUE0123456789"
	testRefresh = "sk-ant-ort01-REALREFRESHTOKENVALUE0123456789"
)

func sampleToken() Token {
	at := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	return Token{
		Provider:         "anthropic",
		ClientID:         "9d1c250a-e61b-44d9-88ed-5944d1962f5e",
		AccessToken:      testAccess,
		RefreshToken:     testRefresh,
		ExpiresAt:        at.Add(8 * time.Hour),
		RefreshExpiresAt: at.Add(30 * 24 * time.Hour),
		ObtainedAt:       at,
		RefreshedAt:      at.Add(time.Hour),
		Scopes:           []string{"user:inference", "user:profile"},
		Account:          Account{Email: "dev@example.com", ID: "acc-1", OrgID: "org-1", OrgName: "Example Ltd", Plan: "max", Tier: "default"},
		Origin:           OriginHost,
	}
}

func TestTokenRoundTrip(t *testing.T) {
	tok := sampleToken()
	tok.IDToken = makeJWT(t, map[string]any{"exp": 2000000000, "email": "dev@example.com"})
	tok.NeedsLogin = true
	b, err := tok.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if !IsToken(b) {
		t.Fatal("IsToken is false for an encoded token")
	}
	if !bytes.Contains(b, []byte(`"sandpit_oauth":1`)) {
		t.Fatalf("the stored form has no marker: %s", b)
	}
	got, err := ParseToken(b)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, tok) {
		t.Fatalf("round trip:\n got %#v\nwant %#v", got, tok)
	}
	// Spaces around the JSON are ignored.
	if _, err := ParseToken(append(append([]byte("\n "), b...), '\n')); err != nil {
		t.Fatalf("ParseToken with spaces: %v", err)
	}
	// A minimal token.
	min := Token{Provider: "openai", AccessToken: "x"}
	b, err = min.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ParseToken(b); err != nil || !reflect.DeepEqual(got, min) {
		t.Fatalf("minimal round trip: %#v, %v", got, err)
	}
}

func TestTokenLimits(t *testing.T) {
	ok := sampleToken()
	cases := []struct {
		name   string
		change func(*Token)
		want   bool
	}{
		{"access at limit", func(t *Token) { t.AccessToken = strings.Repeat("a", MaxAccessToken) }, true},
		{"access over limit", func(t *Token) { t.AccessToken = strings.Repeat("a", MaxAccessToken+1) }, false},
		{"no access", func(t *Token) { t.AccessToken = "" }, false},
		{"access with space", func(t *Token) { t.AccessToken = "a b" }, false},
		{"access with newline", func(t *Token) { t.AccessToken = "a\nb" }, false},
		{"access not ASCII", func(t *Token) { t.AccessToken = "aé" }, false},
		{"refresh at limit", func(t *Token) { t.RefreshToken = strings.Repeat("r", MaxRefreshToken) }, true},
		{"refresh over limit", func(t *Token) { t.RefreshToken = strings.Repeat("r", MaxRefreshToken+1) }, false},
		{"ID at limit", func(t *Token) { t.IDToken = strings.Repeat("i", MaxIDToken) }, true},
		{"ID over limit", func(t *Token) { t.IDToken = strings.Repeat("i", MaxIDToken+1) }, false},
		{"all at limit", func(t *Token) {
			t.AccessToken = strings.Repeat("a", MaxAccessToken)
			t.RefreshToken = strings.Repeat("r", MaxRefreshToken)
			t.IDToken = strings.Repeat("i", MaxIDToken)
		}, true},
		{"no provider", func(t *Token) { t.Provider = "" }, false},
		{"bad provider", func(t *Token) { t.Provider = "Anthropic" }, false},
		{"bad origin", func(t *Token) { t.Origin = "guest" }, false},
		{"too many scopes", func(t *Token) { t.Scopes = make([]string, maxScopes+1) }, false},
		{"empty scope", func(t *Token) { t.Scopes = []string{""} }, false},
		{"client ID too long", func(t *Token) { t.ClientID = strings.Repeat("c", maxClientID+1) }, false},
		{"account not clean", func(t *Token) { t.Account.Email = "a\x1bb" }, false},
		{"year 10000", func(t *Token) { t.ExpiresAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) }, false},
	}
	for _, c := range cases {
		tok := ok
		tok.Scopes = append([]string(nil), ok.Scopes...)
		c.change(&tok)
		b, err := tok.Encode()
		if (err == nil) != c.want {
			t.Errorf("%s: Encode error = %v, want ok=%v", c.name, err, c.want)
			continue
		}
		if err != nil {
			if strings.Contains(err.Error(), tok.AccessToken) && tok.AccessToken != "" {
				t.Errorf("%s: the error quotes the access token", c.name)
			}
			continue
		}
		if len(b) > secrets.MaxValueSize {
			t.Errorf("%s: the stored form has %d bytes", c.name, len(b))
		}
		if _, err := ParseToken(b); err != nil {
			t.Errorf("%s: ParseToken: %v", c.name, err)
		}
	}
}

func TestParseTokenErrors(t *testing.T) {
	good, err := sampleToken().Encode()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		value string
		token bool // the result of IsToken
	}{
		{"API key", "sk-ant-api03-abc", false},
		{"empty", "", false},
		{"array", `[{"sandpit_oauth":1}]`, false},
		{"no marker", `{"provider":"anthropic","access_token":"x"}`, false},
		{"marker 2", `{"sandpit_oauth":2,"provider":"anthropic","access_token":"x"}`, false},
		{"marker string", `{"sandpit_oauth":"1","provider":"anthropic","access_token":"x"}`, false},
		{"marker 1.0", `{"sandpit_oauth":1.0,"provider":"anthropic","access_token":"x"}`, false},
		{"marker upper case", `{"SANDPIT_OAUTH":1,"provider":"anthropic","access_token":"x"}`, false},
		{"duplicate marker", `{"sandpit_oauth":1,"sandpit_oauth":1,"provider":"anthropic","access_token":"x"}`, false},
		{"duplicate access", `{"sandpit_oauth":1,"provider":"anthropic","access_token":"x","access_token":"y"}`, false},
		{"trailing data", `{"sandpit_oauth":1,"provider":"anthropic","access_token":"x"} {}`, false},
		{"bad UTF-8", "{\"sandpit_oauth\":1,\"provider\":\"anthropic\",\"access_token\":\"x\",\"a\":\"\xff\"}", false},
		{"no access", `{"sandpit_oauth":1,"provider":"anthropic"}`, true},
		{"access number", `{"sandpit_oauth":1,"provider":"anthropic","access_token":5}`, true},
		{"no provider", `{"sandpit_oauth":1,"access_token":"x"}`, true},
		{"bad time", `{"sandpit_oauth":1,"provider":"anthropic","access_token":"x","expires_at":"tomorrow"}`, true},
		{"scopes object", `{"sandpit_oauth":1,"provider":"anthropic","access_token":"x","scopes":{}}`, true},
		{"scopes numbers", `{"sandpit_oauth":1,"provider":"anthropic","access_token":"x","scopes":[1]}`, true},
		{"account string", `{"sandpit_oauth":1,"provider":"anthropic","access_token":"x","account":"me"}`, true},
		{"account email number", `{"sandpit_oauth":1,"provider":"anthropic","access_token":"x","account":{"email":1}}`, true},
		{"needs_login string", `{"sandpit_oauth":1,"provider":"anthropic","access_token":"x","needs_login":"yes"}`, true},
		{"bad origin", `{"sandpit_oauth":1,"provider":"anthropic","access_token":"x","origin":"guest"}`, true},
	}
	for _, c := range cases {
		if got := IsToken([]byte(c.value)); got != c.token {
			t.Errorf("%s: IsToken = %v, want %v", c.name, got, c.token)
		}
		if _, err := ParseToken([]byte(c.value)); err == nil {
			t.Errorf("%s: ParseToken passed", c.name)
		} else if strings.Contains(err.Error(), "\"x\"") {
			t.Errorf("%s: the error quotes a value: %v", c.name, err)
		}
	}
	big := append(good[:len(good)-1:len(good)-1], []byte(`,"pad":"`+strings.Repeat("p", secrets.MaxValueSize)+`"}`)...)
	if IsToken(big) {
		t.Error("IsToken is true for an oversize value")
	}
	if _, err := ParseToken(big); err == nil {
		t.Error("ParseToken passed for an oversize value")
	}
	// Unknown fields and null values are ignored.
	v := `{"sandpit_oauth":1,"provider":"anthropic","access_token":"x","future":{"a":[1]},"refresh_token":null,"account":{"email":"e@x","other":1}}`
	tok, err := ParseToken([]byte(v))
	if err != nil {
		t.Fatalf("unknown fields: %v", err)
	}
	if tok.RefreshToken != "" || tok.Account.Email != "e@x" {
		t.Fatalf("unknown fields: %#v", tok)
	}
}

func TestTokenDoesNotShowSecrets(t *testing.T) {
	tok := sampleToken()
	tok.IDToken = "IDTOKENSECRETVALUE"
	var logBuf bytes.Buffer
	slog.New(slog.NewJSONHandler(&logBuf, nil)).Info("x", "token", tok)
	js, _ := json.Marshal(tok)
	outputs := []string{
		fmt.Sprint(tok), fmt.Sprintf("%v %+v %#v %s %q %x", tok, tok, tok, tok, tok, tok),
		fmt.Sprintf("%v", &tok), logBuf.String(), string(js), tok.String(), tok.GoString(),
	}
	for _, out := range outputs {
		for _, secret := range []string{testAccess, testRefresh, "IDTOKENSECRETVALUE"} {
			if strings.Contains(out, secret) {
				t.Fatalf("output shows a token: %s", out)
			}
		}
	}
	if !strings.Contains(fmt.Sprint(tok), "anthropic") {
		t.Errorf("the summary has no provider: %s", fmt.Sprint(tok))
	}
}

func TestTokenExpiry(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tok := Token{ExpiresAt: now.Add(time.Minute)}
	if tok.Expired(now) || !tok.Expired(now.Add(time.Minute)) {
		t.Error("Expired is wrong")
	}
	if !tok.ExpiresWithin(now, 2*time.Minute) || tok.ExpiresWithin(now, 30*time.Second) {
		t.Error("ExpiresWithin is wrong")
	}
	var none Token
	if none.Expired(now) || none.ExpiresWithin(now, time.Hour) {
		t.Error("a token with no expiry time expired")
	}
}

func TestTokenFromResponse(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	a, _ := LookupProvider("anthropic")
	body := `{"access_token":"` + testAccess + `","refresh_token":"` + testRefresh + `","expires_in":28800,
		"refresh_token_expires_in":2592000,"scope":"user:inference user:profile","token_type":"Bearer",
		"account":{"uuid":"acc-1","email_address":"dev@example.com"},"organization":{"uuid":"org-1","name":"Example"}}`
	r, err := ParseTokenResponse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	tok, err := TokenFromResponse(a, r, now)
	if err != nil {
		t.Fatal(err)
	}
	want := Token{
		Provider:         "anthropic",
		ClientID:         a.ClientID,
		AccessToken:      testAccess,
		RefreshToken:     testRefresh,
		ExpiresAt:        now.Add(8 * time.Hour),
		RefreshExpiresAt: now.Add(30 * 24 * time.Hour),
		ObtainedAt:       now,
		Scopes:           []string{"user:inference", "user:profile"},
		Account:          Account{Email: "dev@example.com", ID: "acc-1", OrgID: "org-1", OrgName: "Example"},
	}
	if !reflect.DeepEqual(tok, want) {
		t.Fatalf("TokenFromResponse:\n got %#v\nwant %#v", tok, want)
	}

	// openai: the expiry time comes from the JWT, the account from the ID
	// token.
	o, _ := LookupProvider("openai")
	exp := now.Add(10 * 24 * time.Hour).Unix()
	access := makeJWT(t, map[string]any{"exp": exp})
	id := makeJWT(t, map[string]any{
		"email": "dev@example.com",
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "acct-9", "chatgpt_plan_type": "pro",
		},
	})
	r, err = ParseTokenResponse([]byte(`{"access_token":"` + access + `","refresh_token":"rt-1","id_token":"` + id + `"}`))
	if err != nil {
		t.Fatal(err)
	}
	tok, err = TokenFromResponse(o, r, now)
	if err != nil {
		t.Fatal(err)
	}
	if !tok.ExpiresAt.Equal(time.Unix(exp, 0)) || tok.Account != (Account{Email: "dev@example.com", ID: "acct-9", Plan: "pro"}) || tok.Scopes != nil {
		t.Fatalf("openai TokenFromResponse: %#v", tok)
	}

	// Errors.
	r, _ = ParseTokenResponse([]byte(`{"error":"invalid_grant","error_description":"code ` + testAccess + `"}`))
	_, err = TokenFromResponse(a, r, now)
	if !errors.Is(err, ErrProviderRefused) || !strings.Contains(err.Error(), "invalid_grant") || strings.Contains(err.Error(), testAccess) {
		t.Fatalf("error answer: %v", err)
	}
	r, _ = ParseTokenResponse([]byte(`{"error":"bad code\nxyz"}`))
	if _, err = TokenFromResponse(a, r, now); err == nil || strings.Contains(err.Error(), "xyz") {
		t.Fatalf("error answer with a bad code: %v", err)
	}
	r, _ = ParseTokenResponse([]byte(`{"token_type":"Bearer"}`))
	if _, err = TokenFromResponse(a, r, now); err == nil {
		t.Fatal("an answer with no access token passed")
	}
}

func TestTokenRefreshed(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	old := sampleToken()
	old.NeedsLogin = true
	old.IDToken = "old-id"

	// No new refresh token, ID token or scope: they stay.
	r, _ := ParseTokenResponse([]byte(`{"access_token":"new-access","expires_in":3600}`))
	n, err := old.Refreshed(r, now)
	if err != nil {
		t.Fatal(err)
	}
	if n.AccessToken != "new-access" || n.RefreshToken != testRefresh || n.IDToken != "old-id" ||
		!n.ExpiresAt.Equal(now.Add(time.Hour)) || !n.RefreshedAt.Equal(now) || n.NeedsLogin ||
		!reflect.DeepEqual(n.Scopes, old.Scopes) || n.Account != old.Account || !n.ObtainedAt.Equal(old.ObtainedAt) {
		t.Fatalf("Refreshed: %#v", n)
	}
	if old.AccessToken != testAccess || !old.NeedsLogin {
		t.Fatal("Refreshed changed the old token")
	}

	// Rotation: a new refresh token and new scopes.
	r, _ = ParseTokenResponse([]byte(`{"access_token":"a2","refresh_token":"r2","scope":"user:inference","refresh_token_expires_in":60}`))
	n, err = old.Refreshed(r, now)
	if err != nil {
		t.Fatal(err)
	}
	if n.RefreshToken != "r2" || !reflect.DeepEqual(n.Scopes, []string{"user:inference"}) ||
		!n.RefreshExpiresAt.Equal(now.Add(time.Minute)) || !n.ExpiresAt.IsZero() {
		t.Fatalf("Refreshed with rotation: %#v", n)
	}

	r, _ = ParseTokenResponse([]byte(`{"error":"invalid_grant"}`))
	if _, err := old.Refreshed(r, now); !errors.Is(err, ErrProviderRefused) {
		t.Fatalf("Refreshed with an error answer: %v", err)
	}
}

// TestTokenLongAccount checks that a record whose account fields are longer
// than the limit can be stored and read again. The fields are cut, and a
// second clean gives the same text.
func TestTokenLongAccount(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	a, _ := LookupProvider("anthropic")
	for _, long := range []string{
		strings.Repeat("x", 600),
		strings.Repeat("é", 300),
		strings.Repeat("x", 511) + strings.Repeat("é", 50),
		strings.Repeat("\u202e", 200) + strings.Repeat("y", 400),
	} {
		body := `{"access_token":"at","expires_in":60,"account":{"uuid":"u","email_address":"` + long + `"},"organization":{"uuid":"o","name":"` + long + `"}}`
		r, err := ParseTokenResponse([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		tok, err := TokenFromResponse(a, r, now)
		if err != nil {
			t.Fatalf("TokenFromResponse: %v", err)
		}
		if len(tok.Account.Email) > maxAccountField || len(tok.Account.OrgName) > maxAccountField {
			t.Fatalf("the account fields have %d and %d bytes", len(tok.Account.Email), len(tok.Account.OrgName))
		}
		if c := cleanField(tok.Account.Email); c != tok.Account.Email {
			t.Fatalf("a second clean changed the field: %q", c)
		}
		b, err := tok.Encode()
		if err != nil {
			t.Fatalf("Encode: %v", err)
		}
		back, err := ParseToken(b)
		if err != nil {
			t.Fatalf("ParseToken of an encoded record: %v", err)
		}
		if back.Account != tok.Account {
			t.Fatalf("the account changed: %#v", back.Account)
		}
	}
}
