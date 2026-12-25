package services

import (
	"context"
	"crypto/rand"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// maxSecretValue is the largest secret value in bytes, as in the daemon.
const maxSecretValue = 64 << 10

// maxLoginCode is the longest login code in bytes, as in the API.
const maxLoginCode = 4096

// SecretService manages the credential services and the secrets. A value
// goes from the app to the daemon, and the daemon keeps it in the keychain.
// No method returns a value, and no error text contains one.
type SecretService struct {
	d *Deps
}

// Services returns the built-in credential services.
func (s *SecretService) Services(ctx context.Context) ([]api.Service, error) {
	return s.d.Client.ListServices(ctx)
}

// List returns the secrets, with no values.
func (s *SecretService) List(ctx context.Context) ([]api.Secret, error) {
	return s.d.Client.ListSecrets(ctx)
}

// Set sets the value of the secret of a service. scope is global or a
// sandbox name.
func (s *SecretService) Set(ctx context.Context, scope, name, value string) (*api.Secret, error) {
	if err := checkSecret(scope, name, value); err != nil {
		return nil, err
	}
	sec, err := s.d.Client.PutSecret(ctx, scope, name, value)
	return sec, scrub(err, value)
}

// SetCustom sets a custom secret: a value and its definition.
func (s *SecretService) SetCustom(ctx context.Context, scope, name, value string, spec api.CustomSecretSpec) (*api.Secret, error) {
	if err := checkSecret(scope, name, value); err != nil {
		return nil, err
	}
	sec, err := s.d.Client.PutCustomSecret(ctx, scope, name, value, spec)
	return sec, scrub(err, value)
}

// Remove removes a secret.
func (s *SecretService) Remove(ctx context.Context, scope, name string) error {
	if err := checkSecretName(scope, name); err != nil {
		return err
	}
	return s.d.Client.DeleteSecret(ctx, scope, name)
}

// Login starts an OAuth login for a service on the host. method is
// browser, manual or device. The operation carries the login URL or the
// device code; give its ID to Wait, SubmitLoginCode or CancelLogin.
func (s *SecretService) Login(ctx context.Context, scope, service, method string) (*api.Operation, error) {
	if err := checkSecretName(scope, service); err != nil {
		return nil, err
	}
	m := api.SecretLoginMethod(method)
	switch m {
	case api.SecretLoginMethodBrowser, api.SecretLoginMethodManual, api.SecretLoginMethodDevice:
	default:
		return nil, invalidf("the login method must be browser, manual or device")
	}
	return s.d.Client.StartSecretLogin(ctx, scope, service, api.SecretLoginRequest{Method: m})
}

// SubmitLoginCode gives the code that the provider showed to a manual
// login.
func (s *SecretService) SubmitLoginCode(ctx context.Context, opID, code string) (*api.Operation, error) {
	if err := checkID("operation", opID); err != nil {
		return nil, err
	}
	if code == "" || len(code) > maxLoginCode {
		return nil, invalidf("the code must have 1 to %d bytes", maxLoginCode)
	}
	op, err := s.d.Client.SubmitOperationCode(ctx, opID, code)
	return op, scrub(err, code)
}

// CancelLogin cancels a login that did not end.
func (s *SecretService) CancelLogin(ctx context.Context, opID string) (*api.Operation, error) {
	if err := checkID("operation", opID); err != nil {
		return nil, err
	}
	return s.d.Client.CancelOperation(ctx, opID)
}

// Limits of the credential helpers. They are the limits of the daemon.
const (
	// maxHelpers is the largest number of credential helpers that Helpers
	// returns.
	maxHelpers = 256
	// MaxHelperKeys is the largest number of keys that HelperKeys
	// returns. The dialog also takes a key that the user types.
	MaxHelperKeys = 1000
	// maxHelperKeyText is the largest total size of the keys and the
	// descriptions that HelperKeys returns.
	maxHelperKeyText = 1 << 20
	// maxHelperName is the longest helper name in bytes.
	maxHelperName = 32
	// maxHelperKey is the longest key in bytes.
	maxHelperKey = 4096
	// maxHelperDescription is the longest description of a key in bytes.
	maxHelperDescription = 256
	// maxHelperVersion is the longest version text of a helper in bytes.
	maxHelperVersion = 64
	// minHelperCache and maxHelperCache are the limits of the cache time
	// in seconds. 0 selects the setting credential_helpers.cache_ttl.
	minHelperCache = 10
	maxHelperCache = 24 * 3600
)

// HelperKeys is the list of keys that a credential helper can give.
type HelperKeys struct {
	// Keys are the keys, in the order of the helper.
	Keys []api.SecretHelperKey `json:"keys"`
	// More is the number of keys that the list leaves out.
	More int `json:"more"`
}

// Helpers returns the credential helpers that the daemon finds on the
// host, and that the organisation policy allows. A helper is the program
// sandpit-credential-NAME. The text in the result is clean and has limits.
func (s *SecretService) Helpers(ctx context.Context) ([]api.SecretHelper, error) {
	list, err := s.d.Client.SecretHelpers(ctx)
	if err != nil {
		return nil, err
	}
	return cleanHelpers(list), nil
}

// cleanHelpers returns a clean copy of list with at most maxHelpers
// helpers. It leaves out a helper with a name that is not valid, because
// the app cannot use it. It does not change list.
func cleanHelpers(list []api.SecretHelper) []api.SecretHelper {
	out := make([]api.SecretHelper, 0, min(len(list), maxHelpers))
	for _, h := range list {
		if len(out) == maxHelpers {
			break
		}
		if !validHelperName(h.Name) {
			continue
		}
		out = append(out, api.SecretHelper{
			Name:    h.Name,
			Path:    cleanText(h.Path, maxPathText),
			Version: cleanPtr(h.Version, maxHelperVersion),
			Problem: cleanPtr(h.Problem, maxErrorText),
		})
	}
	return out
}

// HelperKeys returns the keys that the credential helper name can give,
// with their descriptions. The daemon runs the helper with the verb list.
// The answer has no value. Some helpers cannot list their keys, for
// example 1password: then the daemon gives an error, and the user types
// the key.
func (s *SecretService) HelperKeys(ctx context.Context, name string) (*HelperKeys, error) {
	if !validHelperName(name) {
		return nil, invalidf("the helper name must have 1 to %d lower case letters, digits and \"-\", and start with a letter or a digit", maxHelperName)
	}
	list, err := s.d.Client.SecretHelperKeys(ctx, name)
	if err != nil {
		return nil, err
	}
	return cleanHelperKeys(list), nil
}

// cleanHelperKeys returns a copy of list with at most MaxHelperKeys keys
// and maxHelperKeyText bytes of text. It leaves out a key that is not
// valid, because a cleaned key would name a different value. It does not
// change list.
func cleanHelperKeys(list []api.SecretHelperKey) *HelperKeys {
	out := &HelperKeys{Keys: make([]api.SecretHelperKey, 0, min(len(list), MaxHelperKeys))}
	total := 0
	for i, k := range list {
		if !validHelperKey(k.Key) {
			out.More++
			continue
		}
		c := api.SecretHelperKey{Key: k.Key, Description: cleanPtr(k.Description, maxHelperDescription)}
		n := len(c.Key)
		if c.Description != nil {
			n += len(*c.Description)
		}
		if len(out.Keys) == MaxHelperKeys || total+n > maxHelperKeyText {
			out.More += len(list) - i
			break
		}
		total += n
		out.Keys = append(out.Keys, c)
	}
	return out
}

// UseHelper makes the secret name in scope get its value from a
// credential helper. name is a credential service or a custom secret that
// exists in the scope. The daemon removes the value that the secret had.
// The secret then has no value in the keychain: the daemon asks the
// helper for the value when a sandbox needs it. The key never goes into
// an error text.
func (s *SecretService) UseHelper(ctx context.Context, scope, name string, ref api.SecretHelperRef) (*api.Secret, error) {
	if err := checkSecretName(scope, name); err != nil {
		return nil, err
	}
	if err := checkHelperRef(ref); err != nil {
		return nil, err
	}
	sec, err := s.d.Client.SetSecretHelper(ctx, scope, name, ref)
	return sec, scrubWith(err, ref.Key, helperRefused)
}

// helperRefused is the text of an error of the daemon that UseHelper and
// SetCustomHelper replace, because it holds the key or the random value.
const helperRefused = "the daemon refused the link to the credential helper"

// SetCustomHelper adds a custom secret that gets its value from a
// credential helper. The API takes the definition of a custom secret only
// with a value, so the app sends a random value first. The daemon removes
// it when the secret becomes a helper secret. When that fails, the app
// removes the new secret. A secret that exists in the scope stays as it
// is, so that its value is never lost.
func (s *SecretService) SetCustomHelper(ctx context.Context, scope, name string, spec api.CustomSecretSpec, ref api.SecretHelperRef) (*api.Secret, error) {
	if err := checkSecretName(scope, name); err != nil {
		return nil, err
	}
	if err := checkHelperRef(ref); err != nil {
		return nil, err
	}
	list, err := s.d.Client.ListSecrets(ctx)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(list, func(x api.Secret) bool { return x.Scope == scope && x.Name == name }) {
		return nil, &Error{
			Code:    CodeConflict,
			Message: "the scope " + quoteText(scope) + " already has a secret " + quoteText(name),
			Hint:    "To get its value from the helper, use Use a credential helper on its row. To change its definition, remove it first.",
		}
	}
	helpers, err := s.d.Client.SecretHelpers(ctx)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(helpers, func(h api.SecretHelper) bool { return h.Name == ref.Helper }) {
		return nil, &Error{
			Code:    CodeNotFound,
			Message: "the daemon has no credential helper " + quoteText(ref.Helper),
			Hint:    "Install the program sandpit-credential-" + ref.Helper + " on the host, or select a different helper.",
		}
	}
	placeholder := rand.Text()
	if _, err := s.d.Client.PutCustomSecret(ctx, scope, name, placeholder, spec); err != nil {
		return nil, scrubWith(err, placeholder, "the daemon refused the new custom secret")
	}
	sec, err := s.d.Client.SetSecretHelper(ctx, scope, name, ref)
	if err != nil {
		err = scrubWith(scrubWith(err, ref.Key, helperRefused), placeholder, helperRefused)
		if derr := s.d.Client.DeleteSecret(ctx, scope, name); derr != nil {
			e := AsError(err)
			return nil, &Error{Code: e.Code, Message: e.Message, Hint: "The app cannot remove the new custom secret. Remove it on the Secrets screen."}
		}
		return nil, err
	}
	return sec, nil
}

// checkHelperRef checks a reference to a credential helper with the rules
// of the daemon. The error never contains the key.
func checkHelperRef(ref api.SecretHelperRef) error {
	if !validHelperName(ref.Helper) {
		return invalidf("the helper name must have 1 to %d lower case letters, digits and \"-\", and start with a letter or a digit", maxHelperName)
	}
	if !validHelperKey(ref.Key) {
		return invalidf("the key must have 1 to %d bytes of printable characters", maxHelperKey)
	}
	if c := ref.CacheSeconds; c != nil && *c != 0 && (*c < minHelperCache || *c > maxHelperCache) {
		return invalidf("the cache time must be 0, or from %d to %d seconds", minHelperCache, maxHelperCache)
	}
	return nil
}

// validHelperName tells if s is a valid helper name: 1 to 32 lower case
// letters, digits and "-", and the first character is a letter or a
// digit.
func validHelperName(s string) bool {
	if s == "" || len(s) > maxHelperName {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case c == '-' && i > 0:
		default:
			return false
		}
	}
	return true
}

// validHelperKey tells if s is a valid key: 1 to 4096 bytes of UTF-8 with
// printable characters only. A space is printable.
func validHelperKey(s string) bool {
	if s == "" || len(s) > maxHelperKey || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// checkSecret checks a scope, a name and a value. The error never contains
// the value.
func checkSecret(scope, name, value string) error {
	if err := checkSecretName(scope, name); err != nil {
		return err
	}
	if value == "" {
		return invalidf("the value is empty")
	}
	if len(value) > maxSecretValue {
		return invalidf("the value has more than %d bytes", maxSecretValue)
	}
	return nil
}

func checkSecretName(scope, name string) error {
	if err := checkID("scope", scope); err != nil {
		return err
	}
	return checkID("secret name", name)
}

// scrub makes sure that an error does not contain a secret value. The
// daemon never puts a value in an error, so this is a second line of
// defence. scrub looks in the full text of err and in the cleaned text,
// because the cleaned text can be cut before the value. It always returns
// the cleaned *Error: Wails also sends the Error text of the returned
// error to the front end, not only the result of MarshalError.
func scrub(err error, secret string) error {
	return scrubWith(err, secret, "the daemon refused the value")
}

// scrubWith is scrub with the message msg in place of an error text that
// contains the secret. The message must not contain a secret.
func scrubWith(err error, secret, msg string) error {
	if err == nil || secret == "" {
		return err
	}
	e := AsError(err)
	if strings.Contains(err.Error(), secret) || containsSecret(e.Message, secret) || containsSecret(e.Hint, secret) {
		return &Error{Code: e.Code, Message: msg}
	}
	return e
}

func containsSecret(text, secret string) bool {
	if text == "" {
		return false
	}
	c := cleanText(secret, maxSecretValue)
	return strings.Contains(text, secret) || (len(c) >= 4 && strings.Contains(text, c))
}
