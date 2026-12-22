package services

import (
	"context"
	"strings"

	"github.com/itbm/sandpit/pkg/api"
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
	if err == nil || secret == "" {
		return err
	}
	e := AsError(err)
	if strings.Contains(err.Error(), secret) || containsSecret(e.Message, secret) || containsSecret(e.Hint, secret) {
		return &Error{Code: e.Code, Message: "the daemon refused the value"}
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
