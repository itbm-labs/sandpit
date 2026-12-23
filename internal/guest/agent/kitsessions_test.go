//go:build linux

package agent

import (
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// sessionKit returns a kit config with all the session verbs except the
// interactive picker.
func sessionKit() *guestproto.KitConfig {
	return &guestproto.KitConfig{Sessions: &guestproto.KitSessions{
		Launch:   []string{"agent", "--yes"},
		Prompt:   []string{"-p", guestproto.KitPromptPlaceholder},
		Resume:   []string{"-p", "--resume=" + guestproto.KitSessionIDPlaceholder, guestproto.KitPromptPlaceholder},
		Continue: []string{"--continue"},
		List:     []string{"sh", "-c", "agent sessions"},
		Interactive: &guestproto.KitInteractiveSessions{
			Launch:   []string{"agent"},
			Prompt:   []string{guestproto.KitPromptPlaceholder},
			Resume:   []string{"--resume", guestproto.KitSessionIDPlaceholder},
			Continue: []string{},
			New:      []string{"--tui"},
		},
		ACP: []guestproto.KitACP{
			{Agent: guestproto.KitDefaultNamespace + "agent", Command: []string{"agent-acp", "--stdio"}, Env: map[string]string{"ACP_MODE": "1", "IS_SANDBOX": "0"}, ProtocolVersion: 1},
			{Agent: "example.com/other", Command: []string{"other-acp"}, ProtocolVersion: 2},
		},
	}}
}

// TestKitSessionExec checks the command of each verb, the substitution of
// the placeholders, and the errors.
func TestKitSessionExec(t *testing.T) {
	const prompt = "fix the \"test\"; rm -rf / $HOME {{.SessionID}}"
	tests := []struct {
		name       string
		args       []string
		tty, stdin bool
		want       []string
		env        map[string]string
		err        string
	}{
		{name: "prompt", args: []string{"prompt", prompt}, want: []string{"agent", "--yes", "-p", prompt}},
		{name: "prompt with a terminal", args: []string{"prompt", "a b"}, tty: true, want: []string{"agent", "--yes", "-p", "a b"}},
		{name: "resume", args: []string{"resume", "id 1", "go on"}, want: []string{"agent", "--yes", "-p", "--resume=id 1", "go on"}},
		{name: "continue", args: []string{"continue"}, want: []string{"agent", "--yes", "--continue"}},
		{name: "list", args: []string{"list"}, want: []string{"sh", "-c", "agent sessions"}},
		{name: "interactive prompt", args: []string{"--interactive", "prompt", "hi"}, tty: true, want: []string{"agent", "hi"}},
		{name: "interactive resume", args: []string{"--interactive", "resume", "s1"}, tty: true, want: []string{"agent", "--resume", "s1"}},
		{name: "interactive continue", args: []string{"--interactive", "continue"}, tty: true, want: []string{"agent"}},
		{name: "new", args: []string{"new"}, tty: true, want: []string{"agent", "--tui"}},
		{name: "interactive new", args: []string{"--interactive", "new"}, tty: true, want: []string{"agent", "--tui"}},
		{name: "interactive list", args: []string{"--interactive", "list"}, want: []string{"sh", "-c", "agent sessions"}},
		{name: "acp short name", args: []string{"acp", "agent"}, stdin: true, want: []string{"agent-acp", "--stdio"}, env: map[string]string{"ACP_MODE": "1", "IS_SANDBOX": "0"}},
		{name: "acp full name", args: []string{"acp", "com.docker.kit/agent"}, stdin: true, want: []string{"agent-acp", "--stdio"}, env: map[string]string{"ACP_MODE": "1", "IS_SANDBOX": "0"}},
		{name: "acp other", args: []string{"acp", "example.com/other"}, stdin: true, want: []string{"other-acp"}},

		{name: "no verb", args: nil, err: "give a verb"},
		{name: "unknown verb", args: []string{"frobnicate"}, err: "has no such verb"},
		{name: "no prompt", args: []string{"prompt"}, err: "takes the prompt as one argument"},
		{name: "two prompts", args: []string{"prompt", "a", "b"}, err: "takes the prompt as one argument"},
		{name: "empty prompt", args: []string{"prompt", ""}, err: "prompt of prompt is empty"},
		{name: "blank prompt", args: []string{"prompt", " \t"}, err: "prompt of prompt is empty"},
		{name: "resume without prompt", args: []string{"resume", "s1"}, err: "takes 2 arguments, not 1"},
		{name: "empty session", args: []string{"resume", "", "p"}, err: "session ID of resume is empty"},
		{name: "continue with prompt", args: []string{"continue", "p"}, err: "continue takes no arguments"},
		{name: "list with argument", args: []string{"list", "x"}, err: "takes no arguments"},
		{name: "interactive without terminal", args: []string{"--interactive", "prompt", "hi"}, err: "needs a terminal"},
		{name: "new without terminal", args: []string{"new"}, err: "needs a terminal"},
		{name: "new with argument", args: []string{"new", "x"}, tty: true, err: "takes no arguments"},
		{name: "picker unsupported", args: []string{"picker"}, tty: true, err: "do not support picker: the operation is not supported"},
		{name: "acp without input", args: []string{"acp", "agent"}, err: "reads standard input"},
		{name: "acp with terminal", args: []string{"acp", "agent"}, tty: true, stdin: true, err: "runs with no terminal"},
		{name: "acp interactive", args: []string{"--interactive", "acp"}, tty: true, stdin: true, err: "no interactive form"},
		{name: "acp two agents", args: []string{"acp"}, stdin: true, err: "give the agent name"},
		{name: "acp unknown agent", args: []string{"acp", "missing-agent"}, stdin: true, err: "no ACP agent with this name"},
		{name: "acp two names", args: []string{"acp", "a", "b"}, stdin: true, err: "at most one argument"},
		{name: "long prompt", args: []string{"prompt", strings.Repeat("p", maxSessionArg+1)}, err: "longer than"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			run, err := kitSessionExec(sessionKit(), tt.args, tt.tty, tt.stdin)
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("error %v, want %q", err, tt.err)
				}
				if strings.Contains(err.Error(), "frobnicate") || strings.Contains(err.Error(), "missing-agent") {
					t.Errorf("the error quotes the input: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(run.argv, tt.want) {
				t.Errorf("argv %q, want %q", run.argv, tt.want)
			}
			if len(run.env) != len(tt.env) {
				t.Errorf("env %v, want %v", run.env, tt.env)
			}
			for k, v := range tt.env {
				if run.env[k] != v {
					t.Errorf("env %v, want %v", run.env, tt.env)
				}
			}
		})
	}
}

// TestKitSessionVerbsUnsupported checks the errors of kits with few
// verbs: each names the verbs of the kits.
func TestKitSessionVerbsUnsupported(t *testing.T) {
	if _, err := kitSessionExec(nil, []string{"prompt", "x"}, false, false); err == nil || !strings.Contains(err.Error(), "declare no agent sessions") {
		t.Errorf("no kit: %v", err)
	}
	if _, err := kitSessionExec(&guestproto.KitConfig{}, []string{"prompt", "x"}, false, false); err == nil || !strings.Contains(err.Error(), "declare no agent sessions") {
		t.Errorf("no sessions: %v", err)
	}
	kc := &guestproto.KitConfig{Sessions: &guestproto.KitSessions{List: []string{"ls"}}}
	for _, args := range [][]string{{"prompt", "x"}, {"resume", "a", "b"}, {"continue"}, {"--interactive", "prompt", "x"}, {"new"}, {"acp"}} {
		_, err := kitSessionExec(kc, args, true, true)
		if err == nil || !strings.Contains(err.Error(), "the operation is not supported") || !strings.Contains(err.Error(), "The verbs of the kits are: list.") {
			t.Errorf("%q: %v", args, err)
		}
	}
	// An interactive config without a launch command and with an empty
	// tail has no command.
	kc = &guestproto.KitConfig{Sessions: &guestproto.KitSessions{Interactive: &guestproto.KitInteractiveSessions{New: []string{}}}}
	if _, err := kitSessionExec(kc, []string{"new"}, true, false); err == nil || !strings.Contains(err.Error(), "no command") {
		t.Errorf("new with no command: %v", err)
	}
	// With no launch command, a prompt or a session ID never becomes the
	// program.
	kc = &guestproto.KitConfig{Sessions: &guestproto.KitSessions{Interactive: &guestproto.KitInteractiveSessions{
		Prompt: []string{guestproto.KitPromptPlaceholder},
		Resume: []string{"--resume=" + guestproto.KitSessionIDPlaceholder},
	}}}
	for _, args := range [][]string{{"--interactive", "prompt", "secret-prompt"}, {"--interactive", "resume", "secret-id"}} {
		_, err := kitSessionExec(kc, args, true, true)
		if err == nil || !strings.Contains(err.Error(), "the kits give no command") || strings.Contains(err.Error(), "secret") {
			t.Errorf("%q with no launch command: %v", args, err)
		}
	}
	// Without newSession, new is the launch command alone.
	kc = &guestproto.KitConfig{Sessions: &guestproto.KitSessions{Interactive: &guestproto.KitInteractiveSessions{Launch: []string{"tui"}}}}
	if run, err := kitSessionExec(kc, []string{"new"}, true, false); err != nil || !slices.Equal(run.argv, []string{"tui"}) {
		t.Errorf("new = %q, %v", run.argv, err)
	}
}

// TestKitSessionSbx checks that with sbx@1 a verb runs through bash, and
// that an ACP agent cannot set a variable of sbx@1.
func TestKitSessionSbx(t *testing.T) {
	kc := sessionKit()
	kc.ImageUser = true
	run, err := kitSessionExec(kc, []string{"prompt", "x"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"/bin/bash", "-c", `exec "$@"`, "bash", "agent", "--yes", "-p", "x"}; !slices.Equal(run.argv, want) {
		t.Errorf("argv %q, want %q", run.argv, want)
	}
	run, err = kitSessionExec(kc, []string{"acp", "agent"}, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := run.env["IS_SANDBOX"]; ok || run.env["ACP_MODE"] != "1" {
		t.Errorf("env %v", run.env)
	}
	if kc.Sessions.ACP[0].Env["IS_SANDBOX"] != "0" {
		t.Error("kitSessionExec changed the config")
	}
}

func TestOverlayEnv(t *testing.T) {
	env := []string{"A=1", "B=2", "C=3"}
	if got := overlayEnv(env, nil); !slices.Equal(got, env) {
		t.Errorf("no overlay: %q", got)
	}
	if got := overlayEnv(env, map[string]string{"B": "x", "D": ""}); !slices.Equal(got, []string{"A=1", "B=x", "C=3", "D="}) {
		t.Errorf("overlay: %q", got)
	}
}

// TestKitSessionGuest runs session verbs as execs of a guest agent: the
// verbs wait for kit.start, and then run with the environment of the kits.
func TestKitSessionGuest(t *testing.T) {
	printArgs := []string{"/bin/sh", "-c", `printf '[%s]' "$@"`, "agent"}
	cfg := guestproto.Config{Kit: &guestproto.KitConfig{
		RuntimeEnv: map[string]string{"KIT_RT": "rt", "ACP_VAR": "runtime"},
		Launch:     []string{"/bin/sh", "-c", "read x"},
		Sessions: &guestproto.KitSessions{
			Launch: printArgs,
			Prompt: []string{"-p", guestproto.KitPromptPlaceholder},
			List:   []string{"/bin/sh", "-c", "echo s2; echo s1"},
			Interactive: &guestproto.KitInteractiveSessions{
				Launch: printArgs,
				Prompt: []string{"--ui", guestproto.KitPromptPlaceholder},
				New:    []string{},
			},
			ACP: []guestproto.KitACP{{
				Agent:           guestproto.KitDefaultNamespace + "agent",
				Command:         []string{"/bin/sh", "-c", `read line; echo "got $line $ACP_VAR $KIT_RT"`},
				Env:             map[string]string{"ACP_VAR": "acp"},
				ProtocolVersion: 1,
			}},
		},
	}}
	g := startGuest(t, cfg, nil)
	user := execUser()

	// The verbs wait for the kits.
	resp, err := g.client.Call(guestproto.Request{Op: guestproto.OpExecStart, ExecID: "early", Argv: []string{guestproto.KitSessionCommand, "list"}, User: user})
	if err == nil || resp.OK || !strings.Contains(err.Error(), "did not start yet") {
		t.Fatalf("a verb before kit.start: %+v %v", resp, err)
	}
	if resp := g.kitCall(guestproto.OpKitStart); !resp.OK {
		t.Fatalf("kit.start = %+v", resp)
	}

	g.start(guestproto.Request{ExecID: "p", Argv: []string{guestproto.KitSessionCommand, "prompt", "a b; $HOME"}, User: user})
	if a := g.attach("p"); a.wait() != 0 || a.out.String() != "[-p][a b; $HOME]" {
		t.Errorf("prompt output %q", a.out.String())
	}
	g.start(guestproto.Request{ExecID: "l", Argv: []string{guestproto.KitSessionCommand, "list"}, User: user})
	if a := g.attach("l"); a.wait() != 0 || a.out.String() != "s2\ns1\n" {
		t.Errorf("list output %q", a.out.String())
	}

	// An interactive verb runs with a terminal.
	g.start(guestproto.Request{ExecID: "i", Argv: []string{guestproto.KitSessionCommand, "--interactive", "prompt", "hi"}, User: user, TTY: true, Stdin: true})
	a := g.attach("i")
	a.waitFor("[--ui][hi]")
	if code := a.wait(); code != 0 {
		t.Errorf("interactive exit code %d", code)
	}
	resp, err = g.client.Call(guestproto.Request{Op: guestproto.OpExecStart, ExecID: "n", Argv: []string{guestproto.KitSessionCommand, "new"}, User: user})
	if err == nil || resp.OK || !strings.Contains(err.Error(), "needs a terminal") {
		t.Errorf("new with no terminal: %+v %v", resp, err)
	}

	// An ACP agent reads standard input with no terminal. Its variables
	// come after the runtime variables.
	g.start(guestproto.Request{ExecID: "acp", Argv: []string{guestproto.KitSessionCommand, "acp"}, User: user, Stdin: true})
	a = g.attach("acp")
	a.send(guestproto.FrameStdin, []byte("hello\n"))
	if code := a.wait(); code != 0 || a.out.String() != "got hello acp rt\n" {
		t.Errorf("acp exit code %d, output %q", code, a.out.String())
	}

	// A verb that the kits do not have.
	resp, err = g.client.Call(guestproto.Request{Op: guestproto.OpExecStart, ExecID: "r", Argv: []string{guestproto.KitSessionCommand, "resume", "id", "p"}, User: user})
	if err == nil || resp.OK || !strings.Contains(err.Error(), "the operation is not supported") {
		t.Errorf("resume: %+v %v", resp, err)
	}
	// The log never has the prompt.
	if strings.Contains(g.log.String(), "a b; $HOME") {
		t.Errorf("the log has the prompt: %s", g.log.String())
	}
}

// FuzzKitSessionArgs checks the words of a session exec: no panic, a
// command with a program and a bounded size, and errors that do not depend
// on the values of the arguments after the verb, so that they never quote
// a prompt or a session ID.
func FuzzKitSessionArgs(f *testing.F) {
	f.Add("prompt\x00hello", false, false)
	f.Add("resume\x00id\x00go on", false, false)
	f.Add("--interactive\x00resume\x00id", true, false)
	f.Add("acp\x00agent", false, true)
	f.Add("acp", false, true)
	f.Add("new", true, true)
	f.Add("list", false, false)
	f.Add("prompt\x00{{.SessionID}}{{.Prompt}}", false, false)
	f.Add("continue\x00x", false, false)
	f.Fuzz(func(t *testing.T, words string, tty, stdin bool) {
		if len(words) > 1<<16 {
			return
		}
		var args []string
		if words != "" {
			args = strings.Split(words, "\x00")
		}
		for variant := range 3 {
			kc := sessionKit()
			switch variant {
			case 1:
				kc.ImageUser = true
			case 2:
				// No interactive launch command: a tail gives the program.
				kc.Sessions.Interactive.Launch = nil
			}
			run, err := kitSessionExec(kc, args, tty, stdin)
			if err == nil {
				if len(run.argv) == 0 || run.argv[0] == "" {
					t.Fatalf("argv %q", run.argv)
				}
				total := 0
				for _, a := range run.argv {
					if len(a) > maxSessionArg {
						t.Fatalf("an argument has %d bytes", len(a))
					}
					total += len(a) + 1
				}
				if total > maxSessionArgv+64 {
					t.Fatalf("the command has %d bytes", total)
				}
				continue
			}
			// Replace each value after the verb with another value of the
			// same kind (empty, blank or text). The error must not change.
			start := 1
			if len(args) > 0 && args[0] == guestproto.KitSessionInteractive {
				start = 2
			}
			if len(args) > start && args[start-1] == guestproto.KitVerbACP {
				// The agent name chooses the agent.
				continue
			}
			other := slices.Clone(args)
			for i := start; i < len(other); i++ {
				switch {
				case other[i] == "":
				case strings.TrimSpace(other[i]) == "":
					other[i] = " "
				default:
					other[i] = "\x01value\x01"
				}
			}
			_, err2 := kitSessionExec(kc, other, tty, stdin)
			if err2 == nil || err2.Error() != err.Error() {
				if len(args) > start && err2 != nil && strings.Contains(err.Error(), "longer than") {
					continue
				}
				t.Fatalf("the error depends on the values: %q and %v", err.Error(), err2)
			}
		}
	})
}
