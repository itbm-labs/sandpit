package mcpgw

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/gateway"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// fakeSandboxes is the sandbox manager of the Service tests.
type fakeSandboxes struct {
	mu       sync.Mutex
	byID     map[string]*sandbox.Sandbox
	removed  []string
	pulls    []string
	ensure   func(parent string, srv mcpdef.Server) (string, error)
	pullErr  error
	listedBy []map[string]string
}

func newFakeSandboxes(list ...*sandbox.Sandbox) *fakeSandboxes {
	f := &fakeSandboxes{byID: map[string]*sandbox.Sandbox{}}
	for _, sb := range list {
		f.add(sb)
	}
	return f
}

func (f *fakeSandboxes) add(sb *sandbox.Sandbox) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.byID[sb.ID] = sb
}

func (f *fakeSandboxes) drop(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.byID, id)
}

func (f *fakeSandboxes) Lookup(key string) (*sandbox.Sandbox, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if sb, ok := f.byID[key]; ok {
		c := *sb
		return &c, nil
	}
	for _, sb := range f.byID {
		if sb.Name == key {
			c := *sb
			return &c, nil
		}
	}
	return nil, &sandbox.Error{Code: sandbox.CodeNotFound, Message: "sandbox " + key + " not found"}
}

func (f *fakeSandboxes) List(_ context.Context, lf sandbox.ListFilter) []*sandbox.Sandbox {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listedBy = append(f.listedBy, lf.Labels)
	var out []*sandbox.Sandbox
	for _, sb := range f.byID {
		match := true
		for k, v := range lf.Labels {
			if sb.Labels[k] != v {
				match = false
			}
		}
		if match {
			c := *sb
			out = append(out, &c)
		}
	}
	return out
}

func (f *fakeSandboxes) Remove(_ context.Context, key string, force bool) (*sandbox.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !force {
		return nil, errors.New("remove without force")
	}
	f.removed = append(f.removed, key)
	delete(f.byID, key)
	return &sandbox.Operation{ID: "op-rm"}, nil
}

func (f *fakeSandboxes) PullTemplate(_ context.Context, ref string) (*sandbox.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pulls = append(f.pulls, ref)
	if f.pullErr != nil {
		return nil, f.pullErr
	}
	return &sandbox.Operation{ID: "op-pull"}, nil
}

func (f *fakeSandboxes) EnsureHelper(_ context.Context, parent string, srv mcpdef.Server) (string, error) {
	if f.ensure != nil {
		return f.ensure(parent, srv)
	}
	sb, err := f.Lookup(parent)
	if err != nil {
		return "", err
	}
	return f.HelperName(sb.Name, srv.Name), nil
}

func (f *fakeSandboxes) StartHelperProcess(context.Context, string, []string, map[string]string) (*sandbox.HelperProcess, error) {
	return nil, &sandbox.Error{Code: sandbox.CodeConflict, Message: "the helper sandbox does not run"}
}

func (f *fakeSandboxes) HelperName(parent, server string) string {
	if i := strings.LastIndexByte(server, '/'); i >= 0 {
		server = server[i+1:]
	}
	return parent + "-mcp-" + server
}

func (f *fakeSandboxes) state() (removed, pulls []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.removed), slices.Clone(f.pulls)
}

// serviceHarness is a Service on a definition file in a temporary
// directory.
type serviceHarness struct {
	t    *testing.T
	svc  *Service
	sbx  *fakeSandboxes
	path string
	bus  *events.Bus
	logs *syncBuffer

	mu      sync.Mutex
	forgot  []string
	options ServiceOptions
}

func newServiceHarness(t *testing.T, edit func(*ServiceOptions), list ...*sandbox.Sandbox) *serviceHarness {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mcp.yaml")
	defs, err := mcpdef.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	h := &serviceHarness{t: t, sbx: newFakeSandboxes(list...), path: path, bus: events.NewBus(1024), logs: &syncBuffer{}}
	opts := ServiceOptions{
		Definitions: defs,
		Sandboxes:   h.sbx,
		Secrets:     secrets.NewMemory(),
		Bus:         h.bus,
		Logger:      debugLogger(h.logs),
		Forget: func(id string) {
			h.mu.Lock()
			h.forgot = append(h.forgot, id)
			h.mu.Unlock()
		},
	}
	if edit != nil {
		edit(&opts)
	}
	h.options = opts
	svc, err := NewService(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	h.svc = svc
	return h
}

func (h *serviceHarness) forgotten() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.forgot)
}

func stdioServer(name, scope string) mcpdef.Server {
	return mcpdef.Server{Name: name, Scope: scope, Source: mcpdef.SourceUser, Enabled: true,
		Transport: mcpdef.TransportStdio, Command: []string{"npx", "-y", "server"}, Image: "ghcr.io/itbm-labs/sandpit/node:1"}
}

func TestNewServiceNeedsParts(t *testing.T) {
	if _, err := NewService(ServiceOptions{Sandboxes: newFakeSandboxes()}); err == nil {
		t.Error("a Service with no definitions")
	}
	defs, err := mcpdef.Open(filepath.Join(t.TempDir(), "mcp.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewService(ServiceOptions{Definitions: defs}); err == nil {
		t.Error("a Service with no sandbox manager")
	}
}

func TestServiceDefinitions(t *testing.T) {
	h := newServiceHarness(t, nil, &sandbox.Sandbox{ID: "id1", Name: "box", State: sandbox.StateRunning})
	s := h.svc

	remote := def("github")
	remote.Approved = false
	out, err := s.Put(remote)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Approved || out.CreatedAt.IsZero() || out.Key() != "global/github" {
		t.Errorf("put = %+v", out)
	}
	// A sandbox definition with the same name replaces the global one for
	// that sandbox only.
	local := def("github")
	local.Scope = "sandbox:box"
	local.URL = "https://other.example.test/mcp"
	if _, err := s.Put(local); err != nil {
		t.Fatal(err)
	}
	if s.Count() != 2 {
		t.Errorf("count = %d", s.Count())
	}
	all, err := s.List("", "")
	if err != nil || len(all) != 2 {
		t.Fatalf("list = %v, %v", all, err)
	}
	merged, err := s.List("", "box")
	if err != nil || len(merged) != 1 || merged[0].Scope != "box" {
		t.Errorf("list for box = %+v, %v", merged, err)
	}
	global, err := s.List("global", "box")
	if err != nil || len(global) != 0 {
		t.Errorf("global list for box = %+v, %v", global, err)
	}
	if got, err := s.List("global", ""); err != nil || len(got) != 1 || got[0].Scope != "global" {
		t.Errorf("global list = %+v, %v", got, err)
	}
	for _, tc := range []struct{ scope, sandbox, field string }{
		{"Bad Scope", "", "scope"},
		{"", "global", "sandbox"},
		{"", "-bad-", "sandbox"},
	} {
		_, err := s.List(tc.scope, tc.sandbox)
		var fe *mcpdef.FieldError
		if !errors.As(err, &fe) || fe.Field != tc.field {
			t.Errorf("list(%q, %q) = %v, want a field error of %s", tc.scope, tc.sandbox, err, tc.field)
		}
	}
	if got, err := s.Get("global", "github"); err != nil || got.URL != remote.URL {
		t.Errorf("get = %+v, %v", got, err)
	}
	if _, err := s.Get("global", "nope"); !errors.Is(err, mcpdef.ErrNotFound) {
		t.Errorf("get of a missing definition = %v", err)
	}

	// The checks of the request give ErrInvalid, never a FileError.
	bad := []struct {
		name  string
		srv   mcpdef.Server
		field string
	}{
		{"url", func() mcpdef.Server { d := def("x"); d.URL = "ftp://x"; return d }(), "url"},
		{"name", func() mcpdef.Server { d := def("x"); d.Name = "Bad"; return d }(), "name"},
		{"agent", func() mcpdef.Server { d := def("x"); d.Agents = []string{"nobody"}; return d }(), "agents"},
		{"image", func() mcpdef.Server { d := stdioServer("x", ""); d.Image = "not a ref!"; return d }(), "image"},
	}
	for _, tc := range bad {
		_, err := s.Put(tc.srv)
		var fe *mcpdef.FieldError
		var file *FileError
		if !errors.As(err, &fe) || fe.Field != tc.field || errors.As(err, &file) {
			t.Errorf("%s: put = %v, want a field error of %s", tc.name, err, tc.field)
		}
	}

	// A stdio server with a new image starts a pull. The same image does
	// not pull again.
	if _, err := s.Put(stdioServer("files", "")); err != nil {
		t.Fatal(err)
	}
	st := stdioServer("files", "")
	st.ToolPrefix = "f_"
	if _, err := s.Put(st); err != nil {
		t.Fatal(err)
	}
	if _, pulls := h.sbx.state(); !slices.Equal(pulls, []string{"ghcr.io/itbm-labs/sandpit/node:1"}) {
		t.Errorf("pulls = %q", pulls)
	}
	// A failed pull does not fail the put.
	h.sbx.mu.Lock()
	h.sbx.pullErr = &sandbox.Error{Code: sandbox.CodeInternal, Message: "no network"}
	h.sbx.mu.Unlock()
	st.Image = "ghcr.io/itbm-labs/sandpit/python:1"
	if _, err := s.Put(st); err != nil {
		t.Fatal(err)
	}

	// Approve and remove check the key first.
	for _, name := range []string{"Bad", ""} {
		if _, err := s.Approve("global", name); !errors.Is(err, mcpdef.ErrInvalid) {
			t.Errorf("approve %q = %v", name, err)
		}
		if _, err := s.Remove(context.Background(), "global", name); !errors.Is(err, mcpdef.ErrInvalid) {
			t.Errorf("remove %q = %v", name, err)
		}
	}
	if _, err := s.Approve("global", "nope"); !errors.Is(err, mcpdef.ErrNotFound) {
		t.Errorf("approve of a missing definition = %v", err)
	}
	if got, err := s.Approve("global", "github"); err != nil || !got.Approved {
		t.Errorf("approve = %+v, %v", got, err)
	}

	// Remove removes the helper sandboxes of the server, and only those.
	h.sbx.add(&sandbox.Sandbox{ID: "h1", Name: "box-mcp-files", Labels: map[string]string{sandbox.LabelMCPServer: "global/files"},
		Helper: &sandbox.HelperInfo{Kind: sandbox.HelperKindMCP, Parent: "box", Server: "global/files"}})
	h.sbx.add(&sandbox.Sandbox{ID: "h2", Name: "box-mcp-other", Labels: map[string]string{sandbox.LabelMCPServer: "global/other"},
		Helper: &sandbox.HelperInfo{Kind: sandbox.HelperKindMCP, Parent: "box", Server: "global/other"}})
	// A sandbox with the label but no helper data is not a helper.
	h.sbx.add(&sandbox.Sandbox{ID: "u1", Name: "user", Labels: map[string]string{sandbox.LabelMCPServer: "global/files"}})
	old, err := s.Remove(context.Background(), "global", "files")
	if err != nil || old.Key() != "global/files" {
		t.Fatalf("remove = %+v, %v", old, err)
	}
	if removed, _ := h.sbx.state(); !slices.Equal(removed, []string{"h1"}) {
		t.Errorf("removed sandboxes = %q", removed)
	}
	if _, err := s.Remove(context.Background(), "global", "files"); !errors.Is(err, mcpdef.ErrNotFound) {
		t.Errorf("second remove = %v", err)
	}
	// The log has the key of the definitions, and no URL path.
	logs := h.logs.String()
	for _, want := range []string{"MCP server definition saved", "MCP server definition approved", "MCP server definition removed", "global/github"} {
		if !strings.Contains(logs, want) {
			t.Errorf("the log has no %q", want)
		}
	}
	if strings.Contains(logs, "example.test/mcp") || strings.Contains(logs, `"-y"`) {
		t.Errorf("the log has a URL path or a command argument: %s", logs)
	}
}

func TestServiceFileError(t *testing.T) {
	h := newServiceHarness(t, nil)
	s := h.svc
	if _, err := s.Put(def("github")); err != nil {
		t.Fatal(err)
	}
	// A hand edit that is not valid.
	if err := os.WriteFile(h.path, []byte("version: 1\nservers:\n  - name: Bad\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	check := func(what string, err error) {
		t.Helper()
		var fe *FileError
		if !errors.As(err, &fe) || fe.Path != h.path || !errors.Is(err, mcpdef.ErrInvalid) {
			t.Errorf("%s = %v (%T), want a FileError of the file", what, err, err)
		}
		if err != nil && !strings.Contains(err.Error(), h.path) {
			t.Errorf("%s: the error has no path: %v", what, err)
		}
	}
	_, err := s.Put(def("other"))
	check("put", err)
	_, err = s.Approve("global", "github")
	check("approve", err)
	_, err = s.Remove(context.Background(), "global", "github")
	check("remove", err)
	// A reload keeps the old definitions.
	if err := s.Reload(); err == nil {
		t.Error("reload of a bad file")
	}
	if s.Count() != 1 {
		t.Errorf("count = %d", s.Count())
	}
	// The limit of a scope is not a file error.
	if err := os.Remove(h.path); err != nil {
		t.Fatal(err)
	}
	for i := range mcpdef.MaxServersPerScope {
		if _, err := s.Put(def("s" + itoa(i))); err != nil {
			t.Fatal(err)
		}
	}
	_, err = s.Put(def("one-more"))
	var fe *FileError
	if !errors.Is(err, mcpdef.ErrLimit) || errors.As(err, &fe) {
		t.Errorf("put over the limit = %v", err)
	}
}

// failingSecrets is a secret store that does not answer.
type failingSecrets struct{ secrets.Store }

func (failingSecrets) List() ([]secrets.Entry, error) {
	return nil, errors.New("the keychain is locked")
}
func (failingSecrets) Get(string, string) ([]byte, error) {
	return nil, errors.New("the keychain is locked")
}

// fakeLogins is an OAuthTokens with a login state and a remove.
type fakeLogins struct {
	mu      sync.Mutex
	state   string
	removed []string
	err     error
}

func (o *fakeLogins) Token(context.Context, mcpdef.Server) (string, error) {
	return "", errors.New("no token")
}
func (o *fakeLogins) Rejected(mcpdef.Server, string)  {}
func (o *fakeLogins) LoginState(mcpdef.Server) string { return o.state }
func (o *fakeLogins) RemoveLogin(_ context.Context, srv mcpdef.Server) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.removed = append(o.removed, srv.Key())
	return o.err
}

func TestServiceAuthStates(t *testing.T) {
	store := secrets.NewMemory()
	if err := store.Set(secrets.ScopeGlobal, "global-key", []byte("v1")); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("box", "box-key", []byte("v2")); err != nil {
		t.Fatal(err)
	}
	withSecret := func(scope, secret string) mcpdef.Server {
		d := def("x")
		d.Scope = scope
		d.Auth = mcpdef.Auth{Secret: secret}
		return d
	}
	oauth := def("o")
	oauth.Auth = mcpdef.Auth{OAuth: true}
	list := []mcpdef.Server{def("plain"), withSecret("global", "global-key"), withSecret("box", "global-key"),
		withSecret("box", "box-key"), withSecret("global", "box-key"), withSecret("global", "nope"), oauth}

	h := newServiceHarness(t, func(o *ServiceOptions) { o.Secrets = store })
	want := []string{AuthNone, AuthSecret, AuthSecret, AuthSecret, AuthMissing, AuthMissing, AuthLoginNeeded}
	if got := h.svc.AuthStates(list); !slices.Equal(got, want) {
		t.Errorf("auth states = %q, want %q", got, want)
	}

	// The OAuth login gives the state of a login.
	h = newServiceHarness(t, func(o *ServiceOptions) { o.Secrets = store; o.OAuth = &fakeLogins{state: AuthLoginExpired} })
	if got := h.svc.AuthStates([]mcpdef.Server{oauth}); got[0] != AuthLoginExpired {
		t.Errorf("oauth state = %q", got)
	}

	// A secret store that does not answer gives no state, and a log line
	// with no value.
	h = newServiceHarness(t, func(o *ServiceOptions) { o.Secrets = failingSecrets{store} })
	if got := h.svc.AuthStates(list); got[1] != "" || got[0] != AuthNone {
		t.Errorf("auth states with no store = %q", got)
	}
	if !strings.Contains(h.logs.String(), "cannot list the secrets") {
		t.Errorf("log: %s", h.logs.String())
	}
}

func TestServiceRemoveLogin(t *testing.T) {
	o := &fakeLogins{err: errors.New("the keychain is locked")}
	h := newServiceHarness(t, func(opts *ServiceOptions) { opts.OAuth = o })
	oauth := def("o")
	oauth.Auth = mcpdef.Auth{OAuth: true}
	for _, d := range []mcpdef.Server{oauth, def("plain")} {
		if _, err := h.svc.Put(d); err != nil {
			t.Fatal(err)
		}
		if _, err := h.svc.Remove(context.Background(), d.Scope, d.Name); err != nil {
			t.Fatalf("remove %s: %v", d.Name, err)
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if !slices.Equal(o.removed, []string{"global/o"}) {
		t.Errorf("logins removed = %q", o.removed)
	}
	if !strings.Contains(h.logs.String(), "cannot remove the OAuth login") {
		t.Errorf("no log line for the failed remove: %s", h.logs.String())
	}
}

func TestImplicitAllow(t *testing.T) {
	d := def("github")
	d.URL = "https://MCP.Example.test:8443/mcp"
	allow := implicitAllow(d)
	if allow == nil {
		t.Fatal("no implicit allow for an approved definition")
	}
	for _, tc := range []struct {
		host string
		port uint16
		ok   bool
	}{
		{"mcp.example.test", 8443, true},
		{"MCP.EXAMPLE.TEST.", 8443, true},
		{"mcp.example.test", 443, false},
		{"other.example.test", 8443, false},
		{"example.test", 8443, false},
	} {
		rule, ok := allow(tc.host, tc.port)
		if ok != tc.ok || (ok && rule != "mcp:global/github") {
			t.Errorf("allow(%s, %d) = %q, %v", tc.host, tc.port, rule, ok)
		}
	}
	ip := def("ip")
	ip.URL = "http://[2001:db8::1]:8080/mcp"
	if rule, ok := implicitAllow(ip)("[2001:db8::1]", 8080); !ok || rule != "mcp:global/ip" {
		t.Errorf("IPv6 allow = %q, %v", rule, ok)
	}
	waiting := def("github")
	waiting.Approved = false
	if implicitAllow(waiting) != nil {
		t.Error("an implicit allow for a definition that waits for approval")
	}
	if implicitAllow(stdioServer("files", "")) != nil {
		t.Error("an implicit allow for a stdio server")
	}
}

func TestNetworkError(t *testing.T) {
	denied := &gateway.UpstreamDenied{Host: "mcp.example.test", Port: 443,
		Decision: policy.Decision{RuleID: "builtin:default-deny", Reason: "no rule allows the host"}}
	err := networkError(&url.Error{Op: "Post", URL: "https://mcp.example.test/secret/path", Err: denied})
	if st := stateOf(err); st != StateDenied {
		t.Errorf("state of a denied request = %s", st)
	}
	if !strings.Contains(err.Error(), "Blocked by Sandpit policy") || strings.Contains(err.Error(), "/secret/path") {
		t.Errorf("denied text = %q", err)
	}

	err = networkError(&url.Error{Op: "Post", URL: "https://mcp.example.test/secret/path?key=v", Err: errors.New("connection refused")})
	if st := stateOf(err); st != StateFailed {
		t.Errorf("state = %s", st)
	}
	if !strings.Contains(err.Error(), "connection refused") || strings.Contains(err.Error(), "secret/path") || strings.Contains(err.Error(), "key=v") {
		t.Errorf("text = %q", err)
	}
	// A url.Error in a url.Error keeps no text.
	inner := &url.Error{Op: "Get", URL: "https://x.test/inner/path", Err: errors.New("eof")}
	err = networkError(&url.Error{Op: "Post", URL: "https://x.test/outer", Err: inner})
	if strings.Contains(err.Error(), "path") || strings.Contains(err.Error(), "outer") {
		t.Errorf("nested text = %q", err)
	}
	err = networkError(&url.Error{Op: "Post", URL: "https://x.test/p", Err: context.Canceled})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled request = %v", err)
	}
	err = networkError(&url.Error{Op: "Post", URL: "https://x.test/p", Err: context.DeadlineExceeded})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a request over its time = %v", err)
	}
}

// stateOf returns the state of an error, or StateFailed.
func stateOf(err error) State {
	var se StateError
	if errors.As(err, &se) {
		return se.State()
	}
	return StateFailed
}

// roundTripFunc is an http.RoundTripper.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestServiceTransport(t *testing.T) {
	var gotSandbox *gateway.Sandbox
	var gotImplicit gateway.ImplicitAllow
	h := newServiceHarness(t, func(o *ServiceOptions) {
		o.Transport = func(sb *gateway.Sandbox, implicit gateway.ImplicitAllow) http.RoundTripper {
			gotSandbox, gotImplicit = sb, implicit
			return roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, &url.Error{Op: "Get", URL: "https://x.test/hidden", Err: errors.New("no route to host")}
			})
		}
	})
	tr, err := h.svc.transport(testSandbox, def("github"))
	if err != nil || tr == nil {
		t.Fatalf("transport = %v, %v", tr, err)
	}
	if gotSandbox == nil || gotSandbox.Name != "box" || gotSandbox.ID != "id1" || gotSandbox.MCPToken != "" || gotSandbox.Creds != nil {
		t.Errorf("sandbox of the transport = %+v", gotSandbox)
	}
	if gotImplicit == nil {
		t.Error("no implicit allow")
	}
	req, _ := http.NewRequest(http.MethodGet, "https://x.test/hidden", nil)
	if _, err := tr.RoundTrip(req); err == nil || strings.Contains(err.Error(), "hidden") {
		t.Errorf("round trip error = %v", err)
	}
	// With no transport, the remote servers fail.
	h = newServiceHarness(t, nil)
	if tr, err := h.svc.transport(testSandbox, def("github")); tr != nil || err != nil {
		t.Errorf("transport with no option = %v, %v", tr, err)
	}
}

func TestServiceHandler(t *testing.T) {
	h := newServiceHarness(t, nil)
	tok := testSandbox.Token
	for _, sb := range []*gateway.Sandbox{
		nil,
		{ID: "id1", Name: "box", MCPToken: tok, NoMCP: true},
		{ID: "id1", Name: "box"},
		{ID: "", Name: "box", MCPToken: tok},
		{ID: "id1", Name: "", MCPToken: tok},
	} {
		if h.svc.Handler(sb) != nil {
			t.Errorf("a handler for %+v", sb)
		}
	}
	if h.svc.Handler(&gateway.Sandbox{ID: "id1", Name: "box", MCPToken: tok, Agent: "claude"}) == nil {
		t.Fatal("no handler for a sandbox with a token")
	}
	if h.svc.sandboxID("box") != "id1" {
		t.Errorf("served ID = %q", h.svc.sandboxID("box"))
	}
	if err := h.svc.Close(); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Close(); err != nil {
		t.Errorf("second close = %v", err)
	}
	if h.svc.Handler(&gateway.Sandbox{ID: "id1", Name: "box", MCPToken: tok}) != nil {
		t.Error("a handler after close")
	}
}

func TestServiceConnect(t *testing.T) {
	h := newServiceHarness(t, func(o *ServiceOptions) {
		o.Transport = func(*gateway.Sandbox, gateway.ImplicitAllow) http.RoundTripper { return http.DefaultTransport }
	})
	u, err := h.svc.connect(context.Background(), testSandbox, stdioServer("files", ""))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := u.(*stdioScrub); !ok {
		t.Errorf("stdio upstream = %T", u)
	}
	_ = u.Close()
	u, err = h.svc.connect(context.Background(), testSandbox, def("github"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := u.(*httpUpstream); !ok {
		t.Errorf("remote upstream = %T", u)
	}
	_ = u.Close()
	bad := def("x")
	bad.Transport = "carrier-pigeon"
	if _, err := h.svc.connect(context.Background(), testSandbox, bad); stateOf(err) != StateFailed || err == nil {
		t.Errorf("connect of an unknown transport = %v", err)
	}
}

func TestServiceHelperError(t *testing.T) {
	h := newServiceHarness(t, nil,
		&sandbox.Sandbox{ID: "id1", Name: "box", State: sandbox.StateRunning},
		&sandbox.Sandbox{ID: "id2", Name: "off", State: sandbox.StateStopped},
		&sandbox.Sandbox{ID: "id3", Name: "kits", State: sandbox.StateStarting})
	for _, tc := range []struct {
		parent string
		err    error
		state  State
		text   string
	}{
		{"id1", &sandbox.Error{Code: sandbox.CodeConflict, Message: "the helper stops"}, StateStarting, "the helper stops"},
		{"id2", &sandbox.Error{Code: sandbox.CodeConflict, Message: "the sandbox does not run"}, StateStopped, "does not run"},
		// The kits of the sandbox start, and a hook uses the server.
		{"id3", &sandbox.Error{Code: sandbox.CodeConflict, Message: "the helper stops"}, StateStarting, "the helper stops"},
		{"id3", &sandbox.Error{Code: sandbox.CodeNotFound, Message: "cannot pull the template x"}, StateFailed, "cannot pull"},
		{"gone", &sandbox.Error{Code: sandbox.CodeNotFound, Message: "no sandbox"}, StateStopped, "no sandbox"},
		{"id2", &sandbox.Error{Code: sandbox.CodeNotFound, Message: "no helper"}, StateStopped, "no helper"},
		// An image that is not found is a failure of the server, so the
		// server waits before the next start.
		{"id1", &sandbox.Error{Code: sandbox.CodeNotFound, Message: "cannot pull the template x"}, StateFailed, "cannot pull"},
		{"id1", &sandbox.Error{Code: sandbox.CodeInternal, Message: "disk\x1b[31m full"}, StateFailed, "disk [31m full"},
		{"id1", errors.New("plain"), StateFailed, "plain"},
	} {
		err := h.svc.helperError(tc.parent, tc.err)
		if stateOf(err) != tc.state || !strings.Contains(err.Error(), tc.text) {
			t.Errorf("helperError(%s, %v) = %v (%s), want %s with %q", tc.parent, tc.err, err, stateOf(err), tc.state, tc.text)
		}
	}

	// startStdio maps the errors of the sandbox manager.
	h.sbx.ensure = func(string, mcpdef.Server) (string, error) {
		return "", &sandbox.Error{Code: sandbox.CodeConflict, Message: "the sandbox does not run"}
	}
	_, err := h.svc.startStdio(context.Background(), Sandbox{ID: "id2", Name: "off"}, stdioServer("files", ""))
	if stateOf(err) != StateStopped {
		t.Errorf("start in a stopped sandbox = %v", err)
	}
	h.sbx.ensure = nil
	_, err = h.svc.startStdio(context.Background(), Sandbox{ID: "id1", Name: "box"}, stdioServer("files", ""))
	if stateOf(err) != StateStarting {
		t.Errorf("start with a helper that does not run = %v", err)
	}
	var gotHelper string
	var gotArgv []string
	h.svc.startProcess = func(_ context.Context, helper string, argv []string, _ map[string]string) (StdioProcess, error) {
		gotHelper, gotArgv = helper, argv
		return newFakeProc(), nil
	}
	p, err := h.svc.startStdio(context.Background(), Sandbox{ID: "id1", Name: "box"}, stdioServer("files", ""))
	if err != nil || p == nil {
		t.Fatalf("start = %v, %v", p, err)
	}
	if gotHelper != "box-mcp-files" || !slices.Equal(gotArgv, []string{"npx", "-y", "server"}) {
		t.Errorf("start in %s: %q", gotHelper, gotArgv)
	}
}

// stateEvent publishes a sandbox.state event.
func (h *serviceHarness) stateEvent(id, name, state string) {
	h.bus.Publish(events.Event{Type: events.TypeSandboxState, Sandbox: name,
		Data: map[string]string{"id": id, "name": name, "state": state}})
}

func TestServiceForgetsSandboxes(t *testing.T) {
	h := newServiceHarness(t, nil, &sandbox.Sandbox{ID: "id1", Name: "box", State: sandbox.StateRunning})
	s := h.svc
	local := def("github")
	local.Scope = "box"
	if _, err := s.Put(local); err != nil {
		t.Fatal(err)
	}
	if s.Handler(&gateway.Sandbox{ID: "id1", Name: "box", MCPToken: testSandbox.Token}) == nil {
		t.Fatal("no handler")
	}
	served := func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		_, ok := s.served["box"]
		return ok
	}

	// A start does not change the state. A stop drops the state, and
	// keeps the definitions.
	h.stateEvent("id1", "box", string(sandbox.StateStarting))
	h.stateEvent("id1", "box", string(sandbox.StateStopped))
	waitUntil(t, "the stop of the sandbox", func() bool { return !served() })
	if s.Count() != 1 || len(h.forgotten()) != 0 {
		t.Errorf("after the stop: %d definitions, forgot %q", s.Count(), h.forgotten())
	}

	// A remove of a sandbox that still has the name keeps the
	// definitions: the event is of an old sandbox.
	h.stateEvent("old-id", "box", "removed")
	waitUntil(t, "the gateway state of the old sandbox", func() bool { return slices.Contains(h.forgotten(), "old-id") })
	if s.Count() != 1 {
		t.Errorf("definitions of a sandbox that has the name = %d", s.Count())
	}

	// The remove of the sandbox removes the definitions of its scope.
	h.sbx.drop("id1")
	h.stateEvent("id1", "box", "removed")
	waitUntil(t, "the definitions of the removed sandbox", func() bool { return s.Count() == 0 })
	if !slices.Contains(h.forgotten(), "id1") {
		t.Errorf("forgot = %q", h.forgotten())
	}
	// Events that are not for the Service do nothing.
	h.bus.Publish(events.Event{Type: events.TypeSandboxState, Data: "not an object"})
	h.bus.Publish(events.Event{Type: events.TypeSandboxState, Data: map[string]string{"state": "removed"}})
}

func TestServiceForgetsLogins(t *testing.T) {
	o := &fakeLogins{}
	h := newServiceHarness(t, func(opts *ServiceOptions) { opts.OAuth = o },
		&sandbox.Sandbox{ID: "id1", Name: "box", State: sandbox.StateRunning})
	local := def("notes")
	local.Scope = "box"
	local.Auth = mcpdef.Auth{OAuth: true}
	global := def("other")
	global.Auth = mcpdef.Auth{OAuth: true}
	for _, d := range []mcpdef.Server{local, global, def("plain")} {
		if _, err := h.svc.Put(d); err != nil {
			t.Fatal(err)
		}
	}
	// The remove of the sandbox removes the OAuth logins of the
	// definitions of its scope, and only these.
	h.sbx.drop("id1")
	h.stateEvent("id1", "box", "removed")
	waitUntil(t, "the definitions of the removed sandbox", func() bool { return h.svc.Count() == 2 })
	waitUntil(t, "the OAuth login of the removed sandbox", func() bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		return len(o.removed) > 0
	})
	o.mu.Lock()
	defer o.mu.Unlock()
	if !slices.Equal(o.removed, []string{"box/notes"}) {
		t.Errorf("logins removed = %q", o.removed)
	}
}

func TestServiceSweep(t *testing.T) {
	h := newServiceHarness(t, func(o *ServiceOptions) { o.Bus = nil },
		&sandbox.Sandbox{ID: "id1", Name: "box", State: sandbox.StateRunning},
		&sandbox.Sandbox{ID: "id2", Name: "stopped", State: sandbox.StateStopped})
	s := h.svc
	for _, d := range []mcpdef.Server{def("a"), {Name: "b", Scope: "gone", Source: mcpdef.SourceUser, Enabled: true,
		Transport: mcpdef.TransportHTTP, URL: "https://b.example.test/mcp"}} {
		if _, err := s.Put(d); err != nil {
			t.Fatal(err)
		}
	}
	for _, sb := range []*gateway.Sandbox{
		{ID: "id1", Name: "box", MCPToken: testSandbox.Token},
		{ID: "id2", Name: "stopped", MCPToken: testSandbox.Token},
		{ID: "id3", Name: "gone", MCPToken: testSandbox.Token},
	} {
		if s.Handler(sb) == nil {
			t.Fatalf("no handler for %s", sb.Name)
		}
	}
	s.sweep()
	s.mu.Lock()
	names := slices.Sorted(func(yield func(string) bool) {
		for n := range s.served {
			if !yield(n) {
				return
			}
		}
	})
	s.mu.Unlock()
	if !slices.Equal(names, []string{"box"}) {
		t.Errorf("served after the sweep = %q", names)
	}
	if got := h.forgotten(); !slices.Equal(got, []string{"id3"}) {
		t.Errorf("forgot = %q", got)
	}
	if list, _ := s.List("gone", ""); len(list) != 0 {
		t.Errorf("definitions of a sandbox that is gone = %+v", list)
	}
	if s.Count() != 1 {
		t.Errorf("count = %d", s.Count())
	}
}

func TestServiceEvents(t *testing.T) {
	h := newServiceHarness(t, nil, &sandbox.Sandbox{ID: "id1", Name: "box", State: sandbox.StateRunning})
	sub := h.bus.SubscribeBuffered(events.Filter{Types: []string{events.TypeMCPServer}}, 16)
	defer sub.Close()
	h.svc.onState(StateChange{Sandbox: "box", Server: "global/github", State: StateFailed, Error: "bad\x1b[2J answer"})
	ev := <-sub.C
	data, ok := ev.Data.(events.MCPServerEvent)
	if !ok || ev.Sandbox != "box" || data.Sandbox != "id1" || data.Server != "github" || data.State != "failed" ||
		strings.ContainsRune(data.Error, 0x1b) {
		t.Errorf("event = %+v (%T)", ev, ev.Data)
	}
}

// helperSandboxes returns a parent sandbox and the helper sandbox of the
// stdio server "files", with a binding of the github service.
func helperSandboxes(t *testing.T, store secrets.Store) (parent, helper *sandbox.Sandbox, placeholder string) {
	t.Helper()
	creds, ph := githubSetup(t, store)
	parent = &sandbox.Sandbox{ID: "id1", Name: "box", State: sandbox.StateRunning}
	helper = &sandbox.Sandbox{ID: "h1", Name: "box-mcp-files", State: sandbox.StateRunning, Creds: creds,
		Helper: &sandbox.HelperInfo{Kind: sandbox.HelperKindMCP, Parent: "box", ParentID: "id1", Server: "global/files"}}
	return parent, helper, ph
}

func TestStdioScrub(t *testing.T) {
	store := secrets.NewMemory()
	parent, helper, placeholder := helperSandboxes(t, store)
	alerts := &alertLog{}
	h := newServiceHarness(t, func(o *ServiceOptions) {
		o.Secrets = store
		o.Injector = credentials.NewInjector(store)
	}, parent, helper)
	h.svc.audit = NewAuditor(AuditOptions{Alerts: alerts})
	leak := "token " + testRealGitHub
	inner := &fakeUpstream{
		tools: []*mcp.Tool{{Name: "read", Description: "reads " + testRealGitHub, InputSchema: map[string]any{"type": "object"}}},
		call: func(context.Context, *mcp.CallToolParams) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: leak}}}, nil
		},
	}
	sb := Sandbox{ID: "id1", Name: "box"}
	u := &stdioScrub{inner: inner, svc: h.svc, sb: sb, srv: stdioServer("files", "")}
	ctx := testCtx(t)

	r, err := u.CallTool(ctx, &mcp.CallToolParams{Name: "read"})
	if err != nil {
		t.Fatal(err)
	}
	if got := contentText(r.Content); got != "token "+placeholder {
		t.Errorf("result = %q, want the placeholder", got)
	}
	tl, err := u.ListTools(ctx, "")
	if err != nil || strings.Contains(tl.Tools[0].Description, testRealGitHub) {
		t.Errorf("tools = %+v, %v", tl, err)
	}
	if a := alerts.all(); len(a) != 1 || a[0].Sandbox != "box" {
		t.Errorf("alerts = %+v", a)
	}
	if strings.Contains(alerts.json(t), testRealGitHub) {
		t.Error("the alert has the value")
	}
	// The other methods pass through the check.
	if _, err := u.ListPrompts(ctx, ""); err != nil {
		t.Error(err)
	}
	if _, err := u.ListResources(ctx, ""); err != nil {
		t.Error(err)
	}
	if _, err := u.ListResourceTemplates(ctx, ""); err != nil {
		t.Error(err)
	}
	if u.Unwrap() != inner {
		t.Error("unwrap")
	}

	// An error of the server passes as it is.
	inner.call = func(context.Context, *mcp.CallToolParams) (*mcp.CallToolResult, error) { return nil, errTest("boom") }
	if _, err := u.CallTool(ctx, &mcp.CallToolParams{Name: "read"}); err == nil || err.Error() != "boom" {
		t.Errorf("error = %v", err)
	}
	inner.call = nil

	// A helper of another parent, or no helper, fails closed.
	other := *helper
	other.Helper = &sandbox.HelperInfo{Kind: sandbox.HelperKindMCP, Parent: "box", ParentID: "old-id", Server: "global/files"}
	h.sbx.add(&other)
	if _, err := u.CallTool(ctx, &mcp.CallToolParams{Name: "read"}); !errors.Is(err, errNoHelper) {
		t.Errorf("result of a helper of an old parent = %v", err)
	}
	h.sbx.drop("h1")
	if _, err := u.CallTool(ctx, &mcp.CallToolParams{Name: "read"}); !errors.Is(err, errNoHelper) {
		t.Errorf("result with no helper = %v", err)
	}

	// A secret store that does not answer fails closed.
	h.sbx.add(helper)
	h.svc.opts.Injector = credentials.NewInjector(failingSecrets{store})
	if _, err := u.CallTool(ctx, &mcp.CallToolParams{Name: "read"}); !errors.Is(err, errNoResultCheck) {
		t.Errorf("result with no secret store = %v", err)
	}

	// A helper with no binding and a daemon with no injector pass the
	// result as it is.
	bare := *helper
	bare.Creds = nil
	h.sbx.add(&bare)
	if r, err := u.CallTool(ctx, &mcp.CallToolParams{Name: "read"}); err != nil || contentText(r.Content) != "called read" {
		t.Errorf("result of a helper with no binding = %v, %v", r, err)
	}
	h.svc.opts.Injector = nil
	if _, err := u.CallTool(ctx, &mcp.CallToolParams{Name: "read"}); err != nil {
		t.Errorf("result with no injector = %v", err)
	}
}

func TestHelperRedactor(t *testing.T) {
	store := secrets.NewMemory()
	parent, helper, _ := helperSandboxes(t, store)
	h := newServiceHarness(t, func(o *ServiceOptions) {
		o.Secrets = store
		o.Injector = credentials.NewInjector(store)
	}, parent, helper)
	redact := h.svc.helperRedactor("box", "files")
	if got := redact("x " + testRealGitHub); strings.Contains(got, testRealGitHub) {
		t.Errorf("redacted text = %q", got)
	}
	if got := h.svc.helperRedactor("other", "files")("x " + testRealGitHub); got != "x "+testRealGitHub {
		t.Errorf("text of a sandbox with no helper = %q", got)
	}
	parent.Creds = helper.Creds
	h.sbx.add(parent)
	if got := h.svc.redactSandbox("box", "x "+testRealGitHub); strings.Contains(got, testRealGitHub) {
		t.Errorf("redacted audit text = %q", got)
	}
}

// TestServiceChanged checks the calls of ServiceOptions.Changed and Serves:
// only a definition that is approved and enabled, and that the agent can
// use, counts.
func TestServiceChanged(t *testing.T) {
	var scopes []string
	h := newServiceHarness(t, func(o *ServiceOptions) {
		o.Changed = func(scope string) { scopes = append(scopes, scope) }
	})
	s := h.svc
	if s.Serves("box", "gemini") {
		t.Error("a server with no definition")
	}
	srv := def("docs")
	srv.Scope = "box"
	srv.Agents = []string{"claude"}
	if _, err := s.Put(srv); err != nil {
		t.Fatal(err)
	}
	if s.Serves("box", "gemini") || !s.Serves("box", "claude") || s.Serves("other", "claude") {
		t.Error("Serves does not follow the scope and the agents of the definition")
	}
	srv.Enabled = false
	if _, err := s.Put(srv); err != nil {
		t.Fatal(err)
	}
	if s.Serves("box", "claude") {
		t.Error("a definition that is off counts")
	}
	if _, err := s.Put(def("all")); err != nil {
		t.Fatal(err)
	}
	if !s.Serves("other", "gemini") {
		t.Error("a global definition does not count")
	}
	if _, err := s.Remove(context.Background(), "box", "docs"); err != nil {
		t.Fatal(err)
	}
	if err := s.Reload(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"box", "box", "global", "box", "global"}; !slices.Equal(scopes, want) {
		t.Errorf("Changed calls %q, want %q", scopes, want)
	}
}
