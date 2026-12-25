package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/envfile"
	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/internal/workspace"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The env commands are thin: the package envfile reads the file, makes the
// plan and changes the sandboxes. This file asks the questions in the
// terminal, shows the plan and the progress, and keeps the trust store.

// envUpFlags are the flags of "sandpit env up".
type envUpFlags struct {
	envFileFlags
	yes      bool
	dryRun   bool
	recreate bool
	// setup runs the setup lines again.
	setup bool
	// allowSensitive accepts the home folder and the folders with keys.
	allowSensitive bool
}

// envDownFlags are the flags of "sandpit env down".
type envDownFlags struct {
	envFileFlags
	rm  bool
	yes bool
}

func (a *app) envCmd() *cobra.Command {
	cmd := groupCmd("env", "Start and stop the sandboxes of a sandpit.yaml file")
	cmd.Long = `An environment file (sandpit.yaml) lists the sandboxes of a project: the
agent, the workspace, the template, the network rules, the ports, the
secrets, the MCP servers and the setup lines of each sandbox. Put the file
in the folder of the project. Then "sandpit env up" makes and starts the
sandboxes, and "sandpit env down" stops them.

Each person can put their own changes in sandpit.local.yaml in the same
folder. Do not commit that file. The commands merge it into sandpit.yaml.
With --no-local, they ignore it.

The file cannot run a command on the host and cannot hold a secret value.
See docs/environment-files.md for the keys of the file.

On a remote host (--host), the env commands stop with an error: the file
and its folders are on this computer. Run them on the server.`
	cmd.AddCommand(a.envUpCmd(), a.envDownCmd(), a.envExecCmd(), a.envLogsCmd(), a.envSchemaCmd())
	return cmd
}

func (a *app) envUpCmd() *cobra.Command {
	var o envUpFlags
	cmd := &cobra.Command{
		Use:   "up [KEY...] [-f FILE] [--arg NAME=VALUE] [--yes] [--dry-run] [--recreate] [--setup]",
		Short: "Create and start the sandboxes of sandpit.yaml",
		Long: `Up makes the sandboxes of an environment file as the file tells, and starts
them. Each entry of the file is one sandbox. With KEYs, up works only on
these entries.

Up looks for sandpit.yaml in the current folder, then in each parent
folder. The search stops after the first folder that has .git, or at your
home folder. Give another file with -f FILE.

A file sandpit.local.yaml next to sandpit.yaml holds your own values, for
example other host ports. Up and down merge it with sandpit.yaml. Do not
add this file to version control.

An agent in a sandbox can change the file. So up shows the plan and asks
before it applies a file that is new, or that changed after you accepted
it. A line of the plan that starts with ! widens what a sandbox can do.
Examine these lines. With --yes, up accepts the plan and does not ask.
When up cannot ask (with --no-input, or when stdin is not a terminal) and
you did not give --yes, up stops and changes nothing. With --dry-run, up
shows the plan and changes nothing.

For a sandbox that does not exist, up creates it, defines its custom
secrets, adds its network rules, publishes its ports, defines its MCP
servers and starts it. Then up runs the setup lines of the entry one time,
and starts the agent. For a sandbox that exists, up changes its network
rules, ports, custom secrets and MCP servers as the file tells, starts it
and starts the agent.

When a setup line fails, the sandbox stays. Correct the line and run up
again: up continues with that line. Setup lines that ran do not run again,
also when they change. With --setup, up runs all setup lines again.

The args key of the file declares arguments. Give their values with
--arg NAME=VALUE.

Up defines the MCP servers of the file (the mcp key) in the scope of each
sandbox. The daemon does not approve them. Up shows a warning for each MCP
server that waits for an approval. Check the server and approve it with
"sandpit mcp approve NAME --sandbox SANDBOX". A server keeps its approval
until the file changes it. Up does not change an MCP server of the sandbox
that you added yourself.

Up asks for the value of each custom secret that has no value, with no
echo. The file never holds a secret value, and up never shows one.

A create-time field of the file that is not the same in the sandbox, for
example the template, is drift. Up shows a warning for drift. With
--recreate, up asks, removes each sandbox with drift and creates it again.
Its disk and the changes in it are lost.

The output has one row for each entry: KEY, NAME, STATE and ACTION.`,
		Example: `  sandpit env up
  sandpit env up --dry-run
  sandpit env up web -f ~/src/app/sandpit.yaml
  sandpit env up --yes --format json
  sandpit env up --arg node=24
  sandpit env up --recreate`,
		RunE: func(cmd *cobra.Command, args []string) error { return a.envUp(cmd, args, o) },
	}
	fs := cmd.Flags()
	fs.BoolVar(&o.allowSensitive, "allow-sensitive-folders", false, "accept a workspace or a mount that is your home folder, that holds it, or that has keys or logins, for example ~/.ssh; a folder that holds a Sandpit folder is never accepted")
	o.add(cmd, true)
	fs.BoolVar(&o.yes, "yes", false, "accept the plan and answer yes to each question; up still asks for secret values")
	fs.BoolVar(&o.dryRun, "dry-run", false, "show the plan and change nothing")
	fs.BoolVar(&o.recreate, "recreate", false, "remove each sandbox with drift and create it again, after a question")
	fs.BoolVar(&o.setup, "setup", false, "run the setup lines again in the sandboxes that exist")
	return cmd
}

func (a *app) envDownCmd() *cobra.Command {
	var o envDownFlags
	cmd := &cobra.Command{
		Use:   "down [KEY...] [-f FILE] [--rm] [--yes]",
		Short: "Stop the sandboxes of sandpit.yaml",
		Long: `Down stops the sandboxes of an environment file. With KEYs, down works only
on these entries. Down finds the file as up does.

Down finds each sandbox by the labels that up gave it, else by the name
of the entry. A sandbox that does not exist is not an error.

With --rm, down removes the sandboxes and their disks, after one question
for all of them. The changes in the sandboxes are lost. The daemon also
removes the network rules, the secrets and the MCP servers of each
sandbox. With --yes, down asks no question. A stop keeps the MCP servers
and their approval.

The output has one row for each entry: KEY, NAME, STATE and ACTION.`,
		Example: `  sandpit env down
  sandpit env down web
  sandpit env down --rm`,
		RunE: func(cmd *cobra.Command, args []string) error { return a.envDown(cmd, args, o) },
	}
	fs := cmd.Flags()
	o.add(cmd, true)
	fs.BoolVar(&o.rm, "rm", false, "remove the sandboxes and their disks, after a question")
	fs.BoolVar(&o.yes, "yes", false, "do not ask before a removal")
	return cmd
}

// refuseRemoteEnv refuses env up and env down for a remote host. The
// environment file and the workspaces that it names are on this computer,
// and the daemon would read the paths on the server.
func (a *app) refuseRemoteEnv(cmd *cobra.Command) error {
	if a.remote() {
		return usagef(cmd, "environment files are on this computer; run sandpit env %s on the server", cmd.Name())
	}
	return nil
}

// envUp runs "sandpit env up".
func (a *app) envUp(cmd *cobra.Command, keys []string, o envUpFlags) error {
	if err := a.refuseRemoteEnv(cmd); err != nil {
		return err
	}
	f, err := a.loadEnvFile(cmd, &o.envFileFlags, keys)
	if err != nil {
		return err
	}
	c, err := a.client()
	if err != nil {
		return err
	}
	ctx, cancel := a.signalContext(cmd.Context())
	defer cancel()
	if !o.dryRun {
		unlock, err := a.lockEnv(ctx, f)
		if err != nil {
			return err
		}
		defer unlock()
	}
	a.warnTrackedLocal(ctx, f)
	plan, err := envfile.NewPlan(ctx, c, f, keys)
	if err != nil {
		return envError(err)
	}
	if o.setup {
		plan.RerunSetup()
	}
	for _, it := range plan.Items {
		if err := a.checkBaseTemplate(ctx, c, str(it.Request.Template)); err != nil {
			return err
		}
	}
	store, err := a.envTrustStore()
	if err != nil {
		return err
	}
	state, terr := store.Check(f.Path, plan.Digest)
	trust := state.String()
	if terr != nil {
		trust = "unknown"
	}
	if o.dryRun {
		if terr != nil {
			a.warnf("cannot read the trust store: %s", oneLine(terr.Error()))
		}
		if a.jsonOut() {
			return a.printJSON(envPlanJSONOf(plan, trust, o.recreate))
		}
		return a.printEnvPlan(a.out, plan, trust, o.recreate)
	}
	if terr != nil {
		return &sandpitError{
			msg:  "cannot read the trust store, so env up trusts no file: " + terr.Error(),
			hint: "Correct or remove " + store.Path() + ". Then accept each environment file again.",
		}
	}
	if state != envfile.TrustTrusted {
		if !o.yes || !a.quiet {
			if err := a.printEnvPlan(a.errOut, plan, trust, o.recreate); err != nil {
				return err
			}
		}
		if !o.yes {
			if !a.canAsk() {
				return &sandpitError{
					msg:  fmt.Sprintf("env up must ask before it applies the environment file %s: %s", f.Path, trustText(trust)),
					hint: "Examine the plan above. Then run: " + envCommand("up", f, o.file != "", keys, o.hint("--yes"), o.recreate),
				}
			}
			ok, err := a.askYesNo(ctx, "Apply this plan, and trust this version of the file?")
			if err != nil {
				return err
			}
			if !ok {
				return errDeclined
			}
		}
		if err := store.Trust(f.Path, plan.Digest); err != nil {
			return &sandpitError{msg: "cannot write the trust store: " + err.Error()}
		}
	}
	// Before the first change, so that a refused folder changes nothing.
	for _, it := range plan.Creates(o.recreate) {
		if o.allowSensitive {
			it.Request.AllowSensitiveFolders = ptr(true)
		}
		if err := a.allowSensitive(ctx, c, &it.Request); err != nil {
			return err
		}
	}
	if err := a.buildEnvKits(cmd, plan, o.recreate); err != nil {
		return err
	}
	if err := a.buildEnvImages(ctx, cmd, c, plan, o.recreate); err != nil {
		return err
	}
	out := &envOutput{a: a}
	res, err := envfile.Apply(ctx, c, plan, envfile.ApplyOptions{
		RunCreate: func(ctx context.Context, key string, req *api.SandboxCreate, send func() (*api.Operation, error)) (*api.Operation, error) {
			out.flush()
			return a.runEnvCreate(ctx, c, key, req, send)
		},
		Prompter: a.envPrompter(),
		Output:   out,
		Recreate: o.recreate,
		Yes:      o.yes,
		CreateError: func(ctx context.Context, err error) error {
			return a.officialError(ctx, c, err)
		},
	})
	out.flush()
	if res != nil {
		if perr := a.printEnvResult(f, res); perr != nil && err == nil {
			err = perr
		}
	}
	if errors.Is(err, envfile.ErrNeedInput) {
		hint := "Run the command in a terminal, so that it can ask for the values of the custom secrets with no echo."
		if !o.yes && o.recreate {
			hint = "Run the command in a terminal, so that it can ask. Or add --yes to answer yes to the questions; --yes does not give secret values."
		}
		list := slices.Clone(joinedErrors(err))
		for i, e := range list {
			if errors.Is(e, envfile.ErrNeedInput) {
				list[i] = &sandpitError{msg: e.Error(), hint: hint}
			}
		}
		return errors.Join(list...)
	}
	return err
}

// runEnvCreate runs the create req of the entry key with send, and waits for
// its end. When the kits of the sandbox need an approval, it asks as sandpit
// create does (runKitOp). It returns the last operation, or nil when no
// create started.
func (a *app) runEnvCreate(ctx context.Context, c *client.Client, key string, req *api.SandboxCreate, send func() (*api.Operation, error)) (*api.Operation, error) {
	kits := a.requestKits(ctx, c, *req)
	run := func() (*api.Operation, bool, error) {
		op, err := send()
		if err != nil {
			return nil, false, err
		}
		var done *api.Operation
		asked := false
		if len(kits) > 0 {
			done, asked, err = a.waitKitOp(ctx, c, op.Id, key, str(req.Name))
		} else {
			done, err = a.waitOp(ctx, c, op.Id, key)
		}
		if done == nil {
			done = op
		}
		return done, asked, err
	}
	return a.runKitOp(ctx, c, kitOp{name: str(req.Name), agent: req.Agent, kits: kits, reject: &req.RejectCapabilities, run: run})
}

// buildEnvKits builds the kit folders and the Git kits of the creates of the
// plan, and puts the references of the new kits in the requests. It runs
// after the user trusted the file, because a build runs the code of the kit
// in a builder sandbox.
func (a *app) buildEnvKits(cmd *cobra.Command, plan *envfile.Plan, recreate bool) error {
	for _, it := range plan.Creates(recreate) {
		if it.Request.Kits == nil {
			continue
		}
		refs := *it.Request.Kits
		for i, k := range refs {
			if !needsKitBuild(k.Ref) {
				continue
			}
			built, err := a.folderKit(cmd, k)
			if err != nil {
				return err
			}
			refs[i] = built
		}
	}
	return nil
}

// envDown runs "sandpit env down".
func (a *app) envDown(cmd *cobra.Command, keys []string, o envDownFlags) error {
	if err := a.refuseRemoteEnv(cmd); err != nil {
		return err
	}
	o.lookup = true
	f, err := a.loadEnvFile(cmd, &o.envFileFlags, keys)
	if err != nil {
		return err
	}
	c, err := a.client()
	if err != nil {
		return err
	}
	ctx, cancel := a.signalContext(cmd.Context())
	defer cancel()
	out := &envOutput{a: a}
	res, err := envfile.Down(ctx, c, f, keys, envfile.DownOptions{Remove: o.rm, Yes: o.yes, Prompter: a.envPrompter(), Output: out})
	out.flush()
	switch {
	case errors.Is(err, envfile.ErrDeclined):
		return errDeclined
	case errors.Is(err, envfile.ErrNeedInput):
		return &sandpitError{msg: err.Error(), hint: "Run: " + envCommand("down", f, o.file != "", keys, o.hint("--rm --yes"), false)}
	}
	if res != nil {
		if perr := a.printEnvResult(f, res); perr != nil && err == nil {
			err = perr
		}
	}
	return err
}

// loadEnvFile finds and loads the environment file: o.file, else
// sandpit.yaml in the current folder or in a parent folder. It checks that
// the file has the entries keys.
func (a *app) loadEnvFile(cmd *cobra.Command, o *envFileFlags, keys []string) (*envfile.File, error) {
	opts, err := o.load(cmd)
	if err != nil {
		return nil, err
	}
	var path string
	if o.file != "" {
		p, err := a.absPath(o.file)
		if err != nil {
			return nil, err
		}
		path = p
	} else {
		wd, err := a.d.Getwd()
		if err != nil {
			return nil, err
		}
		home := a.d.Getenv("HOME")
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		p, err := envfile.Find(wd, home)
		if errors.Is(err, envfile.ErrNotFound) {
			give := "--file FILE"
			if f := cmd.Flags().ShorthandLookup("f"); f != nil && f.Name == "file" {
				give = "-f FILE"
			}
			return nil, &sandpitError{msg: err.Error(), hint: "Make the file with sandpit init in the folder of the project, or give the file with " + give + "."}
		}
		if err != nil {
			return nil, &sandpitError{msg: err.Error()}
		}
		path = p
	}
	f, err := envfile.LoadWith(path, opts)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, &sandpitError{msg: fmt.Sprintf("the environment file %s does not exist", path)}
	}
	if err != nil {
		return nil, &sandpitError{msg: err.Error(), hint: "Correct the file, and run the command again. See docs/environment-files.md."}
	}
	for _, k := range keys {
		if f.Lookup(k) == nil {
			return nil, usagef(cmd, "the file %s has no entry %q; the entries are %s", f.Path, k, strings.Join(f.Keys(), ", "))
		}
	}
	return f, nil
}

// warnTrackedLocal shows a warning when Git tracks the local file of f. The
// values of one person are not for the other persons of the project.
func (a *app) warnTrackedLocal(ctx context.Context, f *envfile.File) {
	if f.Local == "" {
		return
	}
	// With no git and with no work tree, there is nothing to tell.
	if tracked, err := workspace.IsTracked(ctx, f.Local); err == nil && tracked {
		a.warnf("Git tracks %s, a file for your own values. Run: git rm --cached %s. Then add %s to .gitignore.",
			clean(f.Local), shellquote.Word(f.Local), clean(filepath.Base(f.Local)))
	}
}

// envError returns an error of NewPlan. An error of the daemon keeps its
// exit code and hint. All other errors (for example a bad env variable in
// the file) are Sandpit errors.
func envError(err error) error {
	var (
		ae *client.Error
		un *client.UnreachableError
	)
	if errors.As(err, &ae) || errors.As(err, &un) || errors.Is(err, context.Canceled) {
		return err
	}
	return &sandpitError{msg: err.Error()}
}

// envTrustStore returns the trust store of the environment files.
func (a *app) envTrustStore() (*envfile.TrustStore, error) {
	p, err := a.d.Paths()
	if err != nil {
		return nil, &sandpitError{msg: err.Error()}
	}
	return envfile.NewTrustStore(p.EnvTrustFile()), nil
}

// envPrompter returns the Prompter of env up and env down, or nil when the
// CLI cannot ask. With no Prompter, a question gives an error that wraps
// envfile.ErrNeedInput and names what is needed.
func (a *app) envPrompter() envfile.Prompter {
	if !a.canAsk() {
		return nil
	}
	return envPrompter{a: a}
}

// envPrompter asks the questions of envfile in the terminal.
type envPrompter struct{ a *app }

// Confirm asks a yes or no question.
func (p envPrompter) Confirm(ctx context.Context, question string) (bool, error) {
	return p.a.askYesNo(ctx, question)
}

// Secret asks for a secret value with no echo. The value is not shown and
// does not go to the history of the shell.
func (p envPrompter) Secret(ctx context.Context, prompt string) (string, error) {
	b, err := p.a.readNoEcho(ctx, prompt+" (no echo): ")
	defer wipe(b)
	if err != nil {
		return "", err
	}
	if len(b) > maxSecret {
		return "", &cmdError{msg: fmt.Sprintf("the secret is longer than %d bytes", maxSecret)}
	}
	return string(bytes.TrimSpace(b)), nil
}

// readAnswer is readLine for a context of signalContext. The read runs in a
// goroutine, so that Ctrl-C stops the wait. The error is then the one of the
// context.
func (a *app) readAnswer(ctx context.Context) (string, error) {
	type result struct {
		ans string
		err error
	}
	ch := make(chan result, 1)
	go func() {
		ans, err := a.readLine()
		ch <- result{ans, err}
	}()
	select {
	case r := <-ch:
		return r.ans, r.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// askYesNo asks a yes or no question on stderr and reads the answer from
// stdin.
func (a *app) askYesNo(ctx context.Context, question string) (bool, error) {
	fmt.Fprintf(a.errOut, "%s [y/N] ", clean(question))
	ans, err := a.readAnswer(ctx)
	if err != nil {
		fmt.Fprintln(a.errOut)
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, &cmdError{msg: "no answer: " + err.Error()}
	}
	switch strings.ToLower(ans) {
	case "y", "yes":
		return true, nil
	}
	return false, nil
}

// readNoEcho asks for a value in the terminal with no echo. The read runs
// in a goroutine, so that Ctrl-C stops the wait.
func (a *app) readNoEcho(ctx context.Context, prompt string) ([]byte, error) {
	// MakeRaw turns off the echo before the prompt shows, so that no key
	// that the user types after the prompt shows on the screen. It keeps
	// the mode of the terminal. ReadPassword changes the mode while it
	// reads, and sets it back only when it returns. When Ctrl-C stops the
	// wait first, restore sets the mode back, so that the terminal shows
	// what the user types after the command.
	restore, err := a.term.MakeRaw()
	if err != nil {
		restore = nil
	}
	fmt.Fprint(a.errOut, clean(prompt))
	type result struct {
		b   []byte
		err error
	}
	ch := make(chan result, 1)
	go func() {
		b, err := a.term.ReadPassword()
		ch <- result{b, err}
	}()
	var r result
	select {
	case r = <-ch:
	case <-ctx.Done():
		r.err = ctx.Err()
	}
	if restore != nil {
		_ = restore()
	}
	fmt.Fprintln(a.errOut)
	if r.err != nil {
		wipe(r.b)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &cmdError{msg: "read the secret: " + r.err.Error()}
	}
	return r.b, nil
}

// readKey is readNoEcho for a command that does not handle Ctrl-C itself.
// Ctrl-C and SIGTERM give context.Canceled, and so the exit code of the
// signal, after the terminal has its echo again.
func (a *app) readKey(ctx context.Context, prompt string) ([]byte, error) {
	ctx, stop := a.signalContext(ctx)
	defer stop()
	return a.readNoEcho(ctx, prompt)
}

// envOutput shows the progress of env up and env down on stderr. The
// output of the setup lines comes from the guest, so it goes through
// termWriter.
type envOutput struct {
	a  *app
	mu sync.Mutex
	// open tells that the last setup output did not end with a new line.
	open    bool
	writers []*termWriter
}

// Progress shows what happens now for the entry key.
func (o *envOutput) Progress(key, msg string) {
	o.flush()
	o.a.infof("%s: %s", key, oneLine(msg))
}

// Warn shows a problem that does not stop the work.
func (o *envOutput) Warn(key, msg string) {
	o.flush()
	o.a.warnf("%s: %s", key, oneLine(msg))
}

// SetupOutput returns the writers for the output of the setup lines. Both
// go to stderr, so that stdout has only the result. With --quiet, the
// standard output of the setup lines is dropped.
func (o *envOutput) SetupOutput(string) (stdout, stderr io.Writer) {
	o.mu.Lock()
	defer o.mu.Unlock()
	errW := &termWriter{o: o}
	o.writers = append(o.writers, errW)
	if o.a.quiet {
		return nil, errW
	}
	outW := &termWriter{o: o}
	o.writers = append(o.writers, outW)
	return outW, errW
}

// flush writes the rest of each setup writer, and ends an open line of
// setup output.
func (o *envOutput) flush() {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []byte
	for _, w := range o.writers {
		if len(w.rest) > 0 {
			out, _ = appendEscaped(out, w.rest, true)
			w.rest = nil
			o.open = out[len(out)-1] != '\n'
		}
	}
	if o.open {
		out = append(out, '\n')
		o.open = false
	}
	if len(out) > 0 {
		_, _ = o.a.errOut.Write(out)
	}
}

// termWriter writes untrusted output, for example the output of a setup
// line from the guest, to stderr. It escapes the bytes as escapeTerminal
// does, and keeps tabs and new lines. It keeps an incomplete UTF-8
// sequence at the end of a write for the next write; envOutput.flush
// writes it.
type termWriter struct {
	o    *envOutput
	rest []byte
}

// Write implements io.Writer.
func (w *termWriter) Write(b []byte) (int, error) {
	w.o.mu.Lock()
	defer w.o.mu.Unlock()
	src := append(append([]byte(nil), w.rest...), b...)
	out, rest := appendEscaped(nil, src, false)
	w.rest = append([]byte(nil), rest...)
	if len(out) == 0 {
		return len(b), nil
	}
	w.o.open = out[len(out)-1] != '\n'
	if _, err := w.o.a.errOut.Write(out); err != nil {
		return 0, err
	}
	return len(b), nil
}

// trustText tells the trust state of a file in words.
func trustText(trust string) string {
	switch trust {
	case envfile.TrustNew.String():
		return "you did not accept this file before"
	case envfile.TrustChanged.String():
		return "the file changed after you accepted it"
	case envfile.TrustTrusted.String():
		return "you accepted this version of the file"
	}
	return "the trust store cannot be read"
}

// planAction returns the action of a plan item for the user. With
// --recreate, an item with drift is "recreate".
func planAction(it *envfile.Item, recreate bool) string {
	if recreate && it.Sandbox != nil && len(it.Drift) > 0 {
		return "recreate"
	}
	return string(it.Action())
}

// printEnvPlan writes the plan of a file for the user.
func (a *app) printEnvPlan(w io.Writer, p *envfile.Plan, trust string, recreate bool) error {
	var b strings.Builder
	fmt.Fprintf(&b, "Plan for %s (%s):\n", clean(p.File.Title()), trustText(trust))
	if args := p.File.ArgsText(); args != "" {
		fmt.Fprintf(&b, "Arguments: %s\n", oneLine(args))
	}
	marked := false
	for _, it := range p.Items {
		b.WriteString("\n")
		name := clean(it.Name())
		switch planAction(it, recreate) {
		case "recreate":
			fmt.Fprintf(&b, "%s: remove the sandbox %s and create it again, after a question\n", it.Key, name)
		case string(envfile.ActionCreate):
			if name == "" {
				fmt.Fprintf(&b, "%s: create a sandbox\n", it.Key)
			} else {
				fmt.Fprintf(&b, "%s: create the sandbox %s\n", it.Key, name)
			}
		case string(envfile.ActionUpdate):
			fmt.Fprintf(&b, "%s: change the sandbox %s\n", it.Key, name)
		case string(envfile.ActionStart):
			fmt.Fprintf(&b, "%s: start the sandbox %s\n", it.Key, name)
		default:
			fmt.Fprintf(&b, "%s: no change to the sandbox %s\n", it.Key, name)
		}
		show := func(list []envfile.Change) {
			for _, ch := range list {
				mark := "-"
				if ch.Sensitive {
					mark, marked = "!", true
				}
				fmt.Fprintf(&b, "  %s %s\n", mark, oneLine(ch.Text))
			}
		}
		show(it.Changes())
		if details := it.Details(); len(details) > 0 {
			if it.Sandbox != nil {
				b.WriteString("  The entry gives the sandbox these items:\n")
			}
			show(details)
		}
		for _, warn := range it.Warnings {
			fmt.Fprintf(&b, "  Warning: %s\n", oneLine(warn))
		}
	}
	if marked {
		b.WriteString("\nA line that starts with ! widens what a sandbox can do. Examine these lines.\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// envPlanJSON is the JSON form of a plan (env up --dry-run).
type envPlanJSON struct {
	// File is the absolute path of the environment file.
	File string `json:"file"`
	// LocalFile is the absolute path of the local file that is merged into
	// the file, or empty.
	LocalFile string `json:"local_file,omitempty"`
	// Trust is new, changed, trusted or unknown.
	Trust string `json:"trust"`
	// Digest is the digest that the trust store keeps for the file.
	Digest string            `json:"digest"`
	Items  []envPlanItemJSON `json:"items"`
}

// envPlanItemJSON is the JSON form of the plan of one entry.
type envPlanItemJSON struct {
	Key string `json:"key"`
	// Name is empty when the daemon selects the name at create.
	Name  string `json:"name,omitempty"`
	State string `json:"state,omitempty"`
	// Action is create, update, start, none or recreate.
	Action string `json:"action"`
	// FoundBy is labels, name or workspace.
	FoundBy   string          `json:"found_by,omitempty"`
	Changes   []envChangeJSON `json:"changes"`
	Drift     []envDriftJSON  `json:"drift,omitempty"`
	Sensitive []string        `json:"sensitive,omitempty"`
	// Settings are the other parts of the entry, for example the template
	// and the env variables.
	Settings       []envChangeJSON     `json:"settings,omitempty"`
	MissingSecrets []string            `json:"missing_secrets,omitempty"`
	Warnings       []string            `json:"warnings,omitempty"`
	Secrets        []envSecretPlanJSON `json:"secrets,omitempty"`
	MCP            []envMCPPlanJSON    `json:"mcp,omitempty"`
}

// envMCPPlanJSON is an MCP server definition that up changes.
type envMCPPlanJSON struct {
	Name string `json:"name"`
	// Action is define or remove.
	Action string `json:"action"`
	// Reason is new or changed, for the action define.
	Reason string `json:"reason,omitempty"`
}

// envChangeJSON is one line of the plan of an entry.
type envChangeJSON struct {
	Text      string `json:"text"`
	Sensitive bool   `json:"sensitive,omitempty"`
}

// envDriftJSON is a create-time field that is not the same in the sandbox.
type envDriftJSON struct {
	Field   string `json:"field"`
	File    string `json:"file"`
	Sandbox string `json:"sandbox"`
}

// envSecretPlanJSON is a custom secret that up defines. It has no value.
type envSecretPlanJSON struct {
	Name string `json:"name"`
	// Host is the first of Hosts.
	Host   string   `json:"host"`
	Hosts  []string `json:"hosts"`
	Reason string   `json:"reason"`
}

// envPlanJSONOf returns the JSON form of a plan.
func envPlanJSONOf(p *envfile.Plan, trust string, recreate bool) envPlanJSON {
	out := envPlanJSON{File: p.File.Path, LocalFile: p.File.Local, Trust: trust, Digest: p.Digest, Items: []envPlanItemJSON{}}
	for _, it := range p.Items {
		j := envPlanItemJSON{
			Key:            it.Key,
			Name:           it.Name(),
			Action:         planAction(it, recreate),
			FoundBy:        it.FoundBy,
			Changes:        []envChangeJSON{},
			Sensitive:      it.Sensitive,
			MissingSecrets: it.MissingSecrets,
			Warnings:       it.Warnings,
		}
		if it.Sandbox != nil {
			j.State = string(it.Sandbox.State)
		}
		for _, ch := range it.Settings {
			j.Settings = append(j.Settings, envChangeJSON{Text: ch.Text, Sensitive: ch.Sensitive})
		}
		for _, ch := range it.Changes() {
			j.Changes = append(j.Changes, envChangeJSON{Text: ch.Text, Sensitive: ch.Sensitive})
		}
		for _, d := range it.Drift {
			j.Drift = append(j.Drift, envDriftJSON{Field: d.Field, File: d.File, Sandbox: d.Sandbox})
		}
		for _, sc := range it.Secrets {
			sj := envSecretPlanJSON{Name: sc.Name, Hosts: sc.Hosts(), Reason: sc.Reason}
			if len(sj.Hosts) > 0 {
				sj.Host = sj.Hosts[0]
			}
			j.Secrets = append(j.Secrets, sj)
		}
		for _, name := range it.RemoveMCP {
			j.MCP = append(j.MCP, envMCPPlanJSON{Name: name, Action: "remove"})
		}
		for _, m := range it.AddMCP {
			j.MCP = append(j.MCP, envMCPPlanJSON{Name: m.Name, Action: "define", Reason: m.Reason})
		}
		out.Items = append(out.Items, j)
	}
	return out
}

// envResultJSON is the JSON form of the result of env up and env down.
type envResultJSON struct {
	File  string               `json:"file"`
	Items []envfile.ResultItem `json:"items"`
}

// printEnvResult writes the result of env up or env down: a table with the
// columns KEY, NAME, STATE and ACTION, the JSON form, or with --quiet the
// names of the sandboxes.
func (a *app) printEnvResult(f *envfile.File, res *envfile.Result) error {
	switch {
	case a.jsonOut():
		items := res.Items
		if items == nil {
			items = []envfile.ResultItem{}
		}
		return a.printJSON(envResultJSON{File: f.Path, Items: items})
	case a.quiet:
		for _, it := range res.Items {
			if it.Name != "" {
				if _, err := fmt.Fprintln(a.out, clean(it.Name)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	t := newTable(a.out, "KEY", "NAME", "STATE", "ACTION")
	for _, it := range res.Items {
		t.row(it.Key, it.Name, it.State, it.Action)
	}
	return t.flush()
}

// envCommand returns the command line of env up or env down with the
// extra flags, for a hint. It has -f FILE when the user gave a file.
func envCommand(verb string, f *envfile.File, withFile bool, keys []string, extra string, recreate bool) string {
	parts := []string{"sandpit", "env", verb}
	if extra != "" {
		parts = append(parts, extra)
	}
	if recreate {
		parts = append(parts, "--recreate")
	}
	if withFile {
		parts = append(parts, "-f", shellquote.Word(f.Path))
	}
	for _, k := range keys {
		parts = append(parts, shellquote.Word(k))
	}
	return strings.Join(parts, " ")
}
