package oauth

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"
)

// MaxJWT is the largest JSON Web Token that the helpers of this file read.
const MaxJWT = 16 << 10

// placeholderSigLen is the length of the signature of a placeholder JWT.
const placeholderSigLen = len(PlaceholderMark) + placeholderRandomLen

// The errors of the JWT helpers. Each one has a fixed text, so that an
// error never quotes a token.
var (
	errJWTSize   = errors.New("the JSON Web Token is too large")
	errJWTForm   = errors.New("the token is not a JSON Web Token: it must have three base64url parts")
	errJWTHeader = errors.New("the header of the JSON Web Token is not a JSON object")
	errJWTClaims = errors.New("the claims of the JSON Web Token are not a JSON object")
)

// splitJWT returns the three parts of a compact JWT. Each part must be base64url
// text with no padding, and the header and the claims must not be empty.
func splitJWT(token string) (header, payload, sig string, err error) {
	if len(token) > MaxJWT {
		return "", "", "", errJWTSize
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return "", "", "", errJWTForm
	}
	for _, p := range parts {
		if !base64URLText(p) {
			return "", "", "", errJWTForm
		}
	}
	return parts[0], parts[1], parts[2], nil
}

// base64URLText tells if s has only base64url characters and a length that
// a base64url text with no padding can have.
func base64URLText(s string) bool {
	if len(s)%4 == 1 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// decodeJSONPart decodes one base64url part of a JWT and checks that it is
// a JSON object with no duplicate keys.
func decodeJSONPart(part string, bad error) ([]byte, error) {
	b, err := base64.RawURLEncoding.Strict().DecodeString(part)
	if err != nil {
		return nil, bad
	}
	if _, err := readObject(b); err != nil {
		return nil, bad
	}
	return b, nil
}

// JWTClaims decodes the claims of a JSON Web Token into v, with
// json.Unmarshal. It does not check the signature: use it only for the
// claims that an agent reads from its own tokens, never to trust a token.
// The token can have at most MaxJWT bytes, and the claims must be a JSON
// object with no duplicate keys.
func JWTClaims(token string, v any) error {
	_, payload, _, err := splitJWT(token)
	if err != nil {
		return err
	}
	b, err := decodeJSONPart(payload, errJWTClaims)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return errJWTClaims
	}
	return nil
}

// JWTExpiry returns the time of the exp claim of a JSON Web Token. ok is
// false when the value is not a JWT or has no valid exp claim. It does not
// check the signature.
func JWTExpiry(token string) (exp time.Time, ok bool) {
	var claims map[string]json.RawMessage
	if JWTClaims(token, &claims) != nil {
		return time.Time{}, false
	}
	raw, found := claims["exp"]
	if !found {
		return time.Time{}, false
	}
	var n float64
	if json.Unmarshal(raw, &n) != nil || math.IsNaN(n) || n <= 0 || n >= maxUnix {
		return time.Time{}, false
	}
	return time.Unix(int64(n), 0).UTC(), true
}

// maxUnix is the first second of the year 10000, so that each expiry time
// has a valid RFC 3339 form.
const maxUnix = 253402300800

// PlaceholderJWT returns a placeholder for a real JSON Web Token: the real
// header and claims, and a random signature that starts with
// PlaceholderMark. An agent that reads the claims, such as the exp claim,
// sees the same values as in the real token. The provider refuses the
// placeholder, because its signature is not valid. The real token must have
// at most MaxJWT bytes, and its header and claims must be JSON objects.
func PlaceholderJWT(real string) (string, error) {
	header, payload, _, err := splitJWT(real)
	if err != nil {
		return "", err
	}
	if _, err := decodeJSONPart(header, errJWTHeader); err != nil {
		return "", err
	}
	if _, err := decodeJSONPart(payload, errJWTClaims); err != nil {
		return "", err
	}
	return header + "." + payload + "." + randomPart(), nil
}

// IsPlaceholderJWT tells if s has the form of a placeholder that
// PlaceholderJWT made. It does not tell which sandbox has it: use
// State.Lookup for that.
func IsPlaceholderJWT(s string) bool {
	_, _, sig, err := splitJWT(s)
	if err != nil || len(sig) != placeholderSigLen || !strings.HasPrefix(sig, PlaceholderMark) {
		return false
	}
	return strings.Trim(sig, alphanumeric) == ""
}

// AccountFromIDToken reads the account of an openai ID token: the email
// claim (or the email of the https://api.openai.com/profile claim), and the
// chatgpt_account_id and chatgpt_plan_type of the
// https://api.openai.com/auth claim. It does not check the signature. It
// returns an empty Account when the token is not a JWT. Each field is
// cleaned for display.
func AccountFromIDToken(idToken string) Account {
	var claims map[string]json.RawMessage
	if JWTClaims(idToken, &claims) != nil {
		return Account{}
	}
	var a Account
	a.Email = jsonText(claims["email"])
	if a.Email == "" {
		var profile map[string]json.RawMessage
		if json.Unmarshal(claims["https://api.openai.com/profile"], &profile) == nil {
			a.Email = jsonText(profile["email"])
		}
	}
	var auth map[string]json.RawMessage
	if json.Unmarshal(claims["https://api.openai.com/auth"], &auth) == nil {
		a.ID = jsonText(auth["chatgpt_account_id"])
		a.Plan = jsonText(auth["chatgpt_plan_type"])
	}
	return a.clean()
}

// jsonText returns the value of a JSON string, or "" when raw is not a
// JSON string.
func jsonText(raw json.RawMessage) string {
	var s string
	if len(raw) == 0 || json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}
