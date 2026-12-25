package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// sandpit history: the conversations of the agents that the daemon keeps on
// the host (internal/history). Each text of a conversation comes from a
// sandbox, so it is untrusted.

// historyTitleLen is the longest title in the table.
const historyTitleLen = 48

func (a *app) historyCmd() *cobra.Command {
	cmd := groupCmd("history", "List, read and restore the conversations of the agents")
	cmd.Long = `History shows the conversations of the agents that Sandpit keeps on this
computer.

Before a sandbox stops, and before "sandpit rm -f" removes it, Sandpit
copies the conversations of its agent to the history. So you can read them
and continue them after the sandbox is gone. Sandpit does this for claude,
codex, gemini and copilot. It does not do it for sandboxes with kits.

A conversation can have secrets, for example the content of a file that the
agent read. The history stays on this computer. The settings history.keep,
history.max_size and history.max_age control it.`
	cmd.AddCommand(a.historyLsCmd(), a.historyShowCmd(), a.historyExportCmd(), a.historyRestoreCmd(), a.historyRmCmd(), a.historyPruneCmd())
	return cmd
}

// historyFilter holds the flags that select conversations.
type historyFilter struct {
	workspace, agent, sandbox string
}

func (f *historyFilter) register(fs *pflag.FlagSet) {
	fs.StringVar(&f.workspace, "workspace", "", "only the conversations of this workspace folder, for example . for the current folder")
	fs.StringVar(&f.agent, "agent", "", "only the conversations of this agent")
	fs.StringVar(&f.sandbox, "sandbox", "", "only the conversations of this sandbox (a name or an ID; the sandbox can be removed already)")
}

func (f *historyFilter) empty() bool { return *f == historyFilter{} }

func (a *app) listHistory(cmd *cobra.Command, c *client.Client, f *historyFilter) ([]api.HistoryEntry, error) {
	p := &api.ListHistoryParams{}
	if f.workspace != "" {
		ws, err := a.hostPath(f.workspace)
		if a.remote() {
			ws, err = serverPath(cmd, "--workspace", f.workspace)
		}
		if err != nil {
			return nil, err
		}
		p.Workspace = &ws
	}
	if f.agent != "" {
		p.Agent = &f.agent
	}
	if f.sandbox != "" {
		p.Sandbox = &f.sandbox
	}
	return c.ListHistory(cmd.Context(), p)
}

func (a *app) historyLsCmd() *cobra.Command {
	var f historyFilter
	cmd := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List the conversations",
		Long: `Ls lists the conversations that Sandpit keeps, the last one first.

CONTINUE is "yes" when "sandpit run AGENT --continue" can open the
conversation. It is "no" for a conversation of another folder in the
sandbox, and for one that Claude Code made with no terminal (claude -p).`,
		Example: `  sandpit history ls
  sandpit history ls --workspace . --agent claude`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			list, err := a.listHistory(cmd, c, &f)
			if err != nil {
				return err
			}
			switch {
			case a.jsonOut():
				return a.printJSON(list)
			case a.quiet:
				for _, e := range list {
					fmt.Fprintln(a.out, clean(e.Id))
				}
				return nil
			}
			if len(list) == 0 {
				a.infof("No conversations. Sandpit keeps the conversations of an agent when its sandbox stops.")
				return nil
			}
			t := newTable(a.out, "ID", "AGENT", "TITLE", "WORKSPACE", "SANDBOX", "CHANGED", "SIZE", "CONTINUE")
			for _, e := range list {
				can := "no"
				if e.CanContinue {
					can = "yes"
				}
				t.row(e.Id, e.Agent, termtext.OneLine(str(e.Title), historyTitleLen), str(e.Workspace), e.Sandbox, ago(e.UpdatedAt), humanSize(e.SizeBytes), can)
			}
			return t.flush()
		},
	}
	f.register(cmd.Flags())
	return cmd
}

func (a *app) historyShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show ID",
		Short: "Show a conversation as Markdown",
		Long: `Show writes a conversation as Markdown: the messages, the calls of the
tools and the start of their results. It works for claude and codex. For
another agent, get the files with "sandpit history export --files".

The start of an ID is enough when only one ID starts with it.`,
		Example: `  sandpit history show 3f9a2c41d0be | less`,
		Args:    exactArgs(1, "one conversation ID"),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			body, err := c.HistoryTranscript(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return a.copyConversation(a.out, body)
		},
	}
}

// copyConversation copies body to w and closes body. On a terminal, it
// writes each control character as text.
func (a *app) copyConversation(w io.Writer, body io.ReadCloser) error {
	defer body.Close()
	src := &readErr{r: body}
	var err error
	if w == a.out && a.term.StdoutIsTerminal() {
		pw := &patchWriter{w: w}
		_, err = io.Copy(pw, src)
		if cerr := pw.Close(); err == nil {
			err = cerr
		}
	} else {
		_, err = io.Copy(w, src)
	}
	if src.err != nil {
		return &sandpitError{msg: "the conversation is not complete: " + src.err.Error(), hint: "Run the command again."}
	}
	return err
}

func (a *app) historyExportCmd() *cobra.Command {
	var output string
	var files bool
	cmd := &cobra.Command{
		Use:   "export ID",
		Short: "Write a conversation to a file",
		Long: `Export writes a conversation as Markdown, or with --files the files of the
agent as a tar archive. The archive has the paths of the files in the home
folder of the agent, for example .claude/projects/...

The content comes from a sandbox, so it is untrusted, and it can have
secrets. Read it before you share it. Your own agent on this computer never
reads the history. When you extract the archive in your home folder, your
agent can open the conversation and see its text as earlier messages.`,
		Example: `  sandpit history export 3f9a2c41d0be -o conversation.md
  sandpit history export 3f9a2c41d0be --files -o conversation.tar`,
		Args: exactArgs(1, "one conversation ID"),
		RunE: func(cmd *cobra.Command, args []string) error {
			stdout := output == "" || output == "-"
			if files && stdout && a.term.StdoutIsTerminal() {
				return usagef(cmd, "the archive cannot go to a terminal; give a file, for example: -o conversation.tar")
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			get := c.HistoryTranscript
			if files {
				get = c.HistoryFiles
			}
			body, err := get(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if stdout {
				return a.copyConversation(a.out, body)
			}
			// Only the user can read the file, because a conversation can
			// have secrets.
			f, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				body.Close()
				if errors.Is(err, os.ErrExist) {
					return &cmdError{msg: "the file " + clean(output) + " exists", hint: "Remove it first, or give another name."}
				}
				return &cmdError{msg: err.Error()}
			}
			err = a.copyConversation(f, body)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				_ = os.Remove(output)
				return err
			}
			a.infof("Wrote %s.", clean(output))
			return nil
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "", "the file to write (default: stdout); an existing file is an error")
	cmd.Flags().BoolVar(&files, "files", false, "write the files of the agent as a tar archive")
	return cmd
}

func (a *app) historyRestoreCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "restore ID NAME",
		Short: "Copy a conversation to a sandbox",
		Long: `Restore copies a conversation to the sandbox NAME, so that its agent can
continue it. The sandbox must have the same agent. Restore starts the
sandbox when it is stopped. It never replaces a conversation of the sandbox.

The text of the conversation comes from another sandbox. When that sandbox
read something bad, for example a web page with instructions for the agent,
the text is in the conversation too.

For a new sandbox, "sandpit run AGENT --continue" does this in one step.`,
		Example: `  sandpit history restore 3f9a2c41d0be claude-my-app`,
		Args:    exactArgs(2, "a conversation ID and a sandbox NAME"),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			sb, err := c.GetSandbox(ctx, args[1])
			if err != nil {
				return err
			}
			if sb, err = a.ensureRunning(ctx, c, sb); err != nil {
				return err
			}
			if err := c.RestoreHistory(ctx, args[0], sb.Id); err != nil {
				return err
			}
			a.infof("Sandbox %s has the conversation. To open it, use the command of the agent, for example /resume.", clean(sb.Name))
			return nil
		},
	}
}

func (a *app) historyRmCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "rm ID...",
		Aliases: []string{"remove"},
		Short:   "Remove conversations from the history",
		Long: `Rm removes conversations from the history. It does not change a sandbox. When
the sandbox of a conversation still exists, its next stop copies the
conversation again. To stop the copies, set history.keep: false in
settings.yaml.`,
		Args: minArgs(1, "one or more conversation IDs"),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			return a.each(args, func(id string) error {
				if err := c.RemoveHistory(cmd.Context(), id); err != nil {
					return err
				}
				fmt.Fprintln(a.out, clean(id))
				return nil
			})
		},
	}
}

func (a *app) historyPruneCmd() *cobra.Command {
	var f historyFilter
	var older string
	var all, force, dryRun bool
	cmd := &cobra.Command{
		Use:   "prune",
		Short: "Remove many conversations from the history",
		Long: `Prune removes the conversations that match all the options that you give. It
shows their number and asks first. With --all and no other option, it
removes all conversations.

Sandpit also removes conversations by itself: those that did not change for
history.max_age (30 days), and the oldest ones when the history is larger
than history.max_size (1 GiB).`,
		Example: `  sandpit history prune --older-than 7d
  sandpit history prune --workspace . --dry-run
  sandpit history prune --all`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if f.empty() && older == "" && !all {
				return usagef(cmd, "tell which conversations to remove, for example --older-than 7d, or give --all")
			}
			var age time.Duration
			if older != "" {
				var err error
				if age, err = parseAge(older); err != nil {
					return usagef(cmd, "--older-than: %v", err)
				}
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			list, err := a.listHistory(cmd, c, &f)
			if err != nil {
				return err
			}
			old := []api.HistoryEntry{}
			var size int64
			for _, e := range list {
				if older == "" || time.Since(e.UpdatedAt) > age {
					old = append(old, e)
					size += e.SizeBytes
				}
			}
			if len(old) == 0 {
				a.infof("No conversations to remove.")
				return nil
			}
			if !force && !dryRun {
				q := fmt.Sprintf("Remove %s (%s) from the history?", plural(len(old), "conversation"), humanSize(size))
				if err := a.confirm(q, "sandpit history prune -f (with the same options)"); err != nil {
					return err
				}
			}
			ids := make([]string, len(old))
			for i, e := range old {
				ids[i] = e.Id
			}
			err = a.each(ids, func(id string) error {
				if !dryRun {
					if err := c.RemoveHistory(cmd.Context(), id); err != nil && !client.IsNotFound(err) {
						return err
					}
				}
				fmt.Fprintln(a.out, clean(id))
				return nil
			})
			if dryRun {
				a.infof("This was a dry run. Sandpit removed nothing. %s have %s.", plural(len(old), "conversation"), humanSize(size))
			}
			return err
		},
	}
	fs := cmd.Flags()
	f.register(fs)
	fs.StringVar(&older, "older-than", "", "only the conversations that did not change for this time, for example 7d or 12h")
	fs.BoolVar(&all, "all", false, "remove all conversations that match the other options")
	fs.BoolVarP(&force, "force", "f", false, "do not ask for a confirmation")
	fs.BoolVar(&dryRun, "dry-run", false, "only show the IDs of the conversations")
	return cmd
}

// maxAgeDays is the largest number of days of parseAge.
const maxAgeDays = 36500

// parseAge reads a time such as 7d, 12h or 90m.
func parseAge(s string) (time.Duration, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if n, ok := strings.CutSuffix(s, "d"); ok {
		if days, err := strconv.Atoi(n); err == nil && days >= 0 && days <= maxAgeDays {
			return time.Duration(days) * 24 * time.Hour, nil
		}
	} else if d, err := time.ParseDuration(s); err == nil && d >= 0 {
		return d, nil
	}
	return 0, errors.New("use a time such as 7d or 12h")
}

// continueArgs are the arguments after the start command of an agent that
// open its last conversation in the working folder.
var continueArgs = map[string][]string{
	"claude":  {"--continue"},
	"codex":   {"resume", "--last"},
	"gemini":  {"--resume", "latest"},
	"copilot": {"--continue"},
}

// planContinue finds the last conversation of the workspace and the agent of
// req, which makes a new sandbox, and adds the arguments that open it. It
// returns nil when there is none, and tells the user so.
func (a *app) planContinue(ctx context.Context, c *client.Client, req *api.SandboxCreate) (*api.HistoryEntry, error) {
	args, ok := continueArgs[req.Agent]
	switch {
	case !ok || req.Kits != nil && len(*req.Kits) > 0:
		return nil, &cmdError{msg: "Sandpit keeps no conversations for this sandbox", hint: "Run the command without --continue. The history has the conversations of claude, codex, gemini and copilot in sandboxes with no kits."}
	case req.Workspace == nil:
		return nil, &cmdError{msg: "--continue needs a workspace folder", hint: "Find the conversation with: sandpit history ls. Then copy it to a sandbox with: sandpit history restore ID NAME"}
	case req.Worktree != nil:
		return nil, &cmdError{msg: "--continue does not work with --worktree, because a new worktree has no conversations"}
	}
	list, err := c.ListHistory(ctx, &api.ListHistoryParams{Workspace: req.Workspace, Agent: &req.Agent})
	if err != nil {
		return nil, err
	}
	for _, e := range list {
		if !e.CanContinue {
			continue
		}
		given := []string{}
		if req.AgentArgs != nil {
			given = *req.AgentArgs
		}
		req.AgentArgs = ptr(append(append([]string{}, args...), given...))
		title := termtext.OneLine(str(e.Title), historyTitleLen)
		if title == "" {
			title = clean(e.Id)
		}
		a.infof("Continuing the conversation %q of sandbox %s (%s).", title, clean(e.Sandbox), ago(e.UpdatedAt))
		return &e, nil
	}
	a.infof("The history has no conversation of %s for this folder. The agent starts a new one.", req.Agent)
	return nil, nil
}

// restoreLast copies the conversation of planContinue to its new sandbox.
func (a *app) restoreLast(ctx context.Context, c *client.Client, e *api.HistoryEntry, sb *api.Sandbox) error {
	err := c.RestoreHistory(ctx, e.Id, sb.Id)
	if err == nil {
		return nil
	}
	// The arguments of the new sandbox ask for a conversation that it does
	// not have.
	return &sandpitError{
		msg:  "cannot copy the conversation to sandbox " + clean(sb.Name) + ": " + err.Error(),
		hint: "Remove the new sandbox (sandpit rm -f " + clean(sb.Name) + "), then run the command again, or run it without --continue.",
	}
}

// historyAfterRemove tells how many conversations of a removed sandbox stay
// in the history. With forget, it removes them. id is the ID of the sandbox.
func (a *app) historyAfterRemove(ctx context.Context, c *client.Client, id, name string, forget bool) error {
	if id == "" {
		return nil
	}
	list, err := c.ListHistory(ctx, &api.ListHistoryParams{Sandbox: &id})
	if err != nil {
		if !forget || client.IsNotFound(err) || client.IsNotImplemented(err) {
			return nil // An earlier daemon has no history.
		}
		return err
	}
	if !forget {
		if len(list) > 0 {
			verb := "stay"
			if len(list) == 1 {
				verb = "stays"
			}
			a.infof("%s of %s %s in the history. To see them, run: sandpit history ls --sandbox %s", plural(len(list), "conversation"), clean(name), verb, clean(id))
		}
		return nil
	}
	for _, e := range list {
		if err := c.RemoveHistory(ctx, e.Id); err != nil && !client.IsNotFound(err) {
			return err
		}
	}
	return nil
}
