package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/envfile"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/shellquote"
)

// envFileFlags are the flags that select an environment file and its values.
// All the env commands have them.
type envFileFlags struct {
	file    string
	args    []string
	noLocal bool
	// lookup loads the file only to find its sandboxes.
	lookup bool
}

// add adds the flags to cmd. A command that uses -f for something else has
// only --file.
func (o *envFileFlags) add(cmd *cobra.Command, short bool) {
	fs := cmd.Flags()
	name := ""
	if short {
		name = "f"
	}
	fs.StringVarP(&o.file, "file", name, "", "path of the environment file (default: sandpit.yaml in this folder or in a parent folder)")
	fs.StringArrayVar(&o.args, "arg", nil, "value NAME=VALUE of an argument of the file (repeatable)")
	fs.BoolVar(&o.noLocal, "no-local", false, "ignore the local file, for example sandpit.local.yaml")
}

// load returns the options of envfile.LoadWith.
func (o *envFileFlags) load(cmd *cobra.Command) (envfile.LoadOptions, error) {
	out := envfile.LoadOptions{NoLocal: o.noLocal, Lookup: o.lookup, Args: map[string]string{}}
	for _, kv := range o.args {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return out, usagef(cmd, "bad --arg %q: use NAME=VALUE", k)
		}
		if _, twice := out.Args[k]; twice {
			return out, usagef(cmd, "the argument %s has two values", k)
		}
		out.Args[k] = v
	}
	return out, nil
}

// hint returns the flags for the command line of a hint. It has no value of
// an argument whose name is the one of a secret.
func (o *envFileFlags) hint(extra string) string {
	parts := []string{extra}
	if o.noLocal {
		parts = append(parts, "--no-local")
	}
	for _, kv := range o.args {
		if k, _, _ := strings.Cut(kv, "="); envfile.SecretName(k) {
			kv = k + "=VALUE"
		}
		parts = append(parts, "--arg "+shellquote.Word(kv))
	}
	return strings.Join(parts, " ")
}

// lockEnv takes the lock of the environment file f, so that two env up
// commands never make the same sandbox or run the same setup lines. The
// second command waits until the first one ends.
func (a *app) lockEnv(ctx context.Context, f *envfile.File) (func(), error) {
	p, err := a.d.Paths()
	if err != nil {
		return nil, &sandpitError{msg: "cannot find the runtime folder for the lock of the environment file: " + err.Error()}
	}
	if err := paths.MakeDir(p.RuntimeDir); err != nil {
		return nil, &sandpitError{msg: "cannot make the runtime folder for the lock of the environment file: " + err.Error()}
	}
	sum := sha256.Sum256([]byte(f.Path))
	file := filepath.Join(p.RuntimeDir, "env-"+hex.EncodeToString(sum[:8])+".lock")
	unlock, err := lockFile(ctx, file, func() {
		a.infof("Another sandpit env up works on %s. This command waits until it ends.", clean(f.Path))
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &sandpitError{msg: "cannot take the lock of the environment file: " + err.Error()}
	}
	return unlock, nil
}

// envSandbox returns the name of the sandbox of the entry key.
func (a *app) envSandbox(cmd *cobra.Command, o *envFileFlags, key string) (string, error) {
	if err := a.refuseRemoteEnv(cmd); err != nil {
		return "", err
	}
	o.lookup = true
	f, err := a.loadEnvFile(cmd, o, []string{key})
	if err != nil {
		return "", err
	}
	c, err := a.client()
	if err != nil {
		return "", err
	}
	sb, err := envfile.FindSandbox(cmd.Context(), c, f, key)
	if err != nil {
		return "", envError(err)
	}
	if sb == nil {
		return "", &cmdError{msg: "the entry " + key + " of " + clean(f.Path) + " has no sandbox", hint: "Run: " + envCommand("up", f, o.file != "", []string{key}, "", false)}
	}
	return sb.Name, nil
}

// completeEnvKey completes the first argument with the keys of the file.
func (a *app) completeEnvKey(o *envFileFlags) cobra.CompletionFunc {
	return func(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
		if len(args) > 0 {
			return nil, cobra.ShellCompDirectiveDefault
		}
		l := *o
		l.lookup = true
		f, err := a.loadEnvFile(cmd, &l, nil)
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		return f.Keys(), cobra.ShellCompDirectiveNoFileComp
	}
}

// envExecCmd is execCmd for an entry of an environment file.
func (a *app) envExecCmd() *cobra.Command {
	var o envFileFlags
	cmd := a.execCmd()
	cmd.Use = "exec [-i] [-t] [-d] [-e K=V] [-w DIR] [-u USER] [-f FILE] KEY [--] CMD [ARGS...]"
	cmd.Short = "Run a command in the sandbox of an entry"
	cmd.Long = `Exec runs a command in the sandbox of the entry KEY of an environment file,
and returns its exit code. It is sandpit exec with the key of the entry in
place of the name of the sandbox. Put the options before KEY.

If the sandbox does not run, exec starts it first. If the entry has no
sandbox, exec stops with an error: run sandpit env up first.`
	cmd.Example = `  sandpit env exec web -- npm test
  sandpit env exec -it web -- bash`
	cmd.Args = minArgs(2, "the KEY of an entry and a command")
	cmd.ValidArgsFunction = a.completeEnvKey(&o)
	run := cmd.RunE
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		name, err := a.envSandbox(cmd, &o, args[0])
		if err != nil {
			return err
		}
		return run(cmd, append([]string{name}, args[1:]...))
	}
	o.add(cmd, true)
	return cmd
}

// envLogsCmd is logsCmd for an entry of an environment file.
func (a *app) envLogsCmd() *cobra.Command {
	var o envFileFlags
	cmd := a.logsCmd()
	cmd.Use = "logs KEY"
	cmd.Short = "Show the logs of the sandbox of an entry"
	cmd.Long = `Logs shows the output of the agent and the helper log of the sandbox of the
entry KEY of an environment file. It is sandpit logs with the key of the
entry in place of the name of the sandbox. In this command, -f is --follow:
give an environment file with --file.`
	cmd.Example = `  sandpit env logs web
  sandpit env logs web --follow --tail 20`
	cmd.Args = exactArgs(1, "the KEY of an entry")
	cmd.ValidArgsFunction = a.completeEnvKey(&o)
	run := cmd.RunE
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		name, err := a.envSandbox(cmd, &o, args[0])
		if err != nil {
			return err
		}
		return run(cmd, []string{name})
	}
	o.add(cmd, false)
	return cmd
}
