package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/envfile"
)

// initCmd is sandpit init: it writes a first sandpit.yaml.
func (a *app) initCmd() *cobra.Command {
	var (
		agent         string
		force, stdout bool
	)
	cmd := &cobra.Command{
		Use:   "init [--agent AGENT] [DIR]",
		Short: "Write a first sandpit.yaml for a project",
		Long: `Init looks at the project in DIR (by default the current folder) and writes a
sandpit.yaml file with comments. It finds the languages, the package managers,
the services and the ports of a compose file, and a devcontainer.json file.
Init reads files of the project and runs nothing.

The new file does not open the network. The hosts that the package managers
use are in a comment, and you decide about them. Ports get only the loopback
address of this computer.

For Go, PHP, Ruby, Java and Rust, the file selects the base template full,
because the default template does not have these languages.

Examine the file, change it, and then run sandpit env up.

Init does not replace a file that exists. To replace it, use --force. To see
the text and write no file, use --stdout.`,
		Example: `  sandpit init
  sandpit init --agent codex ~/src/api
  sandpit init --stdout`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if a.remote() {
				return usagef(cmd, "init writes a file on this computer; run it on the server")
			}
			dir := "."
			if len(args) > 0 {
				dir = args[0]
			}
			dir, err := a.absPath(dir)
			if err != nil {
				return err
			}
			if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
				return &cmdError{msg: fmt.Sprintf("%s is not a folder", clean(dir))}
			}
			agent = agentName(agent)
			found := envfile.Look(dir)
			text := found.Draft(agent)
			if _, err := envfile.Parse(filepath.Join(dir, envfile.FileName), text); err != nil {
				return usagef(cmd, "bad --agent %q", agent)
			}
			if stdout {
				_, err := a.out.Write(text)
				return err
			}
			file := filepath.Join(dir, envfile.FileName)
			flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
			if force {
				// Remove the old name first, so that init never writes
				// through a symbolic link.
				if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return &cmdError{msg: err.Error()}
				}
			}
			f, err := os.OpenFile(file, flags, 0o644)
			if errors.Is(err, fs.ErrExist) {
				return &cmdError{msg: clean(file) + " exists already", hint: "To see what init writes, use --stdout. To replace the file, use --force."}
			}
			if err != nil {
				return &cmdError{msg: err.Error()}
			}
			_, werr := f.Write(text)
			if err := errors.Join(werr, f.Close()); err != nil {
				return &cmdError{msg: err.Error()}
			}
			if len(found.Tools) > 0 {
				a.infof("Found: %s.", strings.Join(found.Tools, ", "))
			}
			if len(found.Services) > 0 {
				a.infof("Services of the compose file: %s.", oneLine(strings.Join(found.Services, ", ")))
			}
			if found.Devcontainer != "" {
				a.infof("Dev container: %s.", oneLine(found.Devcontainer))
			}
			a.infof("Wrote %s. Examine it, then run: sandpit env up", clean(file))
			return nil
		},
	}
	fs := cmd.Flags()
	fs.StringVar(&agent, "agent", "claude", "agent of the sandbox")
	fs.BoolVar(&force, "force", false, "replace a sandpit.yaml that exists")
	fs.BoolVar(&stdout, "stdout", false, "write the text to stdout, and write no file")
	return cmd
}

// envSchemaCmd prints the JSON schema of an environment file.
func (a *app) envSchemaCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "schema",
		Short: "Print the JSON schema of sandpit.yaml",
		Long: `Schema prints the JSON schema of an environment file. An editor uses it to
complete the keys and to show errors. An editor with the YAML language server
finds the schema with this line at the start of the file:

  # yaml-language-server: $schema=` + envfile.SchemaURL + `

The file of sandpit init has this line. With no network, write the schema to a
file and give its path in the line.`,
		Example: `  sandpit env schema > sandpit.schema.json`,
		Args:    noArgs,
		RunE: func(*cobra.Command, []string) error {
			_, err := a.out.Write(envfile.Schema)
			return err
		},
	}
}
