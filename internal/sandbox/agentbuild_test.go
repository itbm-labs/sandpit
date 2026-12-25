package sandbox

import (
	"encoding/json"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/agentdef"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// installs serves the install lines of a builder. run gets the shell line,
// and returns its output and exit code. A negative code closes the stream.
func (d *fakeDriver) installs(run func(line string) (string, int)) {
	d.onGuest = func(g *fakeGuest) {
		d.guests = append(d.guests, g)
		g.attach = func(req guestproto.Request, st net.Conn) {
			g.mu.Lock()
			argv := g.execs[req.ExecID].Argv
			g.mu.Unlock()
			out, code := run(argv[len(argv)-1])
			_ = guestproto.WriteTyped(st, guestproto.FrameStdout, []byte(out))
			if code < 0 {
				return
			}
			b, _ := json.Marshal(guestproto.Exit{ExitCode: code})
			_ = guestproto.WriteTyped(st, guestproto.FrameExit, b)
		}
	}
}

func (te *testEnv) builtAgent(lines string) string {
	return "version: 1\nname: built\nbuild:\n  base: " + strconv.Quote("oci-layout:"+te.layout+":codex") + "\n  install: [" + lines + "]\n" +
		"  hosts: [dl.example.com]\ncommand: [built]\nservices: [openai]\nhosts: [api.example.com]\n"
}

// builders returns the sandboxes that are builders.
func (te *testEnv) builders() []string {
	var out []string
	for _, sb := range te.m.List(bg, ListFilter{}) {
		if sb.Helper != nil && sb.Helper.Kind == HelperKindBuild {
			out = append(out, sb.Name)
		}
	}
	return out
}

func buildRefs(te *testEnv) []string {
	var out []string
	for _, t := range te.tpl.List() {
		for _, r := range t.Refs {
			if _, ok := agentdef.IsBuildRef(r); ok {
				out = append(out, r)
			}
		}
	}
	return out
}

// The first create makes the template in a builder that has nothing of the
// user, and removes the builder. The next create uses the template.
func TestAgentBuild(t *testing.T) {
	te, xd := newSaveEnv(t)
	te.setSecret("openai", "sk-REALOPENAIREALOPENAI")
	if err := te.sec.Set(secrets.ScopeGlobal, "github", []byte("ghp_REALGITHUBREALGITHUB")); err != nil {
		t.Fatal(err)
	}
	xd.setLayer(reg("usr/local/bin/built", "#!/bin/sh\n"))
	var lines []string
	var spec backend.Spec
	var hosts []string
	te.drv.installs(func(line string) (string, int) {
		if len(lines) == 0 {
			b := te.get("built-proj-build")
			spec, hosts = te.drv.spec(b.ID), templateHosts(te, b.Name)
			if b.Helper.ParentID == "" || b.Helper.Parent != "built-proj" || b.Mode != ModeMountless || *b.Docker {
				t.Errorf("builder %+v", b)
			}
		}
		lines = append(lines, line)
		return "\x1b[32mdone\x1b[0m " + line + "\r\n", 0
	})
	te.putAgent(te.builtAgent(`one, {run: two, user: agent}`))
	ws := workspaceDir(t, "proj")
	sb := te.create(CreateRequest{Agent: "built", Workspace: ws, Start: true})
	if !slices.Equal(lines, []string{"one", "two"}) {
		t.Errorf("install lines %q", lines)
	}
	if name, ok := agentdef.IsBuildRef(sb.Template.Ref); !ok || name != "built" {
		t.Errorf("template %+v", sb.Template)
	}
	tpl, err := te.tpl.Get(sb.Template.Ref)
	if err != nil || tpl.Digest != sb.Template.Digest {
		t.Fatalf("template %+v, %v", tpl, err)
	}
	if l := layerOf(t, te, tpl); l["usr/local/bin/built"] != "#!/bin/sh\n" {
		t.Errorf("layer %q", l)
	}
	if got := te.builders(); len(got) != 0 {
		t.Errorf("builders %q", got)
	}

	// The builder has no credentials, no agent, no MCP gateway, and only
	// the hosts of the build.
	g := spec.Guest
	if g.AgentAutostart || g.Docker || len(spec.Mounts) != 0 || len(g.Files) != 0 || len(g.Seeds) != 0 {
		t.Errorf("guest of the builder %+v", g)
	}
	for k, v := range g.Env {
		if k == "OPENAI_API_KEY" || k == "GH_TOKEN" || strings.Contains(v, "sandpit-mcp-") {
			t.Errorf("the builder has %s=%s", k, v)
		}
	}
	if !slices.Contains(hosts, "dl.example.com") || slices.Contains(hosts, "api.example.com") {
		t.Errorf("hosts of the builder %q", hosts)
	}
	var execs []guestproto.Request
	te.drv.mu.Lock()
	for _, g := range te.drv.guests {
		for _, r := range g.ops(guestproto.OpExecStart) {
			if r.ExecID != guestproto.AgentExecID {
				execs = append(execs, r)
			}
		}
	}
	te.drv.mu.Unlock()
	if len(execs) != 2 || execs[0].User != "root" || execs[0].Cwd != "/" || execs[1].User != "" || execs[1].Cwd != "/home/agent" ||
		execs[0].Env["DEBIAN_FRONTEND"] != "noninteractive" {
		t.Errorf("execs %+v", execs)
	}

	// The log has the output with no control characters.
	b, err := os.ReadFile(te.paths.AgentBuildLog("built"))
	if err != nil || string(b) != "$ one\ndone one\n$ two\ndone two\n" {
		t.Errorf("log %q, %v", b, err)
	}

	// A second sandbox needs no build.
	other := te.create(CreateRequest{Agent: "built", Workspace: workspaceDir(t, "other")})
	if len(lines) != 2 || other.Template != sb.Template {
		t.Errorf("another build: %q, %+v", lines, other.Template)
	}
	if list := te.m.Templates(); !slices.ContainsFunc(list, func(i TemplateInfo) bool { return i.Agent == "built" && i.InUse }) {
		t.Errorf("templates %+v", list)
	}

	// Another install line makes another template. The old one stays while
	// a sandbox uses it, and goes with the agent file.
	xd.setLayer(reg("usr/local/bin/built", "#!/bin/sh\ntrue\n"))
	te.putAgent(te.builtAgent(`one, three`))
	third := te.create(CreateRequest{Agent: "built", Workspace: workspaceDir(t, "third")})
	if len(lines) != 4 || third.Template.Ref == sb.Template.Ref || len(buildRefs(te)) != 2 {
		t.Errorf("lines %q, template %+v, references %q", lines, third.Template, buildRefs(te))
	}
	te.mustOp(te.m.Remove(bg, sb.ID, true))
	te.mustOp(te.m.Remove(bg, other.ID, true))
	eventually(t, "the removal of the old template", func() bool { return slices.Equal(buildRefs(te), []string{third.Template.Ref}) })

	// Without its agent file, the template goes with its last sandbox.
	if err := te.m.RemoveAgent("built"); err != nil {
		t.Fatal(err)
	}
	te.mi.pruneAgentTemplates("built")
	if refs := buildRefs(te); !slices.Equal(refs, []string{third.Template.Ref}) {
		t.Errorf("references %q, want %s, which a sandbox uses", refs, third.Template.Ref)
	}
	te.mustOp(te.m.Remove(bg, third.ID, true))
	eventually(t, "the removal of the template", func() bool { return len(buildRefs(te)) == 0 })

	// No registry has such a template.
	op, err := te.m.PullTemplate(bg, third.Template.Ref)
	if err != nil {
		t.Fatal(err)
	}
	if op = te.wait(op); op.Err == nil || op.Err.Code != CodeNotFound || !strings.Contains(op.Err.Message, "agent file of built") {
		t.Errorf("pull: %+v", op.Err)
	}
}

// The guest of a large base image can need a long time for its boot steps.
// The build waits, and does not start an install line two times.
func TestAgentBuildWaitsForGuest(t *testing.T) {
	te, xd := newSaveEnv(t)
	xd.setLayer(reg("x", "y"))
	var lines atomic.Int32
	te.drv.installs(func(string) (string, int) { lines.Add(1); return "", 0 })
	onGuest := te.drv.onGuest
	te.drv.onGuest = func(g *fakeGuest) {
		onGuest(g)
		var asked atomic.Int32
		g.busy = func(req guestproto.Request) bool {
			return req.Op != guestproto.OpExecStatus && asked.Load() < 3 || req.Op == guestproto.OpExecStatus && asked.Add(1) < 3
		}
	}
	te.putAgent(te.builtAgent("one"))
	op, err := te.m.Create(bg, CreateRequest{Agent: "built", Name: "box"})
	if err != nil {
		t.Fatal(err)
	}
	if op = te.wait(op); op.Err != nil || lines.Load() != 1 {
		t.Fatalf("error %+v, %d install lines ran, want 1", op.Err, lines.Load())
	}
}

func TestAgentBuildFailure(t *testing.T) {
	te, xd := newSaveEnv(t)
	xd.setLayer(reg("x", "y"))
	code, out := 7, "start\n"+strings.Repeat("npm error \x1b]0;title\x07 no such package\n", 9)
	te.drv.installs(func(string) (string, int) { return out, code })
	te.putAgent(te.builtAgent(`"npm install -g nosuch"`))
	req := CreateRequest{Agent: "built", Name: "box"}
	fails := func(want string) *Error {
		t.Helper()
		op, err := te.m.Create(bg, req)
		if err != nil {
			t.Fatal(err)
		}
		if op = te.wait(op); op.Err == nil || op.Err.Code != want {
			t.Fatalf("error %+v, want %s", op.Err, want)
		}
		if total, _ := te.m.Counts(); total != 0 {
			t.Errorf("%d sandboxes stay", total)
		}
		if refs := buildRefs(te); len(refs) != 0 {
			t.Errorf("a failed build made the templates %q", refs)
		}
		return op.Err
	}
	e := fails(CodeInvalid)
	if !strings.Contains(e.Message, "install line 1 of the agent built failed with exit code 7 (npm install -g nosuch): npm error") ||
		strings.Contains(e.Message, "title") || strings.Contains(e.Message, "start") || !strings.Contains(e.Hint, te.paths.AgentBuildLog("built")) {
		t.Errorf("message %q, hint %q", e.Message, e.Hint)
	}

	// The connection to the guest closed.
	code = -1
	fails(CodeUnavailable)

	// The time limit.
	code = 0
	hold := make(chan struct{})
	te.drv.installs(func(string) (string, int) { <-hold; return "", 0 })
	te.mi.agentBuildTimeout = 300 * time.Millisecond
	if e := fails(CodeUnavailable); !strings.Contains(e.Message, "time limit") {
		t.Errorf("message %q", e.Message)
	}
	te.mi.agentBuildTimeout = defaultAgentBuildTimeout

	// A forced remove of the sandbox stops the build.
	op, err := te.m.Create(bg, req)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the start of the install line", func() bool {
		names := te.builders()
		return len(names) == 1 && len(te.drv.guest(te.get(names[0]).ID).ops(guestproto.OpExecAttach)) == 1
	})
	te.mustOp(te.m.Remove(bg, "box", true))
	if op = te.wait(op); op.Err == nil || !strings.Contains(op.Err.Message, "stopped") {
		t.Errorf("error %+v", op.Err)
	}
	eventually(t, "the removal of the sandboxes", func() bool { total, _ := te.m.Counts(); return total == 0 })
	close(hold)

	// A driver that cannot export makes no template.
	te.drv.installs(func(string) (string, int) { return "", 0 })
	te.mi.drivers["gvisor"] = te.drv
	if e := fails(CodeNotImplemented); !strings.Contains(e.Hint, "image") {
		t.Errorf("hint %q", e.Hint)
	}
}

// Creates at the same time make the template one time.
func TestAgentBuildOnce(t *testing.T) {
	te, xd := newSaveEnv(t)
	xd.setLayer(reg("x", "y"))
	runs := make(chan string, 8)
	te.drv.installs(func(l string) (string, int) { runs <- l; time.Sleep(50 * time.Millisecond); return "", 0 })
	te.putAgent(te.builtAgent(`one`))
	var ops []*Operation
	for range 3 {
		op, err := te.m.Create(bg, CreateRequest{Agent: "built", Workspace: workspaceDir(t, "p")})
		if err != nil {
			t.Fatal(err)
		}
		ops = append(ops, op)
	}
	for _, op := range ops {
		te.mustOp(op, nil)
	}
	if len(runs) != 1 {
		t.Errorf("%d builds", len(runs))
	}
}

// The next daemon removes the builder that a stopped daemon left.
func TestAgentBuildLeftBuilder(t *testing.T) {
	te := newTestEnv(t)
	parent := te.create(CreateRequest{Agent: "claude"})
	op, err := te.mi.create(bg, CreateRequest{Agent: helperAgent, Name: "left-build", Mode: ModeMountless, helper: &helperPlan{
		info: HelperInfo{Kind: HelperKindBuild, Parent: parent.Name, ParentID: parent.ID},
	}})
	te.mustOp(op, err)
	te.reopen()
	te.mi.kickHelpers()
	eventually(t, "the removal of the builder", func() bool { _, err := te.m.Lookup("left-build"); return err != nil })
	if _, err := te.m.Lookup(parent.Name); err != nil {
		t.Error(err)
	}
}

func TestBuilderName(t *testing.T) {
	for in, want := range map[string]string{
		"built-proj":                    "built-proj-build",
		strings.Repeat("a", 63):         strings.Repeat("a", 52) + "-build",
		strings.Repeat("a", 51) + "-bc": strings.Repeat("a", 51) + "-build",
	} {
		got := builderName(in)
		if got != want {
			t.Errorf("builderName(%q) = %q, want %q", in, got, want)
		}
		if err := validateName(withSuffix(got)); err != nil {
			t.Error(err)
		}
	}
}

// The output of an install line is untrusted.
func FuzzBuildOutput(f *testing.F) {
	f.Add([]byte("a\nb\r\x1b[1mc\x1b[0m\x07\n"), 3)
	f.Add([]byte("\x1b]0;t\x1b\\x\n\xff\xfe\n"), 1)
	f.Fuzz(func(t *testing.T, data []byte, n int) {
		n = max(1, n%64)
		o := &buildOutput{}
		var shown []string
		o.start("x", func(l string) { shown = append(shown, l) })
		for b := data; len(b) > 0; b = b[min(n, len(b)):] {
			_, _ = o.Write(b[:min(n, len(b))])
		}
		o.flush()
		if len(o.tail) > buildTailLines || len(o.line) != 0 {
			t.Fatalf("%d lines", len(o.tail))
		}
		for _, l := range append(shown, o.tail...) {
			if l == "" || cleanText(l, maxBuildLine) != l || len(l) > maxBuildLine+3 {
				t.Fatalf("line %q", l)
			}
		}
	})
}
