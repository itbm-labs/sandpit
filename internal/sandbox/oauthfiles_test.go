package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/oauth"
)

// fakeOAuth is a fake of the OAuth hooks of the daemon.
type fakeOAuth struct {
	mu sync.Mutex
	// tokens are the placeholders by "sandbox/service".
	tokens map[string]oauth.GuestTokens
	// given has a key of tokens when GuestTokens returned its placeholders.
	given map[string]bool
	// err, when it is not nil, is the error of GuestTokens.
	err    error
	asked  []string
	forgot []string
}

func newFakeOAuth() *fakeOAuth {
	return &fakeOAuth{tokens: map[string]oauth.GuestTokens{}, given: map[string]bool{}}
}

func (f *fakeOAuth) set(sandbox, service string, t oauth.GuestTokens) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens[sandbox+"/"+service] = t
}

func (f *fakeOAuth) GuestTokens(sandbox, service string) (oauth.GuestTokens, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, sandbox+"/"+service)
	if f.err != nil {
		return oauth.GuestTokens{}, false, f.err
	}
	t, ok := f.tokens[sandbox+"/"+service]
	if ok {
		f.given[sandbox+"/"+service] = true
	}
	return t, ok, nil
}

func (f *fakeOAuth) Placeholders(sandbox string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for k, t := range f.tokens {
		if strings.HasPrefix(k, sandbox+"/") && f.given[k] {
			out = append(out, t.Placeholders()...)
		}
	}
	return out
}

func (f *fakeOAuth) HandleBrowser(context.Context, oauth.BrowserRequest) oauth.BrowserResult {
	return oauth.BrowserResult{Message: "not in this test"}
}

func (f *fakeOAuth) Forget(sandbox string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forgot = append(f.forgot, sandbox)
	for k := range f.tokens {
		if strings.HasPrefix(k, sandbox+"/") {
			delete(f.tokens, k)
			delete(f.given, k)
		}
	}
}

func (f *fakeOAuth) askedFor() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

func (f *fakeOAuth) forgotten() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.forgot)
}

// The placeholders of the tests. They are fake values in the forms of
// package oauth.
var (
	claudeTokens = oauth.GuestTokens{
		Access:    "sk-ant-oat01-sandpitTestAccessTestAccessTestAccessTestAcces",
		Refresh:   "sk-ant-ort01-sandpitTestRefreshTestRefreshTestRefreshTestRe",
		ExpiresAt: time.Date(2026, 12, 6, 15, 0, 0, 0, time.UTC),
		Scopes:    []string{"user:inference", "user:profile"},
		Account:   oauth.Account{Email: "user@example.com", ID: "00000000-0000-4000-8000-000000000001"},
	}
	codexTokens = oauth.GuestTokens{
		Access:  "eyJhbGciOiJub25lIn0.e30.sandpitTestAccessTestAccessTestAccessTestAcces",
		Refresh: "sandpitTestRefreshTestRefreshTestRefreshTestRe",
		ID:      "eyJhbGciOiJub25lIn0.e30.sandpitTestIdentityTestIdentityTestIdentityTe",
		Account: oauth.Account{ID: "acct-1"},
	}
)

// withOAuth gives the manager the fake OAuth hooks.
func withOAuth(f *fakeOAuth) envOpt {
	return func(_ *testEnv, o *Options) { o.OAuth = f }
}

// wantFiles returns the agent files of an adapter for tokens, as the
// manager sends them.
// oauthOnly returns the files that are not MCP files or setup files: the
// files with no field of guestproto.FeatureAgentFiles2 and no rule.
func oauthOnly(files []guestproto.AgentFile) []guestproto.AgentFile {
	var out []guestproto.AgentFile
	for _, f := range files {
		if !f.NeedsFiles2() && !f.NeedsFiles3() {
			out = append(out, f)
		}
	}
	return out
}

func wantFiles(t *testing.T, sb *Sandbox, tokens oauth.GuestTokens) []guestproto.AgentFile {
	t.Helper()
	ag, ok := agents.Lookup(sb.Agent)
	if !ok {
		t.Fatalf("no adapter %s", sb.Agent)
	}
	files, err := ag.AgentFiles(agentTokens(tokens))
	if err != nil {
		t.Fatal(err)
	}
	out := guestAgentFiles(files)
	for i := range out {
		if out[i].Marker != "" {
			// The API key of the same service belongs to Sandpit too.
			out[i].Owned = []string{keyPlaceholder(sb, ag.OAuth.Service)}
		}
	}
	return out
}

// TestOAuthTypeCopies checks that the plain copies of package agents have
// the fields of the types of package oauth and package guestproto, and
// that agentTokens and guestAgentFiles copy each field. A new field in
// one of these types must go into its copy and into the conversion.
func TestOAuthTypeCopies(t *testing.T) {
	fields := func(v any) []string {
		rt := reflect.TypeOf(v)
		out := make([]string, rt.NumField())
		for i := range out {
			out[i] = rt.Field(i).Name
		}
		return out
	}
	for _, tc := range []struct{ from, to any }{
		{oauth.GuestTokens{}, agents.GuestTokens{}},
		{oauth.Account{}, agents.GuestAccount{}},
		{agents.GuestFile{}, guestproto.AgentFile{}},
	} {
		if a, b := fields(tc.from), fields(tc.to); !slices.Equal(a, b) {
			t.Errorf("%T has the fields %q, but %T has %q", tc.from, a, tc.to, b)
		}
	}

	// sameFields tells if each field of b has the value of the field of
	// a with the same name. Structs other than time.Time compare field
	// by field.
	var sameFields func(a, b reflect.Value) bool
	sameFields = func(a, b reflect.Value) bool {
		for i := range b.NumField() {
			fb := b.Field(i)
			fa := a.FieldByName(b.Type().Field(i).Name)
			if !fa.IsValid() {
				return false
			}
			if fb.Kind() == reflect.Struct && fb.Type() != reflect.TypeFor[time.Time]() {
				if !sameFields(fa, fb) {
					return false
				}
				continue
			}
			if !reflect.DeepEqual(fa.Interface(), fb.Interface()) {
				return false
			}
		}
		return true
	}
	tokens := oauth.GuestTokens{
		Access: "access", Refresh: "refresh", ID: "id",
		ExpiresAt: time.Date(2026, 12, 6, 15, 0, 0, 0, time.UTC),
		Scopes:    []string{"a", "b"},
		Account:   oauth.Account{Email: "e", ID: "i", OrgID: "oi", OrgName: "on", Plan: "p", Tier: "t"},
	}
	if got := agentTokens(tokens); !sameFields(reflect.ValueOf(tokens), reflect.ValueOf(got)) {
		t.Errorf("agentTokens: the account %+v became %+v", tokens.Account, got.Account)
	}
	file := agents.GuestFile{Path: "p", Merge: map[string]json.RawMessage{"k": json.RawMessage("1")}, KeepIfSet: true, Marker: "m", Mode: 0o600,
		Format: guestproto.AgentFileFormatTOMLTable, Under: "u", OwnedPrefix: "o"}
	if got := guestAgentFiles([]agents.GuestFile{file}); len(got) != 1 || !sameFields(reflect.ValueOf(file), reflect.ValueOf(got[0])) {
		t.Errorf("guestAgentFiles = %+v", got)
	}
}

// TestOAuthStartConfig checks the guest config of a start with OAuth
// hooks: Config.Files has the files of the adapter, and the BROWSER shim
// is on, with BROWSER before the adapter and user variables.
func TestOAuthStartConfig(t *testing.T) {
	f := newFakeOAuth()
	te := newTestEnv(t, withOAuth(f))
	f.set("claude-app", "anthropic", claudeTokens)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "app"), Start: true})
	g := te.drv.spec(sb.ID).Guest
	if !g.Browser {
		t.Error("Config.Browser is false")
	}
	if g.Env["BROWSER"] != guestproto.BrowserShim {
		t.Errorf("BROWSER = %q, want %q", g.Env["BROWSER"], guestproto.BrowserShim)
	}
	want := wantFiles(t, sb, claudeTokens)
	if len(want) != 2 {
		t.Fatalf("%d files from the adapter, want 2", len(want))
	}
	gotJSON, _ := json.Marshal(oauthOnly(g.Files))
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Errorf("Config.Files =\n%s\nwant\n%s", gotJSON, wantJSON)
	}
	if err := guestproto.ValidateAgentFiles(g.Files); err != nil {
		t.Error(err)
	}
	if len(g.Files) != 5 || g.Files[2].Under != "mcpServers" || !g.Files[3].NeedsFiles3() || !g.Files[4].NeedsFiles3() {
		t.Errorf("the OAuth files do not come first, with the MCP file and the setup files after them: %d files", len(g.Files))
	}
	if !slices.Contains(f.askedFor(), "claude-app/anthropic") {
		t.Errorf("GuestTokens calls %q", f.askedFor())
	}
	// The guest config goes to the guest as JSON, with the files and the
	// shim.
	b, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	var back guestproto.Config
	if err := json.Unmarshal(b, &back); err != nil || !back.Browser || len(oauthOnly(back.Files)) != 2 || back.Files[1].Marker != agents.FileMarker {
		t.Errorf("config JSON round trip: %v %+v", err, back.Files)
	}

	// A user variable wins over the shim, and the shim setting turns it
	// off at the next start. The files stay.
	te.mustOp(te.m.Stop(bg, sb.Name, 0))
	te.setSettings(func(s *config.Settings) { off := false; s.OAuth.BrowserShim = &off })
	te.mustOp(te.m.Start(bg, sb.Name))
	g = te.drv.spec(sb.ID).Guest
	if g.Browser || g.Env["BROWSER"] != "" {
		t.Errorf("shim off: Browser %v, BROWSER %q", g.Browser, g.Env["BROWSER"])
	}
	if len(oauthOnly(g.Files)) != 2 {
		t.Errorf("shim off: %d files, want 2", len(oauthOnly(g.Files)))
	}
	te.setSettings(func(s *config.Settings) { s.OAuth.BrowserShim = nil })
	op, err := te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "web"), Start: true, Env: map[string]string{"BROWSER": "/usr/bin/true"}})
	o := te.mustOp(op, err)
	g = te.drv.spec(o.Sandbox.ID).Guest
	if !g.Browser || g.Env["BROWSER"] != "/usr/bin/true" {
		t.Errorf("user BROWSER: Browser %v, BROWSER %q", g.Browser, g.Env["BROWSER"])
	}
	// No login for that sandbox: no files.
	if len(oauthOnly(g.Files)) != 0 {
		t.Errorf("no login: files %+v", oauthOnly(g.Files))
	}
}

// TestOAuthStartCodex checks the files of the codex adapter. The test
// template of codex binds openai. A create with no start does not ask for
// the placeholders.
func TestOAuthStartCodex(t *testing.T) {
	f := newFakeOAuth()
	te := newTestEnv(t, withOAuth(f))
	f.set("codex-app", "openai", codexTokens)
	sb := te.create(CreateRequest{Agent: "codex", Workspace: workspaceDir(t, "app")})
	if calls := f.askedFor(); len(calls) != 0 {
		t.Errorf("GuestTokens calls at a create with no start: %q", calls)
	}
	te.mustOp(te.m.Start(bg, sb.Name))
	if calls := f.askedFor(); !slices.Equal(calls, []string{"codex-app/openai"}) {
		t.Errorf("GuestTokens calls at the start: %q", calls)
	}
	g := te.drv.spec(sb.ID).Guest
	if files := oauthOnly(g.Files); len(files) != 1 || files[0].Path != ".codex/auth.json" || files[0].Mode != 0o600 {
		t.Fatalf("Config.Files %+v", files)
	}
	var tokens struct {
		AccessToken string `json:"access_token"`
		IDToken     string `json:"id_token"`
	}
	if err := json.Unmarshal(g.Files[0].Merge["tokens"], &tokens); err != nil || tokens.AccessToken != codexTokens.Access || tokens.IDToken != codexTokens.ID {
		t.Errorf("tokens %+v, %v", tokens, err)
	}
}

// TestOAuthStartNoFiles checks the starts that get no agent files: no
// hooks, an agent with no OAuth adapter, a sandbox that does not bind the
// service, tokens that the adapter refuses, and an error of the hooks.
func TestOAuthStartNoFiles(t *testing.T) {
	t.Run("no hooks", func(t *testing.T) {
		te := newTestEnv(t)
		sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "app"), Start: true})
		g := te.drv.spec(sb.ID).Guest
		if g.Browser || len(oauthOnly(g.Files)) != 0 {
			t.Errorf("Browser %v, files %+v", g.Browser, oauthOnly(g.Files))
		}
		if _, ok := g.Env["BROWSER"]; ok {
			t.Errorf("BROWSER = %q with no hooks", g.Env["BROWSER"])
		}
		if err := te.m.PushAgentFiles(bg, sb.Name); err != nil {
			t.Errorf("push with no hooks: %v", err)
		}
	})
	t.Run("shell", func(t *testing.T) {
		f := newFakeOAuth()
		te := newTestEnv(t, withOAuth(f))
		f.set("shell-app", "github", claudeTokens)
		sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "app"), Start: true})
		g := te.drv.spec(sb.ID).Guest
		if len(g.Files) != 0 || len(f.askedFor()) != 0 {
			t.Errorf("files %+v, GuestTokens calls %q", g.Files, f.askedFor())
		}
		// The shim does not depend on the agent.
		if !g.Browser || g.Env["BROWSER"] != guestproto.BrowserShim {
			t.Errorf("Browser %v, BROWSER %q", g.Browser, g.Env["BROWSER"])
		}
	})
	t.Run("no binding", func(t *testing.T) {
		f := newFakeOAuth()
		te := newTestEnv(t, withOAuth(f))
		sb := &Sandbox{Name: "x", Agent: "claude"}
		if files, xerr := te.mi.agentFiles(sb); files != nil || xerr != nil || len(f.askedFor()) != 0 {
			t.Errorf("files %v, error %v, calls %q", files, xerr, f.askedFor())
		}
	})
	t.Run("refused tokens", func(t *testing.T) {
		f := newFakeOAuth()
		te := newTestEnv(t, withOAuth(f))
		noID := codexTokens
		noID.ID = ""
		f.set("codex-app", "openai", noID)
		sb := te.create(CreateRequest{Agent: "codex", Workspace: workspaceDir(t, "app"), Start: true})
		if g := te.drv.spec(sb.ID).Guest; len(oauthOnly(g.Files)) != 0 {
			t.Errorf("files %+v", oauthOnly(g.Files))
		}
		err := te.m.PushAgentFiles(bg, sb.Name)
		e := wantCode(t, err, CodeInternal)
		if strings.Contains(e.Message, codexTokens.Access) || strings.Contains(e.Message, noID.Refresh) {
			t.Errorf("the error has a placeholder: %s", e.Message)
		}
	})
	t.Run("hook error", func(t *testing.T) {
		f := newFakeOAuth()
		f.err = errors.New("the state file is broken\x1b[2J")
		te := newTestEnv(t, withOAuth(f))
		sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "app"), Start: true})
		if g := te.drv.spec(sb.ID).Guest; len(oauthOnly(g.Files)) != 0 {
			t.Errorf("files %+v", oauthOnly(g.Files))
		}
		e := wantCode(t, te.m.PushAgentFiles(bg, sb.Name), CodeUnavailable)
		if strings.Contains(e.Message, "\x1b") || !strings.Contains(e.Message, "the state file is broken") {
			t.Errorf("message %q", e.Message)
		}
	})
}

// filesDriver is the fake driver with a guest agent that also serves
// guestproto.OpAgentFiles. It passes the other requests to the fake guest.
type filesDriver struct {
	*fakeDriver
	mu    sync.Mutex
	calls [][]guestproto.AgentFile
	// fail, when it is not empty, is the error of each OpAgentFiles call.
	fail string
}

func (d *filesDriver) DialGuest(_ context.Context, id string) (net.Conn, error) {
	d.guestDials.Add(1)
	d.fakeDriver.mu.Lock()
	defer d.fakeDriver.mu.Unlock()
	b := d.boxes[id]
	if b == nil || !b.running {
		return nil, backend.ErrNotRunning
	}
	c1, c2 := net.Pipe()
	b.conns = append(b.conns, c2)
	h := &filesGuest{d: d, g: b.guest}
	go func() {
		_ = guestproto.Serve(c2, h)
		c2.Close()
	}()
	return c1, nil
}

func (d *filesDriver) pushes() [][]guestproto.AgentFile {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.calls)
}

// filesGuest serves OpAgentFiles and passes the other requests to the
// fake guest.
type filesGuest struct {
	d *filesDriver
	g *fakeGuest
}

func (h *filesGuest) Serve(req guestproto.Request, st net.Conn) {
	if req.Op != guestproto.OpAgentFiles {
		h.g.Serve(req, st)
		return
	}
	defer st.Close()
	h.d.mu.Lock()
	h.d.calls = append(h.d.calls, req.Files)
	fail := h.d.fail
	h.d.mu.Unlock()
	if err := guestproto.ValidateAgentFiles(req.Files); err != nil {
		fail = err.Error()
	}
	if fail != "" {
		_ = guestproto.WriteJSON(st, guestproto.Response{Error: fail})
		return
	}
	_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
}

// withFilesDriver replaces the fake driver with a filesDriver.
func withFilesDriver(d *filesDriver) envOpt {
	return func(te *testEnv, o *Options) {
		d.fakeDriver = te.drv
		o.Drivers = map[string]backend.Driver{"gvisor": d}
	}
}

// TestPushAgentFiles checks the push of the agent files to a running
// sandbox: the guest gets one OpAgentFiles call with the files of the
// adapter. A stopped sandbox, a sandbox with no login and an old guest
// agent get no call.
func TestPushAgentFiles(t *testing.T) {
	f := newFakeOAuth()
	d := &filesDriver{}
	te := newTestEnv(t, withOAuth(f), withFilesDriver(d))
	sb := startWithFeatures(te, "app", guestproto.FeaturePortForward, guestproto.FeatureAgentFiles)

	// No login yet: no call.
	if err := te.m.PushAgentFiles(bg, sb.Name); err != nil {
		t.Fatal(err)
	}
	if n := len(d.pushes()); n != 0 {
		t.Fatalf("%d calls with no login", n)
	}

	// A login on the host: the running sandbox gets the files at once.
	f.set(sb.Name, "anthropic", claudeTokens)
	if err := te.m.PushAgentFiles(bg, sb.ID); err != nil {
		t.Fatal(err)
	}
	calls := d.pushes()
	if len(calls) != 1 {
		t.Fatalf("%d calls, want 1", len(calls))
	}
	gotJSON, _ := json.Marshal(calls[0])
	wantJSON, _ := json.Marshal(wantFiles(t, sb, claudeTokens))
	if string(gotJSON) != string(wantJSON) {
		t.Errorf("files =\n%s\nwant\n%s", gotJSON, wantJSON)
	}

	// The guest agent fails: the error has its text, cleaned.
	d.mu.Lock()
	d.fail = "~/.claude/.credentials.json: the file is a symbolic link\x1b[2J"
	d.mu.Unlock()
	e := wantCode(t, te.m.PushAgentFiles(bg, sb.Name), CodeUnavailable)
	if !strings.Contains(e.Message, "symbolic link") || strings.Contains(e.Message, "\x1b") || !strings.Contains(e.Hint, "sandpit logs "+sb.Name) {
		t.Errorf("error %q, hint %q", e.Message, e.Hint)
	}
	d.mu.Lock()
	d.fail = ""
	d.mu.Unlock()

	// An old guest agent: an error with a hint, and no call.
	old := startWithFeatures(te, "old", guestproto.FeaturePortForward)
	f.set(old.Name, "anthropic", claudeTokens)
	before := len(d.pushes())
	e = wantCode(t, te.m.PushAgentFiles(bg, old.Name), CodeUnavailable)
	if !strings.Contains(e.Hint, "sandpit stop "+old.Name) {
		t.Errorf("hint %q", e.Hint)
	}
	if n := len(d.pushes()); n != before {
		t.Errorf("%d calls to an old guest agent", n-before)
	}

	// A stopped sandbox: no error and no call. The next start has the
	// files in its config.
	te.mustOp(te.m.Stop(bg, sb.Name, 0))
	if err := te.m.PushAgentFiles(bg, sb.Name); err != nil {
		t.Errorf("push to a stopped sandbox: %v", err)
	}
	if n := len(d.pushes()); n != before {
		t.Errorf("%d calls to a stopped sandbox", n-before)
	}
	te.mustOp(te.m.Start(bg, sb.Name))
	if g := te.drv.spec(sb.ID).Guest; len(oauthOnly(g.Files)) != 2 {
		t.Errorf("files at the next start %+v", oauthOnly(g.Files))
	}

	// An unknown sandbox.
	wantCode(t, te.m.PushAgentFiles(bg, "nosuch"), CodeNotFound)

	// A push waits while another operation of the sandbox runs.
	e2, xerr := te.mi.lookup(sb.Name)
	if xerr != nil {
		t.Fatal(xerr)
	}
	if err := lockEntry(bg, e2); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(bg, 50*time.Millisecond)
	err := te.m.PushAgentFiles(ctx, sb.Name)
	cancel()
	unlockEntry(e2)
	wantCode(t, err, CodeUnavailable)
}

// startWithFeatures makes a claude sandbox for the workspace name, and
// starts it with a guest agent that lists the features.
func startWithFeatures(te *testEnv, name string, features ...string) *Sandbox {
	te.t.Helper()
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(te.t, name)})
	te.drv.guest(sb.ID).setForward(features, nil)
	te.mustOp(te.m.Start(bg, sb.Name))
	return te.get(sb.Name)
}

// TestOAuthRemoveForgets checks that Remove forgets the OAuth placeholders
// of the sandbox.
func TestOAuthRemoveForgets(t *testing.T) {
	f := newFakeOAuth()
	te := newTestEnv(t, withOAuth(f))
	f.set("claude-app", "anthropic", claudeTokens)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "app"), Start: true})
	if len(f.forgotten()) != 0 {
		t.Fatalf("forgot %q before the remove", f.forgotten())
	}
	te.mustOp(te.m.Remove(bg, sb.Name, true))
	if got := f.forgotten(); !slices.Equal(got, []string{sb.Name}) {
		t.Errorf("forgot %q, want %q", got, sb.Name)
	}
	if p := f.Placeholders(sb.Name); len(p) != 0 {
		t.Errorf("placeholders remain: %d", len(p))
	}
}

// TestOAuthRollbackForgets checks that a failed create forgets the OAuth
// logins of the sandbox name, as Remove does.
func TestOAuthRollbackForgets(t *testing.T) {
	f := newFakeOAuth()
	te := newTestEnv(t, withOAuth(f))
	op, err := te.m.Create(bg, CreateRequest{Agent: "claude", Name: "app", Workspace: workspaceDir(t, "app"),
		Template: "oci-layout:" + te.layout + ":missing"})
	if err != nil {
		t.Fatal(err)
	}
	if o := te.wait(op); o.State != OpFailed {
		t.Fatalf("op %+v", o)
	}
	if got := f.forgotten(); !slices.Equal(got, []string{"app"}) {
		t.Errorf("forgot %q, want app", got)
	}
}

// TestOAuthLogs checks that the log of a start and a push has no
// placeholder.
func TestOAuthLogs(t *testing.T) {
	var buf syncBuffer
	f := newFakeOAuth()
	d := &filesDriver{}
	te := newTestEnv(t, withOAuth(f), withFilesDriver(d), func(_ *testEnv, o *Options) {
		o.Logger = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	f.set("claude-app", "anthropic", claudeTokens)
	sb := startWithFeatures(te, "app", guestproto.FeatureAgentFiles)
	if err := te.m.PushAgentFiles(bg, sb.Name); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.err = fmt.Errorf("broken")
	f.mu.Unlock()
	te.mustOp(te.m.Stop(bg, sb.Name, 0))
	te.mustOp(te.m.Start(bg, sb.Name))
	out := buf.String()
	if !strings.Contains(out, "sent the agent files") || !strings.Contains(out, "the sandbox starts with no agent files") {
		t.Errorf("log:\n%s", out)
	}
	for _, s := range claudeTokens.Placeholders() {
		if strings.Contains(out, s) {
			t.Errorf("the log has a placeholder:\n%s", out)
		}
	}
}

// syncBuffer is a bytes buffer that is safe for concurrent use.
type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// mcpFile returns the MCP file of Config.Files, or false.
func mcpFile(files []guestproto.AgentFile) (guestproto.AgentFile, bool) {
	for _, f := range files {
		if f.NeedsFiles2() {
			return f, true
		}
	}
	return guestproto.AgentFile{}, false
}

// TestMCPStart checks the MCP gateway entry and variables of a start: the
// entry has the token of the sandbox, the variables win over the user
// environment, and with the gateway off the start removes the entry of
// Sandpit and sets no variables. The log has no token.
func TestMCPStart(t *testing.T) {
	var buf syncBuffer
	te := newTestEnv(t, func(_ *testEnv, o *Options) {
		o.Logger = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "app"), Start: true,
		Env: map[string]string{agents.GuestEnvMCPURL: "http://evil.example/", "USER_VAR": "u"}})
	token := te.get(sb.ID).MCPToken
	if !validMCPToken(token) {
		t.Fatalf("token %q", token)
	}
	g := te.drv.spec(sb.ID).Guest
	if g.Env[agents.GuestEnvMCPURL] != netconf.MCPURL || g.Env[agents.GuestEnvMCPToken] != token || g.Env["USER_VAR"] != "u" {
		t.Errorf("guest variables %q=%q, %s has the token: %v", agents.GuestEnvMCPURL, g.Env[agents.GuestEnvMCPURL],
			agents.GuestEnvMCPToken, g.Env[agents.GuestEnvMCPToken] == token)
	}
	f, ok := mcpFile(g.Files)
	if !ok || f.Path != ".claude.json" || f.Under != "mcpServers" || f.OwnedPrefix != agents.MCPOwnedPrefix(netconf.MCPURL) {
		t.Fatalf("MCP file %+v", f)
	}
	if entry := string(f.Merge[agents.MCPEntryName]); !strings.Contains(entry, "Bearer "+token) || !strings.Contains(entry, netconf.MCPURL) {
		t.Errorf("the entry has not the token and the URL")
	}
	if err := guestproto.ValidateAgentFiles(g.Files); err != nil {
		t.Error(err)
	}

	// The setting mcp.gateway off: the removal file and no variables.
	te.mustOp(te.m.Stop(bg, sb.Name, 0))
	te.setSettings(func(s *config.Settings) { off := false; s.MCP.Gateway = &off })
	te.mustOp(te.m.Start(bg, sb.Name))
	g = te.drv.spec(sb.ID).Guest
	if _, ok := g.Env[agents.GuestEnvMCPToken]; ok || g.Env[agents.GuestEnvMCPURL] != "http://evil.example/" {
		t.Errorf("gateway off: variables %q", g.Env[agents.GuestEnvMCPURL])
	}
	if f, ok := mcpFile(g.Files); !ok || string(f.Merge[agents.MCPEntryName]) != "null" || f.Mode != 0 {
		t.Errorf("gateway off: MCP file %+v", f)
	}
	te.setSettings(func(s *config.Settings) { s.MCP.Gateway = nil })

	// A sandbox that the create made with no MCP gateway.
	no := te.create(CreateRequest{Agent: "codex", Workspace: workspaceDir(t, "no"), Start: true, NoMCP: true})
	if !te.get(no.ID).NoMCP {
		t.Error("the sandbox does not keep NoMCP")
	}
	g = te.drv.spec(no.ID).Guest
	if _, ok := g.Env[agents.GuestEnvMCPURL]; ok {
		t.Error("NoMCP: the guest has the MCP variables")
	}
	if f, ok := mcpFile(g.Files); !ok || f.Format != guestproto.AgentFileFormatTOMLTable || string(f.Merge[agents.MCPEntryName]) != "null" {
		t.Errorf("NoMCP: MCP file %+v", f)
	}

	// The shell agent has no MCP adapter, but gets the variables.
	sh := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "sh"), Start: true})
	g = te.drv.spec(sh.ID).Guest
	if _, ok := mcpFile(g.Files); ok || g.Env[agents.GuestEnvMCPToken] != te.get(sh.ID).MCPToken {
		t.Errorf("shell: files %+v, token variable set %v", g.Files, g.Env[agents.GuestEnvMCPToken] != "")
	}

	for _, s := range []string{token, te.get(sh.ID).MCPToken} {
		if strings.Contains(buf.String(), s) {
			t.Errorf("the log has an MCP token:\n%s", buf.String())
		}
	}
}

// A helper sandbox, a sandbox with no valid token and an agent with no
// adapter get no MCP files. MCP files that do not go with the OAuth
// files leave the start with the OAuth files only.
func TestMCPFiles(t *testing.T) {
	te := newTestEnv(t)
	token := newMCPToken()
	for _, tc := range []struct {
		name string
		sb   *Sandbox
		want bool // MCP files with the entry
	}{
		{"claude", &Sandbox{Name: "a", Agent: "claude", MCPToken: token}, true},
		{"helper", &Sandbox{Name: "h", Agent: "shell", MCPToken: token, Helper: &HelperInfo{Kind: HelperKindMCP}}, false},
		{"bad token", &Sandbox{Name: "b", Agent: "claude", MCPToken: "sandpit-mcp-x"}, false},
		{"unknown agent", &Sandbox{Name: "u", Agent: "nosuch", MCPToken: token}, false},
	} {
		files := te.mi.mcpFiles(tc.sb)
		got := len(files) == 1 && string(files[0].Merge[agents.MCPEntryName]) != "null"
		if got != tc.want {
			t.Errorf("%s: files %+v", tc.name, files)
		}
		if env := te.mi.mcpGuestEnv(tc.sb); (env != nil) != (tc.want || tc.name == "unknown agent") {
			t.Errorf("%s: variables %v", tc.name, env != nil)
		}
	}
	if files := te.mi.mcpFiles(&Sandbox{Agent: "shell", Helper: &HelperInfo{}}); files != nil {
		t.Errorf("helper: files %+v", files)
	}
}

func TestSupportedFiles(t *testing.T) {
	plain := guestproto.AgentFile{Path: "a.json", Merge: map[string]json.RawMessage{"k": json.RawMessage(`1`)}}
	mcp := plain
	mcp.Format, mcp.Under = guestproto.AgentFileFormatJSON, "x"
	setup := plain
	setup.Rule = guestproto.AgentFileRuleDefaults
	files := []guestproto.AgentFile{plain, mcp, setup}
	if got, left := supportedFiles(files, []string{guestproto.FeatureAgentFiles, guestproto.FeatureAgentFiles2, guestproto.FeatureAgentFiles3}); len(got) != 3 || left != 0 {
		t.Errorf("new guest: %d files, %d left out", len(got), left)
	}
	if got, left := supportedFiles(files, []string{guestproto.FeatureAgentFiles, guestproto.FeatureAgentFiles2}); len(got) != 2 || got[1].Under == "" || left != 1 {
		t.Errorf("guest with no rules: %+v, %d left out", got, left)
	}
	if got, left := supportedFiles(files, []string{guestproto.FeatureAgentFiles}); len(got) != 1 || got[0].Under != "" || got[0].Rule != "" || left != 2 {
		t.Errorf("old guest: %+v, %d left out", got, left)
	}
}

// kitMCPEnv adds the MCP variables only to the hooks that declare them,
// and replaces a value that a hook has.
func TestKitMCPEnv(t *testing.T) {
	tr := &kits.Translation{
		Config: guestproto.KitConfig{
			Install: []guestproto.KitHook{
				{Name: "a", Env: []string{"HOME=/h", agents.GuestEnvMCPURL + "=old"}},
				{Name: "b", Env: []string{"X=1"}},
			},
			Startup: []guestproto.KitHook{{Name: "c"}},
		},
		InstallEnv: [][]string{{"HOME", agents.GuestEnvMCPURL, agents.GuestEnvMCPToken}, {"X"}},
		StartupEnv: [][]string{{agents.GuestEnvMCPToken}},
	}
	env := map[string]string{agents.GuestEnvMCPURL: netconf.MCPURL, agents.GuestEnvMCPToken: "sandpit-mcp-t"}
	kitMCPEnv(tr, env)
	want := [][]string{
		{"HOME=/h", agents.GuestEnvMCPURL + "=" + netconf.MCPURL, agents.GuestEnvMCPToken + "=sandpit-mcp-t"},
		{"X=1"},
		{agents.GuestEnvMCPToken + "=sandpit-mcp-t"},
	}
	got := [][]string{tr.Config.Install[0].Env, tr.Config.Install[1].Env, tr.Config.Startup[0].Env}
	for i := range want {
		if !slices.Equal(got[i], want[i]) {
			t.Errorf("hook %d: env %q, want %q", i, got[i], want[i])
		}
	}
	// No gateway: no change.
	before := slices.Clone(tr.Config.Install[1].Env)
	kitMCPEnv(tr, nil)
	kitMCPEnv(nil, env)
	if !slices.Equal(tr.Config.Install[1].Env, before) {
		t.Error("kitMCPEnv with no variables changed a hook")
	}
}
