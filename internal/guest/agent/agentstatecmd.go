//go:build linux

package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/itbm-labs/sandpit/internal/agentstate"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The command guestproto.AgentStateCommand. The hooks of an agent program
// run it as "sandpit-agent-state hook EVENT", with the JSON of the hook on
// the standard input. Many agent programs read the output and the exit code
// of a hook, and can change their work because of them. Thus a hook call
// writes nothing and always exits with 0.
//
// A script of the user can run it as "sandpit-agent-state STATE [MESSAGE]".

// stateCmdWait is the longest time of the command, because an agent program
// waits for most hooks. It is much longer than the command needs, except on
// a host with much load.
const stateCmdWait = 10 * time.Second

// stateCmdName is the program name of the command.
var stateCmdName = filepath.Base(guestproto.AgentStateCommand)

const stateCmdUsage = `Usage: sandpit-agent-state STATE [MESSAGE]
       sandpit-agent-state hook EVENT

sandpit-agent-state tells Sandpit what the agent of this sandbox does now.
Use it in a script of your own agent. It works only in the agent session.

STATE is one of these:

  working             the agent works on a task
  waiting-input       the agent waits for an answer
  waiting-permission  the agent waits for a permission
  finished            the agent completed the task
  failed              an error stopped the task
  idle                the agent has no task

MESSAGE is a short text for the user, for example the question of the agent.

The second form is for the hooks of agent programs. It reads the JSON of the
hook from the standard input.
`

// stateEvents are the events for the states of a user script.
var stateEvents = map[agentstate.State]agentstate.Event{
	agentstate.Working:           agentstate.EventPrompt,
	agentstate.WaitingInput:      agentstate.EventQuestion,
	agentstate.WaitingPermission: agentstate.EventPermission,
	agentstate.Finished:          agentstate.EventStop,
	agentstate.Failed:            agentstate.EventFail,
	agentstate.Idle:              agentstate.EventInterrupt,
}

// stateCmdOptions are the settings of the command. Tests change them.
type stateCmdOptions struct {
	socket  string
	stdin   io.Reader
	stdout  io.Writer
	stderr  io.Writer
	session bool
	wait    time.Duration
}

// IsAgentStateCommand tells if name is the program name of the command.
func IsAgentStateCommand(name string) bool { return name == stateCmdName }

// AgentStateCommand runs sandpit-init as guestproto.AgentStateCommand and
// returns the exit code: 0 when Sandpit took the state, 1 when it did not,
// and 2 for a usage error. A hook call always returns 0.
func AgentStateCommand(args []string) int {
	return runStateCmd(stateCmdOptions{
		socket:  guestproto.AgentStateSocket,
		stdin:   os.Stdin,
		stdout:  os.Stdout,
		stderr:  os.Stderr,
		session: os.Getenv(guestproto.AgentStateEnv) != "",
		wait:    stateCmdWait,
	}, args)
}

func runStateCmd(o stateCmdOptions, args []string) int {
	at := monotonic()
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		_, _ = io.WriteString(o.stdout, stateCmdUsage)
		return 0
	}
	if len(args) == 2 && args[0] == "hook" {
		deadline := time.Now().Add(o.wait)
		if r, ok := agentstate.ParseHook(args[1], readHookPayload(o.stdin, o.wait/2)); ok {
			r.At = at
			_, _ = sendState(o, stateLine{Report: r, Session: o.session}, deadline)
		}
		return 0
	}
	if len(args) < 1 || len(args) > 2 {
		_, _ = io.WriteString(o.stderr, stateCmdUsage)
		return 2
	}
	event, ok := stateEvents[agentstate.State(args[0])]
	if !ok {
		_, _ = io.WriteString(o.stderr, stateCmdUsage)
		return 2
	}
	r := agentstate.Report{Event: event, At: at}
	if len(args) == 2 {
		r.Message = agentstate.CleanMessage(args[1])
	}
	answer, err := sendState(o, stateLine{Report: r, Session: o.session}, time.Now().Add(o.wait))
	switch {
	case err != nil:
		fmt.Fprintf(o.stderr, "%s: %s\n", stateCmdName, sentence(err))
		return 1
	case answer != stateAnswerOK:
		fmt.Fprintf(o.stderr, "%s: Sandpit did not take the state. Run the command in the agent session of the sandbox.\n", stateCmdName)
		return 1
	}
	return 0
}

// readHookPayload reads the JSON of a hook. An agent program can leave the
// input open, so readHookPayload stops at the end of the JSON value, and the
// time is limited. A payload that is too large or late gives nil: the event
// alone still tells the state.
func readHookPayload(r io.Reader, wait time.Duration) []byte {
	ch := make(chan []byte, 1)
	go func() {
		var b json.RawMessage
		if err := json.NewDecoder(io.LimitReader(r, agentstate.MaxHookPayload)).Decode(&b); err != nil {
			b = nil
			// The agent program can fail when nobody reads its data.
			_, _ = io.Copy(io.Discard, r)
		}
		ch <- b
	}()
	select {
	case b := <-ch:
		return b
	case <-time.After(wait):
		return nil
	}
}

// sendState sends one report and returns the answer. The answer comes when
// the guest agent has the new state, so that two hooks in sequence change
// the state in their sequence.
func sendState(o stateCmdOptions, l stateLine, deadline time.Time) (string, error) {
	b, err := json.Marshal(l)
	if err != nil {
		return "", errors.New("the report is not valid")
	}
	c, err := net.DialTimeout("unix", o.socket, max(time.Until(deadline), time.Millisecond))
	if err != nil {
		return "", fmt.Errorf("cannot connect to Sandpit at %s", o.socket)
	}
	defer c.Close()
	_ = c.SetDeadline(deadline)
	if _, err := c.Write(append(b, '\n')); err != nil {
		return "", errors.New("the connection to Sandpit failed")
	}
	line, err := readLine(c, 64)
	if err != nil {
		return "", errors.New("Sandpit did not answer")
	}
	return string(line), nil
}
