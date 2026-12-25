package cli

import (
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// interrupt runs the CLI, and sends SIGINT when the operation of the kind
// kind runs. It returns the exit code and the ID of the operation.
func (h *harness) interrupt(kind api.OperationKind, args ...string) (int, string) {
	h.t.Helper()
	h.srv.Lock()
	h.srv.OpPolls = 1 << 30
	h.srv.Unlock()
	done := make(chan int, 1)
	go func() { done <- h.run(args...) }()
	id := h.runningOp(kind)
	waitUntil(h.t, "SIGINT", func() bool { return h.signal(os.Interrupt) })
	return <-done, id
}

// runningOp waits until an operation of the kind kind runs, and returns its
// ID.
func (h *harness) runningOp(kind api.OperationKind) (id string) {
	h.t.Helper()
	waitUntil(h.t, "the operation "+string(kind), func() bool {
		h.srv.Lock()
		defer h.srv.Unlock()
		for _, op := range h.srv.Operations {
			if op.Kind == kind && op.State == api.OperationStateRunning {
				id = op.Id
			}
		}
		return id != ""
	})
	return id
}

// second returns a harness for a second command of the same user.
func (h *harness) second() *harness {
	return &harness{
		t: h.t, srv: h.srv, stdin: strings.NewReader(""), stdout: &lockedBuffer{}, stderr: &lockedBuffer{},
		env: h.env, term: &fakeTerm{}, wd: h.wd, paths: h.paths, notif: map[chan<- os.Signal][]os.Signal{},
	}
}

func (h *harness) sandboxCount() int {
	h.srv.Lock()
	defer h.srv.Unlock()
	return len(h.srv.Sandboxes)
}

// Ctrl-C cancels a create on the daemon, which removes the new sandbox.
func TestCreateCancel(t *testing.T) {
	for _, args := range [][]string{
		{"create", "claude", "--name", "box"},
		{"run", "claude", "--name", "box"},
		{"create", "claude", "--name", "box", "--kit", "acme/kit:1"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			h := newHarness(t)
			code, id := h.interrupt(api.OperationKindSandboxCreate, args...)
			if code != 1 || cancels(h, id) != 1 || h.sandboxCount() != 0 {
				t.Errorf("exit %d, %d cancels, %d sandboxes", code, cancels(h, id), h.sandboxCount())
			}
			hasTexts(t, "stderr", h.errs(), "Cancelling the create...\n", "Error: the create was cancelled\n", "Hint: Sandpit removed the new sandbox.\n")
		})
	}
}

// Ctrl-C in the question for the kit approval cancels the create too.
func TestCreateKitApprovalCancel(t *testing.T) {
	h := newHarness(t)
	setKitApprovals(h, kitApproval("ap-kit"))
	h.srv.OpPolls = 1 << 30
	h.term.isTerm = true
	r, w := io.Pipe()
	defer w.Close()
	h.stdin = r
	done := make(chan int, 1)
	go func() { done <- h.run("create", "claude", "--name", "box", "--kit", "acme/kit:1") }()
	waitUntil(t, "the question", func() bool { return strings.Contains(h.errs(), "[y/a/N] ") })
	waitUntil(t, "SIGINT", func() bool { return h.signal(os.Interrupt) })
	if code := <-done; code != 1 || h.sandboxCount() != 0 {
		t.Errorf("exit %d, %d sandboxes", code, h.sandboxCount())
	}
	hasTexts(t, "stderr", h.errs(), "Error: the create was cancelled\n")
	h.srv.Lock()
	defer h.srv.Unlock()
	if len(h.srv.Answers) != 0 {
		t.Errorf("answers %+v", h.srv.Answers)
	}
}

// The daemon does not cancel a create whose sandbox starts, and an older
// daemon cancels no create. The CLI tells that the daemon continues, and
// how to remove the sandbox.
func TestCreateCancelRefused(t *testing.T) {
	const hint = "Hint: The daemon continues to make sandbox box. To stop the sandbox and remove it, run: sandpit rm -f box\n"
	for name, tc := range map[string]struct {
		old  bool
		want string
	}{
		"starts": {want: "is complete and starts now, so the create cannot be cancelled\n"},
		"old":    {old: true, want: "an operation of the kind sandbox.create cannot be cancelled\n"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.srv.NoCancelCreate = tc.old
			h.srv.OpPolls = 1 << 30
			done := make(chan int, 1)
			go func() { done <- h.run("create", "claude", "--name", "box") }()
			h.runningOp(api.OperationKindSandboxCreate)
			if !tc.old {
				h.srv.Lock()
				for _, sb := range h.srv.Sandboxes {
					sb.State = api.SandboxStateStarting
				}
				h.srv.Unlock()
			}
			waitUntil(t, "SIGINT", func() bool { return h.signal(os.Interrupt) })
			if code := <-done; code != 1 || h.sandboxCount() != 1 {
				t.Errorf("exit %d, %d sandboxes", code, h.sandboxCount())
			}
			hasTexts(t, "stderr", h.errs(), "Error: cannot cancel the create: ", tc.want, hint)
			if strings.Contains(h.errs(), "was cancelled") {
				t.Errorf("stderr = %q", h.errs())
			}
		})
	}
}

// Ctrl-C cancels a template pull and a template build --official.
func TestTemplatePullCancel(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"template", "pull", "docker"}, "the template pull was cancelled"},
		{[]string{"template", "build", "--official", "claude-code"}, "the template build was cancelled"},
	} {
		h := newHarness(t)
		code, id := h.interrupt(api.OperationKindTemplatePull, tc.args...)
		h.srv.Lock()
		n := len(h.srv.Templates)
		h.srv.Unlock()
		if code != 1 || cancels(h, id) != 1 || n != 0 {
			t.Errorf("%q: exit %d, %d cancels, %d templates", tc.args, code, cancels(h, id), n)
		}
		hasTexts(t, "stderr", h.errs(), "Error: "+tc.want+"\n")
	}
}

// The warnings of an operation go to the user.
func TestPullWarnings(t *testing.T) {
	h := newHarness(t)
	h.srv.PullWarnings = []string{"the registry does not have slim,\nso Sandpit uses full\x1b[2J"}
	const want = `Warning: the registry does not have slim,\nso Sandpit uses full\x1b[2J` + "\n"
	for _, args := range [][]string{
		{"template", "pull", "slim"}, {"template", "build", "--official", "claude-code"}, {"agent", "update", "claude", "--version", "pinned"},
	} {
		h.mustRun(0, args...)
		hasTexts(t, "stderr", h.errs(), want)
	}
}

// A second command that waits for the create of another command shows its
// progress.
func TestRunWaitsForCreate(t *testing.T) {
	h := newHarness(t)
	h.workspace("app")
	h.srv.OpPolls = 1 << 30
	h2 := h.second()
	first := make(chan int, 1)
	go func() { first <- h.run("create", "claude", "app", "--name", "box") }()
	h.runningOp(api.OperationKindSandboxCreate)
	second := make(chan int, 1)
	go func() { second <- h2.run("run", "claude", "app", "-d") }()
	waitUntil(t, "the progress of the create", func() bool { return strings.Contains(h2.errs(), "box: step ") })
	h.srv.Lock()
	h.srv.OpPolls = 1
	h.srv.Unlock()
	if a, b := <-first, <-second; a != 0 || b != 0 {
		t.Errorf("exits %d and %d, stderr %q and %q", a, b, h.errs(), h2.errs())
	}
	hasTexts(t, "stderr", h2.errs(), "Sandbox box is in the state creating. This command waits for the end of that operation.\n")
}

// When the first command cancels the create, the second one tells why
// there is no sandbox.
func TestRunWaitsForCancelledCreate(t *testing.T) {
	h := newHarness(t)
	h.workspace("app")
	h.srv.OpPolls = 1 << 30
	h2 := h.second()
	first, second := make(chan int, 1), make(chan int, 1)
	go func() { first <- h.run("create", "claude", "app", "--name", "box") }()
	id := h.runningOp(api.OperationKindSandboxCreate)
	go func() { second <- h2.run("run", "claude", "app", "-d") }()
	waitUntil(t, "the progress of the create", func() bool { return strings.Contains(h2.errs(), "box: step ") })
	c, err := h.deps().NewClient(h.srv.Host())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CancelOperation(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if a, b := <-first, <-second; a == 0 || b == 0 {
		t.Errorf("exits %d and %d", a, b)
	}
	hasTexts(t, "stderr", h2.errs(), "Error: the other command did not make sandbox box: the operation was cancelled\n")
}

// A daemon of an old version refuses an official template that it does not
// have, and its hint names the command of the user again. The CLI tells the
// user to start the new version.
func TestCreateOldDaemon(t *testing.T) {
	missing := &api.Error{
		Code:    "not_found",
		Message: "the official template " + officialtemplates.Registry + "/claude-code:0123456789ab is not built on this host; the daemon does not build templates",
		Hint:    ptr("Build it once with the CLI: sandpit run claude"),
	}
	for _, args := range [][]string{{"create", "claude"}, {"run", "claude"}, {"env", "up", "--yes"}} {
		h, _ := envHarness(t, "version: 1\nsandboxes:\n  web:\n    agent: claude\n")
		h.srv.Lock()
		h.srv.Info.Features, h.srv.Info.Version, h.srv.RefuseCreate = nil, "0.0.9", missing
		h.srv.Unlock()
		if code := h.run(args...); code == 0 {
			t.Errorf("%q: exit 0", args)
		}
		hasTexts(t, "stderr", h.errs(), "the daemon has version 0.0.9, which cannot make the official templates of this CLI", "sandpit daemon stop, then sandpit daemon start")
		if strings.Contains(h.errs(), "Build it once") {
			t.Errorf("%q: stderr %q", args, h.errs())
		}
	}

	// A new daemon and another error keep the text of the daemon.
	h := newHarness(t)
	h.srv.RefuseCreate = missing
	h.mustRun(125, "create", "claude")
	hasTexts(t, "stderr", h.errs(), "is not built on this host", "Build it once")
	h.srv.Lock()
	h.srv.Info.Features, h.srv.RefuseCreate = nil, &api.Error{Code: "not_found", Message: "the workspace does not exist"}
	h.srv.Unlock()
	h.mustRun(125, "create", "claude")
	hasTexts(t, "stderr", h.errs(), "Error: the workspace does not exist\n")
}

// When the registry has only the base image full, the templates are on
// that base image, and TemplateReady is false.
func TestAgentsFallbackBase(t *testing.T) {
	h := newHarness(t)
	full := mustOfficialRef(t, "claude-code", "full")
	h.setAgent("claude", func(a *api.AgentInfo) { a.TemplateBases = &[]string{"full"} })
	h.srv.Lock()
	h.srv.AgentNewest = map[string]string{"claude": "2.1.0"}
	h.srv.Templates = []api.Template{
		{Id: "t-full", Ref: full, Agent: ptr("claude"), AgentVersion: ptr("2.1.0")},
		{Id: "t-unknown", Ref: officialtemplates.Registry + "/claude-code:cccccccccccc", Agent: ptr("claude")},
		{Id: "t-old", Ref: officialtemplates.Registry + "/claude-code:dddddddddddd", Agent: ptr("claude"), AgentVersion: ptr("2.0.0")},
	}
	h.srv.Unlock()
	h.mustRun(0, "agent", "ls")
	lines := strings.Split(h.out(), "\n")
	if i := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "claude ") }); i < 0 || !strings.HasSuffix(strings.TrimSpace(lines[i]), " ready on full") {
		t.Errorf("stdout = %q", h.out())
	}
	hasTexts(t, "stdout", h.out(), "not on the host")

	// An update with no name includes the agent, and does not tell the user
	// to remove its new template.
	h.mustRun(0, "agent", "update")
	if got := h.updates(); len(got) != 1 || got[0].Name != "claude" {
		t.Errorf("updates = %+v", got)
	}
	hasTexts(t, "stderr", h.errs(), "To free disk space, run: sandpit template rm "+officialtemplates.Registry+"/claude-code:dddddddddddd\n")
}
