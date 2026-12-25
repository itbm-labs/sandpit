package mcpdef

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// newStore opens a store in a new folder, with a fixed time.
func newStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "config", "mcp.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	st.now = func() time.Time { return time.Date(2026, 12, 14, 10, 30, 0, 123, time.UTC) }
	return st
}

// An OAuth login needs https, so Put refuses a definition that can never
// have one.
func TestPutOAuthNeedsHTTPS(t *testing.T) {
	st := newStore(t)
	srv := remoteServer()
	srv.Auth = Auth{OAuth: true}
	srv.URL = "http://127.0.0.1:3000/mcp"
	var fe *FieldError
	if _, err := st.Put(srv); !errors.As(err, &fe) || fe.Field != "auth.oauth" {
		t.Errorf("http with OAuth: %v", err)
	}
	srv.URL = "https://127.0.0.1:3000/mcp"
	if _, err := st.Put(srv); err != nil {
		t.Errorf("https with OAuth: %v", err)
	}
}

func mustPut(t *testing.T, st *Store, s Server) Server {
	t.Helper()
	out, err := st.Put(s)
	if err != nil {
		t.Fatalf("Put %s: %v", s.Key(), err)
	}
	return out
}

func names(list []Server) []string {
	var out []string
	for _, s := range list {
		out = append(out, s.Key())
	}
	return out
}

func TestStoreRoundTrip(t *testing.T) {
	st := newStore(t)
	if _, err := os.Stat(st.Path()); !os.IsNotExist(err) {
		t.Fatalf("Open made the file: %v", err)
	}
	r := mustPut(t, st, fullRemote())
	s := fullStdio()
	s.Scope = "sandbox:web"
	s.Env["UNICODE"] = "caf\u00e9 \u4e16\u754c"
	s.Command = append(s.Command, "--", "a b", "", "true", "null", "0x10", "- x", "#c", "\ttab", "'q'")
	put := mustPut(t, st, s)
	if put.Scope != "web" {
		t.Errorf("scope %q", put.Scope)
	}
	if !r.CreatedAt.Equal(time.Date(2026, 12, 14, 10, 30, 0, 0, time.UTC)) {
		t.Errorf("created at %v", r.CreatedAt)
	}

	fi, err := os.Stat(st.Path())
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", fi.Mode().Perm())
	}
	if runtime.GOOS != "windows" {
		di, err := os.Stat(filepath.Dir(st.Path()))
		if err != nil {
			t.Fatal(err)
		}
		if di.Mode().Perm() != 0o700 {
			t.Errorf("folder mode %v, want 0700", di.Mode().Perm())
		}
	}
	entries, err := os.ReadDir(filepath.Dir(st.Path()))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("the folder has %d entries, want only the file", len(entries))
	}
	data, err := os.ReadFile(st.Path())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# The MCP server definitions of Sandpit", "version: 1", "tools_allow:", "timeout_seconds: 600", "enabled: false", "client_id: https://client.example.com/m.json"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("the file does not hold %q:\n%s", want, data)
		}
	}

	again, err := Open(st.Path())
	if err != nil {
		t.Fatal(err)
	}
	want := st.List("")
	got := again.List("")
	if !slices.EqualFunc(got, want, sameServer) {
		t.Errorf("after Open:\n got %#v\nwant %#v", got, want)
	}
	if len(got) != 2 || !sameServer(got[0], r) || !sameServer(got[1], put) {
		t.Errorf("the definitions changed in the round trip: %#v", got)
	}
	// A parse of the file gives the same definitions.
	parsed, err := ParseFile(data)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.EqualFunc(parsed, want, sameServer) {
		t.Error("ParseFile gives other definitions")
	}
}

func TestStoreScopes(t *testing.T) {
	st := newStore(t)
	def := func(name, scope string) Server {
		s := remoteServer()
		s.Name, s.Scope = name, scope
		return s
	}
	mustPut(t, st, def("a", ScopeGlobal))
	globalB := def("b", ScopeGlobal)
	globalB.URL = "https://global.example.com/mcp"
	mustPut(t, st, globalB)
	webB := def("b", "web")
	webB.URL = "https://web.example.com/mcp"
	mustPut(t, st, webB)
	mustPut(t, st, def("c", "sandbox:web"))
	mustPut(t, st, def("d", "other"))
	mustPut(t, st, def("e", "Web.App"))

	if got := names(st.List("")); !slices.Equal(got, []string{"global/a", "global/b", "Web.App/e", "other/d", "web/b", "web/c"}) {
		t.Errorf("List all: %q", got)
	}
	for _, scope := range []string{"web", "sandbox:web"} {
		if got := names(st.List(scope)); !slices.Equal(got, []string{"web/b", "web/c"}) {
			t.Errorf("List %s: %q", scope, got)
		}
	}
	if got := names(st.List(ScopeGlobal)); !slices.Equal(got, []string{"global/a", "global/b"}) {
		t.Errorf("List global: %q", got)
	}
	if got := st.List("bad scope"); got != nil {
		t.Errorf("List of a bad scope: %q", names(got))
	}
	if got := st.List("nobody"); got != nil {
		t.Errorf("List of an empty scope: %q", names(got))
	}

	// A sandbox definition replaces the global one with the same name.
	merged := st.Merged("web")
	if got := names(merged); !slices.Equal(got, []string{"global/a", "web/b", "web/c"}) {
		t.Errorf("Merged web: %q", got)
	}
	if merged[1].URL != "https://web.example.com/mcp" {
		t.Errorf("Merged web gives %s", merged[1].URL)
	}
	if got := names(st.Merged("sandbox:web")); !slices.Equal(got, []string{"global/a", "web/b", "web/c"}) {
		t.Errorf("Merged sandbox:web: %q", got)
	}
	for _, sb := range []string{"", "nobody", "bad scope", ScopeGlobal} {
		if got := names(st.Merged(sb)); !slices.Equal(got, []string{"global/a", "global/b"}) {
			t.Errorf("Merged %q: %q", sb, got)
		}
	}
	if got := st.Count(); got != 6 {
		t.Errorf("Count %d", got)
	}

	// ForSandbox gives approved and enabled definitions for the agent.
	off := def("c", "web")
	off.Enabled = false
	mustPut(t, st, off)
	codex := def("a", ScopeGlobal)
	codex.Agents = []string{"codex"}
	mustPut(t, st, codex)
	if got := names(st.ForSandbox("web", "claude")); !slices.Equal(got, []string{"web/b"}) {
		t.Errorf("ForSandbox web claude: %q", got)
	}
	if got := names(st.ForSandbox("web", "codex")); !slices.Equal(got, []string{"global/a", "web/b"}) {
		t.Errorf("ForSandbox web codex: %q", got)
	}
	if got := names(st.ForSandbox("web", "")); !slices.Equal(got, []string{"global/a", "web/b"}) {
		t.Errorf("ForSandbox web with no agent: %q", got)
	}

	// A sandbox definition that waits for approval hides the global one.
	envB := def("b", "other")
	envB.Source = SourceEnv
	mustPut(t, st, envB)
	if got := names(st.ForSandbox("other", "claude")); !slices.Equal(got, []string{"other/d"}) {
		t.Errorf("ForSandbox other: %q", got)
	}
	if _, err := st.Approve("other", "b"); err != nil {
		t.Fatal(err)
	}
	if got := names(st.ForSandbox("other", "claude")); !slices.Equal(got, []string{"other/b", "other/d"}) {
		t.Errorf("ForSandbox other after approve: %q", got)
	}
}

func TestStoreApprove(t *testing.T) {
	st := newStore(t)
	s := mustPut(t, st, remoteServer())
	if !s.Approved {
		t.Fatal("a new user definition is not approved")
	}
	// A change of the user that keeps Forward stays approved.
	s.URL = "https://other.example.com/mcp"
	s.Approved = false // Put does not read it.
	if s = mustPut(t, st, s); !s.Approved {
		t.Error("a user change of the URL lost the approval")
	}
	// A change of Forward waits for Approve.
	s.Forward = []string{ForwardSampling}
	s.Approved = true // Put does not read it.
	if s = mustPut(t, st, s); s.Approved {
		t.Error("a change of forward is approved")
	}
	if got := st.ForSandbox("", ""); len(got) != 0 {
		t.Errorf("the gateway serves a definition that waits: %q", names(got))
	}
	// The same Put again does not approve it.
	if s = mustPut(t, st, s); s.Approved {
		t.Error("a second Put approved the definition")
	}
	v := st.Version()
	a, err := st.Approve("", "linear")
	if err != nil {
		t.Fatal(err)
	}
	if !a.Approved || st.Version() == v {
		t.Errorf("Approve: approved %v, version %d", a.Approved, st.Version())
	}
	got, err := st.Get(ScopeGlobal, "linear")
	if err != nil || !got.Approved {
		t.Fatalf("Get after Approve: %v %v", got.Approved, err)
	}
	// Approve of an approved definition changes nothing.
	v = st.Version()
	if _, err := st.Approve(ScopeGlobal, "linear"); err != nil || st.Version() != v {
		t.Errorf("second Approve: %v, version %d to %d", err, v, st.Version())
	}
	// A change of the order of Forward is not a change.
	s.Forward = []string{ForwardSampling}
	if s = mustPut(t, st, s); !s.Approved {
		t.Error("the same forward lost the approval")
	}
	if _, err := st.Approve(ScopeGlobal, "nothing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Approve of a missing definition: %v", err)
	}
	if _, err := st.Approve("bad scope", "linear"); !errors.Is(err, ErrInvalid) {
		t.Errorf("Approve with a bad scope: %v", err)
	}
	if _, err := st.Approve(ScopeGlobal, "Bad"); !errors.Is(err, ErrInvalid) {
		t.Errorf("Approve with a bad name: %v", err)
	}
}

func TestStoreEnvApproval(t *testing.T) {
	st := newStore(t)
	e := remoteServer()
	e.Scope = "web"
	e.Source = SourceEnv
	if got := mustPut(t, st, e); got.Approved {
		t.Fatal("a new env definition is approved")
	}
	// The same definition again still waits.
	if got := mustPut(t, st, e); got.Approved {
		t.Fatal("a second Put approved the env definition")
	}
	if _, err := st.Approve("web", "linear"); err != nil {
		t.Fatal(err)
	}
	// The same definition keeps the approval, and does not change the
	// file.
	v := st.Version()
	before, _ := os.ReadFile(st.Path())
	if got := mustPut(t, st, e); !got.Approved {
		t.Error("the same env definition lost the approval")
	}
	after, _ := os.ReadFile(st.Path())
	if st.Version() != v || string(before) != string(after) {
		t.Error("the same definition changed the file")
	}
	// A change waits again.
	e.Headers = map[string]string{"X-Client": "env"}
	if got := mustPut(t, st, e); got.Approved {
		t.Error("a changed env definition is approved")
	}
	if _, err := st.Approve("web", "linear"); err != nil {
		t.Fatal(err)
	}
	e.Forward = []string{ForwardElicitation}
	if got := mustPut(t, st, e); got.Approved {
		t.Error("an env change of forward is approved")
	}
	// The user can take the definition over; the user's Put keeps the
	// forward of the env definition, so the definition is approved.
	u := e.Clone()
	u.Source = SourceUser
	if got := mustPut(t, st, u); !got.Approved || got.Source != SourceUser {
		t.Errorf("the user definition: approved %v, source %s", got.Approved, got.Source)
	}
}

func TestStoreRemove(t *testing.T) {
	st := newStore(t)
	for _, scope := range []string{ScopeGlobal, "web", "web", "other"} {
		s := remoteServer()
		s.Scope = scope
		s.Name = fmt.Sprintf("s%d", st.Count())
		mustPut(t, st, s)
	}
	env := remoteServer()
	env.Scope, env.Name, env.Source = "web", "e", SourceEnv
	mustPut(t, st, env)

	got, err := st.Remove("", "s0")
	if err != nil || got.Key() != "global/s0" {
		t.Fatalf("Remove: %v %v", got.Key(), err)
	}
	if _, err := st.Get(ScopeGlobal, "s0"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get after Remove: %v", err)
	}
	if _, err := st.Remove(ScopeGlobal, "s0"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second Remove: %v", err)
	}
	removed, err := st.RemoveSource("sandbox:web", SourceEnv)
	if err != nil || !slices.Equal(names(removed), []string{"web/e"}) {
		t.Errorf("RemoveSource: %q %v", names(removed), err)
	}
	removed, err = st.RemoveScope("web")
	if err != nil || !slices.Equal(names(removed), []string{"web/s1", "web/s2"}) {
		t.Errorf("RemoveScope: %q %v", names(removed), err)
	}
	v := st.Version()
	removed, err = st.RemoveScope("web")
	if err != nil || removed != nil || st.Version() != v {
		t.Errorf("RemoveScope of an empty scope: %q %v", names(removed), err)
	}
	if _, err := st.RemoveScope(ScopeGlobal); !errors.Is(err, ErrInvalid) {
		t.Errorf("RemoveScope global: %v", err)
	}
	if _, err := st.RemoveScope(""); !errors.Is(err, ErrInvalid) {
		t.Errorf("RemoveScope of an empty name: %v", err)
	}
	if got := names(st.List("")); !slices.Equal(got, []string{"other/s3"}) {
		t.Errorf("left: %q", got)
	}
	again, err := Open(st.Path())
	if err != nil {
		t.Fatal(err)
	}
	if got := names(again.List("")); !slices.Equal(got, []string{"other/s3"}) {
		t.Errorf("left in the file: %q", got)
	}
}

func TestStoreGet(t *testing.T) {
	st := newStore(t)
	mustPut(t, st, stdioServer())
	if got, err := st.Get("sandbox:web", "fetch"); err != nil || got.Key() != "web/fetch" {
		t.Errorf("Get: %q %v", got.Key(), err)
	}
	if _, err := st.Get(ScopeGlobal, "fetch"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get in another scope: %v", err)
	}
	if _, err := st.Get("x", "fetch"); !errors.Is(err, ErrInvalid) {
		t.Errorf("Get with a bad scope: %v", err)
	}
	if _, err := st.Get("web", ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("Get with no name: %v", err)
	}
}

func TestStoreCopies(t *testing.T) {
	st := newStore(t)
	put := mustPut(t, st, fullRemote())
	put.Headers["X-Client"] = "changed"
	list := st.List("")
	list[0].Headers["X-Client"] = "changed"
	list[0].Tools.Deny[0] = "changed"
	got, err := st.Get(ScopeGlobal, "linear")
	if err != nil {
		t.Fatal(err)
	}
	got.Auth.Scopes[0] = "changed"
	for _, srv := range [][]Server{st.List(""), st.Merged(""), st.ForSandbox("", "")} {
		if srv[0].Headers["X-Client"] != "sandpit" || srv[0].Tools.Deny[0] != "delete_*" || srv[0].Auth.Scopes[0] != "read" {
			t.Errorf("a change of a returned definition changed the store: %#v", srv[0])
		}
	}
	// Put does not keep its argument.
	in := stdioServer()
	in.Env = map[string]string{"A": "b"}
	mustPut(t, st, in)
	in.Env["A"] = "changed"
	if got, _ := st.Get("web", "fetch"); got.Env["A"] != "b" {
		t.Error("a change of the argument of Put changed the store")
	}
}

func TestStoreCreatedAt(t *testing.T) {
	st := newStore(t)
	first := mustPut(t, st, remoteServer())
	st.now = func() time.Time { return time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC) }
	s := remoteServer()
	s.URL = "https://other.example.com/mcp"
	s.CreatedAt = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC) // Put does not read it.
	second := mustPut(t, st, s)
	if !second.CreatedAt.Equal(first.CreatedAt) {
		t.Errorf("a replace changed the time from %v to %v", first.CreatedAt, second.CreatedAt)
	}
	n := remoteServer()
	n.Name = "new"
	if got := mustPut(t, st, n); !got.CreatedAt.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("new definition: time %v", got.CreatedAt)
	}
}

func TestStoreVersion(t *testing.T) {
	st := newStore(t)
	v := st.Version()
	mustPut(t, st, remoteServer())
	if st.Version() == v {
		t.Fatal("Put did not change the version")
	}
	v = st.Version()
	mustPut(t, st, remoteServer())
	if st.Version() != v {
		t.Error("the same definition changed the version")
	}
	if err := st.Reload(); err != nil || st.Version() != v {
		t.Errorf("Reload of an unchanged file: %v, version %d to %d", err, v, st.Version())
	}
	if _, err := st.Remove(ScopeGlobal, "linear"); err != nil || st.Version() == v {
		t.Errorf("Remove: %v, version %d", err, st.Version())
	}
}

func TestStoreInvalidPut(t *testing.T) {
	st := newStore(t)
	s := remoteServer()
	s.URL = "http://mcp.example.com/mcp"
	if _, err := st.Put(s); !errors.Is(err, ErrInvalid) {
		t.Errorf("Put of a bad definition: %v", err)
	}
	if _, err := os.Stat(st.Path()); !os.IsNotExist(err) {
		t.Error("a bad Put made the file")
	}
	s = remoteServer()
	s.Source = ""
	if _, err := st.Put(s); !errors.Is(err, ErrInvalid) {
		t.Errorf("Put with no source: %v", err)
	}
}

func TestStoreLimits(t *testing.T) {
	st := newStore(t)
	for i := 0; i < MaxServersPerScope; i++ {
		s := remoteServer()
		s.Name = fmt.Sprintf("s%d", i)
		mustPut(t, st, s)
	}
	s := remoteServer()
	s.Name = "one-more"
	if _, err := st.Put(s); !errors.Is(err, ErrLimit) {
		t.Errorf("Put over the scope limit: %v", err)
	}
	// A replace in a full scope works.
	s.Name = "s0"
	s.URL = "https://replaced.example.com/mcp"
	mustPut(t, st, s)
	// Another scope has its own limit.
	s.Name, s.Scope = "one-more", "web"
	mustPut(t, st, s)

	// The file size limit.
	big := newStore(t)
	var err error
	n := 0
	for ; n < MaxServersPerScope; n++ {
		s := stdioServer()
		s.Name = fmt.Sprintf("big%d", n)
		s.Env = map[string]string{}
		for j := 0; j < MaxEnv; j++ {
			s.Env[fmt.Sprintf("V%d", j)] = strings.Repeat("x", MaxEnvValue)
		}
		if _, err = big.Put(s); err != nil {
			break
		}
	}
	if !errors.Is(err, ErrLimit) {
		t.Fatalf("Put over the file limit: %v", err)
	}
	if got := big.Count(); got != n {
		t.Errorf("the store has %d definitions after the failed Put, want %d", got, n)
	}
	fi, err := os.Stat(big.Path())
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() > MaxFileSize {
		t.Errorf("the file has %d bytes", fi.Size())
	}
}

func TestStoreHandEdit(t *testing.T) {
	st := newStore(t)
	mustPut(t, st, remoteServer())
	data, err := os.ReadFile(st.Path())
	if err != nil {
		t.Fatal(err)
	}
	edited := string(data) + "  - name: by-hand\n    transport: stdio\n    command: [srv]\n    approved: true\n"
	if err := os.WriteFile(st.Path(), []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	// A change keeps the edit of the user.
	other := remoteServer()
	other.Name = "other"
	mustPut(t, st, other)
	if got := names(st.List("")); !slices.Equal(got, []string{"global/by-hand", "global/linear", "global/other"}) {
		t.Fatalf("after Put: %q", got)
	}
	hand, err := st.Get(ScopeGlobal, "by-hand")
	if err != nil {
		t.Fatal(err)
	}
	if !hand.Approved || !hand.Enabled || hand.Source != SourceUser || !hand.CreatedAt.IsZero() {
		t.Errorf("the definition by hand: %#v", hand)
	}

	// Reload reads an edit.
	data, _ = os.ReadFile(st.Path())
	trimmed := strings.Replace(string(data), "name: other", "name: renamed", 1)
	if err := os.WriteFile(st.Path(), []byte(trimmed), 0o600); err != nil {
		t.Fatal(err)
	}
	v := st.Version()
	if err := st.Reload(); err != nil {
		t.Fatal(err)
	}
	if st.Version() == v {
		t.Error("Reload of a changed file did not change the version")
	}
	if _, err := st.Get(ScopeGlobal, "renamed"); err != nil {
		t.Errorf("Get after Reload: %v", err)
	}

	// A file that is not valid stops the changes, and the store keeps
	// what it has.
	if err := os.WriteFile(st.Path(), []byte("servers: [{name: x, unknown: 1}]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.Reload(); !errors.Is(err, ErrInvalid) {
		t.Errorf("Reload of a bad file: %v", err)
	}
	if _, err := st.Put(other); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "correct the file or remove it") {
		t.Errorf("Put with a bad file: %v", err)
	}
	if got := st.Count(); got != 3 {
		t.Errorf("Count after a bad file: %d", got)
	}
	if b, _ := os.ReadFile(st.Path()); !strings.Contains(string(b), "unknown") {
		t.Error("a Put replaced the bad file")
	}

	// A removed file is an empty store.
	if err := os.Remove(st.Path()); err != nil {
		t.Fatal(err)
	}
	if err := st.Reload(); err != nil || st.Count() != 0 {
		t.Errorf("Reload of a removed file: %v, %d definitions", err, st.Count())
	}
}

func TestOpenErrors(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if _, err := Open(write("bad.yaml", "servers: 1\n", 0o600)); !errors.Is(err, ErrInvalid) {
		t.Errorf("Open of a bad file: %v", err)
	}
	if _, err := Open(write("big.yaml", "# "+strings.Repeat("x", MaxFileSize)+"\n", 0o600)); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("Open of a large file: %v", err)
	}
	if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("Open of a folder: %v", err)
	}
	empty, err := Open(write("empty.yaml", "", 0o600))
	if err != nil || empty.Count() != 0 {
		t.Errorf("Open of an empty file: %v", err)
	}
	if runtime.GOOS != "windows" {
		if _, err := Open(write("open.yaml", "servers: []\n", 0o620)); err == nil || !strings.Contains(err.Error(), "other users can write") {
			t.Errorf("Open of a file that others can write: %v", err)
		}
		if _, err := Open(write("read.yaml", "servers: []\n", 0o644)); err != nil {
			t.Errorf("Open of a file that others can read: %v", err)
		}
	}
}

func TestStoreConcurrent(t *testing.T) {
	st := newStore(t)
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				s := remoteServer()
				s.Name = fmt.Sprintf("g%d-%d", g, i)
				if _, err := st.Put(s); err != nil {
					t.Error(err)
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				_ = st.ForSandbox("web", "claude")
				_ = st.List("")
				_ = st.Version()
			}
		}()
	}
	wg.Wait()
	if got := st.Count(); got != 40 {
		t.Errorf("Count %d, want 40", got)
	}
	again, err := Open(st.Path())
	if err != nil {
		t.Fatal(err)
	}
	if got := again.Count(); got != 40 {
		t.Errorf("the file has %d definitions, want 40", got)
	}
}

func TestParseFile(t *testing.T) {
	ok := func(t *testing.T, data string) []Server {
		t.Helper()
		servers, err := ParseFile([]byte(data))
		if err != nil {
			t.Fatalf("ParseFile: %v", err)
		}
		return servers
	}
	t.Run("defaults", func(t *testing.T) {
		servers := ok(t, "servers:\n  - name: fetch\n    transport: stdio\n    command: [uvx, mcp-server-fetch]\n"+
			"  - {name: linear, scope: sandbox:web, transport: http, url: 'https://mcp.linear.app/mcp', auth: {secret: k}, forward: [sampling, elicitation], enabled: false, created_at: 2026-01-02T03:04:05+01:00}\n")
		if len(servers) != 2 {
			t.Fatalf("%d servers", len(servers))
		}
		f, l := servers[0], servers[1]
		if f.Key() != "global/fetch" || f.Source != SourceUser || !f.Enabled || f.Approved || !f.CreatedAt.IsZero() {
			t.Errorf("fetch: %#v", f)
		}
		if l.Key() != "web/linear" || l.Auth.Kind != AuthBearer || l.Enabled || !slices.Equal(l.Forward, []string{ForwardElicitation, ForwardSampling}) {
			t.Errorf("linear: %#v", l)
		}
		if !l.CreatedAt.Equal(time.Date(2026, 1, 2, 2, 4, 5, 0, time.UTC)) || l.CreatedAt.Location() != time.UTC {
			t.Errorf("created at %v", l.CreatedAt)
		}
	})
	t.Run("integer forms", func(t *testing.T) {
		servers := ok(t, "version: 0x1\nservers: [{name: a, transport: stdio, command: [x], timeout_seconds: 0x10, resources: {cpus: 2, memory_bytes: ~, disk_bytes: 0o1000000000}}]\n")
		if len(servers) != 1 || servers[0].Timeout != 16*time.Second || servers[0].Resources != (Resources{CPUs: 2, DiskBytes: 0o1000000000}) {
			t.Errorf("servers %#v", servers)
		}
	})
	t.Run("str tag", func(t *testing.T) {
		servers := ok(t, "servers: [{name: !!str a1, transport: stdio, command: [!!str 10], created_at: !!str 2026-01-02T03:04:05Z}]\n")
		if len(servers) != 1 || servers[0].Name != "a1" || !slices.Equal(servers[0].Command, []string{"10"}) || servers[0].CreatedAt.IsZero() {
			t.Errorf("servers %#v", servers)
		}
	})
	for name, data := range map[string]string{
		"empty":         "",
		"comment":       "# nothing\n",
		"null":          "~\n",
		"no servers":    "version: 1\n",
		"empty servers": "servers: []\n",
		"null servers":  "servers:\n",
	} {
		t.Run(name, func(t *testing.T) {
			if servers := ok(t, data); servers != nil {
				t.Errorf("servers %#v", servers)
			}
		})
	}
	for _, tt := range []struct {
		name, data, msg string
	}{
		{"unknown key", "servers:\n  - name: a\n    transport: stdio\n    command: [x]\n    colour: red\n", `line 5: server 1: unknown key "colour"`},
		{"unknown top key", "server: []\n", `unknown key "server"`},
		{"unknown auth key", "servers: [{name: a, transport: http, url: 'https://a.example', auth: {token: x}}]\n", `server 1: auth: unknown key "token"`},
		{"unknown resources key", "servers: [{name: a, transport: stdio, command: [x], resources: {gpus: 1}}]\n", `resources: unknown key "gpus"`},
		{"alias", "servers:\n  - &a {name: a, transport: stdio, command: [x]}\n  - *a\n", "aliases are not supported"},
		{"merge key", "servers:\n  - <<: {name: a}\n", "the YAML tag"},
		{"duplicate key", "servers: [{name: a, name: b, transport: stdio, command: [x]}]\n", `the key "name" is given more than once`},
		{"two documents", "servers: []\n---\nservers: []\n", "only one YAML document"},
		{"version 2", "version: 2\nservers: []\n", "version 2 is not supported"},
		{"duplicate server", "servers:\n  - {name: a, transport: stdio, command: [x]}\n  - {name: a, scope: global, transport: stdio, command: [y]}\n", "server 2 (a) has the same scope and name as server 1"},
		{"duplicate with scope forms", "servers:\n  - {name: a, scope: web, transport: stdio, command: [x]}\n  - {name: a, scope: 'sandbox:web', transport: stdio, command: [y]}\n", "has the same scope and name"},
		{"list root", "- a\n", "must be a mapping"},
		{"scalar root", "hello\n", "must be a mapping"},
		{"servers not a list", "servers: {a: 1}\n", "servers must be a list"},
		{"server not a mapping", "servers: [a]\n", "server 1 must be a mapping"},
		{"binary tag", "servers: !!binary aGVsbG8=\n", "the YAML tag"},
		{"custom tag", "servers: [!x {name: a}]\n", "the YAML tag"},
		{"key not text", "servers: [{[a]: 1}]\n", "a key must be text"},
		{"bad bool", "servers: [{name: a, transport: stdio, command: [x], approved: maybe}]\n", "line 1: the value must be true or false"},
		{"bad type", "servers: [{name: a, transport: stdio, command: x}]\n", "line 1: the value must be a list of text values"},
		{"bad timeout", "servers: [{name: a, transport: stdio, command: [x], timeout_seconds: 3601}]\n", "server 1 (a): timeout_seconds:"},
		{"negative timeout", "servers: [{name: a, transport: stdio, command: [x], timeout_seconds: -1}]\n", "timeout_seconds:"},
		{"huge timeout", "servers: [{name: a, transport: stdio, command: [x], timeout_seconds: 99999999999999999999}]\n", "line 1: server 1: timeout_seconds: the value must be a whole number"},
		{"timeout with a fraction", "servers: [{name: a, transport: stdio, command: [x], timeout_seconds: 1.5}]\n", "line 1: server 1: timeout_seconds: the value must be a whole number"},
		{"timeout as text", "servers: [{name: a, transport: stdio, command: [x], timeout_seconds: '5'}]\n", "timeout_seconds: the value must be a whole number"},
		{"cpus with a fraction", "servers: [{name: a, transport: stdio, command: [x], resources: {cpus: 0.5}}]\n", "line 1: server 1: resources: cpus: the value must be a whole number"},
		{"memory as a float", "servers: [{name: a, transport: stdio, command: [x], resources: {memory_bytes: 1.5e9}}]\n", "resources: memory_bytes: the value must be a whole number"},
		{"disk as a bool", "servers: [{name: a, transport: stdio, command: [x], resources: {disk_bytes: true}}]\n", "resources: disk_bytes: the value must be a whole number"},
		{"version with a fraction", "version: 1.0\nservers: []\n", "line 1: version: the value must be a whole number"},
		{"bad definition", "servers: [{name: a, transport: http, url: 'http://a.example/'}]\n", "server 1 (a): url:"},
		{"bad name", "servers: [{name: A, transport: stdio, command: [x]}]\n", "server 1: name:"},
		{"kit source", "servers: [{name: a, source: kit, transport: stdio, command: [x]}]\n", "source:"},
		{"syntax", "servers: [\n", "line"},
		{"tag on a value", "servers: [{name: a, transport: stdio, command: [x], timeout_seconds: !!int 5}]\n", "line 1: the YAML tag \"!!int\" is not supported on a value"},
		{"bad created_at", "servers: [{name: a, transport: stdio, command: [x], created_at: 12345}]\n", "line 1: server 1: created_at: use a time"},
		{"created_at list", "servers: [{name: a, transport: stdio, command: [x], created_at: [1]}]\n", "line 1: the value must be a time"},
		{"not UTF-8", "servers: []\n# \xff\n", "not UTF-8"},
		{"tab indent", "servers:\n\t- a\n", "line 2"},
		{"deep", "servers: " + strings.Repeat("[", 20) + strings.Repeat("]", 20) + "\n", "too deep"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseFile([]byte(tt.data))
			if err == nil {
				t.Fatal("no error")
			}
			if !errors.Is(err, ErrInvalid) {
				t.Errorf("error %v does not wrap ErrInvalid", err)
			}
			if !strings.Contains(err.Error(), tt.msg) {
				t.Errorf("error %q does not hold %q", err, tt.msg)
			}
			if strings.Contains(err.Error(), "mcpdef.") {
				t.Errorf("error %q holds a Go type name", err)
			}
		})
	}
	t.Run("too many in a scope", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("servers:\n")
		for i := 0; i <= MaxServersPerScope; i++ {
			fmt.Fprintf(&b, "  - {name: s%d, transport: stdio, command: [x]}\n", i)
		}
		if _, err := ParseFile([]byte(b.String())); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "more than 64") {
			t.Errorf("error %v", err)
		}
	})
	t.Run("too large", func(t *testing.T) {
		if _, err := ParseFile(make([]byte, MaxFileSize+1)); !errors.Is(err, ErrInvalid) {
			t.Errorf("error %v", err)
		}
	})
	t.Run("no value in errors", func(t *testing.T) {
		for _, data := range []string{
			"servers: [{name: a, transport: http, url: 'https://a.example/', headers: {X-A: \"VALUE-1\\n\"}}]\n",
			"servers: [{name: a, transport: http, url: 'https://a.example/?token=VALUE-1'}]\n",
			"servers: [{name: a, transport: stdio, command: [x, \"VALUE-1\\u0000\"]}]\n",
			"servers: [{name: a, transport: stdio, command: [x], env: {A: \"VALUE-1\\u0007\"}}]\n",
			"servers: [{name: a, transport: stdio, command: [x], env: {A: [VALUE-1]}}]\n",
			"servers: [{name: a, transport: http, url: 'https://a.example/', headers: {X-A: {VALUE-1: x}}}]\n",
			"servers: [{name: a, transport: http, url: 'https://a.example/', headers: VALUE-1}]\n",
			"servers: [{name: a, transport: http, url: 'https://a.example/', headers: VALUE-1-and-more}]\n",
			"servers: [{name: a, transport: stdio, command: [x], env: VALUE-1}]\n",
			"servers: [{name: a, transport: stdio, command: [x], timeout_seconds: VALUE-1}]\n",
			"servers: [{name: a, transport: stdio, command: [x], created_at: VALUE-1}]\n",
			"servers: [{name: a, transport: stdio, command: [x], approved: VALUE-1}]\n",
			"servers: [{name: a, transport: stdio, command: [x], resources: {cpus: VALUE-1}}]\n",
			"servers: [{name: a, transport: http, url: 'https://a.example/', auth: {oauth: VALUE-1}}]\n",
			"servers: [{name: a, transport: http, url: 'https://a.example/', auth: VALUE-1}]\n",
			"version: VALUE-1\n",
			"servers: [{name: a, transport: stdio, command: [x], timeout_seconds: !!int VALUE-1}]\n",
			"servers: [{name: a, transport: stdio, command: [x], approved: !!bool VALUE-1}]\n",
			"servers: [{name: a, transport: stdio, command: [x], created_at: !!timestamp VALUE-1}]\n",
			"servers: [{name: a, transport: stdio, command: [x], created_at: \"VALUE-1\"}]\n",
			"servers: [{name: a, transport: stdio, command: [x], created_at: 2026-01-02TVALUE-1}]\n",
		} {
			_, err := ParseFile([]byte(data))
			if err == nil {
				t.Fatalf("no error for %q", data)
			}
			if strings.Contains(err.Error(), "VALUE-1") {
				t.Errorf("the error %q holds the value", err)
			}
		}
	})
}
