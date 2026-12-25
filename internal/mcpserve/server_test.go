package mcpserve

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// The read tools and all tools, in the order of ToolNames. file_read
// changes nothing, but the daemon operation that it uses needs the run
// scope.
var (
	readTools = []string{"exec_output", "policy_check", "policy_log", "review_diff", "sandbox_get", "sandbox_list"}
	allTools  = []string{
		"agent_run", "exec_kill", "exec_output", "file_read", "file_write", "policy_check", "policy_log",
		"review_apply", "review_diff", "sandbox_create", "sandbox_exec", "sandbox_get",
		"sandbox_list", "sandbox_remove", "sandbox_start", "sandbox_stop",
	}
)

// lockedBuffer is a bytes.Buffer that is safe for concurrent use.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// harness is a Server against a fake daemon, with an MCP client on an
// in-memory transport.
type harness struct {
	t    *testing.T
	fake *clienttest.Server
	srv  *Server
	cs   *mcp.ClientSession
	logs *lockedBuffer
}

// newClient returns a client of a fake daemon that polls fast.
func newClient(t *testing.T, fake *clienttest.Server) *client.Client {
	t.Helper()
	c, err := client.New(fake.Host(), client.WithPollInterval(time.Millisecond, 5*time.Millisecond))
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	return c
}

// newHarness starts a server with opts. An empty scope is run. The
// client and the logger of opts are set by the harness.
func newHarness(t *testing.T, opts Options) *harness {
	t.Helper()
	fake := clienttest.New(t)
	opts.Client = newClient(t, fake)
	if opts.Scope == "" {
		opts.Scope = ScopeRun
	}
	logs := &lockedBuffer{}
	opts.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	srv, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	srv.killGrace = 100 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	ct, st := mcp.NewInMemoryTransports()
	served := make(chan error, 1)
	go func() { served <- srv.mcp.Run(ctx, st) }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		cancel()
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() {
		_ = cs.Close()
		cancel()
		<-served
		_ = srv.Close()
	})
	return &harness{t: t, fake: fake, srv: srv, cs: cs, logs: logs}
}

// callRaw calls a tool and returns the raw result. It fails the test on a
// protocol error.
func (h *harness) callRaw(name string, args any) *mcp.CallToolResult {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := h.cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		h.t.Fatalf("call %s: %v", name, err)
	}
	return res
}

// call calls a tool that must succeed and decodes its structured result
// into out.
func (h *harness) call(name string, args, out any) {
	h.t.Helper()
	res := h.callRaw(name, args)
	if res.IsError {
		h.t.Fatalf("call %s: tool error: %s", name, resultText(res))
	}
	b, err := json.Marshal(res.StructuredContent)
	if err != nil {
		h.t.Fatalf("call %s: marshal the result: %v", name, err)
	}
	// Start from the zero value, so that a field of an earlier result
	// that this result does not have does not stay.
	reflect.ValueOf(out).Elem().SetZero()
	if err := json.Unmarshal(b, out); err != nil {
		h.t.Fatalf("call %s: decode the result %s: %v", name, b, err)
	}
}

// callErr calls a tool that must fail and returns the error text.
func (h *harness) callErr(name string, args any) string {
	h.t.Helper()
	res := h.callRaw(name, args)
	if !res.IsError {
		b, _ := json.Marshal(res.StructuredContent)
		h.t.Fatalf("call %s: got the result %s, want a tool error", name, b)
	}
	return resultText(res)
}

// resultText returns the text content of a result.
func resultText(res *mcp.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// toolNames lists the tools that the client sees.
func (h *harness) toolNames() []string {
	h.t.Helper()
	res, err := h.cs.ListTools(context.Background(), nil)
	if err != nil {
		h.t.Fatalf("list tools: %v", err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

// addRunning adds a running sandbox with no workspace to the fake.
func (h *harness) addRunning(name string) *api.Sandbox {
	return h.fake.AddSandbox(api.Sandbox{Name: name, Agent: "shell", Mode: api.Mountless})
}

// stoppedSandbox returns a stopped sandbox with no workspace.
func stoppedSandbox(name string) api.Sandbox {
	return api.Sandbox{Name: name, Agent: "shell", Mode: api.Mountless, State: api.SandboxStateStopped}
}

func TestToolNames(t *testing.T) {
	if got := ToolNames(ScopeRead); !slices.Equal(got, readTools) {
		t.Errorf("ToolNames(read) = %v, want %v", got, readTools)
	}
	for _, scope := range []string{ScopeRun, ScopeAdmin} {
		if got := ToolNames(scope); !slices.Equal(got, allTools) {
			t.Errorf("ToolNames(%s) = %v, want %v", scope, got, allTools)
		}
	}
	if got := ToolNames("root"); got != nil {
		t.Errorf("ToolNames(root) = %v, want nil", got)
	}
}

func TestScopeFiltersTools(t *testing.T) {
	for _, tc := range []struct {
		scope string
		tools []string
		want  []string
	}{
		{scope: ScopeRead, want: readTools},
		{scope: ScopeRun, want: allTools},
		{scope: ScopeAdmin, want: allTools},
		{scope: ScopeRun, tools: []string{"sandbox_list", "sandbox_exec"}, want: []string{"sandbox_exec", "sandbox_list"}},
		{scope: ScopeRead, tools: []string{"policy_log"}, want: []string{"policy_log"}},
		{scope: ScopeRun, tools: []string{"file_read"}, want: []string{"file_read"}},
	} {
		t.Run(tc.scope+"/"+strings.Join(tc.tools, ","), func(t *testing.T) {
			h := newHarness(t, Options{Scope: tc.scope, Tools: tc.tools})
			if got := h.toolNames(); !slices.Equal(got, tc.want) {
				t.Errorf("tools = %v, want %v", got, tc.want)
			}
			got := h.srv.Tools()
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Errorf("Server.Tools = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestReadScopeCannotCallRunTool(t *testing.T) {
	h := newHarness(t, Options{Scope: ScopeRead})
	h.addRunning("sb")
	res, err := h.cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "sandbox_exec", Arguments: map[string]any{"name": "sb", "argv": []string{"echo"}}})
	if err == nil && (res == nil || !res.IsError) {
		t.Fatal("a read server ran sandbox_exec")
	}
	if n := len(h.fake.RequestsTo("POST", "/v1/sandboxes/sb/exec")); n != 0 {
		t.Errorf("the fake got %d exec requests, want 0", n)
	}
}

func TestNewErrors(t *testing.T) {
	fake := clienttest.New(t)
	c := newClient(t, fake)
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		opts Options
		want string
	}{
		{"no client", Options{Scope: ScopeRun}, "client is missing"},
		{"no scope", Options{Client: c}, "unknown scope"},
		{"bad scope", Options{Client: c, Scope: "root"}, "unknown scope"},
		{"unknown tool", Options{Client: c, Scope: ScopeRun, Tools: []string{"shell"}}, "unknown tool"},
		{"tool above scope", Options{Client: c, Scope: ScopeRead, Tools: []string{"sandbox_exec"}}, "needs the run scope"},
		{"file_read with read", Options{Client: c, Scope: ScopeRead, Tools: []string{"file_read"}}, "needs the run scope"},
		{"relative root", Options{Client: c, Scope: ScopeRun, WorkspaceRoots: []string{"work"}}, "not an absolute path"},
		{"missing root", Options{Client: c, Scope: ScopeRun, WorkspaceRoots: []string{filepath.Join(t.TempDir(), "gone")}}, "cannot use the workspace root"},
		{"file root", Options{Client: c, Scope: ScopeRun, WorkspaceRoots: []string{file}}, "not a folder"},
		{"NUL root", Options{Client: c, Scope: ScopeRun, WorkspaceRoots: []string{"/a\x00b"}}, "NUL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(tc.opts)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("New: error %v, want one with %q", err, tc.want)
			}
		})
	}
}

func TestCheckWorkspaceLocal(t *testing.T) {
	base := t.TempDir()
	rootA := filepath.Join(base, "a")
	rootB := filepath.Join(base, "b")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{rootA, filepath.Join(rootA, "proj"), rootB, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// A link in a root that points out of the roots.
	if err := os.Symlink(outside, filepath.Join(rootA, "escape")); err != nil {
		t.Skipf("cannot make a symbolic link: %v", err)
	}
	// A link to a root, used as a root: the real path counts.
	linkRoot := filepath.Join(base, "link")
	if err := os.Symlink(rootB, linkRoot); err != nil {
		t.Fatal(err)
	}
	fake := clienttest.New(t)
	s, err := New(Options{Client: newClient(t, fake), Scope: ScopeRun, WorkspaceRoots: []string{rootA, linkRoot}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		ws   string
		want string // "" for an error
	}{
		{rootA, rootA},
		{filepath.Join(rootA, "proj"), filepath.Join(rootA, "proj")},
		{"proj", filepath.Join(rootA, "proj")},
		{filepath.Join(rootA, "proj", "..", "proj"), filepath.Join(rootA, "proj")},
		{linkRoot, linkRoot},
		{outside, ""},
		{filepath.Join(rootA, ".."), ""},
		{"../outside", ""},
		{filepath.Join(rootA, "escape"), ""},
		{filepath.Join(rootA, "missing"), ""},
		{base, ""},
		{filepath.VolumeName(base) + string(filepath.Separator), ""},
		{filepath.Join(base, "a-other"), ""},
	} {
		got, err := s.checkWorkspace(tc.ws)
		switch {
		case tc.want == "" && err == nil:
			t.Errorf("checkWorkspace(%q) = %q, want an error", tc.ws, got)
		case tc.want != "" && err != nil:
			t.Errorf("checkWorkspace(%q): %v", tc.ws, err)
		case got != tc.want:
			t.Errorf("checkWorkspace(%q) = %q, want %q", tc.ws, got, tc.want)
		}
	}
}

func TestCheckWorkspaceNoRoots(t *testing.T) {
	fake := clienttest.New(t)
	s, err := New(Options{Client: newClient(t, fake), Scope: ScopeRun})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.checkWorkspace(t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "no workspace roots") {
		t.Errorf("checkWorkspace with no roots: %v", err)
	}
}

func TestCheckWorkspaceRemote(t *testing.T) {
	// An ssh host makes a remote client. New does not connect.
	c, err := client.New("ssh://user@host.invalid")
	if err != nil {
		t.Skipf("no remote client: %v", err)
	}
	if !c.Remote() {
		t.Skip("the ssh client is not remote")
	}
	if _, err := New(Options{Client: c, Scope: ScopeRun, WorkspaceRoots: []string{"work"}}); err == nil {
		t.Error("New accepted a relative root for a remote daemon")
	}
	// The roots of a remote daemon are paths on its host: they need not
	// exist here.
	s, err := New(Options{Client: c, Scope: ScopeRun, WorkspaceRoots: []string{"/srv/work/", "/"}})
	if err != nil {
		t.Fatal(err)
	}
	s.roots = s.roots[:1]
	for _, tc := range []struct{ ws, want string }{
		{"/srv/work", "/srv/work"},
		{"/srv/work/a/../b", "/srv/work/b"},
		{"proj", "/srv/work/proj"},
		{"/srv/workshop", ""},
		{"/srv", ""},
		{"../x", ""},
	} {
		got, err := s.checkWorkspace(tc.ws)
		switch {
		case tc.want == "" && err == nil:
			t.Errorf("checkWorkspace(%q) = %q, want an error", tc.ws, got)
		case tc.want != "" && (err != nil || got != tc.want):
			t.Errorf("checkWorkspace(%q) = %q, %v, want %q", tc.ws, got, err, tc.want)
		}
	}
}

func TestWithin(t *testing.T) {
	for _, tc := range []struct {
		root, p string
		want    bool
	}{
		{"/a", "/a", true},
		{"/a", "/a/b", true},
		{"/a", "/ab", false},
		{"/a", "/", false},
		{"/", "/x", true},
		{"/a", "/a/..b", true},
	} {
		if got := withinSlash(tc.root, tc.p); got != tc.want {
			t.Errorf("withinSlash(%q, %q) = %v, want %v", tc.root, tc.p, got, tc.want)
		}
		if filepath.Separator == '/' {
			if got := withinLocal(tc.root, tc.p); got != tc.want {
				t.Errorf("withinLocal(%q, %q) = %v, want %v", tc.root, tc.p, got, tc.want)
			}
		}
	}
}

func TestCleanText(t *testing.T) {
	for _, tc := range []struct {
		in   string
		max  int
		want string
	}{
		{"plain", 64, "plain"},
		{"a\nb\x1b[31mc", 64, "a b [31mc"},
		{"a\u202eb\u2028c", 64, "a b c"},
		{"bad\xffutf8", 64, "bad utf8"},
		{"tag\U000E0041\U000E007Fend", 64, "tag  end"},
		{"abcdefghij", 5, "abcde..."},
		{"  padded  ", 64, "padded"},
	} {
		if got := cleanText(tc.in, tc.max); got != tc.want {
			t.Errorf("cleanText(%q, %d) = %q, want %q", tc.in, tc.max, got, tc.want)
		}
	}
}

func TestCheckName(t *testing.T) {
	for _, name := range []string{"", "a/b", "a\nb", strings.Repeat("x", maxName+1), "bad\xff", ".", ".."} {
		if err := checkName(name); err == nil {
			t.Errorf("checkName(%q) accepted a bad name", name)
		}
	}
	for _, name := range []string{"sb", "claude-proj", "abc123def456"} {
		if err := checkName(name); err != nil {
			t.Errorf("checkName(%q): %v", name, err)
		}
	}
}

// TestLogHasNoArguments checks that the log names the tools but holds no
// argument, result or error text.
func TestLogHasNoArguments(t *testing.T) {
	h := newHarness(t, Options{})
	h.addRunning("sb")
	var out execOut
	h.call("sandbox_exec", map[string]any{"name": "sb", "argv": []string{"echo", "secret-argument-1"}, "env": map[string]string{"TOKEN": "secret-env-2"}}, &out)
	if !strings.Contains(out.Stdout, "secret-argument-1") {
		t.Fatalf("stdout = %q", out.Stdout)
	}
	h.callErr("file_read", map[string]any{"name": "sb", "path": "/secret-path-3"})
	h.callErr("sandbox_get", map[string]any{"name": "secret-name-4"})
	logs := h.logs.String()
	if !strings.Contains(logs, "tool=sandbox_exec") || !strings.Contains(logs, "tool=file_read") {
		t.Errorf("the log does not name the tools:\n%s", logs)
	}
	if !strings.Contains(logs, "result=not_found") {
		t.Errorf("the log has no result class:\n%s", logs)
	}
	if strings.Contains(logs, "secret-") {
		t.Errorf("the log has an argument or a result:\n%s", logs)
	}
}

func TestCloseStopsNewCommands(t *testing.T) {
	h := newHarness(t, Options{})
	h.addRunning("sb")
	if err := h.srv.Close(); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.Close(); err != nil {
		t.Fatal(err)
	}
	msg := h.callErr("sandbox_exec", map[string]any{"name": "sb", "argv": []string{"echo", "x"}})
	if !strings.Contains(msg, "stopping") {
		t.Errorf("error = %q, want one that tells the server stops", msg)
	}
}

func TestToolAnnotations(t *testing.T) {
	h := newHarness(t, Options{})
	res, err := h.cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range res.Tools {
		a := tool.Annotations
		if a == nil || a.Title == "" {
			t.Errorf("%s has no annotations", tool.Name)
			continue
		}
		read := registry[tool.Name].scope == ScopeRead || tool.Name == "file_read"
		if a.ReadOnlyHint != read {
			t.Errorf("%s: readOnlyHint = %v, want %v", tool.Name, a.ReadOnlyHint, read)
		}
		if tool.Description == "" || tool.InputSchema == nil || tool.OutputSchema == nil {
			t.Errorf("%s has no description or schema", tool.Name)
		}
	}
}

// TestServeStdio serves a session on the standard input and output of the
// process. The end of the input ends the session, and the server kills the
// background commands.
func TestServeStdio(t *testing.T) {
	fake := clienttest.New(t)
	fake.AddSandbox(api.Sandbox{Name: "sb", Agent: "shell", Mode: api.Mountless})
	fake.Lock()
	fake.ExecFunc = testExec
	fake.Unlock()
	srv, err := New(Options{Client: newClient(t, fake), Scope: ScopeRun})
	if err != nil {
		t.Fatal(err)
	}
	srv.killGrace = 100 * time.Millisecond

	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldIn, oldOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = inR, outW
	served := make(chan error, 1)
	go func() { served <- srv.ServeStdio(context.Background()) }()
	restored := false
	restore := func() {
		if !restored {
			os.Stdin, os.Stdout = oldIn, oldOut
			restored = true
		}
	}
	t.Cleanup(func() {
		restore()
		inR.Close()
		outW.Close()
		outR.Close()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, &mcp.IOTransport{Reader: outR, Writer: inW}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "sandbox_exec", Arguments: map[string]any{"name": "sb", "argv": []string{"block"}, "background": true}})
	if err != nil || res.IsError {
		t.Fatalf("sandbox_exec: %v %s", err, resultText(res))
	}
	_ = cs.Close()
	select {
	case err := <-served:
		if err != nil {
			t.Errorf("ServeStdio = %v, want nil at the end of the input", err)
		}
	case <-ctx.Done():
		t.Fatal("ServeStdio did not return at the end of the input")
	}
	restore()
	fake.Lock()
	var sigs []string
	for _, x := range fake.Execs {
		sigs = append(sigs, x.Signals...)
	}
	fake.Unlock()
	if !slices.Contains(sigs, "SIGKILL") {
		t.Errorf("signals = %v, want SIGKILL from Close", sigs)
	}
}
