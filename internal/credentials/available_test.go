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
		"aws":        false,
		"github":     true,
		"google":     true,
		"groq":       true,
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
		// The error for a service that is not available is "comes in
		// phase N", so N must be a later phase.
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
	if !slices.Equal(avail, allPhase1) {
		t.Errorf("available services %v, want %v", avail, allPhase1)
	}
	if (Service{Name: "anthropic", Phase: 1}).Available() {
		t.Error("a Service that a caller makes is available")
	}
}

// TestUnavailableService checks each gate with a binding of a service that
// is not available, for example from the state file of a later version.
func TestUnavailableService(t *testing.T) {
	const (
		awsHost     = "bedrock-runtime.us-east-1.amazonaws.com"
		realAWS     = "REALAWSSECRETVALUE"
		placeholder = "AKIASANDPITaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	_, err := NewSandbox("x1", []string{"openai", "aws"})
	if err == nil || err.Error() != "credential service aws comes in phase 2 of the Sandpit roadmap" {
		t.Errorf("NewSandbox: err = %v", err)
	}

	store := newTestStore(t, map[string]string{"openai": realOpenAI, "aws": realAWS})
	ok, err := NewSandbox("my-sandbox", []string{"openai"})
	if err != nil {
		t.Fatal(err)
	}
	sb := &Sandbox{Name: ok.Name, Bindings: append(ok.Bindings, Binding{Service: "aws", Placeholder: placeholder})}

	env := sb.Env(store)
	if _, found := env["AWS_ACCESS_KEY_ID"]; found || env["OPENAI_API_KEY"] == "" {
		t.Errorf("Env = %v", env)
	}
	if got := sb.Services(store); !slices.Equal(got, []string{"openai"}) {
		t.Errorf("Services = %v", got)
	}

	inj := NewInjector(store)
	if inj.Bound(sb, awsHost) {
		t.Error("Bound: the host of a service that is not available is bound")
	}
	if !inj.Bound(sb, "api.openai.com") {
		t.Error("Bound: api.openai.com is not bound")
	}

	// The service does not own its hosts: the request stays as the guest
	// made it, and the real value is never written.
	req := httptest.NewRequest("POST", "https://"+awsHost+"/model/x/invoke", nil)
	req.Header.Set("X-Amz-Date", "20261128T000000Z")
	if m, err := inj.Prepare(req, sb, awsHost, true); err != nil || m != nil {
		t.Fatalf("Prepare: misuse %v, err %v", m, err)
	}
	if req.Header.Get("X-Amz-Date") != "20261128T000000Z" || req.Header.Get("Authorization") != "" {
		t.Errorf("Prepare changed the request: %v", req.Header)
	}
	// Its placeholder is still a value that must not leave the sandbox.
	req = httptest.NewRequest("POST", "https://"+awsHost+"/", nil)
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+placeholder+"/x")
	m, err := inj.Prepare(req, sb, awsHost, true)
	if err != nil || m == nil || m.Service != "aws" || m.Real {
		t.Errorf("Prepare with the placeholder: misuse %+v, err %v", m, err)
	}
	if m != nil && strings.Contains(m.Error(), placeholder) {
		t.Errorf("misuse error %q has the placeholder", m.Error())
	}
}
