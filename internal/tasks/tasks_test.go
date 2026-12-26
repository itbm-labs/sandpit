package tasks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/sandbox"
)

var bg = context.Background()

// fakeBoxes is a Sandboxes with commands that end when the test says so.
type fakeBoxes struct {
	mu     sync.Mutex
	boxes  map[string]*sandbox.Sandbox // by name
	ops    map[string]*sandbox.Operation
	execs  map[string]*fakeExec
	log    []string
	most   int
	picked []string
	// code gives the exit code of a command. A command with no answer waits
	// for end.
	code func(argv []string, name string) (int, bool)
	next int
	// stopping runs at the start of each stop of a sandbox.
	stopping func(key string)
	// hold is the function of SetCloneHold.
	hold func(sb *sandbox.Sandbox) string
}

func (f *fakeBoxes) SetCloneHold(hold func(sb *sandbox.Sandbox) string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hold = hold
}

type fakeExec struct {
	argv []string
	dir  string
	end  chan int
	code *int
}

func newBoxes() *fakeBoxes {
	return &fakeBoxes{boxes: map[string]*sandbox.Sandbox{}, ops: map[string]*sandbox.Operation{}, execs: map[string]*fakeExec{},
		code: func([]string, string) (int, bool) { return 0, true }}
}

func (f *fakeBoxes) op(err *sandbox.Error) *sandbox.Operation {
	f.next++
	op := &sandbox.Operation{ID: fmt.Sprintf("op-%d", f.next), State: sandbox.OpSucceeded, Err: err}
	if err != nil {
		op.State = sandbox.OpFailed
	}
	f.ops[op.ID] = op
	return op
}

func (f *fakeBoxes) Create(ctx context.Context, req sandbox.CreateRequest) (*sandbox.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !sandbox.IsWithoutAgent(ctx) || !req.Start {
		return nil, errors.New("the create starts the agent session")
	}
	f.log = append(f.log, "create "+req.Name)
	if f.boxes[req.Name] == nil {
		f.boxes[req.Name] = &sandbox.Sandbox{ID: "id-" + req.Name, Name: req.Name, Agent: req.Agent, Labels: req.Labels, Mode: req.Mode, State: sandbox.StateRunning,
			Clone: &sandbox.CloneState{Path: "/w"}}
	}
	n := 0
	for _, b := range f.boxes {
		if b.State == sandbox.StateRunning {
			n++
		}
	}
	f.most = max(f.most, n)
	return f.op(nil), nil
}

func (f *fakeBoxes) byID(key string) *sandbox.Sandbox {
	for _, b := range f.boxes {
		if b.ID == key || b.Name == key {
			return b
		}
	}
	return nil
}

func (f *fakeBoxes) Start(context.Context, string) (*sandbox.Operation, error) {
	return nil, errors.New("not used")
}

func (f *fakeBoxes) Stop(_ context.Context, key string, _ time.Duration) (*sandbox.Operation, error) {
	if f.stopping != nil {
		f.stopping(key)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, "stop "+key)
	b := f.byID(key)
	if b == nil {
		return nil, &sandbox.Error{Code: sandbox.CodeNotFound}
	}
	b.State = sandbox.StateStopped
	return f.op(nil), nil
}

// removeRunning removes a sandbox while its commands run, as the user can do.
func (f *fakeBoxes) removeRunning(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.boxes[name]
	b.State = sandbox.StateRemoving
	for id, x := range f.execs {
		if strings.HasPrefix(id, b.ID+".") && x.code == nil {
			x.end <- 143
		}
	}
	time.AfterFunc(20*time.Millisecond, func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.boxes, name)
	})
}

func (f *fakeBoxes) Remove(_ context.Context, key string, _ bool) (*sandbox.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.byID(key)
	if b == nil {
		return nil, &sandbox.Error{Code: sandbox.CodeNotFound}
	}
	delete(f.boxes, b.Name)
	return f.op(nil), nil
}

func (f *fakeBoxes) Lookup(key string) (*sandbox.Sandbox, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b := f.byID(key); b != nil {
		c := *b
		return &c, nil
	}
	return nil, &sandbox.Error{Code: sandbox.CodeNotFound, Message: "no sandbox"}
}

func (f *fakeBoxes) Agent(name string) (sandbox.AgentInfo, error) {
	a, ok := agents.Lookup(name)
	if !ok {
		return sandbox.AgentInfo{}, &sandbox.Error{Code: sandbox.CodeNotFound}
	}
	return sandbox.AgentInfo{Name: name, Agent: a}, nil
}

func (f *fakeBoxes) Agents(context.Context, bool) ([]sandbox.AgentInfo, error) {
	var out []sandbox.AgentInfo
	for _, a := range agents.Builtin() {
		out = append(out, sandbox.AgentInfo{Name: a.Name, Builtin: true, Agent: a})
	}
	own, _ := agents.Lookup("claude")
	return append(out, sandbox.AgentInfo{Name: "of-the-user", Agent: own}, sandbox.AgentInfo{Name: "broken", Err: &sandbox.Error{Code: sandbox.CodeInvalid}}), nil
}

func (f *fakeBoxes) Operation(id string) (*sandbox.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ops[id], nil
}

func (f *fakeBoxes) Exec(_ context.Context, key string, req sandbox.ExecRequest) (*sandbox.Exec, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	id := fmt.Sprintf("%s.%d", key, f.next)
	if req.Agent {
		// As the manager: the prompt command, then the arguments of the run.
		a, _ := agents.Lookup(f.byID(key).Agent)
		argv, _ := a.PromptArgv(req.Prompt)
		req.Cmd = append(argv, *req.AgentArgs...)
	}
	x := &fakeExec{argv: req.Cmd, dir: req.Workdir, end: make(chan int, 1)}
	f.execs[id] = x
	if len(req.Cmd) > 2 && req.Cmd[2] == baseScript {
		f.log = append(f.log, "base "+strings.Join(req.Cmd[4:], " "))
		x.end <- 0
	} else if code, ok := f.code(req.Cmd, f.byID(key).Name); ok {
		x.end <- code
	}
	return &sandbox.Exec{ID: id, Running: true}, nil
}

func (f *fakeBoxes) GetExec(_ context.Context, id string) (*sandbox.Exec, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	x := f.execs[id]
	return &sandbox.Exec{ID: id, Running: x.code == nil, ExitCode: x.code}, nil
}

func (f *fakeBoxes) Attach(_ context.Context, id string) (net.Conn, error) {
	f.mu.Lock()
	x := f.execs[id]
	f.mu.Unlock()
	c1, c2 := net.Pipe()
	signals := make(chan struct{})
	go func() {
		for {
			typ, _, err := guestproto.ReadTyped(c2)
			if err != nil {
				return
			}
			if typ == guestproto.FrameSignal {
				close(signals)
				return
			}
		}
	}()
	go func() {
		defer c2.Close()
		_ = guestproto.WriteTyped(c2, guestproto.FrameStdout, []byte("output of "+x.argv[0]+"\n"))
		code := 0
		select {
		case code = <-x.end:
		case <-signals:
			code = 143
		}
		f.mu.Lock()
		x.code = &code
		f.mu.Unlock()
		b, _ := json.Marshal(guestproto.Exit{ExitCode: code})
		_ = guestproto.WriteTyped(c2, guestproto.FrameExit, b)
	}()
	return c1, nil
}

func (f *fakeBoxes) CollectWork(ctx context.Context, key string, req sandbox.WorkRequest, fn func(*sandbox.Work, func(context.Context, io.Writer) error, func(context.Context, io.Writer) error) error) error {
	if b, err := f.Lookup(key); err != nil || b.State == sandbox.StateRemoving {
		return &sandbox.Error{Code: sandbox.CodeNotFound, Message: "no sandbox"}
	}
	w := &sandbox.Work{Repository: "/r", Base: strings.Repeat("a", 40), Commit: strings.Repeat("b", 40), CommitCount: 1,
		Diff: &review.Diff{Changes: []review.Change{{Path: "x", Kind: review.KindAdded, LinesAdded: 5, LinesDeleted: 1}}}}
	text := func(s string) func(context.Context, io.Writer) error {
		return func(_ context.Context, w io.Writer) error { _, err := io.WriteString(w, s); return err }
	}
	return fn(w, text("pack of "+key), text("patch of "+key+": "+req.Message))
}

func (f *fakeBoxes) ImportWork(_ context.Context, id string, w sandbox.Work, pack io.Reader, branch string) (*sandbox.BranchResult, error) {
	b, _ := io.ReadAll(pack)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.picked = append(f.picked, fmt.Sprintf("%s %s %s", id, branch, b))
	return &sandbox.BranchResult{Work: w, Branch: branch, Created: true}, nil
}

func (f *fakeBoxes) ForgetWork(name string, w sandbox.Work) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, "forget "+name+" "+w.Commit[:2])
	return nil
}

func (f *fakeBoxes) DiffWork(_ context.Context, w io.Writer, a, b sandbox.WorkPack) error {
	x, _ := io.ReadAll(a.Pack)
	y, _ := io.ReadAll(b.Pack)
	_, err := fmt.Fprintf(w, "%s -> %s", x, y)
	return err
}

func (f *fakeBoxes) logged() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.log)
}

func testRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "first"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return dir
}

func newService(t *testing.T, f *fakeBoxes, dir string, parallel int) *Service {
	t.Helper()
	s, err := New(bg, Options{Sandboxes: f, Dir: dir, Settings: func() config.Settings { return config.Settings{Tasks: config.Tasks{Parallel: parallel}} }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// waitFor waits until the task is as ok tells.
func waitFor(t *testing.T, s *Service, key string, ok func(*Task) bool) *Task {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		task, err := s.Get(key)
		if err != nil {
			t.Fatal(err)
		}
		if ok(task) {
			return task
		}
		if time.Now().After(deadline) {
			b, _ := json.Marshal(task)
			t.Fatalf("the task is not in the state: %s", b)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func ended(t *Task) bool { return !t.Active() }

func readLog(t *testing.T, s *Service, key string, n int, check bool) string {
	t.Helper()
	f, err := s.Log(key, n, check)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b, _ := io.ReadAll(f)
	return string(b)
}

func TestTaskRun(t *testing.T) {
	f := newBoxes()
	f.code = func(argv []string, name string) (int, bool) {
		if argv[0] == "sh" && name == "fix-the-login-2" {
			return 1, true
		}
		return 0, true
	}
	s := newService(t, f, t.TempDir(), 2)
	repo := testRepo(t)
	task, err := s.Create(bg, Spec{Prompt: "Fix the login!", Agents: []string{"claude", "codex"}, Count: 2, Check: "make test", Sandbox: SandboxSpec{Workspace: repo}})
	if err != nil {
		t.Fatal(err)
	}
	if task.Name != "fix-the-login" || len(task.Attempts) != 4 || task.Attempts[1].Agent != "codex" || task.Attempts[2].Agent != "claude" || task.Sandbox.Mode != sandbox.ModeClone {
		t.Fatalf("task %+v", task)
	}
	task = waitFor(t, s, task.ID, ended)
	for _, a := range task.Attempts {
		r := a.Result
		if a.State != StateSucceeded || a.ExitCode == nil || r == nil || r.Files != 1 || r.LinesAdded != 5 || r.LinesDeleted != 1 || !r.Pack {
			t.Errorf("attempt %+v", a)
		}
		if a.Check.Passed() != (a.Number != 2) {
			t.Errorf("attempt %d: check %+v", a.Number, a.Check)
		}
	}
	if f.most > 2 {
		t.Errorf("%d sandboxes ran at the same time, want at most 2", f.most)
	}
	if log := f.logged(); !slices.Contains(log, "base /w "+task.Base) || !slices.Contains(log, "stop id-fix-the-login-1") {
		t.Errorf("log %q", log)
	}
	if got := readLog(t, s, task.Name, 1, false); !strings.Contains(got, "output of claude") {
		t.Errorf("log %q", got)
	}
	if got := readLog(t, s, task.ID[:6], 1, true); got != "output of sh\n" {
		t.Errorf("check log %q", got)
	}

	var out bytes.Buffer
	if err := s.Diff(bg, &out, task.Name, 2, 0); err != nil || out.String() != "patch of id-fix-the-login-2: Fix the login!" {
		t.Errorf("diff %q: %v", out.String(), err)
	}
	out.Reset()
	if err := s.Diff(bg, &out, task.Name, 1, 3); err != nil || out.String() != "pack of id-fix-the-login-1 -> pack of id-fix-the-login-3" {
		t.Errorf("diff of two attempts %q: %v", out.String(), err)
	}
	res, err := s.Pick(bg, task.Name, 3, "")
	if err != nil || res.Branch != "sandpit/fix-the-login-3" || !slices.Equal(f.picked, []string{"id-fix-the-login-3 sandpit/fix-the-login-3 pack of id-fix-the-login-3"}) {
		t.Errorf("pick %+v %q: %v", res, f.picked, err)
	}

	// The same prompt gets another name.
	if next, err := s.Create(bg, Spec{Prompt: "fix the login", Agents: []string{"claude"}, Sandbox: SandboxSpec{Workspace: repo}}); err != nil || next.Name != "fix-the-login-2" {
		// fix-the-login-2 is a sandbox of the first task, and the sandbox of
		// the new task is fix-the-login-2-1.
		t.Errorf("second task %+v: %v", next, err)
	}
	// The logs, the results and the records count until the remove.
	if n := s.Usage(); n < 100 {
		t.Errorf("usage before the remove: %d bytes", n)
	}
	if err := s.Remove(bg, task.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(task.ID); !hasCode(err, sandbox.CodeNotFound) {
		t.Errorf("get after the remove: %v", err)
	}
	if _, err := os.Stat(s.dir(task.ID)); !os.IsNotExist(err) {
		t.Errorf("the folder stays: %v", err)
	}
	if log := f.logged(); !slices.Contains(log, "forget fix-the-login-3 bb") {
		t.Errorf("the branches of the attempts stay: %q", log)
	}
}

// The agent and the check run in the folder of the user, also in a clone.
func TestTaskFolder(t *testing.T) {
	f := newBoxes()
	s := newService(t, f, t.TempDir(), 1)
	repo := testRepo(t)
	sub := filepath.Join(repo, "web", "app")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	spec := Spec{Name: "web", Prompt: "x", Agents: []string{"claude"}, Check: "make test", Sandbox: SandboxSpec{Workspace: sub}}
	if _, err := s.Create(bg, spec); !hasCode(err, sandbox.CodeInvalid) || !strings.Contains(err.Error(), "does not have the folder web/app") {
		t.Fatalf("a folder that is not in the commit: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sub, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "."}, {"-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", "web"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	task, err := s.Create(bg, spec)
	if err != nil || task.Folder != "web/app" || task.Sandbox.Workspace != task.Repository {
		t.Fatalf("task %+v: %v", task, err)
	}
	task = waitFor(t, s, "web", ended)
	for _, id := range []string{task.Attempts[0].Exec, task.Attempts[0].CheckExec} {
		if x := f.execs[id]; x == nil || x.dir != "/w/web/app" {
			t.Errorf("exec %s: %+v", id, x)
		}
	}
	// The workspace of review mode is the folder.
	spec.Name, spec.Sandbox.Mode = "review", sandbox.ModeReview
	if task, err = s.Create(bg, spec); err != nil || task.Folder != "web/app" || task.Sandbox.Workspace != sub {
		t.Fatalf("task %+v: %v", task, err)
	}
	task = waitFor(t, s, "review", ended)
	if x := f.execs[task.Attempts[0].Exec]; x.dir != "" {
		t.Errorf("exec in review mode: %+v", x)
	}
}

func TestTaskAgentHint(t *testing.T) {
	hint := agentHint(bg, newBoxes())
	if !strings.Contains(hint, "claude, ") || !strings.Contains(hint, "of-the-user") || strings.Contains(hint, "shell") || strings.Contains(hint, "broken") {
		t.Errorf("hint %q", hint)
	}
	for _, name := range []string{"nobody", "shell"} {
		sp := Spec{Prompt: "x", Agents: []string{name}, Sandbox: SandboxSpec{Workspace: "/w"}}
		var e *sandbox.Error
		if err := sp.check(bg, newBoxes()); !errors.As(err, &e) || e.Hint != hint {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestTaskHold checks that the commits of an attempt stay out of the
// repository until the last attempt of its task ended.
func TestTaskHold(t *testing.T) {
	f := newBoxes()
	// The first attempt ends at once, and the second one waits.
	f.code = func(_ []string, name string) (int, bool) { return 0, name != "hold-2" }
	var mu sync.Mutex
	atStop := map[string]string{}
	f.stopping = func(key string) {
		f.mu.Lock()
		hold, sb := f.hold, f.byID(key)
		f.mu.Unlock()
		why := hold(sb)
		mu.Lock()
		defer mu.Unlock()
		atStop[sb.Name] = why
	}
	s := newService(t, f, t.TempDir(), 2)
	task, err := s.Create(bg, Spec{Prompt: "x", Name: "hold", Agents: []string{"claude"}, Count: 2, Sandbox: SandboxSpec{Workspace: testRepo(t)}})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, s, "hold", func(t *Task) bool { return t.Attempts[0].State.Final() && t.Attempts[1].State == StateRunning })
	first, err := f.Lookup("hold-1")
	if err != nil {
		t.Fatal(err)
	}
	const want = "The task keeps the result. See it with: sandpit task ls hold"
	if why := s.hold(first); !strings.HasSuffix(why, want) {
		t.Errorf("while an attempt runs: %q", why)
	}
	for name, sb := range map[string]*sandbox.Sandbox{"no task": {}, "another task": {Labels: map[string]string{LabelTask: "0123456789ab"}}} {
		if why := s.hold(sb); why != "" {
			t.Errorf("a sandbox of %s: %q", name, why)
		}
	}
	f.mu.Lock()
	for id, x := range f.execs {
		if strings.HasPrefix(id, "id-hold-2.") && x.code == nil {
			x.end <- 0
		}
	}
	f.mu.Unlock()
	waitFor(t, s, task.ID, ended)
	mu.Lock()
	defer mu.Unlock()
	if len(atStop) != 2 || !strings.HasSuffix(atStop["hold-1"], want) || !strings.HasSuffix(atStop["hold-2"], want) {
		t.Errorf("at the stops: %q", atStop)
	}
	if why := s.hold(first); why != "" {
		t.Errorf("after the end of the task: %q", why)
	}
}

func TestLimit(t *testing.T) {
	for d, want := range map[time.Duration]string{2 * time.Hour: "2h", 90 * time.Second: "1m30s", 20 * time.Second: "20s", 10 * time.Minute: "10m", 100 * time.Minute: "1h40m"} {
		if got := limit(d); got != want {
			t.Errorf("limit(%s) = %s, want %s", d, got, want)
		}
	}
}

func TestTaskFailures(t *testing.T) {
	f := newBoxes()
	f.code = func(argv []string, _ string) (int, bool) { return 7, argv[0] != "codex" }
	s := newService(t, f, t.TempDir(), 4)
	repo := testRepo(t)
	task, err := s.Create(bg, Spec{Name: "bad", Prompt: "x", Agents: []string{"claude", "codex"}, Check: "true", Timeout: time.Second, Sandbox: SandboxSpec{Workspace: repo}})
	if err != nil {
		t.Fatal(err)
	}
	task = waitFor(t, s, task.ID, ended)
	for i, want := range []string{"exit code 7", "the agent did not end in the time limit of 1s"} {
		a := task.Attempts[i]
		// The work of an agent that failed stays, and there is no check.
		if a.State != StateFailed || !strings.Contains(a.Error, want) || a.Result == nil || a.Check != nil {
			t.Errorf("attempt %+v, want the error %q", a, want)
		}
	}
}

// The end of a command with the exit code 143 is not news of the agent when the
// user removed the sandbox.
func TestTaskSandboxRemoved(t *testing.T) {
	f := newBoxes()
	f.code = func(argv []string, name string) (int, bool) { return 0, argv[0] == "claude" && name == "gone-2" }
	s := newService(t, f, t.TempDir(), 4)
	_, err := s.Create(bg, Spec{Name: "gone", Prompt: "x", Agents: []string{"claude"}, Count: 2, Check: "make test", KeepRunning: true, Sandbox: SandboxSpec{Workspace: testRepo(t)}})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, s, "gone", func(t *Task) bool {
		return t.Attempts[0].State == StateRunning && t.Attempts[1].State == StateChecking
	})
	f.removeRunning("gone-1")
	f.removeRunning("gone-2")
	task := waitFor(t, s, "gone", ended)
	if a := task.Attempts[0]; a.State != StateFailed || a.Error != "the sandbox was removed before the agent ended" || a.Hint == "" {
		t.Errorf("attempt %+v", a)
	}
	if a := task.Attempts[1]; a.State != StateSucceeded || a.Check.ExitCode != nil || a.Check.Error != "the sandbox was removed before the check ended" {
		t.Errorf("attempt %+v, check %+v", a, a.Check)
	}
}

// The end of a task is news one time, after its last attempt. A stop by the
// user is no news.
func TestTaskEnded(t *testing.T) {
	f := newBoxes()
	f.code = func(argv []string, name string) (int, bool) {
		return map[string]int{"news-2": 3}[name], !strings.HasPrefix(name, "stop")
	}
	news := make(chan *Task, 10)
	s, err := New(bg, Options{Sandboxes: f, Dir: t.TempDir(), Ended: func(t *Task) { news <- t }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	repo := testRepo(t)
	for _, name := range []string{"stop", "news"} {
		if _, err := s.Create(bg, Spec{Name: name, Prompt: "x", Agents: []string{"claude"}, Count: 3, Parallel: 2, Sandbox: SandboxSpec{Workspace: repo}}); err != nil {
			t.Fatal(err)
		}
		if name == "stop" {
			if _, err := s.Stop(bg, name, 0); err != nil {
				t.Fatal(err)
			}
		}
	}
	waitFor(t, s, "news", ended)
	s.Close()
	close(news)
	var got []string
	for task := range news {
		var states []string
		for _, a := range task.Attempts {
			states = append(states, string(a.State))
		}
		got = append(got, task.Name+" "+strings.Join(states, " "))
	}
	if want := []string{"news succeeded failed succeeded"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestTaskEndedInStop ends an attempt while the user stops another one. The
// end is news only when it comes after the stop started.
func TestTaskEndedInStop(t *testing.T) {
	f := newBoxes()
	f.code = func([]string, string) (int, bool) { return 0, false }
	hold, stopping := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	f.stopping = func(key string) {
		if key == "id-job-1" {
			close(stopping)
			<-hold
		}
	}
	news := make(chan *Task, 10)
	// The default limit is 1 on a computer with 3 processors or less.
	two := func() config.Settings { return config.Settings{Tasks: config.Tasks{Parallel: 2}} }
	s, err := New(bg, Options{Sandboxes: f, Dir: t.TempDir(), Settings: two, Ended: func(t *Task) { news <- t }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { release(); s.Close() })
	if _, err := s.Create(bg, Spec{Name: "job", Prompt: "x", Agents: []string{"claude"}, Count: 2, Parallel: 2, Sandbox: SandboxSpec{Workspace: testRepo(t)}}); err != nil {
		t.Fatal(err)
	}
	task := waitFor(t, s, "job", func(t *Task) bool {
		return t.Attempts[0].State == StateRunning && t.Attempts[1].State == StateRunning
	})
	stopped := make(chan error, 1)
	go func() {
		_, err := s.Stop(bg, "job", 1)
		stopped <- err
	}()
	<-stopping
	f.mu.Lock()
	f.execs[task.Attempts[1].Exec].end <- 0
	f.mu.Unlock()
	waitFor(t, s, "job", func(t *Task) bool { return t.Attempts[1].State.Final() })
	release()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	s.Close()
	close(news)
	var got []State
	for task := range news {
		got = append(got, task.Attempts[0].State, task.Attempts[1].State)
	}
	if want := []State{StateStopped, StateSucceeded}; !slices.Equal(got, want) {
		t.Errorf("the ended tasks have the attempts %q, want %q", got, want)
	}
}

func TestTaskStop(t *testing.T) {
	f := newBoxes()
	f.code = func([]string, string) (int, bool) { return 0, false }
	s := newService(t, f, t.TempDir(), 4)
	if _, err := s.Create(bg, Spec{Name: "long", Prompt: "x", Agents: []string{"claude"}, Count: 3, Parallel: 1, Sandbox: SandboxSpec{Workspace: testRepo(t)}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, s, "long", func(t *Task) bool { return t.Attempts[0].State == StateRunning })
	if err := s.Remove(bg, "long", false); !hasCode(err, sandbox.CodeConflict) {
		t.Errorf("remove of a running task: %v", err)
	}
	task, err := s.Stop(bg, "long", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range task.Attempts {
		if a.State != StateStopped {
			t.Errorf("attempt %+v", a)
		}
	}
	if log := f.logged(); !slices.Contains(log, "stop id-long-1") || slices.Contains(log, "create long-2") {
		t.Errorf("log %q", log)
	}
	if _, err := s.Pick(bg, "long", 1, ""); !hasCode(err, sandbox.CodeConflict) {
		t.Errorf("pick with no result: %v", err)
	}
}

// A new daemon goes on with the attempts of the old one.
func TestTaskRestart(t *testing.T) {
	f := newBoxes()
	f.code = func([]string, string) (int, bool) { return 0, false }
	dir := t.TempDir()
	s := newService(t, f, dir, 1)
	if _, err := s.Create(bg, Spec{Name: "job", Prompt: "x", Agents: []string{"claude"}, Count: 2, Sandbox: SandboxSpec{Workspace: testRepo(t)}}); err != nil {
		t.Fatal(err)
	}
	task := waitFor(t, s, "job", func(t *Task) bool { return t.Attempts[0].State == StateRunning })
	s.Close()
	f.mu.Lock()
	f.code = func([]string, string) (int, bool) { return 0, true }
	x := f.execs[task.Attempts[0].Exec]
	f.mu.Unlock()
	if x.code != nil || slices.Contains(f.logged(), "stop id-job-1") {
		t.Fatal("the stop of the daemon ended the command")
	}
	s = newService(t, f, dir, 1)
	x.end <- 0
	x.end <- 0
	task = waitFor(t, s, "job", ended)
	if a := task.Attempts[0]; a.State != StateSucceeded || a.Exec == "" || a.Result == nil {
		t.Errorf("attempt %+v", a)
	}
	n := 0
	for _, l := range f.logged() {
		if l == "create job-1" {
			n++
		}
	}
	if n != 1 || task.Attempts[1].State != StateSucceeded {
		t.Errorf("%d creates of the first sandbox, second attempt %+v", n, task.Attempts[1])
	}
	// The guest gives the output again to the new daemon.
	if got := readLog(t, s, "job", 1, false); strings.Count(got, "output of claude") != 1 || strings.Contains(got, "[sandpit") {
		t.Errorf("log %q", got)
	}
}

// An agent that ends while no daemon runs did not reach its time limit.
func TestTaskEndsWithNoDaemon(t *testing.T) {
	f := newBoxes()
	f.code = func(argv []string, _ string) (int, bool) { return 0, argv[0] == "sh" }
	dir := t.TempDir()
	s := newService(t, f, dir, 1)
	if _, err := s.Create(bg, Spec{Name: "job", Prompt: "x", Agents: []string{"claude"}, Check: "true", Timeout: time.Second, Sandbox: SandboxSpec{Workspace: testRepo(t)}}); err != nil {
		t.Fatal(err)
	}
	task := waitFor(t, s, "job", func(t *Task) bool { return t.Attempts[0].State == StateRunning })
	s.Close()
	f.mu.Lock()
	x := f.execs[task.Attempts[0].Exec]
	code := 0
	x.code = &code
	f.mu.Unlock()
	x.end <- 0
	x.end <- 0
	time.Sleep(time.Until(task.Attempts[0].StartedAt.Add(1100 * time.Millisecond)))
	s = newService(t, f, dir, 1)
	task = waitFor(t, s, "job", ended)
	if a := task.Attempts[0]; a.State != StateSucceeded || a.Error != "" || a.ExitCode == nil || !a.Check.Passed() {
		t.Errorf("attempt %+v", a)
	}
}

func TestTaskChecks(t *testing.T) {
	s := newService(t, newBoxes(), t.TempDir(), 1)
	repo := testRepo(t)
	ok := Spec{Prompt: "x", Agents: []string{"claude"}, Sandbox: SandboxSpec{Workspace: repo}}
	for name, change := range map[string]func(*Spec){
		"empty prompt":   func(s *Spec) { s.Prompt = " " },
		"option prompt":  func(s *Spec) { s.Prompt = "--help" },
		"long prompt":    func(s *Spec) { s.Prompt = strings.Repeat("x", MaxPrompt+1) },
		"no agent":       func(s *Spec) { s.Agents = nil },
		"other agent":    func(s *Spec) { s.Agents = []string{"nobody"} },
		"shell":          func(s *Spec) { s.Agents = []string{"shell"} },
		"many":           func(s *Spec) { s.Count = MaxAttempts + 1 },
		"direct":         func(s *Spec) { s.Sandbox.Mode = sandbox.ModeDirect },
		"no workspace":   func(s *Spec) { s.Sandbox.Workspace = "" },
		"name":           func(s *Spec) { s.Name = "../x" },
		"time":           func(s *Spec) { s.Timeout = 48 * time.Hour },
		"no repository":  func(s *Spec) { s.Sandbox.Workspace = filepath.Dir(repo) },
		"NUL in a check": func(s *Spec) { s.Check = "a\x00b" },
	} {
		sp := ok
		change(&sp)
		if _, err := s.Create(bg, sp); !hasCode(err, sandbox.CodeInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := SpecOf(sandbox.CreateRequest{Worktree: "x"}); !hasCode(err, sandbox.CodeInvalid) {
		t.Errorf("worktree: %v", err)
	}
	for in, want := range map[string]string{"Fix the login": "fix-the-login", "?!": "task", "Ünïcode": "n-code", "x": "task", strings.Repeat("a", 90): strings.Repeat("a", 28)} {
		if got := slug(in); got != want {
			t.Errorf("slug(%q) = %q, want %q", in, got, want)
		}
	}
}

// After a new attach, the guest gives the last part of the output again.
func TestLogResume(t *testing.T) {
	var all []byte
	for i := range 60000 {
		all = fmt.Appendf(all, "line %d\n", i)
	}
	last := func(n int) []byte { return all[max(0, n-maxReplay):n] }
	for name, c := range map[string]struct {
		have, replay, more []byte
		note               bool
	}{
		"short output":         {all[:100], all[:200], all[200:300], false},
		"nothing new":          {all[:100], all[:100], nil, false},
		"end of a long output": {all[:400000], last(400050), all[400050:400100], false},
		"lost lines":           {all[:100], last(400000), all[400000:400100], true},
		"no output before":     {nil, all[:100], all[100:200], false},
	} {
		file := filepath.Join(t.TempDir(), "log")
		l, err := openLog(file)
		if err != nil {
			t.Fatal(err)
		}
		l.write(c.have)
		l.close()
		if l, err = openLog(file); err != nil {
			t.Fatal(err)
		}
		l.resume()
		for part := range slices.Chunk(c.replay, 32<<10) {
			l.write(part)
		}
		l.write(c.more)
		l.close()
		got, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		want := all[:len(c.have)]
		if c.note {
			want = slices.Concat(c.have, []byte("\n[sandpit: the daemon connected to the command again, so some lines can be missing or can be here two times]\n"), c.replay, c.more)
		} else if n := bytes.Index(all, c.replay) + len(c.replay) + len(c.more); n > len(want) {
			want = all[:n]
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: the log has %d bytes, want %d", name, len(got), len(want))
		}
	}
}

// The output of a quiet command does not wait for the next output.
func TestLogResumeQuiet(t *testing.T) {
	file := filepath.Join(t.TempDir(), "log")
	l, err := openLog(file)
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	l.write([]byte("one\n"))
	l.resume()
	l.write([]byte("one\ntwo\n"))
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if string(b) == "one\ntwo\n" {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("log %q", b)
		}
	}
}

// A guest or a host with much work can send the output again in parts, and the
// connection can close in the meantime. The log has each line one time.
func TestLogResumeParts(t *testing.T) {
	var all []byte
	for i := range 3000 {
		all = fmt.Appendf(all, "line %d\n", i)
	}
	have, half := all[:len(all)-1000], all[:len(all)/2]
	for name, connect := range map[string]func(l *logFile){
		"a pause": func(l *logFile) {
			l.write(half)
			time.Sleep(3 * replayQuiet)
			l.write(all[len(half):])
		},
		"a lost connection": func(l *logFile) {
			l.write(half)
			l.resume()
			l.write(all)
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				file := filepath.Join(t.TempDir(), "log")
				l, err := openLog(file)
				if err != nil {
					t.Fatal(err)
				}
				l.write(have)
				l.resume()
				connect(l)
				time.Sleep(2 * replayQuiet)
				synctest.Wait()
				if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, all) {
					t.Errorf("the log has %d bytes, want %d: %v", len(got), len(all), err)
				}
				// The end of the command in a part of the output.
				l.resume()
				l.write(half)
				l.close()
				if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, all) {
					t.Errorf("after the end, the log has %d bytes, want %d: %v", len(got), len(all), err)
				}
			})
		})
	}
}

func FuzzOverlap(f *testing.F) {
	f.Add([]byte("abcab"), []byte("abcd"))
	f.Add([]byte("aaaa"), []byte("aa"))
	f.Add([]byte(""), []byte("a"))
	f.Fuzz(func(t *testing.T, a, b []byte) {
		want := 0
		for n := min(len(a), len(b)); n > 0; n-- {
			if bytes.Equal(a[len(a)-n:], b[:n]) {
				want = n
				break
			}
		}
		if got := overlap(a, b); got != want {
			t.Errorf("overlap(%q, %q) = %d, want %d", a, b, got, want)
		}
	})
}

func TestLogFile(t *testing.T) {
	name := filepath.Join(t.TempDir(), "log")
	l, err := openLog(name)
	if err != nil {
		t.Fatal(err)
	}
	block := bytes.Repeat([]byte("x"), 1<<20)
	for range maxLog>>20 + 5 {
		l.write(block)
	}
	l.write([]byte("the end"))
	l.close()
	b, err := os.ReadFile(name)
	if err != nil || len(b) > maxLog+logTail+200 || !bytes.HasSuffix(b, []byte("the end")) || !bytes.Contains(b, []byte("the log is too large")) {
		t.Errorf("%d bytes, %v", len(b), err)
	}
}
