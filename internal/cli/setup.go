package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/service"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// sandpit setup joins the parts that a new user needs: the checks of
// doctor, daemon install, the preset, secret import, the login, the
// template of an agent and the completion. Each step looks first, and does
// nothing when its result is there already. So a second setup is short, and
// setup can go on after Ctrl-C.
//
// Setup prints plain lines and never draws over the text on the screen. All
// text goes to stderr, and only the next command (or the JSON result) goes
// to stdout.

// The states of a step.
const (
	stepOK   = "ok"
	stepSkip = "skip" // the user did not want the step, or it needs an answer
	stepTodo = "todo" // the user must do something after setup
	stepFail = "fail"
)

// The names of the steps that --skip takes, in their order.
const (
	stepHost        = "host"
	stepService     = "service"
	stepProxy       = "proxy"
	stepLinger      = "linger"
	stepPreset      = "preset"
	stepCredentials = "credentials"
	stepAgent       = "agent"
	stepTemplate    = "template"
	stepCompletion  = "completion"
	stepUpdates     = "updates"
	stepTest        = "test"
)

var setupSteps = []string{stepHost, stepService, stepProxy, stepLinger, stepPreset, stepCredentials, stepAgent, stepTemplate, stepCompletion, stepUpdates, stepTest}

// The names of results that are no steps of --skip: the check of the
// settings file, and the check of the backends.
const (
	stepSettings  = "settings"
	stepSandboxes = "sandboxes"
)

// noAgent is the value of --agent and the answer for no agent.
const noAgent = "none"

// testImage is the image of the test sandbox when no template of an agent
// is ready. It is small.
const testImage = "alpine:3.22"

const (
	// setupInfoTimeout limits the call that checks the backends. The first
	// check of a microVM backend starts a test VM.
	setupInfoTimeout = time.Minute
	// setupTestTimeout limits the test sandbox, with the download of its
	// image.
	setupTestTimeout = 5 * time.Minute
)

// setupStep is the result of a step.
type setupStep struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

// setupResult is the JSON output of setup.
type setupResult struct {
	// Ready tells if this computer can run a sandbox.
	Ready bool        `json:"ready"`
	Steps []setupStep `json:"steps"`
	// Next are the commands to run after setup, in their order.
	Next []string `json:"next"`
}

type setupOpts struct {
	yes, fix, importAll, linger, completion, updates bool
	agent, preset                                    string
	skip                                             []string
}

// setupEnd is an error that ends setup, and not only its step: the user
// ended the input, or a later step needs the result.
type setupEnd struct{ err error }

func (e *setupEnd) Error() string { return e.err.Error() }
func (e *setupEnd) Unwrap() error { return e.err }

// setupRun is one run of setup.
type setupRun struct {
	a    *app
	c    *client.Client
	o    setupOpts
	root *cobra.Command
	// ask tells if setup can ask questions.
	ask   bool
	steps []setupStep
	// handled has the names of the problems of the host that setup showed.
	handled map[string]bool
	// restart is true when the daemon must start again to see a correction.
	restart bool
	// works tells if the daemon has a backend that works.
	works bool
	// kind is the kind of the service that runs the daemon, or empty.
	kind service.Kind
	// set has the services with a secret for all sandboxes.
	set map[string]bool
	// logins have the account logins of the agents on this computer, by
	// service.
	logins map[string]string
	agent  string
	// template is the template of the agent, when the daemon has it.
	template string
	// agents are the agents of the daemon, after the first use.
	agents []api.AgentInfo
}

func (a *app) setupCmd() *cobra.Command {
	var o setupOpts
	cmd := &cobra.Command{
		Use:   "setup [--yes | --no-input] [--agent NAME] [--preset PRESET]",
		Short: "Prepare this computer for the first sandbox, step by step",
		Long: `Setup prepares this computer, step by step:

  - host: look for problems that stop the sandboxes. Show the command that
    corrects each problem, and offer to run it.
  - service: install the daemon as a service of your user, and start it.
  - proxy: when your shell uses a proxy, give it to the daemon. A service
    does not get the variables of your shell.
  - linger: on a Linux server, keep the sandboxes after you log out.
  - preset: select the network access of the sandboxes.
  - credentials: find your API keys, and offer to import each one.
  - agent: select an agent, and log in or set its key.
  - template: prepare the template of the agent.
  - completion: turn on the completion of the commands in your shell.
  - updates: turn on a hint when there is a new version of Sandpit. This is
    off by default, because it asks GitHub one time each day.
  - test: start a small sandbox, and remove it.

At the end, setup shows the next command. You can run setup again at any
time: it shows what is good already, and asks only about the rest. Ctrl-C
stops setup, and the finished steps stay.

Setup runs a command with sudo only after it shows the full command and you
answer yes. Do not run setup itself with sudo.

In a script, use one of these flags:

  - --yes: take the default answer of each question. This selects the agent
    that fits this computer, and can download its template (about 450 MB).
    Setup does not run a command with sudo.
  - --no-input: ask nothing, and change only what a flag selects. Setup
    installs and starts the service, and keeps the preset. Setup also works
    like this when it has no terminal.

With --fix, setup also runs the commands that correct the host and does not
ask. They use sudo, which must then need no password.

The exit codes are:

  - 0: each step is good, is skipped, or waits for you ("todo").
  - 1: a step failed, or this computer cannot run a sandbox.
  - 125: a flag is wrong, or setup cannot start.
  - 130: you pressed Ctrl-C.`,
		Example: `  sandpit setup
  sandpit setup --yes
  sandpit setup --no-input --agent claude --preset balanced
  sandpit setup --no-input --fix --linger --import --agent codex
  sandpit setup --skip completion,test`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if o.yes && a.noInput {
				return usagef(cmd, "use --yes or --no-input, not both")
			}
			if err := checkSetupOpts(cmd, o); err != nil {
				return err
			}
			if a.probes.goos != "windows" && a.probes.uid() == 0 && a.d.Getenv("SUDO_USER") != "" {
				return &sandpitError{msg: "do not run setup with sudo: the daemon, the secrets and the settings are for your own user",
					hint: "Run: sandpit setup. It asks before each command that needs sudo."}
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			if err := a.localDaemon(cmd, c); err != nil {
				return err
			}
			s := &setupRun{a: a, c: c, o: o, root: cmd.Root(), ask: a.canAsk() && !o.yes, handled: map[string]bool{}, logins: map[string]string{}}
			return s.command(cmd)
		},
	}
	f := cmd.Flags()
	f.BoolVarP(&o.yes, "yes", "y", false, "take the default answer of each question")
	f.BoolVar(&o.fix, "fix", false, "run the commands that correct this computer, also with sudo, and do not ask")
	f.StringVar(&o.agent, "agent", "", "the agent to prepare, for example claude, or none")
	f.StringVar(&o.preset, "preset", "", "the network preset: allow-all, balanced or deny-all")
	f.BoolVar(&o.importAll, "import", false, "import each API key that setup finds, also the GitHub token")
	f.BoolVar(&o.linger, "linger", false, "keep the daemon and the sandboxes running after you log out (Linux with systemd)")
	f.BoolVar(&o.completion, "completion", false, "turn on the completion of the commands in your shell")
	f.BoolVar(&o.updates, "check-updates", false, "ask GitHub for a new version one time each day, and show a hint (updates.check)")
	f.StringSliceVar(&o.skip, "skip", nil, "steps to skip: "+strings.Join(setupSteps, ", "))
	return cmd
}

func checkSetupOpts(cmd *cobra.Command, o setupOpts) error {
	if o.preset != "" && !api.Preset(o.preset).Valid() {
		return usagef(cmd, "unknown preset %q: use allow-all, balanced or deny-all", o.preset)
	}
	if o.agent != "" && o.agent != noAgent {
		var names []string
		for _, ag := range setupAgents() {
			names = append(names, ag.Name)
		}
		if !slices.Contains(names, o.agent) {
			return usagef(cmd, "unknown agent %q: use %s or %s", o.agent, strings.Join(names, ", "), noAgent)
		}
	}
	for _, n := range o.skip {
		if !slices.Contains(setupSteps, n) {
			return usagef(cmd, "unknown step %q in --skip: use %s", n, strings.Join(setupSteps, ", "))
		}
	}
	return nil
}

// command runs the steps, and prints the result.
func (s *setupRun) command(cmd *cobra.Command) error {
	a := s.a
	ctx, stop := a.signalContext(cmd.Context())
	defer stop()

	// The commands that setup joins print their results to stdout. In
	// setup, they are only status lines.
	out, jsonOut := a.out, a.jsonOut()
	a.out, a.format = a.errOut, "table"
	defer func() { a.out = out }()
	if s.ask {
		fmt.Fprintln(a.errOut, "This prepares Sandpit on this computer. To take the default answer of a question, press Enter.")
		fmt.Fprintln(a.errOut, "To stop, press Ctrl-C. To go on later, run sandpit setup again.")
	} else if !s.o.yes && !a.noInput {
		a.infof("Setup has no terminal, so it asks nothing. To take the default answers, use --yes.")
	}
	end := s.run(ctx)
	a.out = out
	if jsonOut {
		a.format = "json"
	}
	return s.finish(ctx, end)
}

// run runs the steps. It returns an error when setup ends before the last
// step.
func (s *setupRun) run(ctx context.Context) error {
	for _, st := range []struct {
		name string
		run  func(context.Context) error
	}{
		{stepSettings, s.settingsOK},
		{stepHost, s.host},
		{stepService, s.service},
		{stepProxy, s.proxy},
		{stepSandboxes, s.sandboxes},
		{stepLinger, s.lingering},
		{stepPreset, s.preset},
		{stepCredentials, s.credentials},
		{stepAgent, s.selectAgent},
		{stepTemplate, s.prepareTemplate},
		{stepCompletion, s.completion},
		{stepUpdates, s.updates},
		{stepTest, s.test},
	} {
		if err := ctx.Err(); err != nil {
			return err
		}
		if s.skipped(st.name) && st.name != stepService {
			continue
		}
		err := st.run(ctx)
		if err == nil {
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		_, msg, hint := classify(err)
		s.say(stepFail, st.name, msg, hint)
		var end *setupEnd
		if errors.As(err, &end) {
			return err
		}
	}
	return nil
}

func (s *setupRun) skipped(step string) bool { return slices.Contains(s.o.skip, step) }

// say records the result of a step, and prints it. The hint shows at the
// end of setup, when the user can act on it.
func (s *setupRun) say(status, name, msg, hint string) {
	st := setupStep{Name: name, Status: status, Message: clean(oneLine(msg)), Hint: clean(oneLine(hint))}
	s.steps = append(s.steps, st)
	if !s.a.quiet || status == stepFail || status == stepTodo {
		fmt.Fprintf(s.a.errOut, "%-4s  %s: %s\n", st.Status, st.Name, st.Message)
	}
}

// choose asks a yes or no question. With --yes, the answer is def. When
// setup asks nothing, the answer is quiet.
func (s *setupRun) choose(ctx context.Context, question string, def, quiet bool) (bool, error) {
	switch {
	case s.ask:
		yes, err := s.a.askDefault(ctx, question, def)
		if err != nil {
			return false, &setupEnd{err}
		}
		return yes, nil
	case s.o.yes:
		return def, nil
	}
	return quiet, nil
}

func (s *setupRun) selectOne(ctx context.Context, title string, opts []option, def int) (int, error) {
	i, err := s.a.askOption(ctx, title, opts, def)
	if err != nil {
		return 0, &setupEnd{err}
	}
	return i, nil
}

// finish prints the end of setup: what the user must do, and the next
// command. end is the error of run.
func (s *setupRun) finish(ctx context.Context, end error) error {
	a := s.a
	res := setupResult{Ready: s.works && end == nil, Steps: s.steps}
	if s.steps == nil {
		res.Steps = []setupStep{}
	}
	failed := 0
	for _, st := range s.steps {
		if st.Status == stepFail {
			failed++
			if st.Name == stepTest {
				res.Ready = false
			}
		}
	}
	res.Next = s.next(res.Ready)
	if a.jsonOut() {
		if err := a.printJSON(res); err != nil {
			return err
		}
	}
	if ctx.Err() != nil {
		fmt.Fprintln(a.errOut, "Setup stopped. To go on, run: "+a.program()+" setup")
		return &exitError{code: signalExit(os.Interrupt)}
	}
	if !a.jsonOut() {
		s.printTodo()
		switch {
		case !res.Ready && len(res.Next) > 0:
			fmt.Fprintln(a.errOut, "After you correct the problems, run:")
		case len(res.Next) > 1:
			fmt.Fprintln(a.errOut, "Next, run these commands"+s.where()+":")
		case len(res.Next) > 0:
			fmt.Fprintln(a.errOut, "Ready. To start, run this command"+s.where()+":")
		}
		for _, n := range res.Next {
			fmt.Fprintln(a.out, n)
		}
	}
	if failed > 0 {
		if a.jsonOut() {
			return &exitError{code: exitFailed}
		}
		return &stopError{code: exitFailed, msg: "setup is not complete: " + plural(failed, "step") + " failed"}
	}
	return nil
}

// printTodo lists the steps that wait for the user, and the steps that
// failed, each with its hint.
func (s *setupRun) printTodo() {
	first := true
	defer func() {
		// The hints have the short name. next has the path.
		if p := s.a.program(); !first && p != programName {
			fmt.Fprintf(s.a.errOut, "Your shell does not find this sandpit in PATH. In the commands above, use: %s\n", clean(p))
		}
	}()
	for _, st := range s.steps {
		if st.Hint == "" || st.Status != stepTodo && st.Status != stepFail {
			continue
		}
		if first {
			fmt.Fprintln(s.a.errOut, "Still to do:")
			first = false
		}
		fmt.Fprintf(s.a.errOut, "  %s: %s\n", st.Name, st.Hint)
	}
}

// programName is the name of the CLI in the texts.
const programName = "sandpit"

// program returns the name of this program for a command that the user
// copies: sandpit, or its path when the shell finds no sandpit in PATH, or
// another one. That is so after an install into a new folder, until the user
// opens a new terminal.
func (a *app) program() string {
	exe, err := a.probes.executable()
	if err != nil || exe == "" || a.probes.goos == "windows" {
		return programName
	}
	if p, err := a.probes.lookPath(programName); err == nil && a.realPath(p) == a.realPath(exe) {
		return programName
	}
	return shellQuote([]string{exe})
}

// next returns the commands to run after setup.
func (s *setupRun) next(ready bool) []string {
	out := s.nextCommands(ready)
	p := s.a.program()
	for i, c := range out {
		if rest, ok := strings.CutPrefix(c, programName+" "); ok {
			out[i] = p + " " + rest
		}
	}
	return out
}

func (s *setupRun) nextCommands(ready bool) []string {
	if !ready {
		return []string{"sandpit setup"}
	}
	name := s.agent
	if name == "" {
		name = "shell"
	}
	var out []string
	if ag, ok := agents.Lookup(name); ok && s.set != nil && !s.hasCredential(ag) {
		if svc := s.credentialCommand(ag); svc != "" {
			out = append(out, svc)
		}
	}
	return append(out, "sandpit run "+name)
}

// where tells in which folder to run the next command.
func (s *setupRun) where() string {
	wd, err := s.a.d.Getwd()
	if err != nil {
		return " in the folder of your project"
	}
	for d := wd; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, filepath.FromSlash(fetchScript))); err == nil {
			// The user builds Sandpit here, and its source is not a project.
			return " in the folder of your project"
		}
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil && d != s.a.homeDir() {
			return " here"
		}
		if d == filepath.Dir(d) || d == s.a.homeDir() {
			return " in the folder of your project"
		}
	}
}

// upperFirst writes the first letter of an English text in upper case, but
// not the first letter of the name gVisor.
func upperFirst(s string) string {
	if s == "" || strings.HasPrefix(s, "gVisor") {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
