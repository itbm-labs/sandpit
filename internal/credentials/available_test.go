package credentials

import (
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// TestAvailable checks the set of services that this version of Sandpit
// supports. Change the table only in the change that adds support for a
// service.
func TestAvailable(t *testing.T) {
	want := map[string]bool{
		"anthropic":  true,
		"aws":        true,
		"copilot":    true,
		"cursor":     true,
		"factory":    true,
		"github":     true,
		"google":     true,
		"groq":       true,
		"kiro":       true,
		"mistral":    true,
		"openai":     true,
		"openrouter": true,
		"xai":        true,
	}
	list := Services()
	if len(list) != len(want) {
		t.Errorf("%d services, want %d", len(list), len(want))
	}
	var avail []string
	for _, s := range list {
		w, ok := want[s.Name]
		if !ok {
			t.Errorf("%s: not in the table of the test", s.Name)
			continue
		}
		if s.Available() != w {
			t.Errorf("%s: available %v, want %v", s.Name, s.Available(), w)
		}
		// The services of phase 1 are always available, so a service that
		// is not available has a phase of 2 or more.
		if !s.Available() && s.Phase < 2 {
			t.Errorf("%s: not available, but phase %d", s.Name, s.Phase)
		}
		if l, ok := LookupService(s.Name); !ok || l.Available() != s.Available() {
			t.Errorf("LookupService(%s): available %v, want %v", s.Name, l.Available(), s.Available())
		}
		if s.Available() {
			avail = append(avail, s.Name)
		}
	}
	// Phase 2 adds aws, copilot and kiro to the services of phase 1. Phase
	// 4 adds cursor and factory.
	allAvailable := []string{"anthropic", "aws", "copilot", "cursor", "factory", "github", "google", "groq", "kiro", "mistral", "openai", "openrouter", "xai"}
	if !slices.Equal(avail, allAvailable) {
		t.Errorf("available services %v, want %v", avail, allAvailable)
	}
	if (Service{Name: "anthropic", Phase: 1}).Available() {
		t.Error("a Service that a caller makes is available")
	}
}

// withLaterService adds a service that is not available to the table of
// the package, for the test. All built-in services are available, so the
// tests of the gates need a service that this version does not support.
// The tests of this package do not run in parallel.
func withLaterService(t *testing.T) Service {
	t.Helper()
	svc := Service{
		Name:              "later",
		EnvVars:           []string{"LATER_API_KEY"},
		Hosts:             []string{"api.later.example"},
		Inject:            []InjectRule{{Kind: InjectBearer}},
		OwnedHeaders:      []string{"authorization"},
		PlaceholderFormat: "later-sandpit-%s",
		Phase:             9,
	}
	if _, ok := compiled[svc.Name]; ok {
		t.Fatalf("the table has a service %s", svc.Name)
	}
	compiled[svc.Name] = compileServices([]Service{svc})[svc.Name]
	t.Cleanup(func() { delete(compiled, svc.Name) })
	return svc
}

// TestUnavailableService checks each gate with a binding of a service that
// is not available, for example from the state file of a later version.
func TestUnavailableService(t *testing.T) {
	const (
		laterHost   = "api.later.example"
		realLater   = "REALLATERSECRETVALUE"
		placeholder = "later-sandpit-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	withLaterService(t)
	_, err := NewSandbox("x1", []string{"openai", "later"})
	if err == nil || err.Error() != "credential service later is not available in this version of Sandpit" {
		t.Errorf("NewSandbox: err = %v", err)
	}

	store := newTestStore(t, map[string]string{"openai": realOpenAI, "later": realLater})
	ok, err := NewSandbox("my-sandbox", []string{"openai"})
	if err != nil {
		t.Fatal(err)
	}
	if ok.EnsureServices([]string{"later"}) {
		t.Error("EnsureServices added a binding of a service that is not available")
	}
	sb := &Sandbox{Name: ok.Name, Bindings: append(ok.Bindings, Binding{Service: "later", Placeholder: placeholder})}

	env := sb.Env(store)
	if _, found := env["LATER_API_KEY"]; found || env["OPENAI_API_KEY"] == "" {
		t.Errorf("Env = %v", env)
	}
	if got := sb.Services(store); !slices.Equal(got, []string{"openai"}) {
		t.Errorf("Services = %v", got)
	}

	inj := NewInjector(store)
	if inj.Bound(sb, laterHost) {
		t.Error("Bound: the host of a service that is not available is bound")
	}
	if !inj.Bound(sb, "api.openai.com") {
		t.Error("Bound: api.openai.com is not bound")
	}

	// The service does not own its hosts: the request stays as the guest
	// made it, and the real value is never written.
	req := httptest.NewRequest("POST", "https://"+laterHost+"/v1/x", nil)
	req.Header.Set("X-Guest", "1")
	if m, err := inj.Prepare(req, sb, laterHost, true); err != nil || m != nil {
		t.Fatalf("Prepare: misuse %v, err %v", m, err)
	}
	if req.Header.Get("X-Guest") != "1" || req.Header.Get("Authorization") != "" {
		t.Errorf("Prepare changed the request: %v", req.Header)
	}
	// Its placeholder is still a value that must not leave the sandbox.
	req = httptest.NewRequest("POST", "https://"+laterHost+"/", nil)
	req.Header.Set("Authorization", "Bearer "+placeholder)
	m, err := inj.Prepare(req, sb, laterHost, true)
	if err != nil || m == nil || m.Service != "later" || m.Real {
		t.Errorf("Prepare with the placeholder: misuse %+v, err %v", m, err)
	}
	if m != nil && strings.Contains(m.Error(), placeholder) {
		t.Errorf("misuse error %q has the placeholder", m.Error())
	}
}
