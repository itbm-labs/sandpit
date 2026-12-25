package guestproto

import (
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/itbm-labs/sandpit/internal/agentstate"
)

// The state of the agent session.
//
// When Config.AgentState is set, the guest agent follows the agent session
// (AgentExecID): the hooks of the agent program, the terminal output and
// the end of the program (see internal/agentstate). It makes the folder
// AgentStateDir with a socket for the hooks and with the command
// AgentStateCommand, which each hook runs. With Config.AgentHooks, it also
// writes the hook files of the agent programs that Sandpit knows. The
// hooks of the user stay.
//
// The daemon keeps one OpAgentState call open. The guest agent answers OK.
// Then it writes one AgentState frame with the state now, when the agent
// session started, and one frame for each change. It writes at most one
// frame in agentStateInterval: a state that is over before the next frame
// does not get a frame.
//
// The state comes from programs in the guest, so the daemon trusts no
// field: ReadAgentState checks the values and cleans the message.

const (
	// OpAgentState gives the state of the agent session. Feature:
	// FeatureAgentState.
	OpAgentState = "agent.state"
	// FeatureAgentState is the feature of OpAgentState.
	FeatureAgentState = "agent-state"

	// AgentStateDir is the guest folder of the hooks. Each guest user can
	// read it.
	AgentStateDir = BrowserSocketDir + "/state"
	// AgentStateSocket is the socket of the reports. Each guest user can
	// connect to it.
	AgentStateSocket = AgentStateDir + "/state.sock"
	// AgentStateCommand is the command that a hook runs.
	AgentStateCommand = AgentStateDir + "/sandpit-agent-state"
	// AgentStateWaiting is an empty file. It exists while the agent waits
	// for the user, or while it is not sure that the wait ended. Thus a hook
	// for each tool call can do nothing at most times.
	AgentStateWaiting = AgentStateDir + "/waiting"

	// AgentStateEnv is an environment variable of the agent session with
	// the path of the command. A script or an agent of the user can run
	// the command to tell a state.
	AgentStateEnv = "SANDPIT_AGENT_STATE"

	// maxAgentStateFrame is the largest AgentState frame. JSON can write
	// one character of the message as 12 bytes.
	maxAgentStateFrame = 4 << 10
	// maxAgentStateAge limits AgentState.AgeMS.
	maxAgentStateAge = 10 * 365 * 24 * time.Hour
)

// AgentState is one frame of an OpAgentState call.
type AgentState struct {
	State   agentstate.State  `json:"state"`
	Source  agentstate.Source `json:"source"`
	Guess   bool              `json:"guess,omitempty"`
	Message string            `json:"message,omitempty"`
	// AgeMS is the time since the start of the state in milliseconds. The
	// clock of the guest can be wrong, so the frame has no time.
	AgeMS int64 `json:"age_ms"`
	// Seq is the number of the occurrence of the state in this boot of
	// the guest (see agentstate.Status.Seq).
	Seq uint64 `json:"seq"`
}

// Age is the time since the start of the state.
func (s AgentState) Age() time.Duration { return time.Duration(s.AgeMS) * time.Millisecond }

func (s *AgentState) check() error {
	switch {
	case !s.State.Valid():
		return errors.New("the state is not known")
	case !s.Source.Valid():
		return errors.New("the source is not known")
	case s.Seq == 0:
		return errors.New("the state has no number")
	}
	s.AgeMS = min(max(s.AgeMS, 0), maxAgentStateAge.Milliseconds())
	s.Message = agentstate.CleanMessage(s.Message)
	return nil
}

// WriteAgentState writes one AgentState frame. The guest agent uses it.
func WriteAgentState(w io.Writer, s AgentState) error {
	if err := s.check(); err != nil {
		return fmt.Errorf("agent state frame: %w", err)
	}
	return writeJSON(w, s)
}

// ReadAgentState reads one AgentState frame. The daemon uses it. It
// returns io.EOF when the stream ends before the frame. It refuses a large
// frame, an unknown state and an unknown source. The message is clean.
func ReadAgentState(r io.Reader) (AgentState, error) {
	b, err := readFrameMax(r, maxAgentStateFrame)
	if err != nil {
		return AgentState{}, err
	}
	var s AgentState
	if err := decodeObject(b, &s); err != nil {
		return AgentState{}, errors.New("agent state frame: the frame is not a valid JSON object")
	}
	if err := s.check(); err != nil {
		return AgentState{}, fmt.Errorf("agent state frame: %w", err)
	}
	return s, nil
}
