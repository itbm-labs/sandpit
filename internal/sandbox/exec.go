package sandbox

import (
	"context"
	"maps"
	"net"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// Exec limits.
const (
	maxExecEntries = 256
	maxCmdArgs     = 4096
	maxUserLen     = 64
	maxTermSize    = 65535
)

// execEntry is a command session that the manager made. The fields req,
// guestID, created and terminal do not change.
type execEntry struct {
	guestID string
	req     ExecRequest
	created time.Time
	// terminal is the terminal of the client (terminal.go), or nil.
	terminal map[string]string

	mu      sync.Mutex
	started bool
}

// parseExecID splits a daemon exec ID "<sandbox id>.<guest exec id>". The
// guest exec ID is 12 hex digits or "agent".
func parseExecID(id string) (sandboxID, guestID string, ok bool) {
	sid, gid, found := strings.Cut(id, ".")
	if !found || !validID(sid) {
		return "", "", false
	}
	if gid != guestproto.AgentExecID && !validID(gid) {
		return "", "", false
	}
	return sid, gid, true
}

func execNotFound(id string) *Error {
	return newError(CodeNotFound, "", "no exec %s", quoteKey(id))
}

// guestCallError maps the error of a guest call. A response with an error
// text is a refusal of the guest; other errors are transport errors. The
// text of the guest is untrusted, so it is cleaned.
func guestCallError(name string, resp guestproto.Response, err error) *Error {
	if err == nil {
		return nil
	}
	if !resp.OK && resp.Error != "" {
		msg := cleanText(resp.Error, maxErrText)
		code := CodeInvalid
		switch {
		case strings.HasPrefix(msg, "no exec "), strings.Contains(msg, "no such file or folder"):
			code = CodeNotFound
		case strings.Contains(msg, "already running"), strings.Contains(msg, "shutting down"),
			strings.Contains(msg, "not ready"):
			code = CodeConflict
		}
		return &Error{Code: code, Message: "sandbox " + name + ": " + msg}
	}
	return guestError(name, err)
}

func checkExecRequest(req ExecRequest) (map[string]string, *Error) {
	if xerr := checkAgentRequest(req); xerr != nil {
		return nil, xerr
	}
	if !req.Agent {
		if len(req.Cmd) == 0 || req.Cmd[0] == "" {
			return nil, errInvalid("Give the command after --.", "no command")
		}
		if len(req.Cmd) > maxCmdArgs {
			return nil, errInvalid("", "the command has too many arguments")
		}
		for i, a := range req.Cmd {
			if strings.IndexByte(a, 0) >= 0 {
				return nil, errInvalid("", "argument %d of the command has a NUL byte", i)
			}
			if len(a) > maxArgLen {
				return nil, errInvalid("", "argument %d of the command is too long", i)
			}
		}
	}
	if req.Workdir != "" && !isAbsClean(path.Clean(req.Workdir)) || strings.IndexByte(req.Workdir, 0) >= 0 {
		return nil, errInvalid("Give an absolute path in the sandbox.", "the working folder %q is not an absolute path", cleanText(req.Workdir, 256))
	}
	if req.User != "" && (len(req.User) > maxUserLen || cleanText(req.User, maxUserLen) != req.User || strings.ContainsAny(req.User, " :/")) {
		return nil, errInvalid("Give a user name or a UID.", "bad user %q", cleanText(req.User, maxUserLen))
	}
	if req.Rows < 0 || req.Cols < 0 || req.Rows > maxTermSize || req.Cols > maxTermSize {
		return nil, errInvalid("", "bad terminal size %dx%d", req.Cols, req.Rows)
	}
	return checkEnv(req.Env)
}

func (m *manager) exec(ctx context.Context, key string, req ExecRequest) (*Exec, error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	env, xerr := checkExecRequest(req)
	if xerr != nil {
		return nil, xerr
	}
	// The wait for the guest comes before the exec has an ID, so that a
	// client that goes away leaves nothing behind.
	rt, xerr := m.readyRuntime(ctx, e)
	if xerr != nil {
		return nil, xerr
	}
	if req.Agent {
		m.checkpointAtAgent(ctx, e)
	}
	sb, ag := m.snapshot(e)
	var plan agentPlan
	if req.Agent {
		if !req.Headless && req.Prompt == "" {
			x, xerr := m.agentSession(ctx, e, rt, req)
			if xerr != nil {
				return nil, xerr
			}
			return x, nil
		}
		if plan, xerr = m.planAgent(ctx, e, rt, sb, ag, req); xerr != nil {
			return nil, xerr
		}
	}
	r := req
	r.Cmd = slices.Clone(req.Cmd)
	if req.Agent {
		r.Cmd = plan.argv
	}
	r.Env = env
	if r.Workdir != "" {
		r.Workdir = path.Clean(r.Workdir)
	}
	x := &execEntry{guestID: randHex(6), req: r, created: time.Now().UTC(), terminal: TerminalOf(ctx)}
	running := false
	if req.Detach {
		resp, err := rt.call(ctx, startRequest(x))
		if err != nil {
			return nil, guestCallError(sb.Name, resp, err)
		}
		x.started, running = true, resp.Running
	}
	m.mu.Lock()
	if e.rt != rt {
		m.mu.Unlock()
		return nil, errNotRunning(sb.Name)
	}
	if len(e.execs) >= maxExecEntries {
		pruneExecsLocked(e.execs)
	}
	e.execs[x.guestID] = x
	m.mu.Unlock()
	return &Exec{
		ID:        sb.ID + "." + x.guestID,
		SandboxID: sb.ID,
		Cmd:       slices.Clone(r.Cmd),
		TTY:       r.TTY,
		Running:   running,
		CreatedAt: x.created,

		Agent:              req.Agent,
		Started:            req.Agent,
		Resumed:            plan.resumed,
		Conversation:       plan.conversation,
		PromptConversation: plan.promptConversation,
	}, nil
}

// pruneExecsLocked removes the oldest quarter of the exec table.
func pruneExecsLocked(execs map[string]*execEntry) {
	list := make([]*execEntry, 0, len(execs))
	for _, x := range execs {
		list = append(list, x)
	}
	slices.SortFunc(list, func(a, b *execEntry) int { return a.created.Compare(b.created) })
	for _, x := range list[:max(1, len(list)/4)] {
		delete(execs, x.guestID)
	}
}

// startRequest is the guest request that starts x. The client of an exec
// that is not detached attaches at once, so its output waits for the
// client.
func startRequest(x *execEntry) guestproto.Request {
	req := guestproto.Request{
		Op:     guestproto.OpExecStart,
		ExecID: x.guestID,
		Argv:   slices.Clone(x.req.Cmd),
		Env:    maps.Clone(x.req.Env),
		Cwd:    x.req.Workdir,
		User:   x.req.User,
		TTY:    x.req.TTY,
		Stdin:  x.req.Stdin,
		Rows:   x.req.Rows,
		Cols:   x.req.Cols,

		Foreground: !x.req.Detach && !x.req.TTY,
	}
	if req.TTY {
		req.Terminal = x.terminal
	}
	return req
}

// findExec finds the sandbox and the guest exec of a daemon exec ID.
func (m *manager) findExec(id string) (*entry, *runtime, string, *execEntry, *Error) {
	sid, gid, ok := parseExecID(id)
	if !ok {
		return nil, nil, "", nil, execNotFound(id)
	}
	m.mu.Lock()
	e := m.byID[sid]
	if e == nil || e.gone {
		m.mu.Unlock()
		return nil, nil, "", nil, execNotFound(id)
	}
	x := e.execs[gid]
	m.mu.Unlock()
	rt, xerr := m.guestRuntime(e)
	if xerr != nil {
		return nil, nil, "", nil, xerr
	}
	return e, rt, gid, x, nil
}

func (m *manager) getExec(ctx context.Context, id string) (*Exec, error) {
	e, rt, gid, x, xerr := m.findExec(id)
	if xerr != nil {
		return nil, xerr
	}
	sb, _ := m.snapshot(e)
	out := &Exec{ID: sb.ID + "." + gid, SandboxID: sb.ID, Cmd: []string{}}
	switch {
	case gid == guestproto.AgentExecID:
		out.Cmd = m.agentCommand(e)
		out.TTY = true
		out.CreatedAt = sb.StartedAt
	case x != nil:
		out.Cmd = slices.Clone(x.req.Cmd)
		out.TTY = x.req.TTY
		out.CreatedAt = x.created
		x.mu.Lock()
		started := x.started
		x.mu.Unlock()
		if !started {
			return out, nil
		}
	}
	resp, err := rt.call(ctx, guestproto.Request{Op: guestproto.OpExecStatus, ExecID: gid})
	if err != nil {
		xerr := guestCallError(sb.Name, resp, err)
		if xerr.Code == CodeNotFound {
			return nil, execNotFound(id)
		}
		return nil, xerr
	}
	out.Running = resp.Running
	if resp.ExitCode != nil {
		v := *resp.ExitCode
		out.ExitCode = &v
	}
	return out, nil
}

func (m *manager) attach(ctx context.Context, execID string) (net.Conn, error) {
	e, rt, gid, x, xerr := m.findExec(execID)
	if xerr != nil {
		return nil, xerr
	}
	if xerr := rt.waitReady(ctx, nil); xerr != nil {
		return nil, xerr
	}
	sb, _ := m.snapshot(e)
	if x != nil {
		// A session with detach false starts at its first attach.
		x.mu.Lock()
		if !x.started {
			resp, err := rt.call(ctx, startRequest(x))
			if err != nil {
				x.mu.Unlock()
				return nil, guestCallError(sb.Name, resp, err)
			}
			x.started = true
		}
		x.mu.Unlock()
	}
	st, resp, err := rt.stream(ctx, guestproto.Request{Op: guestproto.OpExecAttach, ExecID: gid})
	if err != nil {
		xerr := guestCallError(sb.Name, resp, err)
		if xerr.Code == CodeNotFound {
			return nil, execNotFound(execID)
		}
		return nil, xerr
	}
	c := &useConn{Conn: st, done: m.use(e)}
	if gid == guestproto.AgentExecID {
		c.resized = m.logBook(e).resize
		return m.present.attach(sb.ID, c), nil
	}
	return c, nil
}

// agentStatus returns the agent session of a running sandbox for Get, or
// nil when the guest does not answer.
func (m *manager) agentStatus(ctx context.Context, e *entry, sb *Sandbox) *Exec {
	rt, xerr := m.guestRuntime(e)
	if xerr != nil {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, statusTimeout)
	defer cancel()
	resp, err := rt.call(cctx, guestproto.Request{Op: guestproto.OpExecStatus, ExecID: guestproto.AgentExecID})
	if err != nil {
		return nil
	}
	x := &Exec{
		ID:        sb.ID + "." + guestproto.AgentExecID,
		SandboxID: sb.ID,
		Cmd:       m.agentCommand(e),
		TTY:       true,
		Running:   resp.Running,
		CreatedAt: sb.StartedAt,
	}
	if resp.ExitCode != nil {
		v := *resp.ExitCode
		x.ExitCode = &v
	}
	return x
}
