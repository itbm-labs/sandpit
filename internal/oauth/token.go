package oauth

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

// TokenMarker is the key that marks the stored form of a Token. Its value
// is TokenVersion. An API key is never a JSON object, so IsToken can tell
// the two kinds of value apart.
const TokenMarker = "sandpit_oauth"

// TokenVersion is the only version of the stored form of a Token.
const TokenVersion = 1

// Limits of the other fields of a Token.
const (
	maxScopes   = 64
	maxScopeLen = 256
	maxClientID = 256
)

// Token is the OAuth record of one credential service in one secret scope.
// The secret store keeps it as JSON (Encode), next to API keys.
//
// A Token never shows a token when it is formatted or logged: fmt and
// log/slog write the provider, the expiry time, the origin and the
// NeedsLogin flag. JSON encoding writes no token. Use Encode to make the
// stored form.
type Token struct {
	// Provider is the provider name, for example ProviderAnthropic.
	Provider string `json:"provider"`
	// ClientID is the OAuth client ID that got the tokens.
	ClientID string `json:"client_id,omitempty"`
	// AccessToken is the real access token. It is never empty.
	AccessToken string `json:"-"`
	// RefreshToken is the real refresh token, or empty.
	RefreshToken string `json:"-"`
	// IDToken is the real ID token, or empty.
	IDToken string `json:"-"`
	// ExpiresAt is the expiry time of the access token, or zero when it is
	// not known.
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	// RefreshExpiresAt is the expiry time of the refresh token, or zero.
	RefreshExpiresAt time.Time `json:"refresh_expires_at,omitzero"`
	// ObtainedAt is the time of the login.
	ObtainedAt time.Time `json:"obtained_at,omitzero"`
	// RefreshedAt is the time of the last refresh, or zero.
	RefreshedAt time.Time `json:"refreshed_at,omitzero"`
	// Scopes are the scopes that the provider gave.
	Scopes []string `json:"scopes,omitempty"`
	// Account is the account of the login.
	Account Account `json:"account,omitzero"`
	// Origin is OriginHost or OriginSandbox.
	Origin string `json:"origin,omitempty"`
	// NeedsLogin is true when a refresh failed with invalid_grant. The
	// user must log in again.
	NeedsLogin bool `json:"needs_login,omitempty"`
}

// tokenWire is the stored form of a Token.
type tokenWire struct {
	Marker           int       `json:"sandpit_oauth"`
	Provider         string    `json:"provider"`
	ClientID         string    `json:"client_id,omitempty"`
	AccessToken      string    `json:"access_token"`
	RefreshToken     string    `json:"refresh_token,omitempty"`
	IDToken          string    `json:"id_token,omitempty"`
	ExpiresAt        time.Time `json:"expires_at,omitzero"`
	RefreshExpiresAt time.Time `json:"refresh_expires_at,omitzero"`
	ObtainedAt       time.Time `json:"obtained_at,omitzero"`
	RefreshedAt      time.Time `json:"refreshed_at,omitzero"`
	Scopes           []string  `json:"scopes,omitempty"`
	Account          Account   `json:"account,omitzero"`
	Origin           string    `json:"origin,omitempty"`
	NeedsLogin       bool      `json:"needs_login,omitempty"`
}

// The errors of ParseToken and Encode. Each one has a fixed text, so that
// an error never quotes a token.
var (
	errTokenSize     = errors.New("the OAuth record is larger than " + strconv.Itoa(secrets.MaxValueSize>>10) + " KiB")
	errTokenJSON     = errors.New(`the OAuth record is not a JSON object with "` + TokenMarker + `": 1`)
	errTokenProvider = errors.New("the OAuth record has no valid provider name")
	errTokenAccess   = errors.New("the OAuth record has no valid access token: it must be 1 to " + strconv.Itoa(MaxAccessToken) + " visible ASCII characters")
	errTokenRefresh  = errors.New("the refresh token of the OAuth record must be at most " + strconv.Itoa(MaxRefreshToken) + " visible ASCII characters")
	errTokenID       = errors.New("the ID token of the OAuth record must be at most " + strconv.Itoa(MaxIDToken) + " visible ASCII characters")
	errTokenClientID = errors.New("the client ID of the OAuth record must be at most " + strconv.Itoa(maxClientID) + " visible ASCII characters")
	errTokenScopes   = errors.New("the OAuth record must have at most " + strconv.Itoa(maxScopes) + " scopes of 1 to " + strconv.Itoa(maxScopeLen) + " visible ASCII characters")
	errTokenOrigin   = errors.New("the origin of the OAuth record must be host or sandbox")
	errTokenTime     = errors.New("a time of the OAuth record is not a valid RFC 3339 time")
	errTokenAccount  = errors.New("the account of the OAuth record is not valid")
)

// IsToken tells if a secret value is the stored form of a Token: a JSON
// object with the key TokenMarker and the value TokenVersion. It does not
// check the other fields; ParseToken does.
func IsToken(value []byte) bool {
	if len(value) > secrets.MaxValueSize {
		return false
	}
	value = bytes.TrimSpace(value)
	if len(value) == 0 || value[0] != '{' {
		return false
	}
	o, err := readObject(value)
	if err != nil {
		return false
	}
	return markerOK(o.values[TokenMarker])
}

// markerOK tells if raw is the number TokenVersion.
func markerOK(raw json.RawMessage) bool {
	return jsonKind(raw) == 'n' && string(bytes.TrimSpace(raw)) == strconv.Itoa(TokenVersion)
}

// ParseToken reads the stored form of a Token. The value can have at most
// secrets.MaxValueSize bytes. It must be a JSON object with no duplicate
// keys, the marker, a provider name and an access token. The parser
// ignores fields that it does not know, so that a newer daemon can add
// fields. The text of an error never quotes the value.
func ParseToken(value []byte) (Token, error) {
	if len(value) > secrets.MaxValueSize {
		return Token{}, errTokenSize
	}
	value = bytes.TrimSpace(value)
	if len(value) == 0 || value[0] != '{' {
		return Token{}, errTokenJSON
	}
	o, err := readObject(value)
	if err != nil || !markerOK(o.values[TokenMarker]) {
		return Token{}, errTokenJSON
	}
	var t Token
	strField := func(k string, bad error) (string, error) {
		raw, ok := o.values[k]
		if !ok || jsonKind(raw) == '0' {
			return "", nil
		}
		if jsonKind(raw) != 's' {
			return "", bad
		}
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return "", bad
		}
		return s, nil
	}
	timeField := func(k string) (time.Time, error) {
		s, err := strField(k, errTokenTime)
		if err != nil || s == "" {
			return time.Time{}, err
		}
		v, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return time.Time{}, errTokenTime
		}
		return v.UTC(), nil
	}
	fields := []struct {
		key string
		dst *string
		bad error
	}{
		{"provider", &t.Provider, errTokenProvider},
		{"client_id", &t.ClientID, errTokenClientID},
		{"access_token", &t.AccessToken, errTokenAccess},
		{"refresh_token", &t.RefreshToken, errTokenRefresh},
		{"id_token", &t.IDToken, errTokenID},
		{"origin", &t.Origin, errTokenOrigin},
	}
	for _, f := range fields {
		if *f.dst, err = strField(f.key, f.bad); err != nil {
			return Token{}, err
		}
	}
	times := []struct {
		key string
		dst *time.Time
	}{
		{"expires_at", &t.ExpiresAt},
		{"refresh_expires_at", &t.RefreshExpiresAt},
		{"obtained_at", &t.ObtainedAt},
		{"refreshed_at", &t.RefreshedAt},
	}
	for _, f := range times {
		if *f.dst, err = timeField(f.key); err != nil {
			return Token{}, err
		}
	}
	if raw, ok := o.values["scopes"]; ok && jsonKind(raw) != '0' {
		if jsonKind(raw) != 'a' || json.Unmarshal(raw, &t.Scopes) != nil {
			return Token{}, errTokenScopes
		}
		if len(t.Scopes) == 0 {
			t.Scopes = nil
		}
	}
	if raw, ok := o.values["account"]; ok && jsonKind(raw) != '0' {
		a, err := parseAccount(raw)
		if err != nil {
			return Token{}, err
		}
		t.Account = a
	}
	if raw, ok := o.values["needs_login"]; ok && jsonKind(raw) != '0' {
		if jsonKind(raw) != 'b' || json.Unmarshal(raw, &t.NeedsLogin) != nil {
			return Token{}, errTokenJSON
		}
	}
	if err := t.Validate(); err != nil {
		return Token{}, err
	}
	return t, nil
}

// parseAccount reads the account object of a stored Token. Fields that it
// does not know are ignored. Each value is cleaned for display.
func parseAccount(raw json.RawMessage) (Account, error) {
	o, err := readObject(raw)
	if err != nil {
		return Account{}, errTokenAccount
	}
	var a Account
	for k, dst := range map[string]*string{
		"email": &a.Email, "id": &a.ID, "org_id": &a.OrgID,
		"org_name": &a.OrgName, "plan": &a.Plan, "tier": &a.Tier,
	} {
		v, ok := o.values[k]
		if !ok || jsonKind(v) == '0' {
			continue
		}
		if jsonKind(v) != 's' || json.Unmarshal(v, dst) != nil || len(*dst) > maxAccountField {
			return Account{}, errTokenAccount
		}
	}
	return a.clean(), nil
}

// Validate checks the fields of t: a provider name, an access token, the
// size and the characters of each token, the scopes and the origin. The
// text of an error never quotes a token.
func (t Token) Validate() error {
	if !validProviderName(t.Provider) {
		return errTokenProvider
	}
	if len(t.ClientID) > maxClientID || !visibleASCII(t.ClientID) {
		return errTokenClientID
	}
	if t.AccessToken == "" || len(t.AccessToken) > MaxAccessToken || !visibleASCII(t.AccessToken) {
		return errTokenAccess
	}
	if len(t.RefreshToken) > MaxRefreshToken || !visibleASCII(t.RefreshToken) {
		return errTokenRefresh
	}
	if len(t.IDToken) > MaxIDToken || !visibleASCII(t.IDToken) {
		return errTokenID
	}
	if len(t.Scopes) > maxScopes {
		return errTokenScopes
	}
	for _, s := range t.Scopes {
		if s == "" || len(s) > maxScopeLen || !visibleASCII(s) {
			return errTokenScopes
		}
	}
	switch t.Origin {
	case "", OriginHost, OriginSandbox:
	default:
		return errTokenOrigin
	}
	for _, v := range []time.Time{t.ExpiresAt, t.RefreshExpiresAt, t.ObtainedAt, t.RefreshedAt} {
		if !v.IsZero() && (v.Year() < 1 || v.Year() > 9999) {
			return errTokenTime
		}
	}
	if a := t.Account; a != a.clean() {
		return errTokenAccount
	}
	return nil
}

// Encode returns the stored form of t, as ParseToken reads it. It refuses a
// Token that Validate refuses, and a stored form over
// secrets.MaxValueSize bytes. The text of an error never quotes a token.
func (t Token) Encode() ([]byte, error) {
	if err := t.Validate(); err != nil {
		return nil, err
	}
	w := tokenWire{
		Marker:           TokenVersion,
		Provider:         t.Provider,
		ClientID:         t.ClientID,
		AccessToken:      t.AccessToken,
		RefreshToken:     t.RefreshToken,
		IDToken:          t.IDToken,
		ExpiresAt:        t.ExpiresAt.UTC(),
		RefreshExpiresAt: t.RefreshExpiresAt.UTC(),
		ObtainedAt:       t.ObtainedAt.UTC(),
		RefreshedAt:      t.RefreshedAt.UTC(),
		Scopes:           t.Scopes,
		Account:          t.Account,
		Origin:           t.Origin,
		NeedsLogin:       t.NeedsLogin,
	}
	b, err := json.Marshal(w)
	if err != nil {
		// The fields are valid strings and times, so this does not occur.
		return nil, errTokenJSON
	}
	if len(b) > secrets.MaxValueSize {
		return nil, errTokenSize
	}
	return b, nil
}

// Expired tells if the access token has an expiry time that is not after
// now.
func (t Token) Expired(now time.Time) bool {
	return !t.ExpiresAt.IsZero() && !now.Before(t.ExpiresAt)
}

// ExpiresWithin tells if the access token expires within d from now. A
// Token with no expiry time never expires.
func (t Token) ExpiresWithin(now time.Time, d time.Duration) bool {
	return !t.ExpiresAt.IsZero() && t.ExpiresAt.Sub(now) < d
}

// String returns a summary with no token.
func (t Token) String() string {
	exp := "unknown"
	if !t.ExpiresAt.IsZero() {
		exp = t.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return "oauth.Token{provider=" + cleanText(t.Provider, 64) + " expires_at=" + exp +
		" origin=" + cleanText(t.Origin, 16) + " needs_login=" + strconv.FormatBool(t.NeedsLogin) + "}"
}

// GoString returns the same text as String.
func (t Token) GoString() string { return t.String() }

// Format writes the summary of String for each verb, so that no fmt verb
// shows a token.
func (t Token) Format(f fmt.State, verb rune) { _, _ = io.WriteString(f, t.String()) }

// LogValue makes log/slog write the summary with no token.
func (t Token) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("provider", cleanText(t.Provider, 64)),
		slog.Time("expires_at", t.ExpiresAt),
		slog.String("origin", cleanText(t.Origin, 16)),
		slog.Bool("needs_login", t.NeedsLogin),
	)
}

// ErrProviderRefused is returned by TokenFromResponse and Refreshed for an
// error answer. The wrapped text adds the error code of the provider,
// cleaned, but never the description.
var ErrProviderRefused = errors.New("the OAuth provider refused the request")

// providerError returns ErrProviderRefused with the cleaned error code of r.
func providerError(r TokenResponse) error {
	code := r.Error
	if !visibleASCII(code) || len(code) > 64 {
		code = "unknown error"
	}
	return fmt.Errorf("%w: %s", ErrProviderRefused, code)
}

// TokenFromResponse makes the record of a new login from the token
// response of a code exchange. now is the time of the answer.
//
//   - ExpiresAt is now plus expires_in. With no expires_in, it is the exp
//     claim of a JWT access token, else zero.
//   - Scopes come from the scope value.
//   - Account comes from the answer (anthropic), and the empty fields from
//     the claims of the ID token (openai).
//
// The caller sets Origin. An error answer gives ErrProviderRefused.
func TokenFromResponse(p Provider, r TokenResponse, now time.Time) (Token, error) {
	if r.IsError() {
		return Token{}, providerError(r)
	}
	t := Token{
		Provider:     p.Name,
		ClientID:     p.ClientID,
		AccessToken:  r.AccessToken,
		RefreshToken: r.RefreshToken,
		IDToken:      r.IDToken,
		ObtainedAt:   now.UTC(),
		Scopes:       strings.Fields(r.Scope),
		Account:      mergeAccount(r.Account, AccountFromIDToken(r.IDToken)),
	}
	t.ExpiresAt = expiry(r, now)
	if r.RefreshTokenExpiresIn > 0 {
		t.RefreshExpiresAt = now.Add(time.Duration(r.RefreshTokenExpiresIn) * time.Second).UTC()
	}
	if len(t.Scopes) == 0 {
		t.Scopes = nil
	}
	if err := t.Validate(); err != nil {
		return Token{}, err
	}
	return t, nil
}

// Refreshed returns t with the values of the token response of a refresh.
// now is the time of the answer. A refresh answer that has no refresh
// token keeps the old one, and the same is true for the ID token and the
// scopes. NeedsLogin becomes false. An error answer gives
// ErrProviderRefused, and t does not change.
func (t Token) Refreshed(r TokenResponse, now time.Time) (Token, error) {
	if r.IsError() {
		return Token{}, providerError(r)
	}
	n := t
	n.Scopes = append([]string(nil), t.Scopes...)
	n.AccessToken = r.AccessToken
	if r.RefreshToken != "" {
		n.RefreshToken = r.RefreshToken
	}
	if r.IDToken != "" {
		n.IDToken = r.IDToken
	}
	n.ExpiresAt = expiry(r, now)
	if r.RefreshTokenExpiresIn > 0 {
		n.RefreshExpiresAt = now.Add(time.Duration(r.RefreshTokenExpiresIn) * time.Second).UTC()
	}
	if s := strings.Fields(r.Scope); len(s) > 0 {
		n.Scopes = s
	}
	n.Account = mergeAccount(mergeAccount(r.Account, AccountFromIDToken(r.IDToken)), t.Account)
	n.RefreshedAt = now.UTC()
	n.NeedsLogin = false
	if err := n.Validate(); err != nil {
		return Token{}, err
	}
	return n, nil
}

// expiry returns the expiry time of the access token of a token response.
func expiry(r TokenResponse, now time.Time) time.Time {
	if r.ExpiresIn > 0 {
		return now.Add(time.Duration(r.ExpiresIn) * time.Second).UTC()
	}
	if exp, ok := JWTExpiry(r.AccessToken); ok {
		return exp
	}
	return time.Time{}
}

// mergeAccount returns a with each empty field set from b.
func mergeAccount(a, b Account) Account {
	set := func(dst *string, v string) {
		if *dst == "" {
			*dst = v
		}
	}
	set(&a.Email, b.Email)
	set(&a.ID, b.ID)
	set(&a.OrgID, b.OrgID)
	set(&a.OrgName, b.OrgName)
	set(&a.Plan, b.Plan)
	set(&a.Tier, b.Tier)
	return a
}
