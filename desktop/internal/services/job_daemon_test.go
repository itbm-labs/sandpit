package services

import (
	"context"
	"io"
	"net"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The jobs beside other clients, after a stop of the daemon, and at the end
// of the app.

// polls sets the number of polls until an operation ends.
func (e *jobEnv) polls(n int) {
	e.srv.Lock()
	defer e.srv.Unlock()
	e.srv.OpPolls = n
}

// rules returns the decisions of the rules of a sandbox.
func (e *jobEnv) rules(name string) []api.RuleDecision {
	e.srv.Lock()
	defer e.srv.Unlock()
	var out []api.RuleDecision
	for _, r := range e.srv.Rules {
		if str(r.Sandbox) == name {
			out = append(out, r.Decision)
		}
	}
	return out
}

// forget makes the fake a daemon that started again: it has no operation of
// the time before. Each sandbox whose create runs gets the state.
func (e *jobEnv) forget(state api.SandboxState) {
	e.srv.Lock()
	defer e.srv.Unlock()
	clear(e.srv.Operations)
	for _, sb := range e.srv.Sandboxes {
		sb.State = state
	}
}

// The end of the app during a create must not lose the network choice: the
// sandbox stays, and the user can start it.
func TestJobNetworkRuleBeforeEnd(t *testing.T) {
	e := newJobEnv(t)
	e.addTemplate(officialRef(t, "claude-code"))
	e.polls(100000)
	j, err := e.set.Job.CreateSandbox(context.Background(), claudeRequest(t), NetworkDenyAll)
	if err != nil {
		t.Fatal(err)
	}
	// The end comes at once, also before the job has the name of the
	// sandbox.
	if err := e.set.Job.ServiceShutdown(); err != nil {
		t.Fatal(err)
	}
	end := e.end(j.ID)
	if end.State != JobCancelled || end.Name == "" {
		t.Fatalf("the job %+v", end)
	}
	if n := e.sandboxes(); n != 1 {
		t.Errorf("%d sandboxes, want 1: the daemon goes on", n)
	}
	if got := e.rules(end.Name); !slices.Equal(got, []api.RuleDecision{api.RuleDecisionDeny}) {
		t.Errorf("the rules of the sandbox %v, want deny", got)
	}
	if _, err := e.set.Job.CreateSandbox(context.Background(), claudeRequest(t), NetworkDefault); errCode(err) != CodeConflict {
		t.Errorf("a create after the end of the app = %v", err)
	}
	if n := e.sandboxes(); n != 1 {
		t.Errorf("%d sandboxes after the end of the app", n)
	}
}

// Another client makes the sandbox of the request first, and the daemon still
// makes its template. The job never removes this sandbox and never changes
// its rules.
func TestJobOtherClientDuringBuild(t *testing.T) {
	ctx := context.Background()
	for _, old := range []bool{false, true} {
		for _, network := range []NetworkAccess{NetworkDefault, NetworkDenyAll} {
			t.Run(map[bool]string{false: "new daemon ", true: "old daemon "}[old]+string(network), func(t *testing.T) {
				e := newJobEnv(t)
				e.srv.Lock()
				e.srv.NoReused = old
				e.srv.Unlock()
				e.addTemplate(officialtemplates.DefaultBaseImage())
				e.polls(100000)
				req := claudeRequest(t)
				if _, err := e.set.Sandbox.Create(ctx, req); err != nil {
					t.Fatal(err)
				}
				j, err := e.set.Job.CreateSandbox(ctx, req, network)
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(j.Phases, []JobPhase{PhaseCreate}) {
					t.Errorf("phases %v: the job makes no template", j.Phases)
				}
				waitFor(t, "the sandbox of the job", func() bool { return e.job(j.ID).Sandbox != "" })
				if err := e.set.Job.Cancel(ctx, j.ID); err != nil {
					t.Fatal(err)
				}
				e.polls(1)
				end := e.end(j.ID)
				if end.State != JobCancelled || !end.Reused || end.Note == "" {
					t.Errorf("the job %+v", end)
				}
				if n := e.sandboxes(); n != 1 {
					t.Errorf("%d sandboxes after the cancel, want the one of the other client", n)
				}
				if got := e.rules(end.Name); len(got) != 0 {
					t.Errorf("the job added the rules %v to the sandbox of the other client", got)
				}
			})
		}
	}
}

// Two jobs for one folder: only one of them made the sandbox.
func TestJobTwoForOneFolder(t *testing.T) {
	for _, old := range []bool{false, true} {
		e := newJobEnv(t)
		e.srv.Lock()
		e.srv.NoReused = old
		e.srv.Unlock()
		e.addTemplate(officialRef(t, "claude-code"))
		e.polls(100)
		req := claudeRequest(t)
		a := e.create(req)
		req.Start = ptr(false)
		b := e.create(req)
		if a.ID == b.ID {
			t.Fatal("one job for two requests")
		}
		x, y := e.end(a.ID), e.end(b.ID)
		if x.State != JobSucceeded || y.State != JobSucceeded || x.Sandbox != y.Sandbox || x.Reused || !y.Reused {
			t.Errorf("old daemon %v: the jobs %+v and %+v", old, x, y)
		}
	}
}

// Two equal requests at the same time are one job.
func TestJobSameRequestAtOnce(t *testing.T) {
	e := newJobEnv(t)
	e.addTemplate(officialRef(t, "claude-code"))
	e.polls(100)
	req := claudeRequest(t)
	ids := make(chan string, 4)
	for range cap(ids) {
		go func() {
			j, err := e.set.Job.CreateSandbox(context.Background(), req, NetworkDefault)
			if err != nil {
				t.Error(err)
				ids <- ""
				return
			}
			ids <- j.ID
		}()
	}
	first := <-ids
	for range cap(ids) - 1 {
		if id := <-ids; id != first {
			t.Errorf("the jobs %q and %q for one request", first, id)
		}
	}
	if n := len(e.srv.RequestsTo("POST", "/v1/sandboxes")); n != 1 {
		t.Errorf("%d creates", n)
	}
	e.end(first)
}

// A job over the limit changes nothing in the daemon.
func TestJobLimitBeforeCall(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	e.addTemplate(officialRef(t, "claude-code"))
	e.polls(100000)
	for range MaxJobs {
		e.create(claudeRequest(t))
	}
	if _, err := e.set.Job.CreateSandbox(ctx, claudeRequest(t), NetworkDenyAll); errCode(err) != CodeConflict || AsError(err).Hint == "" {
		t.Errorf("a create over the limit = %v", err)
	}
	if n := e.sandboxes(); n != MaxJobs {
		t.Errorf("%d sandboxes, want %d", n, MaxJobs)
	}
	if _, err := e.set.Job.PullTemplate(ctx, "alpine:3.22"); errCode(err) != CodeConflict {
		t.Errorf("a download over the limit = %v", err)
	}
	if n := len(e.srv.RequestsTo("POST", "/v1/templates/pull")); n != 0 {
		t.Errorf("%d downloads", n)
	}
	if _, err := e.set.Job.BuildTemplate(ctx, "codex"); errCode(err) != CodeConflict {
		t.Errorf("a build over the limit = %v", err)
	}
	// A request that fails gives its place back.
	for _, j := range e.set.Job.List(ctx) {
		if err := e.set.Job.Cancel(ctx, j.ID); err != nil {
			t.Error(err)
		}
	}
	e.polls(0)
	waitFor(t, "the end of the jobs", func() bool {
		return !slices.ContainsFunc(e.set.Job.List(ctx), func(j Job) bool { return !j.done() })
	})
	bad := claudeRequest(t)
	bad.Template = ptr("sandpit.invalid/claude-code:0123456789ab")
	for range 2 * MaxJobs {
		if _, err := e.set.Job.CreateSandbox(ctx, bad, NetworkDefault); errCode(err) != CodeNotFound {
			t.Fatalf("a request that fails = %v", err)
		}
	}
}

// The daemon starts again while a job waits for an operation. The new daemon
// does not have the operation.
func TestJobDaemonRestart(t *testing.T) {
	ctx := context.Background()
	t.Run("pull", func(t *testing.T) {
		e := newJobEnv(t)
		e.polls(100000)
		j, err := e.set.Job.PullTemplate(ctx, "alpine:3.22")
		if err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the bytes", func() bool { return e.job(j.ID).TotalBytes > 0 })
		e.forget("")
		end := e.end(j.ID)
		if end.State != JobFailed || end.Error == nil || *end.Error != *errDaemonStopped {
			t.Errorf("the job %+v, error %+v", end, end.Error)
		}
	})
	for _, tc := range []struct {
		name    string
		state   api.SandboxState
		network NetworkAccess
		want    JobState
		left    int
	}{
		// The new daemon ended the create: the job starts the sandbox.
		{"stopped", api.SandboxStateStopped, NetworkDefault, JobSucceeded, 1},
		{"stopped with a rule", api.SandboxStateStopped, NetworkDenyAll, JobSucceeded, 1},
		// It could not end the create: no broken sandbox stays.
		{"error", api.SandboxStateError, NetworkDefault, JobFailed, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newJobEnv(t)
			e.addTemplate(officialRef(t, "claude-code"))
			e.polls(100000)
			j, err := e.set.Job.CreateSandbox(ctx, claudeRequest(t), tc.network)
			if err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the progress", func() bool { return e.job(j.ID).Detail != "" })
			e.polls(1)
			e.forget(tc.state)
			end := e.end(j.ID)
			if end.State != tc.want || (end.State == JobFailed && *end.Error != *errDaemonStopped) {
				t.Errorf("the job %+v, error %+v", end, end.Error)
			}
			if n := e.sandboxes(); n != tc.left {
				t.Errorf("%d sandboxes, want %d", n, tc.left)
			}
			if tc.left == 0 {
				return
			}
			if sb, err := e.set.Sandbox.Get(ctx, end.Sandbox); err != nil || sb.State != api.SandboxStateRunning {
				t.Errorf("the sandbox %+v, %v", sb, err)
			}
			if n := len(e.rules(end.Name)); (n == 1) != (tc.network != NetworkDefault) {
				t.Errorf("%d rules", n)
			}
		})
	}
}

// breakableProxy forwards connections to the socket of the daemon.
type breakableProxy struct {
	host string
	// broken makes the proxy take a request and close the connection.
	broken atomic.Bool
	// count is the number of the closed connections.
	count atomic.Int32
}

func newBreakableProxy(t *testing.T, socket string) *breakableProxy {
	t.Helper()
	path := filepath.Join(filepath.Dir(socket), "proxy.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	p := &breakableProxy{host: "unix://" + path}
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer in.Close()
				out, err := net.Dial("unix", socket)
				if err != nil {
					return
				}
				defer out.Close()
				go func() { _, _ = io.Copy(in, out) }()
				buf := make([]byte, 32<<10)
				for {
					n, err := in.Read(buf)
					if err != nil {
						return
					}
					if p.broken.Load() {
						p.count.Add(1)
						return
					}
					if _, err := out.Write(buf[:n]); err != nil {
						return
					}
				}
			}()
		}
	}()
	return p
}

// A connection that breaks in a poll does not end the job.
func TestJobBrokenConnection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the test needs a Unix socket")
	}
	e := newJobEnv(t)
	p := newBreakableProxy(t, e.srv.Socket)
	c, err := client.New(p.host)
	if err != nil {
		t.Fatal(err)
	}
	e.set.Job.jobs.d.Client = c
	e.polls(100000)
	start := func() *Job {
		t.Helper()
		j, err := e.set.Job.PullTemplate(context.Background(), "alpine:3.22")
		if err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the bytes", func() bool { return e.job(j.ID).TotalBytes > 0 })
		return j
	}
	j := start()
	p.broken.Store(true)
	waitFor(t, "the broken polls", func() bool { return p.count.Load() >= 2 })
	p.broken.Store(false)
	e.polls(0)
	if end := e.end(j.ID); end.State != JobSucceeded {
		t.Errorf("the job after a broken connection %+v, error %+v", end, end.Error)
	}

	// The daemon stays away.
	e.polls(100000)
	j = start()
	p.broken.Store(true)
	end := e.end(j.ID)
	if end.State != JobFailed || end.Error == nil || end.Error.Code != CodeUnavailable || end.Error.Hint != hintStartDaemon ||
		!strings.Contains(end.Error.Message, "the daemon does not answer") {
		t.Errorf("the job with no daemon %+v, error %+v", end, end.Error)
	}
}
