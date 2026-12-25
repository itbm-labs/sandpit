package cli

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// runHelper runs the Git remote helper with stdin and args and returns the
// exit code.
func (h *harness) runHelper(stdin string, args ...string) int {
	h.t.Helper()
	h.stdout.mu.Lock()
	h.stdout.buf.Reset()
	h.stdout.mu.Unlock()
	h.stderr.mu.Lock()
	h.stderr.buf.Reset()
	h.stderr.mu.Unlock()
	h.stdin = strings.NewReader(stdin)
	return runGitRemote(h.deps(), args)
}

// execs returns copies of the command sessions of the fake daemon.
func (h *harness) execs() []clienttest.Exec {
	h.srv.Lock()
	defer h.srv.Unlock()
	var out []clienttest.Exec
	for _, x := range h.srv.Execs {
		out = append(out, *x)
	}
	return out
}

// addClone adds a running sandbox in clone mode with a ready clone.
func (h *harness) addClone(name, clonePath string) {
	h.srv.AddSandbox(api.Sandbox{
		Name:      name,
		Agent:     "shell",
		Mode:      api.Clone,
		State:     api.SandboxStateRunning,
		Workspace: ptr(clonePath),
		Workdir:   ptr(clonePath),
		Clone:     &api.CloneInfo{Source: clonePath, Remote: "sandpit-" + name, Path: clonePath, Ready: true},
	})
}

// noControl fails the test when s has an escape or a control character
// other than a new line or a tab.
func noControl(t *testing.T, what, s string) {
	t.Helper()
	for _, r := range s {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			t.Errorf("%s has the control character %U: %q", what, r, s)
			return
		}
	}
}

func TestIsGitRemoteHelper(t *testing.T) {
	for argv0, want := range map[string]bool{
		"git-remote-sandpit":              true,
		"/usr/bin/git-remote-sandpit":     true,
		"./bin/git-remote-sandpit":        true,
		"git-remote-sandpit.exe":          true,
		"sandpit":                         false,
		"/usr/bin/sandpit":                false,
		"git-remote-sandpit2":             false,
		"/git-remote-sandpit/sandpit":     false,
		"":                                false,
		"git-remote-sandpit/":             true,
		"/opt/x/git-remote-sandpit.other": false,
	} {
		if got := IsGitRemoteHelper(argv0); got != want {
			t.Errorf("IsGitRemoteHelper(%q) = %v, want %v", argv0, got, want)
		}
	}
}

func TestGitRemoteCapabilities(t *testing.T) {
	h := newHarness(t)
	tests := []struct {
		stdin, want string
	}{
		{"", ""},
		{"\n", ""},
		{"capabilities\n", "connect\nfetch\n\n"},
		{"capabilities\n\n", "connect\nfetch\n\n"},
		{"capabilities\noption verbosity 1\noption progress true\n\n", "connect\nfetch\n\nunsupported\nunsupported\n"},
	}
	for _, tc := range tests {
		if code := h.runHelper(tc.stdin, "sandpit-box", "box"); code != 0 {
			t.Errorf("stdin %q: exit %d, stderr %q", tc.stdin, code, h.errs())
		}
		if got := h.out(); got != tc.want {
			t.Errorf("stdin %q: stdout %q, want %q", tc.stdin, got, tc.want)
		}
		if h.errs() != "" {
			t.Errorf("stdin %q: stderr %q", tc.stdin, h.errs())
		}
	}
	if reqs := h.srv.RequestsTo("GET", "/v1/sandboxes/box"); len(reqs) != 0 {
		t.Errorf("the helper called the daemon before connect: %d requests", len(reqs))
	}
	h.mustRunHelp()
}

func (h *harness) mustRunHelp() {
	h.t.Helper()
	if code := h.runHelper("", "--help"); code != 0 || !strings.Contains(h.out(), "git fetch sandpit-NAME") {
		h.t.Errorf("--help: exit %d, stdout %q", code, h.out())
	}
}

func TestGitRemoteRefusals(t *testing.T) {
	h := newHarness(t)
	h.addClone("box", "/home/agent/proj")
	tests := []struct {
		name, stdin, want string
	}{
		{"push", "capabilities\nconnect git-receive-pack\n", "pushing to a sandbox is not supported"},
		{"push hint", "capabilities\nconnect git-receive-pack\n", "git fetch sandpit-box"},
		{"archive", "capabilities\nconnect git-upload-archive\n", `"git archive --remote" is not supported`},
		{"other service", "connect git-evil\n", `does not support the Git service "git-evil"`},
		{"service with space", "connect git-upload-pack x\n", "does not support the Git service"},
		{"no service", "connect\n", `does not support the Git command "connect"`},
		{"list", "capabilities\nlist\n", `does not support the Git command "list"`},
		{"fetch", "fetch 0123 refs/heads/main\n", `does not support the Git command "fetch"`},
		{"push command", "push refs/heads/main:refs/heads/main\n", `does not support the Git command "push"`},
		{"stateless connect", "stateless-connect git-upload-pack\n", `does not support the Git command "stateless-connect"`},
		{"option with no value", "option\n", `does not support the Git command "option"`},
		{"carriage return", "capabilities\r\n", "does not support the Git command"},
		{"no new line", "capabilities", "ended in the middle of a command"},
		{"long line", strings.Repeat("x", maxGitCommand+1) + "\n", "longer than 1024 bytes"},
		{"escape", "\x1b]0;title\x07\x1b[2J\n", "does not support the Git command"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code := h.runHelper(tc.stdin, "sandpit-box", "box")
			if code == 0 {
				t.Fatalf("exit 0, stdout %q", h.out())
			}
			if !strings.Contains(h.errs(), tc.want) {
				t.Errorf("stderr %q, want %q", h.errs(), tc.want)
			}
			noControl(t, "stderr", h.errs())
			if out := h.out(); out != "" && out != "connect\nfetch\n\n" {
				t.Errorf("stdout %q", out)
			}
		})
	}
	if x := h.execs(); len(x) != 0 {
		t.Errorf("the helper made %d command sessions", len(x))
	}
	if reqs := h.srv.RequestsTo("POST", "/v1/sandboxes/box/execs"); len(reqs) != 0 {
		t.Errorf("the helper made %d exec requests", len(reqs))
	}
}

func TestGitRemoteBadArguments(t *testing.T) {
	h := newHarness(t)
	h.addClone("box", "/home/agent/proj")
	tests := []struct {
		args []string
		want string
	}{
		{nil, "is a Git remote helper"},
		{[]string{"sandpit-box"}, "is a Git remote helper"},
		{[]string{"a", "b", "c"}, "is a Git remote helper"},
		{[]string{"r", "x"}, "is not a sandbox name"},
		{[]string{"r", "-x"}, "is not a sandbox name"},
		{[]string{"r", "-box"}, "is not a sandbox name"},
		{[]string{"r", "box-"}, "is not a sandbox name"},
		{[]string{"r", "a..b"}, "is not a sandbox name"},
		{[]string{"r", "a/b"}, "is not a sandbox name"},
		{[]string{"r", "sandpit::box"}, "is not a sandbox name"},
		{[]string{"r", "sandpit://box"}, "is not a sandbox name"},
		{[]string{"r", strings.Repeat("a", 64)}, "is not a sandbox name"},
		{[]string{"r", "a\x1b[2Jb"}, "is not a sandbox name"},
		{[]string{"r", "bo\xffx"}, "is not a sandbox name"},
	}
	for _, tc := range tests {
		code := h.runHelper("capabilities\nconnect git-upload-pack\n", tc.args...)
		if code != exitSandpit {
			t.Errorf("args %q: exit %d, want %d", tc.args, code, exitSandpit)
		}
		if !strings.Contains(h.errs(), tc.want) {
			t.Errorf("args %q: stderr %q, want %q", tc.args, h.errs(), tc.want)
		}
		noControl(t, "stderr", h.errs())
		if h.out() != "" {
			t.Errorf("args %q: stdout %q", tc.args, h.out())
		}
	}
	if x := h.execs(); len(x) != 0 {
		t.Errorf("the helper made %d command sessions", len(x))
	}
}

func TestGitRemoteSandboxState(t *testing.T) {
	h := newHarness(t)
	add := func(sb api.Sandbox) {
		sb.Agent = "shell"
		h.srv.AddSandbox(sb)
	}
	add(api.Sandbox{Name: "direct", Mode: api.Direct, Workspace: ptr("/w")})
	add(api.Sandbox{Name: "stopped", Mode: api.Clone, State: api.SandboxStateStopped, Clone: &api.CloneInfo{Path: "/w", Ready: true}})
	add(api.Sandbox{Name: "starting", Mode: api.Clone, State: api.SandboxStateStarting, Clone: &api.CloneInfo{Path: "/w"}})
	add(api.Sandbox{Name: "cloning", Mode: api.Clone, Clone: &api.CloneInfo{Path: "/w", Ready: false}})
	add(api.Sandbox{Name: "relative", Mode: api.Clone, Clone: &api.CloneInfo{Path: "w", Ready: true}})
	add(api.Sandbox{Name: "dotdot", Mode: api.Clone, Clone: &api.CloneInfo{Path: "/w/../etc", Ready: true}})
	add(api.Sandbox{Name: "control", Mode: api.Clone, Clone: &api.CloneInfo{Path: "/w\n-x", Ready: true}})
	add(api.Sandbox{Name: "nopath", Mode: api.Clone})
	tests := []struct {
		name string
		want []string
	}{
		{"nope", []string{"not found", "git remote remove sandpit-nope"}},
		{"direct", []string{"sandbox direct is not in clone mode"}},
		{"stopped", []string{"sandbox stopped is not running", "sandpit start stopped"}},
		{"starting", []string{"sandbox starting is starting"}},
		{"cloning", []string{"the clone of sandbox cloning is not ready", "sandpit inspect cloning"}},
		{"relative", []string{"no valid path for the clone"}},
		{"dotdot", []string{"no valid path for the clone"}},
		{"control", []string{"no valid path for the clone"}},
		{"nopath", []string{"no valid path for the clone"}},
	}
	for _, tc := range tests {
		code := h.runHelper("capabilities\nconnect git-upload-pack\n", "sandpit-"+tc.name, tc.name)
		if code == 0 {
			t.Errorf("%s: exit 0", tc.name)
		}
		for _, w := range tc.want {
			if !strings.Contains(h.errs(), w) {
				t.Errorf("%s: stderr %q, want %q", tc.name, h.errs(), w)
			}
		}
		// No answer to connect: for Git, the helper cannot connect.
		if h.out() != "connect\nfetch\n\n" {
			t.Errorf("%s: stdout %q", tc.name, h.out())
		}
	}
	if x := h.execs(); len(x) != 0 {
		t.Errorf("the helper made %d command sessions", len(x))
	}
}

// TestGitRemoteStopped checks the answers for a stopped sandbox.
func TestGitRemoteStopped(t *testing.T) {
	h := newHarness(t)
	id := strings.Repeat("a", 40)
	at := time.Now()
	good := func() *api.CloneInfo {
		return &api.CloneInfo{Source: "/src", Remote: "sandpit-x", Path: "/src", Ready: true, Unchecked: ptr(false), CheckedAt: &at,
			UnfetchedCommits: ptr(0), Branch: ptr("main"), Branches: &[]api.CloneBranch{{Name: "main", Commit: id}, {Name: "fix/x", Commit: id}}}
	}
	for _, tc := range []struct {
		name   string
		change func(c *api.CloneInfo)
		want   string
	}{
		{"older-daemon", func(c *api.CloneInfo) { c.Unchecked = nil }, "sandbox older-daemon is not running, and its clone can have commits that are not on the host"},
		{"unchecked", func(c *api.CloneInfo) { c.Unchecked = ptr(true) }, "its clone can have commits that are not on the host"},
		{"unfetched", func(c *api.CloneInfo) { c.UnfetchedCommits = ptr(2) }, "sandbox unfetched is not running, and its clone has 2 commits that are not on the host"},
		{"no-list", func(c *api.CloneInfo) { c.Branches = nil }, "Sandpit has no list of its branches"},
		{"bad-branch", func(c *api.CloneInfo) { (*c.Branches)[1].Name = "x\ny" }, "Sandpit has no list of its branches"},
		{"bad-commit", func(c *api.CloneInfo) { (*c.Branches)[1].Commit = "--x" }, "Sandpit has no list of its branches"},
	} {
		cl := good()
		tc.change(cl)
		h.srv.AddSandbox(api.Sandbox{Name: tc.name, Agent: "shell", Mode: api.Clone, State: api.SandboxStateStopped, Clone: cl})
		code := h.runHelper("capabilities\nconnect git-upload-pack\nlist\n\n", "r", tc.name)
		if code == 0 || h.out() != "connect\nfetch\n\n" || !strings.Contains(h.errs(), tc.want) ||
			!strings.Contains(h.errs(), "sandpit start "+tc.name+". Then fetch again: git fetch sandpit-"+tc.name) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", tc.name, code, h.out(), h.errs())
		}
	}
	h.srv.AddSandbox(api.Sandbox{Name: "done", Agent: "shell", Mode: api.Clone, State: api.SandboxStateStopped, Clone: good()})
	want := "connect\nfetch\n\nfallback\n" + id + " refs/heads/main\n" + id + " refs/heads/fix/x\n@refs/heads/main HEAD\n\n"
	if code := h.runHelper("capabilities\nconnect git-upload-pack\nlist\n\n", "r", "done"); code != 0 || h.out() != want {
		t.Errorf("exit %d, stdout %q, want %q, stderr %q", code, h.out(), want, h.errs())
	}
	for _, line := range []string{"list for-push", "import x", "fetch --help refs/heads/main"} {
		if code := h.runHelper("connect git-upload-pack\n"+line+"\n\n", "r", "done"); code == 0 || h.out() != "fallback\n" {
			t.Errorf("%s: exit %d, stdout %q", line, code, h.out())
		}
	}
	if x := h.execs(); len(x) != 0 {
		t.Errorf("the helper made %d command sessions", len(x))
	}
}

func TestGitRemoteConnect(t *testing.T) {
	h := newHarness(t)
	h.addClone("box", "/home/agent/proj")
	var gotStdin []byte
	h.srv.Lock()
	h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
		b, _ := io.ReadAll(x.Stdin)
		gotStdin = b
		io.WriteString(x.Stdout, "0008NAK\n")
		x.Stdout.Write(b)
		io.WriteString(x.Stderr, "\x1b[31mred\x1b[0m\r\nline2\x07 \x1b]8;;http://evil.example\x1b\\link\x1b]8;;\x1b\\ \x9b2J\u009b2J\u202eend")
		return 0
	}
	h.srv.Unlock()

	code := h.runHelper("capabilities\nconnect git-upload-pack\n0032want 1234\n0000", "sandpit-box", "box")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, h.errs())
	}
	if want := "connect\nfetch\n\n" + "\n" + "0008NAK\n" + "0032want 1234\n0000"; h.out() != want {
		t.Errorf("stdout %q, want %q", h.out(), want)
	}
	if string(gotStdin) != "0032want 1234\n0000" {
		t.Errorf("stdin of upload-pack %q", gotStdin)
	}
	if want := "red\nline2 link 2J2Jend\n"; h.errs() != want {
		t.Errorf("stderr %q, want %q", h.errs(), want)
	}
	xs := h.execs()
	if len(xs) != 1 {
		t.Fatalf("%d command sessions, want 1", len(xs))
	}
	x := xs[0]
	req := x.Request
	if want := []string{"git", "upload-pack", "--strict", "--timeout=600", "/home/agent/proj/.git"}; req.Cmd == nil || !reflect.DeepEqual(*req.Cmd, want) {
		t.Errorf("cmd %v, want %v", req.Cmd, want)
	}
	if req.Tty == nil || *req.Tty || req.Stdin == nil || !*req.Stdin {
		t.Errorf("tty %v, stdin %v: want no terminal and stdin", req.Tty, req.Stdin)
	}
	if req.User != nil || req.Agent != nil || req.Detach != nil || req.Env != nil {
		t.Errorf("user %v, agent %v, detach %v, env %v: want none", req.User, req.Agent, req.Detach, req.Env)
	}
	if req.Workdir == nil || *req.Workdir != "/" {
		t.Errorf("workdir %v, want /", req.Workdir)
	}
	if !x.StdinClosed {
		t.Error("the helper did not close stdin at the end of the input")
	}
	if x.Sandbox != "box" {
		t.Errorf("exec in sandbox %q", x.Sandbox)
	}
}

func TestGitRemoteProtocolVersion(t *testing.T) {
	h := newHarness(t)
	h.addClone("box", "/proj")
	tests := map[string]bool{
		"version=0": true, "version=1": true, "version=2": true,
		"": false, "version=3": false, "version=22": false, "version=2:object-format=sha1": false,
		" version=2": false, "version=2\n": false, "VERSION=2": false, "version=-1": false,
	}
	for v, pass := range tests {
		h.env["GIT_PROTOCOL"] = v
		h.srv.Lock()
		h.srv.Execs = map[string]*clienttest.Exec{}
		h.srv.Unlock()
		if code := h.runHelper("capabilities\nconnect git-upload-pack\n", "sandpit-box", "box"); code != 0 {
			t.Fatalf("GIT_PROTOCOL %q: exit %d, stderr %q", v, code, h.errs())
		}
		xs := h.execs()
		if len(xs) != 1 {
			t.Fatalf("GIT_PROTOCOL %q: %d command sessions", v, len(xs))
		}
		env := xs[0].Request.Env
		switch {
		case pass && (env == nil || !reflect.DeepEqual(*env, map[string]string{"GIT_PROTOCOL": v})):
			t.Errorf("GIT_PROTOCOL %q: env %v, want it passed", v, env)
		case !pass && env != nil:
			t.Errorf("GIT_PROTOCOL %q: env %v, want none", v, *env)
		}
	}
}

func TestGitRemoteClonePathDefault(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "ws", Agent: "shell", Mode: api.Clone, Workspace: ptr("/home/u/proj"), Workdir: ptr("/other")})
	h.srv.AddSandbox(api.Sandbox{Name: "wd", Agent: "shell", Mode: api.Clone, Workdir: ptr("/home/u/wd"), Clone: &api.CloneInfo{Ready: true}})
	for name, want := range map[string]string{"ws": "/home/u/proj/.git", "wd": "/home/u/wd/.git"} {
		h.srv.Lock()
		h.srv.Execs = map[string]*clienttest.Exec{}
		h.srv.Unlock()
		if code := h.runHelper("connect git-upload-pack\n", "sandpit-"+name, name); code != 0 {
			t.Fatalf("%s: exit %d, stderr %q", name, code, h.errs())
		}
		xs := h.execs()
		if len(xs) != 1 || (*xs[0].Request.Cmd)[4] != want {
			t.Errorf("%s: sessions %v, want the Git folder %s", name, xs, want)
		}
	}
}

func TestGitRemoteExitCode(t *testing.T) {
	h := newHarness(t)
	h.addClone("box", "/proj")
	h.srv.Lock()
	h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
		io.WriteString(x.Stderr, "fatal: '/proj/.git' does not appear to be a git repository")
		return 128
	}
	h.srv.Unlock()
	if code := h.runHelper("capabilities\nconnect git-upload-pack\n", "sandpit-box", "box"); code != 128 {
		t.Errorf("exit %d, want 128", code)
	}
	if want := "fatal: '/proj/.git' does not appear to be a git repository\n"; h.errs() != want {
		t.Errorf("stderr %q, want %q", h.errs(), want)
	}
	if h.out() != "connect\nfetch\n\n\n" {
		t.Errorf("stdout %q", h.out())
	}
}

func TestGitRemoteSignal(t *testing.T) {
	h := newHarness(t)
	h.addClone("box", "/proj")
	h.srv.Lock()
	h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
		select {
		case sig := <-x.Signals:
			io.WriteString(x.Stderr, "got "+sig+"\n")
			return 130
		case <-time.After(10 * time.Second):
			return 0
		}
	}
	h.srv.Unlock()
	// stdin stays open, as when Git waits for the service.
	pr, pw := io.Pipe()
	defer pw.Close()
	h.stdin = pr
	go io.WriteString(pw, "capabilities\nconnect git-upload-pack\n")
	done := make(chan int, 1)
	go func() { done <- runGitRemote(h.deps(), []string{"sandpit-box", "box"}) }()
	deadline := time.Now().Add(5 * time.Second)
	for !h.signal(os.Interrupt) {
		if time.Now().After(deadline) {
			t.Fatal("the helper did not subscribe to signals")
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case code := <-done:
		if code != 130 {
			t.Errorf("exit %d, want 130; stderr %q", code, h.errs())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the helper did not end after the signal")
	}
	if !strings.Contains(h.errs(), "got SIGINT") {
		t.Errorf("stderr %q", h.errs())
	}
}

func TestGuestText(t *testing.T) {
	tests := []struct{ in, want string }{
		{"plain text\n", "plain text\n"},
		{"tab\tand\nlines\n", "tab\tand\nlines\n"},
		{"cr\r\nlf", "cr\nlf"},
		{"bell\x07 bs\x08 del\x7f nul\x00", "bell bs del nul"},
		{"\x1b[1;31mred\x1b[0m", "red"},
		{"\x1b[?1049h\x1b[2J\x1b[H", ""},
		{"\x1b]0;title\x07after", "after"},
		{"\x1b]8;;http://x\x1b\\link\x1b]8;;\x1b\\", "link"},
		{"\x1bPdcs data\x1b\\after", "after"},
		{"\x1b_apc\x07after", "after"},
		{"\x1b7saved\x1b8", "saved"},
		{"\x1b(Bcharset", "charset"},
		{"\x1b\x1b[31mx", "x"},
		{"\x1b]0;a\x1b[31mb", "b"},
		{"\x1b[31\x07m", "m"},
		{"\x1b\xe2\x82\xac", "€"},
		{"utf-8: é中\U0001f600", "utf-8: é中\U0001f600"},
		{"c1: \u0085\u009b31m\u009d", "c1: 31m"},
		{"bidi: \u202eabc\u202c\u2066x\u2069\u200f", "bidi: abcx"},
		{"bad: \xff\xfe\xc3(\xe2\x28\xa1", "bad: (("},
		{"replacement: �", "replacement: "},
		{"\x1b]" + strings.Repeat("a", maxGuestString+10) + "shown", strings.Repeat("a", 9) + "shown"},
	}
	for _, tc := range tests {
		var b bytes.Buffer
		g := newGuestText(&b, 1<<20)
		if _, err := g.Write([]byte(tc.in)); err != nil {
			t.Fatal(err)
		}
		if b.String() != tc.want {
			t.Errorf("guestText(%q) = %q, want %q", tc.in, b.String(), tc.want)
		}
		// The same result, one byte at a time.
		var b1 bytes.Buffer
		g1 := newGuestText(&b1, 1<<20)
		for i := 0; i < len(tc.in); i++ {
			g1.Write([]byte{tc.in[i]})
		}
		if b1.String() != tc.want {
			t.Errorf("guestText(%q) byte by byte = %q, want %q", tc.in, b1.String(), tc.want)
		}
	}
}

func TestGuestTextLimit(t *testing.T) {
	var b bytes.Buffer
	g := newGuestText(&b, 10)
	g.Write([]byte("12345"))
	g.Write([]byte("678éé"))
	g.Write([]byte("more"))
	g.finish()
	want := "12345678é\nWarning: the sandbox sent more error output. It is not shown.\n"
	if b.String() != want {
		t.Errorf("output %q, want %q", b.String(), want)
	}

	b.Reset()
	g = newGuestText(&b, 100)
	g.Write([]byte("no new line"))
	g.finish()
	g.finish()
	if b.String() != "no new line\n" {
		t.Errorf("finish: %q", b.String())
	}
}

const (
	// gitRemoteChildEnv makes TestGitRemoteHelperProcess run the helper.
	gitRemoteChildEnv = "SANDPIT_CLI_TEST_GIT_REMOTE"
	// gitRemoteBinEnv is the test binary, for the helper script.
	gitRemoteBinEnv = "SANDPIT_CLI_TEST_BIN"
)

// TestGitRemoteHelperProcess is the Git remote helper when Git runs it
// through the script of TestGitRemoteRealGit. In a normal test run, it
// does nothing.
func TestGitRemoteHelperProcess(t *testing.T) {
	if os.Getenv(gitRemoteChildEnv) != "1" {
		return
	}
	args := os.Args
	for i, a := range args {
		if a == "--" {
			args = args[i+1:]
			break
		}
	}
	os.Exit(GitRemoteMain(args))
}

// TestGitRemoteRealGit runs the helper under real git, with a fake daemon
// whose command sessions run on the host.
func TestGitRemoteRealGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	bin := filepath.Join(base, "bin")
	for _, d := range []string{home, bin} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script := "#!/bin/sh\nexec \"$" + gitRemoteBinEnv + "\" -test.run='^TestGitRemoteHelperProcess$' -- \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, GitRemoteHelper), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	gitEnv := []string{
		"HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + filepath.Join(home, ".gitconfig"),
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		"LC_ALL=C",
	}
	run := func(dir string, extra []string, args ...string) (string, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		cmd.Env = append(append([]string{"PATH=" + os.Getenv("PATH")}, gitEnv...), extra...)
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	must := func(dir string, args ...string) string {
		t.Helper()
		out, err := run(dir, nil, args...)
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return out
	}

	// The clone of the sandbox: a work branch and a tag.
	guest := filepath.Join(base, "guest", "proj")
	if err := os.MkdirAll(guest, 0o755); err != nil {
		t.Fatal(err)
	}
	must(guest, "init", "-q", "-b", "main")
	must(guest, "commit", "-q", "--allow-empty", "-m", "base")
	must(guest, "tag", "v1")
	must(guest, "checkout", "-q", "-b", "work")
	if err := os.WriteFile(filepath.Join(guest, "f"), []byte("from the sandbox\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	must(guest, "add", "f")
	must(guest, "commit", "-q", "-m", "work in the sandbox")
	work := must(guest, "rev-parse", "HEAD")

	host := filepath.Join(base, "host")
	if err := os.Mkdir(host, 0o755); err != nil {
		t.Fatal(err)
	}
	must(host, "init", "-q", "-b", "main")
	must(host, "commit", "-q", "--allow-empty", "-m", "host")
	hostMain := must(host, "rev-parse", "HEAD")
	must(host, "remote", "add", "--no-tags", "sandpit-box", "sandpit::box")

	srv := clienttest.New(t)
	srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell", Mode: api.Clone, Clone: &api.CloneInfo{Path: guest, Ready: true}})
	srv.AddSandbox(api.Sandbox{Name: "off", Agent: "shell", Mode: api.Clone, State: api.SandboxStateStopped, Clone: &api.CloneInfo{Path: guest, Ready: true}})
	srv.AddSandbox(api.Sandbox{Name: "evil", Agent: "shell", Mode: api.Clone, Clone: &api.CloneInfo{Path: "/evil", Ready: true}})
	srv.Lock()
	srv.ExecFunc = func(x *clienttest.ExecIO) int {
		if len(x.Cmd) != 5 || x.Cmd[0] != "git" || x.Cmd[1] != "upload-pack" {
			io.WriteString(x.Stderr, "unexpected command\n")
			return 127
		}
		if x.Cmd[4] == "/evil/.git" {
			return hostileUploadPack(x)
		}
		cmd := exec.CommandContext(x.Ctx, "git", x.Cmd[1:]...)
		cmd.Dir = "/"
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, gitEnv...)
		if env := x.Exec.Request.Env; env != nil {
			for k, v := range *env {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
		}
		cmd.Stdin, cmd.Stdout, cmd.Stderr = x.Stdin, x.Stdout, x.Stderr
		cmd.WaitDelay = 2 * time.Second
		err := cmd.Run()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		if err != nil {
			return 126
		}
		return 0
	}
	srv.Unlock()

	helperEnv := []string{
		"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"SANDPIT_HOST=" + srv.Host(), gitRemoteChildEnv + "=1", gitRemoteBinEnv + "=" + exe,
	}
	fetch := func(extra []string, args ...string) (string, error) {
		return run(host, append(helperEnv, extra...), args...)
	}

	if out, err := fetch(nil, "fetch", "sandpit-box"); err != nil {
		t.Fatalf("git fetch: %v\n%s", err, out)
	}
	if got := must(host, "rev-parse", "refs/remotes/sandpit-box/work"); got != work {
		t.Errorf("sandpit-box/work = %s, want %s", got, work)
	}
	if tags := must(host, "tag", "-l"); tags != "" {
		t.Errorf("tags after the fetch: %q", tags)
	}
	if heads := must(host, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads"); heads != "refs/heads/main "+hostMain {
		t.Errorf("branches after the fetch: %q", heads)
	}

	// Protocol version 2, and ls-remote.
	if out, err := fetch([]string{"GIT_PROTOCOL=version=2"}, "ls-remote", "sandpit-box"); err != nil || !strings.Contains(out, work+"\trefs/heads/work") {
		t.Errorf("git ls-remote with protocol 2: %v\n%s", err, out)
	}
	srv.Lock()
	v2 := false
	for _, x := range srv.Execs {
		if env := x.Request.Env; env != nil && (*env)["GIT_PROTOCOL"] == "version=2" {
			v2 = true
		}
	}
	srv.Unlock()
	if !v2 {
		t.Error("no command session got GIT_PROTOCOL=version=2")
	}

	// Push and archive fail with a clear message.
	if out, err := fetch(nil, "push", "sandpit-box", "main:refs/heads/x"); err == nil || !strings.Contains(out, "pushing to a sandbox is not supported") {
		t.Errorf("git push: %v\n%s", err, out)
	}
	if out, err := fetch(nil, "archive", "--remote=sandpit-box", "work"); err == nil || !strings.Contains(out, "git archive --remote") {
		t.Errorf("git archive --remote: %v\n%s", err, out)
	}
	if got := must(guest, "for-each-ref", "--format=%(refname)", "refs/heads/x"); got != "" {
		t.Errorf("the push wrote %s", got)
	}

	// A stopped sandbox gives the start hint.
	must(host, "remote", "add", "--no-tags", "sandpit-off", "sandpit::off")
	if out, err := fetch(nil, "fetch", "sandpit-off"); err == nil || !strings.Contains(out, "sandpit start off") {
		t.Errorf("git fetch from a stopped sandbox: %v\n%s", err, out)
	}

	// A stopped sandbox whose commits are in the repository: a fetch works,
	// also after the user deleted the branch, and prune deletes nothing. A
	// repository with no commit of the sandbox gets an error.
	checked := time.Now()
	srv.AddSandbox(api.Sandbox{Name: "done", Agent: "shell", Mode: api.Clone, State: api.SandboxStateStopped, Clone: &api.CloneInfo{
		Source: host, Remote: "sandpit-done", Path: guest, Ready: true, Unchecked: ptr(false), CheckedAt: &checked, Branch: ptr("work"),
		Branches: &[]api.CloneBranch{{Name: "work", Commit: work}, {Name: "main", Commit: hostMain}}}})
	must(host, "remote", "add", "--no-tags", "sandpit-done", "sandpit::done")
	for range 2 {
		if out, err := fetch(nil, "fetch", "--prune", "sandpit-done"); err != nil || !strings.Contains(out, "Sandbox done is not running. Git uses the branches that Sandpit fetched at") {
			t.Errorf("git fetch from a stopped sandbox with its branches: %v\n%s", err, out)
		}
		if got := must(host, "for-each-ref", "--format=%(refname:lstrip=2) %(objectname)", "refs/remotes/sandpit-done/"); !strings.Contains(got, "sandpit-done/main "+hostMain) || !strings.Contains(got, "sandpit-done/work "+work) {
			t.Errorf("branches after the fetch: %q", got)
		}
	}
	if out, err := fetch(nil, "ls-remote", "sandpit-done"); err != nil || !strings.Contains(out, work+"\tHEAD") || !strings.Contains(out, work+"\trefs/heads/work") {
		t.Errorf("git ls-remote from a stopped sandbox: %v\n%s", err, out)
	}
	if out, err := fetch(nil, "push", "sandpit-done", "main:refs/heads/x"); err == nil || !strings.Contains(out, "pushing to a sandbox is not supported") {
		t.Errorf("git push to a stopped sandbox: %v\n%s", err, out)
	}
	if out, err := fetch(nil, "clone", "-q", "sandpit::done", filepath.Join(base, "other")); err == nil || !strings.Contains(out, "this repository does not have its commit "+work[:12]) {
		t.Errorf("git clone from a stopped sandbox: %v\n%s", err, out)
	}

	// A guest commit after the first fetch arrives with the next fetch.
	must(guest, "commit", "-q", "--allow-empty", "-m", "more work")
	work2 := must(guest, "rev-parse", "HEAD")
	if out, err := fetch(nil, "fetch", "--progress", "sandpit-box"); err != nil {
		t.Fatalf("second git fetch: %v\n%s", err, out)
	}
	if got := must(host, "rev-parse", "refs/remotes/sandpit-box/work"); got != work2 {
		t.Errorf("sandpit-box/work = %s, want %s", got, work2)
	}

	// A guest that sends escape sequences in a ref name and in side band
	// messages: host Git prints them, but they reach it masked.
	must(host, "remote", "add", "--no-tags", "sandpit-evil", "sandpit::evil")
	out, err := fetch(nil, "ls-remote", "sandpit-evil")
	if err != nil || !strings.Contains(out, "refs/heads/x?]0;title??[31m") {
		t.Errorf("git ls-remote from a hostile guest: %v\n%q", err, out)
	}
	noControl(t, "git ls-remote output", strings.ReplaceAll(out, "\r", ""))
	out, err = fetch(nil, "fetch", "sandpit-evil")
	if err == nil || !strings.Contains(out, "remote: progress ?]0;title??[2Jcleared") || !strings.Contains(out, "red??2J") {
		t.Errorf("git fetch from a hostile guest: %v\n%q", err, out)
	}
	noControl(t, "git fetch output", strings.ReplaceAll(out, "\r", ""))
}

// hostileUploadPack is a git upload-pack for protocol version 0 that sends
// escape sequences in a ref name and in side band messages.
func hostileUploadPack(x *clienttest.ExecIO) int {
	pkt := func(s string) { io.WriteString(x.Stdout, fmt.Sprintf("%04x", len(s)+4)+s) }
	oid := strings.Repeat("1", 40)
	pkt(oid + " refs/heads/ok\x00side-band-64k\n")
	pkt(oid + " refs/heads/x\x1b]0;title\x07\x1b[31m\n")
	io.WriteString(x.Stdout, "0000")
	r := bufio.NewReader(x.Stdin)
	for {
		h := make([]byte, 4)
		if _, err := io.ReadFull(r, h); err != nil {
			return 0
		}
		n, ok := pktLength(h)
		if !ok {
			return 1
		}
		if n <= 4 {
			continue
		}
		b := make([]byte, n-4)
		if _, err := io.ReadFull(r, b); err != nil {
			return 1
		}
		if string(b) == "done\n" {
			break
		}
	}
	pkt("NAK\n")
	pkt("\x02progress \x1b]0;title\x07\x1b[2Jcleared\r\n")
	pkt("\x03fatal: \x1b[31mred\u009b2J\n")
	return 1
}

func TestPktFilter(t *testing.T) {
	pkt := func(s string) string { return fmt.Sprintf("%04x", len(s)+4) + s }
	oid := strings.Repeat("a", 40)
	tests := []struct{ name, in, want string }{
		{"refs", pkt(oid+" HEAD\x00side-band-64k agent=git\n") + pkt(oid+" refs/heads/main\n") + "0000",
			pkt(oid+" HEAD\x00side-band-64k agent=git\n") + pkt(oid+" refs/heads/main\n") + "0000"},
		{"ref with escapes", pkt(oid + " refs/heads/x\x1b]0;t\x07\x1b[31m\r\x08\n"), pkt(oid + " refs/heads/x?]0;t??[31m??\n")},
		{"progress", pkt("\x02Counting objects:  50% (1/2)\r") + pkt("\x02Counting objects: 100% (2/2), done.\n"),
			pkt("\x02Counting objects:  50% (1/2)\r") + pkt("\x02Counting objects: 100% (2/2), done.\n")},
		{"progress with escapes", pkt("\x02\x1b[2J\x1b]8;;http://x\x1b\\l\x00\n"), pkt("\x02?[2J?]8;;http://x?\\l?\n")},
		{"error with C1", pkt("\x03fatal \u009b2J \xc2\x9b \x9b \u202e\n"), pkt("\x03fatal ??2J ?? ? ???\n")},
		{"pack data", pkt("\x01PACK\x00\x1b\x9b\xff\x02\x03") + "0000", pkt("\x01PACK\x00\x1b\x9b\xff\x02\x03") + "0000"},
		{"utf-8", pkt("\x02Zähle Objekte 中 \U0001f600\n"), pkt("\x02Zähle Objekte 中 \U0001f600\n")},
		{"special", "0000000100020003" + pkt("\x1b") + "0004", "0000000100020003" + pkt("?") + "0004"},
		{"upper case", "000A\x02\x1bxy\n", "000A\x02?xy\n"},
		{"raw pack", pkt("NAK\n") + "PACK\x1b[31m\x00\x02", pkt("NAK\n") + "PACK\x1b[31m\x00\x02"},
		{"bad length", "00g0\x1b[2J", "00g0\x1b[2J"},
		{"short", "001", "001"},
		{"cut", "0010\x02ab\x1b", "0010\x02ab?"},
	}
	for _, tc := range tests {
		for _, step := range []int{len(tc.in) + 1, 1, 3} {
			var b bytes.Buffer
			f := &pktFilter{w: &b}
			for i := 0; i < len(tc.in); i += step {
				if n, err := f.Write([]byte(tc.in[i:min(i+step, len(tc.in))])); err != nil || n != min(step, len(tc.in)-i) {
					t.Fatalf("%s: Write = %d, %v", tc.name, n, err)
				}
			}
			if err := f.flush(); err != nil {
				t.Fatal(err)
			}
			if b.String() != tc.want {
				t.Errorf("%s, step %d: %q, want %q", tc.name, step, b.String(), tc.want)
			}
		}
	}
}

// FuzzGitRemoteCommand checks the command parser of the Git remote helper
// with any input.
func FuzzGitRemoteCommand(f *testing.F) {
	for _, s := range []string{
		"", "\n", "capabilities\n\n", "capabilities\nconnect git-upload-pack\n0000",
		"capabilities\nconnect git-receive-pack\n", "option verbosity 1\n", "list\n",
		"connect\n", "capabilities", "\x1b[2J\n", strings.Repeat("a", maxGitCommand+2),
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		r := bufio.NewReaderSize(bytes.NewReader(data), maxGitCommand+1)
		var out bytes.Buffer
		service, err := gitCommands(r, &out)
		rest := out.String()
		for rest != "" {
			switch {
			case strings.HasPrefix(rest, "connect\nfetch\n\n"):
				rest = rest[len("connect\nfetch\n\n"):]
			case strings.HasPrefix(rest, "unsupported\n"):
				rest = rest[len("unsupported\n"):]
			default:
				t.Fatalf("bad answer %q", out.String())
			}
		}
		if err != nil {
			if service != "" {
				t.Fatalf("service %q with error %v", service, err)
			}
			_, msg, hint := classify(err)
			noControl(t, "message", msg+hint)
			if !utf8.ValidString(msg) {
				t.Fatalf("message is not UTF-8: %q", msg)
			}
			return
		}
		if service == "" {
			return
		}
		if len(service) > maxGitCommand || strings.ContainsRune(service, '\n') ||
			!bytes.Contains(data, []byte("connect "+service+"\n")) {
			t.Fatalf("service %q from %q", service, data)
		}
		if err := checkGitService(service, "box"); err == nil && service != "git-upload-pack" {
			t.Fatalf("service %q accepted", service)
		} else if err != nil {
			_, msg, hint := classify(err)
			noControl(t, "message", msg+hint)
		}
	})
}

// FuzzGitRemoteStderr checks the filter of guest stderr: the output has no
// control character other than a new line or a tab, it is UTF-8, it stays
// in the limit, and it does not depend on how the input is split.
func FuzzGitRemoteStderr(f *testing.F) {
	for _, s := range []string{
		"", "text\n", "\x1b[31mred\x1b[0m", "\x1b]0;t\x07", "\x1b]8;;u\x1b\\l", "\xe2\x82", "\xe2\x82\xac",
		"\u009b31m", "\u202e", "\x1bP\x1b\x1b\\", "\r\n", "\xff\xfe",
	} {
		f.Add([]byte(s), uint8(1))
	}
	f.Fuzz(func(t *testing.T, data []byte, split uint8) {
		const limit = 256
		var whole bytes.Buffer
		g := newGuestText(&whole, limit)
		if n, err := g.Write(data); err != nil || n != len(data) {
			t.Fatalf("Write = %d, %v", n, err)
		}
		out := whole.String()
		if !utf8.ValidString(out) {
			t.Fatalf("output is not UTF-8: %q", out)
		}
		note := "Warning: the sandbox sent more error output. It is not shown.\n"
		body := strings.TrimSuffix(strings.TrimSuffix(out, note), "\n")
		if len(body) > limit {
			t.Fatalf("output has %d bytes, limit %d", len(body), limit)
		}
		for _, r := range out {
			if r != '\n' && r != '\t' && (unicode.IsControl(r) || isBidiControl(r) || r == utf8.RuneError) {
				t.Fatalf("output has %U: %q", r, out)
			}
		}
		if len(out) >= len(note) && strings.HasSuffix(out, note) {
			return
		}
		// Split the input in chunks of split bytes.
		step := int(split)%17 + 1
		var parts bytes.Buffer
		gp := newGuestText(&parts, limit)
		for i := 0; i < len(data); i += step {
			gp.Write(data[i:min(i+step, len(data))])
		}
		if parts.String() != out {
			t.Fatalf("split by %d: %q, whole: %q", step, parts.String(), out)
		}
	})
}

// FuzzGitRemotePktLine checks the filter of the stdout of git upload-pack:
// it keeps the length of the stream and of each pkt-line, it keeps the
// pack data, a message has no control character that host Git would show,
// and the output does not depend on how the input is split.
func FuzzGitRemotePktLine(f *testing.F) {
	for _, s := range []string{
		"", "0000", "0008NAK\n", "000e\x02progress\r", "000c\x03\x1b[31mx", "000a\x01\x1b\x9bPK",
		"0032" + strings.Repeat("a", 40) + " HEAD\x00caps\n", "PACK\x1b", "00g0", "000A\x02\xc2\x9b\u202e",
		"0001000200030004", "0010\x02ab",
	} {
		f.Add([]byte(s), uint8(1))
	}
	f.Fuzz(func(t *testing.T, data []byte, split uint8) {
		var whole bytes.Buffer
		w := &pktFilter{w: &whole}
		if n, err := w.Write(data); err != nil || n != len(data) {
			t.Fatalf("Write = %d, %v", n, err)
		}
		if err := w.flush(); err != nil {
			t.Fatal(err)
		}
		out := whole.Bytes()
		if len(out) != len(data) {
			t.Fatalf("output has %d bytes, input %d", len(out), len(data))
		}
		// Read the input and the output as pkt-lines, side by side.
		for i := 0; i < len(data); {
			if len(data)-i < 4 {
				if !bytes.Equal(out[i:], data[i:]) {
					t.Fatalf("the end changed: %q to %q", data[i:], out[i:])
				}
				break
			}
			if !bytes.Equal(out[i:i+4], data[i:i+4]) {
				t.Fatalf("a length changed: %q to %q", data[i:i+4], out[i:i+4])
			}
			l, ok := pktLength(data[i : i+4])
			if !ok {
				if !bytes.Equal(out[i:], data[i:]) {
					t.Fatalf("the stream after %q changed", data[i:i+4])
				}
				break
			}
			i += 4
			if l <= 4 {
				continue
			}
			end := min(i+l-4, len(data))
			in, got := data[i:end], out[i:end]
			i = end
			if len(in) == 0 {
				break
			}
			switch in[0] {
			case 1:
				if !bytes.Equal(got, in) {
					t.Fatalf("pack data changed: %q to %q", in, got)
				}
				continue
			case 2, 3:
				if got[0] != in[0] {
					t.Fatalf("the side band changed: %q to %q", in, got)
				}
				got = got[1:]
			}
			for len(got) > 0 {
				r, size := utf8.DecodeRune(got)
				if r == utf8.RuneError && size == 1 && got[0] >= 0x80 && got[0] <= 0x9f ||
					r != '\n' && r != '\t' && r != '\r' && r != 0 && (unicode.IsControl(r) || isBidiControl(r)) {
					t.Fatalf("message has %q: %q", got[:size], out)
				}
				got = got[size:]
			}
		}
		// Split the input in chunks of split bytes.
		step := int(split)%17 + 1
		var parts bytes.Buffer
		wp := &pktFilter{w: &parts}
		for i := 0; i < len(data); i += step {
			wp.Write(data[i:min(i+step, len(data))])
		}
		wp.flush()
		if !bytes.Equal(parts.Bytes(), out) {
			t.Fatalf("split by %d: %q, whole: %q", step, parts.Bytes(), out)
		}
	})
}
