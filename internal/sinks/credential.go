package sinks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

// Sink credentials.
//
// A sink of type otlp or http can send credential headers with each
// request, for example an Authorization header or the API key of a
// collector. The values of these headers are never in the settings. The
// daemon keeps them in the secret store: scope secrets.ScopeSystem, and a
// JSON value {"headers": {"Name": "value"}}.
//
// A credential belongs to its owner, not only to the sink name. The name
// of the secret is CredentialName(sink) for a sink of the settings, and
// OrgCredentialName(sink) for a sink of the organisation policy
// (Spec.Locked). An organisation sink can replace a sink of the settings
// with the same name. With separate secrets, the credential of the user
// never goes to the endpoint of the organisation, and the credential of
// the organisation never goes to the endpoint of the user when the
// organisation sink stops.
//
// A sender reads the headers from a CredentialSource before each request,
// so a new credential applies at the next send. No log message, error,
// status, alert or record of this package holds a header value.

// Limits of a sink credential.
const (
	// MaxCredentialHeaders is the largest number of headers in the
	// credential of a sink.
	MaxCredentialHeaders = 16
	// MaxCredentialHeaderName is the longest header name in bytes.
	MaxCredentialHeaderName = 64
	// MaxCredentialHeaderValue is the longest header value in bytes.
	MaxCredentialHeaderValue = 8 << 10
	// maxCredentialHeaders is the largest total size of the names and the
	// values of a credential.
	maxCredentialHeaders = 32 << 10
	// maxCredentialJSON is the largest stored credential in bytes: the
	// largest value of the secret store.
	maxCredentialJSON = secrets.MaxValueSize
	// credentialPrefix is the start of the secret name of the credential
	// of a sink of the settings.
	credentialPrefix = "sink-"
	// orgCredentialPrefix is the start of the secret name of the
	// credential of a sink of the organisation policy. Neither prefix
	// starts with the other, so a settings sink and an organisation sink
	// never share a secret.
	orgCredentialPrefix = "org-sink-"
	// minScrub is the shortest header value that scrub removes from a
	// text. A shorter value would remove common words.
	minScrub = 4
)

// CredentialSource gives the credential headers of the event sinks. An
// implementation is safe for concurrent use.
type CredentialSource interface {
	// SinkHeaders returns the credential headers of the sink with this
	// name: the header names and their values. org tells that the sink
	// is a sink of the organisation policy (Spec.Locked): an
	// organisation sink and a sink of the settings with the same name
	// have separate credentials. A sink with no credential gives an
	// empty map and a nil error. The error must not hold a header value.
	SinkHeaders(ctx context.Context, sink string, org bool) (map[string]string, error)
}

// CredentialName returns the name of the secret that holds the credential
// headers of the sink of the settings with this name. The scope of the
// secret is secrets.ScopeSystem.
func CredentialName(sink string) string { return credentialPrefix + sink }

// OrgCredentialName returns the name of the secret that holds the
// credential headers of the sink of the organisation policy with this
// name. The scope of the secret is secrets.ScopeSystem. It is never the
// same as a name of CredentialName.
func OrgCredentialName(sink string) string { return orgCredentialPrefix + sink }

// credentialSecret returns the name of the secret of the credential of a
// sink: OrgCredentialName for an organisation sink, else CredentialName.
func credentialSecret(sink string, org bool) string {
	if org {
		return OrgCredentialName(sink)
	}
	return CredentialName(sink)
}

// reservedHeaders are the headers that a sender sets itself, or that HTTP
// or gRPC do not allow in a credential. The keys are in lower case.
var reservedHeaders = map[string]bool{
	"accept-encoding":     true,
	"connection":          true,
	"content-encoding":    true,
	"content-length":      true,
	"content-type":        true,
	"expect":              true,
	"host":                true,
	"keep-alive":          true,
	"proxy-authenticate":  true,
	"proxy-authorization": true,
	"proxy-connection":    true,
	"te":                  true,
	"trailer":             true,
	"transfer-encoding":   true,
	"upgrade":             true,
	"user-agent":          true,
}

// validHeaderName tells if name can be the name of a credential header:
// 1 to MaxCredentialHeaderName letters, digits, "-", "_" and ".", which
// start with a letter or a digit. These names are valid in HTTP and in
// gRPC metadata.
func validHeaderName(name string) bool {
	if name == "" || len(name) > MaxCredentialHeaderName {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case (c == '-' || c == '_' || c == '.') && i > 0:
		default:
			return false
		}
	}
	return true
}

// validHeaderValue tells if v can be the value of a credential header: 1
// to MaxCredentialHeaderValue printable ASCII characters, with no space
// at the start or at the end. gRPC metadata allows only these characters.
func validHeaderValue(v string) bool {
	if v == "" || len(v) > MaxCredentialHeaderValue || v[0] == ' ' || v[len(v)-1] == ' ' {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x20 || v[i] > 0x7e {
			return false
		}
	}
	return true
}

// ValidateCredentialHeaders checks the credential headers of a sink. The
// error can name a header, but it never holds a value.
func ValidateCredentialHeaders(headers map[string]string) error {
	if len(headers) > MaxCredentialHeaders {
		return fmt.Errorf("the credential has %d headers; the limit is %d", len(headers), MaxCredentialHeaders)
	}
	seen := make(map[string]bool, len(headers))
	total := 0
	// Check the names in order, so that the error is the same each time.
	for _, name := range slices.Sorted(maps.Keys(headers)) {
		if !validHeaderName(name) {
			return fmt.Errorf("a header name is not valid; use 1 to %d letters, digits, \"-\", \"_\" and \".\", which start with a letter or a digit", MaxCredentialHeaderName)
		}
		lower := strings.ToLower(name)
		if reservedHeaders[lower] || strings.HasPrefix(lower, "grpc-") || strings.HasSuffix(lower, "-bin") {
			return fmt.Errorf("the header %s is not allowed in a credential; the sink sets it itself, or gRPC does not allow it", name)
		}
		if seen[lower] {
			return fmt.Errorf("the header %s is in the credential more than once; header names do not use case", name)
		}
		seen[lower] = true
		if !validHeaderValue(headers[name]) {
			return fmt.Errorf("the value of the header %s is not valid; use 1 to %d printable ASCII characters, with no space at the start or at the end", name, MaxCredentialHeaderValue)
		}
		total += len(name) + len(headers[name])
	}
	if total > maxCredentialHeaders {
		return fmt.Errorf("the credential headers have more than %d bytes", maxCredentialHeaders)
	}
	return nil
}

// credentialJSON is the stored form of a credential.
type credentialJSON struct {
	Headers map[string]string `json:"headers"`
}

// EncodeCredential returns the stored form of the credential headers of a
// sink, after it checks them with ValidateCredentialHeaders. The stored
// form has at most 64 KiB, the limit of the secret store: a value with
// many quotes (") or backslashes (\) can make it too large.
func EncodeCredential(headers map[string]string) ([]byte, error) {
	if err := ValidateCredentialHeaders(headers); err != nil {
		return nil, err
	}
	if headers == nil {
		headers = map[string]string{}
	}
	// Do not escape <, > and &: the escape makes these characters six
	// times larger.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(credentialJSON{Headers: headers}); err != nil {
		return nil, errors.New("encode the credential headers")
	}
	b := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	if len(b) > maxCredentialJSON {
		return nil, fmt.Errorf("the stored form of the credential has more than %d bytes; use shorter header values", maxCredentialJSON)
	}
	return b, nil
}

// DecodeCredential reads the stored form of a credential and checks the
// headers. The error never holds a value.
func DecodeCredential(b []byte) (map[string]string, error) {
	if len(b) > maxCredentialJSON {
		return nil, fmt.Errorf("the stored credential has more than %d bytes", maxCredentialJSON)
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	var c credentialJSON
	// The text of a decode error can hold a part of the value, so the
	// error does not use it.
	if err := d.Decode(&c); err != nil {
		return nil, errors.New("the stored credential is not valid JSON of the form {\"headers\": {...}}")
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("the stored credential has data after its JSON object")
	}
	if err := ValidateCredentialHeaders(c.Headers); err != nil {
		return nil, err
	}
	if c.Headers == nil {
		c.Headers = map[string]string{}
	}
	return c.Headers, nil
}

// StoreCredentials returns a CredentialSource that reads the credential of
// each sink from the secret store.
func StoreCredentials(store secrets.Store) CredentialSource { return storeCredentials{store} }

type storeCredentials struct{ store secrets.Store }

// SinkHeaders implements CredentialSource.
func (s storeCredentials) SinkHeaders(_ context.Context, sink string, org bool) (map[string]string, error) {
	b, err := s.store.Get(secrets.ScopeSystem, credentialSecret(sink, org))
	if errors.Is(err, secrets.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the credential of the sink from the secret store: %w", err)
	}
	h, err := DecodeCredential(b)
	if err != nil {
		return nil, fmt.Errorf("the credential of the sink in the secret store is not valid; set it again: %w", err)
	}
	return h, nil
}

// SetCredential stores the credential headers of the sink with this name
// in the secret store. org tells that the sink is a sink of the
// organisation policy: its credential is separate from the credential of
// a sink of the settings with the same name. No headers remove the
// credential. The error never holds a value.
func SetCredential(store secrets.Store, sink string, org bool, headers map[string]string) error {
	name := credentialSecret(sink, org)
	if !secrets.ValidName(name) {
		return errors.New("the sink name is not valid")
	}
	if len(headers) == 0 {
		err := store.Delete(secrets.ScopeSystem, name)
		if err != nil && !errors.Is(err, secrets.ErrNotFound) {
			return fmt.Errorf("remove the credential of the sink from the secret store: %w", err)
		}
		return nil
	}
	b, err := EncodeCredential(headers)
	if err != nil {
		return err
	}
	if err := store.Set(secrets.ScopeSystem, name, b); err != nil {
		return fmt.Errorf("put the credential of the sink in the secret store: %w", err)
	}
	return nil
}

// CredentialHeaderNames returns the names of the credential headers of the
// sink with this name, in canonical form (for example "Authorization"),
// sorted. org tells that the sink is a sink of the organisation policy. A
// sink with no credential gives no names. It never returns a value.
func CredentialHeaderNames(ctx context.Context, src CredentialSource, sink string, org bool) ([]string, error) {
	h, err := src.SinkHeaders(ctx, sink, org)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(h))
	for name := range h {
		names = append(names, http.CanonicalHeaderKey(name))
	}
	slices.Sort(names)
	return names, nil
}

// headers reads the credential headers of a sink for one send. org tells
// that the sink is a sink of the organisation policy (Spec.Locked). A nil
// source gives no headers.
func headers(ctx context.Context, src CredentialSource, sink string, org bool) (map[string]string, error) {
	if src == nil {
		return nil, nil
	}
	h, err := src.SinkHeaders(ctx, sink, org)
	if err != nil {
		return nil, fmt.Errorf("read the sink credential: %w", err)
	}
	// A source can be any implementation, so check the headers again.
	if err := ValidateCredentialHeaders(h); err != nil {
		return nil, fmt.Errorf("the sink credential is not valid: %w", err)
	}
	return h, nil
}

// scrub returns s with each header value of h that has at least minScrub
// bytes replaced by "[redacted]". The senders never put a value in a text,
// so this is a second guard, for example against an error text that
// repeats a header.
func scrub(s string, h map[string]string) string {
	for _, v := range h {
		if len(v) >= minScrub {
			s = strings.ReplaceAll(s, v, "[redacted]")
		}
	}
	return s
}
