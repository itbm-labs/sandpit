package oauth

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"mime"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Limits of the token endpoint messages.
const (
	// MaxTokenRequest is the largest token request body that
	// ParseTokenRequest reads.
	MaxTokenRequest = 64 << 10
	// MaxTokenResponse is the largest token response body that
	// ParseTokenResponse reads.
	MaxTokenResponse = 1 << 20
	// MaxAccessToken and MaxIDToken are the largest access and ID tokens.
	MaxAccessToken = 16 << 10
	MaxIDToken     = 16 << 10
	// MaxRefreshToken is the largest refresh token.
	MaxRefreshToken = 4 << 10

	// maxParams is the largest number of parameters of a token request.
	maxParams = 64
	// maxParamName is the longest name of a parameter.
	maxParamName = 256
	// maxParamValue is the largest value of a parameter that has no own
	// limit.
	maxParamValue = 4 << 10
	// maxClientSecret is the largest client secret.
	maxClientSecret = 256
	// maxExpiresIn is the largest lifetime in seconds that the parsers
	// accept: 10 years.
	maxExpiresIn = 10 * 366 * 24 * 3600
	// maxErrorText is the length of the error and error_description
	// values that the parsers keep.
	maxErrorText = 200
)

// Grant types of a token request.
const (
	GrantAuthorizationCode = "authorization_code"
	GrantRefreshToken      = "refresh_token"
	// GrantTokenExchange is the grant of RFC 8693. Codex uses it to get
	// an API key for an ID token. The gateway refuses it.
	GrantTokenExchange = "urn:ietf:params:oauth:grant-type:token-exchange"
)

// Content types of a token request.
const (
	ContentTypeJSON = "application/json"
	ContentTypeForm = "application/x-www-form-urlencoded"
)

// The errors of the parsers. Each one has a fixed text, and a wrapped
// error adds only the name of a field, so that an error never quotes a
// token, a code or a value from the guest.
var (
	// ErrTooLarge is returned for a message over its size limit.
	ErrTooLarge = errors.New("the OAuth message is too large")
	// ErrContentType is returned for a token request that is not JSON or
	// a URL-encoded form.
	ErrContentType = errors.New("the OAuth token request must have the content type application/json or application/x-www-form-urlencoded")
	// ErrSyntax is returned for a message that is not a valid JSON object
	// or form, or that has bad UTF-8.
	ErrSyntax = errors.New("the OAuth message is not a valid JSON object or form")
	// ErrDuplicateKey is returned for a message that has a key two times.
	// A server can read such a message in another way than Sandpit.
	ErrDuplicateKey = errors.New("the OAuth message has a key more than one time")
	// ErrInvalidValue is returned for a field with a bad type, size or
	// character. The wrapped error names the field.
	ErrInvalidValue = errors.New("the OAuth message has a field that is not valid")
)

// invalidField returns ErrInvalidValue for the field name. name is always
// a constant of this package, never data from a message.
func invalidField(name string) error {
	return fmt.Errorf("%w: %s", ErrInvalidValue, name)
}

// object is a JSON object with its keys in order.
type object struct {
	keys   []string
	values map[string]json.RawMessage
}

// readObject reads a JSON object. It refuses bad UTF-8, a key that comes
// two times and data after the object. The values stay raw.
func readObject(b []byte) (object, error) {
	if !utf8.Valid(b) {
		return object{}, ErrSyntax
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return object{}, ErrSyntax
	}
	o := object{values: make(map[string]json.RawMessage)}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return object{}, ErrSyntax
		}
		key, ok := t.(string)
		if !ok {
			return object{}, ErrSyntax
		}
		if _, dup := o.values[key]; dup {
			return object{}, ErrDuplicateKey
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return object{}, ErrSyntax
		}
		o.keys = append(o.keys, key)
		o.values[key] = raw
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return object{}, ErrSyntax
	}
	if _, err := dec.Token(); err != io.EOF {
		return object{}, ErrSyntax
	}
	return o, nil
}

// jsonKind returns the kind of a raw JSON value: 's' string, 'n' number,
// 'b' true or false, '0' null, 'o' object, 'a' array.
func jsonKind(raw json.RawMessage) byte {
	raw = bytes.TrimLeft(raw, " \t\r\n")
	if len(raw) == 0 {
		return 0
	}
	switch c := raw[0]; {
	case c == '"':
		return 's'
	case c == '{':
		return 'o'
	case c == '[':
		return 'a'
	case c == 't' || c == 'f':
		return 'b'
	case c == 'n':
		return '0'
	default:
		return 'n'
	}
}

// scalarText returns the text of a JSON string, number or boolean. ok is
// false for null, an object or an array.
func scalarText(raw json.RawMessage) (s string, ok bool) {
	switch jsonKind(raw) {
	case 's':
		if json.Unmarshal(raw, &s) != nil {
			return "", false
		}
		return s, true
	case 'n', 'b':
		return string(bytes.TrimSpace(raw)), true
	}
	return "", false
}

// TokenRequest is a request to a token endpoint, as a guest or the host
// sends it. The typed fields have the values of the standard parameters.
// Params has each parameter with a string, number or boolean value, by
// name, also the standard ones.
//
// A TokenRequest holds codes and tokens. fmt, log/slog and JSON encoding
// write only the encoding, the grant type and the client ID.
type TokenRequest struct {
	// Encoding is EncodingJSON or EncodingForm.
	Encoding string `json:"encoding"`
	// GrantType is the grant_type parameter, for example
	// GrantAuthorizationCode.
	GrantType string `json:"grant_type"`
	// ClientID is the client_id parameter.
	ClientID string `json:"client_id,omitempty"`
	// ClientSecret is the client_secret parameter. Only an installed
	// application with a public client secret sends it (see
	// Provider.ClientSecret).
	ClientSecret string `json:"-"`
	// Code, RedirectURI, CodeVerifier and State are the parameters of a
	// code exchange. Claude Code also sends the state value.
	Code         string `json:"-"`
	RedirectURI  string `json:"-"`
	CodeVerifier string `json:"-"`
	State        string `json:"-"`
	// RefreshToken is the refresh_token parameter of a refresh.
	RefreshToken string `json:"-"`
	// Scope is the scope parameter: scopes with a space between them.
	Scope string `json:"-"`
	// ExpiresIn is the expires_in parameter in seconds, or zero. Claude
	// Code can ask for a lifetime.
	ExpiresIn int64 `json:"-"`
	// Resource is the resource parameter (RFC 8707).
	Resource string `json:"-"`
	// SubjectToken, SubjectTokenType and RequestedToken are the
	// parameters of a token exchange (GrantTokenExchange).
	SubjectToken     string `json:"-"`
	SubjectTokenType string `json:"-"`
	RequestedToken   string `json:"-"`
	// Params has each parameter with a scalar value, by name.
	Params map[string]string `json:"-"`
}

// String returns a summary with no code and no token.
func (r TokenRequest) String() string {
	return "oauth.TokenRequest{encoding=" + r.Encoding + " grant_type=" + cleanText(r.GrantType, 64) +
		" client_id=" + cleanText(r.ClientID, 64) + "}"
}

// GoString returns the same text as String.
func (r TokenRequest) GoString() string { return r.String() }

// Format writes the summary of String for each verb.
func (r TokenRequest) Format(f fmt.State, verb rune) { _, _ = io.WriteString(f, r.String()) }

// LogValue makes log/slog write the summary with no code and no token.
func (r TokenRequest) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("encoding", r.Encoding),
		slog.String("grant_type", cleanText(r.GrantType, 64)),
		slog.String("client_id", cleanText(r.ClientID, 64)),
	)
}

// The limits and the character rules of the standard parameters of a token
// request. visible: only the characters 0x21 to 0x7e. text: no control
// character.
var requestFields = map[string]struct {
	max     int
	visible bool
}{
	"grant_type":         {256, true},
	"client_id":          {256, true},
	"client_secret":      {maxClientSecret, true},
	"code":               {4096, true},
	"redirect_uri":       {2048, true},
	"code_verifier":      {MaxVerifierLen, true},
	"state":              {1024, true},
	"refresh_token":      {MaxRefreshToken, true},
	"scope":              {4096, false},
	"expires_in":         {20, true},
	"resource":           {2048, true},
	"subject_token":      {MaxIDToken, true},
	"subject_token_type": {256, true},
	"requested_token":    {256, true},
}

// ParseTokenRequest reads the body of a token request. contentType is the
// Content-Type header. The body can be a JSON object or a URL-encoded form,
// with at most MaxTokenRequest bytes and 64 parameters. The parser refuses
// a key that comes two times, bad UTF-8, control characters, parameter
// names over 256 bytes, and standard parameters with a bad type or size.
// grant_type must be set. In a JSON body, a null value counts as no value,
// and the parser keeps no object or array value in Params.
//
// The text of an error never quotes the body.
func ParseTokenRequest(contentType string, body []byte) (TokenRequest, error) {
	if len(body) > MaxTokenRequest {
		return TokenRequest{}, ErrTooLarge
	}
	mt, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return TokenRequest{}, ErrContentType
	}
	var r TokenRequest
	switch mt {
	case ContentTypeJSON:
		r.Encoding = EncodingJSON
		r.Params, err = jsonParams(body)
	case ContentTypeForm:
		r.Encoding = EncodingForm
		r.Params, err = formParams(body)
	default:
		return TokenRequest{}, ErrContentType
	}
	if err != nil {
		return TokenRequest{}, err
	}
	for name, v := range r.Params {
		if name == "" || len(name) > maxParamName || !cleanValue(name) || !cleanValue(v) {
			return TokenRequest{}, invalidField("a parameter")
		}
		if rule, ok := requestFields[name]; ok {
			if len(v) > rule.max || (rule.visible && !visibleASCII(v)) {
				return TokenRequest{}, invalidField(name)
			}
		} else if len(v) > maxParamValue {
			return TokenRequest{}, invalidField("a parameter")
		}
	}
	p := r.Params
	r.GrantType = p["grant_type"]
	r.ClientID = p["client_id"]
	r.ClientSecret = p["client_secret"]
	r.Code = p["code"]
	r.RedirectURI = p["redirect_uri"]
	r.CodeVerifier = p["code_verifier"]
	r.State = p["state"]
	r.RefreshToken = p["refresh_token"]
	r.Scope = p["scope"]
	r.Resource = p["resource"]
	r.SubjectToken = p["subject_token"]
	r.SubjectTokenType = p["subject_token_type"]
	r.RequestedToken = p["requested_token"]
	if r.GrantType == "" {
		return TokenRequest{}, invalidField("grant_type")
	}
	if r.CodeVerifier != "" && !ValidVerifier(r.CodeVerifier) {
		return TokenRequest{}, invalidField("code_verifier")
	}
	if v, ok := p["expires_in"]; ok {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 || n > maxExpiresIn {
			return TokenRequest{}, invalidField("expires_in")
		}
		r.ExpiresIn = n
	}
	return r, nil
}

// jsonParams reads the parameters of a JSON token request.
func jsonParams(body []byte) (map[string]string, error) {
	o, err := readObject(body)
	if err != nil {
		return nil, err
	}
	if len(o.keys) > maxParams {
		return nil, ErrTooLarge
	}
	out := make(map[string]string, len(o.keys))
	for _, k := range o.keys {
		raw := o.values[k]
		kind := jsonKind(raw)
		if _, std := requestFields[k]; std && kind != 's' && kind != '0' && !(k == "expires_in" && kind == 'n') {
			return nil, invalidField(k)
		}
		if s, ok := scalarText(raw); ok {
			out[k] = s
		}
	}
	return out, nil
}

// formParams reads the parameters of a URL-encoded token request.
func formParams(body []byte) (map[string]string, error) {
	if !utf8.Valid(body) {
		return nil, ErrSyntax
	}
	vals, err := url.ParseQuery(string(body))
	if err != nil {
		return nil, ErrSyntax
	}
	if len(vals) > maxParams {
		return nil, ErrTooLarge
	}
	out := make(map[string]string, len(vals))
	for k, v := range vals {
		if k == "" || !utf8.ValidString(k) {
			return nil, ErrSyntax
		}
		if len(v) != 1 {
			return nil, ErrDuplicateKey
		}
		if !utf8.ValidString(v[0]) {
			return nil, ErrSyntax
		}
		out[k] = v[0]
	}
	return out, nil
}

// cleanValue tells if s is valid UTF-8 with no control character and no
// bidi control.
func cleanValue(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == ' ' || r == ' ' || unicode.Is(unicode.Bidi_Control, r) {
			return false
		}
	}
	return true
}

// Encode writes the standard parameters of r that are not empty in the
// encoding of r (EncodingJSON when it is empty). It writes no other
// parameter of Params. It returns the Content-Type header and the body.
func (r TokenRequest) Encode() (contentType string, body []byte, err error) {
	pairs := [][2]string{
		{"grant_type", r.GrantType},
		{"client_id", r.ClientID},
		{"client_secret", r.ClientSecret},
		{"code", r.Code},
		{"redirect_uri", r.RedirectURI},
		{"code_verifier", r.CodeVerifier},
		{"state", r.State},
		{"refresh_token", r.RefreshToken},
		{"scope", r.Scope},
		{"resource", r.Resource},
		{"subject_token", r.SubjectToken},
		{"subject_token_type", r.SubjectTokenType},
		{"requested_token", r.RequestedToken},
	}
	if r.GrantType == "" {
		return "", nil, invalidField("grant_type")
	}
	if r.ExpiresIn < 0 || r.ExpiresIn > maxExpiresIn {
		return "", nil, invalidField("expires_in")
	}
	switch r.Encoding {
	case EncodingForm:
		v := url.Values{}
		for _, p := range pairs {
			if p[1] != "" {
				v.Set(p[0], p[1])
			}
		}
		if r.ExpiresIn > 0 {
			v.Set("expires_in", strconv.FormatInt(r.ExpiresIn, 10))
		}
		return ContentTypeForm, []byte(v.Encode()), nil
	case EncodingJSON, "":
		var b bytes.Buffer
		b.WriteByte('{')
		first := true
		write := func(k string, v []byte) {
			if !first {
				b.WriteByte(',')
			}
			first = false
			kb, _ := json.Marshal(k)
			b.Write(kb)
			b.WriteByte(':')
			b.Write(v)
		}
		for _, p := range pairs {
			if p[1] != "" {
				vb, _ := json.Marshal(p[1])
				write(p[0], vb)
			}
		}
		if r.ExpiresIn > 0 {
			write("expires_in", []byte(strconv.FormatInt(r.ExpiresIn, 10)))
		}
		b.WriteByte('}')
		return ContentTypeJSON, b.Bytes(), nil
	}
	return "", nil, errors.New("unknown OAuth token request encoding: use json or form")
}

// TokenResponse is the answer of a token endpoint. The typed fields have
// the standard values. Account has the account of an anthropic answer
// (the account and organization objects). Extra has the other top-level
// fields as raw JSON, also account and organization, so that
// RenderTokenResponse can give them to the guest.
//
// A TokenResponse holds tokens. fmt, log/slog and JSON encoding write only
// the token type, the lifetime and the error.
type TokenResponse struct {
	AccessToken  string `json:"-"`
	RefreshToken string `json:"-"`
	IDToken      string `json:"-"`
	// TokenType is the token_type value, for example "Bearer".
	TokenType string `json:"token_type,omitempty"`
	// ExpiresIn is the lifetime of the access token in seconds, or zero
	// when the answer has none.
	ExpiresIn int64 `json:"expires_in,omitempty"`
	// RefreshTokenExpiresIn is the lifetime of the refresh token in
	// seconds, or zero.
	RefreshTokenExpiresIn int64 `json:"refresh_token_expires_in,omitempty"`
	// Scope is the scope value: scopes with a space between them.
	Scope string `json:"-"`
	// Account is the account of the login, when the answer has one.
	Account Account `json:"-"`
	// Error and ErrorDescription are the error and error_description
	// values of an error answer, cleaned and cut to 200 bytes. They come
	// from the provider: before you log them, remove the values that you
	// know are secret.
	Error            string `json:"error,omitempty"`
	ErrorDescription string `json:"error_description,omitempty"`
	// Extra has the other top-level fields as raw JSON.
	Extra map[string]json.RawMessage `json:"-"`
}

// String returns a summary with no token.
func (r TokenResponse) String() string {
	return fmt.Sprintf("oauth.TokenResponse{token_type=%s expires_in=%d error=%s}",
		cleanText(r.TokenType, 64), r.ExpiresIn, r.Error)
}

// GoString returns the same text as String.
func (r TokenResponse) GoString() string { return r.String() }

// Format writes the summary of String for each verb.
func (r TokenResponse) Format(f fmt.State, verb rune) { _, _ = io.WriteString(f, r.String()) }

// LogValue makes log/slog write the summary with no token.
func (r TokenResponse) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("token_type", cleanText(r.TokenType, 64)),
		slog.Int64("expires_in", r.ExpiresIn),
		slog.String("error", r.Error),
	)
}

// IsError tells if the answer is an error answer.
func (r TokenResponse) IsError() bool { return r.Error != "" }

// ParseTokenResponse reads the body of a token response: a JSON object with
// at most MaxTokenResponse bytes and no duplicate keys. The tokens must be
// visible ASCII within MaxAccessToken, MaxRefreshToken and MaxIDToken.
// expires_in can be a number or a string of digits. A null value counts as
// no value. The parser does not require an access token: an error answer
// has none.
//
// The text of an error never quotes the body.
func ParseTokenResponse(body []byte) (TokenResponse, error) {
	if len(body) > MaxTokenResponse {
		return TokenResponse{}, ErrTooLarge
	}
	o, err := readObject(body)
	if err != nil {
		return TokenResponse{}, err
	}
	var r TokenResponse
	str := func(k string, max int, visible bool) (string, error) {
		raw := o.values[k]
		switch jsonKind(raw) {
		case 0, '0':
			return "", nil
		case 's':
		default:
			return "", invalidField(k)
		}
		var s string
		if json.Unmarshal(raw, &s) != nil || len(s) > max || (visible && !visibleASCII(s)) || (!visible && !cleanValue(s)) {
			return "", invalidField(k)
		}
		return s, nil
	}
	for _, k := range o.keys {
		raw := o.values[k]
		switch k {
		case "access_token":
			r.AccessToken, err = str(k, MaxAccessToken, true)
		case "refresh_token":
			r.RefreshToken, err = str(k, MaxRefreshToken, true)
		case "id_token":
			r.IDToken, err = str(k, MaxIDToken, true)
		case "token_type":
			r.TokenType, err = str(k, 64, true)
		case "scope":
			r.Scope, err = str(k, maxParamValue, false)
		case "expires_in":
			r.ExpiresIn, err = lifetime(k, raw)
		case "refresh_token_expires_in":
			r.RefreshTokenExpiresIn, err = lifetime(k, raw)
		case "error":
			r.Error = errorText(raw)
		case "error_description":
			r.ErrorDescription = errorText(raw)
		default:
			if r.Extra == nil {
				r.Extra = make(map[string]json.RawMessage)
			}
			r.Extra[k] = raw
		}
		if err != nil {
			return TokenResponse{}, err
		}
	}
	r.Account = responseAccount(o)
	return r, nil
}

// lifetime reads a lifetime in seconds: a non-negative number or a string
// of digits, at most 10 years. A fraction is cut off.
func lifetime(name string, raw json.RawMessage) (int64, error) {
	var f float64
	switch jsonKind(raw) {
	case 0, '0':
		return 0, nil
	case 'n':
		if json.Unmarshal(raw, &f) != nil {
			return 0, invalidField(name)
		}
	case 's':
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return 0, invalidField(name)
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return 0, invalidField(name)
		}
		f = float64(n)
	default:
		return 0, invalidField(name)
	}
	if math.IsNaN(f) || f < 0 || f > maxExpiresIn {
		return 0, invalidField(name)
	}
	return int64(f), nil
}

// errorText returns the cleaned text of a JSON string, cut to maxErrorText
// bytes, or "" for another value.
func errorText(raw json.RawMessage) string {
	return cleanText(jsonText(raw), maxErrorText)
}

// responseAccount reads the account and organization objects of an
// anthropic token response: {"account": {"uuid", "email_address"},
// "organization": {"uuid", "name"}}.
func responseAccount(o object) Account {
	var a Account
	if acc, err := readObject(o.values["account"]); err == nil {
		a.ID = jsonText(acc.values["uuid"])
		a.Email = jsonText(acc.values["email_address"])
	}
	if org, err := readObject(o.values["organization"]); err == nil {
		a.OrgID = jsonText(org.values["uuid"])
		a.OrgName = jsonText(org.values["name"])
	}
	return a.clean()
}

// RenderTokenResponse makes the token response for a guest: the
// placeholders of t in the place of the real tokens of extra, the token
// type, the lifetime, the scope, the lifetime of the refresh token, and the
// fields of extra.Extra that are safe.
//
// expires_in is extra.ExpiresIn when it is set (the guest gets the same
// lifetime as the real token). Else it is the time from now until
// t.ExpiresAt, rounded up. scope is extra.Scope, else the scopes of t.
//
// A field of extra.Extra is not given to the guest when its name has
// "token", "secret", "key", "password" or "credential" in it, or when a
// string in its value has a real token of extra in it. A member of a nested
// object with such a name is removed from the value. p is the provider of
// the tokens.
func RenderTokenResponse(p Provider, t GuestTokens, extra TokenResponse) []byte {
	return renderTokenResponse(p, t, extra, time.Now())
}

func renderTokenResponse(_ Provider, t GuestTokens, extra TokenResponse, now time.Time) []byte {
	var b bytes.Buffer
	b.WriteByte('{')
	first := true
	write := func(k string, v any) {
		vb, err := json.Marshal(v)
		if err != nil {
			return
		}
		if !first {
			b.WriteByte(',')
		}
		first = false
		kb, _ := json.Marshal(k)
		b.Write(kb)
		b.WriteByte(':')
		b.Write(vb)
	}
	write("access_token", t.Access)
	tokenType := extra.TokenType
	if tokenType == "" || !visibleASCII(tokenType) {
		tokenType = "Bearer"
	}
	write("token_type", tokenType)
	switch {
	case extra.ExpiresIn > 0:
		write("expires_in", extra.ExpiresIn)
	case !t.ExpiresAt.IsZero():
		left := t.ExpiresAt.Sub(now)
		secs := int64(0)
		if left > 0 {
			secs = int64((left + time.Second - 1) / time.Second)
		}
		write("expires_in", secs)
	}
	if t.Refresh != "" {
		write("refresh_token", t.Refresh)
	}
	if t.ID != "" {
		write("id_token", t.ID)
	}
	scope := extra.Scope
	if scope == "" {
		scope = strings.Join(t.Scopes, " ")
	}
	if scope != "" {
		write("scope", scope)
	}
	if extra.RefreshTokenExpiresIn > 0 {
		write("refresh_token_expires_in", extra.RefreshTokenExpiresIn)
	}
	real := []string{extra.AccessToken, extra.RefreshToken, extra.IDToken}
	keys := make([]string, 0, len(extra.Extra))
	for k := range extra.Extra {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if sensitiveKey(k) {
			continue
		}
		if v, ok := guestValue(extra.Extra[k], real); ok {
			write(k, v)
		}
	}
	b.WriteByte('}')
	return b.Bytes()
}

// guestValue returns the value of an extra field for the guest. A member of
// a nested object whose name is sensitive (sensitiveKey) is removed. ok is
// false when the value has one of the secrets in it (hasSecret). A value
// with no sensitive member stays as it is.
func guestValue(raw json.RawMessage, secrets []string) (json.RawMessage, bool) {
	if hasSecret(raw, secrets) {
		return nil, false
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		return nil, false
	}
	var scrub func(v any) bool
	scrub = func(v any) (changed bool) {
		switch x := v.(type) {
		case map[string]any:
			for k, e := range x {
				if sensitiveKey(k) {
					delete(x, k)
					changed = true
				} else if scrub(e) {
					changed = true
				}
			}
		case []any:
			for _, e := range x {
				if scrub(e) {
					changed = true
				}
			}
		}
		return changed
	}
	if !scrub(v) {
		return raw, true
	}
	out, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	return out, true
}

// sensitiveKey tells if the name of a field tells that it can hold a
// credential.
func sensitiveKey(k string) bool {
	k = strings.ToLower(k)
	for _, w := range []string{"token", "secret", "key", "password", "credential"} {
		if strings.Contains(k, w) {
			return true
		}
	}
	return false
}

// hasSecret tells if a string in the JSON value raw has one of the secrets
// in it. A value that does not decode counts as one that has a secret.
func hasSecret(raw json.RawMessage, secrets []string) bool {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		return true
	}
	var walk func(v any) bool
	walk = func(v any) bool {
		switch x := v.(type) {
		case string:
			for _, s := range secrets {
				if s != "" && strings.Contains(x, s) {
					return true
				}
			}
		case map[string]any:
			for k, e := range x {
				if walk(k) || walk(e) {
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

// RenderTokenError makes an error answer of a token endpoint:
// {"error": code, "error_description": description}. Both values are
// cleaned and cut to 200 bytes. An empty description is left out.
func RenderTokenError(code, description string) []byte {
	out := struct {
		Error       string `json:"error"`
		Description string `json:"error_description,omitempty"`
	}{cleanText(code, maxErrorText), cleanText(description, maxErrorText)}
	b, _ := json.Marshal(out)
	return b
}
