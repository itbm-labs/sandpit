package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The commands of tasks: one prompt in more than one sandbox (package
// tasks).

const (
	// taskPoll is the time between two looks at a task.
	taskPoll = time.Second
	// maxTaskAttempts and defaultTaskTimeout are the limits of the daemon
	// (tasks.MaxAttempts and tasks.DefaultTimeout).
	maxTaskAttempts    = 16
	defaultTaskTimeout = 2 * time.Hour
	// maxPromptFile is the largest prompt that task run reads from stdin. The
	// daemon has a smaller limit.
	maxPromptFile = 1 << 20
)

func (a *app) taskCmd() *cobra.Command {
	cmd := groupCmd("task", "Run a prompt in more than one sandbox and compare the results")
	cmd.Aliases = []string{"tasks"}
	cmd.Long = `Task runs one prompt with one or more agents, one or more times, in the
background. Each attempt has a sandbox of its own with a clone of the
repository, and starts from the same commit. Your files do not change.

Compare the attempts with task ls TASK and task diff. Then make a branch from
the best one with task pick. The daemon keeps the logs and the results until
you remove the task.`
	cmd.Example = `  sandpit task run -n 3 --agent claude,codex --check "make test" "Fix the login test"
  sandpit task ls fix-the-login-test
  sandpit task diff fix-the-login-test 2
  sandpit task pick fix-the-login-test 2 --branch fix-login`
	cmd.AddCommand(a.taskRunCmd(), a.taskLsCmd(), a.taskLogsCmd(), a.taskDiffCmd(), a.taskPickCmd(), a.taskStopCmd(), a.taskRmCmd())
	return cmd
}

// taskErr explains the answer of an older daemon.
func (a *app) taskErr(err error) error { return a.oldDaemonErr(err, "run tasks") }

type taskRunOpts struct {
	agents      []string
	count       int
	name        string
	check       string
	parallel    int
	timeout     time.Duration
	workspace   string
	keepRunning bool
	wait        bool
}

func (a *app) taskRunCmd() *cobra.Command {
	var o taskRunOpts
	var f createFlags
	cmd := &cobra.Command{
		Use:   "run [flags] PROMPT [-- AGENT_ARG...]",
		Short: "Run a prompt in more than one sandbox",
		Long: `Run starts the attempts of a new task and returns at once. With -n 3 and
--agent claude,codex, the task has six attempts: three for each agent. Use -
as the PROMPT to read it from stdin.

Each attempt gets a clone of the Git repository in the current folder, at the
commit of now. The clone does not have the changes that are not in a commit.
With --mode review, the attempts see your folder with these changes, and
their writes stay in the sandbox. The agent and the check run in the current
folder of the repository, also in a clone.

The daemon runs only some attempts at the same time, and the others wait (see
the setting tasks.parallel). When an agent ends, the daemon saves its work,
runs the --check command in the sandbox, and stops the sandbox.

The agent runs with no terminal, so it cannot ask a question. It has all its
tools in the sandbox, and the network policy applies.`,
		Example: `  sandpit task run "Add a dark mode to the settings page"
  sandpit task run -n 3 --agent claude,codex --check "npm test" "Fix issue 12"
  sandpit task run --wait --name fix-login - < prompt.md`,
		Args: func(cmd *cobra.Command, args []string) error {
			n := len(args)
			if d := cmd.ArgsLenAtDash(); d >= 0 {
				n = d
			}
			if n != 1 {
				return usagef(cmd, "%s takes one PROMPT; put it in quotation marks", cmd.CommandPath())
			}
			return nil
		},
		ValidArgsFunction: cobra.NoFileCompletions,
		RunE:              func(cmd *cobra.Command, args []string) error { return a.taskRun(cmd, args, &f, o) },
	}
	fs := cmd.Flags()
	fs.IntVarP(&o.count, "count", "n", 1, "number of attempts for each agent")
	fs.StringSliceVar(&o.agents, "agent", []string{"claude"}, "agent, or a list of agents with commas (repeatable)")
	fs.StringVar(&o.check, "check", "", "shell command that runs in each sandbox after the agent, for example \"make test\"")
	fs.IntVar(&o.parallel, "parallel", 0, "largest number of attempts of this task that run at the same time (default: only the limit of the daemon)")
	fs.DurationVar(&o.timeout, "timeout", defaultTaskTimeout, "time limit of the agent, and also of the check")
	fs.StringVar(&o.name, "name", "", "name of the task: lower case letters, digits and hyphens (default from the prompt)")
	fs.StringVarP(&o.workspace, "workspace", "C", "", "folder in the Git repository (default: the current folder)")
	fs.BoolVar(&o.keepRunning, "keep-running", false, "do not stop the sandboxes after the end")
	fs.BoolVar(&o.wait, "wait", false, "wait for the end and print the results; the command fails when no agent succeeded or no attempt passed the check")
	fs.StringVar(&f.mode, "mode", "", "workspace mode: clone or review (default clone)")
	fs.StringArrayVar(&f.mounts, "mount", nil, "extra mount SRC:DST[:ro] (repeatable)")
	fs.StringVar(&f.template, "template", "", "template image (default from the agent)")
	fs.StringVar(&f.backend, "backend", "", "backend (default from the settings)")
	fs.Var(&f.cpus, "cpus", "number of CPUs of each sandbox (default from the settings)")
	fs.StringVar(&f.memory, "memory", "", "memory limit of each sandbox, for example 4GiB")
	fs.StringVar(&f.disk, "disk", "", "disk limit of each sandbox, for example 64GiB")
	f.env.register(fs, "the agents")
	fs.BoolVar(&f.noMCP, "no-mcp", false, "turn the MCP gateway off for the sandboxes")
	f.cache.register(fs)
	return cmd
}

func (a *app) taskRun(cmd *cobra.Command, args []string, f *createFlags, o taskRunOpts) error {
	prompt := args[0]
	if prompt == "-" {
		b, err := io.ReadAll(io.LimitReader(a.stdin, maxPromptFile))
		if err != nil {
			return &cmdError{msg: "cannot read the prompt from stdin: " + err.Error()}
		}
		prompt = strings.TrimSpace(string(b))
	}
	if strings.TrimSpace(prompt) == "" {
		return usagef(cmd, "the PROMPT is empty")
	}
	var list []string
	for _, ag := range o.agents {
		if ag = strings.TrimSpace(ag); ag != "" {
			list = append(list, ag)
		}
	}
	switch {
	case len(list) == 0:
		return usagef(cmd, "--agent must not be empty")
	case o.count < 1 || o.count*len(list) > maxTaskAttempts:
		return usagef(cmd, "a task has 1 to %d attempts; -n %d with %s gives %d", maxTaskAttempts, o.count, plural(len(list), "agent"), o.count*len(list))
	case o.parallel < 0 || flagChanged(cmd.Flags(), "parallel") && o.parallel == 0:
		return usagef(cmd, "--parallel must be 1 or more")
	case o.timeout < time.Second:
		return usagef(cmd, "--timeout must be 1s or more")
	case f.mode != "" && f.mode != "clone" && f.mode != "review":
		return usagef(cmd, "--mode must be clone or review, not %q", f.mode)
	case a.remote() && o.workspace == "":
		return usagef(cmd, "on a remote host, give the path of the repository on the server with --workspace")
	}
	if f.mode == "" {
		f.mode = "clone"
	}
	var ws []string
	if o.workspace != "" {
		ws = []string{o.workspace}
	}
	sb, err := a.buildCreate(cmd, f, list[0], ws, args[1:])
	if err != nil {
		return err
	}
	req := api.TaskCreate{Prompt: prompt, Agents: &list, Count: &o.count, Sandbox: sb, TimeoutS: ptr(int(o.timeout / time.Second))}
	if o.name != "" {
		req.Name = &o.name
	}
	if strings.TrimSpace(o.check) != "" {
		req.Check = &o.check
	}
	if o.parallel > 0 {
		req.Parallel = &o.parallel
	}
	if o.keepRunning {
		req.KeepRunning = ptr(true)
	}
	c, err := a.client()
	if err != nil {
		return err
	}
	t, err := c.CreateTask(cmd.Context(), req)
	if err != nil {
		return a.taskErr(err)
	}
	if !o.wait {
		switch {
		case a.jsonOut():
			return a.printJSON(t)
		case a.quiet:
			_, err := fmt.Fprintln(a.out, clean(t.Name))
			return err
		}
		fmt.Fprintf(a.out, "Task %s has %s from the commit %.10s.\n", clean(t.Name), plural(len(t.Attempts), "attempt"), clean(t.Base))
		a.infof("See the results with: sandpit task ls %s", clean(t.Name))
		a.infof("Follow an attempt with: sandpit task logs -f %s 1", clean(t.Name))
		return nil
	}
	a.infof("Task %s has %s. Ctrl-C stops only the wait.", clean(t.Name), plural(len(t.Attempts), "attempt"))
	if t, err = a.waitTask(cmd.Context(), c, t); err != nil {
		return err
	}
	if err := a.printTask(t); err != nil {
		return err
	}
	return taskFailed(t)
}

// taskFailed is the error of task run --wait: no agent succeeded, or no
// attempt passed the check of the task. It is nil for a good task.
func taskFailed(t *api.Task) error {
	first := 0
	for _, at := range t.Attempts {
		if at.State != api.TaskStateSucceeded {
			continue
		}
		if t.Check == nil || at.Check != nil && at.Check.Passed {
			return nil
		}
		if first == 0 {
			first = at.Number
		}
	}
	if first != 0 {
		return &stopError{code: exitFailed, msg: "no attempt passed the check", hint: fmt.Sprintf("Read the output of a check with: sandpit task logs --check %s %d", clean(t.Name), first)}
	}
	return &stopError{code: exitFailed, msg: "no attempt succeeded", hint: "Read a log with: sandpit task logs " + clean(t.Name) + " 1"}
}

// waitTask waits for the end of all attempts, and tells each change.
func (a *app) waitTask(ctx context.Context, c *client.Client, t *api.Task) (*api.Task, error) {
	ctx, cancel := a.signalContext(ctx)
	defer cancel()
	last := map[int]api.TaskState{}
	var lost lostDaemon
	for {
		for _, at := range t.Attempts {
			if at.State != api.TaskStateQueued && last[at.Number] != at.State {
				a.infof("Attempt %d (%s): %s", at.Number, clean(at.Agent), at.State)
			}
			last[at.Number] = at.State
		}
		if !t.Active {
			return t, nil
		}
		select {
		case <-ctx.Done():
			return nil, &stopError{code: exitInterrupted, msg: "stopped the wait", hint: "The task runs on. See it with: sandpit task ls " + clean(t.Name)}
		case <-time.After(taskPoll):
		}
		next, err := c.GetTask(ctx, t.Id)
		if err != nil {
			if ctx.Err() != nil || lost.wait(a, err) {
				continue
			}
			return nil, err
		}
		lost = lostDaemon{}
		t = next
	}
}

// lostDaemon is the time since a daemon does not answer. The tasks run on while
// the daemon starts again, so a command that follows a task waits for it.
type lostDaemon struct{ since time.Time }

// wait tells if the command must try again after the error err. It gives up
// after reattachWait.
func (l *lostDaemon) wait(a *app, err error) bool {
	var ae *client.Error
	var ce *cmdError
	if errors.As(err, &ce) || errors.As(err, &ae) && ae.Status != http.StatusServiceUnavailable {
		return false // not a problem of the connection
	}
	if l.since.IsZero() {
		l.since = time.Now()
		a.infof("Lost the connection to the daemon. Sandpit tries to connect again for up to %s. The task runs on.", reattachWait)
	}
	return time.Since(l.since) < reattachWait
}

func (a *app) taskLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ls [TASK]",
		Short: "List the tasks, or compare the attempts of a task",
		Long: `Ls lists the tasks. With a TASK, it compares its attempts: the state, the time
of the agent, the commits, the changed files, the added and removed lines and
the result of the check. TASK is the name or the ID of a task.`,
		Example: `  sandpit task ls
  sandpit task ls fix-login`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 1 {
				return usagef(cmd, "%s takes an optional TASK", cmd.CommandPath())
			}
			return nil
		},
		ValidArgsFunction: a.completeTasks(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			if len(args) == 1 {
				t, err := c.GetTask(cmd.Context(), args[0])
				if err != nil {
					return a.taskErr(err)
				}
				return a.printTask(t)
			}
			list, err := c.ListTasks(cmd.Context())
			if err != nil {
				return a.taskErr(err)
			}
			if a.jsonOut() {
				return a.printJSON(api.TaskList{Items: list})
			}
			if a.quiet {
				for _, t := range list {
					fmt.Fprintln(a.out, clean(t.Name))
				}
				return nil
			}
			if len(list) == 0 {
				a.infof("There are no tasks. Start one with: sandpit task run PROMPT")
				return nil
			}
			tb := newTable(a.out, "NAME", "STATE", "ATTEMPTS", "CREATED", "PROMPT")
			for _, t := range list {
				state := "running"
				if !t.Active {
					state = "ended"
				}
				tb.row(t.Name, state, taskCounts(t), ago(t.CreatedAt), shortText(t.Prompt, 60))
			}
			return tb.flush()
		},
	}
}

// taskCounts counts the attempts of a task by their result.
func taskCounts(t api.Task) string {
	n := map[string]int{}
	for _, at := range t.Attempts {
		switch at.State {
		case api.TaskStateSucceeded, api.TaskStateFailed, api.TaskStateStopped, api.TaskStateQueued:
			n[string(at.State)]++
		default:
			n["running"]++
		}
	}
	var out []string
	for _, k := range []string{"succeeded", "failed", "stopped", "running", "queued"} {
		if n[k] > 0 {
			out = append(out, fmt.Sprintf("%d %s", n[k], k))
		}
	}
	return strings.Join(out, ", ")
}

// shortText makes one line with at most n characters from s.
func shortText(s string, n int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n-3]) + "..."
}

// printTask prints the comparison of the attempts.
func (a *app) printTask(t *api.Task) error {
	if a.jsonOut() {
		return a.printJSON(t)
	}
	if a.quiet {
		for _, at := range t.Attempts {
			fmt.Fprintln(a.out, clean(at.Sandbox))
		}
		return nil
	}
	fmt.Fprintf(a.out, "Task:       %s\nPrompt:     %s\nRepository: %s at %.10s\n", clean(t.Name), clean(shortText(t.Prompt, 200)), clean(t.Repository), clean(t.Base))
	if t.Folder != nil {
		fmt.Fprintf(a.out, "Folder:     %s\n", oneLine(*t.Folder))
	}
	if t.Check != nil {
		fmt.Fprintf(a.out, "Check:      %s\n", oneLine(*t.Check))
	}
	fmt.Fprintln(a.out)
	tb := newTable(a.out, "#", "AGENT", "STATE", "TIME", "COMMITS", "FILES", "LINES", "CHECK", "SANDBOX", "BRANCH")
	for _, at := range t.Attempts {
		commits, files, lines := "", "", ""
		if r := at.Result; r != nil {
			commits, files, lines = strconv.Itoa(r.Work.CommitCount), strconv.Itoa(r.Files), fmt.Sprintf("+%d -%d", r.LinesAdded, r.LinesDeleted)
		}
		tb.row(strconv.Itoa(at.Number), at.Agent, string(at.State), attemptTime(at), commits, files, lines, checkText(at.Check), at.Sandbox, str(at.Branch))
	}
	if err := tb.flush(); err != nil {
		return err
	}
	for _, at := range t.Attempts {
		if at.Error != nil {
			fmt.Fprintf(a.out, "\nAttempt %d: %s\n", at.Number, clean(*at.Error))
			if at.Hint != nil {
				fmt.Fprintf(a.out, "  %s\n", clean(*at.Hint))
			}
		}
		if at.Check != nil && at.Check.Error != nil {
			fmt.Fprintf(a.out, "\nAttempt %d: The check has no result: %s\n", at.Number, clean(*at.Check.Error))
		}
		if at.Result != nil {
			for _, w := range at.Result.Work.Warnings {
				fmt.Fprintf(a.out, "\nAttempt %d: Warning: %s\n", at.Number, clean(w))
			}
		}
	}
	return nil
}

// attemptTime is the time that the agent ran.
func attemptTime(at api.TaskAttempt) string {
	if at.StartedAt == nil {
		return ""
	}
	end := time.Now()
	if at.EndedAt != nil {
		end = *at.EndedAt
	} else if at.FinishedAt != nil {
		end = *at.FinishedAt
	}
	return max(0, end.Sub(*at.StartedAt)).Round(time.Second).String()
}

func checkText(c *api.TaskCheck) string {
	switch {
	case c == nil:
		return ""
	case c.Passed:
		return "passed"
	case c.ExitCode != nil:
		return fmt.Sprintf("failed (%d)", *c.ExitCode)
	}
	return "failed"
}

// attemptArg reads the number of an attempt.
func attemptArg(cmd *cobra.Command, s string) (int, error) {
	n, err := strconv.Atoi(strings.TrimPrefix(s, "#"))
	if err != nil || n < 1 {
		return 0, usagef(cmd, "%q is not the number of an attempt: use a number of the first column of sandpit task ls TASK", s)
	}
	return n, nil
}

func (a *app) taskLogsCmd() *cobra.Command {
	var follow, check bool
	cmd := &cobra.Command{
		Use:   "logs TASK ATTEMPT",
		Short: "Print the output of an attempt",
		Example: `  sandpit task logs fix-login 2
  sandpit task logs -f fix-login 2
  sandpit task logs --check fix-login 2`,
		Args:              exactArgs(2, "a TASK and the number of an ATTEMPT"),
		ValidArgsFunction: a.completeTasks(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := attemptArg(cmd, args[1])
			if err != nil {
				return err
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			return a.taskLogs(cmd.Context(), c, args[0], n, check, follow)
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "print new output until the attempt ends")
	cmd.Flags().BoolVar(&check, "check", false, "print the output of the check command")
	return cmd
}

func (a *app) taskLogs(ctx context.Context, c *client.Client, task string, n int, check, follow bool) error {
	ctx, cancel := a.signalContext(ctx)
	defer cancel()
	var w io.Writer = a.out
	if a.term.StdoutIsTerminal() {
		pw := &patchWriter{w: a.out}
		defer pw.Close()
		w = pw
	}
	w = &errWriter{w: w}
	var offset int64
	var lost lostDaemon
	for answered := false; ; {
		got, ended, err := a.taskLogStep(ctx, c, w, task, n, check, follow, offset)
		offset += got
		switch {
		case ctx.Err() != nil:
			return nil
		case err == nil && ended:
			if offset == 0 {
				a.infof("%s", a.noTaskLog(ctx, c, task, n, check))
			}
			return nil
		case err == nil:
			answered, lost = true, lostDaemon{}
		case !answered || !lost.wait(a, err):
			return a.taskErr(err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(taskPoll):
		}
	}
}

// taskLogStep prints the log of an attempt from offset, and returns the number
// of the bytes. ended tells that no more output comes.
func (a *app) taskLogStep(ctx context.Context, c *client.Client, w io.Writer, task string, n int, check, follow bool, offset int64) (got int64, ended bool, err error) {
	ended = !follow
	if follow {
		// Look at the state before the log, so that the last output is not
		// lost.
		t, err := c.GetTask(ctx, task)
		if err != nil {
			return 0, false, err
		}
		if n > len(t.Attempts) {
			return 0, false, &cmdError{msg: fmt.Sprintf("task %s has no attempt %d", clean(t.Name), n)}
		}
		switch t.Attempts[n-1].State {
		case api.TaskStateSucceeded, api.TaskStateFailed, api.TaskStateStopped:
			ended = true
		case api.TaskStateSaving, api.TaskStateChecking:
			ended = !check
		}
	}
	rc, err := c.TaskLog(ctx, task, n, check, offset)
	if err != nil {
		return 0, false, err
	}
	defer rc.Close()
	if got, err = io.Copy(w, rc); err != nil {
		err = fmt.Errorf("the log is not complete: %w", err)
	}
	return got, ended, err
}

// errWriter gives a write error as a *cmdError, so that it is not the error of
// a connection.
type errWriter struct{ w io.Writer }

func (w *errWriter) Write(p []byte) (int, error) {
	n, err := w.w.Write(p)
	if err != nil {
		err = &cmdError{msg: "cannot write the output: " + err.Error()}
	}
	return n, err
}

// noTaskLog tells why taskLogs printed nothing.
func (a *app) noTaskLog(ctx context.Context, c *client.Client, task string, n int, check bool) string {
	if !check {
		return fmt.Sprintf("The agent of attempt %d has no output.", n)
	}
	if t, err := c.GetTask(ctx, task); err == nil && str(t.Check) == "" {
		return fmt.Sprintf("Task %s has no check. Give a task one with: sandpit task run --check COMMAND", clean(t.Name))
	}
	return fmt.Sprintf("The check of attempt %d has no output.", n)
}

func (a *app) taskDiffCmd() *cobra.Command {
	color := "auto"
	cmd := &cobra.Command{
		Use:   "diff TASK ATTEMPT [OTHER]",
		Short: "Show the changes of an attempt",
		Long: `Diff prints the changes of an attempt as a patch. With OTHER, it prints the
changes from the result of ATTEMPT to the result of the attempt OTHER.`,
		Example: `  sandpit task diff fix-login 1
  sandpit task diff fix-login 1 2`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) < 2 || len(args) > 3 {
				return usagef(cmd, "%s takes a TASK, an ATTEMPT and an optional OTHER", cmd.CommandPath())
			}
			return nil
		},
		ValidArgsFunction: a.completeTasks(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			var nums [2]int
			for i, s := range args[1:] {
				n, err := attemptArg(cmd, s)
				if err != nil {
					return err
				}
				nums[i] = n
			}
			if color != "auto" && color != "always" && color != "never" {
				return usagef(cmd, "unknown --color %q: use auto, always or never", color)
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			rc, err := c.TaskDiff(cmd.Context(), args[0], nums[0], nums[1])
			if err != nil {
				return a.taskErr(err)
			}
			defer rc.Close()
			return a.copyPatch(rc, a.useColor(color))
		},
	}
	cmd.Flags().StringVar(&color, "color", "auto", "colour the patch: auto, always or never")
	return cmd
}

func (a *app) taskPickCmd() *cobra.Command {
	var branch string
	cmd := &cobra.Command{
		Use:   "pick TASK ATTEMPT",
		Short: "Make a branch from the result of an attempt",
		Long: `Pick makes a branch in your repository from the result of an attempt. It does
not change your files or the branch that you use. The default name is
sandpit/ and the name of the sandbox.`,
		Example: `  sandpit task pick fix-login 2
  sandpit task pick fix-login 2 --branch fix-login`,
		Args:              exactArgs(2, "a TASK and the number of an ATTEMPT"),
		ValidArgsFunction: a.completeTasks(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := attemptArg(cmd, args[1])
			if err != nil {
				return err
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			b, err := c.PickTaskAttempt(cmd.Context(), args[0], n, branch)
			if err != nil {
				return a.taskErr(err)
			}
			switch {
			case a.jsonOut():
				return a.printJSON(b)
			case a.quiet:
				_, err := fmt.Fprintln(a.out, clean(b.Branch))
				return err
			}
			for _, w := range b.Work.Warnings {
				a.warnf("%s", clean(w))
			}
			fmt.Fprintf(a.out, "Branch %s has %s.\n", clean(b.Branch), plural(b.Work.CommitCount, "commit"))
			a.infof("Merge it with: git merge %s", clean(b.Branch))
			return nil
		},
	}
	cmd.Flags().StringVar(&branch, "branch", "", "name of the branch (default sandpit/<sandbox name>)")
	return cmd
}

func (a *app) taskStopCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "stop TASK [ATTEMPT]",
		Short: "Stop the attempts of a task",
		Long:  "Stop stops an attempt, or all attempts of a task that did not end, and their sandboxes.",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) < 1 || len(args) > 2 {
				return usagef(cmd, "%s takes a TASK and an optional ATTEMPT", cmd.CommandPath())
			}
			return nil
		},
		ValidArgsFunction: a.completeTasks(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			n := 0
			if len(args) > 1 {
				var err error
				if n, err = attemptArg(cmd, args[1]); err != nil {
					return err
				}
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			t, err := c.StopTask(cmd.Context(), args[0], n)
			if err != nil {
				return a.taskErr(err)
			}
			return a.printTask(t)
		},
	}
}

func (a *app) taskRmCmd() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "rm TASK...",
		Short: "Remove tasks, their results and their sandboxes",
		Long: `Rm removes tasks with their logs, results and sandboxes. The branches that
task pick made stay. With --force, it asks no question and first stops the
attempts that did not end.`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return usagef(cmd, "%s takes one or more TASKs", cmd.CommandPath())
			}
			return nil
		},
		ValidArgsFunction: a.completeTasks(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			for _, key := range args {
				t, err := c.GetTask(cmd.Context(), key)
				if err != nil {
					return a.taskErr(err)
				}
				if !force {
					// Only the sandbox can have the work of these warnings.
					for _, at := range t.Attempts {
						if at.Result != nil {
							for _, w := range at.Result.Work.Warnings {
								a.warnf("Attempt %d: %s", at.Number, clean(w))
							}
						}
					}
					q := fmt.Sprintf("Remove task %s with the results and the sandboxes of %s?", clean(t.Name), plural(len(t.Attempts), "attempt"))
					if err := a.confirm(q, "sandpit task rm --force "+clean(t.Name)); err != nil {
						return err
					}
				}
				if err := c.RemoveTask(cmd.Context(), t.Id, force); err != nil {
					return err
				}
				fmt.Fprintln(a.out, clean(t.Name))
			}
			return nil
		},
	}
	cmd.Flags().BoolVarP(&force, "force", "f", false, "ask no question, and stop the attempts that did not end")
	return cmd
}

// completeTasks completes a task for the first argument and its attempts for
// the next ones, up to limit arguments. With 0, each argument is a task.
func (a *app) completeTasks(limit int) cobra.CompletionFunc {
	return func(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
		none := cobra.ShellCompDirectiveNoFileComp
		if limit > 0 && len(args) >= limit {
			return nil, none
		}
		c, err := a.client()
		if err != nil {
			return nil, none
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), 3*time.Second)
		defer cancel()
		var out []string
		if limit > 0 && len(args) > 0 {
			t, err := c.GetTask(ctx, args[0])
			if err != nil {
				return nil, none
			}
			for _, at := range t.Attempts {
				out = append(out, fmt.Sprintf("%d\t%s, %s", at.Number, clean(at.Agent), at.State))
			}
			return out, none
		}
		list, err := c.ListTasks(ctx)
		if err != nil {
			return nil, none
		}
		for _, t := range list {
			out = append(out, clean(t.Name)+"\t"+clean(shortText(t.Prompt, 40)))
		}
		return out, none
	}
}
