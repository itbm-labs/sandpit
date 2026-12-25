package services

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// jobEnv is an env with a daemon that creates sandboxes by the real rules
// for templates, and with a CLI that builds official templates.
type jobEnv struct {
	*env
	t *testing.T
	// builds are the processes of the builds that started.
	builds chan *jobBuild
}

type jobBuild struct {
	*fakeProcess
	args []string
	line func(string)
}

func newJobEnv(t *testing.T) *jobEnv {
	e := &jobEnv{env: newEnv(t), t: t, builds: make(chan *jobBuild, 10)}
	e.srv.Lock()
	e.srv.StrictCreate = true
	e.srv.OpPolls = 3
	e.srv.Unlock()
	e.cli.start = func(args []string, line func(string)) (Process, error) {
		b := &jobBuild{fakeProcess: newFakeProcess(), args: args, line: line}
		e.builds <- b
		return b, nil
	}
	return e
}

func officialRef(t *testing.T, name string) string {
	t.Helper()
	ref, err := officialtemplates.RefFor(name, officialtemplates.DefaultBaseImage())
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

func (e *jobEnv) addTemplate(ref string) {
	e.srv.Lock()
	defer e.srv.Unlock()
	e.srv.Templates = append(e.srv.Templates, api.Template{Id: "t-" + ref, Ref: ref})
}

func (e *jobEnv) templates() []string {
	e.srv.Lock()
	defer e.srv.Unlock()
	var out []string
	for _, t := range e.srv.Templates {
		out = append(out, t.Ref)
	}
	return out
}

func (e *jobEnv) sandboxes() int {
	e.srv.Lock()
	defer e.srv.Unlock()
	return len(e.srv.Sandboxes)
}

func (e *jobEnv) create(req api.SandboxCreate) *Job {
	e.t.Helper()
	j, err := e.set.Job.CreateSandbox(context.Background(), req, NetworkDefault)
	if err != nil {
		e.t.Fatal(err)
	}
	return j
}

// job returns the state of a job.
func (e *jobEnv) job(id string) Job {
	e.t.Helper()
	for _, j := range e.set.Job.List(context.Background()) {
		if j.ID == id {
			return j
		}
	}
	e.t.Fatalf("no job %s", id)
	return Job{}
}

// end waits for the end of a job. The last event must have its state.
func (e *jobEnv) end(id string) Job {
	e.t.Helper()
	waitFor(e.t, "the end of "+id, func() bool { return e.job(id).done() })
	j := e.job(id)
	evs := e.emitter.jobEvents(id)
	if last := evs[len(evs)-1]; last.State != j.State || last.Rev != j.Rev {
		e.t.Errorf("the last event %+v, want %+v", last, j)
	}
	for i := 1; i < len(evs); i++ {
		if evs[i].Rev <= evs[i-1].Rev {
			e.t.Errorf("the events of %s have the revisions %d and %d", id, evs[i-1].Rev, evs[i].Rev)
		}
	}
	if j.FinishedAt == nil || j.Cancelling {
		e.t.Errorf("the ended job %+v", j)
	}
	return j
}

func (e *jobEnv) phases(id string) []JobPhase {
	var out []JobPhase
	for _, j := range e.emitter.jobEvents(id) {
		if len(out) == 0 || out[len(out)-1] != j.Phase {
			out = append(out, j.Phase)
		}
	}
	return out
}

func (e *jobEnv) nextBuild() *jobBuild {
	e.t.Helper()
	var b *jobBuild
	waitFor(e.t, "a build", func() bool {
		select {
		case b = <-e.builds:
			return true
		default:
			return false
		}
	})
	return b
}

func claudeRequest(t *testing.T) api.SandboxCreate {
	folder := t.TempDir()
	mode := api.Direct
	return api.SandboxCreate{Agent: "claude", Workspace: &folder, Mode: &mode, Start: ptr(true)}
}

// The first sandbox of an agent: the job downloads the base image, builds
// the official agent template and makes the sandbox.
func TestJobFirstSandbox(t *testing.T) {
	e := newJobEnv(t)
	ref, base := officialRef(t, "claude-code"), officialtemplates.DefaultBaseImage()
	req := claudeRequest(t)
	j := e.create(req)
	if want := []JobPhase{PhaseDownload, PhaseBuild, PhaseCreate}; !slices.Equal(j.Phases, want) || j.Phase != PhaseDownload {
		t.Fatalf("phases %v, phase %s", j.Phases, j.Phase)
	}
	if j.State != JobRunning || j.Kind != JobSandbox || j.Agent != "claude" || j.Folder != *req.Workspace || j.Official != "claude-code" ||
		j.Template != ref || !j.Started || j.Sandbox != "" {
		t.Errorf("job %+v", j)
	}
	b := e.nextBuild()
	if !slices.Equal(b.args, []string{"--no-input", "template", "build", "--official=claude-code"}) {
		t.Errorf("build %q", b.args)
	}
	if got := e.templates(); !slices.Equal(got, []string{base}) {
		t.Errorf("templates at the build %q, want the base image", got)
	}
	// The same form again gives the same job.
	if again := e.create(req); again.ID != j.ID {
		t.Errorf("a second job %s for the same request", again.ID)
	}
	b.line("#7 [claude-code 2/3] RUN set -eux;")
	b.line("#7 1.5 added 3 packages\x1b[0m")
	waitFor(t, "the step of the build", func() bool { s := e.job(j.ID); return s.Step == 2 && s.Detail == "#7 1.5 added 3 packages" })
	if s := e.job(j.ID); s.Phase != PhaseBuild || s.Steps != 3 || s.Build == "" {
		t.Errorf("job in the build %+v", s)
	}
	e.addTemplate(ref)
	b.end(0)
	end := e.end(j.ID)
	if end.State != JobSucceeded || end.Sandbox == "" || end.Name == "" || end.Reused || end.Error != nil {
		t.Errorf("the ended job %+v", end)
	}
	if got, want := e.phases(j.ID), []JobPhase{PhaseDownload, PhaseBuild, PhaseCreate}; !slices.Equal(got, want) {
		t.Errorf("the job went through %v, want %v", got, want)
	}
	bytes := int64(0)
	for _, ev := range e.emitter.jobEvents(j.ID) {
		if ev.TotalBytes > 0 && ev.Phase == PhaseDownload && ev.DoneBytes <= ev.TotalBytes {
			bytes = max(bytes, ev.DoneBytes)
		}
		if ev.TotalBytes > 0 && ev.Detail != "" {
			t.Errorf("the bytes of all layers have the text %q", ev.Detail)
		}
	}
	if bytes == 0 {
		t.Error("no event shows the bytes of the download")
	}

	// The second sandbox of the agent needs no build.
	j = e.create(claudeRequest(t))
	if !slices.Equal(j.Phases, []JobPhase{PhaseCreate}) {
		t.Errorf("phases of the second sandbox %v", j.Phases)
	}
	if end := e.end(j.ID); end.State != JobSucceeded {
		t.Errorf("the second sandbox %+v", end)
	}
	if n := len(e.builds); n != 0 {
		t.Errorf("%d more builds", n)
	}
}

// The shell uses the base image: the daemon downloads it in the create.
func TestJobShellDownload(t *testing.T) {
	e := newJobEnv(t)
	req := claudeRequest(t)
	req.Agent = "shell"
	j := e.create(req)
	if !slices.Equal(j.Phases, []JobPhase{PhaseDownload, PhaseCreate}) {
		t.Fatalf("phases %v", j.Phases)
	}
	if end := e.end(j.ID); end.State != JobSucceeded {
		t.Fatalf("job %+v", end)
	}
	// An old daemon tells no bytes: the job still ends.
	e.srv.Lock()
	e.srv.NoDownload, e.srv.Templates = true, nil
	e.srv.Unlock()
	req = claudeRequest(t)
	req.Agent = "shell"
	j = e.create(req)
	if end := e.end(j.ID); end.State != JobSucceeded {
		t.Fatalf("job with an old daemon %+v", end)
	}
	for _, ev := range e.emitter.jobEvents(j.ID) {
		if ev.TotalBytes != 0 {
			t.Errorf("event %+v shows bytes", ev)
		}
	}
}

// A request that cannot work fails before the build.
func TestJobBadRequest(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	for _, req := range []api.SandboxCreate{
		{},
		{Agent: "cl\x00aude"},
		{Agent: "claude", Workspace: ptr("/a\nb")},
		{Agent: "claude", Name: ptr(strings.Repeat("x", 300))},
		{Agent: "claude", Template: ptr("a\u202eb")},
	} {
		if j, err := e.set.Job.CreateSandbox(ctx, req, NetworkDefault); errCode(err) != CodeInvalid {
			t.Errorf("CreateSandbox(%+v) = %+v, %v", req, j, err)
		}
	}
	// The daemon refuses the request: another sandbox has the name.
	e.addTemplate(officialRef(t, "claude-code"))
	first := claudeRequest(t)
	first.Name = ptr("box")
	e.end(e.create(first).ID)
	second := claudeRequest(t)
	second.Name = ptr("box")
	if _, err := e.set.Job.CreateSandbox(ctx, second, NetworkDefault); errCode(err) != CodeConflict || AsError(err).Hint == "" {
		t.Errorf("a name that is taken = %v", err)
	}
	if n := len(e.set.Job.List(ctx)); n != 1 {
		t.Errorf("%d jobs", n)
	}
	// The template name of another version: no build can make it.
	third := claudeRequest(t)
	third.Template = ptr("sandpit.invalid/claude-code:0123456789ab")
	if _, err := e.set.Job.CreateSandbox(ctx, third, NetworkDefault); errCode(err) != CodeNotFound {
		t.Errorf("an old official template = %v", err)
	}
	if n := len(e.builds); n != 0 {
		t.Errorf("%d builds", n)
	}
}

// A sandbox with a network choice gets its rule before its first start.
func TestJobNetwork(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		network NetworkAccess
		start   bool
		want    api.RuleDecision
	}{
		{NetworkAllowAll, true, api.RuleDecisionAllow},
		{NetworkDenyAll, false, api.RuleDecisionDeny},
	} {
		t.Run(string(tc.network), func(t *testing.T) {
			e := newJobEnv(t)
			e.addTemplate(officialRef(t, "claude-code"))
			req := claudeRequest(t)
			req.Start = &tc.start
			j, err := e.set.Job.CreateSandbox(ctx, req, tc.network)
			if err != nil {
				t.Fatal(err)
			}
			end := e.end(j.ID)
			if end.State != JobSucceeded || end.Name == "" || end.Note != "" || end.Started != tc.start {
				t.Fatalf("the job %+v", end)
			}
			var sent api.SandboxCreate
			lastBody(t, e.srv, "POST", "/v1/sandboxes", &sent)
			if sent.Start == nil || *sent.Start {
				t.Error("the sandbox started before its rule was there")
			}
			var rule api.PolicyRuleCreate
			lastBody(t, e.srv, "POST", "/v1/policy/rules", &rule)
			if rule.Decision != tc.want || rule.Kind != api.Network || !slices.Equal(rule.Hosts, []string{"**"}) || str(rule.Sandbox) != end.Name {
				t.Errorf("the rule %+v", rule)
			}
			sb, err := e.set.Sandbox.Get(ctx, end.Sandbox)
			if err != nil || (sb.State == api.SandboxStateRunning) != tc.start {
				t.Errorf("the sandbox %+v, %v", sb, err)
			}

			// The same folder again: the sandbox and its rules stay.
			again, err := e.set.Job.CreateSandbox(ctx, req, tc.network)
			if err != nil {
				t.Fatal(err)
			}
			if a := e.end(again.ID); a.State != JobSucceeded || !a.Reused || a.Note == "" {
				t.Errorf("the second job %+v", a)
			}
			if n := len(e.srv.RequestsTo("POST", "/v1/policy/rules")); n != 1 {
				t.Errorf("%d rules", n)
			}
		})
	}
	e := newJobEnv(t)
	if _, err := e.set.Job.CreateSandbox(ctx, claudeRequest(t), "open"); errCode(err) != CodeInvalid {
		t.Errorf("an unknown network choice = %v", err)
	}
}

// A sandbox that cannot get its rule does not stay.
func TestJobNetworkRefused(t *testing.T) {
	e := newJobEnv(t)
	e.addTemplate(officialRef(t, "claude-code"))
	mode := api.OrgPolicyModeOpen
	e.srv.SetOrgPolicy(api.OrgPolicy{State: api.OrgPolicyStateActive, Mode: &mode, Rules: &[]api.PolicyRule{
		{Id: "org-1", Decision: api.RuleDecisionDeny, Kind: api.Network, Hosts: []string{"**"}, Source: api.PolicyRuleSourceOrg},
	}})
	j, err := e.set.Job.CreateSandbox(context.Background(), claudeRequest(t), NetworkAllowAll)
	if err != nil {
		t.Fatal(err)
	}
	end := e.end(j.ID)
	if end.State != JobFailed || end.Error == nil || end.Error.Code != CodeForbidden || !strings.Contains(end.Error.Message, "cannot add the network rule") || end.Error.Hint == "" {
		t.Errorf("the job %+v, %+v", end, end.Error)
	}
	if n := e.sandboxes(); n != 0 {
		t.Errorf("%d sandboxes stay", n)
	}
	// Retry uses the same choice.
	next, err := e.set.Job.Retry(context.Background(), j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if end := e.end(next.ID); end.State != JobFailed {
		t.Errorf("the job after a retry %+v", end)
	}
}

// A create for an agent and a folder that have a sandbox gives this
// sandbox. A cancel does not remove it.
func TestJobReuse(t *testing.T) {
	e := newJobEnv(t)
	e.addTemplate(officialRef(t, "claude-code"))
	req := claudeRequest(t)
	first := e.end(e.create(req).ID)
	if first.State != JobSucceeded || first.Reused {
		t.Fatalf("the first job %+v", first)
	}
	again := e.end(e.create(req).ID)
	if again.State != JobSucceeded || !again.Reused || again.Sandbox != first.Sandbox {
		t.Errorf("the second job %+v, want the sandbox %s", again, first.Sandbox)
	}
	e.srv.Lock()
	e.srv.OpPolls = 1000
	e.srv.Unlock()
	j := e.create(req)
	waitFor(t, "the sandbox of the job", func() bool { return e.job(j.ID).Sandbox != "" })
	if err := e.set.Job.Cancel(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	if end := e.end(j.ID); end.State != JobCancelled || end.Note == "" {
		t.Errorf("the cancelled job %+v", end)
	}
	if n := e.sandboxes(); n != 1 {
		t.Errorf("%d sandboxes after the cancel, want 1", n)
	}
}

// A cancel in each phase stops the work and leaves no sandbox.
func TestJobCancel(t *testing.T) {
	ctx := context.Background()
	for _, phase := range []JobPhase{PhaseDownload, PhaseBuild, PhaseCreate} {
		t.Run(string(phase), func(t *testing.T) {
			e := newJobEnv(t)
			if phase != PhaseDownload {
				e.addTemplate(officialtemplates.DefaultBaseImage())
			}
			if phase == PhaseCreate {
				e.addTemplate(officialRef(t, "claude-code"))
			}
			e.srv.Lock()
			e.srv.OpPolls = 100000
			e.srv.Unlock()
			j := e.create(claudeRequest(t))
			var b *jobBuild
			switch phase {
			case PhaseDownload:
				waitFor(t, "the bytes", func() bool { return e.job(j.ID).TotalBytes > 0 })
			case PhaseBuild:
				b = e.nextBuild()
			case PhaseCreate:
				waitFor(t, "the sandbox", func() bool { return e.job(j.ID).Sandbox != "" })
			}
			if got := e.job(j.ID).Phase; got != phase {
				t.Fatalf("phase %s", got)
			}
			if phase == PhaseCreate {
				e.srv.Lock()
				e.srv.OpPolls = 1
				e.srv.Unlock()
			}
			if err := e.set.Job.Cancel(ctx, j.ID); err != nil {
				t.Fatal(err)
			}
			end := e.end(j.ID)
			if end.State != JobCancelled || end.Error != nil {
				t.Errorf("the cancelled job %+v, error %v", end, end.Error)
			}
			if b != nil && b.interrupts() != 1 {
				t.Errorf("%d interrupts of the build", b.interrupts())
			}
			if n := e.sandboxes(); n != 0 {
				t.Errorf("%d sandboxes after the cancel", n)
			}
			e.srv.Lock()
			for _, op := range e.srv.Operations {
				if op.FinishedAt == nil {
					t.Errorf("the operation %+v goes on", op)
				}
			}
			e.srv.Unlock()
			cancelling := false
			for _, ev := range e.emitter.jobEvents(j.ID) {
				cancelling = cancelling || ev.Cancelling
			}
			if !cancelling {
				t.Error("no event tells that the job cancels")
			}
			// A second cancel does nothing.
			if err := e.set.Job.Cancel(ctx, j.ID); err != nil {
				t.Error(err)
			}
		})
	}
}

// A failed build gives the error of the CLI, and Retry starts the job
// again.
func TestJobBuildFailsAndRetry(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	e.addTemplate(officialtemplates.DefaultBaseImage())
	j := e.create(claudeRequest(t))
	b := e.nextBuild()
	if _, err := e.set.Job.Retry(ctx, j.ID); errCode(err) != CodeConflict {
		t.Errorf("Retry of a job that runs = %v", err)
	}
	if err := e.set.Job.Dismiss(ctx, j.ID); errCode(err) != CodeConflict {
		t.Errorf("Dismiss of a job that runs = %v", err)
	}
	b.line("Error: the network policy does not allow registry.npmjs.org:443")
	b.line("Hint: Allow the hosts, then run the command again")
	b.end(1)
	end := e.end(j.ID)
	if end.State != JobFailed || end.Error == nil || end.Phase != PhaseBuild ||
		end.Error.Message != "cannot build the claude-code template: the network policy does not allow registry.npmjs.org:443" ||
		end.Error.Hint != "Allow the hosts, then run the command again" {
		t.Fatalf("the failed job %+v, error %+v", end, end.Error)
	}
	next, err := e.set.Job.Retry(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if list := e.set.Job.List(ctx); len(list) != 1 || list[0].ID != next.ID {
		t.Errorf("jobs %+v, want only %s", list, next.ID)
	}
	b = e.nextBuild()
	e.addTemplate(officialRef(t, "claude-code"))
	b.end(0)
	if end := e.end(next.ID); end.State != JobSucceeded {
		t.Errorf("the second try %+v", end)
	}
	if err := e.set.Job.Dismiss(ctx, next.ID); err != nil || len(e.set.Job.List(ctx)) != 0 {
		t.Errorf("Dismiss = %v, jobs %+v", err, e.set.Job.List(ctx))
	}
	if err := e.set.Job.Cancel(ctx, next.ID); errCode(err) != CodeNotFound {
		t.Errorf("Cancel of an unknown job = %v", err)
	}
	if _, err := e.set.Job.Retry(ctx, "job-99"); errCode(err) != CodeNotFound {
		t.Errorf("Retry of an unknown job = %v", err)
	}
}

// A create that fails in the daemon keeps the code, the message and the
// hint.
func TestJobCreateFails(t *testing.T) {
	e := newJobEnv(t)
	e.addTemplate(officialRef(t, "claude-code"))
	e.srv.Lock()
	e.srv.FailCreate = &api.Error{Code: "unavailable", Message: "no space left", Hint: ptr("Remove a sandbox.")}
	e.srv.Unlock()
	end := e.end(e.create(claudeRequest(t)).ID)
	if end.State != JobFailed || end.Error == nil || *end.Error != (Error{Code: "unavailable", Message: "no space left", Hint: "Remove a sandbox."}) {
		t.Errorf("job %+v, error %+v", end, end.Error)
	}
}

// Two jobs that need one template build it one time.
func TestJobSharedBuild(t *testing.T) {
	e := newJobEnv(t)
	e.addTemplate(officialtemplates.DefaultBaseImage())
	a, b := e.create(claudeRequest(t)), e.create(claudeRequest(t))
	p := e.nextBuild()
	waitFor(t, "the second job waits", func() bool {
		return strings.Contains(e.job(a.ID).Detail+e.job(b.ID).Detail, "Another job makes this template")
	})
	e.addTemplate(officialRef(t, "claude-code"))
	p.end(0)
	if x, y := e.end(a.ID), e.end(b.ID); x.State != JobSucceeded || y.State != JobSucceeded || x.Sandbox == y.Sandbox {
		t.Errorf("the jobs %+v and %+v", x, y)
	}
	if n := len(e.builds); n != 0 {
		t.Errorf("%d more builds", n)
	}
}

func TestJobTemplates(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	if _, err := e.set.Job.BuildTemplate(ctx, "nope"); errCode(err) != CodeInvalid {
		t.Errorf("BuildTemplate of an unknown template = %v", err)
	}
	if _, err := e.set.Job.PullTemplate(ctx, "a\nb"); errCode(err) != CodeInvalid {
		t.Errorf("PullTemplate of a bad reference = %v", err)
	}
	j, err := e.set.Job.BuildTemplate(ctx, "codex")
	if err != nil {
		t.Fatal(err)
	}
	if again, err := e.set.Job.BuildTemplate(ctx, "codex"); err != nil || again.ID != j.ID {
		t.Errorf("a second build = %+v, %v", again, err)
	}
	b := e.nextBuild()
	if !slices.Contains(b.args, "--official=codex") {
		t.Errorf("build %q", b.args)
	}
	b.end(0)
	if end := e.end(j.ID); end.State != JobSucceeded || end.Kind != JobBuild || !slices.Equal(end.Phases, []JobPhase{PhaseDownload, PhaseBuild}) {
		t.Errorf("job %+v", end)
	}
	j, err = e.set.Job.PullTemplate(ctx, " alpine:3.22 ")
	if err != nil {
		t.Fatal(err)
	}
	if end := e.end(j.ID); end.State != JobSucceeded || end.Kind != JobPull || end.Template != "alpine:3.22" {
		t.Errorf("job %+v", end)
	}
	if !slices.Contains(e.templates(), "alpine:3.22") {
		t.Errorf("templates %q", e.templates())
	}
}

func TestJobLimits(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	e.srv.Lock()
	e.srv.OpPolls = 100000
	e.srv.Unlock()
	for range MaxJobs {
		if _, err := e.set.Job.PullTemplate(ctx, "alpine:3.22"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.set.Job.PullTemplate(ctx, "alpine:3.22"); errCode(err) != CodeConflict {
		t.Errorf("a job over the limit = %v", err)
	}
	for _, j := range e.set.Job.List(ctx) {
		if err := e.set.Job.Cancel(ctx, j.ID); err != nil {
			t.Error(err)
		}
	}
	e.srv.Lock()
	e.srv.OpPolls = 0
	e.srv.Unlock()
	for range 2 * maxFinishedJobs {
		j, err := e.set.Job.PullTemplate(ctx, "alpine:3.22")
		if errCode(err) == CodeConflict {
			waitFor(t, "a free job", func() bool {
				j, err = e.set.Job.PullTemplate(ctx, "alpine:3.22")
				return err == nil
			})
		} else if err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the end of the job", func() bool {
			evs := e.emitter.jobEvents(j.ID)
			return len(evs) > 0 && evs[len(evs)-1].done()
		})
	}
	waitFor(t, "the limit of the finished jobs", func() bool { return len(e.set.Job.List(ctx)) <= maxFinishedJobs })
}

// The end of the app does not cancel the work of the daemon.
func TestJobShutdown(t *testing.T) {
	e := newJobEnv(t)
	e.srv.Lock()
	e.srv.OpPolls = 100000
	e.srv.Unlock()
	j, err := e.set.Job.PullTemplate(context.Background(), "alpine:3.22")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.set.Job.ServiceShutdown(); err != nil {
		t.Fatal(err)
	}
	if end := e.end(j.ID); end.State != JobCancelled {
		t.Errorf("job %+v", end)
	}
	e.srv.Lock()
	defer e.srv.Unlock()
	for _, op := range e.srv.Operations {
		if op.FinishedAt != nil {
			t.Errorf("the end of the app cancelled %+v", op)
		}
	}
}

func TestAgentTemplates(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	state := func() map[string]TemplateState {
		t.Helper()
		at, err := e.set.Template.Agents(ctx)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]TemplateState{"base": TemplateDownload}
		if at.BaseReady {
			out["base"] = TemplateReady
		}
		for _, a := range at.Agents {
			out[a.Agent] = a.State
		}
		return out
	}
	got := state()
	if len(got) != len(officialtemplates.All())+2 || got["claude"] != TemplateBuild || got["shell"] != TemplateDownload || got["base"] != TemplateDownload {
		t.Errorf("states of a new host %v", got)
	}
	e.addTemplate(officialtemplates.DefaultBaseImage())
	e.addTemplate(officialRef(t, "claude-code"))
	e.srv.Lock()
	e.srv.Settings.Agents = &map[string]string{
		"codex":  "registry.example.com/me/codex:1",
		"gemini": "sandpit.invalid/gemini:0123456789ab",
		"kiro":   "alpine",
	}
	e.srv.Unlock()
	e.addTemplate("docker.io/library/alpine:latest")
	want := map[string]TemplateState{
		"base": TemplateReady, "shell": TemplateReady, "claude": TemplateReady, "codex": TemplateDownload,
		"gemini": TemplateUnavailable, "kiro": TemplateReady, "copilot": TemplateBuild,
	}
	got = state()
	for k, v := range want {
		if got[k] != v {
			t.Errorf("state of %s: %s, want %s", k, got[k], v)
		}
	}
}

// The template of an agent file comes from the daemon: the app does not read
// the file.
func TestAgentFileTemplates(t *testing.T) {
	e := newJobEnv(t)
	e.srv.AddAgentFile("version: 1\nname: mine\nimage: registry.example.com/me/mine:1\ncommand: [mine]\n")
	e.srv.AddAgentFile("version: 1\nname: claude\nimage: registry.example.com/me/claude:1\n")
	e.srv.AddAgentFile("version: 1\nname: acme\nextends: codex\n")
	bad := "broken.yaml:3:1: unknown key"
	e.srv.SetAgentInfo(api.AgentInfo{Name: "broken", Source: api.AgentSourceUser, Error: &bad})
	at, err := e.set.Template.Agents(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]AgentTemplate{}
	for _, a := range at.Agents {
		if _, ok := got[a.Agent]; ok {
			t.Errorf("the agent %s is there two times", a.Agent)
		}
		got[a.Agent] = a
	}
	for _, want := range []AgentTemplate{
		{Agent: "mine", Ref: "registry.example.com/me/mine:1", State: TemplateDownload},
		{Agent: "claude", Ref: "registry.example.com/me/claude:1", State: TemplateDownload},
		{Agent: "acme", Ref: officialRef(t, "codex"), Official: "codex", State: TemplateBuild},
	} {
		if got[want.Agent] != want {
			t.Errorf("%s: %+v, want %+v", want.Agent, got[want.Agent], want)
		}
	}
	if a, ok := got["broken"]; ok {
		t.Errorf("an agent file that is not valid has the template %+v", a)
	}

	// The job builds the official template that the agent file needs.
	j := e.create(api.SandboxCreate{Agent: "acme"})
	if j.Official != "codex" || !slices.Contains(j.Phases, PhaseBuild) {
		t.Errorf("job %+v, want a build of codex", j)
	}
	e.set.Job.Cancel(t.Context(), j.ID)
	e.end(j.ID)
	// It does not build one for an agent file with an image.
	j = e.create(api.SandboxCreate{Agent: "mine"})
	if j.Official != "" || slices.Contains(j.Phases, PhaseBuild) || j.Template != "registry.example.com/me/mine:1" {
		t.Errorf("job %+v, want no build", j)
	}
	e.end(j.ID)
}
