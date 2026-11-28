package credentials

import (
	"errors"
	"io"
	"net/http"

	"github.com/itbm/sandpit/internal/secrets"
)

// This file holds the stubs of the implementation. Replace each stub.

var errMisuse = errors.New("credential misuse")

func services() []Service                                    { panic("unimplemented") }
func lookupService(string) (Service, bool)                   { panic("unimplemented") }
func newPlaceholder(string) string                           { panic("unimplemented") }
func newSandbox(string, []string) (*Sandbox, error)          { panic("unimplemented") }
func (s *Sandbox) env(secrets.Store) map[string]string       { panic("unimplemented") }
func (s *Sandbox) servicesWithSecret(secrets.Store) []string { panic("unimplemented") }
func (i *Injector) bound(*Sandbox, string) bool              { panic("unimplemented") }
func (i *Injector) prepare(*http.Request, *Sandbox, string, bool) (*Misuse, error) {
	panic("unimplemented")
}
func (i *Injector) scrubResponse(*http.Response, *Sandbox) { panic("unimplemented") }
func newReplacer(io.Reader, map[string]string) io.Reader   { panic("unimplemented") }
