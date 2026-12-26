package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/itbm-labs/sandpit/internal/diskspace"
	"github.com/itbm-labs/sandpit/internal/editor"
	"github.com/itbm-labs/sandpit/internal/hostcreds"
	"github.com/itbm-labs/sandpit/internal/ownership"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/termenv"
	"github.com/itbm-labs/sandpit/internal/version"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// Deps are the parts of the outside world that the CLI uses. Tests replace
// them. A nil field gets the real value.
type Deps struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	// Getenv reads an environment variable of the CLI process.
	Getenv func(string) string
	// LookupEnv is Getenv that also tells if the variable is set. Nil uses
	// Getenv, or os.LookupEnv when that is nil too.
	LookupEnv func(string) (string, bool)
	// Getwd returns the current folder.
	Getwd func() (string, error)
	// NewClient makes an API client for a host value ("" is the local
	// daemon).
	NewClient func(host string) (*client.Client, error)
	// Terminal is the terminal of stdin and stdout.
	Terminal Terminal
	// Notify and StopNotify subscribe to OS signals, as in os/signal.
	Notify     func(c chan<- os.Signal, sig ...os.Signal)
	StopNotify func(c chan<- os.Signal)
	// Ignored tells if the process ignores an OS signal, as in os/signal.
	Ignored func(sig os.Signal) bool
	// Paths returns the host folders of Sandpit.
	Paths func() (paths.Paths, error)
	// NewClientOptions makes an API client for a host value with options:
	// the token, the TLS bundle and the ssh program of a remote host, from
	// a saved host or from the SANDPIT_* variables. The CLI calls
	// NewClient when it has no options. Nil uses client.New.
	NewClientOptions func(host string, opts ...client.Option) (*client.Client, error)
	// HostSecrets opens the secret store of the credentials of the saved
	// remote hosts (sandpit host). Nil opens the OS keychain with the
	// service "sandpit-host", or the secret file next to the hosts file
	// (package hostcreds).
	HostSecrets func(p paths.Paths) (secrets.Store, error)
	// Executable returns the path of the sandpit program, for the
	// ProxyCommand of the SSH entries of sandpit editor. Nil:
	// os.Executable.
	Executable func() (string, error)
	// LookPath finds a program in PATH: the editors of sandpit editor and
	// the sandpit program. Nil: exec.LookPath.
	LookPath func(string) (string, error)
	// EditorRunner runs the editors of sandpit editor. Nil:
	// editor.ExecRunner, which runs the programs of this computer.
	EditorRunner editor.Runner
	// HTTPTransport is the transport of the downloads of the CLI. Nil:
	// http.DefaultTransport.
	HTTPTransport http.RoundTripper
	// GiveBack gives the files of subordinate IDs back to the user, for
	// sandpit fix-ownership. Nil runs sandpit-vmm (package ownership).
	GiveBack func(ctx context.Context, paths []string, o ownership.Options) (ownership.Report, error)
	// DiskFree returns the free disk space of the file system of a folder,
	// for the image archive of a build. Nil: diskspace.Free.
	DiskFree func(dir string) (int64, error)
}

// Terminal controls the terminal.
type Terminal interface {
	// StdinIsTerminal tells if stdin is a terminal.
	StdinIsTerminal() bool
	// StdoutIsTerminal tells if stdout is a terminal.
	StdoutIsTerminal() bool
	// MakeRaw puts stdin in raw mode and returns a function that restores
	// it.
	MakeRaw() (restore func() error, err error)
	// Size returns the size of the terminal.
	Size() (cols, rows int, err error)
	// ReadPassword reads a line from stdin with no echo.
	ReadPassword() ([]byte, error)
}

type app struct {
	d      Deps
	stdin  io.Reader
	out    io.Writer
	errOut io.Writer
	term   Terminal

	host    string
	format  string
	json    bool
	quiet   bool
	noInput bool

	c      *client.Client
	lines  *bufio.Reader
	probes *probes
	// hosts is the store of the saved remote hosts (hostStore).
	hosts *hostcreds.Store
	// sshConns, when it is not 0, is the largest number of ssh processes of c.
	// A command sets it before the first call of client.
	sshConns int
	// tgt is the daemon of c.
	tgt target
	// sysInfo is the answer of the daemon to the checks of doctor, or nil.
	sysInfo *api.SystemInfo
	// proxyHost is the host of the proxy that doctor names, or empty.
	proxyHost string
	// started is the time at which this command made or started the sandbox,
	// on the clock of the daemon. It is zero when the sandbox ran before
	// (see blockWatch).
	started time.Time
	// renewEvery is the time between two renewals of the lease on a builder
	// sandbox.
	renewEvery time.Duration
	// ctx is the context of a command that uses the daemon (needsDaemon),
	// else nil. With it, client prepares the local daemon (readyLocal).
	ctx context.Context
	// detachSeq are the keys that end an attach, or nil before the first
	// use (see detachKeys).
	detachSeq *[]byte
	// info is the answer of the daemon to daemonInfo, or nil before the
	// first call.
	info *api.SystemInfo
	// args are the arguments of the command line, with no program name.
	args []string
	// noCredential is the service whose missing credential ensureCredential
	// told, or "".
	noCredential string
	// plainStoreTold tells that plainStoreWarning printed its warning.
	plainStoreTold bool
	// sensitiveYes is the text of the sensitive folders that the user accepted
	// before the build of a kit folder, or "" (see checkBeforeKitBuild).
	sensitiveYes string
	// stopSignal is the signal that ended a context of signalContext, or
	// nil. It gives the exit code of a command that a signal stopped.
	stopSignal *atomic.Pointer[os.Signal]
}

// clientOptions returns the options of each client of the CLI. getenv reads
// the environment of the user, and term is the terminal.
func clientOptions(getenv func(string) string, term Terminal) []client.Option {
	env := termenv.FromEnv(getenv)
	if len(env) == 0 && !term.StdinIsTerminal() && !term.StdoutIsTerminal() {
		env = nil // A script tells nothing about a terminal.
	}
	return []client.Option{
		client.WithUserAgent("sandpit-cli/" + version.Version),
		client.WithTerminal(env),
	}
}

func newApp(d Deps) *app {
	if d.Stdin == nil {
		d.Stdin = os.Stdin
	}
	if d.Stdout == nil {
		d.Stdout = os.Stdout
	}
	if d.Stderr == nil {
		d.Stderr = os.Stderr
	}
	switch getenv := d.Getenv; {
	case d.LookupEnv != nil:
	case getenv == nil:
		d.LookupEnv = os.LookupEnv
	default:
		d.LookupEnv = func(k string) (string, bool) { v := getenv(k); return v, v != "" }
	}
	if d.Getenv == nil {
		d.Getenv = os.Getenv
	}
	if d.Getwd == nil {
		d.Getwd = os.Getwd
	}
	if d.NewClient == nil {
		d.NewClient = func(host string) (*client.Client, error) {
			return client.New(host, clientOptions(d.Getenv, d.Terminal)...)
		}
	}
	if d.NewClientOptions == nil {
		d.NewClientOptions = func(host string, opts ...client.Option) (*client.Client, error) {
			return client.New(host, append(clientOptions(d.Getenv, d.Terminal), opts...)...)
		}
	}
	if d.Terminal == nil {
		d.Terminal = newFileTerminal(d.Stdin, d.Stdout)
	}
	if d.Notify == nil {
		d.Notify = notifySignals
	}
	if d.StopNotify == nil {
		d.StopNotify = stopSignals
	}
	if d.Ignored == nil {
		d.Ignored = signal.Ignored
	}
	if d.Paths == nil {
		d.Paths = paths.Default
	}
	if d.GiveBack == nil {
		d.GiveBack = giveBackFiles
	}
	if d.DiskFree == nil {
		d.DiskFree = diskspace.Free
	}
	return &app{d: d, stdin: d.Stdin, out: d.Stdout, errOut: d.Stderr, term: d.Terminal, probes: defaultProbes(), renewEvery: builderRenew, stopSignal: new(atomic.Pointer[os.Signal])}
}

// NewRootCommand returns the sandpit command tree.
func NewRootCommand(d Deps) *cobra.Command { return newApp(d).rootCmd() }

// Run runs the CLI with args and returns the exit code.
func Run(d Deps, args []string) int { return newApp(d).run(args) }

func (a *app) run(args []string) int {
	a.args = args
	root := a.rootCmd()
	root.SetArgs(args)
	cmd, err := root.ExecuteContextC(context.Background())
	code := a.report(err)
	a.updateHint(cmd, code)
	return code
}

func (a *app) rootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:   "sandpit",
		Short: "Run coding agents in sandboxes",
		Long: `Sandpit runs coding agents in sandboxes. Each sandbox has its own kernel,
disk and network. The daemon (sandpitd) applies the network policy and keeps
the credentials on the host.`,
		Example: `  sandpit setup
  sandpit run claude
  sandpit secret set anthropic
  sandpit policy log --follow
  sandpit policy allow network api.stripe.com --sandbox claude-my-app`,
		Version:       version.String(),
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          cobra.ArbitraryArgs,
		RunE:          groupRun,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if a.json {
				if err := useJSON(cmd); err != nil {
					return err
				}
			}
			switch a.format {
			case "", "table", "text":
				a.format = "table"
			case "json":
			default:
				return usagef(cmd, "unknown format %q: use table or json", a.format)
			}
			if needsDaemon(cmd) {
				a.ctx = cmd.Context()
			}
			return nil
		},
	}
	root.SetIn(a.stdin)
	root.SetOut(a.out)
	root.SetErr(a.errOut)
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return &usageError{msg: err.Error(), cmd: cmd.CommandPath(), hint: strings.TrimSpace(nearFlagHint(cmd, err) + " " + a.agentFlagHint(cmd, err))}
	})
	pf := root.PersistentFlags()
	pf.StringVar(&a.host, "host", "", "daemon to connect to: the name of a saved host (see sandpit host), ssh://[user@]host[:port][/socket], tcp://host:port, https://host[:port], http://127.0.0.1:port, unix:///path, npipe:////./pipe/NAME on Windows, or local for the local daemon (the default is the current host of sandpit host use, else the local daemon; also SANDPIT_HOST)")
	pf.StringVar(&a.format, "format", "table", "output format: table or json")
	pf.BoolVar(&a.json, "json", false, "print JSON (the same as --format json)")
	pf.BoolVarP(&a.quiet, "quiet", "q", false, "print only names or IDs (list commands)")
	pf.BoolVar(&a.noInput, "no-input", false, "never ask a question; stop and print the command to run")

	root.AddGroup(
		&cobra.Group{ID: "life", Title: "Sandboxes:"},
		&cobra.Group{ID: "files", Title: "Commands and files:"},
		&cobra.Group{ID: "net", Title: "Network:"},
		&cobra.Group{ID: "creds", Title: "Credentials:"},
		&cobra.Group{ID: "tpl", Title: "Agents, templates and kits:"},
		&cobra.Group{ID: "more", Title: "Projects and integrations:"},
		&cobra.Group{ID: "sys", Title: "System:"},
	)
	add := func(group string, cmds ...*cobra.Command) {
		for _, c := range cmds {
			c.GroupID = group
			root.AddCommand(c)
		}
	}
	add("life", a.runCmd(), a.createCmd(), a.attachCmd(), a.waitCmd(), a.displayCmd(), a.lsCmd(), a.inspectCmd(), a.logsCmd(), a.statsCmd(), a.startCmd(), a.stopCmd(), a.restartCmd(), a.updateCmd(), a.recreateCmd(), a.rmCmd(), a.pruneCmd(), a.checkpointCmd(), a.forkCmd(), a.taskCmd())
	add("files", a.execCmd(), a.cpCmd(), a.diffCmd(), a.applyCmd(), a.prCmd(), a.guardCmd(), a.historyCmd(), a.fixOwnershipCmd())
	add("net", a.policyCmd(), a.approvalsCmd(), a.approveCmd(), a.denyCmd(), a.portCmd())
	add("creds", a.secretCmd(), a.servicesCmd(), a.tokenCmd())
	add("tpl", a.agentCmd(), a.templateCmd(), a.kitCmd(), a.skillCmd())
	add("more", a.initCmd(), a.envCmd(), a.mcpCmd(), a.tuiCmd(), a.editorCmd(), a.moveCmd())
	add("sys", a.setupCmd(), a.daemonCmd(), a.settingsCmd(), a.doctorCmd(), a.dfCmd(), a.cacheCmd(), a.usageCmd(), a.resetCmd(), a.uninstallCmd(), a.versionCmd(), a.upgradeCmd(), a.systemCmd(), a.hostCmd())
	a.addOtherNames(root)
	a.completeFlags(root)
	a.completeArgs(root)
	root.SetCompletionCommandGroupID("sys")
	root.SetHelpCommandGroupID("sys")
	return root
}

// useJSON does the work of --json: it sets --format json. Some commands have
// their own --format flag with more values; it sets that one.
func useJSON(cmd *cobra.Command) error {
	f := cmd.Flags().Lookup("format")
	if f.Changed && f.Value.String() != "json" {
		return usagef(cmd, "--json and --format %s do not work together: use one of them", f.Value)
	}
	return f.Value.Set("json")
}

// groupRun is the RunE of a command that only holds subcommands. With no
// arguments it shows the help; an unknown subcommand is a usage error.
func groupRun(cmd *cobra.Command, args []string) error {
	if len(args) > 0 {
		return &usageError{msg: fmt.Sprintf("unknown command %q for %q", args[0], cmd.CommandPath()), cmd: cmd.CommandPath(), hint: didYouMean(cmd, args[0])}
	}
	return cmd.Help()
}

func groupCmd(use, short string) *cobra.Command {
	return &cobra.Command{Use: use, Short: short, Args: cobra.ArbitraryArgs, RunE: groupRun}
}

// client returns the API client. It reads --host, then SANDPIT_HOST, then
// the current host of "sandpit host use" (see target). For the local
// daemon, it starts a daemon that does not run (see readyLocal).
func (a *app) client() (*client.Client, error) {
	if a.c != nil {
		return a.c, nil
	}
	t, err := a.target()
	if err != nil {
		return nil, err
	}
	if a.sshConns > 0 && strings.HasPrefix(t.host, "ssh://") {
		t.opts = append(t.opts, client.WithSSHConnections(a.sshConns))
	}
	var c *client.Client
	if len(t.opts) == 0 {
		c, err = a.d.NewClient(t.host)
	} else {
		c, err = a.d.NewClientOptions(t.host, t.opts...)
	}
	if err != nil {
		var ud *paths.UnsafeDirError
		if errors.As(err, &ud) {
			return nil, &sandpitError{msg: err.Error(), hint: ud.Hint()}
		}
		return nil, &sandpitError{msg: err.Error(), hint: clientHint(err, t.host)}
	}
	if a.ctx != nil {
		if err := a.readyLocal(a.ctx, c); err != nil {
			return nil, err
		}
	}
	a.c, a.tgt = c, t
	return c, nil
}

// signalContext returns a context that ends at SIGINT, SIGTERM or SIGHUP
// (see cancelSignals).
func (a *app) signalContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	ch := make(chan os.Signal, 2)
	a.d.Notify(ch, a.cancelSignals()...)
	go func() {
		select {
		case sig := <-ch:
			a.stopSignal.Store(&sig)
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, func() {
		a.d.StopNotify(ch)
		cancel()
	}
}

// followErr returns the error of a command that follows a stream until
// Ctrl-C. With follow, Ctrl-C is the usual end of the command and not a
// failure, also while the command still connects or reads the history. ctx
// is the context from signalContext.
func followErr(ctx context.Context, follow bool, err error) error {
	if follow && ctx.Err() != nil {
		return nil
	}
	return err
}

// warnf prints a warning to stderr.
func (a *app) warnf(format string, args ...any) {
	fmt.Fprintf(a.errOut, "Warning: "+format+"\n", args...)
}

// infof prints a status line to stderr, so that stdout stays clean for
// scripts.
func (a *app) infof(format string, args ...any) {
	if a.quiet {
		return
	}
	fmt.Fprintf(a.errOut, format+"\n", args...)
}

// readLine reads one answer line from stdin.
func (a *app) readLine() (string, error) {
	if a.lines == nil {
		a.lines = bufio.NewReader(a.stdin)
	}
	s, err := a.lines.ReadString('\n')
	if err != nil && (s == "" || !errors.Is(err, io.EOF)) {
		return "", err
	}
	return strings.TrimSpace(s), nil
}

// canAsk tells if the CLI can ask the user a question.
func (a *app) canAsk() bool { return !a.noInput && a.term.StdinIsTerminal() }

// confirm asks a yes or no question. With --no-input, or when stdin is not
// a terminal, it stops with the command that does the work with no
// question.
func (a *app) confirm(question, command string) error {
	if !a.canAsk() {
		return &cmdError{msg: "this command needs a confirmation: " + question, hint: "Run: " + command}
	}
	fmt.Fprintf(a.errOut, "%s [y/N] ", question)
	ans, err := a.readLine()
	if err != nil {
		return &cmdError{msg: "no answer: " + err.Error()}
	}
	switch strings.ToLower(ans) {
	case "y", "yes":
		return nil
	}
	return errDeclined
}

// waitOp waits for an operation and prints its progress to stderr.
func (a *app) waitOp(ctx context.Context, c *client.Client, opID, what string) (*api.Operation, error) {
	last := ""
	return c.Wait(ctx, opID, client.OnProgress(func(op api.Operation) {
		if op.Progress == nil || *op.Progress == "" || *op.Progress == last {
			return
		}
		last = *op.Progress
		a.infof("%s: %s", what, clean(last))
	}))
}

// usagef returns a usage error for cmd.
func usagef(cmd *cobra.Command, format string, args ...any) error {
	return &usageError{msg: fmt.Sprintf(format, args...), cmd: cmd.CommandPath()}
}

// exactArgs is cobra.ExactArgs with a usage error.
func exactArgs(n int, names string) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if len(args) != n {
			return usagef(cmd, "%s takes %s", cmd.CommandPath(), names)
		}
		return nil
	}
}

// minArgs is cobra.MinimumNArgs with a usage error.
func minArgs(n int, names string) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if len(args) < n {
			return usagef(cmd, "%s takes %s", cmd.CommandPath(), names)
		}
		return nil
	}
}

func noArgs(cmd *cobra.Command, args []string) error {
	if len(args) > 0 {
		return usagef(cmd, "%s takes no arguments", cmd.CommandPath())
	}
	return nil
}

// flagChanged tells if the user set a flag.
func flagChanged(fs *pflag.FlagSet, name string) bool {
	f := fs.Lookup(name)
	return f != nil && f.Changed
}

// pollSandbox waits until a sandbox leaves the creating, starting and
// stopping states. Another command or client changes the sandbox then, so
// pollSandbox tells what it waits for and shows the progress of that
// operation.
func (a *app) pollSandbox(ctx context.Context, c *client.Client, name string) (*api.Sandbox, error) {
	delay := 100 * time.Millisecond
	opID, last := "", ""
	for first := true; ; first = false {
		sb, err := c.GetSandbox(ctx, name)
		if client.IsNotFound(err) && opID != "" {
			// The create failed, or the other command cancelled it.
			if op, operr := c.GetOperation(ctx, opID); operr == nil && op.Kind == api.OperationKindSandboxCreate && op.Error != nil {
				return nil, &sandpitError{msg: "the other command did not make sandbox " + clean(name) + ": " + oneLine(op.Error.Message), hint: "Run the command again."}
			}
		}
		if err != nil {
			return nil, err
		}
		switch sb.State {
		case api.SandboxStateCreating, api.SandboxStateStarting, api.SandboxStateStopping:
		default:
			return sb, nil
		}
		if first {
			a.infof("Sandbox %s is in the state %s. This command waits for the end of that operation.", clean(sb.Name), clean(string(sb.State)))
		}
		// An older daemon does not name the operation.
		if opID = str(sb.Operation); opID != "" {
			if op, err := c.GetOperation(ctx, opID); err == nil && str(op.Progress) != "" && *op.Progress != last {
				last = *op.Progress
				a.infof("%s: %s", clean(sb.Name), clean(last))
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
		if delay < time.Second {
			delay *= 2
		}
	}
}
