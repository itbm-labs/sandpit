// Package tasks runs one prompt in more than one sandbox at the same time,
// and compares the results.
//
// A Task has a prompt, a Git repository and one or more attempts. Each
// attempt has a sandbox of its own, in clone mode or in review mode, so the
// attempts do not see each other and the files of the user do not change.
// The service runs the attempts in the background (run.go):
//
//  1. It makes the sandbox with no agent session. In clone mode it puts the
//     clone on the base commit of the task, so that all attempts start from
//     the same commit, also when the user makes a commit in between.
//  2. It runs the prompt command of the agent (sandbox.ExecRequest.Prompt), and
//     writes the output to a log.
//  3. It saves the work of the sandbox as a Git pack and as a patch
//     (sandbox.Manager.CollectWork). So a result stays when the sandbox is
//     gone.
//  4. It runs the check command of the task in the sandbox, for example the
//     tests. The files that a check makes are not in the result.
//  5. It stops the sandbox.
//
// Pick makes a branch of the host repository from a result. Nothing goes to
// the repository before that: while a task runs, the manager does not fetch the
// commits of its clones (Service.hold). Else a slow attempt could read the work
// of a fast one.
//
// A limit for all tasks (config.Settings.TaskParallel) and a limit for each
// task (Spec.Parallel) tell how many attempts run at the same time. The
// others wait in the state queued.
//
// A task has a folder in paths.Paths.TasksDir with the file task.json and
// the logs and results of its attempts. After a stop of the daemon, the
// next daemon goes on: the commands in the sandboxes run on, and the service
// attaches to them again.
package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

const (
	// MaxAttempts is the largest number of attempts of a task.
	MaxAttempts = 16
	// MaxPrompt is the longest prompt, in bytes. The prompt is one argument
	// of a command, and an exec has the same limit.
	MaxPrompt = 32 << 10
	// MaxCheck is the longest check command, in bytes.
	MaxCheck = 8 << 10
	// DefaultTimeout is the time limit of an attempt when Spec.Timeout is
	// zero, and MaxTimeout the largest one.
	DefaultTimeout = 2 * time.Hour
	MaxTimeout     = 24 * time.Hour
	// maxTasks is the largest number of tasks that the service keeps.
	maxTasks = 200
	// maxNameLen is the longest name of a task. The name of a sandbox has
	// the number of the attempt after it.
	maxNameLen = 40
	// LabelTask and LabelAttempt are the labels of the sandboxes of a task:
	// the ID of the task and the number of the attempt.
	LabelTask    = "io.sandpit.task"
	LabelAttempt = "io.sandpit.task.attempt"
)

// State is the state of an attempt.
type State string

// The states of an attempt, in their sequence. The last three are final.
const (
	StateQueued    State = "queued"
	StateStarting  State = "starting"
	StateRunning   State = "running"
	StateSaving    State = "saving"
	StateChecking  State = "checking"
	StateSucceeded State = "succeeded"
	StateFailed    State = "failed"
	StateStopped   State = "stopped"
)

// Final tells that the attempt has ended.
func (s State) Final() bool {
	return s == StateSucceeded || s == StateFailed || s == StateStopped
}

// SandboxSpec has the settings of the sandboxes of a task. The fields are the
// fields of sandbox.CreateRequest.
type SandboxSpec struct {
	Workspace  string                  `json:"workspace"`
	Mode       sandbox.Mode            `json:"mode"`
	Template   string                  `json:"template,omitempty"`
	Backend    string                  `json:"backend,omitempty"`
	Resources  backend.Resources       `json:"resources"`
	Mounts     []backend.Mount         `json:"mounts,omitempty"`
	Shadows    []string                `json:"shadows,omitempty"`
	Env        map[string]string       `json:"env,omitempty"`
	AgentArgs  []string                `json:"agent_args,omitempty"`
	SSHAgent   *sandbox.SSHAgentConfig `json:"ssh_agent,omitempty"`
	Display    display.Size            `json:"display"`
	Labels     map[string]string       `json:"labels,omitempty"`
	NoMCP      bool                    `json:"no_mcp,omitempty"`
	Caches     []string                `json:"caches,omitempty"`
	CacheScope sandbox.CacheScope      `json:"cache_scope,omitempty"`
}

// SpecOf returns the settings of a create request. It refuses the settings
// that a task cannot use.
func SpecOf(r sandbox.CreateRequest) (SandboxSpec, error) {
	switch {
	case len(r.Kits) > 0:
		return SandboxSpec{}, invalid("Give an agent with a prompt mode, for example claude.", "a task cannot use kits")
	case r.Worktree != "":
		return SandboxSpec{}, invalid("Leave the option out. Each attempt has a copy of the repository of its own.", "a task cannot use a Git worktree")
	}
	return SandboxSpec{
		Workspace: r.Workspace, Mode: r.Mode, Template: r.Template, Backend: r.Backend, Resources: r.Resources,
		Mounts: r.Mounts, Shadows: r.Shadows, Env: r.Env, AgentArgs: r.AgentArgs, SSHAgent: r.SSHAgent,
		Display: r.Display, Labels: r.Labels, NoMCP: r.NoMCP, Caches: r.Caches, CacheScope: r.CacheScope,
	}, nil
}

// request returns the create request for an attempt.
func (s SandboxSpec) request(t *Task, a *Attempt) sandbox.CreateRequest {
	labels := maps.Clone(s.Labels)
	if labels == nil {
		labels = map[string]string{}
	}
	labels[LabelTask], labels[LabelAttempt] = t.ID, fmt.Sprint(a.Number)
	return sandbox.CreateRequest{
		Agent: a.Agent, Name: a.Sandbox, Start: true,
		Workspace: s.Workspace, Mode: s.Mode, Template: s.Template, Backend: s.Backend, Resources: s.Resources,
		Mounts: s.Mounts, Shadows: s.Shadows, Env: s.Env, AgentArgs: s.AgentArgs, SSHAgent: s.SSHAgent,
		Display: s.Display, Labels: labels, NoMCP: s.NoMCP, Caches: s.Caches, CacheScope: s.CacheScope,
	}
}

// Spec is the request of Create.
type Spec struct {
	// Name is the name of the task. Empty means a name from the prompt. The
	// sandboxes have the names "<name>-1", "<name>-2" and so on.
	Name string `json:"name"`
	// Prompt is the work for the agents.
	Prompt string `json:"prompt"`
	// Agents are the agents, and Count is the number of attempts for each
	// one. Zero means 1.
	Agents []string `json:"agents"`
	Count  int      `json:"count"`
	// Check is a shell command that runs in each sandbox after the agent.
	Check string `json:"check,omitempty"`
	// Parallel is the largest number of attempts of this task that run at
	// the same time. Zero means only the limit for all tasks.
	Parallel int `json:"parallel,omitempty"`
	// Timeout is the time limit of the agent, and also of the check.
	Timeout time.Duration `json:"timeout"`
	// KeepRunning leaves the sandboxes running after the end.
	KeepRunning bool `json:"keep_running,omitempty"`
	// Sandbox has the settings of the sandboxes.
	Sandbox SandboxSpec `json:"sandbox"`
}

// Task is a task and its attempts.
type Task struct {
	ID string `json:"id"`
	Spec
	// Repository is the top folder of the host repository, and Base the
	// commit that the attempts start from.
	Repository string `json:"repository"`
	Base       string `json:"base"`
	// Folder is the folder of the repository where the agent and the check
	// run, with "/". It is empty for the top folder.
	Folder    string     `json:"folder,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	Attempts  []*Attempt `json:"attempts"`
	// news tells that an attempt ended by itself after the last stop.
	news bool
}

// Active tells that an attempt has not ended.
func (t *Task) Active() bool {
	return slices.ContainsFunc(t.Attempts, func(a *Attempt) bool { return !a.State.Final() })
}

// Attempt is one run of the prompt. The texts of Work come from the sandbox,
// so they are untrusted.
type Attempt struct {
	Number int    `json:"number"`
	Agent  string `json:"agent"`
	// Sandbox is the name of the sandbox, and SandboxID its ID when it
	// exists.
	Sandbox   string `json:"sandbox"`
	SandboxID string `json:"sandbox_id,omitempty"`
	State     State  `json:"state"`
	// Exec is the exec of the agent, and CheckExec the exec of the check.
	Exec      string `json:"exec,omitempty"`
	CheckExec string `json:"check_exec,omitempty"`
	// ExitCode is the exit code of the agent.
	ExitCode   *int      `json:"exit_code,omitempty"`
	Error      string    `json:"error,omitempty"`
	Hint       string    `json:"hint,omitempty"`
	StartedAt  time.Time `json:"started_at,omitzero"`
	EndedAt    time.Time `json:"ended_at,omitzero"`
	FinishedAt time.Time `json:"finished_at,omitzero"`
	// Result is the work of the agent, or nil.
	Result *Result `json:"result,omitempty"`
	// Check is the result of the check command, or nil.
	Check *Check `json:"check,omitempty"`
	// Branch is the branch that Pick made last.
	Branch string `json:"branch,omitempty"`
}

// Result is the saved work of an attempt.
type Result struct {
	Work         sandbox.Work `json:"work"`
	Files        int          `json:"files"`
	LinesAdded   int          `json:"lines_added"`
	LinesDeleted int          `json:"lines_deleted"`
	// Pack tells that the work has a pack file.
	Pack bool `json:"pack"`
}

// Check is the result of the check command.
type Check struct {
	// ExitCode is nil when the command did not end.
	ExitCode *int          `json:"exit_code,omitempty"`
	Duration time.Duration `json:"duration"`
	Error    string        `json:"error,omitempty"`
}

// Passed tells that the check command ended with the exit code 0.
func (c *Check) Passed() bool { return c != nil && c.ExitCode != nil && *c.ExitCode == 0 }

func (t *Task) clone() *Task {
	c := *t
	c.Attempts = make([]*Attempt, len(t.Attempts))
	for i, a := range t.Attempts {
		v := *a
		if a.Result != nil {
			r := *a.Result
			v.Result = &r
		}
		if a.Check != nil {
			k := *a.Check
			v.Check = &k
		}
		c.Attempts[i] = &v
	}
	return &c
}

// agentSource knows the agents: the built-in ones, and those of the agent
// files of the user.
type agentSource interface {
	Agent(name string) (sandbox.AgentInfo, error)
	Agents(ctx context.Context, check bool) ([]sandbox.AgentInfo, error)
}

// Sandboxes is the part of sandbox.Manager that the service uses.
type Sandboxes interface {
	agentSource
	Create(ctx context.Context, req sandbox.CreateRequest) (*sandbox.Operation, error)
	Start(ctx context.Context, key string) (*sandbox.Operation, error)
	Stop(ctx context.Context, key string, timeout time.Duration) (*sandbox.Operation, error)
	Remove(ctx context.Context, key string, force bool) (*sandbox.Operation, error)
	Lookup(key string) (*sandbox.Sandbox, error)
	Operation(id string) (*sandbox.Operation, error)
	Exec(ctx context.Context, key string, req sandbox.ExecRequest) (*sandbox.Exec, error)
	GetExec(ctx context.Context, id string) (*sandbox.Exec, error)
	Attach(ctx context.Context, execID string) (net.Conn, error)
	CollectWork(ctx context.Context, key string, req sandbox.WorkRequest, fn func(w *sandbox.Work, pack, patch func(context.Context, io.Writer) error) error) error
	ImportWork(ctx context.Context, sandboxID string, w sandbox.Work, pack io.Reader, branch string) (*sandbox.BranchResult, error)
	ForgetWork(name string, w sandbox.Work) error
	DiffWork(ctx context.Context, w io.Writer, a, b sandbox.WorkPack) error
	SetCloneHold(f func(sb *sandbox.Sandbox) string)
}

var _ Sandboxes = (*sandbox.Manager)(nil)

// Options configure a Service.
type Options struct {
	Sandboxes Sandboxes
	// Dir is the folder of the tasks (paths.Paths.TasksDir).
	Dir string
	// Settings returns the current settings.
	Settings func() config.Settings
	// Ended gets a copy of a task when its last attempt ended by itself. A
	// task that ends because of Stop or Remove is no news for the user. Ended
	// must not block. Nil means nothing.
	Ended  func(t *Task)
	Logger *slog.Logger
}

// Service runs tasks. It is safe for concurrent use.
type Service struct {
	o      Options
	log    *slog.Logger
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu    sync.Mutex
	tasks map[string]*Task
	runs  map[*Attempt]*run
}

// run is a running attempt.
type run struct {
	task   *Task
	cancel context.CancelCauseFunc
	done   chan struct{}
}

// errStopped is the cause of a cancel by Stop.
var errStopped = errors.New("the user stopped the attempt")

func invalid(hint, format string, args ...any) error {
	return &sandbox.Error{Code: sandbox.CodeInvalid, Message: fmt.Sprintf(format, args...), Hint: hint}
}

func conflict(hint, format string, args ...any) error {
	return &sandbox.Error{Code: sandbox.CodeConflict, Message: fmt.Sprintf(format, args...), Hint: hint}
}

func notFound(key string) error {
	return &sandbox.Error{Code: sandbox.CodeNotFound, Message: fmt.Sprintf("there is no task %q", shorten(key, 80)), Hint: "See the tasks with: sandpit task ls"}
}

// New loads the tasks and goes on with the attempts that did not end. ctx is
// the life of the service.
func New(ctx context.Context, o Options) (*Service, error) {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Settings == nil {
		o.Settings = config.Defaults
	}
	if err := os.MkdirAll(o.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("make the folder of the tasks: %w", err)
	}
	s := &Service{o: o, log: o.Logger, tasks: map[string]*Task{}, runs: map[*Attempt]*run{}}
	s.ctx, s.cancel = context.WithCancel(ctx)
	ents, err := os.ReadDir(o.Dir)
	if err != nil {
		return nil, fmt.Errorf("read the folder of the tasks: %w", err)
	}
	for _, e := range ents {
		if !e.IsDir() || !idRE.MatchString(e.Name()) {
			continue
		}
		t, err := loadTask(s.dir(e.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			// A create or a remove that the end of the daemon stopped.
			_ = os.RemoveAll(s.dir(e.Name()))
			continue
		}
		if err != nil || t.ID != e.Name() {
			s.log.Warn("cannot read a task", "task", e.Name(), "err", err)
			continue
		}
		s.tasks[t.ID] = t
	}
	// Before an attempt goes on.
	o.Sandboxes.SetCloneHold(s.hold)
	s.mu.Lock()
	defer s.mu.Unlock()
	// The attempts that had a sandbox go on first, so that a queued one
	// does not take their place.
	for _, t := range s.sorted() {
		for _, a := range t.Attempts {
			if !a.State.Final() && a.State != StateQueued {
				s.launch(t, a)
			}
		}
	}
	s.schedule()
	return s, nil
}

// hold tells why the commits of a sandbox must not go to the repository of the
// user now, or "" (sandbox.Manager.SetCloneHold). The attempts of a task read
// that repository, so they would see the work of an attempt that ended before.
// The task has the result of each attempt, also after its end.
func (s *Service) hold(sb *sandbox.Sandbox) string {
	id := sb.Labels[LabelTask]
	if id == "" {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tasks[id]
	if t == nil || !t.Active() {
		return ""
	}
	return fmt.Sprintf("Sandpit does not get the commits of an attempt while its task runs, because the other attempts can read the repository. "+
		"The task keeps the result. See it with: sandpit task ls %s", t.Name)
}

// Close stops the service. The commands in the sandboxes run on, and the
// next service attaches to them.
func (s *Service) Close() error {
	s.mu.Lock()
	s.cancel()
	s.mu.Unlock()
	s.wg.Wait()
	return nil
}

var (
	idRE   = regexp.MustCompile(`^[0-9a-f]{12}$`)
	nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*[a-z0-9]$`)
)

func (s *Service) dir(id string) string { return filepath.Join(s.o.Dir, id) }

func loadTask(dir string) (*Task, error) {
	data, err := os.ReadFile(filepath.Join(dir, "task.json"))
	if err != nil {
		return nil, err
	}
	t := &Task{}
	if err := json.Unmarshal(data, t); err != nil {
		return nil, err
	}
	for i, a := range t.Attempts {
		if a == nil || a.Number != i+1 {
			return nil, errors.New("the list of the attempts is not valid")
		}
	}
	return t, nil
}

// save writes task.json. The caller holds s.mu.
func (s *Service) save(t *Task) error {
	data, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(s.dir(t.ID), "task.json"), data)
}

// update changes an attempt and saves the task.
func (s *Service) update(t *Task, a *Attempt, f func(a *Attempt)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(a)
	if err := s.save(t); err != nil {
		s.log.Warn("cannot save a task", "task", t.ID, "err", err)
	}
}

// sorted returns the tasks, the oldest one first. The caller holds s.mu.
func (s *Service) sorted() []*Task {
	return slices.SortedFunc(maps.Values(s.tasks), func(a, b *Task) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
}

// find returns the task with an ID or a name, or with an ID that starts with
// key. The caller holds s.mu.
func (s *Service) find(key string) (*Task, error) {
	if t := s.tasks[key]; t != nil {
		return t, nil
	}
	var found *Task
	for _, t := range s.tasks {
		if t.Name == key {
			return t, nil
		}
	}
	if len(key) >= 4 {
		for id, t := range s.tasks {
			if !strings.HasPrefix(id, key) {
				continue
			}
			if found != nil {
				return nil, invalid("Give more characters of the ID.", "more than one task has an ID that starts with %s", key)
			}
			found = t
		}
	}
	if found == nil {
		return nil, notFound(key)
	}
	return found, nil
}

func (s *Service) attempt(key string, n int) (*Task, *Attempt, error) {
	t, err := s.find(key)
	if err != nil {
		return nil, nil, err
	}
	if n < 1 || n > len(t.Attempts) {
		return nil, nil, &sandbox.Error{Code: sandbox.CodeNotFound, Message: fmt.Sprintf("task %s has no attempt %d", t.Name, n),
			Hint: "See the attempts with: sandpit task ls " + t.Name}
	}
	return t, t.Attempts[n-1], nil
}

// Usage returns the size of the logs and the results of the tasks in bytes.
func (s *Service) Usage() int64 {
	total := int64(0)
	_ = filepath.WalkDir(s.o.Dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil //nolint:nilerr // A task that goes away has no size.
		}
		if fi, err := d.Info(); err == nil {
			total += fi.Size()
		}
		return nil
	})
	return total
}

// List returns the tasks, the newest one first.
func (s *Service) List() []*Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.sorted()
	slices.Reverse(list)
	for i, t := range list {
		list[i] = t.clone()
	}
	return list
}

// Get returns a task by its ID, its name or the start of its ID.
func (s *Service) Get(key string) (*Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.find(key)
	if err != nil {
		return nil, err
	}
	return t.clone(), nil
}

// CheckPrompt checks a prompt. The error never has the prompt.
func CheckPrompt(p string) error {
	switch {
	case strings.TrimSpace(p) == "":
		return invalid("Give the work for the agent.", "the prompt is empty")
	case len(p) > MaxPrompt:
		return invalid("Write the long text to a file of the repository, and name the file in the prompt.", "the prompt is longer than %d bytes", MaxPrompt)
	case !utf8.ValidString(p) || strings.IndexByte(p, 0) >= 0:
		return invalid("", "the prompt is not valid text")
	case strings.HasPrefix(p, "-"):
		return invalid("Start it with a word.", "the prompt starts with \"-\", which an agent can read as an option")
	}
	return nil
}

// check checks a spec and sets its defaults. agent returns an agent
// (Sandboxes.Agent).
func (sp *Spec) check(ctx context.Context, src agentSource) error {
	if err := CheckPrompt(sp.Prompt); err != nil {
		return err
	}
	if sp.Count == 0 {
		sp.Count = 1
	}
	if sp.Timeout == 0 {
		sp.Timeout = DefaultTimeout
	}
	if sp.Sandbox.Mode == "" {
		sp.Sandbox.Mode = sandbox.ModeClone
	}
	switch {
	case len(sp.Agents) == 0:
		return invalid("Give an agent, for example claude.", "the task has no agent")
	case sp.Count < 0 || sp.Count > MaxAttempts || sp.Count*len(sp.Agents) > MaxAttempts:
		return invalid("Give fewer agents or a smaller number.", "a task can have at most %d attempts", MaxAttempts)
	case sp.Parallel < 0 || sp.Parallel > MaxAttempts:
		return invalid("", "the number of parallel attempts must be from 1 to %d", MaxAttempts)
	case sp.Timeout < time.Second || sp.Timeout > MaxTimeout:
		return invalid("", "the time limit must be from 1s to %s", MaxTimeout)
	case len(sp.Check) > MaxCheck || !utf8.ValidString(sp.Check) || strings.IndexByte(sp.Check, 0) >= 0:
		return invalid("Write the commands to a script of the repository.", "the check command is longer than %d bytes or is not valid text", MaxCheck)
	case sp.Sandbox.Workspace == "":
		return invalid("Run the command in a Git repository, or give its folder.", "a task needs a workspace")
	case sp.Sandbox.Mode != sandbox.ModeClone && sp.Sandbox.Mode != sandbox.ModeReview:
		return invalid("Use clone or review.", "a task cannot use the mode %s, because the attempts would change the same files", sp.Sandbox.Mode)
	case sp.Name != "" && (len(sp.Name) > maxNameLen || !nameRE.MatchString(sp.Name)):
		return invalid("Use 2 to 40 lower case letters, digits and hyphens, for example fix-login.", "%q is not a valid name for a task", shorten(sp.Name, 80))
	}
	for _, name := range sp.Agents {
		a, err := src.Agent(name)
		if err != nil {
			return invalid(agentHint(ctx, src), "unknown agent %q", shorten(name, 80))
		}
		if a.Err != nil && a.Agent.Name == "" {
			return a.Err // the agent file is not valid
		}
		if !canPrompt(a.Agent) {
			return invalid(agentHint(ctx, src), "a task cannot use the agent %s, because it has no prompt mode", name)
		}
	}
	return nil
}

// canPrompt tells if a task can use an agent.
func canPrompt(a agents.Agent) bool {
	_, ok := a.PromptArgv("x")
	return ok
}

// agentHint names the agents that a task can use.
func agentHint(ctx context.Context, src agentSource) string {
	list, err := src.Agents(ctx, false)
	if err != nil {
		return "See the agents with: sandpit agent ls"
	}
	var names []string
	for _, a := range list {
		if a.Err == nil && canPrompt(a.Agent) {
			names = append(names, a.Name)
		}
	}
	return "Use one of the agents: " + strings.Join(names, ", ") + "."
}

// slug makes a name from the first words of a prompt.
func slug(prompt string) string {
	const most = 28
	var b strings.Builder
	for _, w := range strings.FieldsFunc(strings.ToLower(prompt), func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9') }) {
		if b.Len()+len(w)+1 > most {
			if b.Len() == 0 {
				b.WriteString(w[:most])
			}
			break
		}
		if b.Len() > 0 {
			b.WriteByte('-')
		}
		b.WriteString(w)
	}
	if b.Len() < 2 {
		return "task"
	}
	return b.String()
}

// Create checks a task, saves it and queues its attempts.
func (s *Service) Create(ctx context.Context, sp Spec) (*Task, error) {
	if err := sp.check(ctx, s.o.Sandboxes); err != nil {
		return nil, err
	}
	info, err := workspace.Inspect(sp.Sandbox.Workspace)
	if err != nil {
		return nil, invalid("Give a folder that exists.", "%s", shorten(err.Error(), 400))
	}
	if info.WorkTree == "" {
		return nil, invalid("Make a repository with: git init. Then commit the files.", "the folder %s is not in a Git repository", sp.Sandbox.Workspace)
	}
	base, _, err := workspace.HeadOf(ctx, info.WorkTree)
	if err != nil {
		return nil, &sandbox.Error{Code: sandbox.CodeInternal, Message: "cannot read the repository " + info.WorkTree + ": " + shorten(err.Error(), 400)}
	}
	if base == "" {
		return nil, invalid("Make the first commit, then try again.", "the repository %s has no commit", info.WorkTree)
	}
	folder, err := filepath.Rel(info.WorkTree, info.RealPath)
	if err != nil {
		return nil, invalid("", "the folder %s is not in the repository %s", sp.Sandbox.Workspace, info.WorkTree)
	}
	if folder = filepath.ToSlash(folder); folder == "." {
		folder = ""
	}
	if sp.Sandbox.Mode == sandbox.ModeClone {
		// A clone is of the whole repository. The commands run in the same
		// folder of it.
		sp.Sandbox.Workspace = info.WorkTree
		if folder != "" {
			if err := hasFolder(ctx, info.WorkTree, base, folder); err != nil {
				return nil, err
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return nil, &sandbox.Error{Code: sandbox.CodeUnavailable, Message: "the daemon stops", Hint: "Try again."}
	}
	if len(s.tasks) >= maxTasks {
		return nil, conflict("Remove old tasks with: sandpit task rm TASK", "there are already %d tasks", maxTasks)
	}
	n := sp.Count * len(sp.Agents)
	if sp.Name != "" {
		if why := s.taken(sp.Name, n); why != "" {
			return nil, conflict("Give another name with --name.", "%s", why)
		}
	} else {
		first := slug(sp.Prompt)
		sp.Name = first
		for i := 2; s.taken(sp.Name, n) != ""; i++ {
			sp.Name = fmt.Sprintf("%s-%d", first, i)
		}
	}
	t := &Task{ID: randomID(), Spec: sp, Repository: info.WorkTree, Base: base, Folder: folder, CreatedAt: time.Now().UTC()}
	for i := range sp.Count {
		for j, agent := range sp.Agents {
			num := i*len(sp.Agents) + j + 1
			t.Attempts = append(t.Attempts, &Attempt{Number: num, Agent: agent, Sandbox: fmt.Sprintf("%s-%d", sp.Name, num), State: StateQueued})
		}
	}
	if err := os.Mkdir(s.dir(t.ID), 0o700); err != nil {
		return nil, fmt.Errorf("make the folder of the task: %w", err)
	}
	if err := s.save(t); err != nil {
		_ = os.RemoveAll(s.dir(t.ID))
		return nil, fmt.Errorf("save the task: %w", err)
	}
	s.tasks[t.ID] = t
	s.schedule()
	return t.clone(), nil
}

// hasFolder checks that the commit base has a folder.
func hasFolder(ctx context.Context, repo, base, folder string) error {
	fail := func(err error) error {
		return &sandbox.Error{Code: sandbox.CodeInternal, Message: "cannot read the repository " + repo + ": " + shorten(err.Error(), 400)}
	}
	store, err := workspace.OpenObjects(ctx, repo)
	if err != nil {
		return fail(err)
	}
	defer store.Close()
	ok, err := store.HasFolder(ctx, base, folder)
	if err != nil {
		return fail(err)
	}
	if !ok {
		return invalid("Commit the files of the folder, or run the task in the top folder of the repository, or use the mode review.",
			"the commit %.10s does not have the folder %s, so the clones would not have it", base, shorten(folder, 400))
	}
	return nil
}

// taken tells why a task with n attempts cannot have a name, or returns "".
// The caller holds s.mu.
func (s *Service) taken(name string, n int) string {
	for _, t := range s.tasks {
		if t.Name == name || t.ID == name {
			return "a task with the name " + name + " exists already"
		}
	}
	for i := range n {
		sb := fmt.Sprintf("%s-%d", name, i+1)
		if _, err := s.o.Sandboxes.Lookup(sb); err == nil {
			return "a sandbox with the name " + sb + " exists already"
		}
	}
	return ""
}

// schedule starts the queued attempts that the limits allow. The caller
// holds s.mu.
func (s *Service) schedule() {
	if s.ctx.Err() != nil {
		return
	}
	limit := s.o.Settings().TaskParallel()
	for _, t := range s.sorted() {
		running := 0
		for _, r := range s.runs {
			if r.task == t {
				running++
			}
		}
		for _, a := range t.Attempts {
			if len(s.runs) >= limit {
				return
			}
			if t.Parallel > 0 && running >= t.Parallel {
				break
			}
			if a.State == StateQueued && s.runs[a] == nil {
				s.launch(t, a)
				running++
			}
		}
	}
}

// launch runs an attempt in the background. The caller holds s.mu.
func (s *Service) launch(t *Task, a *Attempt) {
	ctx, cancel := context.WithCancelCause(s.ctx)
	r := &run{task: t, cancel: cancel, done: make(chan struct{})}
	s.runs[a] = r
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer close(r.done)
		defer cancel(nil)
		s.run(ctx, t, a)
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.runs, a)
		s.schedule()
	}()
}

// Stop stops the attempts of a task that did not end, and waits for them. n
// is the number of an attempt, or 0 for all.
func (s *Service) Stop(ctx context.Context, key string, n int) (*Task, error) {
	s.mu.Lock()
	t, err := s.find(key)
	if err == nil && n != 0 {
		_, _, err = s.attempt(key, n)
	}
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	var wait []*run
	for _, a := range t.Attempts {
		if a.State.Final() || n != 0 && a.Number != n {
			continue
		}
		t.news = false
		if r := s.runs[a]; r != nil {
			r.cancel(errStopped)
			wait = append(wait, r)
			continue
		}
		a.State, a.FinishedAt = StateStopped, time.Now().UTC()
	}
	err = s.save(t)
	s.mu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("save the task: %w", err)
	}
	for _, r := range wait {
		select {
		case <-r.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return s.Get(t.ID)
}

// Remove removes a task, its results and its sandboxes. force first stops the
// attempts that did not end.
func (s *Service) Remove(ctx context.Context, key string, force bool) error {
	t, err := s.Get(key)
	if err != nil {
		return err
	}
	if t.Active() {
		if !force {
			return conflict("Stop it with: sandpit task stop "+t.Name+", or remove it with --force.", "task %s has attempts that did not end", t.Name)
		}
		if t, err = s.Stop(ctx, t.ID, 0); err != nil {
			return err
		}
	}
	for _, a := range t.Attempts {
		if a.SandboxID == "" {
			continue
		}
		op, err := s.o.Sandboxes.Remove(ctx, a.SandboxID, true)
		if err == nil {
			err = s.wait(ctx, op)
		}
		if err != nil && !hasCode(err, sandbox.CodeNotFound) {
			return err
		}
		if t.Sandbox.Mode == sandbox.ModeClone && a.Result != nil && !a.Result.Work.Empty() {
			// The result goes, so its commits must not stay in the
			// repository of the user. Later commits of the sandbox stay.
			if err := s.o.Sandboxes.ForgetWork(a.Sandbox, a.Result.Work); err != nil {
				s.log.Warn("cannot delete the branches of an attempt", "task", t.Name, "sandbox", a.Sandbox, "err", err)
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.RemoveAll(s.dir(t.ID)); err != nil {
		return fmt.Errorf("remove the folder of the task: %w", err)
	}
	delete(s.tasks, t.ID)
	return nil
}

// result returns the result of an attempt and its pack. The caller closes the
// pack, which is nil when the result has no pack.
func (s *Service) result(key string, n int) (*Task, *Attempt, *os.File, error) {
	s.mu.Lock()
	t, a, err := s.attempt(key, n)
	if err != nil {
		s.mu.Unlock()
		return nil, nil, nil, err
	}
	t = t.clone()
	a = t.Attempts[a.Number-1]
	s.mu.Unlock()
	if a.Result == nil {
		hint := "See its state with: sandpit task ls " + t.Name
		if a.State.Final() {
			hint = "Read its log with: sandpit task logs " + fmt.Sprintf("%s %d", t.Name, a.Number)
		}
		return nil, nil, nil, conflict(hint, "attempt %d of task %s has no result", a.Number, t.Name)
	}
	if !a.Result.Pack {
		return t, a, nil, nil
	}
	f, err := os.Open(s.file(t, a, "pack"))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("open the result: %w", err)
	}
	return t, a, f, nil
}

// Pick makes a branch of the host repository from the result of an attempt.
// An empty branch means "sandpit/<sandbox name>". The branch moves only
// forward (sandbox.Manager.ImportWork).
func (s *Service) Pick(ctx context.Context, key string, n int, branch string) (*sandbox.BranchResult, error) {
	t, a, f, err := s.result(key, n)
	if err != nil {
		return nil, err
	}
	var pack io.Reader
	if f != nil {
		defer f.Close()
		pack = f
	}
	if a.Result.Work.Empty() {
		hint := "Pick another attempt."
		if len(a.Result.Work.Warnings) > 0 {
			hint = "Read the warnings of the attempt with: sandpit task ls " + t.Name
		}
		return nil, conflict(hint, "attempt %d of task %s changed no file", a.Number, t.Name)
	}
	if branch == "" {
		branch = "sandpit/" + a.Sandbox
	}
	res, err := s.o.Sandboxes.ImportWork(ctx, a.SandboxID, a.Result.Work, pack, branch)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if live := s.tasks[t.ID]; live != nil {
		live.Attempts[a.Number-1].Branch = res.Branch
		if err := s.save(live); err != nil {
			s.log.Warn("cannot save a task", "task", t.ID, "err", err)
		}
	}
	return res, nil
}

// Diff writes the changes of an attempt in the format of "git diff". With
// against, it writes the changes from the result of the attempt n to the
// result of the attempt against.
func (s *Service) Diff(ctx context.Context, w io.Writer, key string, n, against int) error {
	t, a, f, err := s.result(key, n)
	if err != nil {
		return err
	}
	if f != nil {
		defer f.Close()
	}
	if against == 0 {
		p, err := os.Open(s.file(t, a, "patch"))
		if err != nil {
			return fmt.Errorf("open the patch: %w", err)
		}
		defer p.Close()
		_, err = io.Copy(w, p)
		return err
	}
	_, b, g, err := s.result(t.ID, against)
	if err != nil {
		return err
	}
	if g != nil {
		defer g.Close()
	}
	return s.o.Sandboxes.DiffWork(ctx, w, workPack(a, f), workPack(b, g))
}

func workPack(a *Attempt, f *os.File) sandbox.WorkPack {
	p := sandbox.WorkPack{Work: a.Result.Work}
	if f != nil {
		p.Pack = f
	}
	return p
}

// Log opens the log of an attempt, or the log of its check. The content is
// untrusted. An attempt with no log gives an empty one.
func (s *Service) Log(key string, n int, check bool) (*os.File, error) {
	s.mu.Lock()
	t, a, err := s.attempt(key, n)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	kind := "log"
	if check {
		kind = "check.log"
	}
	f, err := os.Open(s.file(t, a, kind))
	if errors.Is(err, fs.ErrNotExist) {
		return os.Open(os.DevNull)
	}
	return f, err
}

// file returns the path of a file of an attempt.
func (s *Service) file(t *Task, a *Attempt, kind string) string {
	return filepath.Join(s.dir(t.ID), fmt.Sprintf("%d.%s", a.Number, kind))
}

func hasCode(err error, code string) bool {
	var e *sandbox.Error
	return errors.As(err, &e) && e.Code == code
}
