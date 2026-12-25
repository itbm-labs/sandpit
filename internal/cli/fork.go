package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// forkOpts are the options of sandpit fork.
type forkOpts struct {
	checkpoint, workspace, worktree string
	start                           bool
}

func (a *app) forkCmd() *cobra.Command {
	var o forkOpts
	cmd := &cobra.Command{
		Use:   "fork SANDBOX [NAME]",
		Short: "Make a new sandbox from the state of a sandbox",
		Long: `Fork makes the sandbox NAME with a copy of the disk of the sandbox SANDBOX.
The two sandboxes are then independent. SANDBOX does not change, and it can
run on. The default name is SANDBOX-fork.

The fork gets the agent, the mode, the backend, the resources, the mounts,
the network rules and the kits of SANDBOX. It does not get the published
ports, the kit volumes, and the secrets and the MCP servers that only SANDBOX
has. Fork shows a warning for each of these.

In direct and review mode, the fork uses the same host folder as SANDBOX. In
direct mode, the two agents then change the same files. To give the fork its
own files, use one of these options:

  --worktree BRANCH   Make a Git worktree with the new branch BRANCH, and
                      copy the files of the workspace to it.
  --workspace DIR     Copy the files of the workspace to the new folder DIR.
                      The copy has no Git repository.

The copy has the changes that are not in a commit, but not the files that Git
ignores, for example node_modules. The new workspace has another path in the
sandbox. Some agents keep their conversations for each path, so the fork can
start with no earlier conversation.

With --checkpoint, the fork starts from a checkpoint of SANDBOX and not from
its state of now.`,
		Example: `  sandpit fork claude-my-app
  sandpit fork claude-my-app try-sqlite --worktree try-sqlite --start
  sandpit fork claude-my-app old --checkpoint before-refactor`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) < 1 || len(args) > 2 {
				return usagef(cmd, "%s takes a SANDBOX and an optional NAME", cmd.CommandPath())
			}
			return nil
		},
		ValidArgsFunction: a.completeFirstSandbox,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := ""
			if len(args) > 1 {
				if name = args[1]; strings.TrimSpace(name) == "" {
					return usagef(cmd, "the NAME of the fork must not be empty")
				}
				if err := checkNewName(cmd, name); err != nil {
					return err
				}
			}
			return a.forkSandbox(cmd, args[0], name, o)
		},
	}
	fs := cmd.Flags()
	fs.StringVar(&o.checkpoint, "checkpoint", "", "start from this checkpoint of SANDBOX: an ID, a name or latest (default: the state of now)")
	fs.StringVar(&o.workspace, "workspace", "", "copy the files of the workspace to this new or empty host folder, and use it as the workspace of the fork")
	fs.StringVar(&o.worktree, "worktree", "", "make a Git worktree with a new branch of this name, copy the files of the workspace to it, and use it as the workspace of the fork")
	fs.BoolVar(&o.start, "start", false, "start the fork")
	_ = cmd.RegisterFlagCompletionFunc("checkpoint", func(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
		if len(args) == 0 {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		return a.checkpointKeys(cmd, args[0], nil)
	})
	return cmd
}

// forkSandbox runs sandpit fork.
func (a *app) forkSandbox(cmd *cobra.Command, source, name string, o forkOpts) error {
	fs := cmd.Flags()
	if o.workspace != "" && o.worktree != "" {
		return usagef(cmd, "give --workspace or --worktree, not both")
	}
	// An empty value is probably a shell variable with no value. It must not
	// give a fork that shares the folder with the source.
	for _, f := range []struct{ name, value string }{{"checkpoint", o.checkpoint}, {"workspace", o.workspace}, {"worktree", o.worktree}} {
		if flagChanged(fs, f.name) && strings.TrimSpace(f.value) == "" {
			return usagef(cmd, "--%s must not be empty", f.name)
		}
	}
	req := api.SandboxFork{}
	if name != "" {
		req.Name = &name
	}
	if o.checkpoint != "" {
		req.Checkpoint = &o.checkpoint
	}
	if o.worktree != "" {
		req.Worktree = &o.worktree
	}
	if o.start {
		req.Start = ptr(true)
	}
	if o.workspace != "" {
		var dir string
		var err error
		if a.remote() {
			dir, err = serverPath(cmd, "--workspace", o.workspace)
		} else {
			dir, err = a.absPath(o.workspace)
		}
		if err != nil {
			return err
		}
		req.Workspace = &dir
	}
	c, err := a.client()
	if err != nil {
		return err
	}
	a.infof("Making a fork of sandbox %s...", clean(source))
	op, err := a.runCheckpointOp(cmd.Context(), c, "fork", source, func(ctx context.Context) (*api.Operation, error) {
		return c.ForkSandbox(ctx, source, req)
	})
	if err != nil {
		return err
	}
	sb := op.Sandbox
	if sb == nil {
		return &sandpitError{msg: "the daemon did not return the new sandbox", hint: "Look for it with: sandpit ls -a"}
	}
	a.showWarnings(sb)
	return a.printFork(sb, o)
}

// printFork shows the new sandbox of a fork.
func (a *app) printFork(sb *api.Sandbox, o forkOpts) error {
	if err := a.printSandbox(sb, "created"); err != nil || a.jsonOut() || a.quiet {
		return err
	}
	switch ws := str(sb.Workspace); {
	case o.worktree != "" && ws != "":
		a.infof("Its workspace is the Git worktree %s with the branch %s.", clean(ws), clean(o.worktree))
	case o.workspace != "" && ws != "":
		a.infof("Its workspace is %s.", clean(ws))
	}
	if sb.Clone != nil {
		a.cloneNotes(sb)
	}
	a.infof("To work in it, run: sandpit attach %s", clean(sb.Name))
	return nil
}

// forkText returns the "Forked from" row of inspect.
func forkText(f *api.ForkSource) string {
	if cp := str(f.Checkpoint); cp != "" {
		return fmt.Sprintf("%s (%s), checkpoint %s", f.Name, f.Id, cp)
	}
	return fmt.Sprintf("%s (%s)", f.Name, f.Id)
}

// checkpointsText returns the "Checkpoints" row of inspect.
func checkpointsText(sb *api.Sandbox) string {
	n := derefInt(sb.Checkpoints)
	if n <= 0 {
		return ""
	}
	return fmt.Sprintf("%d (see them with: sandpit checkpoint ls %s)", n, sb.Name)
}
