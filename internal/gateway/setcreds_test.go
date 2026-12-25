package gateway

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/itbm-labs/sandpit/internal/credentials"
)

// TestSetCreds checks new credential bindings in a running sandbox: a
// connection that starts after SetCreds gets the value of the new binding,
// and a connection of before keeps its bindings.
func TestSetCreds(t *testing.T) {
	h := newHarness(t, testPolicy)
	all := h.sb.Creds
	github, err := credentials.NewSandbox(sandboxName, []string{"github"})
	if err != nil {
		t.Fatal(err)
	}
	h.sb.SetCreds(github)
	if got := h.sb.CurrentCreds(); got != github {
		t.Fatalf("CurrentCreds = %v after SetCreds", got)
	}
	var key atomic.Value
	h.upstreamTLS(ipAnthropic, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key.Store(r.Header.Get("X-Api-Key"))
		echo(w, r)
	}), "api.anthropic.com")
	ph := placeholder(h.sb, "anthropic")
	headers := map[string]string{"X-Api-Key": ph}
	ask := func(c *http.Client) (string, bool) {
		t.Helper()
		resp, body := get(t, c, "GET", "https://api.anthropic.com/v1/models", nil, headers)
		if resp.StatusCode != 200 {
			t.Fatalf("%d %s", resp.StatusCode, body)
		}
		v, _ := key.Load().(string)
		return v, signedBy(resp, h.gwRoots)
	}
	old := h.client(false)
	if v, intercepted := ask(old); v != ph || intercepted {
		t.Fatalf("with no binding, the server got the key %q, intercepted %v", v, intercepted)
	}
	h.sb.SetCreds(all)
	if v, intercepted := ask(h.client(false)); v != realAnthropic || !intercepted {
		t.Errorf("after SetCreds, the server got the key %q, intercepted %v", v, intercepted)
	}
	// The connection of before stays as it was.
	if v, intercepted := ask(old); v != ph || intercepted {
		t.Errorf("the old connection sent the key %q, intercepted %v", v, intercepted)
	}
}
