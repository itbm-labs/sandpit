package oauth

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// makeJWT returns a JWT with the claims and a fake RS256 signature.
func makeJWT(t testing.TB, claims map[string]any) string {
	t.Helper()
	h := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT","kid":"k1"}`))
	b, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	p := base64.RawURLEncoding.EncodeToString(b)
	sig := base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("s", 256)))
	return h + "." + p + "." + sig
}

func TestJWTClaimsAndExpiry(t *testing.T) {
	exp := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	tok := makeJWT(t, map[string]any{"exp": exp.Unix(), "sub": "u1"})
	var claims struct {
		Sub string `json:"sub"`
	}
	if err := JWTClaims(tok, &claims); err != nil || claims.Sub != "u1" {
		t.Fatalf("JWTClaims = %+v, %v", claims, err)
	}
	if got, ok := JWTExpiry(tok); !ok || !got.Equal(exp) {
		t.Fatalf("JWTExpiry = %v, %v", got, ok)
	}
	// A fraction is cut off.
	if got, ok := JWTExpiry(makeJWT(t, map[string]any{"exp": 1700000000.9})); !ok || got.Unix() != 1700000000 {
		t.Fatalf("JWTExpiry with a fraction = %v, %v", got, ok)
	}
	bad := []struct {
		name, token string
	}{
		{"no exp", makeJWT(t, map[string]any{"sub": "x"})},
		{"exp string", makeJWT(t, map[string]any{"exp": "1700000000"})},
		{"exp negative", makeJWT(t, map[string]any{"exp": -5})},
		{"exp zero", makeJWT(t, map[string]any{"exp": 0})},
		{"exp year 10000", makeJWT(t, map[string]any{"exp": 253402300800})},
		{"API key", "sk-ant-api03-abc"},
		{"two parts", "a.b"},
		{"four parts", "a.b.c.d"},
		{"empty part", "a..c"},
		{"padding", "eyJhIjoxfQ==.eyJhIjoxfQ==.c2ln"},
		{"bad base64 length", "eyJhIjoxfQ.e.c2ln"},
		{"bad character", "eyJhIjoxfQ.eyJ+IjoxfQ.c2ln"},
		{"claims not JSON", "eyJhIjoxfQ." + base64.RawURLEncoding.EncodeToString([]byte("not json")) + ".c2ln"},
		{"claims array", "eyJhIjoxfQ." + base64.RawURLEncoding.EncodeToString([]byte("[1]")) + ".c2ln"},
		{"duplicate claim", "eyJhIjoxfQ." + base64.RawURLEncoding.EncodeToString([]byte(`{"exp":1,"exp":2000000000}`)) + ".c2ln"},
		{"too large", makeJWT(t, map[string]any{"exp": 2000000000, "pad": strings.Repeat("p", MaxJWT)})},
	}
	for _, c := range bad {
		if _, ok := JWTExpiry(c.token); ok {
			t.Errorf("%s: JWTExpiry passed", c.name)
		}
	}
	for _, c := range bad[5:] {
		var m map[string]any
		if err := JWTClaims(c.token, &m); err == nil {
			t.Errorf("%s: JWTClaims passed", c.name)
		} else if strings.Contains(err.Error(), c.token) {
			t.Errorf("%s: the error quotes the token", c.name)
		}
	}
}

func TestPlaceholderJWT(t *testing.T) {
	exp := time.Now().Add(time.Hour).Truncate(time.Second).UTC()
	real := makeJWT(t, map[string]any{"exp": exp.Unix(), "email": "dev@example.com"})
	ph, err := PlaceholderJWT(real)
	if err != nil {
		t.Fatal(err)
	}
	rp := strings.Split(real, ".")
	pp := strings.Split(ph, ".")
	if len(pp) != 3 || pp[0] != rp[0] || pp[1] != rp[1] {
		t.Fatalf("the placeholder does not keep the header and claims: %s", ph)
	}
	if pp[2] == rp[2] || !strings.HasPrefix(pp[2], PlaceholderMark) || len(pp[2]) != placeholderSigLen {
		t.Fatalf("the placeholder signature has the wrong form: %s", pp[2])
	}
	if got, ok := JWTExpiry(ph); !ok || !got.Equal(exp) {
		t.Fatalf("JWTExpiry of the placeholder = %v, %v; want %v", got, ok, exp)
	}
	if !IsPlaceholderJWT(ph) || IsPlaceholderJWT(real) {
		t.Fatal("IsPlaceholderJWT is wrong")
	}
	if ph2, _ := PlaceholderJWT(real); ph2 == ph {
		t.Fatal("two placeholders of one token are the same")
	}
	for _, bad := range []string{
		"", "sk-ant-oat01-x", "a.b", "x.eyJhIjoxfQ.c2ln",
		base64.RawURLEncoding.EncodeToString([]byte("[]")) + ".eyJhIjoxfQ.c2ln",
		"eyJhIjoxfQ." + base64.RawURLEncoding.EncodeToString([]byte("1")) + ".c2ln",
	} {
		if _, err := PlaceholderJWT(bad); err == nil {
			t.Errorf("PlaceholderJWT(%q) passed", bad)
		}
	}
	if IsPlaceholderJWT(rp[0] + "." + rp[1] + "." + PlaceholderMark + strings.Repeat("-", placeholderRandomLen)) {
		t.Error("IsPlaceholderJWT accepts a signature with '-'")
	}
}

func TestAccountFromIDToken(t *testing.T) {
	id := makeJWT(t, map[string]any{
		"email": "dev@example.com",
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "acct-1", "chatgpt_plan_type": "plus", "chatgpt_user_id": "u",
		},
	})
	if got := AccountFromIDToken(id); got != (Account{Email: "dev@example.com", ID: "acct-1", Plan: "plus"}) {
		t.Fatalf("AccountFromIDToken = %+v", got)
	}
	// The email of the profile claim, and values that are not strings.
	id = makeJWT(t, map[string]any{
		"https://api.openai.com/profile": map[string]any{"email": "p@example.com"},
		"https://api.openai.com/auth":    map[string]any{"chatgpt_plan_type": map[string]any{"x": 1}},
	})
	if got := AccountFromIDToken(id); got != (Account{Email: "p@example.com"}) {
		t.Fatalf("AccountFromIDToken with a profile = %+v", got)
	}
	// Control characters are cleaned.
	id = makeJWT(t, map[string]any{"email": "a\u202eb\x07c"})
	if got := AccountFromIDToken(id); got.Email != "a b c" {
		t.Fatalf("AccountFromIDToken with control characters = %q", got.Email)
	}
	if got := AccountFromIDToken("not-a-jwt"); got != (Account{}) {
		t.Fatalf("AccountFromIDToken of an API key = %+v", got)
	}
}
