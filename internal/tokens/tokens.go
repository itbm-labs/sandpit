// Package tokens keeps the API tokens of the daemon.
//
// A client sends a token in the header "Authorization: Bearer <value>".
// Each token has one scope (read, run or admin, see Scope). A run token
// can also have roots: the host folders that it can use as a workspace or
// a mount.
//
// The value of a token has this form:
//
//	sandpit_<id>_<secret>
//
// The ID has 16 characters of lower-case base32 (a to z and 2 to 7), from
// 10 random bytes. The secret has 43 characters of base64url with no
// padding, from 32 random bytes. The ID is public: lists, events and logs
// show it. Only the client knows the secret.
//
// A Store keeps the tokens in a JSON file (paths.TokensFile) with mode
// 0600. The file holds the SHA-256 hash of each value, never the value.
// Store.Create gives the value only once, in its result. Store.Verify
// compares the hashes in constant time. The Store keeps an ephemeral token
// in memory only, and the token stops when the daemon stops.
//
// No error of this package contains a token value or a secret.
package tokens

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Constants of the token format and the limits of a Store.
const (
	// Prefix is the start of each token value.
	Prefix = "sandpit_"
	// IDLength is the number of characters of a token ID.
	IDLength = 16
	// SecretLength is the number of characters of the secret part of a
	// token value.
	SecretLength = 43
	// ValueLength is the number of characters of a token value.
	ValueLength = len(Prefix) + IDLength + 1 + SecretLength
	// MaxTokens is the largest number of tokens in a Store. The ephemeral
	// tokens and the expired tokens count too.
	MaxTokens = 1000
	// DefaultExpiry is the time until a token expires when
	// CreateOptions.ExpiresIn is 0.
	DefaultExpiry = 90 * 24 * time.Hour
	// MaxExpiry is the largest value of CreateOptions.ExpiresIn.
	MaxExpiry = 100 * 365 * 24 * time.Hour
	// NoExpiry is the value of CreateOptions.ExpiresIn for a token that
	// never expires.
	NoExpiry time.Duration = -1
	// MaxRoots is the largest number of roots of a token.
	MaxRoots = 16
	// MaxNameLength is the largest number of bytes of a token name.
	MaxNameLength = 64
	// MaxDescription is the largest number of bytes of a token
	// description.
	MaxDescription = 200
	// MaxRootLength is the largest number of bytes of one root.
	MaxRootLength = 4096
)

// The errors of this package. Use errors.Is to test for them: the errors
// that the functions return have more text.
var (
	// ErrInvalid tells that a token value does not have the correct form,
	// or that the store does not know it.
	ErrInvalid = errors.New("the token is not valid")
	// ErrExpired tells that a token expired.
	ErrExpired = errors.New("the token expired")
	// ErrNotFound tells that no token has the ID or the name.
	ErrNotFound = errors.New("no token has this ID or name")
	// ErrLimit tells that the store has MaxTokens tokens.
	ErrLimit = errors.New("the daemon has too many tokens")
	// ErrNameTaken tells that another token has the name.
	ErrNameTaken = errors.New("another token has this name")
	// ErrInvalidOptions tells that a CreateOptions value is not valid.
	ErrInvalidOptions = errors.New("the token options are not valid")
)

// tokenError is an error with its own text that wraps one of the errors
// of this package.
type tokenError struct {
	err error
	msg string
}

func (e *tokenError) Error() string { return e.msg }
func (e *tokenError) Unwrap() error { return e.err }

// newError returns an error that wraps err, with a text from format.
func newError(err error, format string, args ...any) error {
	return &tokenError{err: err, msg: fmt.Sprintf(format, args...)}
}

// Token is an API token. It never contains the value of the token.
type Token struct {
	// ID is the public part of the value: IDLength characters of
	// lower-case base32.
	ID string
	// Name is unique in the store: 1 to MaxNameLength characters of a to
	// z, 0 to 9, ".", "_" and "-".
	Name string
	// Scope is the scope of the token.
	Scope Scope
	// Description is a text for the user. It can be empty.
	Description string
	// Roots are the host folders that a run token can use. Each root is
	// an absolute, clean path. Only a run token can have roots.
	Roots []string
	// Ephemeral is true for a token that the store keeps in memory only.
	Ephemeral bool
	// CreatedAt is the time when the store made the token, to the
	// second, in UTC.
	CreatedAt time.Time
	// ExpiresAt is the time when the token expires, in UTC. The zero
	// time means that the token never expires.
	ExpiresAt time.Time
	// LastUsedAt is the time of the last successful Verify, to the
	// minute, in UTC. The zero time means that no client used the token.
	LastUsedAt time.Time
}

// Expired tells if the token expired at the time now.
func (t Token) Expired(now time.Time) bool {
	return !t.ExpiresAt.IsZero() && !now.Before(t.ExpiresAt)
}

// clone returns a copy of t that shares no memory with t.
func (t Token) clone() Token {
	t.Roots = slices.Clone(t.Roots)
	return t
}

// CreateOptions are the options of Store.Create.
type CreateOptions struct {
	// Name is the name of the token: 1 to MaxNameLength characters of a
	// to z, 0 to 9, ".", "_" and "-". It cannot be "." or "..", and it
	// cannot be the ID of another token.
	Name string
	// Scope is the scope of the token.
	Scope Scope
	// Description is an optional text of at most MaxDescription bytes,
	// with no control character.
	Description string
	// ExpiresIn is the time until the token expires: at least one second
	// and at most MaxExpiry. 0 gives DefaultExpiry. NoExpiry gives a
	// token that never expires.
	ExpiresIn time.Duration
	// Roots are the host folders that a run token can use: at most
	// MaxRoots absolute paths. Create cleans each path and removes the
	// copies. Only a run token can have roots.
	Roots []string
	// Ephemeral tells the store to keep the token in memory only.
	Ephemeral bool
}

// ExpiryFromSeconds converts the expires_in field of the API schema
// TokenCreate to a value for CreateOptions.ExpiresIn. nil gives 0 (the
// default expiry), and 0 gives NoExpiry. A negative value or a value
// larger than MaxExpiry gives an error.
func ExpiryFromSeconds(seconds *int64) (time.Duration, error) {
	switch {
	case seconds == nil:
		return 0, nil
	case *seconds == 0:
		return NoExpiry, nil
	case *seconds < 0:
		return 0, newError(ErrInvalidOptions, "the expiry time of a token cannot be negative")
	case *seconds > int64(MaxExpiry/time.Second):
		return 0, newError(ErrInvalidOptions, "the expiry time of a token can be at most %d seconds", int64(MaxExpiry/time.Second))
	}
	return time.Duration(*seconds) * time.Second, nil
}

// idAlphabet is the lower-case base32 alphabet of token IDs.
const idAlphabet = "abcdefghijklmnopqrstuvwxyz234567"

var (
	idEncoding     = base32.NewEncoding(idAlphabet).WithPadding(base32.NoPadding)
	secretEncoding = base64.RawURLEncoding.Strict()
)

// The number of random bytes of the ID and of the secret.
const (
	idBytes     = 10
	secretBytes = 32
)

// Parse splits a token value into its ID and its secret. It checks the
// prefix, the exact lengths and the character sets. The secret must be the
// canonical base64url form of 32 bytes. Parse does not tell if a store
// knows the token: use Store.Verify for that. Each error wraps ErrInvalid
// and contains no part of value.
func Parse(value string) (id string, secret []byte, err error) {
	if len(value) != ValueLength {
		return "", nil, newError(ErrInvalid, "the token is not valid: a token has %d characters", ValueLength)
	}
	if !strings.HasPrefix(value, Prefix) {
		return "", nil, newError(ErrInvalid, "the token is not valid: a token starts with %s", Prefix)
	}
	id = value[len(Prefix) : len(Prefix)+IDLength]
	if !validID(id) || value[len(Prefix)+IDLength] != '_' {
		return "", nil, newError(ErrInvalid, "the token is not valid: the ID part is not correct")
	}
	secret, err = secretEncoding.DecodeString(value[len(Prefix)+IDLength+1:])
	if err != nil || len(secret) != secretBytes {
		return "", nil, newError(ErrInvalid, "the token is not valid: the secret part is not correct")
	}
	return id, secret, nil
}

// hashValue returns the SHA-256 hash of a token value. The hash covers the
// ID too, so that a hash cannot move to another token.
func hashValue(value string) [sha256.Size]byte {
	return sha256.Sum256([]byte(value))
}

// newValue makes a new random token value and returns its ID and the
// value.
func newValue() (id, value string, err error) {
	b := make([]byte, idBytes+secretBytes)
	if _, err := rand.Read(b); err != nil {
		return "", "", fmt.Errorf("make a random token: %w", err)
	}
	id = idEncoding.EncodeToString(b[:idBytes])
	value = Prefix + id + "_" + secretEncoding.EncodeToString(b[idBytes:])
	clear(b)
	return id, value, nil
}

// validID tells if s has the form of a token ID.
func validID(s string) bool {
	if len(s) != IDLength {
		return false
	}
	for i := 0; i < len(s); i++ {
		if strings.IndexByte(idAlphabet, s[i]) < 0 {
			return false
		}
	}
	return true
}

// validName tells if s is a valid token name.
func validName(s string) bool {
	if len(s) == 0 || len(s) > MaxNameLength || s == "." || s == ".." {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// checkName returns an error when name is not a valid token name.
func checkName(name string) error {
	if !validName(name) {
		return newError(ErrInvalidOptions, "a token name must have 1 to %d characters: a to z, 0 to 9, \".\", \"_\" and \"-\". It cannot be \".\" or \"..\"", MaxNameLength)
	}
	return nil
}

// checkDescription returns an error when s is not a valid description.
func checkDescription(s string) error {
	if len(s) > MaxDescription {
		return newError(ErrInvalidOptions, "a token description can have at most %d bytes", MaxDescription)
	}
	if !validText(s) {
		return newError(ErrInvalidOptions, "a token description must be UTF-8 text with no control characters")
	}
	return nil
}

// cleanRoots checks the roots of a token with the scope scope and returns
// them clean, with no copies, in their first order. A nil or empty list
// gives nil.
func cleanRoots(scope Scope, roots []string) ([]string, error) {
	if len(roots) == 0 {
		return nil, nil
	}
	if scope != ScopeRun {
		return nil, newError(ErrInvalidOptions, "only a token with the run scope can have roots")
	}
	if len(roots) > MaxRoots {
		return nil, newError(ErrInvalidOptions, "a token can have at most %d roots", MaxRoots)
	}
	out := make([]string, 0, len(roots))
	for _, r := range roots {
		if r == "" || len(r) > MaxRootLength || !validText(r) {
			return nil, newError(ErrInvalidOptions, "a token root must be a path of 1 to %d bytes with no control characters", MaxRootLength)
		}
		if !filepath.IsAbs(r) {
			// The message does not show the path: it can be a token
			// value that the user gave by mistake.
			return nil, newError(ErrInvalidOptions, "each token root must be an absolute path")
		}
		r = filepath.Clean(r)
		if !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out, nil
}

// validText tells if s is UTF-8 text with no control character, no line or
// paragraph separator, no bidi control, no byte order mark and no
// noncharacter.
func validText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == 0x2028 || r == 0x2029 || r == 0xfeff ||
			unicode.Is(unicode.Bidi_Control, r) || r&0xfffe == 0xfffe || r >= 0xfdd0 && r <= 0xfdef {
			return false
		}
	}
	return true
}
