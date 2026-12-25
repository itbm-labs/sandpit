package clienttest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// Exec is a command session of the fake.
type Exec struct {
	api.Exec
	// Request is the create request.
	Request api.ExecCreate
	// Sandbox is the sandbox name.
	Sandbox string
	// Resizes and Signals record the frames that the client sent.
	Resizes []string
	Signals []string
	// StdinClosed tells that the client sent close-stdin.
	StdinClosed bool
	// Attaches counts the attach connections.
	Attaches int
}

// DropAttach is a result of ExecFunc: the fake closes the connection with no
// exit frame, as a daemon that stops. The session keeps running.
const DropAttach = -1

// ExecIO is the input and output of one attach of a command session.
type ExecIO struct {
	Ctx     context.Context
	Exec    *Exec
	Cmd     []string
	Stdin   io.Reader
	Stdout  io.Writer
	Stderr  io.Writer
	Signals <-chan string
	Resizes <-chan string
	// Drop closes the connection with no exit frame, as a daemon that ends
	// or a network that fails does.
	Drop func()
}

// DefaultExec runs these commands:
//
//   - "echo ARGS...": writes the arguments and a new line to stdout.
//   - "cat": copies stdin to stdout until stdin closes.
//   - "exit N": returns N.
//   - "stderr TEXT": writes TEXT to stderr and returns 1.
//   - "wait-signal": waits for a signal frame, writes its name and returns
//     130.
//   - the agent session and other commands: copies stdin to stdout until
//     stdin closes or ctx ends, and returns 0.
func DefaultExec(x *ExecIO) int {
	if len(x.Cmd) == 0 {
		return copyUntil(x)
	}
	switch x.Cmd[0] {
	case "echo":
		fmt.Fprintln(x.Stdout, strings.Join(x.Cmd[1:], " "))
		return 0
	case "exit":
		if len(x.Cmd) > 1 {
			n, _ := strconv.Atoi(x.Cmd[1])
			return n
		}
		return 0
	case "stderr":
		fmt.Fprintln(x.Stderr, strings.Join(x.Cmd[1:], " "))
		return 1
	case "wait-signal":
		select {
		case sig := <-x.Signals:
			fmt.Fprintln(x.Stdout, "got", sig)
			return 130
		case <-x.Ctx.Done():
			return 0
		}
	}
	return copyUntil(x)
}

func copyUntil(x *ExecIO) int {
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(x.Stdout, x.Stdin)
		close(done)
	}()
	select {
	case <-done:
	case <-x.Ctx.Done():
	}
	return 0
}

// CreateExec implements api.ServerInterface.
func (s *Server) CreateExec(w http.ResponseWriter, r *http.Request, id string, _ api.CreateExecParams) {
	var req api.ExecCreate
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error(), "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.find(id)
	if sb == nil {
		notFound(w, "sandbox", id)
		return
	}
	if sb.State != api.SandboxStateRunning {
		writeError(w, http.StatusConflict, "conflict", fmt.Sprintf("sandbox %s is not running", sb.Name), "sandpit run")
		return
	}
	agent := req.Agent != nil && *req.Agent
	resume := req.Resume != nil && *req.Resume
	headless := req.Prompt != nil || req.Headless != nil && *req.Headless
	if (resume || headless || req.AgentArgs != nil) && !s.hasFeatureLocked(api.FeatureAgentRun) {
		// An old daemon refuses a field that it does not know.
		writeError(w, http.StatusBadRequest, "invalid_argument", "unknown field", "")
		return
	}
	eid := sb.Id + "." + strings.TrimPrefix(s.nextID("e"), "e")
	cmd := []string{}
	if agent {
		if !headless {
			eid = sb.Id + ".agent"
		}
		cmd = agentCommand(sb, &req, resume && s.hasConversation(sb.Id))
	} else if req.Cmd != nil {
		cmd = *req.Cmd
	}
	if old, ok := s.Execs[eid]; ok && agent && old.Running {
		if resume || req.AgentArgs != nil {
			writeAPIError(w, &api.Error{Code: "conflict", Reason: ptr("agent_running"),
				Message: "the agent of sandbox " + sb.Name + " runs already, so this run cannot give it arguments",
				Hint:    ptr("Attach to the agent: sandpit attach " + sb.Name + ". Or end the agent, then try again.")})
			return
		}
		x := old.Exec
		x.Started = ptr(false)
		writeJSON(w, http.StatusCreated, x)
		return
	}
	x := &Exec{
		Exec: api.Exec{
			Id:        eid,
			SandboxId: sb.Id,
			Cmd:       cmd,
			Tty:       req.Tty != nil && *req.Tty,
			Running:   true,
			CreatedAt: time.Now().UTC(),
		},
		Request: req,
		Sandbox: sb.Name,
	}
	if agent && s.hasFeatureLocked(api.FeatureAgentRun) {
		old := s.hasConversation(sb.Id)
		x.Started, x.Resumed, x.Conversation = ptr(true), ptr(resume && old), ptr(old)
		if resume && req.Prompt == nil && !old && s.PromptConversation {
			x.PromptConversation = ptr(true)
		}
	}
	s.Execs[eid] = x
	writeJSON(w, http.StatusCreated, x.Exec)
}

// agentCommand returns the command of a run of the agent in the form of
// Claude Code, with the name of the agent as the program.
func agentCommand(sb *api.Sandbox, req *api.ExecCreate, resume bool) []string {
	cmd := []string{sb.Agent}
	if resume {
		cmd = append(cmd, "--continue")
	}
	if req.Prompt != nil {
		cmd = append(cmd, "-p", *req.Prompt)
	} else if req.AgentArgs == nil && sb.AgentArgs != nil {
		cmd = append(cmd, *sb.AgentArgs...)
	}
	if req.AgentArgs != nil {
		cmd = append(cmd, *req.AgentArgs...)
	}
	return cmd
}

// hasFeatureLocked tells if Info.Features has name. The caller holds s.mu.
func (s *Server) hasFeatureLocked(name string) bool {
	return s.Info.Features != nil && slices.Contains(*s.Info.Features, name)
}

// GetExec implements api.ServerInterface.
func (s *Server) GetExec(w http.ResponseWriter, _ *http.Request, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	x, ok := s.Execs[id]
	if !ok {
		notFound(w, "exec", id)
		return
	}
	writeJSON(w, http.StatusOK, x.Exec)
}

// Exec returns a copy of a command session.
func (s *Server) Exec(id string) (Exec, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	x, ok := s.Execs[id]
	if !ok {
		return Exec{}, false
	}
	c := *x
	c.Resizes = append([]string(nil), x.Resizes...)
	c.Signals = append([]string(nil), x.Signals...)
	return c, true
}

type frameWriter struct {
	mu   *sync.Mutex
	conn *websocket.Conn
	ctx  context.Context
	typ  byte
}

func (f *frameWriter) Write(p []byte) (int, error) {
	msg := append([]byte{f.typ}, p...)
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.conn.Write(f.ctx, websocket.MessageBinary, msg); err != nil {
		return 0, err
	}
	return len(p), nil
}

// AttachExec implements api.ServerInterface. It runs ExecFunc and sends
// the exit frame.
func (s *Server) AttachExec(w http.ResponseWriter, r *http.Request, id string) {
	s.mu.Lock()
	x, ok := s.Execs[id]
	fn := s.ExecFunc
	if ok {
		x.Attaches++
	}
	s.mu.Unlock()
	if !ok {
		notFound(w, "exec", id)
		return
	}
	if fn == nil {
		fn = DefaultExec
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	conn.SetReadLimit(1 << 20)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stdinR, stdinW := io.Pipe()
	sigs := make(chan string, 8)
	resizes := make(chan string, 8)
	go func() {
		// Cancel ctx before stdin closes. The command then sees the end of
		// the client before the end of stdin, and the session stays
		// running, as in a real daemon.
		defer stdinW.Close()
		defer cancel()
		for {
			typ, msg, err := conn.Read(ctx)
			if err != nil {
				return
			}
			if typ != websocket.MessageBinary || len(msg) == 0 {
				continue
			}
			payload := string(msg[1:])
			switch msg[0] {
			case 0:
				if _, err := stdinW.Write(msg[1:]); err != nil {
					return
				}
			case 3:
				s.mu.Lock()
				x.Resizes = append(x.Resizes, payload)
				s.mu.Unlock()
				select {
				case resizes <- payload:
				default:
				}
			case 5:
				s.mu.Lock()
				x.StdinClosed = true
				s.mu.Unlock()
				stdinW.Close()
			case 6:
				var sig struct {
					Signal string `json:"signal"`
				}
				_ = json.Unmarshal(msg[1:], &sig)
				s.mu.Lock()
				x.Signals = append(x.Signals, sig.Signal)
				s.mu.Unlock()
				select {
				case sigs <- sig.Signal:
				default:
				}
			}
		}
	}()
	var mu sync.Mutex
	xio := &ExecIO{
		Ctx:     ctx,
		Exec:    x,
		Cmd:     x.Cmd,
		Stdin:   stdinR,
		Stdout:  &frameWriter{mu: &mu, conn: conn, ctx: ctx, typ: 1},
		Stderr:  &frameWriter{mu: &mu, conn: conn, ctx: ctx, typ: 2},
		Signals: sigs,
		Resizes: resizes,
		Drop:    func() { conn.CloseNow() },
	}
	code := fn(xio)
	if ctx.Err() != nil || code == DropAttach {
		// The client went away (for example a detach). The session keeps
		// running in a real daemon.
		conn.CloseNow()
		return
	}
	s.mu.Lock()
	x.Running = false
	x.ExitCode = &code
	s.mu.Unlock()
	b, _ := json.Marshal(map[string]int{"exit_code": code})
	mu.Lock()
	_ = conn.Write(ctx, websocket.MessageBinary, append([]byte{4}, b...))
	mu.Unlock()
	conn.Close(websocket.StatusNormalClosure, "")
}
