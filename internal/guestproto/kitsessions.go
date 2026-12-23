package guestproto

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// The agent sessions of the kits (agent-sessions@1, agent-sessions@2,
// agent-interactive-sessions@1 and acp@1).
//
// The daemon puts the session verbs of the kits in Config.Kit.Sessions. An
// exec whose command is KitSessionCommand runs one verb. The guest agent
// replaces the command with the command of the verb before it starts the
// process, so the verb runs like each other exec: as the user of the
// request (the user of the workload by default), in the working folder of
// the sandbox, with the environment of an exec of the kits. The forms are:
//
//	sandpit-session prompt PROMPT
//	sandpit-session resume SESSION-ID [PROMPT]
//	sandpit-session continue [PROMPT]
//	sandpit-session list
//	sandpit-session acp [AGENT]
//	sandpit-session --interactive prompt PROMPT
//	sandpit-session --interactive resume SESSION-ID
//	sandpit-session --interactive continue
//	sandpit-session new
//	sandpit-session picker
//
// A headless verb (prompt, resume and continue without --interactive) runs
// the launch command of KitSessions.Launch and the tail of the verb. An
// interactive verb (with --interactive, and new and picker) runs the launch
// command of KitInteractiveSessions.Launch and the tail of the verb. It
// needs a terminal. list runs the list command as it is. acp runs the
// command of an ACP agent on standard input and standard output, with no
// terminal.
//
// The guest agent puts each value in place of its placeholder
// (KitPromptPlaceholder or KitSessionIDPlaceholder) in each argument of
// the tail, as it is: with no shell quoting, and each argument stays one
// argument. A verb whose tail has KitPromptPlaceholder needs a prompt that
// is not empty. A verb whose tail does not have it refuses a prompt. The
// same rules apply to the session ID. A verb that the kits do not declare
// fails with an error that names the verbs of the kits.
//
// The hello answer lists FeatureKitSessions when the guest agent applies
// Config.Kit.Sessions.

const (
	// FeatureKitSessions tells that the guest agent applies
	// Config.Kit.Sessions: an exec with the command KitSessionCommand runs
	// a session verb of the kits.
	FeatureKitSessions = "kit-sessions"
	// KitSessionCommand is the command of an exec that runs a session verb
	// of the kits.
	KitSessionCommand = "sandpit-session"
	// KitSessionInteractive is the option of KitSessionCommand that selects
	// the interactive verbs.
	KitSessionInteractive = "--interactive"
)

// The verbs of KitSessionCommand.
const (
	KitVerbPrompt   = "prompt"
	KitVerbResume   = "resume"
	KitVerbContinue = "continue"
	KitVerbList     = "list"
	KitVerbNew      = "new"
	KitVerbPicker   = "picker"
	KitVerbACP      = "acp"
)

// The placeholders of the session tails (Kit Specification v3).
const (
	KitPromptPlaceholder    = "{{.Prompt}}"
	KitSessionIDPlaceholder = "{{.SessionID}}"
)

// KitDefaultNamespace is the default namespace of the capability names of
// the Kit Specification, with its "/". KitACP.Agent is a full name: a bare
// name such as "my-agent" is in this namespace.
const KitDefaultNamespace = "com.docker.kit/"

// MaxKitACP is the largest number of ACP agents of a KitSessions.
const MaxKitACP = 64

// KitSessions holds the session verbs of the kits.
type KitSessions struct {
	// Launch is the launch command of the headless verbs: the Entrypoint
	// and the Cmd of the image config.
	Launch []string `json:"launch,omitempty"`
	// Prompt, Resume and Continue are the tails of the headless verbs of
	// agent-sessions@1 or agent-sessions@2. An empty tail means that the
	// kits do not have the verb.
	Prompt   []string `json:"prompt,omitempty"`
	Resume   []string `json:"resume,omitempty"`
	Continue []string `json:"continue,omitempty"`
	// List is the complete command that writes the IDs of the sessions,
	// one on each line, the most recent first. Empty means no list verb.
	List []string `json:"list,omitempty"`
	// Interactive are the interactive verbs of
	// agent-interactive-sessions@1. Nil means none.
	Interactive *KitInteractiveSessions `json:"interactive,omitempty"`
	// ACP are the ACP agents of acp@1 that the kits provide.
	ACP []KitACP `json:"acp,omitempty"`
}

// KitInteractiveSessions holds the interactive verbs. A nil tail means
// that the kits do not have the verb. An empty tail that is not nil means
// the launch command alone.
type KitInteractiveSessions struct {
	// Launch is the launch command of the interactive verbs: the
	// Entrypoint of the image config, and also the Cmd when lifecycle@1
	// has no interactive tail.
	Launch []string `json:"launch,omitempty"`
	// The tails of the verbs. New is never nil in a config of the daemon:
	// without newSession, it is the interactive tail of lifecycle@1.
	Prompt   []string `json:"prompt,omitzero"`
	Resume   []string `json:"resume,omitzero"`
	Continue []string `json:"continue,omitzero"`
	New      []string `json:"new,omitzero"`
	Picker   []string `json:"picker,omitzero"`
}

// KitACP is one ACP agent of acp@1.
type KitACP struct {
	// Agent is the full capability name of the agent, for example
	// "com.docker.kit/my-agent".
	Agent string `json:"agent"`
	// Command is the complete command of the agent.
	Command []string `json:"command"`
	// Env is added to the environment of the agent, after all other
	// variables.
	Env map[string]string `json:"env,omitempty"`
	// ProtocolVersion is the major version of ACP of the command.
	ProtocolVersion int `json:"protocol_version"`
}

// ShortName returns the agent name as a user types it: without
// KitDefaultNamespace.
func (a KitACP) ShortName() string { return strings.TrimPrefix(a.Agent, KitDefaultNamespace) }

// Matches tells if name names the agent: its full name, or its short name.
func (a KitACP) Matches(name string) bool {
	return name != "" && (name == a.Agent || KitDefaultNamespace+name == a.Agent)
}

// Verbs returns the names of the verbs of s, as KitSessionCommand takes
// them. An interactive verb has the prefix "--interactive ".
func (s *KitSessions) Verbs() []string {
	if s == nil {
		return nil
	}
	var out []string
	for _, v := range []struct {
		name string
		tail []string
	}{{KitVerbPrompt, s.Prompt}, {KitVerbResume, s.Resume}, {KitVerbContinue, s.Continue}} {
		if len(v.tail) > 0 {
			out = append(out, v.name)
		}
	}
	if len(s.List) > 0 {
		out = append(out, KitVerbList)
	}
	if len(s.ACP) > 0 {
		out = append(out, KitVerbACP)
	}
	if i := s.Interactive; i != nil {
		for _, v := range []struct {
			name string
			tail []string
		}{{KitVerbPrompt, i.Prompt}, {KitVerbResume, i.Resume}, {KitVerbContinue, i.Continue}} {
			if v.tail != nil {
				out = append(out, KitSessionInteractive+" "+v.name)
			}
		}
		out = append(out, KitVerbNew)
		if i.Picker != nil {
			out = append(out, KitVerbPicker)
		}
	}
	return out
}

// validate checks the session verbs:
//
//   - Each command and each tail has at most 4096 arguments of at most
//     128 KiB with no NUL byte.
//   - A headless tail needs a launch command whose first argument is not
//     empty. The same applies to the interactive verbs when the interactive
//     launch command has no arguments and a tail has arguments: the first
//     argument of the result is not empty.
//   - The list command and each ACP command are complete commands.
//   - At most MaxKitACP ACP agents with different names of valid text, a
//     positive protocol version and a valid environment.
//
// The errors name the field, never a value.
func (s *KitSessions) validate() error {
	if s == nil {
		return nil
	}
	if err := checkKitArgv("kit: sessions.launch", s.Launch, false); err != nil {
		return err
	}
	headless := false
	for _, v := range []struct {
		name string
		tail []string
	}{{"prompt", s.Prompt}, {"resume", s.Resume}, {"continue", s.Continue}} {
		if err := checkKitArgv("kit: sessions."+v.name, v.tail, false); err != nil {
			return err
		}
		headless = headless || len(v.tail) > 0
	}
	if headless {
		if err := checkKitArgv("kit: sessions.launch", s.Launch, true); err != nil {
			return err
		}
	}
	if len(s.List) > 0 {
		if err := checkKitArgv("kit: sessions.list", s.List, true); err != nil {
			return err
		}
	}
	if err := s.Interactive.validate(); err != nil {
		return err
	}
	if len(s.ACP) > MaxKitACP {
		return fmt.Errorf("kit: sessions: %d ACP agents; the limit is %d", len(s.ACP), MaxKitACP)
	}
	seen := make(map[string]int, len(s.ACP))
	for i, a := range s.ACP {
		if err := a.validate(); err != nil {
			return fmt.Errorf("kit: sessions: ACP agent %d: %w", i, err)
		}
		if j, ok := seen[a.Agent]; ok {
			return fmt.Errorf("kit: sessions: ACP agent %d has the name of ACP agent %d", i, j)
		}
		seen[a.Agent] = i
	}
	return nil
}

// validate checks the interactive verbs. Nil is valid.
func (s *KitInteractiveSessions) validate() error {
	if s == nil {
		return nil
	}
	if err := checkKitArgv("kit: sessions.interactive.launch", s.Launch, false); err != nil {
		return err
	}
	for _, v := range []struct {
		name string
		tail []string
	}{{"prompt", s.Prompt}, {"resume", s.Resume}, {"continue", s.Continue}, {"new", s.New}, {"picker", s.Picker}} {
		if err := checkKitArgv("kit: sessions.interactive."+v.name, v.tail, false); err != nil {
			return err
		}
		if len(s.Launch) == 0 && len(v.tail) > 0 && v.tail[0] == "" {
			return fmt.Errorf("kit: sessions.interactive.%s has no command", v.name)
		}
	}
	if len(s.Launch) > 0 && s.Launch[0] == "" {
		return errors.New("kit: sessions.interactive.launch has an empty first argument")
	}
	return nil
}

// validate checks one ACP agent. The error never quotes a value.
func (a KitACP) validate() error {
	if a.Agent == "" || len(a.Agent) > maxKitText || !utf8.ValidString(a.Agent) || hasControl(a.Agent) ||
		strings.ContainsAny(a.Agent, " \t") {
		return fmt.Errorf("the agent name is not valid text of 1 to %d bytes", maxKitText)
	}
	if err := checkKitArgv("the command", a.Command, true); err != nil {
		return err
	}
	if a.ProtocolVersion < 1 {
		return errors.New("the protocol version is less than 1")
	}
	if len(a.Env) > maxKitEnv {
		return fmt.Errorf("the environment has %d variables; the limit is %d", len(a.Env), maxKitEnv)
	}
	for k, v := range a.Env {
		if !validKitEnvName(k) {
			return errors.New("the environment has a variable name that is not valid")
		}
		if len(k)+1+len(v) > maxKitArg || strings.IndexByte(v, 0) >= 0 {
			return fmt.Errorf("the value of %s is longer than %d bytes or has a NUL byte", k, maxKitArg)
		}
	}
	return nil
}
