//go:build linux

package agent

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The session verbs of the kits (agent-sessions@1, agent-sessions@2,
// agent-interactive-sessions@1 and acp@1).
//
// An exec whose command is guestproto.KitSessionCommand runs one verb of
// Config.Kit.Sessions. resolveExec gives the words after the command to
// kitSessionExec, which returns the command of the verb and the variables
// that the verb adds. Then the exec starts as each other exec: as the user
// of the request, in the working folder of the sandbox, with the
// environment of an exec of the kits. The variables of an ACP agent come
// last, so they replace the variables of the other layers.
//
// The words come from the client of the daemon. The guest agent puts the
// prompt and the session ID in place of their placeholders, as they are:
// with no shell quoting, and each argument of the tail stays one argument.
// It replaces each placeholder in one pass, so a placeholder in a prompt
// stays text. An error never quotes a prompt or a session ID. The exec log
// line gives only the name of the program.
//
// With sbx@1 (KitConfig.ImageUser), the command runs through bash, as the
// workload does (kitLaunch), so that it reads BASH_ENV.

func init() { registerFeature(guestproto.FeatureKitSessions) }

const (
	// maxSessionArg is the longest argument after the substitution in
	// bytes: the limit of Linux for one argument (MAX_ARG_STRLEN), less
	// its NUL byte.
	maxSessionArg = 128<<10 - 1
	// maxSessionArgv is the largest total size of the arguments of a verb
	// in bytes.
	maxSessionArgv = 1 << 20
	// maxSessionNames is the longest list of names in an error, in bytes.
	maxSessionNames = 512
)

// kitSessionRun is the command of a session verb.
type kitSessionRun struct {
	// argv is the command.
	argv []string
	// env holds the variables that the verb adds after all other layers.
	env map[string]string
}

// kitSessionExec resolves the words args that follow
// guestproto.KitSessionCommand in an exec, with the session verbs of kc.
// tty and stdin are the terminal and the input of the exec.
func kitSessionExec(kc *guestproto.KitConfig, args []string, tty, stdin bool) (kitSessionRun, error) {
	if kc == nil || kc.Sessions == nil {
		return kitSessionRun{}, errors.New("the kits of this sandbox declare no agent sessions: " +
			guestproto.KitSessionCommand + " needs agent-sessions@1, agent-sessions@2, agent-interactive-sessions@1 or acp@1")
	}
	s := kc.Sessions
	interactive := false
	if len(args) > 0 && args[0] == guestproto.KitSessionInteractive {
		interactive, args = true, args[1:]
	}
	if len(args) == 0 {
		return kitSessionRun{}, fmt.Errorf("give a verb: %s [%s] VERB. %s",
			guestproto.KitSessionCommand, guestproto.KitSessionInteractive, sessionVerbsText(s))
	}
	verb, args := args[0], args[1:]
	switch verb {
	case guestproto.KitVerbList:
		if len(args) > 0 {
			return kitSessionRun{}, fmt.Errorf("%s takes no arguments", verb)
		}
		if len(s.List) == 0 {
			return kitSessionRun{}, sessionUnsupported(s, verb)
		}
		return kitSessionCommand(kc, slices.Clone(s.List), nil)
	case guestproto.KitVerbACP:
		return kitACPExec(kc, interactive, args, tty, stdin)
	case guestproto.KitVerbNew, guestproto.KitVerbPicker:
		// These verbs exist only in the interactive form.
		interactive = true
	case guestproto.KitVerbPrompt, guestproto.KitVerbResume, guestproto.KitVerbContinue:
	default:
		return kitSessionRun{}, fmt.Errorf("%s has no such verb. The verbs are %s, %s, %s, %s, %s, %s and %s",
			guestproto.KitSessionCommand, guestproto.KitVerbPrompt, guestproto.KitVerbResume, guestproto.KitVerbContinue,
			guestproto.KitVerbList, guestproto.KitVerbNew, guestproto.KitVerbPicker, guestproto.KitVerbACP)
	}
	launch, tail, label, ok := sessionVerb(s, verb, interactive)
	if !ok {
		return kitSessionRun{}, sessionUnsupported(s, label)
	}
	if interactive && !tty {
		return kitSessionRun{}, fmt.Errorf("%s needs a terminal: run it with sandpit exec -it", label)
	}
	argv, err := sessionArgv(label, launch, tail, args)
	if err != nil {
		return kitSessionRun{}, err
	}
	return kitSessionCommand(kc, argv, nil)
}

// sessionVerb returns the launch command and the tail of a verb, and its
// name for a message. ok is false when the kits do not have the verb.
func sessionVerb(s *guestproto.KitSessions, verb string, interactive bool) (launch, tail []string, label string, ok bool) {
	if !interactive {
		switch verb {
		case guestproto.KitVerbPrompt:
			tail = s.Prompt
		case guestproto.KitVerbResume:
			tail = s.Resume
		case guestproto.KitVerbContinue:
			tail = s.Continue
		}
		// An empty headless tail means that the kits do not have the
		// verb (agent-sessions@1).
		return s.Launch, tail, verb, len(tail) > 0
	}
	label = verb
	if verb != guestproto.KitVerbNew && verb != guestproto.KitVerbPicker {
		label = guestproto.KitSessionInteractive + " " + verb
	}
	in := s.Interactive
	if in == nil {
		return nil, nil, label, false
	}
	switch verb {
	case guestproto.KitVerbPrompt:
		tail = in.Prompt
	case guestproto.KitVerbResume:
		tail = in.Resume
	case guestproto.KitVerbContinue:
		tail = in.Continue
	case guestproto.KitVerbPicker:
		tail = in.Picker
	case guestproto.KitVerbNew:
		// The verb new always exists. Without a tail, it is the launch
		// command alone.
		if tail = in.New; tail == nil {
			tail = []string{}
		}
	}
	// An empty interactive tail that is not nil means the launch command
	// alone (agent-interactive-sessions@1).
	return in.Launch, tail, label, tail != nil
}

// sessionArgv puts the values of args in the placeholders of tail, and
// returns the launch command and the tail. The tail decides the
// arguments: first a session ID when it has guestproto.KitSessionIDPlaceholder,
// then a prompt when it has guestproto.KitPromptPlaceholder. Each value must
// not be empty. The error never quotes a value.
func sessionArgv(label string, launch, tail, args []string) ([]string, error) {
	hasPlaceholder := func(a string) bool {
		return strings.Contains(a, guestproto.KitSessionIDPlaceholder) || strings.Contains(a, guestproto.KitPromptPlaceholder)
	}
	// The program comes from the kits, never from a value of the caller:
	// the exec log line and a "not found" error give the program name.
	if len(launch) == 0 && len(tail) > 0 && hasPlaceholder(tail[0]) {
		return nil, fmt.Errorf("the kits give no command for %s", label)
	}
	needID := slices.ContainsFunc(tail, func(a string) bool { return strings.Contains(a, guestproto.KitSessionIDPlaceholder) })
	needPrompt := slices.ContainsFunc(tail, func(a string) bool { return strings.Contains(a, guestproto.KitPromptPlaceholder) })
	usage := guestproto.KitSessionCommand + " " + label
	want := 0
	if needID {
		usage += " SESSION-ID"
		want++
	}
	if needPrompt {
		usage += " PROMPT"
		want++
	}
	if len(args) != want {
		msg := fmt.Sprintf("%s takes %d arguments, not %d", label, want, len(args))
		switch {
		case want == 0:
			msg = label + " takes no arguments"
		case want == 1 && needPrompt:
			msg = label + " takes the prompt as one argument: quote a prompt with spaces"
		case want == 1:
			msg = label + " takes the session ID as one argument"
		}
		return nil, fmt.Errorf("%s. Use: %s", msg, usage)
	}
	var id, prompt string
	if needID {
		id, args = args[0], args[1:]
		if strings.TrimSpace(id) == "" {
			return nil, fmt.Errorf("the session ID of %s is empty", label)
		}
	}
	if needPrompt {
		prompt = args[0]
		if strings.TrimSpace(prompt) == "" {
			return nil, fmt.Errorf("the prompt of %s is empty: give the task for the agent", label)
		}
	}
	r := strings.NewReplacer(guestproto.KitPromptPlaceholder, prompt, guestproto.KitSessionIDPlaceholder, id)
	argv := slices.Clone(launch)
	for _, a := range tail {
		argv = append(argv, r.Replace(a))
	}
	if len(argv) == 0 || argv[0] == "" {
		return nil, fmt.Errorf("the kits give no command for %s", label)
	}
	total := 0
	for _, a := range argv {
		if len(a) > maxSessionArg {
			return nil, fmt.Errorf("an argument of %s is longer than %d bytes: use a shorter prompt", label, maxSessionArg)
		}
		total += len(a) + 1
	}
	if total > maxSessionArgv {
		return nil, fmt.Errorf("the command of %s is longer than %d bytes: use a shorter prompt", label, maxSessionArgv)
	}
	return argv, nil
}

// kitACPExec resolves the verb acp: the command of an ACP agent, on
// standard input and standard output with no terminal.
func kitACPExec(kc *guestproto.KitConfig, interactive bool, args []string, tty, stdin bool) (kitSessionRun, error) {
	s := kc.Sessions
	switch {
	case interactive:
		return kitSessionRun{}, errors.New("acp has no interactive form: it runs on standard input and standard output with no terminal")
	case len(s.ACP) == 0:
		return kitSessionRun{}, sessionUnsupported(s, guestproto.KitVerbACP)
	case len(args) > 1:
		return kitSessionRun{}, fmt.Errorf("acp takes at most one argument: the agent name. The ACP agents are %s", acpNames(s))
	case tty:
		return kitSessionRun{}, errors.New("acp runs with no terminal: run it with sandpit exec -i")
	case !stdin:
		return kitSessionRun{}, errors.New("acp reads standard input: run it with sandpit exec -i")
	}
	var a *guestproto.KitACP
	switch {
	case len(args) == 1:
		for i := range s.ACP {
			if s.ACP[i].Matches(args[0]) {
				a = &s.ACP[i]
				break
			}
		}
		if a == nil {
			return kitSessionRun{}, fmt.Errorf("the kits have no ACP agent with this name. The ACP agents are %s", acpNames(s))
		}
	case len(s.ACP) == 1:
		a = &s.ACP[0]
	default:
		return kitSessionRun{}, fmt.Errorf("give the agent name: %s acp AGENT. The ACP agents are %s",
			guestproto.KitSessionCommand, acpNames(s))
	}
	return kitSessionCommand(kc, slices.Clone(a.Command), a.Env)
}

// kitSessionCommand returns the command of a verb. With sbx@1, the
// command runs through bash, as the workload does, and the variables of
// the verb cannot replace the variables of sbx@1.
func kitSessionCommand(kc *guestproto.KitConfig, argv []string, env map[string]string) (kitSessionRun, error) {
	if len(argv) == 0 || argv[0] == "" {
		return kitSessionRun{}, errors.New("the kits give no command for this verb")
	}
	env = maps.Clone(env)
	if kc.ImageUser {
		argv = append([]string{"/bin/bash", "-c", `exec "$@"`, "bash"}, argv...)
		for _, k := range sbxEnvNames {
			delete(env, k)
		}
	}
	return kitSessionRun{argv: argv, env: env}, nil
}

// overlayEnv sets the variables of add in env, a sorted NAME=VALUE list.
// The result is sorted.
func overlayEnv(env []string, add map[string]string) []string {
	if len(add) == 0 {
		return env
	}
	out := make([]string, 0, len(env)+len(add))
	for _, kv := range env {
		if k, _, ok := strings.Cut(kv, "="); ok {
			if _, replaced := add[k]; replaced {
				continue
			}
		}
		out = append(out, kv)
	}
	for k, v := range add {
		out = append(out, k+"="+v)
	}
	slices.Sort(out)
	return out
}

// sessionUnsupported is the error of a verb that the kits do not have.
func sessionUnsupported(s *guestproto.KitSessions, label string) error {
	return fmt.Errorf("the kits of this sandbox do not support %s: the operation is not supported. %s", label, sessionVerbsText(s))
}

// sessionVerbsText names the verbs of the kits for a message.
func sessionVerbsText(s *guestproto.KitSessions) string {
	verbs := s.Verbs()
	if len(verbs) == 0 {
		return "The kits declare no verbs."
	}
	return "The verbs of the kits are: " + clipText(strings.Join(verbs, ", "), maxSessionNames) + "."
}

// acpNames names the ACP agents of the kits for a message.
func acpNames(s *guestproto.KitSessions) string {
	names := make([]string, 0, len(s.ACP))
	for _, a := range s.ACP {
		names = append(names, a.ShortName())
	}
	return clipText(strings.Join(names, ", "), maxSessionNames)
}
