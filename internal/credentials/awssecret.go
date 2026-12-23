package credentials

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"time"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

// AWSSecret is the value of the aws service: the parts of an AWS access
// key. The secret store keeps it as JSON in the credential_process format
// of the AWS CLI:
//
//	{"Version": 1, "AccessKeyId": "...", "SecretAccessKey": "...",
//	 "SessionToken": "...", "Expiration": "2025-01-02T15:04:05Z"}
//
// The command "aws configure export-credentials --format process" writes
// this format.
//
// An AWSSecret never shows its parts when it is formatted or logged: fmt
// and log/slog write Redacted. JSON encoding writes no field. Use
// EncodeAWSSecret to make the stored form.
type AWSSecret struct {
	// AccessKeyID is the access key ID, for example AKIAIOSFODNN7EXAMPLE.
	// The signer writes it in the Authorization header.
	AccessKeyID string `json:"-"`
	// SecretAccessKey is the secret key. The signer uses it only as the
	// HMAC key. It never goes into a request.
	SecretAccessKey string `json:"-"`
	// SessionToken is the token of temporary credentials. It is empty for
	// a long-term access key. The signer writes it in the
	// X-Amz-Security-Token header.
	SessionToken string `json:"-"`
	// Expiration is the time when temporary credentials stop working. It
	// is zero when the value has no expiration.
	Expiration time.Time `json:"-"`
}

// Limits of the parts of an AWS secret.
const (
	// awsSecretVersion is the only Version of the credential_process
	// format.
	awsSecretVersion = 1
	// AWS access key IDs have 16 to 128 characters. Real IDs have 20.
	minAWSKeyIDLen = 16
	maxAWSKeyIDLen = 128
	// Real secret access keys have 40 characters.
	minAWSSecretKeyLen = 16
	maxAWSSecretKeyLen = 128
	// maxAWSSessionTokenLen is the longest session token. AWS does not
	// fix the size of a token, but real tokens are usually smaller than
	// 4 KiB.
	maxAWSSessionTokenLen = 16 << 10
)

// The errors of ParseAWSSecret and EncodeAWSSecret. Each one has a fixed
// text, so that an error never quotes the value.
var (
	errAWSSecretSize      = errors.New("the aws secret is larger than " + strconv.Itoa(secrets.MaxValueSize>>10) + " KiB")
	errAWSSecretJSON      = errors.New(`the aws secret is not a JSON object in the credential_process format, {"Version": 1, "AccessKeyId": "...", "SecretAccessKey": "..."}`)
	errAWSSecretVersion   = errors.New(`the aws secret must have "Version": 1`)
	errAWSKeyIDMissing    = errors.New("the aws secret has no AccessKeyId")
	errAWSKeyIDBad        = errors.New("the AccessKeyId of the aws secret must be a string of " + strconv.Itoa(minAWSKeyIDLen) + " to " + strconv.Itoa(maxAWSKeyIDLen) + " letters, digits or '_'")
	errAWSSecretKeyMiss   = errors.New("the aws secret has no SecretAccessKey")
	errAWSSecretKeyBad    = errors.New("the SecretAccessKey of the aws secret must be a string of " + strconv.Itoa(minAWSSecretKeyLen) + " to " + strconv.Itoa(maxAWSSecretKeyLen) + " visible ASCII characters")
	errAWSSessionTokenBad = errors.New("the SessionToken of the aws secret must be a string of at most " + strconv.Itoa(maxAWSSessionTokenLen) + " visible ASCII characters")
	errAWSExpirationBad   = errors.New("the Expiration of the aws secret must be a time in RFC 3339 format, for example 2025-01-02T15:04:05Z")
)

// ParseAWSSecret reads the value of the aws secret. The value is JSON in
// the credential_process format (see AWSSecret). Version must be 1, and
// AccessKeyId and SecretAccessKey must be there. SessionToken and
// Expiration are optional. The parser ignores other fields, for example
// AccountId. Field names are case-sensitive. White space before and after
// the JSON is ignored.
//
// The parser does not refuse an expired value. Use AWSSecret.Expired.
// The text of an error never quotes the value.
func ParseAWSSecret(value []byte) (AWSSecret, error) {
	if len(value) > secrets.MaxValueSize {
		return AWSSecret{}, errAWSSecretSize
	}
	value = bytes.TrimSpace(value)
	if len(value) == 0 || value[0] != '{' {
		return AWSSecret{}, errAWSSecretJSON
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(value, &fields); err != nil {
		return AWSSecret{}, errAWSSecretJSON
	}

	var version float64
	if raw, ok := fields["Version"]; !ok || json.Unmarshal(raw, &version) != nil || version != awsSecretVersion {
		return AWSSecret{}, errAWSSecretVersion
	}

	var s AWSSecret
	var ok bool
	var err error
	if s.AccessKeyID, ok, err = jsonString(fields["AccessKeyId"]); err != nil {
		return AWSSecret{}, errAWSKeyIDBad
	} else if !ok || s.AccessKeyID == "" {
		return AWSSecret{}, errAWSKeyIDMissing
	}
	if s.SecretAccessKey, ok, err = jsonString(fields["SecretAccessKey"]); err != nil {
		return AWSSecret{}, errAWSSecretKeyBad
	} else if !ok || s.SecretAccessKey == "" {
		return AWSSecret{}, errAWSSecretKeyMiss
	}
	if s.SessionToken, _, err = jsonString(fields["SessionToken"]); err != nil {
		return AWSSecret{}, errAWSSessionTokenBad
	}
	exp, ok, err := jsonString(fields["Expiration"])
	if err != nil {
		return AWSSecret{}, errAWSExpirationBad
	}
	if ok {
		t, err := time.Parse(time.RFC3339, exp)
		if err != nil {
			return AWSSecret{}, errAWSExpirationBad
		}
		s.Expiration = t.UTC()
	}
	if err := s.validate(); err != nil {
		return AWSSecret{}, err
	}
	return s, nil
}

// EncodeAWSSecret writes s in the credential_process format, as
// ParseAWSSecret reads it. It refuses a value that ParseAWSSecret would
// refuse. The text of an error never quotes the value.
func EncodeAWSSecret(s AWSSecret) ([]byte, error) {
	if s.AccessKeyID == "" {
		return nil, errAWSKeyIDMissing
	}
	if s.SecretAccessKey == "" {
		return nil, errAWSSecretKeyMiss
	}
	if err := s.validate(); err != nil {
		return nil, err
	}
	out := struct {
		Version         int    `json:"Version"`
		AccessKeyID     string `json:"AccessKeyId"`
		SecretAccessKey string `json:"SecretAccessKey"`
		SessionToken    string `json:"SessionToken,omitempty"`
		Expiration      string `json:"Expiration,omitempty"`
	}{
		Version:         awsSecretVersion,
		AccessKeyID:     s.AccessKeyID,
		SecretAccessKey: s.SecretAccessKey,
		SessionToken:    s.SessionToken,
	}
	if !s.Expiration.IsZero() {
		out.Expiration = s.Expiration.UTC().Format(time.RFC3339Nano)
	}
	b, err := json.Marshal(out)
	if err != nil {
		// The fields are valid ASCII strings, so this does not occur.
		return nil, errAWSSecretJSON
	}
	return b, nil
}

// Expired tells if the value has an expiration that is not after now.
func (s AWSSecret) Expired(now time.Time) bool {
	return !s.Expiration.IsZero() && !now.Before(s.Expiration)
}

// String returns Redacted.
func (s AWSSecret) String() string { return Redacted }

// GoString returns a text with no part of the value.
func (s AWSSecret) GoString() string { return "credentials.AWSSecret{" + Redacted + "}" }

// Format writes Redacted for each verb, so that no fmt verb shows a part of
// the value.
func (s AWSSecret) Format(f fmt.State, verb rune) {
	if verb == 'v' && f.Flag('#') {
		_, _ = io.WriteString(f, s.GoString())
		return
	}
	_, _ = io.WriteString(f, Redacted)
}

// LogValue makes log/slog write Redacted.
func (s AWSSecret) LogValue() slog.Value { return slog.StringValue(Redacted) }

// validate checks the parts. An empty AccessKeyID or SecretAccessKey is not
// valid.
func (s AWSSecret) validate() error {
	if !validAWSKeyID(s.AccessKeyID) {
		return errAWSKeyIDBad
	}
	if !validVisibleASCII(s.SecretAccessKey, minAWSSecretKeyLen, maxAWSSecretKeyLen) {
		return errAWSSecretKeyBad
	}
	if s.SessionToken != "" && !validVisibleASCII(s.SessionToken, 1, maxAWSSessionTokenLen) {
		return errAWSSessionTokenBad
	}
	if y := s.Expiration.UTC().Year(); !s.Expiration.IsZero() && (y < 1 || y > 9999) {
		// RFC 3339 has four digits for the year.
		return errAWSExpirationBad
	}
	return nil
}

// jsonString decodes a JSON string. A missing field or null gives ok
// false. Another JSON type is an error.
func jsonString(raw json.RawMessage) (s string, ok bool, err error) {
	if raw == nil || string(raw) == "null" {
		return "", false, nil
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false, err
	}
	return s, true, nil
}

// validAWSKeyID tells if s has the form of an AWS access key ID.
func validAWSKeyID(s string) bool {
	if len(s) < minAWSKeyIDLen || len(s) > maxAWSKeyIDLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

// validVisibleASCII tells if s has min to max characters from '!' to '~'.
// These characters are valid in an HTTP header value.
func validVisibleASCII(s string, min, max int) bool {
	if len(s) < min || len(s) > max {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '!' || s[i] > '~' {
			return false
		}
	}
	return true
}
