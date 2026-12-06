package oauth

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

// wireErrors are the errors that the parsers of wire.go may return.
var wireErrors = []error{ErrTooLarge, ErrContentType, ErrSyntax, ErrDuplicateKey, ErrInvalidValue}

func isWireError(err error) bool {
	for _, e := range wireErrors {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

func FuzzParseTokenRequest(f *testing.F) {
	verifier, _ := NewPKCE()
	f.Add(ContentTypeJSON, []byte(`{"grant_type":"authorization_code","code":"c","redirect_uri":"http://localhost:1/callback","client_id":"x","code_verifier":"`+verifier+`","state":"s","expires_in":60}`))
	f.Add(ContentTypeJSON, []byte(`{"grant_type":"refresh_token","refresh_token":"r","client_id":"x","scope":"a b","n":1,"o":{},"z":null}`))
	f.Add(ContentTypeJSON, []byte(`{"grant_type":"refresh_token","grant_type":"x"}`))
	f.Add(ContentTypeJSON+"; charset=utf-8", []byte(`{"grant_type":"refresh_token"}`))
	f.Add(ContentTypeForm, []byte(url.Values{"grant_type": {GrantTokenExchange}, "subject_token": {"a.b.c"}, "requested_token": {"openai-api-key"}}.Encode()))
	f.Add(ContentTypeForm, []byte("grant_type=refresh_token&refresh_token=a&refresh_token=b"))
	f.Add(ContentTypeForm, []byte("grant_type=refresh_token;x=%zz"))
	f.Add("text/plain", []byte("x"))
	f.Fuzz(func(t *testing.T, ct string, body []byte) {
		r, err := ParseTokenRequest(ct, body)
		if err != nil {
			if !isWireError(err) {
				t.Fatalf("unexpected error type: %v", err)
			}
			return
		}
		if r.GrantType == "" || r.Params["grant_type"] != r.GrantType || len(r.Params) > maxParams {
			t.Fatalf("bad result: %#v", r.Params)
		}
		for k, v := range r.Params {
			if !cleanValue(v) || !cleanValue(k) || k == "" || len(k) > maxParamName {
				t.Fatalf("parameter %q has a value that is not clean", k)
			}
		}
		if r.CodeVerifier != "" && !ValidVerifier(r.CodeVerifier) {
			t.Fatal("the verifier is not valid")
		}
		// Encode and parse again: the standard fields stay the same.
		ct2, body2, err := r.Encode()
		if err != nil {
			t.Fatalf("Encode: %v", err)
		}
		back, err := ParseTokenRequest(ct2, body2)
		if err != nil {
			t.Fatalf("parse of the encoded request: %v", err)
		}
		r.Params, back.Params = nil, nil
		if !reflect.DeepEqual(back, r) {
			t.Fatalf("round trip:\n got %#v\nwant %#v", back, r)
		}
	})
}

func FuzzParseTokenResponse(f *testing.F) {
	f.Add([]byte(`{"access_token":"at","refresh_token":"rt","expires_in":3600,"scope":"a b","token_type":"Bearer","account":{"uuid":"u","email_address":"e"},"organization":{"uuid":"o","name":"n"}}`))
	f.Add([]byte(`{"access_token":"a.b.c","id_token":"x.y.z","refresh_token":"r","expires_in":"60","refresh_token_expires_in":1.5}`))
	f.Add([]byte(`{"error":"invalid_grant","error_description":"no"}`))
	f.Add([]byte(`{"access_token":"at","nested":{"x":"at"},"api_key":"k","list":["rt"],"refresh_token":"rt"}`))
	f.Add([]byte(`{"access_token":"a","access_token":"b"}`))
	f.Add([]byte(`{"access_token":"a","organization":{"uuid":"o","api_key":"k","x":[{"Secret":1,"y":2}]}}`))
	f.Add([]byte(`[]`))
	f.Fuzz(func(t *testing.T, body []byte) {
		r, err := ParseTokenResponse(body)
		if err != nil {
			if !isWireError(err) {
				t.Fatalf("unexpected error type: %v", err)
			}
			return
		}
		if len(r.AccessToken) > MaxAccessToken || len(r.RefreshToken) > MaxRefreshToken || len(r.IDToken) > MaxIDToken {
			t.Fatal("a token is over its limit")
		}
		if r.ExpiresIn < 0 || r.RefreshTokenExpiresIn < 0 || len(r.Error) > maxErrorText+3 || len(r.ErrorDescription) > maxErrorText+3 {
			t.Fatalf("bad values: %d %d", r.ExpiresIn, r.RefreshTokenExpiresIn)
		}
		g := GuestTokens{Access: "PH-ACCESS", ExpiresAt: time.Unix(2000000000, 0)}
		if r.RefreshToken != "" {
			g.Refresh = "PH-REFRESH"
		}
		if r.IDToken != "" {
			g.ID = "PH-ID"
		}
		out := renderTokenResponse(Provider{}, g, r, time.Unix(1900000000, 0))
		back, err := ParseTokenResponse(out)
		if err != nil {
			t.Fatalf("the guest answer does not parse: %v (%s)", err, out)
		}
		if back.AccessToken != g.Access || back.RefreshToken != g.Refresh || back.IDToken != g.ID {
			t.Fatalf("the guest answer has other tokens: %s", out)
		}
		real := []string{r.AccessToken, r.RefreshToken, r.IDToken}
		for k, raw := range back.Extra {
			if sensitiveKey(k) || hasSecret(raw, real) || hasSensitiveMember(t, raw) {
				t.Fatalf("the guest answer has field %q with a real token or a sensitive member", k)
			}
		}
		if r.Scope != "" && back.Scope != r.Scope {
			t.Fatalf("scope = %q, want %q", back.Scope, r.Scope)
		}
	})
}

// hasSensitiveMember tells if a nested object in the JSON value raw has a
// member whose name is sensitive.
func hasSensitiveMember(t *testing.T, raw json.RawMessage) bool {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("an extra field does not decode: %v", err)
	}
	var walk func(v any) bool
	walk = func(v any) bool {
		switch x := v.(type) {
		case map[string]any:
			for k, e := range x {
				if sensitiveKey(k) || walk(e) {
					return true
				}
			}
		case []any:
			for _, e := range x {
				if walk(e) {
					return true
				}
			}
		}
		return false
	}
	return walk(v)
}

func FuzzPlaceholderJWT(f *testing.F) {
	f.Add(makeJWT(f, map[string]any{"exp": 2000000000, "email": "e@example.com"}))
	f.Add(makeJWT(f, map[string]any{"exp": "x"}))
	f.Add("eyJhIjoxfQ.eyJhIjoxfQ.c2ln")
	f.Add("eyJhIjoxfQ.eyJhIjoxfQ==.c2ln")
	f.Add("a.b")
	f.Add("")
	f.Fuzz(func(t *testing.T, real string) {
		// The other helpers must not panic on any input.
		JWTExpiry(real)
		AccountFromIDToken(real)
		IsPlaceholderJWT(real)
		ph, err := PlaceholderJWT(real)
		if err != nil {
			if !errors.Is(err, errJWTSize) && !errors.Is(err, errJWTForm) && !errors.Is(err, errJWTHeader) && !errors.Is(err, errJWTClaims) {
				t.Fatalf("unexpected error: %v", err)
			}
			return
		}
		if !IsPlaceholderJWT(ph) {
			t.Fatalf("IsPlaceholderJWT is false for %q", ph)
		}
		rp, pp := strings.Split(real, "."), strings.Split(ph, ".")
		if len(pp) != 3 || pp[0] != rp[0] || pp[1] != rp[1] || pp[2] == rp[2] {
			t.Fatalf("the placeholder %q does not keep the header and claims of %q", ph, real)
		}
		e1, ok1 := JWTExpiry(real)
		e2, ok2 := JWTExpiry(ph)
		if ok1 != ok2 || !e1.Equal(e2) {
			t.Fatalf("the exp claims differ: %v %v, %v %v", e1, ok1, e2, ok2)
		}
		var c1, c2 map[string]any
		if JWTClaims(real, &c1) != nil || JWTClaims(ph, &c2) != nil || !reflect.DeepEqual(c1, c2) {
			t.Fatal("the claims differ")
		}
	})
}

// tokenErrors are the errors that ParseToken may return. Each one has a
// fixed text.
var tokenErrors = map[error]bool{
	errTokenSize: true, errTokenJSON: true, errTokenProvider: true, errTokenAccess: true,
	errTokenRefresh: true, errTokenID: true, errTokenClientID: true, errTokenScopes: true,
	errTokenOrigin: true, errTokenTime: true, errTokenAccount: true,
}

func FuzzParseToken(f *testing.F) {
	full := sampleToken()
	full.IDToken = "id"
	b, _ := full.Encode()
	f.Add(b)
	f.Add([]byte(`{"sandpit_oauth":1,"provider":"openai","access_token":"x","scopes":[],"account":{"email":""}}`))
	f.Add([]byte(`{"sandpit_oauth":1,"provider":"openai","access_token":"x","sandpit_oauth":1}`))
	f.Add([]byte(`{"sandpit_oauth":1,"provider":"a","access_token":"x","expires_at":"2026-01-01T00:00:00.5+02:00","needs_login":true}`))
	f.Add([]byte(`sk-ant-api03-key`))
	f.Fuzz(func(t *testing.T, value []byte) {
		isTok := IsToken(value)
		tok, err := ParseToken(value)
		if err != nil {
			if !tokenErrors[err] {
				t.Fatalf("unexpected error: %v", err)
			}
			return
		}
		if !isTok {
			t.Fatal("ParseToken passed, but IsToken is false")
		}
		if err := tok.Validate(); err != nil {
			t.Fatalf("Validate after ParseToken: %v", err)
		}
		enc, err := tok.Encode()
		if err != nil {
			t.Fatalf("Encode: %v", err)
		}
		back, err := ParseToken(enc)
		if err != nil {
			t.Fatalf("parse of the encoded token: %v", err)
		}
		if !reflect.DeepEqual(back, tok) {
			t.Fatalf("round trip:\n got %#v\nwant %#v", back, tok)
		}
		// fmt and JSON encoding do not depend on the tokens.
		other := tok
		other.AccessToken, other.RefreshToken, other.IDToken = "other", "other", "other"
		js1, _ := json.Marshal(tok)
		js2, _ := json.Marshal(other)
		if !bytes.Equal(js1, js2) || tok.String() != other.String() {
			t.Fatal("the JSON form or the summary shows a token")
		}
	})
}
