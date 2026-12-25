package agents_test

import (
	"slices"
	"testing"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/credentials"
)

// TestCredential checks the credentials of the adapters against the
// services: the agent binds each service, and each adapter with an OAuth
// login offers it.
func TestCredential(t *testing.T) {
	for _, a := range agents.Builtin() {
		c, ok := a.Credential()
		if !ok {
			if a.Name != "shell" {
				t.Errorf("%s has no credential", a.Name)
			}
			continue
		}
		if len(c.Services) == 0 || c.KeyName == "" {
			t.Errorf("%s: no service or no name of the key: %+v", a.Name, c)
		}
		for _, s := range c.Services {
			svc, found := credentials.LookupService(s)
			if !found || !svc.Available() || !slices.Contains(a.Services, s) {
				t.Errorf("%s does not bind the service %s", a.Name, s)
			}
			for _, e := range svc.EnvVars {
				if slices.Contains(c.Env, e) {
					t.Errorf("%s: %s is a variable of the service %s, so it must not be in Env", a.Name, e, s)
				}
			}
			if c.LoginNote != "" && !a.UsesLogin(s) {
				t.Errorf("%s: a login note, but no login of %s", a.Name, s)
			}
		}
		if a.OAuth != nil && !a.UsesLogin(c.Services[0]) {
			t.Errorf("%s does not offer the login of %s", a.Name, a.OAuth.Service)
		}
		// A caller cannot change the table.
		c.Services[0] = "changed"
		if again, _ := a.Credential(); again.Services[0] == "changed" {
			t.Errorf("%s: the table changed", a.Name)
		}
	}
	if c, ok := agents.LoginCredential("google"); !ok || c.LoginNote == "" {
		t.Errorf("the login of google has no condition: %+v", c)
	}
	if c, ok := agents.LoginCredential("anthropic"); !ok || c.LoginNote != "" {
		t.Errorf("the login of anthropic: %v %+v", ok, c)
	}
	if _, ok := agents.LoginCredential("groq"); ok {
		t.Error("groq has a login")
	}
	if _, ok := (agents.Agent{Name: "nosuch"}).Credential(); ok {
		t.Error("an unknown agent has a credential")
	}
	if oc, _ := agents.Lookup("opencode"); oc.UsesLogin("anthropic") {
		t.Error("opencode uses an OAuth login")
	}
}
