package oauth

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseTokenRequestJSON(t *testing.T) {
	verifier, _ := NewPKCE()
	// The code exchange of Claude Code.
	body := `{"grant_type":"authorization_code","code":"CODE123","redirect_uri":"http://localhost:4567/callback",
		"client_id":"9d1c250a-e61b-44d9-88ed-5944d1962f5e","code_verifier":"` + verifier + `","state":"STATE1","expires_in":3600}`
	r, err := ParseTokenRequest("application/json", []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	want := TokenRequest{
		Encoding:     EncodingJSON,
		GrantType:    GrantAuthorizationCode,
		ClientID:     "9d1c250a-e61b-44d9-88ed-5944d1962f5e",
		Code:         "CODE123",
		RedirectURI:  "http://localhost:4567/callback",
		CodeVerifier: verifier,
		State:        "STATE1",
		ExpiresIn:    3600,
		Params: map[string]string{
			"grant_type": "authorization_code", "code": "CODE123",
			"redirect_uri":  "http://localhost:4567/callback",
			"client_id":     "9d1c250a-e61b-44d9-88ed-5944d1962f5e",
			"code_verifier": verifier, "state": "STATE1", "expires_in": "3600",
		},
	}
	if !reflect.DeepEqual(r, want) {
		t.Fatalf("ParseTokenRequest:\n got %#v\nwant %#v", r.Params, want.Params)
	}

	// The refresh of Claude Code, with a charset parameter, extra fields
	// and null values.
	body = `{"grant_type":"refresh_token","refresh_token":"sk-ant-ort01-x","client_id":"c","scope":"user:profile user:inference",
		"refresh_reason":"scheduled","flag":true,"n":1.5,"obj":{"a":1},"list":[1],"resource":null}`
	r, err = ParseTokenRequest("Application/JSON; charset=utf-8", []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if r.GrantType != GrantRefreshToken || r.RefreshToken != "sk-ant-ort01-x" || r.Scope != "user:profile user:inference" ||
		r.Params["refresh_reason"] != "scheduled" || r.Params["flag"] != "true" || r.Params["n"] != "1.5" {
		t.Fatalf("refresh request: %#v", r.Params)
	}
	for _, k := range []string{"obj", "list", "resource"} {
		if _, ok := r.Params[k]; ok {
			t.Errorf("Params has %s", k)
		}
	}
	// The escaped key is the same key.
	r, err = ParseTokenRequest(ContentTypeJSON, []byte(`{"grant_type":"refresh_token"}`))
	if err != nil || r.GrantType != GrantRefreshToken {
		t.Fatalf("escaped key: %v, %v", r.GrantType, err)
	}
}

func TestParseTokenRequestForm(t *testing.T) {
	verifier, _ := NewPKCE()
	v := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {"app_EMoamEEZ73f0CkXaXp7hrann"},
		"code":          {"ac_abc"},
		"redirect_uri":  {"http://127.0.0.1:1455/auth/callback"},
		"code_verifier": {verifier},
	}
	r, err := ParseTokenRequest("application/x-www-form-urlencoded", []byte(v.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	if r.Encoding != EncodingForm || r.GrantType != GrantAuthorizationCode || r.Code != "ac_abc" ||
		r.RedirectURI != "http://127.0.0.1:1455/auth/callback" || r.CodeVerifier != verifier || len(r.Params) != 5 {
		t.Fatalf("form request: %#v", r.Params)
	}
	// The token exchange of Codex.
	v = url.Values{
		"grant_type":         {GrantTokenExchange},
		"client_id":          {"app_x"},
		"requested_token":    {"openai-api-key"},
		"subject_token":      {"eyJ.eyJ.sig"},
		"subject_token_type": {"urn:ietf:params:oauth:token-type:id_token"},
	}
	r, err = ParseTokenRequest(ContentTypeForm, []byte(v.Encode()))
	if err != nil || r.GrantType != GrantTokenExchange || r.SubjectToken != "eyJ.eyJ.sig" || r.RequestedToken != "openai-api-key" ||
		r.SubjectTokenType != "urn:ietf:params:oauth:token-type:id_token" {
		t.Fatalf("token exchange: %#v, %v", r.Params, err)
	}
	// A plus is a space in a form.
	r, err = ParseTokenRequest(ContentTypeForm, []byte("grant_type=refresh_token&scope=a+b"))
	if err != nil || r.Scope != "a b" {
		t.Fatalf("scope with a plus: %q, %v", r.Scope, err)
	}
	// The refresh of Gemini CLI has the public client secret.
	v = url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {"cid.apps.example"},
		"client_secret": {"public-secret"},
		"refresh_token": {"1//rt"},
	}
	r, err = ParseTokenRequest(ContentTypeForm, []byte(v.Encode()))
	if err != nil || r.ClientSecret != "public-secret" || r.RefreshToken != "1//rt" {
		t.Fatalf("refresh with a client secret: %#v, %v", r.Params, err)
	}
	for _, bad := range []string{"a b", strings.Repeat("s", maxClientSecret+1)} {
		v.Set("client_secret", bad)
		if _, err := ParseTokenRequest(ContentTypeForm, []byte(v.Encode())); !errors.Is(err, ErrInvalidValue) {
			t.Errorf("client secret %q: got %v, want ErrInvalidValue", cleanText(bad, 20), err)
		}
	}
}

func TestParseTokenRequestErrors(t *testing.T) {
	verifier, _ := NewPKCE()
	big := `{"grant_type":"refresh_token","x":"` + strings.Repeat("a", MaxTokenRequest) + `"}`
	many := `{"grant_type":"refresh_token"`
	for i := 0; i < maxParams; i++ {
		many += fmt.Sprintf(`,"p%d":"v"`, i)
	}
	many += "}"
	manyForm := "grant_type=refresh_token"
	for i := 0; i < maxParams; i++ {
		manyForm += fmt.Sprintf("&p%d=v", i)
	}
	cases := []struct {
		name, ct, body string
		want           error
	}{
		{"oversize", ContentTypeJSON, big, ErrTooLarge},
		{"too many JSON parameters", ContentTypeJSON, many, ErrTooLarge},
		{"too many form parameters", ContentTypeForm, manyForm, ErrTooLarge},
		{"no content type", "", `{"grant_type":"refresh_token"}`, ErrContentType},
		{"text content type", "text/plain", `{"grant_type":"refresh_token"}`, ErrContentType},
		{"bad content type", "application/json; =", `{"grant_type":"refresh_token"}`, ErrContentType},
		{"JSON array", ContentTypeJSON, `[{"grant_type":"refresh_token"}]`, ErrSyntax},
		{"JSON broken", ContentTypeJSON, `{"grant_type":"refresh_token"`, ErrSyntax},
		{"JSON trailing", ContentTypeJSON, `{"grant_type":"refresh_token"}x`, ErrSyntax},
		{"JSON two objects", ContentTypeJSON, `{"grant_type":"refresh_token"}{}`, ErrSyntax},
		{"JSON bad UTF-8", ContentTypeJSON, "{\"grant_type\":\"refresh_token\",\"x\":\"\xc3\x28\"}", ErrSyntax},
		{"JSON duplicate", ContentTypeJSON, `{"grant_type":"authorization_code","grant_type":"refresh_token"}`, ErrDuplicateKey},
		{"JSON duplicate escaped", ContentTypeJSON, `{"grant_type":"refresh_token","refresh_token":"a","refresh_token":"b"}`, ErrDuplicateKey},
		{"JSON grant number", ContentTypeJSON, `{"grant_type":1}`, ErrInvalidValue},
		{"JSON refresh object", ContentTypeJSON, `{"grant_type":"refresh_token","refresh_token":{"a":"b"}}`, ErrInvalidValue},
		{"JSON expires_in fraction", ContentTypeJSON, `{"grant_type":"refresh_token","expires_in":1.5}`, ErrInvalidValue},
		{"JSON expires_in negative", ContentTypeJSON, `{"grant_type":"refresh_token","expires_in":-1}`, ErrInvalidValue},
		{"JSON expires_in huge", ContentTypeJSON, `{"grant_type":"refresh_token","expires_in":99999999999}`, ErrInvalidValue},
		{"JSON control character", ContentTypeJSON, `{"grant_type":"refresh_token","x":"a\u0000b"}`, ErrInvalidValue},
		{"JSON bidi control", ContentTypeJSON, `{"grant_type":"refresh_token","x":"a` + "\u202e" + `b"}`, ErrInvalidValue},
		{"JSON code with space", ContentTypeJSON, `{"grant_type":"authorization_code","code":"a b"}`, ErrInvalidValue},
		{"JSON refresh too long", ContentTypeJSON, `{"grant_type":"refresh_token","refresh_token":"` + strings.Repeat("r", MaxRefreshToken+1) + `"}`, ErrInvalidValue},
		{"JSON other value too long", ContentTypeJSON, `{"grant_type":"refresh_token","x":"` + strings.Repeat("r", maxParamValue+1) + `"}`, ErrInvalidValue},
		{"JSON bad verifier", ContentTypeJSON, `{"grant_type":"authorization_code","code_verifier":"short"}`, ErrInvalidValue},
		{"no grant type", ContentTypeJSON, `{"code":"x","code_verifier":"` + verifier + `"}`, ErrInvalidValue},
		{"empty grant type", ContentTypeForm, `grant_type=&code=x`, ErrInvalidValue},
		{"form duplicate", ContentTypeForm, "grant_type=refresh_token&refresh_token=a&refresh_token=b", ErrDuplicateKey},
		{"form duplicate grant", ContentTypeForm, "grant_type=refresh_token&grant_type=authorization_code", ErrDuplicateKey},
		{"form semicolon", ContentTypeForm, "grant_type=refresh_token;refresh_token=a", ErrSyntax},
		{"form bad escape", ContentTypeForm, "grant_type=refresh_token&x=%zz", ErrSyntax},
		{"form bad UTF-8", ContentTypeForm, "grant_type=refresh_token&x=%ff", ErrSyntax},
		{"form empty key", ContentTypeForm, "grant_type=refresh_token&=x", ErrSyntax},
		{"form control character", ContentTypeForm, "grant_type=refresh_token&x=a%0Ab", ErrInvalidValue},
		{"form expires_in text", ContentTypeForm, "grant_type=refresh_token&expires_in=soon", ErrInvalidValue},
	}
	for _, c := range cases {
		_, err := ParseTokenRequest(c.ct, []byte(c.body))
		if !errors.Is(err, c.want) {
			t.Errorf("%s: error = %v, want %v", c.name, err, c.want)
			continue
		}
		for _, s := range []string{"refresh_token\"", "a b", "short", "soon"} {
			if strings.Contains(err.Error(), s) && !strings.Contains(c.want.Error(), s) {
				t.Errorf("%s: the error quotes a value: %v", c.name, err)
			}
		}
	}
	// A body of exactly MaxTokenRequest bytes passes.
	at := []byte(`{"grant_type":"refresh_token"`)
	for i := 0; len(at) < MaxTokenRequest-1; i++ {
		entry := fmt.Sprintf(`,"p%02d":"`, i)
		n := min(maxParamValue, MaxTokenRequest-1-len(at)-len(entry)-1)
		if n < 0 {
			at = append(at, strings.Repeat(" ", MaxTokenRequest-1-len(at))...)
			break
		}
		at = append(at, entry+strings.Repeat("v", n)+`"`...)
	}
	at = append(at, '}')
	if len(at) != MaxTokenRequest {
		t.Fatalf("bad test: the body has %d bytes", len(at))
	}
	if _, err := ParseTokenRequest(ContentTypeJSON, at); err != nil {
		t.Fatalf("a body at the limit: %v", err)
	}
}

func TestTokenRequestEncode(t *testing.T) {
	verifier, _ := NewPKCE()
	r := TokenRequest{
		GrantType:    GrantAuthorizationCode,
		ClientID:     "client",
		ClientSecret: "public-secret",
		Code:         "c&o=d+x%/",
		RedirectURI:  "http://127.0.0.1:1455/auth/callback",
		CodeVerifier: verifier,
		State:        "s",
		ExpiresIn:    60,
		Params:       map[string]string{"ignored": "x"},
	}
	for _, enc := range []string{EncodingJSON, EncodingForm} {
		r.Encoding = enc
		ct, body, err := r.Encode()
		if err != nil {
			t.Fatal(err)
		}
		back, err := ParseTokenRequest(ct, body)
		if err != nil {
			t.Fatalf("%s: parse of the encoded request: %v (%s)", enc, err, body)
		}
		if back.Encoding != enc || back.GrantType != r.GrantType || back.ClientID != r.ClientID ||
			back.ClientSecret != r.ClientSecret || back.Code != r.Code ||
			back.RedirectURI != r.RedirectURI || back.CodeVerifier != r.CodeVerifier || back.State != r.State || back.ExpiresIn != 60 {
			t.Fatalf("%s: round trip = %#v", enc, back.Params)
		}
		if _, ok := back.Params["ignored"]; ok {
			t.Fatalf("%s: Encode wrote a parameter of Params", enc)
		}
	}
	r.Encoding = ""
	if ct, body, err := r.Encode(); err != nil || ct != ContentTypeJSON || !bytes.HasPrefix(body, []byte(`{"grant_type":"authorization_code","client_id":"client"`)) {
		t.Fatalf("default encoding: %s %s %v", ct, body, err)
	}
	r.Encoding = "xml"
	if _, _, err := r.Encode(); err == nil {
		t.Fatal("Encode with a bad encoding passed")
	}
	if _, _, err := (TokenRequest{}).Encode(); err == nil {
		t.Fatal("Encode with no grant type passed")
	}
	if _, _, err := (TokenRequest{GrantType: "x", ExpiresIn: -1}).Encode(); err == nil {
		t.Fatal("Encode with a negative lifetime passed")
	}
}

func TestTokenRequestDoesNotShowSecrets(t *testing.T) {
	r := TokenRequest{Encoding: EncodingJSON, GrantType: GrantRefreshToken, ClientID: "cid", Code: "CODESECRET",
		ClientSecret: "CLIENTSECRET", CodeVerifier: "VERIFIERSECRET", State: "STATESECRET", RefreshToken: "REFRESHSECRET",
		Params: map[string]string{"refresh_token": "REFRESHSECRET"}}
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "req", r)
	js, _ := json.Marshal(r)
	for _, out := range []string{fmt.Sprintf("%v %+v %#v %s", r, r, r, r), buf.String(), string(js)} {
		for _, s := range []string{"CODESECRET", "CLIENTSECRET", "VERIFIERSECRET", "STATESECRET", "REFRESHSECRET"} {
			if strings.Contains(out, s) {
				t.Fatalf("output shows a secret: %s", out)
			}
		}
	}
	resp := TokenResponse{AccessToken: "ACCESSSECRET", RefreshToken: "REFRESHSECRET", IDToken: "IDSECRET", ExpiresIn: 5}
	buf.Reset()
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "resp", resp)
	js, _ = json.Marshal(resp)
	for _, out := range []string{fmt.Sprintf("%v %+v %#v %s", resp, resp, resp, resp), buf.String(), string(js)} {
		for _, s := range []string{"ACCESSSECRET", "REFRESHSECRET", "IDSECRET"} {
			if strings.Contains(out, s) {
				t.Fatalf("output shows a token: %s", out)
			}
		}
	}
}

func TestParseTokenResponse(t *testing.T) {
	body := `{"access_token":"at","refresh_token":"rt","id_token":"it","token_type":"Bearer","expires_in":28800,
		"refresh_token_expires_in":"2592000","scope":"user:inference user:profile",
		"account":{"uuid":"acc-1","email_address":"dev@example.com"},"organization":{"uuid":"org-1","name":"Example\u0007Ltd"},
		"workspace":null}`
	r, err := ParseTokenResponse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if r.AccessToken != "at" || r.RefreshToken != "rt" || r.IDToken != "it" || r.TokenType != "Bearer" ||
		r.ExpiresIn != 28800 || r.RefreshTokenExpiresIn != 2592000 || r.Scope != "user:inference user:profile" || r.IsError() {
		t.Fatalf("ParseTokenResponse = %#v", r)
	}
	if r.Account != (Account{Email: "dev@example.com", ID: "acc-1", OrgID: "org-1", OrgName: "Example Ltd"}) {
		t.Fatalf("account = %+v", r.Account)
	}
	if len(r.Extra) != 3 || string(r.Extra["workspace"]) != "null" || r.Extra["account"] == nil {
		t.Fatalf("Extra = %v", r.Extra)
	}

	r, err = ParseTokenResponse([]byte(`{"error":"invalid_grant","error_description":"Refresh token\nrevoked ` + strings.Repeat("x", 300) + `"}`))
	if err != nil || !r.IsError() || r.Error != "invalid_grant" || strings.Contains(r.ErrorDescription, "\n") || len(r.ErrorDescription) > maxErrorText+3 {
		t.Fatalf("error answer = %#v, %v", r, err)
	}
	r, err = ParseTokenResponse([]byte(`{"access_token":null,"expires_in":null,"error":5}`))
	if err != nil || r.AccessToken != "" || r.ExpiresIn != 0 || r.Error != "" {
		t.Fatalf("null values = %#v, %v", r, err)
	}
	r, err = ParseTokenResponse([]byte(`{"access_token":"a","expires_in":3600.7}`))
	if err != nil || r.ExpiresIn != 3600 {
		t.Fatalf("fractional lifetime = %d, %v", r.ExpiresIn, err)
	}

	cases := []struct {
		name, body string
		want       error
	}{
		{"oversize", `{"x":"` + strings.Repeat("a", MaxTokenResponse) + `"}`, ErrTooLarge},
		{"not JSON", `access_token=a`, ErrSyntax},
		{"array", `[]`, ErrSyntax},
		{"trailing", `{"access_token":"a"} x`, ErrSyntax},
		{"bad UTF-8", "{\"x\":\"\xff\"}", ErrSyntax},
		{"duplicate", `{"access_token":"a","access_token":"b"}`, ErrDuplicateKey},
		{"access number", `{"access_token":1}`, ErrInvalidValue},
		{"access with space", `{"access_token":"a b"}`, ErrInvalidValue},
		{"access too long", `{"access_token":"` + strings.Repeat("a", MaxAccessToken+1) + `"}`, ErrInvalidValue},
		{"refresh too long", `{"access_token":"a","refresh_token":"` + strings.Repeat("a", MaxRefreshToken+1) + `"}`, ErrInvalidValue},
		{"ID too long", `{"access_token":"a","id_token":"` + strings.Repeat("a", MaxIDToken+1) + `"}`, ErrInvalidValue},
		{"expires_in negative", `{"access_token":"a","expires_in":-1}`, ErrInvalidValue},
		{"expires_in text", `{"access_token":"a","expires_in":"soon"}`, ErrInvalidValue},
		{"expires_in object", `{"access_token":"a","expires_in":{}}`, ErrInvalidValue},
		{"expires_in huge", `{"access_token":"a","expires_in":1e300}`, ErrInvalidValue},
		{"scope control", `{"access_token":"a","scope":"a\u0000b"}`, ErrInvalidValue},
		{"token_type long", `{"access_token":"a","token_type":"` + strings.Repeat("t", 65) + `"}`, ErrInvalidValue},
	}
	for _, c := range cases {
		if _, err := ParseTokenResponse([]byte(c.body)); !errors.Is(err, c.want) {
			t.Errorf("%s: error = %v, want %v", c.name, err, c.want)
		}
	}
	// Tokens at the limits pass.
	at := strings.Repeat("a", MaxAccessToken)
	rt := strings.Repeat("r", MaxRefreshToken)
	if r, err := ParseTokenResponse([]byte(`{"access_token":"` + at + `","refresh_token":"` + rt + `","id_token":"` + at + `"}`)); err != nil || r.AccessToken != at {
		t.Fatalf("tokens at the limits: %v", err)
	}
}

func TestRenderTokenResponse(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	a, _ := LookupProvider("anthropic")
	upstream := `{"access_token":"REALACCESS","refresh_token":"REALREFRESH","expires_in":28800,"token_type":"bearer",
		"refresh_token_expires_in":100,"scope":"user:inference",
		"account":{"uuid":"acc-1","email_address":"dev@example.com"},"organization":{"uuid":"o","name":"n"},
		"api_key":"sk-real","session_token":"x","nested":{"copy":"prefix-REALACCESS"},"list":["REALREFRESH"],"ok":{"a":[1,"b"]}}`
	extra, err := ParseTokenResponse([]byte(upstream))
	if err != nil {
		t.Fatal(err)
	}
	g := GuestTokens{Access: "sk-ant-oat01-PH", Refresh: "sk-ant-ort01-PH", ExpiresAt: now.Add(time.Hour), Scopes: []string{"x"}}
	out := renderTokenResponse(a, g, extra, now)
	for _, s := range []string{"REALACCESS", "REALREFRESH", "sk-real", "session_token"} {
		if bytes.Contains(out, []byte(s)) {
			t.Fatalf("the guest answer has %q: %s", s, out)
		}
	}
	back, err := ParseTokenResponse(out)
	if err != nil {
		t.Fatalf("the guest answer does not parse: %v (%s)", err, out)
	}
	if back.AccessToken != g.Access || back.RefreshToken != g.Refresh || back.IDToken != "" || back.ExpiresIn != 28800 ||
		back.TokenType != "bearer" || back.Scope != "user:inference" || back.RefreshTokenExpiresIn != 100 ||
		back.Account != extra.Account {
		t.Fatalf("the guest answer = %#v", back)
	}
	if string(back.Extra["ok"]) != `{"a":[1,"b"]}` || back.Extra["nested"] != nil || back.Extra["list"] != nil {
		t.Fatalf("the extra fields of the guest answer = %v", back.Extra)
	}
	want := `{"access_token":"sk-ant-oat01-PH","token_type":"bearer","expires_in":28800,"refresh_token":"sk-ant-ort01-PH","scope":"user:inference","refresh_token_expires_in":100,"account":{"uuid":"acc-1","email_address":"dev@example.com"},"ok":{"a":[1,"b"]},"organization":{"uuid":"o","name":"n"}}`
	if string(out) != want {
		t.Fatalf("the guest answer:\n got %s\nwant %s", out, want)
	}

	// A refresh that the host answers: the lifetime comes from the record,
	// rounded up, and the scopes from the placeholders.
	g = GuestTokens{Access: "A", ID: "I", ExpiresAt: now.Add(90*time.Minute + 500*time.Millisecond), Scopes: []string{"s1", "s2"}}
	out = renderTokenResponse(a, g, TokenResponse{}, now)
	if string(out) != `{"access_token":"A","token_type":"Bearer","expires_in":5401,"id_token":"I","scope":"s1 s2"}` {
		t.Fatalf("host answer = %s", out)
	}
	g.ExpiresAt = now.Add(-time.Minute)
	if out = renderTokenResponse(a, g, TokenResponse{}, now); !bytes.Contains(out, []byte(`"expires_in":0`)) {
		t.Fatalf("expired record = %s", out)
	}
	g.ExpiresAt = time.Time{}
	if out = RenderTokenResponse(a, g, TokenResponse{TokenType: "x y"}); bytes.Contains(out, []byte("expires_in")) || !bytes.Contains(out, []byte(`"token_type":"Bearer"`)) {
		t.Fatalf("no expiry = %s", out)
	}
}

// TestRenderTokenResponseNested checks that a member of a nested object
// with a sensitive name is removed, and that the other members stay.
func TestRenderTokenResponseNested(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	a, _ := LookupProvider("anthropic")
	upstream := `{"access_token":"REALACCESS","expires_in":60,
		"organization":{"uuid":"o","name":"n","api_key":"sk-other","billing":{"Client_Secret":"s2","plan":"max"}},
		"list":[{"password":"p","id":1}],"workspace":{"id":"w","name":"x"}}`
	extra, err := ParseTokenResponse([]byte(upstream))
	if err != nil {
		t.Fatal(err)
	}
	out := renderTokenResponse(a, GuestTokens{Access: "PH"}, extra, now)
	for _, s := range []string{"sk-other", "s2", `"p"`, "api_key", "Client_Secret", "password"} {
		if bytes.Contains(out, []byte(s)) {
			t.Fatalf("the guest answer has %q: %s", s, out)
		}
	}
	want := `{"access_token":"PH","token_type":"Bearer","expires_in":60,"list":[{"id":1}],"organization":{"billing":{"plan":"max"},"name":"n","uuid":"o"},"workspace":{"id":"w","name":"x"}}`
	if string(out) != want {
		t.Fatalf("the guest answer:\n got %s\nwant %s", out, want)
	}
}

func TestRenderTokenError(t *testing.T) {
	out := RenderTokenError("invalid_grant", "")
	if string(out) != `{"error":"invalid_grant"}` {
		t.Fatalf("RenderTokenError = %s", out)
	}
	out = RenderTokenError("unsupported_grant_type", "Sandpit\nrefuses "+strings.Repeat("x", 300))
	var m map[string]string
	if err := json.Unmarshal(out, &m); err != nil || strings.Contains(m["error_description"], "\n") || len(m["error_description"]) > maxErrorText+3 {
		t.Fatalf("RenderTokenError = %s, %v", out, err)
	}
}
