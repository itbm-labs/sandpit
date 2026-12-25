package services

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// jobEnv is an env with a daemon that creates sandboxes and makes official
// agent templates by the real rules.
type jobEnv struct {
	*env
	t *testing.T
}

func newJobEnv(t *testing.T) *jobEnv {
	e := &jobEnv{env: newEnv(t), t: t}
	e.srv.Lock()
	e.srv.StrictCreate = true
	e.srv.OpPolls = 3
	e.srv.Unlock()
	e.cli.start = func(args []string, _ func(string)) (Process, error) {
		t.Errorf("a job started the CLI: %q", args)
		return newFakeProcess(), nil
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

func claudeRequest(t *testing.T) api.SandboxCreate {
	folder := t.TempDir()
	mode := api.Direct
	return api.SandboxCreate{Agent: "claude", Workspace: &folder, Mode: &mode, Start: ptr(true)}
}

// The first sandbox of an agent: the daemon downloads the base image, makes
// the official agent template and makes the sandbox, in one operation. The job
// shows these parts.
func TestJobFirstSandbox(t *testing.T) {
	e := newJobEnv(t)
	ref := officialRef(t, "claude-code")
	req := claudeRequest(t)
	j := e.create(req)
	want := []JobPhase{PhaseDownload, PhaseBuild, PhaseCreate}
	if !slices.Equal(j.Phases, want) || j.Phase != PhaseDownload {
		t.Fatalf("phases %v, phase %s", j.Phases, j.Phase)
	}
	if j.State != JobRunning || j.Kind != JobSandbox || j.Agent != "claude" || j.Folder != *req.Workspace || j.Official != "claude-code" ||
		j.Template != ref || !j.Started || j.Sandbox != "" {
		t.Errorf("job %+v", j)
	}
	end := e.end(j.ID)
	if end.State != JobSucceeded || end.Sandbox == "" || end.Name == "" || end.Reused || end.Error != nil {
		t.Errorf("the ended job %+v", end)
	}
	if n := len(e.srv.RequestsTo("POST", "/v1/sandboxes")); n != 1 {
		t.Errorf("%d creates", n)
	}
	if got := e.templates(); !slices.Equal(got, []string{ref}) {
		t.Errorf("templates %q", got)
	}
	if got := e.phases(j.ID); !slices.Equal(got, want[:2]) {
		t.Errorf("the job went through %v, want %v", got, want[:2])
	}
	bytes, layer := int64(0), false
	for _, ev := range e.emitter.jobEvents(j.ID) {
		if ev.TotalBytes > 0 && ev.Phase == PhaseDownload && ev.DoneBytes <= ev.TotalBytes {
			bytes = max(bytes, ev.DoneBytes)
		}
		if ev.TotalBytes > 0 && ev.Detail != "" {
			t.Errorf("the bytes of all layers have the text %q", ev.Detail)
		}
		layer = layer || ev.Phase == PhaseBuild && ev.TotalBytes == 0 && strings.Contains(ev.Detail, "claude-code")
	}
	if bytes == 0 || !layer {
		t.Errorf("%d bytes of the download, the layer of the agent %v", bytes, layer)
	}

	// The second sandbox of the agent needs no build.
	j = e.create(claudeRequest(t))
	if !slices.Equal(j.Phases, []JobPhase{PhaseCreate}) {
		t.Errorf("phases of the second sandbox %v", j.Phases)
	}
	if end := e.end(j.ID); end.State != JobSucceeded {
		t.Errorf("the second sandbox %+v", end)
	}

	// The same form again gives the same job.
	e.polls(100000)
	req = claudeRequest(t)
	if a, b := e.create(req), e.create(req); a.ID != b.ID {
		t.Errorf("the jobs %s and %s for one request", a.ID, b.ID)
	}
}

// The phase of a job comes from the texts and the bytes of the daemon. It
// never goes back.
func TestJobPhases(t *testing.T) {
	bytes := &api.Download{DoneBytes: 1, TotalBytes: 2}
	type step struct {
		text   string
		load   *api.Download
		phase  JobPhase
		detail string
	}
	all := []JobPhase{PhaseDownload, PhaseBuild, PhaseCreate}
	for _, tc := range []struct {
		name     string
		official string
		phases   []JobPhase
		steps    []step
		end      []JobPhase
	}{
		{"first sandbox", "claude-code", all, []step{
			{"making the template of the agent claude", nil, PhaseDownload, "making the template of the agent claude"},
			{"looking for the base image registry.example.com/base:1", nil, PhaseDownload, "looking for the base image registry.example.com/base:1"},
			{"downloading the base image: 1 B of 2 B (50%); downloading Claude Code (2 B)", bytes, PhaseDownload, "downloading Claude Code (2 B)"},
			{"downloading Claude Code (2 B)", nil, PhaseBuild, "downloading Claude Code (2 B)"},
			{"downloading the base image: 2 B of 2 B (100%)", bytes, PhaseBuild, ""},
			{"unpacking 3 layers", nil, PhaseBuild, "unpacking 3 layers"},
			{"starting the guest", nil, PhaseCreate, "starting the guest"},
			{"downloading a file", nil, PhaseCreate, "downloading a file"},
		}, all},
		{"image of the user", "", []JobPhase{PhaseDownload, PhaseCreate}, []step{
			{"pulling registry.example.com/me/codex:1", nil, PhaseDownload, "pulling registry.example.com/me/codex:1"},
			{"downloading layer 1/2 (2 B)", bytes, PhaseDownload, ""},
			{"creating the sandbox", nil, PhaseCreate, "creating the sandbox"},
		}, []JobPhase{PhaseDownload, PhaseCreate}},
		{"a newer base image", "claude-code", []JobPhase{PhaseBuild}, []step{
			{"downloading the base image: 1 B of 2 B (50%)", bytes, PhaseDownload, ""},
			{"building the disk (3 layers, 2 B)", nil, PhaseBuild, "building the disk (3 layers, 2 B)"},
		}, []JobPhase{PhaseDownload, PhaseBuild}},
	} {
		e := newJobEnv(t)
		s := e.set.Job.jobs
		j := &job{info: Job{ID: "job-1", State: JobRunning, Official: tc.official, Phases: slices.Clone(tc.phases), Phase: tc.phases[0]}}
		for _, st := range tc.steps {
			s.showOperation(j, &api.Operation{Progress: &st.text, Download: st.load})
			if j.info.Phase != st.phase || j.info.Detail != st.detail {
				t.Errorf("%s: %q gives the phase %s and the text %q, want %s and %q", tc.name, st.text, j.info.Phase, j.info.Detail, st.phase, st.detail)
			}
		}
		if !slices.Equal(j.info.Phases, tc.end) {
			t.Errorf("%s: phases %v, want %v", tc.name, j.info.Phases, tc.end)
		}
	}
}

// A daemon of an earlier version makes no official agent template. The error
// tells what to do.
func TestJobOldDaemon(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	e.srv.Lock()
	e.srv.Info.Features = nil
	e.srv.Unlock()
	if _, err := e.set.Job.CreateSandbox(ctx, claudeRequest(t), NetworkDefault); errCode(err) != CodeNotImplemented || !strings.Contains(AsError(err).Hint, "Restart the daemon") {
		t.Errorf("a create with an old daemon = %v", err)
	}
	// A template that the host has needs nothing from the daemon.
	e.addTemplate(officialRef(t, "claude-code"))
	if end := e.end(e.create(claudeRequest(t)).ID); end.State != JobSucceeded {
		t.Errorf("job %+v", end)
	}
}

// The user accepts a folder with private data in a native dialog. The front
// end cannot accept it.
func TestJobSensitiveFolder(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	e.addTemplate(officialRef(t, "claude-code"))
	req := claudeRequest(t)
	req.AllowSensitiveFolders = ptr(true)
	e.srv.Lock()
	e.srv.SensitiveFolders = map[string]string{*req.Workspace: "the workspace is your home folder"}
	e.srv.Unlock()
	if _, err := e.set.Job.CreateSandbox(ctx, req, NetworkDefault); errCode(err) != CodeForbidden || AsError(err).Hint != sensitiveHint {
		t.Errorf("a create after the answer no = %v", err)
	}
	if n := e.dialogs.confirms(); n != 1 || e.sandboxes() != 0 || len(e.set.Job.List(ctx)) != 0 {
		t.Errorf("%d dialogs, %d sandboxes, jobs %+v", n, e.sandboxes(), e.set.Job.List(ctx))
	}
	e.dialogs.answer = true
	if end := e.end(e.create(req).ID); end.State != JobSucceeded || e.dialogs.confirms() != 2 {
		t.Errorf("job %+v after %d dialogs", end, e.dialogs.confirms())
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

// A request that cannot work fails before a job starts.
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
	// The template name of another version: the daemon cannot make it.
	third := claudeRequest(t)
	third.Template = ptr("sandpit.invalid/claude-code:0123456789ab")
	if _, err := e.set.Job.CreateSandbox(ctx, third, NetworkDefault); errCode(err) != CodeNotFound {
		t.Errorf("an old official template = %v", err)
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
			e.polls(100000)
			j := e.create(claudeRequest(t))
			waitFor(t, "the sandbox in the phase", func() bool {
				s := e.job(j.ID)
				return s.Phase == phase && s.Sandbox != "" && (phase != PhaseDownload || s.TotalBytes > 0)
			})
			if err := e.set.Job.Cancel(ctx, j.ID); err != nil {
				t.Fatal(err)
			}
			// The remove of the sandbox ends.
			e.polls(1)
			end := e.end(j.ID)
			if end.State != JobCancelled || end.Error != nil {
				t.Errorf("the cancelled job %+v, error %v", end, end.Error)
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

// A build that fails gives the error of the daemon, and Retry starts the job
// again.
func TestJobBuildFailsAndRetry(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	e.addTemplate(officialtemplates.DefaultBaseImage())
	e.polls(100000)
	fail := &api.Error{Code: "unavailable", Message: "cannot download Claude Code: no connection", Hint: ptr("Check the network connection.")}
	e.srv.Lock()
	e.srv.FailCreate = fail
	e.srv.Unlock()
	j := e.create(claudeRequest(t))
	waitFor(t, "the build", func() bool { return e.job(j.ID).Phase == PhaseBuild && e.job(j.ID).Detail != "" })
	if _, err := e.set.Job.Retry(ctx, j.ID); errCode(err) != CodeConflict {
		t.Errorf("Retry of a job that runs = %v", err)
	}
	if err := e.set.Job.Dismiss(ctx, j.ID); errCode(err) != CodeConflict {
		t.Errorf("Dismiss of a job that runs = %v", err)
	}
	e.polls(0)
	end := e.end(j.ID)
	if end.State != JobFailed || end.Error == nil || end.Phase != PhaseBuild || end.Error.Message != fail.Message || end.Error.Hint != *fail.Hint {
		t.Fatalf("the failed job %+v, error %+v", end, end.Error)
	}
	e.srv.Lock()
	e.srv.FailCreate = nil
	e.srv.Unlock()
	next, err := e.set.Job.Retry(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if list := e.set.Job.List(ctx); len(list) != 1 || list[0].ID != next.ID {
		t.Errorf("jobs %+v, want only %s", list, next.ID)
	}
	if !slices.Equal(next.Phases, []JobPhase{PhaseBuild, PhaseCreate}) {
		t.Errorf("phases of the second try %v", next.Phases)
	}
	if end := e.end(next.ID); end.State != JobSucceeded || end.Reused {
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

// Two jobs that need one template: the daemon makes it for both, and each job
// makes its own sandbox.
func TestJobSharedBuild(t *testing.T) {
	e := newJobEnv(t)
	e.addTemplate(officialtemplates.DefaultBaseImage())
	e.polls(100000)
	a, b := e.create(claudeRequest(t)), e.create(claudeRequest(t))
	for _, j := range []*Job{a, b} {
		waitFor(t, "the build in both jobs", func() bool { return e.job(j.ID).Phase == PhaseBuild })
	}
	e.polls(0)
	if x, y := e.end(a.ID), e.end(b.ID); x.State != JobSucceeded || y.State != JobSucceeded || x.Sandbox == y.Sandbox {
		t.Errorf("the jobs %+v and %+v", x, y)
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
	e.polls(100000)
	j, err := e.set.Job.BuildTemplate(ctx, "codex")
	if err != nil {
		t.Fatal(err)
	}
	if again, err := e.set.Job.BuildTemplate(ctx, "codex"); err != nil || again.ID != j.ID {
		t.Errorf("a second build = %+v, %v", again, err)
	}
	waitFor(t, "the bytes of the base image", func() bool { return e.job(j.ID).TotalBytes > 0 })
	e.polls(0)
	end := e.end(j.ID)
	if end.State != JobSucceeded || end.Kind != JobBuild || end.Template != officialRef(t, "codex") || !slices.Equal(end.Phases, []JobPhase{PhaseDownload, PhaseBuild}) {
		t.Errorf("job %+v", end)
	}
	var sent api.TemplatePull
	lastBody(t, e.srv, "POST", "/v1/templates/pull", &sent)
	if str(sent.Agent) != "codex" || !slices.Contains(e.templates(), officialRef(t, "codex")) {
		t.Errorf("the request %+v, templates %q", sent, e.templates())
	}
	// The daemon used another base image, and tells it.
	e.srv.Lock()
	e.srv.PullWarnings = []string{"the registry does not have the base image slim, so this is the image full"}
	e.srv.Unlock()
	if j, err = e.set.Job.BuildTemplate(ctx, "codex"); err != nil {
		t.Fatal(err)
	}
	if end := e.end(j.ID); end.State != JobSucceeded || end.Note != "The registry does not have the base image slim, so this is the image full." {
		t.Errorf("job %+v", end)
	}
	e.srv.Lock()
	e.srv.PullWarnings = nil
	e.srv.FailPull = &api.Error{Code: "unavailable", Message: "no connection", Hint: ptr("Try again.")}
	e.srv.Unlock()
	if j, err = e.set.Job.BuildTemplate(ctx, "codex"); err != nil {
		t.Fatal(err)
	}
	if end := e.end(j.ID); end.State != JobFailed || end.Error == nil || end.Error.Message != "no connection" || end.Error.Hint != "Try again." {
		t.Errorf("the failed job %+v, error %+v", end, end.Error)
	}
	e.srv.Lock()
	e.srv.FailPull = nil
	e.srv.Unlock()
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

	// A display needs the full base template, also for an agent file.
	h, err := loadHostTemplates(t.Context(), e.set.Template.d)
	if err != nil {
		t.Fatal(err)
	}
	full, _ := officialtemplates.LookupBase(officialtemplates.BaseFull)
	if n := h.need("acme", "", true); n.official != "codex" || n.base != full.Ref {
		t.Errorf("the template with a display: %+v", n)
	}

	// The daemon builds the official template that the agent file needs.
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

// The template that a create needs, by the rules of the daemon: the version
// of the agent, the base template and the display select it.
func TestTemplateNeed(t *testing.T) {
	std := officialtemplates.DefaultBaseImage()
	refOf := func(name string) string {
		b, ok := officialtemplates.LookupBase(name)
		if !ok {
			t.Fatalf("no base template %s", name)
		}
		return b.Ref
	}
	full, slim := refOf("full"), refOf("slim")
	on := func(base string) string {
		ref, err := officialtemplates.RefFor("claude-code", base)
		if err != nil {
			t.Fatal(err)
		}
		return ref
	}
	newest := []api.AgentInfo{{Name: "claude", VersionSetting: ptr("latest"), Version: ptr("2.2.0"), Template: ptr("sandpit.invalid/claude-code:newest"),
		TemplateReady: true, TemplateBases: &[]string{"full"}}}
	pinned := []api.AgentInfo{{Name: "claude", VersionSetting: ptr(versionPinned)}}
	for _, tc := range []struct {
		name, request, setting string
		display                bool
		agents                 []api.AgentInfo
		have                   []string
		want                   templateNeed
	}{
		{"nothing there", "", "", false, pinned, nil, templateNeed{on(std), TemplateBuild, std, "claude-code"}},
		{"an old daemon does not tell the agents", "", "", false, nil, []string{on(std)}, templateNeed{on(std), TemplateReady, std, "claude-code"}},
		{"a base template in the request", "slim", "", false, pinned, []string{on(std)}, templateNeed{on(slim), TemplateBuild, slim, "claude-code"}},
		{"a base template in the settings", "", "slim", false, pinned, []string{on(slim)}, templateNeed{on(slim), TemplateReady, slim, "claude-code"}},
		{"a display needs the full base template", "", "slim", true, pinned, []string{on(slim)}, templateNeed{on(full), TemplateBuild, full, "claude-code"}},
		{"a version that the host has", "", "", false, newest, nil, templateNeed{"sandpit.invalid/claude-code:newest", TemplateReady, std, "claude-code"}},
		{"a version on another base template", "slim", "", false, newest, nil, templateNeed{"", TemplateBuild, slim, "claude-code"}},
		{"a version on a base template that the host has", "full", "", false, newest, nil, templateNeed{"", TemplateReady, full, "claude-code"}},
		{"an image of the user", "alpine", "", true, pinned, nil, templateNeed{"alpine", TemplateDownload, std, ""}},
	} {
		ds := &api.DaemonSettings{}
		if tc.setting != "" {
			ds.Agents = &map[string]string{"claude": tc.setting}
		}
		var list []api.Template
		for _, ref := range tc.have {
			list = append(list, api.Template{Ref: ref})
		}
		if got := newHostTemplates(ds, list, tc.agents).need("claude", tc.request, tc.display); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}
