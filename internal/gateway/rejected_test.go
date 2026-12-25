package gateway

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/credhelper"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// alertsOf returns a function that gives the alerts of a kind so far.
func alertsOf(t *testing.T, bus *events.Bus, kind string) func() []events.Alert {
	t.Helper()
	ch, cancel := bus.Subscribe(events.Filter{})
	t.Cleanup(cancel)
	var got []events.Alert
	return func() []events.Alert {
		for {
			select {
			case ev := <-ch:
				if a, ok := ev.Data.(events.Alert); ok && a.Kind == kind {
					got = append(got, a)
				}
			case <-time.After(50 * time.Millisecond):
				return got
			}
		}
	}
}

// gitServer answers as github.com does for the public repository /pub.git
// and the private repository /priv.git: a bad credential gets 401, also for
// the public one. It keeps the requests as "method path auth".
type gitServer struct {
	mu   sync.Mutex
	good string // the password that works, or ""
	log  []string
}

func (s *gitServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	_, pass, auth := r.BasicAuth()
	s.mu.Lock()
	kind := "none"
	if auth {
		kind = "auth"
	}
	s.log = append(s.log, r.Method+" "+r.URL.Path+" "+kind)
	ok := !auth && strings.HasPrefix(r.URL.Path, "/pub.git/") || auth && s.good != "" && pass == s.good
	s.mu.Unlock()
	if !ok {
		w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
		http.Error(w, "bad credentials", http.StatusUnauthorized)
		return
	}
	_, _ = io.WriteString(w, "refs")
}

func (s *gitServer) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.log
	s.log = nil
	return out
}

// withRejections gives the gateway an injector that keeps the refused
// secrets.
func withRejections(x **credentials.Rejections) harnessOpt {
	return func(h *harness, o *Options) {
		*x = credentials.NewRejections(credentials.RejectionOptions{Bus: h.bus})
		o.Injector = credentials.NewInjectorOptions(credentials.InjectorOptions{Store: h.store, Rejections: *x})
	}
}

// TestRefusedCredential checks a server that answers 401 to a request with
// a credential of the gateway: the record tells the cause and the command,
// one alert goes out, and an accepted request removes the mark.
func TestRefusedCredential(t *testing.T) {
	var x *credentials.Rejections
	h := newHarness(t, testPolicy, withRejections(&x))
	alerts := alertsOf(t, h.bus, events.AlertCredentialRejected)
	h.upstreamTLS(ipAnthropic, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") == realAnthropic {
			http.Error(w, `{"type":"error","error":{"type":"authentication_error"}}`, http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, "ok")
	}), "api.anthropic.com")
	c := h.client(false)
	hdr := map[string]string{"X-Api-Key": placeholder(h.sb, "anthropic")}
	for range 3 {
		resp, body := get(t, c, "GET", "https://api.anthropic.com/v1/models", nil, hdr)
		if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(body, "authentication_error") {
			t.Fatalf("guest gets %d %q", resp.StatusCode, body)
		}
	}
	rec := h.waitRecord("401", func(r audit.Record) bool { return r.Status == 401 })
	if want := "The server refused the secret anthropic (global scope) with HTTP 401. To set a new value, run: sandpit secret set anthropic"; rec.Decision != "allow" || !strings.Contains(rec.Reason, want) {
		t.Errorf("record %+v", rec)
	}
	got := alerts()
	if len(got) != 1 || !strings.Contains(got[0].Message, "api.anthropic.com:443 refused the credential with HTTP 401") ||
		!strings.Contains(got[0].Message, "sandpit secret set anthropic") || got[0].Details["sandbox"] != sandboxName {
		t.Errorf("alerts %+v, want one", got)
	}
	if r, ok := x.Get(secrets.ScopeGlobal, "anthropic", time.Time{}); !ok || r.Status != 401 || r.Sandbox != sandboxName {
		t.Errorf("mark %+v, %v", r, ok)
	}
	if err := h.store.Set(secrets.ScopeGlobal, "anthropic", []byte("sk-ant-api03-NEWNEWNEWNEWNEWNEW")); err != nil {
		t.Fatal(err)
	}
	if resp, _ := get(t, c, "GET", "https://api.anthropic.com/v1/models", nil, hdr); resp.StatusCode != 200 {
		t.Errorf("new value: %d", resp.StatusCode)
	}
	if r, ok := x.Get(secrets.ScopeGlobal, "anthropic", time.Time{}); ok {
		t.Errorf("the mark %+v stays after an accepted request", r)
	}
}

// TestRefusedGitRead checks that a read of a public repository works when
// GitHub refuses the secret, that a private repository and a push do not
// change, and that a secret that works is always sent.
func TestRefusedGitRead(t *testing.T) {
	var x *credentials.Rejections
	h := newHarness(t, testPolicy, withRejections(&x))
	srv := &gitServer{}
	h.upstreamTLS("20.0.0.7", srv, "github.com")
	c := h.client(false)
	refs := func(repo, service string) (int, string) {
		resp, body := get(t, c, "GET", "https://github.com/"+repo+"/info/refs?service="+service, nil, nil)
		return resp.StatusCode, body
	}
	post := func(repo, service string) int {
		resp, _ := get(t, c, "POST", "https://github.com/"+repo+"/"+service, strings.NewReader("0000"), nil)
		return resp.StatusCode
	}
	check := func(name string, want ...string) {
		t.Helper()
		if got := srv.take(); strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s: the server got %q, want %q", name, got, want)
		}
	}

	if code, body := refs("pub.git", "git-upload-pack"); code != 200 || body != "refs" {
		t.Errorf("public repository: %d %q", code, body)
	}
	check("public repository", "GET /pub.git/info/refs auth", "GET /pub.git/info/refs none")
	if code := post("pub.git", "git-upload-pack"); code != 200 {
		t.Errorf("fetch from the public repository: %d", code)
	}
	check("fetch", "POST /pub.git/git-upload-pack none")
	rec := h.waitRecord("retry", func(r audit.Record) bool { return r.Host == "github.com" && r.Status == 200 && r.Method == "GET" })
	if !strings.Contains(rec.Reason, "refused the secret github") || !strings.Contains(rec.Reason, "again with no secret") ||
		!strings.HasSuffix(rec.Reason, "sandpit secret set github") {
		t.Errorf("record of the second try: %q", rec.Reason)
	}
	rec = h.waitRecord("drop", func(r audit.Record) bool { return r.Host == "github.com" && r.Method == "POST" })
	if !strings.Contains(rec.Reason, "with no secret, because the server refused") {
		t.Errorf("record of the POST: %q", rec.Reason)
	}

	if code, body := refs("priv.git", "git-upload-pack"); code != 401 || !strings.Contains(body, "bad credentials") {
		t.Errorf("private repository: %d %q", code, body)
	}
	check("private repository", "GET /priv.git/info/refs auth", "GET /priv.git/info/refs none")
	if code, _ := refs("pub.git", "git-receive-pack"); code != 401 {
		t.Errorf("push: %d", code)
	}
	check("push", "GET /pub.git/info/refs auth")
	if code := post("pub.git", "git-receive-pack"); code != 401 {
		t.Errorf("push: %d", code)
	}
	check("push", "POST /pub.git/git-receive-pack auth")

	// The same secret works again: the gateway sends it.
	srv.mu.Lock()
	srv.good = realGitHub
	srv.mu.Unlock()
	if code, _ := refs("priv.git", "git-upload-pack"); code != 200 {
		t.Errorf("good secret: %d", code)
	}
	if code := post("priv.git", "git-upload-pack"); code != 200 {
		t.Errorf("good secret, fetch: %d", code)
	}
	check("good secret", "GET /priv.git/info/refs auth", "POST /priv.git/git-upload-pack auth")
}

// helperErrStore fails the reads of some secrets with the error of a
// credential helper.
type helperErrStore struct {
	secrets.Store
	names map[string]error
}

func (s *helperErrStore) Get(scope, name string) ([]byte, error) {
	if err := s.names[name]; err != nil && scope == secrets.ScopeGlobal {
		return nil, &secrets.HelperError{Scope: scope, Name: name, Helper: "vault", Err: err}
	}
	return s.Store.Get(scope, name)
}

// TestFailedHelperOtherHosts checks that a credential helper that fails
// stops only the requests to the hosts of its secret (finding 16: each
// request of the sandbox failed).
func TestFailedHelperOtherHosts(t *testing.T) {
	h := newHarness(t, testPolicy, func(h *harness, o *Options) {
		o.Injector = credentials.NewInjector(&helperErrStore{Store: h.store, names: map[string]error{
			"anthropic": &credhelper.Error{Helper: "vault", Stderr: "secret detail of the host"},
		}})
	})
	h.upstreamTLS(ipAnthropic, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("the request reached the server") }), "api.anthropic.com")
	h.upstreamTLS(ipRules, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ok") }), "rules.example")
	srv := &gitServer{good: realGitHub}
	h.upstreamTLS("20.0.0.7", srv, "github.com")
	c := h.client(false)

	if resp, body := get(t, c, "GET", "https://rules.example/", nil, nil); resp.StatusCode != 200 || body != "ok" {
		t.Errorf("host with no secret: %d %q", resp.StatusCode, body)
	}
	if resp, _ := get(t, c, "GET", "https://github.com/priv.git/info/refs?service=git-upload-pack", nil, nil); resp.StatusCode != 200 {
		t.Errorf("host of another secret: %d", resp.StatusCode)
	}
	resp, body := get(t, c, "GET", "https://api.anthropic.com/v1/models", nil, nil)
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(body, "the credential helper vault did not give the secret anthropic (global scope)") ||
		!strings.Contains(body, "sandpit secret ls") || strings.Contains(body, "detail of the host") {
		t.Errorf("host of the secret: %d %q", resp.StatusCode, body)
	}
	rec := h.waitRecord("helper", func(r audit.Record) bool { return r.Status == http.StatusBadGateway })
	if !strings.Contains(rec.Reason, "The credential helper vault did not give the secret anthropic") {
		t.Errorf("record %q", rec.Reason)
	}

	// The placeholder of the secret is still a misuse at another host.
	if resp, body := get(t, c, "GET", "https://rules.example/", nil, map[string]string{"X-Key": placeholder(h.sb, "anthropic")}); resp.StatusCode != 403 || !strings.Contains(body, "credential misuse") {
		t.Errorf("misuse: %d %q", resp.StatusCode, body)
	}

	// Another error of the store still stops each request, because the
	// gateway knows no value.
	h2 := newHarness(t, testPolicy, func(h *harness, o *Options) {
		st := &switchStore{Store: h.store}
		st.fail.Store(true)
		o.Injector = credentials.NewInjector(st)
	})
	h2.upstreamTLS(ipRules, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("the request reached the server") }), "rules.example")
	if resp, _ := get(t, h2.client(false), "GET", "https://rules.example/", nil, nil); resp.StatusCode != http.StatusBadGateway {
		t.Errorf("failed store: %d", resp.StatusCode)
	}
}
