package tui

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/charmbracelet/x/exp/teatest/v2"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// fakePrepare records the calls of CreateOptions.Prepare.
type fakePrepare struct {
	mu    sync.Mutex
	calls []CreateSpec
	err   error
	// existing is the answer for a sandbox that is there already.
	existing string
	// block, when it is not nil, holds Prepare until the context ends.
	block chan struct{}
}

func (f *fakePrepare) prepare(ctx context.Context, s CreateSpec, progress func(string)) (*CreatePlan, error) {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	err, existing, block := f.err, f.existing, f.block
	f.mu.Unlock()
	if block != nil {
		progress("Building the template\x1b[2J")
		close(block)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err != nil || existing != "" {
		return &CreatePlan{Existing: existing}, err
	}
	mode := api.WorkspaceMode(s.Mode)
	req := api.SandboxCreate{Agent: s.Agent, Mode: &mode}
	if s.Folder != "" {
		req.Workspace = &s.Folder
	}
	if s.Name != "" {
		req.Name = &s.Name
	}
	return &CreatePlan{Request: req}, nil
}

func (f *fakePrepare) set(err error, existing string) {
	f.mu.Lock()
	f.err, f.existing = err, existing
	f.mu.Unlock()
}

func (f *fakePrepare) list() []CreateSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]CreateSpec(nil), f.calls...)
}

// withCreate turns on the create form.
func withCreate(f *fakePrepare) func(*Options) {
	return func(o *Options) {
		o.Create = &CreateOptions{
			Defaults: CreateSpec{Agent: "claude", Folder: "/home/me/src/new", Mode: "direct"},
			Agents:   []string{"claude", "codex", "gemini"},
			Prepare:  f.prepare,
		}
		o.DetachKeys = "Ctrl-P Ctrl-Q"
	}
}

// TestCreate checks the create of a sandbox: the form with its defaults, the
// progress, and the offer to attach.
func TestCreate(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	fp, fa := &fakePrepare{}, &fakeAttach{}
	h.setOpPolls(1 << 20)
	h.start(withCreate(fp), func(o *Options) { o.Attach = fa.attach })
	h.waitReady()
	h.press("n")
	h.waitText("Create a sandbox")
	h.goldenSub("form")
	// The next agent, the mode review, and a name.
	h.tm.Send(rightKey)
	h.press("enter", "enter")
	h.tm.Send(rightKey)
	h.tm.Send(rightKey)
	h.press("enter")
	h.typeText("mine")
	h.press("enter", "enter")
	h.waitText("Creating mine: step ")
	// The dashboard creates one sandbox at a time.
	h.press("n")
	h.waitText("The dashboard creates a sandbox now.")
	h.setOpPolls(0)
	h.waitText("Attach to mine?")
	h.goldenSub("attach")
	h.press("y")
	h.waitText("Back from the agent session of mine.")
	if got, want := fp.list(), (CreateSpec{Agent: "codex", Folder: "/home/me/src/new", Mode: "review", Name: "mine"}); len(got) != 1 || got[0] != want {
		t.Errorf("the answers = %+v, want %+v", got, want)
	}
	if got := fa.list(); len(got) != 1 || got[0].sandbox != "mine" {
		t.Errorf("the attach calls = %v", got)
	}
}

// TestCreateSmall checks the form in a terminal of 80x24.
func TestCreateSmall(t *testing.T) {
	h := newHarness(t)
	c, err := client.New(h.srv.Host())
	if err != nil {
		t.Fatal(err)
	}
	o := Options{Client: c, Getenv: func(k string) string { return h.env[k] }, Now: h.clock.now}
	withCreate(&fakePrepare{})(&o)
	h.startModel(NewModel(o), teatest.WithInitialTermSize(80, 24))
	h.waitReady()
	h.waitText("No sandboxes. Press n to create one, or run: sandpit run AGENT")
	h.press("n", "tab", "tab")
	h.waitText("Create a sandbox")
	h.golden()
}

// TestCreateError checks that an error opens the form again with the
// answers, and that the text of the error is clean.
func TestCreateError(t *testing.T) {
	h := newHarness(t)
	fp := &fakePrepare{}
	fp.set(errors.New("the folder is not there\x1b[2J"), "")
	h.start(withCreate(fp))
	h.waitReady()
	h.press("n", "down", "down", "down")
	h.typeText("mine")
	h.press("enter", "enter")
	h.waitText("the folder is not there")
	if f := h.frame(); !strings.Contains(f, "mine") || !strings.Contains(f, "Create a sandbox") || strings.Contains(f, "\x1b[2J") {
		t.Errorf("the form does not have the answers:\n%s", f)
	}
	// The daemon refuses the create.
	fp.set(nil, "")
	h.srv.Lock()
	h.srv.FailCreate = &api.Error{Code: "unavailable", Message: "the disk is full"}
	h.srv.Unlock()
	h.press("enter", "enter", "enter", "enter", "enter")
	h.waitText("the disk is full")
	// A mode that does not exist stays in the form.
	h.press("down", "down")
	h.typeText("x")
	h.press("enter", "enter", "enter")
	h.waitText("The mode is direct, clone, review or mountless.")
	if n := len(fp.list()); n != 2 {
		t.Errorf("%d creates started, want 2", n)
	}
	h.press("esc")
	h.waitText("1 sandbox, 0 running")
}

// TestCreateExisting checks a create for a folder that has a sandbox.
func TestCreateExisting(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	fp, fa := &fakePrepare{existing: "codex-tools"}, &fakeAttach{}
	h.start(withCreate(fp), func(o *Options) { o.Attach = fa.attach })
	h.waitReady()
	h.press("n", "enter", "enter", "enter", "enter", "enter")
	h.waitText("Attach to codex-tools?")
	h.waitText("is there already for this agent and this folder.")
	h.press("n")
	h.waitFor("the question closes", func(m *model) bool { return m.e.prompt == nil })
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 0 {
		t.Errorf("the dashboard sent %d create requests", n)
	}
	if n := len(fa.list()); n != 0 {
		t.Errorf("the dashboard attached %d times after n", n)
	}
}

// TestCreateWarnings checks that the offer to attach shows the warnings of
// the new sandbox.
func TestCreateWarnings(t *testing.T) {
	h := newHarness(t)
	h.start(withCreate(&fakePrepare{}), func(o *Options) { o.Attach = (&fakeAttach{}).attach })
	h.waitReady()
	h.press("n", "enter")
	h.typeText("/warn")
	h.press("enter", "enter")
	h.typeText("mine")
	h.press("enter", "enter")
	h.waitText("Attach to mine?")
	h.waitText("Warning: the workspace has a file with more than one hard link")
	h.waitText("It has 1 warning. To see them, run: sandpit inspect mine")
}

// TestCreateBusy checks that the end of a create takes no keys from a user
// who does something else: the offer to attach does not show.
func TestCreateBusy(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.setOpPolls(1 << 20)
	h.start(withCreate(&fakePrepare{}), func(o *Options) { o.Attach = (&fakeAttach{}).attach })
	h.waitReady()
	h.press("n", "enter", "enter", "enter")
	h.typeText("mine")
	h.press("enter", "enter")
	h.waitText("Creating mine: ")
	h.press("/", "m")
	h.setOpPolls(0)
	h.waitFor("the end of the create", func(m *model) bool { return m.tabs[0].(*sandboxesTab).create.job == nil })
	h.inspect(func(m *model) {
		if m.e.prompt != nil {
			t.Error("the offer to attach takes the keys of the filter")
		}
		if m.e.status != "Sandbox mine is ready." {
			t.Errorf("the status = %q", m.e.status)
		}
	})
}

// TestCreateCancel checks the cancel of a create: before the request, on
// the daemon, and with a daemon that cannot cancel.
func TestCreateCancel(t *testing.T) {
	t.Run("prepare", func(t *testing.T) {
		h := newHarness(t)
		fp := &fakePrepare{block: make(chan struct{})}
		h.start(withCreate(fp))
		h.waitReady()
		h.press("n", "enter", "enter", "enter", "enter", "enter")
		<-fp.block
		h.waitText("Creating a sandbox for claude: Building the template")
		h.press("C")
		h.waitText("The create was cancelled. Sandpit made no sandbox.")
		if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 0 {
			t.Errorf("the dashboard sent %d create requests", n)
		}
	})
	start := func(t *testing.T, old bool) *harness {
		h := newHarness(t)
		h.srv.NoCreateCancel = old
		h.setOpPolls(1 << 20)
		h.start(withCreate(&fakePrepare{}))
		h.waitReady()
		h.press("n", "enter", "enter", "enter")
		h.typeText("mine")
		h.press("enter", "enter")
		h.waitFor("the operation", func(m *model) bool {
			j := m.tabs[0].(*sandboxesTab).create.job
			return j != nil && j.state().opID != ""
		})
		h.press("C")
		return h
	}
	t.Run("daemon", func(t *testing.T) {
		h := start(t, false)
		h.waitText("The create was cancelled, and the daemon removes the new sandbox.")
	})
	t.Run("old daemon", func(t *testing.T) {
		h := start(t, true)
		h.waitText("the daemon did not cancel the create, so it goes on")
		h.setOpPolls(0)
		h.waitText("Sandbox mine is ready.")
	})
}

// TestCreateOff checks a dashboard with no create.
func TestCreateOff(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.waitReady()
	h.press("n")
	h.waitText("No sandboxes. Start one with: sandpit run AGENT")
}
