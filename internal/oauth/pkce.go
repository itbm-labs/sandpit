package oauth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
)

// Lengths of the values of RFC 7636 (PKCE).
const (
	// MinVerifierLen and MaxVerifierLen are the limits of a code
	// verifier.
	MinVerifierLen = 43
	MaxVerifierLen = 128
	// challengeLen is the length of an S256 code challenge: the base64url
	// form of 32 bytes, with no padding.
	challengeLen = 43
)

// NewPKCE returns a new code verifier and its S256 code challenge
// (RFC 7636). The verifier is the base64url form of 32 random bytes, so it
// has 43 characters.
func NewPKCE() (verifier, challenge string) {
	verifier = random64(32)
	return verifier, PKCEChallenge(verifier)
}

// PKCEChallenge returns the S256 code challenge of a verifier: the base64url
// form of its SHA-256 digest, with no padding.
func PKCEChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// CheckPKCE tells if the verifier is valid and matches the S256 challenge.
// The compare takes the same time for each challenge of the right length.
func CheckPKCE(verifier, challenge string) bool {
	if !ValidVerifier(verifier) || len(challenge) != challengeLen {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(PKCEChallenge(verifier)), []byte(challenge)) == 1
}

// ValidVerifier tells if v is a code verifier of RFC 7636: 43 to 128
// characters of A-Z, a-z, 0-9, '-', '.', '_' and '~'.
func ValidVerifier(v string) bool {
	if len(v) < MinVerifierLen || len(v) > MaxVerifierLen {
		return false
	}
	for i := 0; i < len(v); i++ {
		if !unreserved(v[i]) {
			return false
		}
	}
	return true
}

// NewState returns a new state value for a login: the base64url form of
// 32 random bytes.
func NewState() string { return random64(32) }

// random64 returns the base64url form, with no padding, of n random bytes.
func random64(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // crypto/rand.Read never fails.
	return base64.RawURLEncoding.EncodeToString(b)
}

// unreserved tells if c is an unreserved character of RFC 3986.
func unreserved(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' ||
		c == '-' || c == '.' || c == '_' || c == '~'
}
