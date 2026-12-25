package cli

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/editor"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// This file has the commands of "sandpit editor" (package editor). They
// open a sandbox in an editor over SSH, and they set up ssh for each other
// program that uses it. ssh connects to the guest agent
// through the daemon API, with "sandpit editor proxy NAME" as the
// ProxyCommand.

// exitProxyFailed is the exit code of "sandpit editor proxy" for an error,
// as for ssh.
const exitProxyFailed = 255

// editorEntryJSON is an entry of sandpit editor for --format json.
type editorEntryJSON struct {
	Alias   string `json:"alias"`
	Sandbox string `json:"sandbox"`
	Host    string `json:"host,omitempty"`
	User    string `json:"user"`
	HostKey string `json:"host_key"`
}

func entryJSON(e editor.Entry) editorEntryJSON {
	return editorEntryJSON{Alias: e.Alias, Sandbox: e.Sandbox, Host: e.Host, User: e.User, HostKey: e.HostKey}
}

func (a *app) editorCmd() *cobra.Command {
	cmd := groupCmd("editor", "Open sandboxes in VS Code, Cursor, Zed and other editors, and set up SSH")
	cmd.Long = `Editor connects VS Code, Cursor, Zed and similar editors to sandboxes over
SSH. The editor runs its server and its extensions in the sandbox, not on
this computer. Other programs that read ~/.ssh/config, for example
JetBrains Gateway and Neovim, can use the same SSH hosts.

The guest agent of the sandbox is the SSH server. ssh connects to it
through the daemon API with "sandpit editor proxy", so no network port
opens on this computer or in the sandbox. ssh checks the host key of the
sandbox, which comes from the daemon. ssh sends no key and no password,
and it does not forward your SSH agent.

Sandpit writes one SSH host entry for each sandbox into its own SSH
configuration file, in the folder ssh of the Sandpit configuration folder.
The host alias is NAME.sandpit for the local daemon, and
NAME.HOST-XXXXXXXX.sandpit for another daemon. The file also has an entry
for the sandboxes that you make later, so you run setup only one time.
Your ~/.ssh/config gets one Include line for the file of Sandpit. Sandpit asks before it adds the
line. Sandpit does not change a ~/.ssh/config that is a symbolic link: it
shows the line to add.`
	cmd.Example = `  sandpit editor open claude-my-app
  sandpit editor open claude-my-app --editor cursor --path /home/agent/workspace/docs
  sandpit editor setup --yes
  ssh claude-my-app.sandpit`
	cmd.AddCommand(a.editorOpenCmd(), a.editorSetupCmd(), a.editorConfigCmd(), a.editorProxyCmd(), a.editorRemoveCmd())
	return cmd
}

// editorOpenOptions are the options of "sandpit editor open".
type editorOpenOptions struct {
	// editor is a name of editor.Editors, or "" for the automatic choice.
	editor string
	// path is the guest folder to open, or "" for the working folder of
	// the sandbox.
	path string
	// yes adds the Include line with no question.
	yes bool
}

func (a *app) editorOpenCmd() *cobra.Command {
	var o editorOpenOptions
	cmd := &cobra.Command{
		Use:   "open NAME",
		Short: "Open a sandbox in VS Code, Cursor, Zed or another editor",
		Long: `Open opens a sandbox in one of these editors:
` + editorList() + `
Open does these steps:
  1. It writes the SSH host entry and the host key of the sandbox.
  2. It adds the Include line to ~/.ssh/config, after a question. With
     --yes, it does not ask. With --no-input, or with no terminal, it stops
     and shows the command that adds the line.
  3. It starts the sandbox if the sandbox is stopped.
  4. It shows a warning if the editor does not have its SSH extension.
  5. It shows a warning if the network policy of the sandbox does not allow
     the hosts from which the editor downloads its server into the
     sandbox. The warning shows the commands that allow the hosts.
  6. It opens the working folder of the sandbox in the editor. Use --path
     to open another folder in the sandbox. The folder must exist.

With no --editor, open uses the first editor of the list that is on this
computer.`,
		Example: `  sandpit editor open claude-my-app
  sandpit editor open claude-my-app --editor cursor --yes`,
		Args:              exactArgs(1, "one sandbox NAME"),
		ValidArgsFunction: a.completeSandboxes,
		RunE: func(cmd *cobra.Command, args []string) error {
			if o.editor != "" {
				if _, ok := editor.Lookup(o.editor); !ok {
					return usagef(cmd, "unknown editor %q: use %s", o.editor, editor.NameList())
				}
			}
			if o.path != "" && !strings.HasPrefix(o.path, "/") {
				return usagef(cmd, "--path %q is not an absolute folder in the sandbox, for example /home/agent/workspace", o.path)
			}
			return a.editorOpen(cmd.Context(), args[0], o)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.editor, "editor", "", "the editor: "+editor.NameList()+"; the default is the first of these on this computer")
	f.StringVar(&o.path, "path", "", "the folder in the sandbox to open (default: the working folder of the sandbox)")
	f.BoolVarP(&o.yes, "yes", "y", false, "add the Include line to ~/.ssh/config with no question")
	_ = cmd.RegisterFlagCompletionFunc("editor", completeEditors)
	return cmd
}

// editorList returns the editors for the help: the name, the title and the
// SSH extension of each one.
func editorList() string {
	var b strings.Builder
	for _, e := range editor.Editors {
		ext := "SSH is built in"
		if e.RemoteExtension != "" {
			ext = "with the extension " + e.RemoteExtension
		}
		fmt.Fprintf(&b, "  - %s: %s, %s\n", e.Name, e.Title, ext)
	}
	return b.String()
}

// completeEditors completes the names of the editors.
func completeEditors(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return editor.Names(), cobra.ShellCompDirectiveNoFileComp
}

// checkEditorFolder checks that the folder of --path exists in a sandbox
// that runs. An editor opens a missing folder with no useful message. When
// the check itself fails, the editor opens.
func (a *app) checkEditorFolder(ctx context.Context, c *client.Client, sandbox, folder string) error {
	folder = path.Clean(folder) // as editor.FolderURI does
	hdr, err := c.Stat(ctx, sandbox, folder, true)
	switch {
	case client.IsNotFound(err):
		return &cmdError{msg: fmt.Sprintf("the folder %s does not exist in sandbox %s", clean(folder), clean(sandbox)),
			hint: "Give a folder that exists, or make it with: " + a.sandpitCmd("exec "+sandbox+" -- mkdir -p FOLDER")}
	case err != nil:
		if ctx.Err() != nil {
			return err
		}
		a.warnf("cannot check the folder %s in sandbox %s: %s", clean(folder), clean(sandbox), clean(err.Error()))
	case hdr.Typeflag != tar.TypeDir:
		return &cmdError{msg: fmt.Sprintf("%s in sandbox %s is not a folder", clean(folder), clean(sandbox)),
			hint: "Give the folder of the file with --path."}
	}
	return nil
}

// editorOpen opens the sandbox name in an editor. See editorOpenCmd.
func (a *app) editorOpen(ctx context.Context, name string, o editorOpenOptions) error {
	c, err := a.client()
	if err != nil {
		return err
	}
	sb, err := c.GetSandbox(ctx, name)
	if err != nil {
		return err
	}
	if sb.Helper != nil {
		return &sandpitError{msg: fmt.Sprintf("%s is a helper sandbox of the MCP gateway: it cannot open in an editor", clean(sb.Name))}
	}
	ed, prog, err := a.editorFinder().Find(o.editor)
	if errors.Is(err, editor.ErrNoEditor) {
		if zed, p, zerr := a.editorFinder().Find("zed"); zerr == nil {
			ed, prog, err = zed, p, nil
		}
	}
	if err != nil {
		return &sandpitError{msg: err.Error(), hint: "Install one of the editors, for example VS Code, Cursor or Zed, and make sure that its command-line program is in PATH. For another program, use ssh: " + a.sandpitCmd("editor setup")}
	}
	files, err := a.editorFiles()
	if err != nil {
		return err
	}
	e, ep, err := a.editorEntry(ctx, c, sb.Name)
	if err != nil {
		return err
	}
	folder := o.path
	if folder == "" && ep.Workdir != nil {
		folder = *ep.Workdir
	}
	if folder == "" && sb.Workdir != nil {
		folder = *sb.Workdir
	}
	if folder == "" {
		return &sandpitError{msg: fmt.Sprintf("sandbox %s has no working folder", clean(sb.Name)), hint: "Give the folder to open with --path."}
	}
	uri, err := ed.URI(e.Alias, folder)
	if err != nil {
		return &sandpitError{msg: err.Error(), hint: "Give another folder with --path."}
	}
	if err := a.writeEditorEntries(files, []editor.Entry{e}); err != nil {
		return err
	}
	if err := a.editorInclude(files, o.yes, a.sandpitCmd("editor setup --yes")); err != nil {
		return err
	}
	if _, err := a.ensureRunning(ctx, c, sb); err != nil {
		return err
	}
	if o.path != "" {
		if err := a.checkEditorFolder(ctx, c, sb.Name, folder); err != nil {
			return err
		}
	}
	runner := a.editorRunner()
	if has, known, err := editor.HasExtension(ctx, runner, prog, ed); err == nil && known && !has {
		a.warnf("%s does not have the extension %s, so it cannot open a folder over SSH. Install the extension, for example with: %s --install-extension %s",
			ed.Title, ed.RemoteExtension, ed.Command, ed.RemoteExtension)
	}
	if blocked, err := editor.BlockedServerHosts(ctx, c, sb.Name, ed); err == nil && len(blocked) > 0 {
		a.warnServerHosts(ed, sb.Name, blocked)
	}
	if err := editor.Launch(ctx, prog, uri, runner); err != nil {
		return &sandpitError{msg: err.Error()}
	}
	if a.jsonOut() {
		return a.printJSON(map[string]string{"sandbox": sb.Name, "alias": e.Alias, "editor": ed.Name, "uri": uri})
	}
	a.infof("Opened %s in %s. The SSH host is %s.", clean(sb.Name), ed.Title, e.Alias)
	return nil
}

// warnServerHosts shows the hosts of the editor server that the policy of
// the sandbox does not allow, and the commands that allow them.
func (a *app) warnServerHosts(ed editor.Editor, sandbox string, blocked []string) {
	var b strings.Builder
	fmt.Fprintf(&b, "the network policy of sandbox %s does not allow %s on port 443 with no question. %s downloads its server from these hosts into the sandbox. To allow the hosts, run:",
		clean(sandbox), strings.Join(blocked, " and "), ed.Title)
	for _, cmd := range editor.AllowCommands(sandbox, blocked) {
		b.WriteString("\n  " + a.sandpitCmd(strings.TrimPrefix(cmd, "sandpit ")))
	}
	if ed.LocalDownloadSetting != "" {
		fmt.Fprintf(&b, "\nOr set %s to %s in %s: then %s downloads the server on this computer and copies it into the sandbox.",
			ed.LocalDownloadSetting, ed.LocalDownload, ed.Title, ed.Title)
	}
	a.warnf("%s", b.String())
}

// editorEntry makes the entry of the sandbox name from its SSH endpoint.
func (a *app) editorEntry(ctx context.Context, c *client.Client, name string) (editor.Entry, *api.SSHEndpoint, error) {
	cli, err := a.cliPath()
	if err != nil {
		return editor.Entry{}, nil, err
	}
	ep, err := c.SandboxSSH(ctx, name)
	if err != nil {
		return editor.Entry{}, nil, err
	}
	e, err := editor.NewEntry(a.editorHost(), name, ep.User, ep.HostKey, cli)
	if err != nil {
		return editor.Entry{}, nil, &sandpitError{msg: fmt.Sprintf("sandbox %s: %v", clean(name), err)}
	}
	return e, ep, nil
}

// writeEditorEntries writes entries into the SSH files of sandpit editor.
func (a *app) writeEditorEntries(files editor.Files, entries []editor.Entry) error {
	a.warnSavedHost()
	err := editor.WriteEntries(files, entries)
	var ae *editor.AliasInUseError
	switch {
	case errors.As(err, &ae):
		return &sandpitError{msg: err.Error(), hint: a.sandpitCmd("editor setup") + " removes the entries of the sandboxes that do not exist. Run it with the --host of the other sandbox, or give one of the two sandboxes another name."}
	case err != nil:
		return &sandpitError{msg: "write the SSH files of sandpit editor: " + err.Error()}
	}
	return nil
}

// warnSavedHost warns when the daemon is a remote host that is not a saved
// host. The editor runs "sandpit editor proxy" with the URL of the host,
// and with none of the SANDPIT_* variables of this shell, so the proxy can
// find no token.
func (a *app) warnSavedHost() {
	if a.tgt.name == "" && client.IsRemoteHost(a.tgt.host) {
		a.warnf("the editor runs sandpit editor proxy with --host %s and without the SANDPIT_* variables of this shell. Save the host with sandpit host add NAME URL, and use --host NAME, so that the proxy finds the credentials of the host.", clean(a.tgt.host))
	}
}

// editorHost returns the --host value of the entries: the name of the
// saved host, "" for the local daemon, or the URL of the daemon. Call it
// after client.
func (a *app) editorHost() string {
	if a.tgt.name != "" {
		return a.tgt.name
	}
	return a.tgt.host
}

// sandpitCmd returns a sandpit command line with the --host flag of this
// command, for a hint.
func (a *app) sandpitCmd(rest string) string {
	if h := strings.TrimSpace(a.host); h != "" {
		return "sandpit --host " + h + " " + rest
	}
	return "sandpit " + rest
}

// editorFiles returns the SSH files of sandpit editor.
func (a *app) editorFiles() (editor.Files, error) {
	p, err := a.d.Paths()
	if err != nil {
		return editor.Files{}, &sandpitError{msg: err.Error()}
	}
	files := editor.DefaultFiles(p)
	if files.CLI, err = a.cliPath(); err != nil {
		return editor.Files{}, err
	}
	return files, nil
}

// editorFinder returns the finder of the editor programs.
func (a *app) editorFinder() editor.Finder {
	return editor.Finder{LookPath: a.d.LookPath, Getenv: a.d.Getenv}
}

// editorRunner returns the runner of the editor programs.
func (a *app) editorRunner() editor.Runner {
	if a.d.EditorRunner != nil {
		return a.d.EditorRunner
	}
	return editor.ExecRunner{}
}

// cliPath returns the absolute path of the sandpit program for the
// ProxyCommand. When the sandpit of PATH is the same file, it returns that
// path, because a link in PATH stays after an upgrade, and the path of
// the real file can change with the version.
func (a *app) cliPath() (string, error) {
	exe := a.d.Executable
	if exe == nil {
		exe = os.Executable
	}
	p, err := exe()
	if err == nil {
		p, err = filepath.Abs(p)
	}
	if err != nil {
		return "", &sandpitError{msg: "cannot find the path of the sandpit program: " + err.Error()}
	}
	look := a.d.LookPath
	if look == nil {
		look = exec.LookPath
	}
	if lp, err := look("sandpit"); err == nil && filepath.IsAbs(lp) && lp != p {
		a1, err1 := os.Stat(lp)
		a2, err2 := os.Stat(p)
		if err1 == nil && err2 == nil && os.SameFile(a1, a2) {
			return lp, nil
		}
	}
	return p, nil
}

// termPrompter asks a question in the terminal.
type termPrompter struct{ a *app }

func (p termPrompter) Confirm(question string) (bool, error) {
	fmt.Fprintf(p.a.errOut, "%s[y/N] ", clean(question))
	ans, err := p.a.readLine()
	if err != nil {
		return false, err
	}
	switch strings.ToLower(ans) {
	case "y", "yes":
		return true, nil
	}
	return false, nil
}

// editorInclude adds the Include line of files to ~/.ssh/config. With yes,
// it does not ask. When the CLI cannot ask (--no-input, or no terminal),
// it fails with the command retry.
func (a *app) editorInclude(files editor.Files, yes bool, retry string) error {
	userCfg, err := editor.UserConfigPath(a.d.Getenv, "")
	if err != nil {
		return &sandpitError{msg: err.Error()}
	}
	path, err := files.IncludePath()
	if err != nil {
		return &sandpitError{msg: err.Error()}
	}
	line := editor.IncludeLine(path)
	var p editor.Prompter = editor.Always{}
	if !yes {
		ok, err := editor.Included(userCfg, files)
		if err != nil {
			return &sandpitError{msg: "read " + userCfg + ": " + err.Error()}
		}
		if ok {
			return nil
		}
		if !a.canAsk() {
			return &cmdError{
				msg:  fmt.Sprintf("%s does not include the SSH configuration of sandpit editor, so the editor cannot find the sandboxes", userCfg),
				hint: fmt.Sprintf("Run: %s. Or add this line at the top of %s: %s", retry, userCfg, line),
			}
		}
		p = termPrompter{a: a}
	}
	state, err := editor.EnsureInclude(userCfg, files, p)
	if err != nil {
		return &sandpitError{msg: "change " + userCfg + ": " + err.Error()}
	}
	switch state {
	case editor.IncludeAdded:
		a.infof("Added the Include line of sandpit editor to %s.", userCfg)
	case editor.IncludeDeclined:
		a.infof("%s did not change. To connect to the sandboxes, add this line at the top of it:\n  %s", userCfg, line)
	case editor.IncludeLinked:
		a.warnf("%s is a symbolic link, so sandpit editor did not change it. Add this line at the top of the file:\n  %s", userCfg, line)
	}
	return nil
}

// editorEntries makes the entries of the sandboxes names. With no names,
// it makes the entries of all the sandboxes, except the helper sandboxes;
// then a sandbox that has no SSH endpoint gives a warning, not an error.
func (a *app) editorEntries(ctx context.Context, c *client.Client, names []string) ([]editor.Entry, error) {
	all := len(names) == 0
	if all {
		list, err := c.ListSandboxes(ctx, nil)
		if err != nil {
			return nil, err
		}
		for _, sb := range list {
			if sb.Helper == nil {
				names = append(names, sb.Name)
			}
		}
	}
	entries := make([]editor.Entry, 0, len(names))
	for _, name := range names {
		e, _, err := a.editorEntry(ctx, c, name)
		if err != nil {
			var ae *client.Error
			switch {
			case !all:
				return nil, err
			case errors.As(err, &ae) && ae.Code == client.CodeNotFound:
				// The sandbox went away after the list.
				continue
			case errors.As(err, &ae) && ae.Code == client.CodeNotImplemented:
				return nil, err
			}
			_, msg, _ := classify(err)
			a.warnf("no SSH entry for sandbox %s: %s", clean(name), clean(msg))
			continue
		}
		entries = append(entries, e)
	}
	return entries, nil
}

func (a *app) editorSetupCmd() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Write the SSH entries of all sandboxes and add the Include line",
		Long: `Setup writes the SSH host entries of all the sandboxes of the daemon, and
removes the entries of the sandboxes of the daemon that do not exist now.
The entries of other daemons stay. Then setup adds the Include line to
~/.ssh/config, after a question. With --yes, it does not ask. With
--no-input, or with no terminal, it stops and shows the command to run.

After setup, ssh and the SSH extensions of the editors can connect to each
sandbox with its host alias. On macOS and Linux, they can also connect to
a sandbox that you make later: ssh NAME.sandpit. Run setup again to show
the new sandboxes in the host list of an editor.`,
		Example: `  sandpit editor setup --yes
  ssh claude-my-app.sandpit`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			files, err := a.editorFiles()
			if err != nil {
				return err
			}
			entries, err := a.editorEntries(cmd.Context(), c, nil)
			if err != nil {
				return err
			}
			host := a.editorHost()
			a.warnSavedHost()
			// skipped are the sandboxes whose alias another entry has:
			// an entry of another daemon, or an entry of this daemon
			// for a sandbox with a name such as box-1234abcd.
			skipped := map[string]*editor.AliasInUseError{}
			err = editor.Update(files, func(old []editor.Entry) ([]editor.Entry, error) {
				clear(skipped)
				// Keep the entries of the other daemons, and drop
				// those of this daemon: the list has them all.
				out := make([]editor.Entry, 0, len(old)+len(entries))
				byAlias := map[string]editor.Entry{}
				for _, e := range old {
					if e.Host != host {
						out = append(out, e)
						byAlias[e.Alias] = e
					}
				}
				for _, e := range entries {
					if o, ok := byAlias[e.Alias]; ok {
						skipped[e.Sandbox] = &editor.AliasInUseError{Alias: e.Alias, Sandbox: o.Sandbox, Host: o.Host}
						continue
					}
					out = append(out, e)
					byAlias[e.Alias] = e
				}
				return out, nil
			})
			if err != nil {
				return &sandpitError{msg: "write the SSH files of sandpit editor: " + err.Error()}
			}
			written := entries[:0:0]
			for _, e := range entries {
				if s := skipped[e.Sandbox]; s != nil {
					a.warnf("no SSH entry for sandbox %s: %v", clean(e.Sandbox), s)
					continue
				}
				written = append(written, e)
			}
			if err := a.printEditorEntries(written); err != nil {
				return err
			}
			n := fmt.Sprintf("%d SSH entries", len(written))
			if len(written) == 1 {
				n = "1 SSH entry"
			}
			a.infof("Wrote %s to %s.", n, files.Config)
			return a.editorInclude(files, yes, a.sandpitCmd("editor setup --yes"))
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "add the Include line to ~/.ssh/config with no question")
	return cmd
}

// printEditorEntries prints entries: a table, the aliases with --quiet, or
// JSON.
func (a *app) printEditorEntries(entries []editor.Entry) error {
	if a.jsonOut() {
		out := make([]editorEntryJSON, 0, len(entries))
		for _, e := range entries {
			out = append(out, entryJSON(e))
		}
		return a.printJSON(out)
	}
	if a.quiet {
		for _, e := range entries {
			fmt.Fprintln(a.out, e.Alias)
		}
		return nil
	}
	t := newTable(a.out, "ALIAS", "SANDBOX", "USER")
	for _, e := range entries {
		t.row(e.Alias, e.Sandbox, e.User)
	}
	return t.flush()
}

func (a *app) editorConfigCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "config [NAME...]",
		Short: "Show the SSH entries of sandboxes, for a manual set-up",
		Long: `Config writes the SSH host entries of the sandboxes NAME into the SSH
files of Sandpit, and shows them. With no NAME, it does this for all the
sandboxes of the daemon. Use the entries to set up SSH by hand, for example
in an SSH configuration file of your own. The entries use the known_hosts
file of Sandpit, which has the host keys of the sandboxes. Config does not
change ~/.ssh/config, and it does not remove entries.`,
		Example: `  sandpit editor config claude-my-app
  sandpit editor config >> ~/.ssh/sandpit-hosts`,
		ValidArgsFunction: a.completeSandboxes,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			files, err := a.editorFiles()
			if err != nil {
				return err
			}
			entries, err := a.editorEntries(cmd.Context(), c, args)
			if err != nil {
				return err
			}
			if err := a.writeEditorEntries(files, entries); err != nil {
				return err
			}
			if a.jsonOut() || a.quiet {
				return a.printEditorEntries(entries)
			}
			data, err := editor.RenderBlocks(files, entries)
			if err != nil {
				return &sandpitError{msg: err.Error()}
			}
			_, err = a.out.Write(data)
			return err
		},
	}
}

func (a *app) editorRemoveCmd() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "remove",
		Short: "Remove the Include line and the SSH files of sandpit editor",
		Long: `Remove removes the Include line of sandpit editor from ~/.ssh/config,
after a question, and then removes the SSH files of sandpit editor. With
--yes, it does not ask. It does not stop or remove sandboxes, and it does
not need the daemon. Remove does not change a ~/.ssh/config that is a
symbolic link: it shows the line to remove.`,
		Example: `  sandpit editor remove --yes`,
		Args:    noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			files, err := a.editorFiles()
			if err != nil {
				return err
			}
			userCfg, err := editor.UserConfigPath(a.d.Getenv, "")
			if err != nil {
				return &sandpitError{msg: err.Error()}
			}
			has, err := editor.HasIncludeLine(userCfg, files)
			if err != nil {
				return &sandpitError{msg: "read " + userCfg + ": " + err.Error()}
			}
			if has {
				if !yes {
					if err := a.confirm(fmt.Sprintf("Remove the Include line of sandpit editor from %s?", userCfg), "sandpit editor remove --yes"); err != nil {
						return err
					}
				}
				_, err := editor.DropInclude(userCfg, files)
				switch {
				case errors.Is(err, editor.ErrLinkedConfig):
					path, _ := files.IncludePath()
					a.warnf("%s is a symbolic link, so sandpit editor did not change it. Remove this line from the file:\n  %s", userCfg, editor.IncludeLine(path))
				case err != nil:
					return &sandpitError{msg: "change " + userCfg + ": " + err.Error()}
				default:
					a.infof("Removed the Include line of sandpit editor from %s.", userCfg)
				}
			}
			if err := editor.RemoveFiles(files); err != nil {
				return &sandpitError{msg: "remove the SSH files of sandpit editor: " + err.Error()}
			}
			a.infof("Removed the SSH files of sandpit editor from %s.", files.Dir)
			return nil
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "remove the Include line from ~/.ssh/config with no question")
	return cmd
}

func (a *app) editorProxyCmd() *cobra.Command {
	var noStart, alias bool
	cmd := &cobra.Command{
		Use:   "proxy NAME",
		Short: "Connect stdin and stdout to the SSH server of a sandbox",
		Long: `Proxy connects stdin and stdout to the SSH server of a sandbox, through
the daemon API. ssh runs it as the ProxyCommand of the entries of sandpit
editor, so you do not usually run it yourself. Proxy starts a stopped
sandbox, except with --no-start. It exits with 0 when the connection
closes, and with 255 for an error, as ssh does.

Proxy also writes the host key of the sandbox into the known_hosts file of
Sandpit, so that ssh knows a new sandbox. The key comes from the daemon.`,
		Example: `  # ssh runs: sandpit --host local editor proxy claude-my-app
  ssh claude-my-app.sandpit`,
		Args:              exactArgs(1, "one sandbox NAME"),
		ValidArgsFunction: a.completeSandboxes,
		RunE: func(cmd *cobra.Command, args []string) error {
			err := a.editorProxy(cmd.Context(), args[0], alias, noStart)
			if err == nil {
				return nil
			}
			a.report(err)
			return &exitError{code: exitProxyFailed}
		},
	}
	cmd.Flags().BoolVar(&noStart, "no-start", false, "fail when the sandbox is not running; do not start it")
	cmd.Flags().BoolVar(&alias, "alias", false, "NAME is the SSH host alias of the sandbox, for example claude-my-app.sandpit")
	return cmd
}

// aliasSandbox returns the name of the sandbox with the SSH host alias.
func (a *app) aliasSandbox(ctx context.Context, c *client.Client, alias string) (string, error) {
	list, err := c.ListSandboxes(ctx, nil)
	if err != nil {
		return "", err
	}
	for _, sb := range list {
		if has, err := editor.Alias(a.editorHost(), sb.Name); err == nil && sb.Helper == nil && strings.EqualFold(has, alias) {
			return sb.Name, nil
		}
	}
	return "", &sandpitError{msg: fmt.Sprintf("no sandbox has the SSH host name %s", clean(truncate(alias, 256))), hint: "To see the SSH host names of the sandboxes, run: " + a.sandpitCmd("editor setup")}
}

// updateEntry writes the SSH entry of the sandbox name when the files of
// sandpit editor have no entry for it, or an entry with another host key: a
// new sandbox can have the name of an old one. The ssh program that runs this
// proxy reads the known_hosts file only after the first bytes of the SSH
// server. So updateEntry must run before the connection. When it cannot write
// the entry, ssh tells that it does not know the host key.
func (a *app) updateEntry(ctx context.Context, c *client.Client, name string) {
	files, err := a.editorFiles()
	if err != nil {
		return
	}
	if _, err := os.Stat(files.Config); err != nil {
		return // the user does not use the files
	}
	e, _, err := a.editorEntry(ctx, c, name)
	if err != nil {
		return
	}
	old, err := editor.ReadEntries(files)
	if err != nil {
		return
	}
	for _, o := range old {
		if o.Alias == e.Alias {
			// Another sandpit program, for example of the desktop app, can
			// have made the entry.
			e.CLI = o.CLI
			if o == e {
				return
			}
		}
	}
	_ = editor.WriteEntries(files, []editor.Entry{e})
}

// editorProxy connects stdin and stdout to the SSH server of the sandbox
// name. With alias, name is the SSH host alias. It does not read the SSH
// data.
func (a *app) editorProxy(ctx context.Context, name string, alias, noStart bool) error {
	c, err := a.client()
	if err != nil {
		return err
	}
	if alias {
		if name, err = a.aliasSandbox(ctx, c, name); err != nil {
			return err
		}
	}
	sb, err := c.GetSandbox(ctx, name)
	if err != nil {
		return err
	}
	a.updateEntry(ctx, c, sb.Name)
	if sb.State != api.SandboxStateRunning {
		if noStart {
			return &sandpitError{msg: fmt.Sprintf("sandbox %s is not running", clean(sb.Name)), hint: "Start it with: " + a.sandpitCmd("start "+sb.Name)}
		}
		if _, err := a.ensureRunning(ctx, c, sb); err != nil {
			return err
		}
	}
	conn, err := c.DialSSH(ctx, sb.Name)
	if err != nil {
		return err
	}
	return proxyCopy(conn, a.stdin, a.out)
}

// proxyCopy copies the bytes of stdin to conn and the bytes of conn to
// stdout, until one side ends. Then it closes conn. It returns an error
// only for an error of conn. The end of stdin or an error of stdout is a
// normal end: ssh closed its side.
func proxyCopy(conn net.Conn, stdin io.Reader, stdout io.Writer) error {
	type result struct {
		err error
		// remote is true for an error of conn.
		remote bool
	}
	done := make(chan result, 2)
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, rerr := stdin.Read(buf)
			if n > 0 {
				if _, werr := conn.Write(buf[:n]); werr != nil {
					done <- result{werr, true}
					return
				}
			}
			if rerr != nil {
				done <- result{}
				return
			}
		}
	}()
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, rerr := conn.Read(buf)
			if n > 0 {
				if _, werr := stdout.Write(buf[:n]); werr != nil {
					done <- result{}
					return
				}
			}
			if rerr != nil {
				if errors.Is(rerr, io.EOF) {
					rerr = nil
				}
				done <- result{rerr, rerr != nil}
				return
			}
		}
	}()
	r := <-done
	_ = conn.Close()
	if r.remote {
		return fmt.Errorf("the SSH connection to the sandbox failed: %w", r.err)
	}
	return nil
}
