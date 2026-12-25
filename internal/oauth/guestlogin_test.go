package oauth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/itbm-labs/sandpit/internal/approvals"
)

// A sandbox has at most MaxGuestLogins forwards. A login URL with the port
// of an open forward keeps that forward.
func TestManagerLoginLimit(t *testing.T) {
	fx := newManagerFixture(t, nil)
	for _, port := range []string{"45001", "45002"} {
		if r := fx.m.HandleBrowser(context.Background(), anthropicLogin(t, "http://localhost:"+port+"/callback")); !r.Opened {
			t.Fatalf("port %s: %+v", port, r)
		}
	}
	r := fx.m.HandleBrowser(context.Background(), anthropicLogin(t, "http://localhost:45003/callback"))
	if r.Opened || !strings.Contains(r.Message, ErrTooManyLogins.Error()) {
		t.Fatalf("third login: %+v", r)
	}
	if n := len(fx.redir.callList()); n != 2 {
		t.Errorf("%d redirect calls, want 2", n)
	}
	// The same port again keeps its forward.
	if r := fx.m.HandleBrowser(context.Background(), anthropicLogin(t, "http://localhost:45001/callback")); !r.Opened {
		t.Fatalf("same port: %+v", r)
	}
	if n := len(fx.redir.callList()); n != 2 || fx.redir.count(45001) != 1 {
		t.Errorf("%d redirect calls and %d forwards, want 2 and 1", n, fx.redir.count(45001))
	}
	// Another sandbox has its own limit.
	other := anthropicLogin(t, "http://localhost:45003/callback")
	other.Sandbox = "box2"
	if r := fx.m.HandleBrowser(context.Background(), other); !r.Opened {
		t.Errorf("other sandbox: %+v", r)
	}
	fx.m.SandboxStopped("box2")
	fx.checkLog(t)
}

// Two URLs with the same port at the same time open one forward.
func TestManagerLoginSamePortConcurrent(t *testing.T) {
	fx := newManagerFixture(t, nil)
	fx.redir.gate = make(chan struct{})
	fx.redir.entered = make(chan struct{}, 4)
	req := anthropicLogin(t, "http://localhost:45678/callback")
	results := make(chan BrowserResult, 2)
	go func() { results <- fx.m.HandleBrowser(context.Background(), req) }()
	<-fx.redir.entered
	go func() { results <- fx.m.HandleBrowser(context.Background(), req) }()
	// The second call waits for the first forward.
	select {
	case r := <-results:
		t.Fatalf("a call returned before the forward opened: %+v", r)
	case <-time.After(50 * time.Millisecond):
	}
	close(fx.redir.gate)
	for range 2 {
		if r := <-results; !r.Opened {
			t.Errorf("result %+v", r)
		}
	}
	if n := len(fx.redir.callList()); n != 1 || fx.redir.count(45678) != 1 {
		t.Errorf("%d redirect calls and %d forwards, want 1 and 1", n, fx.redir.count(45678))
	}
}

// A sandbox that stops while its forward opens gets no forward.
func TestManagerStopWhileForwardOpens(t *testing.T) {
	fx := newManagerFixture(t, nil)
	fx.redir.gate = make(chan struct{})
	fx.redir.entered = make(chan struct{}, 4)
	results := make(chan BrowserResult, 1)
	go func() {
		results <- fx.m.HandleBrowser(context.Background(), anthropicLogin(t, "http://localhost:45678/callback"))
	}()
	<-fx.redir.entered
	fx.m.SandboxStopped("box")
	close(fx.redir.gate)
	r := <-results
	if r.Opened || !strings.Contains(r.Message, errLoginEnded.Error()) {
		t.Errorf("result %+v", r)
	}
	if fx.redir.count(45678) != 0 {
		t.Errorf("%d forwards after the stop, want 0", fx.redir.count(45678))
	}
	if got := fx.opener.opened(); len(got) != 0 {
		t.Errorf("opened %q after the stop", got)
	}
}

// The end of the context of the caller ends the wait for a forward.
func TestManagerForwardWaitCancelled(t *testing.T) {
	fx := newManagerFixture(t, nil)
	fx.redir.gate = make(chan struct{})
	defer close(fx.redir.gate)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	r := fx.m.HandleBrowser(ctx, anthropicLogin(t, "http://localhost:45678/callback"))
	if r.Opened || !strings.HasPrefix(r.Message, msgRedirect) {
		t.Errorf("result %+v", r)
	}
	if ports := fx.m.guestLoginPorts("box"); len(ports) != 0 {
		t.Errorf("logins %v", ports)
	}
}

// sleep waits for d of the fake clock, and then until the goroutines of the
// synctest bubble wait.
func sleep(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

// waitLog waits for a log line that contains want. The manager writes the
// line after it does the action, so the line can come a little later.
func waitLog(t *testing.T, fx *managerFixture, want string) {
	t.Helper()
	waitFor(t, "the log line "+want, func() bool { return strings.Contains(fx.logs.String(), want) })
}

// A forward closes when its login does not come in time, and the next
// login URL opens a new one.
func TestManagerLoginTimeout(t *testing.T) { synctest.Test(t, testManagerLoginTimeout) }

func testManagerLoginTimeout(t *testing.T) {
	fx := newManagerFixture(t, nil)
	if r := fx.m.HandleBrowser(context.Background(), anthropicLogin(t, "http://localhost:45678/callback")); !r.Opened {
		t.Fatalf("result %+v", r)
	}
	sleep(GuestLoginTimeout - 1)
	if n := fx.redir.count(45678); n != 1 {
		t.Errorf("forward count %d before the time limit, want 1", n)
	}
	sleep(1)
	if n := fx.redir.count(45678); n != 0 {
		t.Errorf("forward count %d, want 0", n)
	}
	if ports := fx.m.guestLoginPorts("box"); len(ports) != 0 {
		t.Errorf("logins %v after the time limit", ports)
	}
	if !strings.Contains(fx.logs.String(), "did not end in time") {
		t.Errorf("log %s", fx.logs.String())
	}
	if r := fx.m.HandleBrowser(context.Background(), anthropicLogin(t, "http://localhost:45678/callback")); !r.Opened {
		t.Fatalf("result %+v", r)
	}
	if n := len(fx.redir.callList()); n != 2 {
		t.Errorf("%d redirect calls, want 2", n)
	}
}

// After the gateway saves the login of the guest, the forward closes
// after the grace time, and the guest gets the agent files.
func TestManagerLoginDone(t *testing.T) { synctest.Test(t, testManagerLoginDone) }

func testManagerLoginDone(t *testing.T) {
	fx := newManagerFixture(t, nil)
	if r := fx.m.HandleBrowser(context.Background(), anthropicLogin(t, "http://localhost:45678/callback")); !r.Opened {
		t.Fatalf("result %+v", r)
	}
	if r := fx.m.HandleBrowser(context.Background(), anthropicLogin(t, "http://localhost:45679/callback")); !r.Opened {
		t.Fatalf("result %+v", r)
	}
	fx.m.guestLoginDone(GuestLogin{Sandbox: "box", Service: "anthropic", Provider: ProviderAnthropic, RedirectPort: 45678})
	select {
	case sb := <-fx.pushes:
		if sb != "box" {
			t.Errorf("agent files of %q", sb)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no push of the agent files")
	}
	sleep(GuestLoginGrace - 1)
	if fx.redir.count(45678) != 1 {
		t.Error("the forward closed before the end of the grace time")
	}
	sleep(1)
	if fx.redir.count(45678) != 0 {
		t.Error("the forward stays open after the grace time")
	}
	// The other login keeps its forward.
	if fx.redir.count(45679) != 1 {
		t.Error("the login of another port closed")
	}
	waitLog(t, fx, "after the login of the sandbox")

	// A login with no port of a forward (a manual redirect) closes the
	// forwards of the same provider. A failed push gives a warning.
	pushErr := errors.New("the sandbox does not run")
	fx.pushErr.Store(&pushErr)
	fx.m.guestLoginDone(GuestLogin{Sandbox: "box", Service: "anthropic", Provider: ProviderAnthropic})
	<-fx.pushes
	sleep(GuestLoginGrace)
	if fx.redir.count(45679) != 0 {
		t.Error("the forward of the provider stays open after the grace time")
	}
	waitLog(t, fx, "cannot send the agent files")
	fx.checkLog(t)

	// A login of another provider closes nothing.
	if r := fx.m.HandleBrowser(context.Background(), anthropicLogin(t, "http://localhost:45680/callback")); !r.Opened {
		t.Fatalf("result %+v", r)
	}
	fx.m.guestLoginDone(GuestLogin{Sandbox: "box", Service: "openai", Provider: ProviderOpenAI, RedirectPort: 1455})
	<-fx.pushes
	if ports := fx.m.guestLoginPorts("box"); len(ports) != 1 || ports[45680] {
		t.Errorf("logins %v", ports)
	}
}

// A login URL with the port of a login that is done starts the time limit
// of the forward again.
func TestManagerLoginAgainAfterDone(t *testing.T) { synctest.Test(t, testManagerLoginAgainAfterDone) }

func testManagerLoginAgainAfterDone(t *testing.T) {
	fx := newManagerFixture(t, nil)
	req := anthropicLogin(t, "http://localhost:45678/callback")
	if r := fx.m.HandleBrowser(context.Background(), req); !r.Opened {
		t.Fatalf("result %+v", r)
	}
	fx.m.guestLoginDone(GuestLogin{Sandbox: "box", Service: "anthropic", Provider: ProviderAnthropic, RedirectPort: 45678})
	<-fx.pushes
	if ports := fx.m.guestLoginPorts("box"); !ports[45678] {
		t.Fatalf("logins %v, want a done login", ports)
	}
	if r := fx.m.HandleBrowser(context.Background(), req); !r.Opened {
		t.Fatalf("result %+v", r)
	}
	if ports := fx.m.guestLoginPorts("box"); len(ports) != 1 || ports[45678] {
		t.Errorf("logins %v, want a new login", ports)
	}
	sleep(2 * GuestLoginGrace)
	if fx.redir.count(45678) != 1 {
		t.Error("the forward closed at the old grace time")
	}
	sleep(GuestLoginTimeout - 2*GuestLoginGrace)
	if fx.redir.count(45678) != 0 {
		t.Error("the forward stays open after the new time limit")
	}
}

// SandboxStopped closes the forwards, and forgets the browser grants and
// the rate count of the sandbox.
func TestManagerSandboxStopped(t *testing.T) {
	fx := newManagerFixture(t, nil)
	for _, port := range []string{"45001", "45002"} {
		if r := fx.m.HandleBrowser(context.Background(), anthropicLogin(t, "http://localhost:"+port+"/callback")); !r.Opened {
			t.Fatalf("port %s: %+v", port, r)
		}
	}
	fx.appr.set(true, approvals.ScopeSandbox, nil)
	other := BrowserRequest{Sandbox: "box", URL: "https://github.com/login/device?code=1"}
	if r := fx.m.HandleBrowser(context.Background(), other); !r.Opened {
		t.Fatalf("result %+v", r)
	}
	fx.m.SandboxStopped("box")
	if fx.redir.count(45001) != 0 || fx.redir.count(45002) != 0 {
		t.Errorf("forwards %d %d after the stop", fx.redir.count(45001), fx.redir.count(45002))
	}
	if ports := fx.m.guestLoginPorts("box"); len(ports) != 0 {
		t.Errorf("logins %v", ports)
	}
	if !strings.Contains(fx.logs.String(), "closed the redirect forwards") {
		t.Errorf("log %s", fx.logs.String())
	}
	// The grant went, so the next URL asks again.
	n := len(fx.appr.requests())
	if r := fx.m.HandleBrowser(context.Background(), other); !r.Opened {
		t.Fatalf("result %+v", r)
	}
	if len(fx.appr.requests()) != n+1 {
		t.Error("a grant stayed after the stop")
	}
	// A second stop does nothing.
	fx.m.SandboxStopped("box")
	if fx.redir.count(45001) != 0 {
		t.Error("a forward closed twice")
	}
}
