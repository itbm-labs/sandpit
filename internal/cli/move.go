package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/hostcreds"
	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// moveOpts are the options of sandpit move.
type moveOpts struct {
	name, workspace, backend string
	dropMounts, keep         bool
	allowSensitive           bool
	start, noStart, force    bool
}

// moveBytesEvery is the shortest time between two lines about the bytes
// that a move copied.
const moveBytesEvery = 5 * time.Second

func (a *app) moveCmd() *cobra.Command {
	var o moveOpts
	cmd := &cobra.Command{
		Use:   "move NAME HOST [--name NEW] [--workspace PATH] [--drop-mounts] [--backend B] [--keep] [--start|--no-start] [--force]",
		Short: "Move a sandbox to another host",
		Long: `Move copies the sandbox NAME from the daemon of the CLI to the daemon of
HOST. Then it removes the sandbox on the source. The source is the daemon
of --host, SANDPIT_HOST or sandpit host use. HOST is the name of a saved
host (see sandpit host ls), the URL of a saved host, or local for the
daemon on this computer. Move needs the admin scope on both daemons.

Move first asks the target if it can take the sandbox. When the target
finds a problem, move stops and changes nothing. Then move stops the
sandbox, copies it to the target and removes it on the source. When the
copy fails, move starts the sandbox on the source again. The sandbox on
the target starts when it ran on the source. --start and --no-start
change this. With --keep, the sandbox stays on the source, stopped.

These parts move: the disk of the sandbox, the template when the target
does not have it, the labels, the network rules of the sandbox and the
published ports. The sandbox gets a new ID. A sandbox in clone mode
becomes mountless, and keeps the history of the clone.

The folders of the host do not move. A sandbox in direct or review mode
uses the same workspace path on the target, or --workspace PATH. The folder
must exist on the target. Copy it first, for example with git push or
rsync. The extra mounts must also exist on the target. --drop-mounts
leaves them out.

Secret values and OAuth logins never move. The target uses its own
secrets for the services and the custom secrets of the sandbox. Set them
on the target host. A sandbox can have secrets in its own scope. Move
removes these secrets with the sandbox on the source, so move shows their
names and asks first.

The checkpoints of the sandbox do not move. Move removes them with the
sandbox on the source, so move asks first when you made some of them. To
keep them, use --keep.

--force does not ask. With --no-input, move stops and shows the command
with --force.

The CLI connects to HOST with the saved credentials of the host.
SANDPIT_TOKEN, SANDPIT_TLS_BUNDLE and SANDPIT_HEADERS are only for the
source daemon.`,
		Example: `  sandpit move claude-my-app build
  sandpit --host build move claude-my-app local
  sandpit move claude-my-app build --workspace /home/me/src/my-app
  sandpit move claude-my-app build --keep --no-start`,
		Args:              exactArgs(2, "a sandbox NAME and a target HOST"),
		ValidArgsFunction: a.completeFirstSandbox,
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.moveSandbox(cmd, args[0], args[1], o)
		},
	}
	fs := cmd.Flags()
	fs.StringVar(&o.name, "name", "", "name of the sandbox on the target (default: the same name)")
	fs.StringVar(&o.workspace, "workspace", "", "workspace on the target host for direct and review mode: an absolute path of a folder that exists there (default: the same path)")
	fs.BoolVar(&o.dropMounts, "drop-mounts", false, "leave out the extra mounts of the sandbox")
	fs.BoolVar(&o.allowSensitive, "allow-sensitive-folders", false, "accept a workspace or a mount on the target that is the home folder of the user, that holds it, or that has keys or logins")
	fs.StringVar(&o.backend, "backend", "", "backend of the sandbox on the target (default: the backend of the sandbox)")
	fs.BoolVar(&o.keep, "keep", false, "keep the sandbox on the source, stopped")
	fs.BoolVar(&o.start, "start", false, "start the sandbox on the target (default: when it ran on the source)")
	fs.BoolVar(&o.noStart, "no-start", false, "do not start the sandbox on the target")
	fs.BoolVar(&o.force, "force", false, "do not ask before move removes the secrets and the checkpoints of the sandbox on the source")
	return cmd
}

// moveSandbox runs sandpit move.
func (a *app) moveSandbox(cmd *cobra.Command, name, host string, o moveOpts) error {
	if strings.TrimSpace(name) == "" || strings.TrimSpace(host) == "" {
		return usagef(cmd, "move takes a sandbox NAME and a target HOST, and neither can be empty")
	}
	if o.start && o.noStart {
		return usagef(cmd, "give --start or --no-start, not both")
	}
	if o.name != "" {
		if err := checkNewName(cmd, o.name); err != nil {
			return err
		}
	}
	src, err := a.client()
	if err != nil {
		return err
	}
	dst, err := a.moveTarget(host)
	if err != nil {
		return err
	}
	mo := client.MoveOptions{Name: o.name, DropMounts: o.dropMounts, Backend: o.backend, Keep: o.keep, Force: o.force, AllowSensitive: o.allowSensitive}
	if o.workspace != "" {
		if dst.Remote() {
			mo.Workspace, err = serverPath(cmd, "--workspace", o.workspace)
		} else {
			mo.Workspace, err = a.absPath(o.workspace)
		}
		if err != nil {
			return err
		}
	}
	switch {
	case o.start:
		mo.Start = ptr(true)
	case o.noStart:
		mo.Start = ptr(false)
	}

	// Each move gets its own signal context. The question below is not in
	// one, so that Ctrl-C stops the command at the question.
	move := func(mo client.MoveOptions) (*client.MoveResult, error) {
		ctx, cancel := a.signalContext(cmd.Context())
		defer cancel()
		p := &moveProgress{a: a}
		mo.Progress = p.report
		return client.Move(ctx, src, dst, name, mo)
	}
	a.infof("Moving sandbox %s to %s...", clean(name), clean(host))
	res, err := move(mo)
	if stay := stayText(err); stay != "" {
		for _, line := range strings.Split(err.Error(), "\n") { // one for each error
			a.warnf("%s", oneLine(line))
		}
		retry := a.moveCommand(name, host, o) + " --force"
		if err := a.confirm("These "+stay+" stay here and are removed with the sandbox. Move anyway?", retry); err != nil {
			return err
		}
		mo.Force = true
		res, err = move(mo)
	}
	if err != nil {
		return a.moveError(err, name, host)
	}
	return a.printMoved(res, host)
}

// stayText names what stops a move because it stays on the source, or "" for
// another error.
func stayText(err error) string {
	secrets, cps := errors.Is(err, client.ErrSecretsStay), errors.Is(err, client.ErrCheckpointsStay)
	switch {
	case secrets && cps:
		return "secrets and checkpoints"
	case secrets:
		return "secrets"
	case cps:
		return "checkpoints"
	}
	return ""
}

// moveTarget makes the client of the target HOST of a move: a saved host
// (its name or its URL), another daemon address, or local. The client
// gets the saved credentials of the host and SANDPIT_SSH_COMMAND. It
// never gets SANDPIT_TOKEN, SANDPIT_TLS_BUNDLE or SANDPIT_HEADERS: they are
// for the source daemon, and another server must not get them.
func (a *app) moveTarget(v string) (*client.Client, error) {
	v = strings.TrimSpace(v)
	var t target
	switch {
	case v == hostcreds.Local:
	case isHostName(v):
		hs, err := a.hostStore()
		if err != nil {
			return nil, err
		}
		h, err := hs.Get(v)
		if errors.Is(err, hostcreds.ErrNotFound) {
			return nil, &sandpitError{
				msg:  fmt.Sprintf("no saved host has the name %q", v),
				hint: "List the saved hosts with: sandpit host ls. Save a host with: sandpit host add NAME URL",
			}
		}
		if err != nil {
			return nil, hostsFileError(err)
		}
		t = target{host: h.URL, name: h.Name}
		if t.opts, err = a.credentialOptions(hs, h); err != nil {
			return nil, err
		}
	default:
		t.host = v
		if client.IsRemoteHost(v) {
			hs, err := a.hostStore()
			if err != nil {
				return nil, err
			}
			h, ok, err := hs.Find(v)
			if err != nil {
				return nil, hostsFileError(err)
			}
			if ok {
				t.name = h.Name
				if t.opts, err = a.credentialOptions(hs, h); err != nil {
					return nil, err
				}
			}
		}
	}
	if client.IsRemoteHost(t.host) {
		if ssh := a.d.Getenv(client.EnvSSHCommand); ssh != "" {
			t.opts = append(t.opts, client.WithSSHCommand(ssh))
		}
	}
	var c *client.Client
	var err error
	if len(t.opts) == 0 {
		c, err = a.d.NewClient(t.host)
	} else {
		c, err = a.d.NewClientOptions(t.host, t.opts...)
	}
	if err != nil {
		hint := remoteHostHint(t.host)
		if client.IsRemoteHost(t.host) {
			hint = "Save the target host with its credentials first: sandpit host add NAME URL. Then give NAME as HOST."
		}
		return nil, &sandpitError{msg: "target host " + v + ": " + err.Error(), hint: hint}
	}
	return c, nil
}

// moveCommand returns the command line of the move, for a hint.
func (a *app) moveCommand(name, host string, o moveOpts) string {
	parts := []string{"sandpit"}
	if a.host != "" {
		parts = append(parts, "--host", shellquote.Word(a.host))
	}
	parts = append(parts, "move", shellquote.Word(name), shellquote.Word(host))
	for _, f := range []struct{ flag, val string }{{"--name", o.name}, {"--workspace", o.workspace}, {"--backend", o.backend}} {
		if f.val != "" {
			parts = append(parts, f.flag, shellquote.Word(f.val))
		}
	}
	for _, f := range []struct {
		flag string
		on   bool
	}{{"--drop-mounts", o.dropMounts}, {"--allow-sensitive-folders", o.allowSensitive}, {"--keep", o.keep}, {"--start", o.start}, {"--no-start", o.noStart}} {
		if f.on {
			parts = append(parts, f.flag)
		}
	}
	return strings.Join(parts, " ")
}

// moveError gives the errors of a move their hints. A problem of the
// check comes with its own hint, one line for each problem.
func (a *app) moveError(err error, name, host string) error {
	var ce *client.MoveCheckError
	switch {
	case errors.As(err, &ce):
		for _, p := range ce.Problems {
			fmt.Fprintf(a.errOut, "Problem: %s (%s)\n", oneLine(p.Message), oneLine(p.Code))
			if h := str(p.Hint); h != "" {
				fmt.Fprintf(a.errOut, "  Hint: %s\n", oneLine(h))
			}
		}
		return &cmdError{
			msg:  fmt.Sprintf("host %s cannot take sandbox %s, so nothing moved", clean(host), clean(ce.Sandbox)),
			hint: "Correct the problems above, then run the move again.",
		}
	case errors.Is(err, client.ErrSameDaemon):
		return &cmdError{
			msg:  fmt.Sprintf("sandbox %s is on the daemon of %s already", clean(name), clean(host)),
			hint: "Give another HOST. List the saved hosts with: sandpit host ls",
		}
	case errors.Is(err, context.Canceled):
		hint := "When the move stopped the sandbox, it started it again on the source. See the sandbox with: " + a.sourceCommand("ps", "")
		if notRestarted(err) {
			hint = "The sandbox did not start again on the source. Start it with: " + a.sourceCommand("start", name)
		}
		return &stopError{code: exitInterrupted, msg: "the move was cancelled", hint: hint}
	case notRestarted(err):
		return &sandpitError{msg: err.Error(), hint: "Start the sandbox on the source with: " + a.sourceCommand("start", name)}
	}
	return err
}

// notRestarted tells if client.Move stopped the source sandbox and could not
// start it again.
func notRestarted(err error) bool {
	return strings.Contains(err.Error(), "did not start again on the source daemon")
}

// sourceCommand returns a command line for the source daemon of a move, for
// a hint. The words are quoted for a shell.
func (a *app) sourceCommand(command, name string) string {
	parts := []string{"sandpit"}
	if a.host != "" {
		parts = append(parts, "--host", shellquote.Word(a.host))
	}
	parts = append(parts, command)
	if name != "" {
		parts = append(parts, shellquote.Word(name))
	}
	return strings.Join(parts, " ")
}

// moveWarnings returns the warnings of a move. A warning about the source
// sandbox gets the command that corrects it.
func (a *app) moveWarnings(res *client.MoveResult) []string {
	out := make([]string, 0, len(res.WarningDetails))
	for _, w := range res.WarningDetails {
		text := w.Message
		switch w.Kind {
		case client.MoveWarningSourceStopped:
			text += " Start it with: " + a.sourceCommand("start", w.Sandbox)
		case client.MoveWarningSourceStays:
			text += " Remove it there with: " + a.sourceCommand("rm", w.Sandbox)
		}
		out = append(out, text)
	}
	return out
}

// movedJSON is the JSON output of sandpit move.
type movedJSON struct {
	Sandbox       api.Sandbox `json:"sandbox"`
	Target        string      `json:"target"`
	Warnings      []string    `json:"warnings"`
	SourceRemoved bool        `json:"source_removed"`
}

// printMoved shows the result of a move.
func (a *app) printMoved(res *client.MoveResult, host string) error {
	warnings := a.moveWarnings(res)
	if a.jsonOut() {
		return a.printJSON(movedJSON{Sandbox: res.Sandbox, Target: host, Warnings: warnings, SourceRemoved: res.SourceRemoved})
	}
	for _, w := range warnings {
		a.warnf("%s", oneLine(w))
	}
	if a.quiet {
		_, err := fmt.Fprintln(a.out, clean(res.Sandbox.Name))
		return err
	}
	_, err := fmt.Fprintf(a.out, "Sandbox %s moved to %s (%s).\n", clean(res.Sandbox.Name), clean(host), clean(string(res.Sandbox.State)))
	return err
}

// moveProgress shows the steps of a move on stderr.
type moveProgress struct {
	a      *app
	step   client.MoveStep
	bytes  int64
	shown  time.Time
	detail string
}

func (p *moveProgress) report(m client.MoveProgress) {
	first := m.Step != p.step
	if first && p.step == client.MoveStepCopy && p.bytes > 0 {
		p.a.infof("Copied %s.", humanSize(p.bytes))
	}
	p.step = m.Step
	switch m.Step {
	case client.MoveStepCheck:
		if first {
			p.a.infof("Checking the sandbox on the target...")
		}
	case client.MoveStepStop:
		if first {
			p.a.infof("Stopping the sandbox on the source...")
		}
	case client.MoveStepCopy:
		if first {
			p.a.infof("Copying the sandbox to the target...")
			p.shown = time.Now()
		}
		p.bytes = m.Bytes
		if m.Bytes > 0 && time.Since(p.shown) >= moveBytesEvery {
			p.shown = time.Now()
			p.a.infof("Copied %s...", humanSize(m.Bytes))
		}
	case client.MoveStepImport:
		if first {
			p.a.infof("The target makes the sandbox...")
		}
		if d := oneLine(m.Detail); d != "" && d != p.detail {
			p.detail = d
			p.a.infof("import: %s", d)
		}
	case client.MoveStepRemove:
		if first {
			p.a.infof("Removing the sandbox on the source...")
		}
	case client.MoveStepRestore:
		if first {
			p.a.infof("The move failed. Starting the sandbox on the source again...")
		}
	}
}
