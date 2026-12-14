package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm/sandpit/internal/config"
	"github.com/itbm/sandpit/internal/credentials"
	"github.com/itbm/sandpit/internal/guestproto"
	"github.com/itbm/sandpit/internal/mcpdef"
	"github.com/itbm/sandpit/internal/mcpgw"
	"github.com/itbm/sandpit/internal/policy"
	"github.com/itbm/sandpit/internal/secrets"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// HelperProcess is the process of a stdio server of the broker.
var _ mcpgw.StdioProcess = (*HelperProcess)(nil)

// stdioServer returns a valid definition of a stdio server.
func stdioServer(name string) mcpdef.Server {
	return mcpdef.Server{
		Name:         name,
		Scope:        secrets.ScopeGlobal,
		Source:       mcpdef.SourceUser,
		Approved:     true,
		Transport:    mcpdef.TransportStdio,
		Command:      []string{"npx", "-y", "@example/mcp-server"},
		Env:          map[string]string{"MCP_ROOT": "/data"},
		NetworkAllow: []string{"registry.npmjs.org"},
		Enabled:      true,
	}
}

// runningParent makes and starts a mountless sandbox of the claude agent.
func runningParent(te *testEnv) *Sandbox {
	te.t.Helper()
	sb := te.create(CreateRequest{Agent: "claude", Start: true})
	if sb.State != StateRunning {
		te.t.Fatalf("the parent has the state %s", sb.State)
	}
	return sb
}

func ensureHelper(te *testEnv, parent string, srv mcpdef.Server) *Sandbox {
	te.t.Helper()
	name, err := te.m.EnsureHelper(context.Background(), parent, srv)
	if err != nil {
		te.t.Fatalf("EnsureHelper: %v", err)
	}
	return te.get(name)
}

func waitState(te *testEnv, key string, want State) {
	te.t.Helper()
	eventually(te.t, string(want)+" state of "+key, func() bool {
		sb, err := te.m.Lookup(key)
		return err == nil && sb.State == want
	})
}

func templateHosts(te *testEnv, name string) []string {
	var out []string
	for _, r := range te.pol.Rules(name, false) {
		if r.Source == policy.SourceTemplate {
			out = append(out, r.Hosts...)
		}
	}
	return out
}

func TestHelperName(t *testing.T) {
	hashed := regexp.MustCompile(`-[0-9a-f]{6}$`)
	long := strings.Repeat("a", 60)
	cases := []struct {
		parent, server string
		want           string // "" means a hashed name
	}{
		{"claude-app", "fs", "claude-app-mcp-fs"},
		{"my.box", "git-hub", "my.box-mcp-git-hub"},
		{long, "fs", ""},
		{"claude-app", "fs-", ""},
		{strings.Repeat("b", 50) + ".c", "longservername", ""},
	}
	for _, c := range cases {
		got := helperName(c.parent, c.server)
		if err := validateName(got); err != nil {
			t.Errorf("helperName(%q, %q) = %q: %v", c.parent, c.server, got, err)
		}
		if c.want != "" {
			if got != c.want {
				t.Errorf("helperName(%q, %q) = %q, want %q", c.parent, c.server, got, c.want)
			}
			continue
		}
		if !hashed.MatchString(got) || len(got) > maxNameLen {
			t.Errorf("helperName(%q, %q) = %q, want a cut name with a hash", c.parent, c.server, got)
		}
		if again := helperName(c.parent, c.server); again != got {
			t.Errorf("helperName is not stable: %q and %q", got, again)
		}
	}
	// Two parents with the same start get different names.
	if helperName(long+"x", "fs") == helperName(long+"y", "fs") {
		t.Error("two long parents get the same helper name")
	}
	if h := hashedHelperName("claude-app", "fs"); !strings.HasPrefix(h, "claude-app-mcp-fs-") || !hashed.MatchString(h) {
		t.Errorf("hashedHelperName = %q", h)
	}
}

func TestHelperResources(t *testing.T) {
	s := config.Defaults()
	got := helperResources(mcpdef.Resources{}, s)
	if got.CPUs != config.DefaultMCPHelperCPUs || got.MemoryBytes != config.DefaultMCPHelperMemory || got.DiskBytes != 0 {
		t.Errorf("defaults: %+v", got)
	}
	got = helperResources(mcpdef.Resources{MemoryBytes: 1 << 30, DiskBytes: 2 << 30, CPUs: 1 << 20}, s)
	if got.MemoryBytes != 1<<30 || got.DiskBytes != 2<<30 || got.CPUs < 1 || got.CPUs >= 1<<20 {
		t.Errorf("server resources: %+v", got)
	}
}

// TestHelperLifecycle checks that a helper follows its parent: it starts
// at the first use, stops with the parent, starts again at the next use,
// and goes with the parent.
func TestHelperLifecycle(t *testing.T) {
	te := newTestEnv(t)
	parent := runningParent(te)
	srv := stdioServer("fs")
	h := ensureHelper(te, parent.Name, srv)

	if h.Name != parent.Name+"-mcp-fs" || h.State != StateRunning {
		t.Fatalf("helper %s has the state %s", h.Name, h.State)
	}
	want := HelperInfo{Kind: HelperKindMCP, Parent: parent.Name, ParentID: parent.ID, Server: "global/fs", Spec: helperSpec(srv)}
	if h.Helper == nil || !sameHelper(h.Helper, want) {
		t.Fatalf("helper info: %+v", h.Helper)
	}
	if h.Agent != helperAgent || h.Mode != ModeMountless || h.Backend != parent.Backend || h.Docker == nil || *h.Docker {
		t.Errorf("helper: agent %s, mode %s, backend %s, docker %v", h.Agent, h.Mode, h.Backend, h.Docker)
	}
	if h.Labels[LabelMCPParent] != parent.Name || h.Labels[LabelMCPServer] != "global/fs" {
		t.Errorf("helper labels: %v", h.Labels)
	}
	if h.Resources.CPUs != 1 || h.Resources.MemoryBytes != 512<<20 || h.Resources.DiskBytes != 1<<30 {
		t.Errorf("helper resources: %+v", h.Resources)
	}
	if h.MCPToken != "" {
		t.Error("a helper has an MCP gateway token")
	}
	g := te.drv.spec(h.ID).Guest
	if g.AgentAutostart || g.Browser || g.Docker || g.RegistryMirror != "" || g.SSHAgent {
		t.Errorf("helper guest config: autostart %v, browser %v, docker %v, mirror %q, ssh %v", g.AgentAutostart, g.Browser, g.Docker, g.RegistryMirror, g.SSHAgent)
	}
	if g.Env["MCP_ROOT"] != "/data" || g.Env["SANDPIT_SANDBOX"] != h.Name {
		t.Errorf("helper guest variables: MCP_ROOT=%q SANDPIT_SANDBOX=%q", g.Env["MCP_ROOT"], g.Env["SANDPIT_SANDBOX"])
	}
	hosts := templateHosts(te, h.Name)
	if !slices.Contains(hosts, "registry.npmjs.org") || slices.Contains(hosts, "api.anthropic.com:443") {
		t.Errorf("template rules of the helper: %v", hosts)
	}
	if !slices.Contains(templateHosts(te, parent.Name), "api.anthropic.com:443") {
		t.Errorf("template rules of the parent: %v", templateHosts(te, parent.Name))
	}

	// The second use finds the helper.
	starts := te.drv.startCount(h.ID)
	if again := ensureHelper(te, parent.ID, srv); again.ID != h.ID || te.drv.startCount(h.ID) != starts {
		t.Errorf("the second EnsureHelper made or started a helper: %s", again.ID)
	}
	if got := te.m.HelperName(parent.Name, "global/fs"); got != h.Name {
		t.Errorf("HelperName = %q", got)
	}
	if got := te.m.HelperName("other", "fs"); got != "other-mcp-fs" {
		t.Errorf("HelperName of an unknown parent = %q", got)
	}

	// The helper stops with the parent.
	te.mustOp(te.m.Stop(context.Background(), parent.ID, 0))
	waitState(te, h.ID, StateStopped)
	if _, err := te.m.EnsureHelper(context.Background(), parent.Name, srv); err == nil {
		t.Fatal("EnsureHelper works for a parent that does not run")
	} else {
		wantCode(t, err, CodeConflict)
	}

	// The next use starts it again.
	te.mustOp(te.m.Start(context.Background(), parent.ID))
	if again := ensureHelper(te, parent.Name, srv); again.ID != h.ID || again.State != StateRunning {
		t.Fatalf("the helper after the restart of the parent: %s %s", again.ID, again.State)
	}

	// The helper goes with the parent.
	te.mustOp(te.m.Remove(context.Background(), parent.ID, true))
	eventually(t, "the removal of the helper", func() bool {
		_, err := te.m.Lookup(h.ID)
		return err != nil
	})
	if !te.drv.removed(h.ID) {
		t.Error("the driver did not remove the helper")
	}
}

// TestHelperRefusals checks the requests that EnsureHelper refuses.
func TestHelperRefusals(t *testing.T) {
	te := newTestEnv(t)
	parent := runningParent(te)
	h := ensureHelper(te, parent.Name, stdioServer("fs"))

	// A helper cannot have helpers.
	_, err := te.m.EnsureHelper(context.Background(), h.Name, stdioServer("git"))
	wantCode(t, err, CodeInvalid)

	_, err = te.m.EnsureHelper(context.Background(), "nosuch", stdioServer("fs"))
	wantCode(t, err, CodeNotFound)

	remote := stdioServer("web")
	remote.Transport, remote.Command, remote.URL = mcpdef.TransportHTTP, nil, "https://mcp.example.com/mcp"
	_, err = te.m.EnsureHelper(context.Background(), parent.Name, remote)
	wantCode(t, err, CodeInvalid)

	bad := stdioServer("fs")
	bad.Command = nil
	_, err = te.m.EnsureHelper(context.Background(), parent.Name, bad)
	wantCode(t, err, CodeInvalid)

	agent := stdioServer("fs")
	agent.Agents = []string{"claude", "nosuchagent"}
	_, err = te.m.EnsureHelper(context.Background(), parent.Name, agent)
	wantCode(t, err, CodeInvalid)

	image := stdioServer("fs")
	image.Image = "UPPER/Case::bad"
	_, err = te.m.EnsureHelper(context.Background(), parent.Name, image)
	wantCode(t, err, CodeInvalid)

	// StartHelperProcess runs only in a helper.
	_, err = te.m.StartHelperProcess(context.Background(), parent.Name, []string{"true"}, nil)
	wantCode(t, err, CodeInvalid)

	// A client cannot set the labels of a helper.
	_, err = te.m.Create(context.Background(), CreateRequest{Agent: "shell", Labels: map[string]string{LabelMCPParent: parent.Name}})
	wantCode(t, err, CodeInvalid)

	// A create never uses a helper.
	_, err = te.m.Create(context.Background(), CreateRequest{Agent: helperAgent, Name: h.Name})
	wantCode(t, err, CodeConflict)
	shell := te.create(CreateRequest{Agent: helperAgent})
	if shell.ID == h.ID || shell.Helper != nil || shell.MCPToken == "" {
		t.Errorf("a create of the shell agent used the helper or has no token: %s", shell.Name)
	}
}

// TestHelperSecretEnv checks the secrets of a helper: only the services
// and custom secrets of the server are bound, and each variable gets the
// placeholder of its binding.
func TestHelperSecretEnv(t *testing.T) {
	store, err := credentials.OpenCustomStore("")
	if err != nil {
		t.Fatal(err)
	}
	te := newTestEnv(t, func(_ *testEnv, o *Options) { o.CustomSecrets = store })
	for _, c := range []credentials.Custom{
		{Scope: secrets.ScopeGlobal, Name: "mykey", Host: "api.example.com", Env: []string{"MYKEY_TOKEN"}, Prefix: "mk_"},
		{Scope: secrets.ScopeGlobal, Name: "other", Host: "other.example.com", Prefix: credentials.DefaultCustomPrefix},
	} {
		if _, err := store.Put(c); err != nil {
			t.Fatal(err)
		}
	}
	parent := runningParent(te)
	srv := stdioServer("fs")
	srv.Secrets = map[string]string{"GITHUB_PERSONAL_ACCESS_TOKEN": "github", "MY_KEY": "mykey", "LATER_KEY": "later"}
	h := ensureHelper(te, parent.Name, srv)

	var services, custom []string
	placeholder := map[string]string{}
	for _, b := range h.Creds.Bindings {
		if b.Custom {
			custom = append(custom, b.Service)
		} else {
			services = append(services, b.Service)
		}
		placeholder[b.Service] = b.Placeholder
	}
	if !slices.Equal(services, []string{"github"}) || !slices.Equal(custom, []string{"mykey"}) {
		t.Fatalf("helper bindings: services %v, custom %v", services, custom)
	}
	env := te.drv.spec(h.ID).Guest.Env
	if env["GITHUB_PERSONAL_ACCESS_TOKEN"] != placeholder["github"] || placeholder["github"] == "" {
		t.Errorf("GITHUB_PERSONAL_ACCESS_TOKEN = %q, want the github placeholder", env["GITHUB_PERSONAL_ACCESS_TOKEN"])
	}
	if env["MY_KEY"] != placeholder["mykey"] || !strings.HasPrefix(env["MY_KEY"], "mk_") {
		t.Errorf("MY_KEY = %q, want the mykey placeholder", env["MY_KEY"])
	}
	if _, ok := env["LATER_KEY"]; ok {
		t.Error("a secret with no binding gives a variable")
	}
	if !slices.ContainsFunc(h.Warnings, func(w string) bool { return strings.Contains(w, `"later"`) }) {
		t.Errorf("no warning for the unknown secret: %v", h.Warnings)
	}
	if h.Helper.SecretEnv["MY_KEY"] != "mykey" {
		t.Errorf("helper secret variables: %v", h.Helper.SecretEnv)
	}

	// A custom secret that is defined later binds at the next start.
	if _, err := store.Put(credentials.Custom{Scope: secrets.ScopeGlobal, Name: "later", Host: "later.example.com", Prefix: "lt_"}); err != nil {
		t.Fatal(err)
	}
	te.mustOp(te.m.Stop(context.Background(), h.ID, 0))
	h = ensureHelper(te, parent.Name, srv)
	env = te.drv.spec(h.ID).Guest.Env
	if !strings.HasPrefix(env["LATER_KEY"], "lt_") {
		t.Errorf("LATER_KEY after the restart = %q", env["LATER_KEY"])
	}
	if slices.ContainsFunc(h.Creds.Bindings, func(b credentials.Binding) bool { return b.Service == "other" }) {
		t.Error("the helper binds a custom secret that its server does not name")
	}
	// The parent keeps all its bindings.
	if p := te.get(parent.ID); !slices.ContainsFunc(p.Creds.Bindings, func(b credentials.Binding) bool { return b.Service == "other" }) {
		t.Error("the parent lost a custom binding")
	}
}

// TestHelperDefinitionChange checks that a changed definition gives a new
// helper, and that a helper that the user removed comes back.
func TestHelperDefinitionChange(t *testing.T) {
	te := newTestEnv(t)
	parent := runningParent(te)
	srv := stdioServer("fs")
	h := ensureHelper(te, parent.Name, srv)

	// The command is not part of the helper.
	cmd := srv
	cmd.Command = []string{"uvx", "other"}
	if again := ensureHelper(te, parent.Name, cmd); again.ID != h.ID {
		t.Error("a new command made a new helper")
	}

	changed := srv
	changed.Env = map[string]string{"MCP_ROOT": "/other"}
	h2 := ensureHelper(te, parent.Name, changed)
	if h2.ID == h.ID || h2.Name != h.Name || h2.Helper.Spec == h.Helper.Spec {
		t.Fatalf("a changed definition kept the helper: %s %s", h2.ID, h2.Helper.Spec)
	}
	if _, err := te.m.Lookup(h.ID); err == nil {
		t.Error("the old helper is still there")
	}

	te.mustOp(te.m.Remove(context.Background(), h2.ID, true))
	h3 := ensureHelper(te, parent.Name, changed)
	if h3.ID == h2.ID || h3.State != StateRunning {
		t.Errorf("the helper after a remove: %s %s", h3.ID, h3.State)
	}

	// A name that another sandbox has gives the hashed name.
	other := stdioServer("git")
	taken := te.create(CreateRequest{Agent: "claude", Name: parent.Name + "-mcp-git"})
	h4 := ensureHelper(te, parent.Name, other)
	if h4.ID == taken.ID || h4.Name != hashedHelperName(parent.Name, "git") {
		t.Errorf("helper name when the name is taken: %s", h4.Name)
	}
}

// TestHelperIdleStop checks the idle stop of a helper.
func TestHelperIdleStop(t *testing.T) {
	te := newTestEnv(t)
	parent := runningParent(te)
	h := ensureHelper(te, parent.Name, stdioServer("fs"))

	setIdle := func(d time.Duration) {
		v := config.Duration(d)
		te.setSettings(func(s *config.Settings) { s.MCP.Helper.IdleTimeout = &v })
	}
	setIdle(0)
	te.mi.checkHelpers()
	time.Sleep(50 * time.Millisecond)
	if sb, _ := te.m.Lookup(h.ID); sb.State != StateRunning {
		t.Fatalf("an idle timeout of 0 stopped the helper: %s", sb.State)
	}

	setIdle(time.Hour)
	te.mi.checkHelpers()
	time.Sleep(50 * time.Millisecond)
	if sb, _ := te.m.Lookup(h.ID); sb.State != StateRunning {
		t.Fatalf("a used helper stopped: %s", sb.State)
	}

	// A process that waits for an answer keeps the helper.
	e, _ := te.mi.lookup(h.ID)
	p := newHelperProcess(nil)
	p.lastWrite.Store(time.Now().UnixNano())
	te.mi.mu.Lock()
	e.helper.procs[p] = struct{}{}
	te.mi.mu.Unlock()
	setIdle(time.Millisecond)
	time.Sleep(5 * time.Millisecond)
	te.mi.checkHelpers()
	time.Sleep(50 * time.Millisecond)
	if sb, _ := te.mi.lookupCopy(h.ID); sb.State != StateRunning {
		t.Fatalf("a helper with a busy process stopped: %s", sb.State)
	}

	// A tool call that is longer than mcp.call_timeout keeps the helper
	// while it is shorter than the time limit of the server.
	long := stdioServer("fs")
	long.Timeout = time.Hour
	ensureHelper(te, parent.Name, long)
	p.lastWrite.Store(time.Now().Add(-5 * time.Minute).UnixNano())
	time.Sleep(5 * time.Millisecond)
	te.mi.checkHelpers()
	time.Sleep(50 * time.Millisecond)
	if sb, _ := te.mi.lookupCopy(h.ID); sb.State != StateRunning {
		t.Fatalf("a helper with a long tool call stopped: %s", sb.State)
	}
	te.mi.mu.Lock()
	if helperIdleLocked(e, time.Now(), time.Millisecond, time.Minute) {
		t.Error("the time limit of the server does not keep the helper")
	}
	e.helper.timeout = 0
	if !helperIdleLocked(e, time.Now(), time.Millisecond, time.Minute) {
		t.Error("a call that is older than both time limits keeps the helper")
	}
	delete(e.helper.procs, p)
	te.mi.mu.Unlock()

	te.mi.checkHelpers()
	waitState(te, h.ID, StateStopped)
	if sb, _ := te.m.Lookup(parent.ID); sb.State != StateRunning {
		t.Errorf("the idle stop of the helper changed the parent: %s", sb.State)
	}
}

// TestHelperFollowsParentAfterRestart checks that a new daemon stops the
// helper of a parent that stopped while no daemon ran.
func TestHelperFollowsParentAfterRestart(t *testing.T) {
	te := newTestEnv(t)
	parent := runningParent(te)
	h := ensureHelper(te, parent.Name, stdioServer("fs"))
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	te.drv.crash(parent.ID)
	te.open(te.options())
	te.mi.kickHelpers()
	waitState(te, h.ID, StateStopped)
	if sb := te.get(h.ID); sb.Helper == nil || sb.Helper.ParentID != parent.ID {
		t.Errorf("the helper info after a restart: %+v", sb.Helper)
	}
}

// TestMCPToken checks the MCP gateway token of a sandbox.
func TestMCPToken(t *testing.T) {
	te := newTestEnv(t)
	op := te.mustOp(te.m.Create(context.Background(), CreateRequest{Agent: "claude"}))
	if op.Sandbox.MCPToken != "" {
		t.Error("the operation shows the MCP gateway token")
	}
	sb := te.get(op.Sandbox.ID)
	if !validMCPToken(sb.MCPToken) {
		t.Fatalf("token %q", sb.MCPToken)
	}
	if publicSandbox(sb).MCPToken != "" {
		t.Error("publicSandbox keeps the token")
	}
	other := te.create(CreateRequest{Agent: "claude", Name: "other"})
	if other.MCPToken == sb.MCPToken {
		t.Error("two sandboxes have the same token")
	}

	// A sandbox of an earlier version gets a token at its next start.
	e, _ := te.mi.lookup(sb.ID)
	te.mi.update(e, func(s *Sandbox) { s.MCPToken = "" })
	te.mustOp(te.m.Start(context.Background(), sb.ID))
	started := te.get(sb.ID)
	if !validMCPToken(started.MCPToken) || started.MCPToken == sb.MCPToken {
		t.Errorf("token after the start: %q", started.MCPToken)
	}
	// The token stays after a restart of the daemon.
	te.reopen()
	if again := te.get(sb.ID); again.MCPToken != started.MCPToken {
		t.Errorf("token after a restart: %q", again.MCPToken)
	}
}

func TestCheckHelperState(t *testing.T) {
	good := func() *Sandbox {
		return &Sandbox{Mode: ModeMountless, Helper: &HelperInfo{
			Kind: HelperKindMCP, Parent: "claude-app", ParentID: "0123456789ab", Server: "global/fs",
			SecretEnv: map[string]string{"TOKEN": "github"}, Spec: strings.Repeat("a", 32),
		}}
	}
	if err := checkHelperState(good()); err != nil {
		t.Fatalf("a good helper: %v", err)
	}
	bad := map[string]func(*Sandbox){
		"kind":       func(sb *Sandbox) { sb.Helper.Kind = "other" },
		"parent":     func(sb *Sandbox) { sb.Helper.Parent = "-bad" },
		"parent id":  func(sb *Sandbox) { sb.Helper.ParentID = "xyz" },
		"server":     func(sb *Sandbox) { sb.Helper.Server = "global/Bad" },
		"no scope":   func(sb *Sandbox) { sb.Helper.Server = "fs" },
		"mode":       func(sb *Sandbox) { sb.Mode = ModeDirect },
		"spec":       func(sb *Sandbox) { sb.Helper.Spec = "a\nb" },
		"env name":   func(sb *Sandbox) { sb.Helper.SecretEnv = map[string]string{"1X": "github"} },
		"env secret": func(sb *Sandbox) { sb.Helper.SecretEnv = map[string]string{"X": "../x"} },
	}
	for name, f := range bad {
		sb := good()
		f(sb)
		if err := checkHelperState(sb); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	// A bad token goes, and a helper has no token.
	sb := &Sandbox{MCPToken: "sandpit-mcp-short"}
	if err := checkHelperState(sb); err != nil || sb.MCPToken != "" {
		t.Errorf("bad token: %v %q", err, sb.MCPToken)
	}
	sb = good()
	sb.MCPToken = newMCPToken()
	if err := checkHelperState(sb); err != nil || sb.MCPToken != "" {
		t.Errorf("helper token: %v %q", err, sb.MCPToken)
	}
	tok := newMCPToken()
	sb = &Sandbox{MCPToken: tok}
	if err := checkHelperState(sb); err != nil || sb.MCPToken != tok {
		t.Errorf("good token: %v %q", err, sb.MCPToken)
	}
}

// echoAttach serves an attach stream like a stdio server that echoes its
// input: it writes one line of error output, sends each input frame back
// as output, and ends with the exit code 0 when its input closes, or 143
// at SIGTERM. With ignoreTerm, it ends only at SIGKILL, with 137.
func echoAttach(ignoreTerm bool) func(guestproto.Request, net.Conn) {
	return func(_ guestproto.Request, st net.Conn) {
		_ = guestproto.WriteTyped(st, guestproto.FrameStderr, []byte("server ready\n"))
		exit := func(code int) {
			b, _ := json.Marshal(guestproto.Exit{ExitCode: code})
			_ = guestproto.WriteTyped(st, guestproto.FrameExit, b)
		}
		for {
			typ, data, err := guestproto.ReadTyped(st)
			if err != nil {
				return
			}
			switch typ {
			case guestproto.FrameStdin:
				_ = guestproto.WriteTyped(st, guestproto.FrameStdout, data)
			case guestproto.FrameCloseStdin:
				exit(0)
				return
			case guestproto.FrameSignal:
				var s guestproto.Signal
				_ = json.Unmarshal(data, &s)
				switch {
				case s.Signal == "SIGKILL":
					exit(137)
					return
				case s.Signal == "SIGTERM" && !ignoreTerm:
					exit(143)
					return
				}
			}
		}
	}
}

// TestHelperProcess checks a process in a helper: input, output, error
// output, exit code, Kill and the stop of the helper.
func TestHelperProcess(t *testing.T) {
	te := newTestEnv(t)
	parent := runningParent(te)
	h := ensureHelper(te, parent.Name, stdioServer("fs"))
	g := te.drv.guest(h.ID)
	g.mu.Lock()
	g.attach = echoAttach(false)
	g.mu.Unlock()

	start := func() *HelperProcess {
		t.Helper()
		p, err := te.m.StartHelperProcess(context.Background(), h.Name, []string{"npx", "server"}, map[string]string{"EXTRA": "1"})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := start()
	starts := g.ops(guestproto.OpExecStart)
	last := starts[len(starts)-1]
	if !slices.Equal(last.Argv, []string{"npx", "server"}) || last.TTY || !last.Stdin || last.Env["EXTRA"] != "1" {
		t.Errorf("exec start: argv %v, tty %v, stdin %v, env %v", last.Argv, last.TTY, last.Stdin, last.Env)
	}
	big := bytes.Repeat([]byte("x"), maxStdinChunk*2+10)
	msg := append([]byte(`{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n"), big...)
	go func() { _, _ = p.Stdin().Write(msg) }()
	got := make([]byte, len(msg))
	if _, err := io.ReadFull(p.Stdout(), got); err != nil || !bytes.Equal(got, msg) {
		t.Fatalf("echo: %v (%d bytes)", err, len(got))
	}
	if p.ExitCode() != -1 {
		t.Error("ExitCode before the end is not -1")
	}
	if err := p.Stdin().Close(); err != nil {
		t.Fatal(err)
	}
	if code := p.Wait(); code != 0 {
		t.Errorf("exit code %d", code)
	}
	if !strings.Contains(p.Stderr(), "server ready") || p.StoppedByHost() {
		t.Errorf("stderr %q, stopped by host %v", p.Stderr(), p.StoppedByHost())
	}
	if _, err := io.ReadAll(p.Stdout()); err != nil {
		t.Errorf("stdout after the end: %v", err)
	}
	if _, err := p.Stdin().Write([]byte("x")); err == nil {
		t.Error("a write after the end works")
	}
	e, _ := te.mi.lookup(h.ID)
	eventually(t, "the end of the process in the helper state", func() bool {
		te.mi.mu.Lock()
		defer te.mi.mu.Unlock()
		return len(e.helper.procs) == 0
	})

	// Kill sends SIGTERM.
	p = start()
	p.Kill()
	select {
	case <-p.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Kill did not stop the process")
	}
	if p.ExitCode() != 143 {
		t.Errorf("exit code after Kill: %d", p.ExitCode())
	}

	// The stop of the helper ends the process, and the end is not a
	// failure of the server.
	p = start()
	te.mustOp(te.m.Stop(context.Background(), h.ID, 0))
	select {
	case <-p.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the stop of the helper did not end the process")
	}
	if !p.StoppedByHost() || p.ExitCode() != -1 {
		t.Errorf("after the stop: stopped by host %v, exit code %d", p.StoppedByHost(), p.ExitCode())
	}
}

// frameWriter writes the output of an MCP server as stdout frames.
type frameWriter func(typ byte, b []byte) error

func (w frameWriter) Write(b []byte) (int, error) {
	if err := w(guestproto.FrameStdout, b); err != nil {
		return 0, err
	}
	return len(b), nil
}

func (w frameWriter) Close() error { return nil }

// mcpAttach serves an attach stream with an MCP server. The server ends
// with the exit code 0 when its input closes, or 143 at a signal.
func mcpAttach(srv *mcp.Server) func(guestproto.Request, net.Conn) {
	return func(_ guestproto.Request, st net.Conn) {
		var mu sync.Mutex
		write := func(typ byte, b []byte) error {
			mu.Lock()
			defer mu.Unlock()
			return guestproto.WriteTyped(st, typ, b)
		}
		exit := func(code int) {
			b, _ := json.Marshal(guestproto.Exit{ExitCode: code})
			_ = write(guestproto.FrameExit, b)
		}
		inR, inW := io.Pipe()
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			ss, err := srv.Connect(context.Background(), &mcp.IOTransport{Reader: inR, Writer: frameWriter(write)}, nil)
			if err == nil {
				_ = ss.Wait()
			}
		}()
		_ = write(guestproto.FrameStderr, []byte("server ready\n"))
		for {
			typ, data, err := guestproto.ReadTyped(st)
			if err != nil {
				_ = inW.Close()
				return
			}
			switch typ {
			case guestproto.FrameStdin:
				_, _ = inW.Write(data)
			case guestproto.FrameCloseStdin:
				_ = inW.Close()
				<-ended
				exit(0)
				return
			case guestproto.FrameSignal:
				_ = inW.Close()
				exit(143)
				return
			}
		}
	}
}

// TestHelperStdioUpstream runs the stdio upstream of the broker on a
// helper: the start function makes sure that the helper runs, and starts
// the server in it. The stop of the helper is not a failure: the next
// request starts the helper and the server again.
func TestHelperStdioUpstream(t *testing.T) {
	te := newTestEnv(t)
	parent := runningParent(te)
	server := mcp.NewServer(&mcp.Implementation{Name: "fs", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "echo", InputSchema: map[string]any{"type": "object"}},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "echo:" + string(req.Params.Arguments)}}}, nil
		})
	var mu sync.Mutex
	var procs []*HelperProcess
	start := func(ctx context.Context, sb mcpgw.Sandbox, srv mcpdef.Server) (mcpgw.StdioProcess, error) {
		name, err := te.m.EnsureHelper(ctx, sb.Name, srv)
		if err != nil {
			return nil, err
		}
		g := te.drv.guest(te.get(name).ID)
		g.mu.Lock()
		g.attach = mcpAttach(server)
		g.mu.Unlock()
		p, err := te.m.StartHelperProcess(ctx, name, srv.Command, nil)
		if err != nil {
			return nil, err
		}
		mu.Lock()
		procs = append(procs, p)
		mu.Unlock()
		return p, nil
	}
	srv := stdioServer("fs")
	u, err := mcpgw.NewStdioUpstream(mcpgw.Sandbox{ID: parent.ID, Name: parent.Name, Agent: parent.Agent}, srv,
		mcpgw.StdioOptions{Start: start, Redact: func(s string) string { return s }})
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	call := func() (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		r, err := u.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{"a": 1}})
		if err != nil {
			return "", err
		}
		return r.Content[0].(*mcp.TextContent).Text, nil
	}
	if got, err := call(); err != nil || got != `echo:{"a":1}` {
		t.Fatalf("call: %q %v", got, err)
	}
	h := te.get(te.m.HelperName(parent.Name, srv.Key()))
	if h.Helper == nil || h.State != StateRunning {
		t.Fatalf("helper %s: %s", h.Name, h.State)
	}

	te.mustOp(te.m.Stop(context.Background(), h.ID, 0))
	mu.Lock()
	first := procs[0]
	mu.Unlock()
	if code := first.Wait(); code != -1 || !first.StoppedByHost() {
		t.Errorf("after the stop of the helper: exit code %d, stopped by host %v", code, first.StoppedByHost())
	}
	eventually(t, "a call after the stop of the helper", func() bool {
		got, err := call()
		return err == nil && got == `echo:{"a":1}`
	})
	if sb := te.get(h.ID); sb.State != StateRunning {
		t.Errorf("the helper did not start again: %s", sb.State)
	}

	// Close stops the server in the helper. The helper keeps running.
	mu.Lock()
	last := procs[len(procs)-1]
	mu.Unlock()
	_ = u.Close()
	select {
	case <-last.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not stop the server")
	}
	if sb := te.get(h.ID); sb.State != StateRunning {
		t.Errorf("Close changed the helper: %s", sb.State)
	}
}

// TestHelperProcessKillEscalates checks that Kill sends SIGKILL to a
// process that does not stop at SIGTERM.
func TestHelperProcessKillEscalates(t *testing.T) {
	te := newTestEnv(t)
	parent := runningParent(te)
	h := ensureHelper(te, parent.Name, stdioServer("fs"))
	g := te.drv.guest(h.ID)
	g.mu.Lock()
	g.attach = echoAttach(true)
	g.mu.Unlock()
	p, err := te.m.StartHelperProcess(context.Background(), h.ID, []string{"server"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	p.Kill()
	p.Kill()
	if code := p.Wait(); code != 137 {
		t.Errorf("exit code %d, want 137", code)
	}
	if d := time.Since(began); d < helperKillGrace {
		t.Errorf("SIGKILL came after %s", d)
	}
	if n := len(g.ops(guestproto.OpExecSignal)); n != 0 {
		t.Errorf("a process with an exit code got %d signal calls", n)
	}
}

// TestHelperProcessStreamLost checks that a process whose stream ends with
// no exit code gets SIGKILL with a guest call, because the guest keeps a
// process whose stream closed.
func TestHelperProcessStreamLost(t *testing.T) {
	te := newTestEnv(t)
	parent := runningParent(te)
	h := ensureHelper(te, parent.Name, stdioServer("fs"))
	g := te.drv.guest(h.ID)
	g.mu.Lock()
	g.attach = func(guestproto.Request, net.Conn) {} // the guest drops the stream
	g.mu.Unlock()
	p, err := te.m.StartHelperProcess(context.Background(), h.ID, []string{"server"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if code := p.Wait(); code != -1 || p.StoppedByHost() {
		t.Errorf("exit code %d, stopped by host %v", code, p.StoppedByHost())
	}
	start := g.ops(guestproto.OpExecStart)
	execID := start[len(start)-1].ExecID
	eventually(t, "a SIGKILL call for the process", func() bool {
		return slices.ContainsFunc(g.ops(guestproto.OpExecSignal), func(r guestproto.Request) bool {
			return r.ExecID == execID && r.Signal == "SIGKILL"
		})
	})
}

func TestDemuxHelperFrames(t *testing.T) {
	var in bytes.Buffer
	_ = guestproto.WriteTyped(&in, guestproto.FrameStdout, []byte("out1 "))
	_ = guestproto.WriteTyped(&in, guestproto.FrameStderr, []byte("err"))
	_ = guestproto.WriteTyped(&in, 99, []byte("unknown"))
	_ = guestproto.WriteTyped(&in, guestproto.FrameStdout, []byte("out2"))
	_ = guestproto.WriteTyped(&in, guestproto.FrameExit, []byte(`{"exit_code":7}`))
	_ = guestproto.WriteTyped(&in, guestproto.FrameStdout, []byte("after"))
	var out bytes.Buffer
	var errOut []byte
	outs := 0
	code := demuxHelperFrames(&in, &out, func(b []byte) { errOut = append(errOut, b...) }, func() { outs++ })
	if code != 7 || out.String() != "out1 out2" || string(errOut) != "err" || outs != 2 {
		t.Errorf("code %d, out %q, err %q, %d output frames", code, out.String(), errOut, outs)
	}
	// A bad exit frame and a cut stream give -1.
	in.Reset()
	_ = guestproto.WriteTyped(&in, guestproto.FrameExit, []byte(`{}`))
	if code := demuxHelperFrames(&in, io.Discard, func([]byte) {}, nil); code != -1 {
		t.Errorf("bad exit frame: %d", code)
	}
	if code := demuxHelperFrames(bytes.NewReader([]byte{0, 0, 0, 9, 1}), io.Discard, func([]byte) {}, nil); code != -1 {
		t.Errorf("cut stream: %d", code)
	}
	// A failed write drops the rest of the output, and the reads go on.
	in.Reset()
	_ = guestproto.WriteTyped(&in, guestproto.FrameStdout, []byte("x"))
	_ = guestproto.WriteTyped(&in, guestproto.FrameExit, []byte(`{"exit_code":1}`))
	if code := demuxHelperFrames(&in, failWriter{}, func([]byte) {}, nil); code != 1 {
		t.Errorf("failed write: %d", code)
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestHelperStderrRing(t *testing.T) {
	p := newHelperProcess(nil)
	p.addStderr([]byte("start "))
	p.addStderr(bytes.Repeat([]byte("a"), maxHelperStderr-3))
	p.addStderr([]byte("end"))
	s := p.Stderr()
	if len(s) != maxHelperStderr || !strings.HasSuffix(s, "aend") || strings.Contains(s, "start") {
		t.Errorf("stderr ring: %d bytes, end %q", len(s), s[len(s)-4:])
	}
	p.addStderr(bytes.Repeat([]byte("b"), 3*maxHelperStderr))
	if s := p.Stderr(); len(s) != maxHelperStderr || strings.Contains(s, "a") {
		t.Errorf("stderr ring after a large write: %d bytes", len(s))
	}
}

// FuzzHelperFrames checks the reader of the attach frames of a helper
// process with any guest data: it never panics, the output is the data of
// the stdout frames before the first exit frame, and the exit code is -1
// or the code of that exit frame.
func FuzzHelperFrames(f *testing.F) {
	var seed bytes.Buffer
	_ = guestproto.WriteTyped(&seed, guestproto.FrameStdout, []byte(`{"jsonrpc":"2.0"}`+"\n"))
	_ = guestproto.WriteTyped(&seed, guestproto.FrameStderr, []byte("log"))
	_ = guestproto.WriteTyped(&seed, guestproto.FrameExit, []byte(`{"exit_code":2}`))
	f.Add(seed.Bytes())
	f.Add([]byte{0, 0, 0, 1, guestproto.FrameExit})
	f.Add([]byte{0xff, 0xff, 0xff, 0xff})
	f.Fuzz(func(t *testing.T, data []byte) {
		var out bytes.Buffer
		errBytes := 0
		code := demuxHelperFrames(bytes.NewReader(data), &out, func(b []byte) { errBytes += len(b) }, nil)
		if out.Len()+errBytes > len(data) {
			t.Fatalf("output of %d bytes from %d bytes of input", out.Len()+errBytes, len(data))
		}
		want, wantOut := -1, []byte(nil)
		r := bytes.NewReader(data)
		for {
			typ, payload, err := guestproto.ReadTyped(r)
			if err != nil {
				break
			}
			if typ == guestproto.FrameStdout {
				wantOut = append(wantOut, payload...)
			}
			if typ == guestproto.FrameExit {
				var x struct {
					ExitCode *int `json:"exit_code"`
				}
				if json.Unmarshal(payload, &x) == nil && x.ExitCode != nil {
					want = *x.ExitCode
				}
				break
			}
		}
		if code != want || !bytes.Equal(out.Bytes(), wantOut) {
			t.Fatalf("exit code %d, want %d; output %q, want %q", code, want, out.Bytes(), wantOut)
		}
		p := newHelperProcess(nil)
		p.addStderr(data)
		if len(p.Stderr()) > maxHelperStderr {
			t.Fatalf("the stderr ring holds %d bytes", len(p.Stderr()))
		}
	})
}
