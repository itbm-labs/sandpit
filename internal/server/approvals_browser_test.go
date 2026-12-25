package server

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/pkg/api"
)

type browserAnswer struct {
	allow bool
	scope string
	err   error
}

func (h *harness) askBrowser(ctx context.Context, rawURL string, login bool) chan browserAnswer {
	ch := make(chan browserAnswer, 1)
	go func() {
		a, sc, err := h.appr.AskBrowser(ctx, approvals.Request{
			Sandbox: "sb1",
			Process: &approvals.ProcessInfo{PID: 9, Command: "gh", User: "dev"},
			Browser: &approvals.BrowserRequest{URL: rawURL, Login: login},
		})
		ch <- browserAnswer{a, sc, err}
	}()
	return ch
}

func recvBrowserAnswer(t *testing.T, ch chan browserAnswer) browserAnswer {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(30 * time.Second):
		t.Fatal("AskBrowser did not return")
		return browserAnswer{}
	}
}

// A browser approval shows the full URL, its host and path, and the login
// flag. An allow answers the request of the BROWSER shim.
func TestBrowserApprovals(t *testing.T) {
	h := newHarness(t)
	const u = "https://github.com/login/device?code=1"
	ch := h.askBrowser(context.Background(), u, false)
	p := h.waitApprovals(1)[0]
	if p.Kind == nil || *p.Kind != api.ApprovalKindBrowser || p.Sandbox != "sb1" || p.State != api.ApprovalStatePending {
		t.Errorf("approval %+v", p)
	}
	b := p.Browser
	if b == nil || b.Url != u || b.Host != "github.com" || b.Path != "/login/device" || b.Login {
		t.Fatalf("browser %+v", b)
	}
	if p.Ssh != nil || p.Process == nil || deref(p.Process.Command) != "gh" {
		t.Errorf("approval %+v", p)
	}
	_, raw := h.do("GET", "/v1/approvals", nil)
	if !strings.Contains(string(raw), `"kind":"browser"`) || !strings.Contains(string(raw), `"login":false`) {
		t.Errorf("JSON %s", raw)
	}
	var ans api.Approval
	h.expect(http.StatusOK, "POST", "/v1/approvals/"+p.Id, map[string]any{"decision": "allow", "scope": "sandbox"}, &ans)
	if ans.State != api.ApprovalStateAllowed || ans.Browser == nil || ans.Browser.Url != u {
		t.Errorf("answer %+v", ans)
	}
	if r := recvBrowserAnswer(t, ch); !r.allow || r.scope != approvals.ScopeSandbox || r.err != nil {
		t.Errorf("AskBrowser = %+v", r)
	}

	// A login URL that needs an approval says so. A deny refuses it.
	ch = h.askBrowser(context.Background(), "https://claude.com/cai/oauth/authorize?state=x", true)
	p = h.waitApprovals(1)[0]
	if p.Browser == nil || !p.Browser.Login || p.Browser.Path != "/cai/oauth/authorize" {
		t.Fatalf("browser %+v", p.Browser)
	}
	// A browser answer adds no rule: "always" is not a scope of it, and a
	// deny answers this URL only.
	e := h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/approvals/"+p.Id,
		map[string]any{"decision": "allow", "scope": "always"})
	if !strings.Contains(e.Message, "browser approval takes the scope once or sandbox") || e.Hint == nil ||
		!strings.Contains(*e.Hint, `"sandbox"`) {
		t.Errorf("allow always: %+v", e)
	}
	e = h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/approvals/"+p.Id,
		map[string]any{"decision": "deny", "scope": "sandbox"})
	if !strings.Contains(e.Message, "this URL only") || e.Hint == nil || strings.Contains(*e.Hint, "policy deny network") {
		t.Errorf("deny sandbox: %+v", e)
	}
	h.expect(http.StatusOK, "POST", "/v1/approvals/"+p.Id, map[string]any{"decision": "deny"}, &ans)
	if r := recvBrowserAnswer(t, ch); r.allow || r.err != nil {
		t.Errorf("AskBrowser = %+v", r)
	}
	// A network approval has no browser data.
	if got := apiApproval(approvals.Pending{Kind: approvals.KindNetwork, Host: "example.com", Port: 443}); got.Browser != nil {
		t.Errorf("network approval with browser data %+v", got.Browser)
	}
}
