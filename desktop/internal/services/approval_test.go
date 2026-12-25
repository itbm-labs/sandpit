package services

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// fakeQueue is a fake approval queue.
type fakeQueue struct {
	mu        sync.Mutex
	items     []ApprovalItem
	urls      map[string]string
	kinds     map[string]string
	ready     bool
	answered  []string
	dismissed []string
	fits      [][2]int
}

func (q *fakeQueue) FitWindow(content, view int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.fits = append(q.fits, [2]int{content, view})
}

func (q *fakeQueue) Snapshot() ApprovalQueue {
	q.mu.Lock()
	defer q.mu.Unlock()
	return ApprovalQueue{Items: slices.Clone(q.items), Tray: true, Shown: 2}
}

func (q *fakeQueue) Dismiss(id string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, ok := q.urls[id]; !ok && id != "alert-1" {
		return false
	}
	delete(q.urls, id)
	q.dismissed = append(q.dismissed, id)
	return true
}

func (q *fakeQueue) LoginURL(id string) (string, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	u, ok := q.urls[id]
	return u, ok
}

func (q *fakeQueue) Answered(id string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.answered = append(q.answered, id)
}

func (q *fakeQueue) ApprovalKind(id string) (string, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	k, ok := q.kinds[id]
	return k, ok
}

func (q *fakeQueue) AllowReady() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.ready
}

func testLoginURL(t *testing.T) string {
	t.Helper()
	p, ok := oauth.LookupProvider(oauth.ProviderAnthropic)
	if !ok {
		t.Fatal("no anthropic provider")
	}
	u, err := p.AuthorizeURL("http://localhost:45678/callback", "state-value-0123456789",
		oauth.PKCEChallenge("verifier-verifier-verifier-verifier-verifier-0123"))
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestApprovalQueueFallback(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	q, err := e.set.Approval.Queue(ctx)
	if err != nil || q.Items == nil || len(q.Items) != 0 {
		t.Fatalf("Queue = %+v, %v", q, err)
	}
	ssh := api.ApprovalKindSSHSign
	e.srv.Lock()
	e.srv.Approvals = []api.Approval{
		{Id: "ap0", Host: "example.com", Port: 443, Sandbox: "demo", State: api.ApprovalStatePending},
		{Id: "ap1", Kind: &ssh, Sandbox: "demo", State: api.ApprovalStatePending},
	}
	e.srv.Unlock()
	q, err = e.set.Approval.Queue(ctx)
	if err != nil || len(q.Items) != 2 {
		t.Fatalf("Queue = %+v, %v", q, err)
	}
	if it := q.Items[0]; it.ID != "ap0" || it.Kind != ItemNetwork || !it.Window || it.Approval == nil || it.Approval.Host != "example.com" {
		t.Errorf("item 0 = %+v", it)
	}
	if it := q.Items[1]; it.Kind != ItemSSHSign {
		t.Errorf("item 1 = %+v", it)
	}
	browser := api.ApprovalKindBrowser
	in := api.Approval{Id: "b", Kind: &browser, Browser: &api.BrowserApproval{Host: "example.com", Path: "/a", Url: "https://example.com/a?state=x"}}
	it := ItemForApproval(in)
	// The user must see the full URL that opens after an allow.
	if it.Kind != ItemBrowser || it.Approval.Browser.Url != in.Browser.Url || it.Approval.Browser.Host != "example.com" {
		t.Errorf("browser item = %+v, input %+v", it.Approval.Browser, in.Browser)
	}
	if it.Approval.Browser == in.Browser {
		t.Error("the item shares the browser data of the input")
	}
	// With no queue, Dismiss and OpenLogin find nothing.
	if err := e.set.Approval.Dismiss(ctx, "alert-1"); errCode(err) != CodeNotFound {
		t.Errorf("Dismiss = %v", err)
	}
	if err := e.set.Approval.OpenLogin(ctx, "login-1"); errCode(err) != CodeNotFound {
		t.Errorf("OpenLogin = %v", err)
	}
	if err := e.set.Approval.Dismiss(ctx, "bad id\x00"); errCode(err) != CodeInvalid {
		t.Errorf("Dismiss of a bad ID = %v", err)
	}
}

func TestApprovalQueueRules(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	fq := &fakeQueue{
		items: []ApprovalItem{{ID: "alert-1", Kind: ItemAlert, Alert: &ApprovalAlert{Kind: "x", Message: "m"}}},
		kinds: map[string]string{"ssh": ItemSSHSign, "web": ItemBrowser, "net": ItemNetwork},
		urls:  map[string]string{},
	}
	UseApprovalQueue(e.set.Approval, fq)
	e.srv.Lock()
	for _, id := range []string{"ssh", "web", "net"} {
		e.srv.Approvals = append(e.srv.Approvals, api.Approval{Id: id, Sandbox: "demo", State: api.ApprovalStatePending})
	}
	e.srv.Unlock()

	q, err := e.set.Approval.Queue(ctx)
	if err != nil || len(q.Items) != 1 || !q.Tray || q.Shown != 2 {
		t.Fatalf("Queue = %+v, %v", q, err)
	}
	// An allow just after the window shows is refused, a deny is not.
	if _, err := e.set.Approval.Answer(ctx, "net", "allow", "once"); errCode(err) != CodeConflict {
		t.Fatalf("early allow = %v", err)
	}
	fq.ready = true
	// always is refused for an SSH signature and a browser request.
	for _, id := range []string{"ssh", "web"} {
		if _, err := e.set.Approval.Answer(ctx, id, "allow", "always"); errCode(err) != CodeInvalid {
			t.Errorf("always for %s = %v", id, err)
		}
	}
	if _, err := e.set.Approval.Answer(ctx, "ssh", "allow", "sandbox"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.set.Approval.Answer(ctx, "web", "deny", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.set.Approval.Answer(ctx, "net", "allow", "always"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fq.answered, []string{"ssh", "web", "net"}) {
		t.Errorf("answered = %q", fq.answered)
	}
	e.srv.Lock()
	if a := e.srv.Answers["ssh"]; a.Scope == nil || *a.Scope != api.ApprovalAnswerScopeSandbox {
		t.Errorf("ssh answer = %+v", a)
	}
	e.srv.Unlock()
	// An answer that the daemon refuses does not change the queue.
	if _, err := e.set.Approval.Answer(ctx, "gone", "deny", ""); err == nil {
		t.Error("answer for an unknown approval")
	}
	if len(fq.answered) != 3 {
		t.Errorf("answered = %q", fq.answered)
	}

	if err := e.set.Approval.Dismiss(ctx, "alert-1"); err != nil {
		t.Fatal(err)
	}
	if err := e.set.Approval.Dismiss(ctx, "alert-2"); errCode(err) != CodeNotFound {
		t.Errorf("Dismiss of an unknown item = %v", err)
	}
}

func TestApprovalOpenLogin(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	good := testLoginURL(t)
	fq := &fakeQueue{urls: map[string]string{
		"login-1": good,
		"login-2": "https://example.com/oauth/authorize",
		"login-3": "http://claude.com/cai/oauth/authorize",
	}}
	UseApprovalQueue(e.set.Approval, fq)
	if err := e.set.Approval.OpenLogin(ctx, "login-1"); err != nil {
		t.Fatal(err)
	}
	if got := e.openedURLs(); !slices.Equal(got, []string{good}) {
		t.Fatalf("opened = %q", got)
	}
	for _, id := range []string{"login-2", "login-3"} {
		err := e.set.Approval.OpenLogin(ctx, id)
		if errCode(err) != CodeInvalid || strings.Contains(err.Error(), "example.com") || strings.Contains(err.Error(), "claude.com") {
			t.Errorf("OpenLogin(%s) = %v", id, err)
		}
	}
	if got := e.openedURLs(); len(got) != 1 {
		t.Fatalf("opened = %q", got)
	}
	// Each prompt goes away: the good one after it opens, the bad ones
	// after the check.
	if !slices.Equal(fq.dismissed, []string{"login-1", "login-2", "login-3"}) {
		t.Errorf("dismissed = %q", fq.dismissed)
	}
	if err := e.set.Approval.OpenLogin(ctx, "login-1"); errCode(err) != CodeNotFound {
		t.Errorf("second OpenLogin = %v", err)
	}
}

func TestCheckLoginURL(t *testing.T) {
	good := testLoginURL(t)
	if got, err := CheckLoginURL(good); err != nil || got != good {
		t.Fatalf("CheckLoginURL(good) = %q, %v", got, err)
	}
	for _, bad := range []string{
		"",
		"javascript:alert(1)",
		"http://claude.com/cai/oauth/authorize",
		strings.Replace(good, "https://", "https://user:pw@", 1),
		strings.Replace(good, "claude.com", "claude.com:8443", 1),
		good + "#frag",
		strings.Replace(good, "claude.com", "claude.com.evil.example", 1),
		strings.Replace(good, "response_type=code", "response_type=token", 1),
		"https://example.com/",
	} {
		if _, err := CheckLoginURL(bad); err == nil {
			t.Errorf("CheckLoginURL(%q) passed", bad)
		} else if bad != "" && strings.Contains(err.Error(), bad) {
			t.Errorf("the error quotes the URL: %v", err)
		}
	}
}

func TestApprovalFitWindow(t *testing.T) {
	e := newEnv(t)
	// With no queue, there is no window.
	if err := e.set.Approval.FitWindow(400, 340); err != nil {
		t.Errorf("FitWindow with no queue: %v", err)
	}
	q := &fakeQueue{}
	UseApprovalQueue(e.set.Approval, q)
	if err := e.set.Approval.FitWindow(461, 340); err != nil {
		t.Errorf("FitWindow: %v", err)
	}
	for _, bad := range [][2]int{{0, 340}, {-1, 340}, {maxPageHeight + 1, 340}, {400, -1}, {400, maxPageHeight + 1}} {
		if err := e.set.Approval.FitWindow(bad[0], bad[1]); err == nil {
			t.Errorf("FitWindow(%d, %d): no error", bad[0], bad[1])
		}
	}
	if want := [][2]int{{461, 340}}; !slices.Equal(q.fits, want) {
		t.Errorf("the queue got %v, want %v", q.fits, want)
	}
}
