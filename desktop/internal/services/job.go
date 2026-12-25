package services

import (
	"cmp"
	"context"
	"errors"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/templates/imageref"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// EventJob carries the state of a job of the app (Job) when it changes.
const EventJob = "sandpit:job"

// Limits and times of the jobs.
const (
	// MaxJobs is the most jobs that run at the same time.
	MaxJobs = 8
	// maxFinishedJobs is the number of finished jobs that the app keeps.
	maxFinishedJobs = 20
	// maxJobDetail is the longest progress text of a job in bytes.
	maxJobDetail = 256
	// jobPoll is the time between two looks at the daemon operation or at
	// the build of a job.
	jobPoll = 500 * time.Millisecond
	// jobCall is the longest time of one call of a job that must also run
	// when the user cancelled the job.
	jobCall = 30 * time.Second
	// jobStop is the longest time that a cancelled job waits until the
	// build or the sandbox is gone.
	jobStop = 2 * time.Minute
	// maxPollFails is the most polls in a row that can fail because the
	// daemon does not answer, for example while it starts again.
	maxPollFails = 20
	// jobsEnd is the longest time that the end of the app waits for the
	// jobs. A job that has just made a sandbox adds its network rule in
	// this time.
	jobsEnd = 5 * time.Second
)

// JobKind tells what a job makes.
type JobKind string

// The kinds of the jobs.
const (
	// JobSandbox makes a sandbox, and first the template that it needs.
	JobSandbox JobKind = "sandbox"
	// JobBuild builds an official agent template, and first downloads the
	// base image.
	JobBuild JobKind = "build"
	// JobPull downloads a template.
	JobPull JobKind = "pull"
)

// JobPhase is a part of the work of a job.
type JobPhase string

// The phases of the jobs, in their order.
const (
	// PhaseDownload downloads the base image or the template.
	PhaseDownload JobPhase = "download"
	// PhaseBuild builds the official agent template.
	PhaseBuild JobPhase = "build"
	// PhaseCreate makes and starts the sandbox.
	PhaseCreate JobPhase = "create"
)

// JobState is the state of a job.
type JobState string

// The states of a job.
const (
	JobRunning   JobState = "running"
	JobSucceeded JobState = "succeeded"
	JobFailed    JobState = "failed"
	JobCancelled JobState = "cancelled"
)

// NetworkAccess tells which hosts a new sandbox can reach.
type NetworkAccess string

// The network access of a new sandbox.
const (
	// NetworkDefault: the network policy decides, as for all sandboxes.
	NetworkDefault NetworkAccess = ""
	// NetworkAllowAll adds a rule that allows all public hosts for this
	// sandbox.
	NetworkAllowAll NetworkAccess = "allow-all"
	// NetworkDenyAll adds a rule that denies all hosts for this sandbox.
	NetworkDenyAll NetworkAccess = "deny-all"
)

// allHosts is the host pattern of the rules of NetworkAccess.
const allHosts = "**"

// rule returns the network rule for the sandbox name.
func (n NetworkAccess) rule(name string) api.PolicyRuleCreate {
	d := api.RuleDecisionAllow
	if n == NetworkDenyAll {
		d = api.RuleDecisionDeny
	}
	return api.PolicyRuleCreate{Decision: d, Kind: api.Network, Hosts: []string{allHosts}, Sandbox: &name}
}

// Job is the state of a job of the app. The texts come from the daemon, a
// registry and a builder sandbox: show them only as text.
type Job struct {
	ID   string  `json:"id"`
	Kind JobKind `json:"kind"`
	// Rev grows with each change of any job. A reader that gets a job from
	// JobService.List and from an event keeps the one with the larger Rev.
	Rev   int64    `json:"rev"`
	State JobState `json:"state"`
	// Phases are the phases of the job in their order. Phase is the one
	// that runs now, or the one in which the job ended.
	Phases []JobPhase `json:"phases"`
	Phase  JobPhase   `json:"phase"`
	// Detail is the last progress text of the daemon or of the build.
	Detail string `json:"detail,omitempty"`
	// DoneBytes and TotalBytes tell how far a download is. TotalBytes is 0
	// when the daemon does not tell it: at the start and the end of the
	// phase, and always with a daemon of an old version.
	DoneBytes  int64 `json:"done_bytes"`
	TotalBytes int64 `json:"total_bytes"`
	// Step and Steps are the step of the build that runs, and the number of
	// the steps. They are 0 when the build did not tell them.
	Step  int `json:"step"`
	Steps int `json:"steps"`
	// Agent, Folder and Mode are values of the create request.
	Agent  string `json:"agent,omitempty"`
	Folder string `json:"folder,omitempty"`
	Mode   string `json:"mode,omitempty"`
	// Name is the name of the sandbox: the name of the request, or the name
	// that the daemon gave. It is empty before the daemon knows it.
	Name string `json:"name,omitempty"`
	// Template is the reference of the template that the job makes or uses.
	// Official is the name of its official agent template, or empty.
	Template string `json:"template,omitempty"`
	Official string `json:"official,omitempty"`
	// Build is the ID of the build for TemplateService.BuildLog, or empty.
	Build string `json:"build,omitempty"`
	// Sandbox is the ID of the sandbox when the daemon has it.
	Sandbox string `json:"sandbox,omitempty"`
	// Started tells that the sandbox of the request runs at the end.
	Started bool `json:"started"`
	// Reused tells that the daemon had a sandbox for this agent and folder
	// already, so the job made no new one.
	Reused bool `json:"reused"`
	// Cancelling tells that the user cancelled the job, and that the job
	// removes what it made.
	Cancelling bool `json:"cancelling"`
	// Note is a text for the user about the end of the job, for example
	// that the daemon continues a download.
	Note string `json:"note,omitempty"`
	// Error tells why the job failed.
	Error      *Error     `json:"error,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// done tells if the job ended.
func (j Job) done() bool { return j.State != JobRunning }

// The causes of the end of the context of a job.
var (
	errJobCancelled = errors.New("the job was cancelled")
	errAppEnds      = errors.New("the app ends")
)

// JobService runs the long jobs of the app: it makes sandboxes with the
// template that they need, builds official agent templates and downloads
// templates. A job runs in the app, not in a page, so it goes on when the
// user opens another screen or when the page loads again. Each change of a
// job goes to the front end as the event EventJob.
//
// The daemon does not build templates, so the job does what "sandpit run"
// does: it downloads the base image, builds the official agent template
// with the CLI, and makes the sandbox.
type JobService struct {
	d    *Deps
	jobs *jobs
}

// CreateSandbox starts a job that makes a sandbox. It returns when the
// daemon accepted the request, or when only the official agent template is
// missing. Every other problem of the request, for example a folder that
// does not exist, is an error here, so that the user can correct the
// request before a long download.
//
// A host path of the request can start with "~", for the home folder.
//
// network is NetworkDefault, or gives the new sandbox a network rule of its
// own before its first start. A create of a sandbox that exists already does
// not change its rules.
//
// When a job with the same request runs, CreateSandbox returns that job.
func (s *JobService) CreateSandbox(ctx context.Context, req api.SandboxCreate, network NetworkAccess) (*Job, error) {
	return s.jobs.createSandbox(ctx, req, network)
}

// BuildTemplate starts a job that builds the official agent template name,
// for example claude-code.
func (s *JobService) BuildTemplate(ctx context.Context, name string) (*Job, error) {
	return s.jobs.buildTemplate(ctx, name)
}

// PullTemplate starts a job that downloads a template.
func (s *JobService) PullTemplate(ctx context.Context, ref string) (*Job, error) {
	return s.jobs.pullTemplate(ctx, ref)
}

// List returns the jobs that run and the last finished jobs, in the order
// of their start.
func (s *JobService) List(context.Context) []Job { return s.jobs.list() }

// Cancel cancels a job. The job then stops the download or the build, or
// removes the new sandbox, and ends in the state cancelled. It never
// removes a sandbox that the daemon had before the job. Cancel of a
// finished job does nothing.
func (s *JobService) Cancel(_ context.Context, id string) error { return s.jobs.cancel(id) }

// Retry starts a job again that failed or was cancelled. It returns the new
// job, and drops the old one.
func (s *JobService) Retry(ctx context.Context, id string) (*Job, error) {
	return s.jobs.retry(ctx, id)
}

// Dismiss drops a finished job.
func (s *JobService) Dismiss(_ context.Context, id string) error { return s.jobs.dismiss(id) }

// ServiceShutdown stops the jobs when the app stops. An operation of the
// daemon goes on, as when the page closes. A sandbox that a job has just
// made gets its network rule first, because it stays. Wails calls it; it is
// not a bound method.
func (s *JobService) ServiceShutdown() error {
	s.jobs.stopAll()
	return nil
}

// jobs runs the jobs.
type jobs struct {
	d      *Deps
	builds *builds
	poll   time.Duration
	// life ends when the app ends.
	life context.Context
	end  context.CancelFunc
	// wg counts the jobs that start or run. begin adds to it under mu, and
	// only before ended.
	wg sync.WaitGroup

	mu    sync.Mutex
	ended bool
	m     map[string]*job
	// starting holds the places of the jobs whose first call to the daemon
	// runs now.
	starting map[*place]bool
	seq      int
	rev      int64
	// making holds the templates that a job makes now, by reference. The
	// channel closes when the job stops to make it.
	making map[string]chan struct{}
	// seen holds the IDs of the sandboxes that a create of this app run
	// gave.
	seen map[string]bool
}

// job is one job. jobs.mu guards info and sent.
type job struct {
	info Job
	sent Job
	key  jobKey
	ctx  context.Context
	stop context.CancelCauseFunc
}

// jobKey names the work of a job.
type jobKey struct {
	kind JobKind
	// official is the official agent template of a JobBuild.
	official string
	// request and network are the values of a JobSandbox.
	request api.SandboxCreate
	network NetworkAccess
}

// same tells if two jobs do the same work. A second click on Create, or the
// same form again, must not start a second build. The user can start a
// download again.
func (k jobKey) same(o jobKey) bool {
	return k.kind != JobPull && reflect.DeepEqual(k, o)
}

// place is the place of a job that starts. job or err is set when ready
// closes.
type place struct {
	key   jobKey
	ready chan struct{}
	job   Job
	err   error
}

func newJobs(d *Deps, b *builds) *jobs {
	s := &jobs{
		d: d, builds: b, poll: jobPoll, m: map[string]*job{}, starting: map[*place]bool{},
		making: map[string]chan struct{}{}, seen: map[string]bool{},
	}
	s.life, s.end = context.WithCancel(context.Background())
	return s
}

// begin starts a job. It first takes a place for the job, and only then
// calls prepare. prepare makes the first call to the daemon, and returns the
// first state and the work of the job. So a job over the limit changes
// nothing in the daemon.
//
// When a job for the same work starts or runs, begin returns that job.
func (s *jobs) begin(ctx context.Context, key jobKey, prepare func() (Job, func(*job) error, error)) (*Job, error) {
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return nil, errorf(CodeConflict, "the app ends")
	}
	running := len(s.starting)
	for _, x := range s.m {
		if x.info.done() {
			continue
		}
		if !x.info.Cancelling && key.same(x.key) {
			c := cloneJob(x.info)
			s.mu.Unlock()
			return &c, nil
		}
		running++
	}
	for p := range s.starting {
		if key.same(p.key) {
			s.mu.Unlock()
			return p.wait(ctx)
		}
	}
	if running >= MaxJobs {
		s.mu.Unlock()
		return nil, &Error{Code: CodeConflict, Message: strconv.Itoa(MaxJobs) + " jobs run already", Hint: "Wait until a job ends, or cancel one."}
	}
	p := &place{key: key, ready: make(chan struct{})}
	s.starting[p] = true
	s.wg.Add(1)
	s.mu.Unlock()

	info, run, err := prepare()

	s.mu.Lock()
	delete(s.starting, p)
	defer close(p.ready)
	if err != nil {
		p.err = err
		s.mu.Unlock()
		s.wg.Done()
		return nil, err
	}
	s.seq++
	info.ID = "job-" + strconv.Itoa(s.seq)
	info.Kind = key.kind
	info.State = JobRunning
	info.StartedAt = time.Now().UTC()
	if len(info.Phases) > 0 {
		info.Phase = info.Phases[0]
	}
	j := &job{info: info, key: key}
	j.ctx, j.stop = context.WithCancelCause(context.Background())
	if s.ended {
		j.stop(errAppEnds)
	}
	s.m[info.ID] = j
	p.job = s.emitLocked(j)
	s.mu.Unlock()
	go func() {
		defer s.wg.Done()
		s.finish(j, run(j))
	}()
	first := cloneJob(p.job)
	return &first, nil
}

// wait returns the job of the place when it started.
func (p *place) wait(ctx context.Context) (*Job, error) {
	select {
	case <-p.ready:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if p.err != nil {
		return nil, p.err
	}
	c := cloneJob(p.job)
	return &c, nil
}

// update changes a job and sends it when it changed.
func (s *jobs) update(j *job, f func(*Job)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if j.info.done() {
		return
	}
	f(&j.info)
	if !reflect.DeepEqual(j.info, j.sent) {
		s.emitLocked(j)
	}
}

// emitLocked sends the event of a job, and returns a copy of the job. The
// events have the order of the changes, because the caller holds s.mu.
func (s *jobs) emitLocked(j *job) Job {
	s.rev++
	j.info.Rev = s.rev
	j.sent = j.info
	c := cloneJob(j.info)
	s.d.Emitter.Emit(EventJob, c)
	return c
}

func cloneJob(j Job) Job {
	j.Phases = slices.Clone(j.Phases)
	if j.Error != nil {
		e := *j.Error
		j.Error = &e
	}
	if j.FinishedAt != nil {
		t := *j.FinishedAt
		j.FinishedAt = &t
	}
	return j
}

// finish ends a job. An error after a cancel gives the state cancelled,
// unless the job tells that the clean-up failed (cleanupError).
func (s *jobs) finish(j *job, err error) {
	var cleanup *cleanupError
	cause := context.Cause(j.ctx)
	s.update(j, func(i *Job) {
		now := time.Now().UTC()
		i.FinishedAt = &now
		i.Cancelling = false
		i.DoneBytes, i.TotalBytes = 0, 0
		switch {
		case err == nil:
			i.State = JobSucceeded
		case errors.As(err, &cleanup):
			i.State = JobFailed
			i.Error = AsError(cleanup.err)
			i.Error.Message = cleanText("cannot remove the sandbox after the cancel: "+i.Error.Message, maxErrorText)
		case errors.Is(cause, errJobCancelled), errors.Is(cause, errAppEnds), errors.Is(err, errJobCancelled):
			i.State = JobCancelled
		default:
			i.State = JobFailed
			i.Error = AsError(err)
		}
	})
	j.stop(nil)
	s.mu.Lock()
	s.prune()
	s.mu.Unlock()
}

// cleanupError is the error of the clean-up of a cancelled job.
type cleanupError struct{ err error }

func (e *cleanupError) Error() string { return e.err.Error() }
func (e *cleanupError) Unwrap() error { return e.err }

// prune drops the oldest finished jobs over maxFinishedJobs. The caller
// holds s.mu.
func (s *jobs) prune() {
	var ended []*job
	for _, x := range s.m {
		if x.info.done() {
			ended = append(ended, x)
		}
	}
	if len(ended) <= maxFinishedJobs {
		return
	}
	sort.Slice(ended, func(a, b int) bool { return ended[a].info.Rev < ended[b].info.Rev })
	for _, x := range ended[:len(ended)-maxFinishedJobs] {
		delete(s.m, x.info.ID)
	}
}

func (s *jobs) list() []Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Job, 0, len(s.m))
	for _, x := range s.m {
		out = append(out, cloneJob(x.info))
	}
	sort.Slice(out, func(a, b int) bool { return out[a].StartedAt.Before(out[b].StartedAt) })
	return out
}

// find returns a job. The caller holds s.mu.
func (s *jobs) find(id string) (*job, error) {
	j, ok := s.m[id]
	if !ok {
		return nil, errorf(CodeNotFound, "no job %s", quoteText(id))
	}
	return j, nil
}

func (s *jobs) cancel(id string) error {
	s.mu.Lock()
	j, err := s.find(id)
	if err != nil || j.info.done() || j.info.Cancelling {
		s.mu.Unlock()
		return err
	}
	j.info.Cancelling = true
	s.emitLocked(j)
	s.mu.Unlock()
	j.stop(errJobCancelled)
	return nil
}

func (s *jobs) dismiss(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, err := s.find(id)
	if err != nil {
		// Another window can have dropped it.
		return nil
	}
	if !j.info.done() {
		return &Error{Code: CodeConflict, Message: "the job runs", Hint: "Cancel the job first."}
	}
	delete(s.m, id)
	return nil
}

func (s *jobs) retry(ctx context.Context, id string) (*Job, error) {
	s.mu.Lock()
	j, err := s.find(id)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	info, key := j.info, j.key
	s.mu.Unlock()
	if info.State != JobFailed && info.State != JobCancelled {
		return nil, errorf(CodeConflict, "the job did not fail")
	}
	var next *Job
	switch info.Kind {
	case JobSandbox:
		next, err = s.createSandbox(ctx, key.request, key.network)
	case JobBuild:
		next, err = s.buildTemplate(ctx, info.Official)
	default:
		next, err = s.pullTemplate(ctx, info.Template)
	}
	if err != nil {
		return nil, err
	}
	_ = s.dismiss(id)
	return next, nil
}

// stopAll stops the jobs, and waits at most jobsEnd until they end.
func (s *jobs) stopAll() {
	s.mu.Lock()
	s.ended = true
	for _, j := range s.m {
		if !j.info.done() {
			j.stop(errAppEnds)
		}
	}
	s.mu.Unlock()
	s.end()
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(jobsEnd):
	}
}

// callContext returns the context of a call that changes something in the
// daemon. A cancel of the job, or the end of the page that asked for it, does
// not stop the call: the job must know what the daemon made.
func callContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), jobCall)
}

// checkCreate checks the values of a create request that go into a job. The
// daemon checks the request again.
func checkCreate(req api.SandboxCreate, network NetworkAccess) error {
	if req.Agent == "" || len(req.Agent) > 128 || hasControl(req.Agent) {
		return invalidf("select an agent")
	}
	if p := str(req.Workspace); len(p) > 4096 || hasControl(p) {
		return invalidf("the workspace folder is not valid")
	}
	if n := str(req.Name); len(n) > 256 || hasControl(n) {
		return invalidf("the name of the sandbox is not valid")
	}
	if r := str(req.Template); len(r) > 1024 || hasControl(r) {
		return invalidf("the template reference is not valid")
	}
	switch network {
	case NetworkDefault, NetworkAllowAll, NetworkDenyAll:
		return nil
	}
	return invalidf("the network access must be allow-all, deny-all or empty")
}

func (s *jobs) createSandbox(ctx context.Context, req api.SandboxCreate, network NetworkAccess) (*Job, error) {
	if err := checkCreate(req, network); err != nil {
		return nil, err
	}
	req, err := s.d.expandCreate(req)
	if err != nil {
		return nil, err
	}
	key := jobKey{kind: JobSandbox, request: req, network: network}
	return s.begin(ctx, key, func() (Job, func(*job) error, error) { return s.prepareCreate(ctx, req, network) })
}

// prepareCreate makes the sandbox of a JobSandbox, or finds that its
// official agent template is missing. It returns the job.
func (s *jobs) prepareCreate(ctx context.Context, req api.SandboxCreate, network NetworkAccess) (Job, func(*job) error, error) {
	// The image of a sandbox with kits comes from its workload kit.
	var need templateNeed
	var host *hostTemplates
	if req.Kits == nil || len(*req.Kits) == 0 {
		h, err := loadHostTemplates(ctx, s.d)
		if err != nil {
			return Job{}, nil, err
		}
		host, need = h, h.need(req.Agent, str(req.Template))
		if strings.TrimSpace(str(req.Template)) == "" {
			// An older daemon has no agent files, and does not have the
			// call.
			if ag, err := s.d.Client.Agent(ctx, req.Agent); err == nil && ag.Source == api.AgentSourceUser {
				need = h.needOwn(ag)
			}
		}
	}
	info := Job{
		Agent: cleanText(req.Agent, 128), Folder: cleanText(str(req.Workspace), 4096), Name: cleanText(str(req.Name), 256),
		Template: cleanText(need.ref, 1024), Started: req.Start == nil || *req.Start,
	}
	if req.Mode != nil {
		info.Mode = cleanText(string(*req.Mode), 32)
	}
	if need.build != nil {
		info.Official = need.build.Name
	}
	// The daemon checks the request before it looks for the official agent
	// template. So a create that cannot work fails here, and not after the
	// build.
	made, err := s.makeSandbox(ctx, req, network)
	switch {
	case err == nil:
		if need.state == TemplateDownload && !made.reused {
			info.Phases = append(info.Phases, PhaseDownload)
		}
	case need.state == TemplateBuild && AsError(err).Code == CodeNotFound:
		if !host.has(host.base) {
			info.Phases = append(info.Phases, PhaseDownload)
		}
		info.Phases = append(info.Phases, PhaseBuild)
	default:
		return Job{}, nil, err
	}
	info.Phases = append(info.Phases, PhaseCreate)
	if p := str(req.Workspace); p != "" {
		// The list is only a help for the next sandbox.
		_ = s.d.Recent.Add(p)
	}
	return info, func(j *job) error { return s.runCreate(j, host, need, made) }, nil
}

// beforeRules returns the request that makes the sandbox. A sandbox that
// gets a network rule starts only after the rule is there.
func beforeRules(req api.SandboxCreate, network NetworkAccess) api.SandboxCreate {
	if network != NetworkDefault {
		req.Start = ptr(false)
	}
	return req
}

// madeSandbox is a sandbox that the daemon makes for a job.
type madeSandbox struct {
	id string
	op string
	// reused tells that the sandbox existed before the request. The job
	// never removes such a sandbox and never changes its rules.
	reused bool
}

// makeSandbox sends a create request to the daemon. It does not wait for the
// end of the create.
func (s *jobs) makeSandbox(ctx context.Context, req api.SandboxCreate, network NetworkAccess) (*madeSandbox, error) {
	// A daemon of an old version does not tell if it made the sandbox. The
	// list, directly before the create, then tells it for the sandboxes of
	// all clients, and seen for the other jobs.
	list, err := s.d.Client.ListSandboxes(ctx, nil)
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	ctx, cancel := callContext(ctx)
	defer cancel()
	op, err := s.d.Client.CreateSandbox(ctx, beforeRules(req, network))
	if err != nil {
		return nil, err
	}
	made := &madeSandbox{id: str(op.Target), op: op.Id}
	s.mu.Lock()
	made.reused = s.seen[made.id] || slices.ContainsFunc(list, func(sb api.Sandbox) bool { return sb.Id == made.id })
	s.seen[made.id] = true
	s.mu.Unlock()
	if op.Reused != nil {
		made.reused = *op.Reused
	}
	return made, nil
}

// runCreate runs a JobSandbox. made is the sandbox, or nil when the official
// agent template of need is missing.
func (s *jobs) runCreate(j *job, host *hostTemplates, need templateNeed, made *madeSandbox) error {
	if made == nil {
		if err := s.makeTemplate(j, host.base, need, false); err != nil {
			return err
		}
		s.phase(j, PhaseCreate)
		var err error
		if made, err = s.makeSandbox(j.ctx, j.key.request, j.key.network); err != nil {
			return err
		}
	}
	err := s.finishCreate(j, made)
	if !errors.Is(context.Cause(j.ctx), errJobCancelled) {
		return err
	}
	if made.reused {
		s.update(j, func(i *Job) { i.Note = "Sandpit did not remove the sandbox, because it existed before." })
		return errJobCancelled
	}
	if err := s.removeSandbox(made.id); err != nil {
		return &cleanupError{err}
	}
	return errJobCancelled
}

// finishCreate waits until the sandbox of a job is ready. When the job has a
// network choice, the sandbox gets its rule before the create ends: the
// create can take many minutes, and the sandbox stays when the app ends in
// this time.
func (s *jobs) finishCreate(j *job, made *madeSandbox) error {
	s.update(j, func(i *Job) {
		i.Sandbox = cleanText(made.id, 256)
		i.Reused = made.reused
	})
	name, err := s.sandboxName(j, made.id)
	if err == nil {
		s.update(j, func(i *Job) { i.Name = cleanText(name, 256) })
	}
	switch {
	case j.key.network == NetworkDefault:
	case made.reused:
		s.update(j, func(i *Job) { i.Note = "The sandbox existed before, so Sandpit did not change its network rules." })
	default:
		if err := s.addRule(j, cmp.Or(name, made.id)); err != nil {
			// The user asked for a sandbox with other network access, so
			// this one must not stay.
			if s.removeSandbox(made.id) != nil {
				s.update(j, func(i *Job) { i.Note = "Sandpit did not remove the new sandbox. Remove it in Sandboxes." })
			}
			return err
		}
	}
	end, err := s.follow(j, made.op)
	lost := errors.Is(err, errDaemonStopped)
	if lost {
		end, err = s.afterRestart(j, made)
	}
	if err != nil {
		return err
	}
	wanted := j.key.request.Start == nil || *j.key.request.Start
	if wanted && (lost || j.key.network != NetworkDefault) {
		if end, err = s.startSandbox(j, end, made.id); err != nil {
			return err
		}
	}
	if sb := end.Sandbox; sb != nil {
		s.update(j, func(i *Job) {
			i.Name = cleanText(sb.Name, 256)
			i.Sandbox = cleanText(sb.Id, 256)
		})
	}
	return nil
}

// sandboxName returns the name of a sandbox. The end of the job does not
// stop the call.
func (s *jobs) sandboxName(j *job, id string) (string, error) {
	ctx, cancel := callContext(j.ctx)
	defer cancel()
	sb, err := s.d.Client.GetSandbox(ctx, id)
	if err != nil {
		return "", err
	}
	return sb.Name, nil
}

// addRule adds the network rule of the job to its new sandbox. The end of
// the job does not stop it. The daemon drops the rule when the create fails.
func (s *jobs) addRule(j *job, name string) error {
	ctx, cancel := callContext(j.ctx)
	defer cancel()
	if _, err := s.d.Client.CreatePolicyRule(ctx, j.key.network.rule(name)); err != nil {
		e := AsError(err)
		return &Error{Code: e.Code, Message: "cannot add the network rule of the sandbox: " + e.Message, Hint: e.Hint}
	}
	return nil
}

// startSandbox starts the sandbox of a job after its create. end is the
// ended operation of the create.
func (s *jobs) startSandbox(j *job, end *api.Operation, id string) (*api.Operation, error) {
	op, err := s.d.Client.StartSandbox(j.ctx, id)
	if err == nil {
		op, err = s.follow(j, op.Id)
	}
	if err == nil {
		return op, nil
	}
	lost := errors.Is(err, errDaemonStopped)
	if !lost && AsError(err).Code != CodeConflict {
		return nil, err
	}
	if sb, gerr := s.d.Client.GetSandbox(j.ctx, id); gerr == nil && sb.State == api.SandboxStateRunning {
		// It runs already.
		return end, nil
	}
	if lost {
		return nil, &Error{Code: CodeUnavailable, Message: "the daemon stopped before the sandbox started", Hint: "Start the sandbox in Sandboxes."}
	}
	return nil, err
}

// afterRestart returns the sandbox of a create whose daemon stopped. The new
// daemon ends the create when it can. When it cannot, afterRestart removes
// the sandbox, as the daemon does after a create that fails.
func (s *jobs) afterRestart(j *job, made *madeSandbox) (*api.Operation, error) {
	t := time.NewTicker(s.poll)
	defer t.Stop()
	for fails := 0; ; {
		sb, err := s.d.Client.GetSandbox(j.ctx, made.id)
		switch {
		case j.ctx.Err() != nil:
			return nil, j.ctx.Err()
		case err != nil:
			if AsError(err).Code == CodeNotFound {
				return nil, errDaemonStopped
			}
			if fails++; !daemonAway(err) || fails > maxPollFails {
				return nil, pollError(err)
			}
		case sb.State == api.SandboxStateCreating:
			fails = 0
		case sb.State == api.SandboxStateError && !made.reused:
			if err := s.removeSandbox(made.id); err != nil {
				return nil, &Error{Code: CodeUnavailable, Message: "the daemon stopped before the sandbox was ready", Hint: "Remove the sandbox in Sandboxes, then try again."}
			}
			return nil, errDaemonStopped
		default:
			return &api.Operation{Sandbox: sb}, nil
		}
		select {
		case <-t.C:
		case <-j.ctx.Done():
			return nil, j.ctx.Err()
		}
	}
}

// removeSandbox removes the sandbox of a cancelled create, and waits until
// it is gone. A create that failed already removed its sandbox.
//
// The end of the app does not stop the request, but it ends the wait.
func (s *jobs) removeSandbox(id string) error {
	ctx, cancel := context.WithTimeout(context.Background(), jobCall)
	defer cancel()
	op, err := s.d.Client.RemoveSandbox(ctx, id, true)
	if err == nil {
		ctx, cancel := context.WithTimeout(s.life, jobStop)
		defer cancel()
		_, err = s.d.Client.Wait(ctx, op.Id)
	}
	if err != nil && AsError(err).Code == CodeNotFound {
		return nil
	}
	return err
}

func (s *jobs) buildTemplate(ctx context.Context, name string) (*Job, error) {
	t, ok := officialtemplates.Lookup(name)
	if !ok {
		return nil, invalidf("unknown official template %s", quoteText(name))
	}
	return s.begin(ctx, jobKey{kind: JobBuild, official: t.Name}, func() (Job, func(*job) error, error) {
		h, err := loadHostTemplates(ctx, s.d)
		if err != nil {
			return Job{}, nil, err
		}
		ref, err := t.Ref(h.base)
		if err != nil {
			return Job{}, nil, invalidf("the base image of the settings is not valid: %v", err)
		}
		info := Job{Agent: t.Agent, Template: ref, Official: t.Name}
		if !h.has(h.base) {
			info.Phases = append(info.Phases, PhaseDownload)
		}
		info.Phases = append(info.Phases, PhaseBuild)
		need := templateNeed{ref: ref, state: TemplateBuild, build: &t}
		return info, func(j *job) error { return s.makeTemplate(j, h.base, need, true) }, nil
	})
}

func (s *jobs) pullTemplate(ctx context.Context, ref string) (*Job, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" || len(ref) > 1024 || hasControl(ref) {
		return nil, invalidf("the template reference is not valid")
	}
	return s.begin(ctx, jobKey{kind: JobPull}, func() (Job, func(*job) error, error) {
		ctx, cancel := callContext(ctx)
		defer cancel()
		op, err := s.d.Client.PullTemplate(ctx, ref)
		if err != nil {
			return Job{}, nil, err
		}
		return Job{Template: ref, Phases: []JobPhase{PhaseDownload}}, func(j *job) error { return s.followPull(j, op) }, nil
	})
}

// makeTemplate makes the official agent template of need: it downloads the
// base image when the host does not have it, and builds the template with
// the CLI. Without again, it does nothing when the host has the template.
// Only one job at a time makes a template; the others wait for it.
func (s *jobs) makeTemplate(j *job, base string, need templateNeed, again bool) error {
	unlock, err := s.lockTemplate(j, need.ref)
	if err != nil {
		return err
	}
	defer unlock()
	h, err := loadHostTemplates(j.ctx, s.d)
	if err != nil {
		return err
	}
	if !again && h.has(need.ref) {
		return nil
	}
	if !h.has(base) {
		s.phase(j, PhaseDownload)
		ctx, cancel := callContext(j.ctx)
		op, err := s.d.Client.PullTemplate(ctx, base)
		cancel()
		if err != nil {
			return err
		}
		if err := s.followPull(j, op); err != nil {
			return err
		}
	}
	s.phase(j, PhaseBuild)
	return s.build(j, need.build.Name)
}

// lockTemplate waits until no other job makes the template ref.
func (s *jobs) lockTemplate(j *job, ref string) (func(), error) {
	key := ref
	if n, err := imageref.Normalise(ref); err == nil {
		key = n
	}
	for {
		s.mu.Lock()
		ch, busy := s.making[key]
		if !busy {
			ch = make(chan struct{})
			s.making[key] = ch
			s.mu.Unlock()
			return func() {
				s.mu.Lock()
				delete(s.making, key)
				s.mu.Unlock()
				close(ch)
			}, nil
		}
		s.mu.Unlock()
		s.update(j, func(i *Job) { i.Detail = "Another job makes this template. This job waits until it ends." })
		select {
		case <-ch:
		case <-j.ctx.Done():
			return nil, j.ctx.Err()
		}
	}
}

// followPull waits for the end of a template pull. A cancel of the job
// cancels the pull.
func (s *jobs) followPull(j *job, op *api.Operation) error {
	_, err := s.follow(j, op.Id)
	if !errors.Is(context.Cause(j.ctx), errJobCancelled) {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), jobCall)
	defer cancel()
	if _, cerr := s.d.Client.CancelOperation(ctx, op.Id); cerr != nil && AsError(cerr).Code == CodeConflict {
		// The operation ended, or a daemon of an old version cannot cancel
		// a pull.
		if o, gerr := s.d.Client.GetOperation(ctx, op.Id); gerr == nil && o.FinishedAt == nil {
			s.update(j, func(i *Job) {
				i.Note = "This version of the daemon cannot stop a download. The daemon continues it. Update and restart the daemon."
			})
		}
	}
	return errJobCancelled
}

// errDaemonStopped tells that the daemon stopped and started again while the
// job waited for an operation. The new daemon does not have the operation.
var errDaemonStopped = &Error{Code: CodeUnavailable, Message: "the daemon stopped before the job ended", Hint: "Try again."}

// daemonAway tells if an error of a poll can go away when the daemon starts
// again: the daemon did not answer, or it tells that it stops.
func daemonAway(err error) bool {
	var ce *client.Error
	var fe *client.ForeignDaemonError
	switch {
	case errors.As(err, &fe):
		return false
	case errors.As(err, &ce):
		return AsError(err).Code == CodeUnavailable
	}
	return true
}

// pollError returns the error of the last poll of a job. A connection that
// breaks gives only the text of a system call: the error then also tells
// what to do.
func pollError(err error) error {
	if e := AsError(err); e.Code == CodeInternal && daemonAway(err) {
		return &Error{Code: CodeUnavailable, Message: "the daemon does not answer: " + e.Message, Hint: hintStartDaemon}
	}
	return err
}

// follow shows the progress of a daemon operation in the job until the
// operation or the job ends. It returns the error of a failed operation, or
// errDaemonStopped when the daemon does not know the operation any more.
func (s *jobs) follow(j *job, opID string) (*api.Operation, error) {
	t := time.NewTicker(s.poll)
	defer t.Stop()
	for fails := 0; ; {
		op, err := s.d.Client.GetOperation(j.ctx, opID)
		switch {
		case j.ctx.Err() != nil:
			return nil, j.ctx.Err()
		case err != nil:
			if AsError(err).Code == CodeNotFound {
				return nil, errDaemonStopped
			}
			// The daemon can start again while the operation runs.
			if fails++; !daemonAway(err) || fails > maxPollFails {
				return nil, pollError(err)
			}
		case op.State == api.OperationStateSucceeded:
			return op, nil
		case op.State == api.OperationStateFailed:
			if op.Error == nil {
				return nil, errorf(CodeInternal, "the operation failed")
			}
			return nil, &Error{Code: op.Error.Code, Message: op.Error.Message, Hint: str(op.Error.Hint)}
		default:
			fails = 0
			s.showOperation(j, op)
		}
		select {
		case <-t.C:
		case <-j.ctx.Done():
			return nil, j.ctx.Err()
		}
	}
}

// showOperation copies the progress of an operation into the job. A create
// that downloads its template is in the phase PhaseDownload.
func (s *jobs) showOperation(j *job, op *api.Operation) {
	s.update(j, func(i *Job) {
		i.Detail = cleanText(str(op.Progress), maxJobDetail)
		i.DoneBytes, i.TotalBytes = 0, 0
		if d := op.Download; d != nil && d.TotalBytes > 0 {
			i.TotalBytes = d.TotalBytes
			i.DoneBytes = min(max(d.DoneBytes, 0), d.TotalBytes)
			// The daemon names the layer that started last. Beside the
			// bytes of all layers, its size only confuses.
			if strings.HasPrefix(i.Detail, "downloading layer ") {
				i.Detail = ""
			}
		}
		if op.Kind != api.OperationKindSandboxCreate {
			return
		}
		switch {
		case i.TotalBytes > 0 && slices.Contains(i.Phases, PhaseDownload):
			i.Phase = PhaseDownload
		case i.TotalBytes == 0 && i.Detail != "" && !downloadText.MatchString(i.Detail):
			i.Phase = PhaseCreate
		}
	})
}

// downloadText matches the progress texts of the daemon before and while it
// downloads a template. A daemon of an old version tells only the texts,
// not the bytes.
var downloadText = regexp.MustCompile(`^(pulling|resolved|downloading|copying) `)

// phase starts the next phase of a job.
func (s *jobs) phase(j *job, p JobPhase) {
	s.update(j, func(i *Job) {
		if !slices.Contains(i.Phases, p) {
			// The host lost the base image after the start of the job.
			i.Phases = append([]JobPhase{p}, i.Phases...)
		}
		i.Phase = p
		i.Detail = ""
		i.DoneBytes, i.TotalBytes = 0, 0
	})
}

// build builds an official agent template with the CLI. A cancel of the job
// stops the CLI, which removes its builder sandbox.
func (s *jobs) build(j *job, name string) error {
	id, err := s.builds.start(BuildRequest{Official: name})
	if err != nil {
		return err
	}
	s.update(j, func(i *Job) { i.Build = id })
	t := time.NewTicker(s.poll)
	defer t.Stop()
	done := j.ctx.Done()
	var giveUp <-chan time.Time
	for {
		st, err := s.builds.status(id)
		if err != nil {
			return err
		}
		s.update(j, func(i *Job) {
			i.Detail = buildDetail(st.last)
			i.Step, i.Steps = st.step, st.steps
		})
		if st.info.Done {
			return s.buildError(name, st)
		}
		select {
		case <-t.C:
		case <-done:
			done = nil
			if !errors.Is(context.Cause(j.ctx), errJobCancelled) {
				// The TemplateService stops the builds at the end of the
				// app.
				return j.ctx.Err()
			}
			if err := s.builds.cancel(id); err != nil {
				return err
			}
			giveUp = time.After(jobStop)
		case <-giveUp:
			s.update(j, func(i *Job) { i.Note = "The build did not stop yet. See Templates for its output." })
			return errJobCancelled
		}
	}
}

// buildError returns the error of a finished build, or nil.
func (s *jobs) buildError(name string, st buildStatus) error {
	switch {
	case st.info.Cancelled:
		return errJobCancelled
	case st.info.ExitCode == 0 && st.info.Error == "":
		return nil
	}
	msg, hint := st.info.Error, ""
	if msg == "" {
		if l, err := s.builds.log(st.info.ID); err == nil {
			msg, hint = cliError(l.Lines)
		}
	}
	if msg == "" {
		msg = "the build ended with exit code " + strconv.Itoa(st.info.ExitCode)
	}
	return &Error{Code: CodeInternal, Message: "cannot build the " + name + " template: " + msg, Hint: buildHint(hint)}
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
