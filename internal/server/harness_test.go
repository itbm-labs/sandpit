package server

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// syncBuffer is a bytes.Buffer that is safe for concurrent use.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// harness runs the API on a test HTTP server with real policy, approvals,
// audit, secrets, events and settings.
type harness struct {
	t     *testing.T
	srv   *server
	ts    *httptest.Server
	pol   *policy.Engine
	appr  *approvals.Manager
	aud   *audit.Log
	sec   secrets.Store
	bus   *events.Bus
	live  *config.Live
	paths paths.Paths
	logs  *syncBuffer
	mgr   *fakeManager

	mu     sync.Mutex
	bodies [][]byte
}

type harnessOpt func(*Options)

func newHarness(t *testing.T, opts ...harnessOpt) *harness {
	t.Helper()
	dir := t.TempDir()
	p := paths.Paths{
		ConfigDir:  filepath.Join(dir, "config"),
		DataDir:    filepath.Join(dir, "data"),
		StateDir:   filepath.Join(dir, "state"),
		RuntimeDir: filepath.Join(dir, "run"),
	}
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	live, err := config.NewLive(p.SettingsFile())
	if err != nil {
		t.Fatal(err)
	}
	bus := events.NewBus(1024)
	pol, err := policy.NewEngine(policy.Options{
		Path:      p.PolicyFile(),
		Approvals: func() bool { return live.Get().Approvals.Enabled },
	})
	if err != nil {
		t.Fatal(err)
	}
	aud, err := audit.Open(audit.Options{Path: p.AuditLog(), Bus: bus})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { aud.Close() })
	appr := approvals.NewManager(approvals.Options{
		Rules: pol,
		Bus:   bus,
		Timeout: func() time.Duration {
			if d := live.Get().Approvals.Timeout.D(); d > 0 {
				return d
			}
			return 30 * time.Second
		},
	})
	logs := &syncBuffer{}
	o := Options{
		Policy:         pol,
		Approvals:      appr,
		Audit:          aud,
		Secrets:        secrets.NewMemory(),
		Bus:            bus,
		Settings:       live,
		Paths:          p,
		DefaultBackend: func() string { return "gvisor" },
		Logger:         slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	for _, fn := range opts {
		fn(&o)
	}
	s, err := build(o)
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, srv: s, pol: pol, appr: appr, aud: aud, sec: o.Secrets, bus: bus, live: live, paths: p, logs: logs}
	h.ts = httptest.NewServer(s.handler())
	t.Cleanup(h.ts.Close)
	return h
}

// withFakeManager gives the server a fake sandbox manager.
func (h *harness) withFakeManager() *fakeManager {
	h.mgr = newFakeManager()
	h.srv.mgr = h.mgr
	return h.mgr
}

// do sends a request. body is JSON (any value), raw bytes ([]byte) or nil.
func (h *harness) do(method, path string, body any, hdr ...string) (*http.Response, []byte) {
	h.t.Helper()
	var rd io.Reader
	isJSON := false
	switch b := body.(type) {
	case nil:
	case []byte:
		rd = bytes.NewReader(b)
	case string:
		rd = strings.NewReader(b)
		isJSON = true
	default:
		js, err := json.Marshal(b)
		if err != nil {
			h.t.Fatal(err)
		}
		rd = bytes.NewReader(js)
		isJSON = true
	}
	req, err := http.NewRequest(method, h.ts.URL+path, rd)
	if err != nil {
		h.t.Fatal(err)
	}
	if isJSON {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := h.ts.Client().Do(req)
	if err != nil {
		h.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		h.t.Fatalf("%s %s: read body: %v", method, path, err)
	}
	h.mu.Lock()
	h.bodies = append(h.bodies, b)
	h.mu.Unlock()
	return resp, b
}

// expect sends a request and checks the status. It decodes the JSON answer
// into out when out is not nil.
func (h *harness) expect(status int, method, path string, body, out any, hdr ...string) *http.Response {
	h.t.Helper()
	resp, b := h.do(method, path, body, hdr...)
	if resp.StatusCode != status {
		h.t.Fatalf("%s %s: status %d, want %d; body %s", method, path, resp.StatusCode, status, b)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			h.t.Fatalf("%s %s: decode %s: %v", method, path, b, err)
		}
	}
	return resp
}

// expectError checks an error answer and returns it.
func (h *harness) expectError(status int, code, method, path string, body any, hdr ...string) api.Error {
	h.t.Helper()
	var e api.Error
	resp := h.expect(status, method, path, body, &e, hdr...)
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		h.t.Errorf("%s %s: Content-Type %q", method, path, ct)
	}
	if e.Code != code || e.Message == "" {
		h.t.Fatalf("%s %s: error %+v, want code %s and a message", method, path, e, code)
	}
	return e
}

// allBodies returns all answers so far.
func (h *harness) allBodies() []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	return bytes.Join(h.bodies, []byte("\n"))
}

// fakeManager is an in-memory sandbox manager.
type fakeManager struct {
	mu        sync.Mutex
	sandboxes map[string]*sandbox.Sandbox
	ops       map[string]*sandbox.Operation
	execs     map[string]*sandbox.Exec
	creates   int
	lastReq   sandbox.CreateRequest
	lastExec  sandbox.ExecRequest
	lastWait  operationWait
	// noAgent is IsWithoutAgent of the last create or start.
	noAgent bool
	stopT   time.Duration
	force   bool
	// terminal is the terminal of the last Create, Start or Exec.
	terminal map[string]string
	// createGate, when set, holds Create until it is closed.
	createGate chan struct{}
	// errs makes a method return an error.
	errs map[string]error
	// panics makes a method panic.
	panics map[string]bool
	// files are the tar streams of CopyFrom by path.
	files map[string][]byte
	puts  []fakePut
	tmpls []sandbox.TemplateInfo
	// agents is the result of Agents, and agentCheck its last argument.
	// updates has the calls of UpdateAgent as "name@version", and agentTmpls
	// the calls of MakeAgentTemplate as "name@base".
	agents     []sandbox.AgentInfo
	agentCheck bool
	updates    []string
	agentTmpls []string
	// working is the result of SandboxOperation by sandbox ID.
	working map[string]string
	// attach makes the guest stream of an exec.
	attach func(execID string) (net.Conn, error)
	seq    int
	// guard are the guard alerts, and guardArgs the arguments of the last
	// GuardAlerts call.
	guard     []sandbox.GuardAlert
	guardArgs string
	// gets and lookups count the calls of Get and Lookup.
	gets, lookups int
	// withTree tells that the last removal was RemoveWithWorktree.
	withTree bool
	// review holds the data of review mode (diff_test.go).
	review fakeReview
	// host holds the host operations (login_test.go).
	host fakeHostOps
	// lastUpdate is the request of the last Update.
	lastUpdate sandbox.UpdateRequest
	// lastLogs is the request of the last Logs. Logs gives each element of
	// logEntries in one call, and then logErr.
	lastLogs   sandbox.LogRequest
	logEntries [][]sandbox.LogEntry
	logErr     error
}

type fakePut struct {
	key, path string
	tar       []byte
}

func newFakeManager() *fakeManager {
	m := &fakeManager{
		sandboxes: map[string]*sandbox.Sandbox{},
		ops:       map[string]*sandbox.Operation{},
		execs:     map[string]*sandbox.Exec{},
		errs:      map[string]error{},
		panics:    map[string]bool{},
		files:     map[string][]byte{},
	}
	return m
}

func (m *fakeManager) check(method string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.panics[method] {
		panic("fake panic in " + method)
	}
	return m.errs[method]
}

func notFoundErr(what, key string) error {
	return &sandbox.Error{Code: sandbox.CodeNotFound, Message: fmt.Sprintf("%s %s not found", what, key), Hint: "sandpit ls"}
}

// add adds a sandbox.
func (m *fakeManager) add(sb *sandbox.Sandbox) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sandboxes[sb.ID] = sb
}

func (m *fakeManager) findLocked(key string) *sandbox.Sandbox {
	if sb := m.sandboxes[key]; sb != nil {
		return sb
	}
	for _, sb := range m.sandboxes {
		if sb.Name == key {
			return sb
		}
	}
	return nil
}

func (m *fakeManager) newOp(kind, target string, sb *sandbox.Sandbox) *sandbox.Operation {
	m.seq++
	op := &sandbox.Operation{ID: fmt.Sprintf("op%04d", m.seq), Kind: kind, Target: target, State: sandbox.OpRunning, CreatedAt: time.Now().UTC()}
	if sb != nil {
		c := *sb
		op.Sandbox = &c
	}
	m.ops[op.ID] = op
	c := *op
	return &c
}

func (m *fakeManager) Create(ctx context.Context, req sandbox.CreateRequest) (*sandbox.Operation, error) {
	if err := m.check("Create"); err != nil {
		return nil, err
	}
	m.mu.Lock()
	gate := m.createGate
	m.mu.Unlock()
	if gate != nil {
		<-gate
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.noAgent = sandbox.IsWithoutAgent(ctx)
	m.creates++
	m.lastReq = req
	m.terminal = sandbox.TerminalOf(ctx)
	id := fmt.Sprintf("%012x", m.creates)
	sb := &sandbox.Sandbox{ID: id, Name: req.Name, Agent: req.Agent, State: sandbox.StateCreating, Mode: sandbox.ModeMountless, Backend: "gvisor", CreatedAt: time.Now().UTC()}
	if sb.Name == "" {
		sb.Name = req.Agent + "-x"
	}
	m.sandboxes[id] = sb
	return m.newOp(sandbox.OpCreate, id, sb), nil
}

func (m *fakeManager) lifecycle(method, kind, key string) (*sandbox.Operation, error) {
	if err := m.check(method); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	sb := m.findLocked(key)
	if sb == nil {
		return nil, notFoundErr("sandbox", key)
	}
	return m.newOp(kind, sb.ID, sb), nil
}

func (m *fakeManager) Start(ctx context.Context, key string) (*sandbox.Operation, error) {
	m.mu.Lock()
	m.terminal, m.noAgent = sandbox.TerminalOf(ctx), sandbox.IsWithoutAgent(ctx)
	m.mu.Unlock()
	return m.lifecycle("Start", sandbox.OpStart, key)
}

func (m *fakeManager) Stop(_ context.Context, key string, timeout time.Duration) (*sandbox.Operation, error) {
	m.mu.Lock()
	m.stopT = timeout
	m.mu.Unlock()
	return m.lifecycle("Stop", sandbox.OpStop, key)
}

func (m *fakeManager) Restart(_ context.Context, key string, timeout time.Duration) (*sandbox.Operation, error) {
	m.mu.Lock()
	m.stopT = timeout
	m.mu.Unlock()
	return m.lifecycle("Restart", sandbox.OpRestart, key)
}

// Logs gives logEntries one after the other, and logErr at the end.
func (m *fakeManager) Logs(_ context.Context, key string, req sandbox.LogRequest, emit func([]sandbox.LogEntry) error) error {
	if err := m.check("Logs"); err != nil {
		return err
	}
	m.mu.Lock()
	m.lastLogs = req
	entries, err, sb := m.logEntries, m.logErr, m.findLocked(key)
	m.mu.Unlock()
	if sb == nil {
		return notFoundErr("sandbox", key)
	}
	for _, l := range entries {
		if err := emit(l); err != nil {
			return err
		}
	}
	return err
}

func (m *fakeManager) Update(ctx context.Context, key string, req sandbox.UpdateRequest) (*sandbox.Sandbox, error) {
	if err := m.check("Update"); err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.lastUpdate = req
	m.mu.Unlock()
	return m.Get(ctx, key)
}

func (m *fakeManager) Remove(_ context.Context, key string, force bool) (*sandbox.Operation, error) {
	m.mu.Lock()
	m.force, m.withTree = force, false
	m.mu.Unlock()
	return m.lifecycle("Remove", sandbox.OpRemove, key)
}

func (m *fakeManager) RemoveWithWorktree(_ context.Context, key string, force bool) (*sandbox.Operation, error) {
	m.mu.Lock()
	m.force, m.withTree = force, true
	m.mu.Unlock()
	return m.lifecycle("RemoveWithWorktree", sandbox.OpRemove, key)
}

// The guard alerts of the fake manager are in m.guard.
func (m *fakeManager) GuardAlerts(key string, closed bool) ([]sandbox.GuardAlert, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.guardArgs = fmt.Sprint(key, " ", closed)
	return slices.Clone(m.guard), nil
}

func (m *fakeManager) guardAlert(id, state string) (*sandbox.GuardAlert, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.guard {
		if m.guard[i].ID == id {
			if state != "" {
				m.guard[i].State = state
			}
			a := m.guard[i]
			return &a, nil
		}
	}
	return nil, &sandbox.Error{Code: sandbox.CodeNotFound, Message: "there is no guard alert " + id}
}

func (m *fakeManager) GuardChange(id string) (*sandbox.GuardChange, error) {
	a, err := m.guardAlert(id, "")
	if err != nil {
		return nil, err
	}
	return &sandbox.GuardChange{GuardAlert: *a, Diff: "@@ -0,0 +1,1 @@\n+x\n"}, nil
}

func (m *fakeManager) RestoreGuardAlert(_ context.Context, id string) (*sandbox.GuardAlert, error) {
	return m.guardAlert(id, "restored")
}

func (m *fakeManager) AcceptGuardAlert(id string) (*sandbox.GuardAlert, error) {
	return m.guardAlert(id, "accepted")
}

func (m *fakeManager) RemoveGuardAlert(id string) error {
	if _, err := m.guardAlert(id, ""); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.guard = slices.DeleteFunc(m.guard, func(a sandbox.GuardAlert) bool { return a.ID == id })
	return nil
}

func (m *fakeManager) CheckGuards(ctx context.Context, key string) ([]sandbox.GuardAlert, error) {
	if _, err := m.Get(ctx, key); err != nil {
		return nil, err
	}
	return m.GuardAlerts(key, false)
}

// CheckClone gives the sandbox, as the manager does after a check.
func (m *fakeManager) CheckClone(ctx context.Context, key string) (*sandbox.Sandbox, error) {
	if err := m.check("CheckClone"); err != nil {
		return nil, err
	}
	return m.Get(ctx, key)
}

func (m *fakeManager) Get(_ context.Context, key string) (*sandbox.Sandbox, error) {
	if err := m.check("Get"); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gets++
	sb := m.findLocked(key)
	if sb == nil {
		return nil, notFoundErr("sandbox", key)
	}
	c := *sb
	return &c, nil
}

func (m *fakeManager) Lookup(key string) (*sandbox.Sandbox, error) {
	if err := m.check("Lookup"); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lookups++
	sb := m.findLocked(key)
	if sb == nil {
		return nil, notFoundErr("sandbox", key)
	}
	c := *sb
	return &c, nil
}

func (m *fakeManager) List(_ context.Context, f sandbox.ListFilter) []*sandbox.Sandbox {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*sandbox.Sandbox
	for _, sb := range m.sandboxes {
		if (f.Agent == "" || f.Agent == sb.Agent) && (f.Workspace == "" || f.Workspace == sb.Workspace) {
			c := *sb
			out = append(out, &c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (m *fakeManager) Operation(id string) (*sandbox.Operation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	op := m.ops[id]
	if op == nil {
		return nil, notFoundErr("operation", id)
	}
	c := *op
	return &c, nil
}

// WaitOperation records its parameters in lastWait, and does not wait.
func (m *fakeManager) WaitOperation(_ context.Context, id string, revision int64, timeout time.Duration) (*sandbox.Operation, error) {
	m.mu.Lock()
	m.lastWait = operationWait{revision, timeout}
	m.mu.Unlock()
	return m.Operation(id)
}

// operationWait are the parameters of WaitOperation.
type operationWait struct {
	revision int64
	timeout  time.Duration
}

func (m *fakeManager) SandboxOperation(id string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.working[id]
}

func (m *fakeManager) Exec(ctx context.Context, key string, req sandbox.ExecRequest) (*sandbox.Exec, error) {
	if err := m.check("Exec"); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	sb := m.findLocked(key)
	if sb == nil {
		return nil, notFoundErr("sandbox", key)
	}
	m.lastExec = req
	m.terminal = sandbox.TerminalOf(ctx)
	m.seq++
	id := fmt.Sprintf("%s.%012x", sb.ID, m.seq)
	if req.Agent {
		id = sb.ID + ".agent"
	}
	x := &sandbox.Exec{ID: id, SandboxID: sb.ID, Cmd: req.Cmd, TTY: req.TTY, Running: req.Detach, CreatedAt: time.Now().UTC(),
		Agent: req.Agent, Started: req.Agent, Resumed: req.Resume, Conversation: req.Resume, PromptConversation: req.Headless}
	m.execs[id] = x
	c := *x
	return &c, nil
}

func (m *fakeManager) GetExec(_ context.Context, id string) (*sandbox.Exec, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	x := m.execs[id]
	if x == nil {
		return nil, notFoundErr("command session", id)
	}
	c := *x
	return &c, nil
}

func (m *fakeManager) Attach(_ context.Context, id string) (net.Conn, error) {
	if err := m.check("Attach"); err != nil {
		return nil, err
	}
	m.mu.Lock()
	fn := m.attach
	_, ok := m.execs[id]
	m.mu.Unlock()
	if !ok {
		return nil, notFoundErr("command session", id)
	}
	if fn == nil {
		return nil, &sandbox.Error{Code: sandbox.CodeUnavailable, Message: "no guest"}
	}
	return fn(id)
}

func (m *fakeManager) CopyFrom(_ context.Context, key, path string, _ bool) (io.ReadCloser, error) {
	if err := m.check("CopyFrom"); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.findLocked(key) == nil {
		return nil, notFoundErr("sandbox", key)
	}
	b, ok := m.files[path]
	if !ok {
		return nil, notFoundErr("file", path)
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (m *fakeManager) CopyTo(_ context.Context, key, path string, tr io.Reader) error {
	if err := m.check("CopyTo"); err != nil {
		return err
	}
	m.mu.Lock()
	found := m.findLocked(key) != nil
	m.mu.Unlock()
	if !found {
		return notFoundErr("sandbox", key)
	}
	b, err := io.ReadAll(tr)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.puts = append(m.puts, fakePut{key: key, path: path, tar: b})
	m.mu.Unlock()
	return nil
}

func (m *fakeManager) PullTemplate(_ context.Context, ref string) (*sandbox.Operation, error) {
	if err := m.check("PullTemplate"); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.newOp(sandbox.OpTemplatePull, ref, nil), nil
}

func (m *fakeManager) MakeAgentTemplate(_ context.Context, agent, base string) (*sandbox.Operation, error) {
	if err := m.check("MakeAgentTemplate"); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.agentTmpls = append(m.agentTmpls, agent+"@"+base)
	return m.newOp(sandbox.OpTemplatePull, agent, nil), nil
}

func (m *fakeManager) Agents(_ context.Context, check bool) ([]sandbox.AgentInfo, error) {
	if err := m.check("Agents"); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.agentCheck = check
	return m.agents, nil
}

func (m *fakeManager) UpdateAgent(_ context.Context, name, version string) (*sandbox.Operation, error) {
	if err := m.check("UpdateAgent"); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.updates = append(m.updates, name+"@"+version)
	return m.newOp(sandbox.OpAgentUpdate, name, nil), nil
}

func (m *fakeManager) Templates() []sandbox.TemplateInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]sandbox.TemplateInfo(nil), m.tmpls...)
}

func (m *fakeManager) RemoveTemplate(key string) error { return m.check("RemoveTemplate") }

func (m *fakeManager) PruneTemplates(_ context.Context, req sandbox.TemplatePrune) (*sandbox.TemplatePruneResult, error) {
	if err := m.check("PruneTemplates"); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	res := &sandbox.TemplatePruneResult{LeftoverBytes: 7, FreedBytes: 7}
	if req.All {
		res.Templates, res.FreedBytes = append(res.Templates, m.tmpls...), 1007
		if !req.DryRun {
			m.tmpls = nil
		}
	}
	return res, nil
}

func (m *fakeManager) TemplateLeftovers() (int64, bool) { return 7, true }

func (m *fakeManager) DiskUsage(context.Context) (int64, []sandbox.Usage) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var u []sandbox.Usage
	for _, sb := range m.sandboxes {
		u = append(u, sandbox.Usage{ID: sb.ID, Name: sb.Name, Bytes: 1000, Limit: 9000, State: sb.State, LastUsedAt: sb.LastUsedAt})
	}
	// The real manager sorts by the name too.
	slices.SortFunc(u, func(a, b sandbox.Usage) int { return cmp.Compare(a.Name, b.Name) })
	return 5000, u
}

func (m *fakeManager) Counts() (int, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	run := 0
	for _, sb := range m.sandboxes {
		if sb.State == sandbox.StateRunning {
			run++
		}
	}
	return len(m.sandboxes), run
}

// fakeDriver is a backend.Driver for system info.
type fakeDriver struct {
	backend.Driver
	check backend.Check
}

func (d fakeDriver) Name() string                        { return d.check.Name }
func (d fakeDriver) Check(context.Context) backend.Check { return d.check }
