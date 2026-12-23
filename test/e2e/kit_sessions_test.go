//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The tests of the session capabilities of the kits: agent-sessions@1
// and @2, agent-interactive-sessions@1 and acp@1.

// sessionAgent is the agent of the session test kit. It prints its
// arguments, each in brackets. The workload ("--workload" first) also
// writes them to a file, and then stays as a shell.
const sessionAgent = `#!/bin/sh
printf '[%s]' "$@"
echo
if [ "$1" = --workload ]; then
	printf '[%s]' "$@" > /var/tmp/launch.out
	exec /bin/sh
fi
`

// sessionACP is the ACP agent of the session test kit. It reads one line
// from standard input and writes it back with two variables.
const sessionACP = `#!/bin/sh
read -r line
echo "got $line $ACP_MODE $SESSION_VAR"
echo "acp-stderr" >&2
`

// sessionKitCaps returns the capability requests of the session test kit.
func sessionKitCaps(t *testing.T) []spec.Capability {
	t.Helper()
	return []spec.Capability{
		lifecycleRequest(t, spec.Lifecycle{Interactive: []string{"--workload"}}),
		configRequest(t, "agent-sessions@2", false, spec.AgentSessions{
			Prompt: []string{"-p", "{{.Prompt}}"},
			Resume: []string{"--resume", "{{.SessionID}}", "-p", "{{.Prompt}}"},
			List:   spec.CommandLine{"/usr/local/bin/e2e-sessions"},
		}),
		configRequest(t, "agent-interactive-sessions@1", false, spec.AgentInteractiveSessions{
			Prompt:        []string{"--ui-prompt", "{{.Prompt}}"},
			Resume:        []string{"--ui-resume", "{{.SessionID}}"},
			SessionPicker: []string{"--pick"},
		}),
		// The kit provides e2e-agent, so this ACP agent applies.
		configRequest(t, "acp@1", false, spec.ACP{
			Agent:   "e2e-agent",
			Command: spec.CommandLine{"/usr/local/bin/e2e-acp"},
			Env:     map[string]string{"ACP_MODE": "stdio", "SESSION_VAR": "acp"},
		}),
		// No kit provides other-agent, so this ACP agent does not apply.
		configRequest(t, "acp@1", false, spec.ACP{
			Agent:   "other-agent",
			Command: spec.CommandLine{"/bin/false"},
		}),
	}
}

// TestKitSessions checks the session verbs of a workload kit: the
// headless verbs run the Entrypoint and the Cmd with the tail of the verb,
// the interactive verbs need a terminal and run the Entrypoint with their
// tail, the verb list runs the list command, and the verb acp runs the
// ACP agent on standard input and standard output. It also checks the
// agent arguments of the sandbox at the end of the kit launch, and that
// the declarations grant nothing.
func TestKitSessions(t *testing.T) {
	d := NewDaemon(t)
	ctx, cancel := context.WithTimeout(context.Background(), kitTestTimeout)
	defer cancel()

	files := []layerFile{
		{name: "usr/local/bin/e2e-agent", mode: 0o755, content: sessionAgent},
		{name: "usr/local/bin/e2e-acp", mode: 0o755, content: sessionACP},
		{name: "usr/local/bin/e2e-sessions", mode: 0o755, content: "#!/bin/sh\nprintf 's2\\ns1\\n'\n"},
	}
	ref := newRuntimeKit(t, d, e2eKit{caps: sessionKitCaps(t)}, files, func(c *v1.Config) {
		c.Entrypoint = []string{"/usr/local/bin/e2e-agent"}
		c.Cmd = []string{"--headless"}
		c.Env = append(c.Env, "SESSION_VAR=image")
	})

	// The sandbox has agent arguments. They go at the end of the kit
	// launch, after the interactive tail of lifecycle@1.
	name := UniqueName("kitsess")
	start, mode := true, api.WorkspaceMode("mountless")
	refs := []api.KitRefArgs{{Ref: ref}}
	agentArgs := []string{"--extra", "two words"}
	op, err := d.Client().CreateSandbox(ctx, api.SandboxCreate{
		Agent: "shell", Name: &name, Kits: &refs, Start: &start, Mode: &mode, AgentArgs: &agentArgs,
	})
	if err != nil {
		t.Fatalf("create a sandbox with the session kit: %v", err)
	}
	d.CleanupSandbox(t, name)
	if _, err := d.Client().Wait(ctx, op.Id); err != nil {
		t.Fatalf("create a sandbox with the session kit: %v", err)
	}
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	pollGuestFile(t, d, name, "/var/tmp/launch.out", "[--workload][--extra][two words]")

	session := func(args ...string) Result {
		t.Helper()
		return d.Exec(t, name, append([]string{guestproto.KitSessionCommand}, args...)...)
	}
	wantOut := func(r Result, want string) {
		t.Helper()
		if r.Code != 0 || r.Stdout != want {
			t.Errorf("want exit code 0 and %q: %s", want, r)
		}
	}
	wantErr := func(r Result, want string) {
		t.Helper()
		if r.Code == 0 || !strings.Contains(r.Stderr, want) {
			t.Errorf("want an error with %q: %s", want, r)
		}
	}

	// The headless verbs: the Entrypoint, the Cmd and the tail. The prompt
	// is one argument with no shell in between. The agent arguments of
	// the sandbox are not in a session verb.
	const prompt = "session-prompt-stays-in-the-guest; $HOME *"
	wantOut(session("prompt", prompt), "[--headless][-p]["+prompt+"]\n")
	wantOut(session("resume", "s1", "go on"), "[--headless][--resume][s1][-p][go on]\n")
	wantOut(session("list"), "s2\ns1\n")

	// agent-sessions@2 refuses an empty prompt. A verb that the kits do
	// not declare is not supported.
	wantErr(session("prompt", " "), "the prompt of prompt is empty")
	wantErr(session("prompt"), "takes the prompt as one argument")
	wantErr(session("resume", "", "x"), "the session ID of resume is empty")
	wantErr(session("continue", "x"), "do not support continue: the operation is not supported")
	wantErr(session("--interactive", "continue", "x"), "do not support --interactive continue")
	wantErr(session("frobnicate"), "has no such verb")
	wantErr(session(), "give a verb")

	// The interactive verbs need a terminal.
	wantErr(session("--interactive", "prompt", "x"), "needs a terminal: run it with sandpit exec -it")
	wantErr(session("picker"), "needs a terminal")
	tm := d.StartTerm(t, "exec", "-it", name, "--", guestproto.KitSessionCommand, "--interactive", "prompt", "hi there")
	tm.Expect("[--ui-prompt][hi there]", termTimeout)
	if code := tm.Wait(time.Minute); code != 0 {
		t.Errorf("--interactive prompt: exit code %d; output:\n%q", code, tm.Output())
	}
	tm = d.StartTerm(t, "exec", "-it", name, "--", guestproto.KitSessionCommand, "picker")
	tm.Expect("[--pick]", termTimeout)
	if code := tm.Wait(time.Minute); code != 0 {
		t.Errorf("picker: exit code %d; output:\n%q", code, tm.Output())
	}
	// With no newSession, the verb new runs the interactive launch of
	// lifecycle@1, without the agent arguments.
	tm = d.StartTerm(t, "exec", "-it", name, "--", guestproto.KitSessionCommand, "new")
	tm.Expect("[--workload]", termTimeout)
	tm.Send("echo new-$((40+2))\r")
	tm.Expect("new-42", termTimeout)
	tm.Send("exit\r")
	if code := tm.Wait(time.Minute); code != 0 {
		t.Errorf("new: exit code %d; output:\n%q", code, tm.Output())
	}

	// acp: the ACP agent on standard input and standard output, with its
	// variables over those of the image. Its standard error stays apart.
	// The only ACP agent that applies needs no name.
	for _, args := range [][]string{{"acp"}, {"acp", "e2e-agent"}, {"acp", "com.docker.kit/e2e-agent"}} {
		r := d.RunWith(t, RunOptions{Stdin: strings.NewReader("hello acp\n")},
			append([]string{"exec", "-i", name, "--", guestproto.KitSessionCommand}, args...)...)
		if r.Code != 0 || r.Stdout != "got hello acp stdio acp\n" || !strings.Contains(r.Stderr, "acp-stderr") {
			t.Errorf("%q: %s", args, r)
		}
	}
	wantErr(session("acp"), "acp reads standard input: run it with sandpit exec -i")
	r := d.RunWith(t, RunOptions{Stdin: strings.NewReader("x\n")}, "exec", "-i", name, "--", guestproto.KitSessionCommand, "acp", "other-agent")
	wantErr(r, "the kits have no ACP agent with this name")
	tm = d.StartTerm(t, "exec", "-it", name, "--", guestproto.KitSessionCommand, "acp")
	tm.Expect("acp runs with no terminal", termTimeout)
	if code := tm.Wait(time.Minute); code == 0 {
		t.Errorf("acp with a terminal: exit code 0; output:\n%q", tm.Output())
	}

	// The declarations grant nothing: an ordinary exec does not get the
	// variables of the ACP agent, and the permission surface of the kits
	// is empty.
	if got := d.Sh(t, name, `echo "${ACP_MODE:-unset} $SESSION_VAR"`); got != "unset image\n" {
		t.Errorf("the variables of an exec: %q", got)
	}
	if k := sandboxKit(ctx, t, d, name); k.Surface != nil {
		for key, v := range *k.Surface {
			raw, _ := json.Marshal(v)
			if s := string(raw); s != "null" && s != "[]" && s != "{}" && s != "false" && s != `""` {
				t.Errorf("the permission surface has %s: %s", key, s)
			}
		}
	}

	// A restart puts the session table in the guest again.
	d.MustRun(t, "stop", name)
	d.MustRun(t, "start", name)
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	wantOut(session("prompt", "after the restart"), "[--headless][-p][after the restart]\n")

	// A sandbox with no kits has no session verbs.
	plain := d.CreateShell(t, "")
	r = d.Exec(t, plain.Name, guestproto.KitSessionCommand, "prompt", "x")
	wantErr(r, "the kits of this sandbox declare no agent sessions")

	// No log line has the prompt.
	if strings.Contains(d.Log(), "session-prompt-stays-in-the-guest") {
		t.Error("the daemon log has the prompt of a session verb")
	}
}
