package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/nearest"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// This file has the commands of "sandpit settings". They read and change
// the settings file of the local daemon with package config, and then make
// the daemon read the file again.

func (a *app) settingsCmd() *cobra.Command {
	cmd := groupCmd("settings", "Show and change the settings of the daemon")
	cmd.Long = `Settings shows and changes the settings file of the local daemon,
settings.yaml. A key has the name of its group and its own name, for
example approvals.timeout. "sandpit settings ls" shows all keys.

A change keeps the comments and the other keys of the file. Sandpit checks
the new value first, and it does not write a file that the daemon cannot
read. Then the daemon reads the file again: you do not have to reload or
restart it. Some keys apply only when the daemon starts, and the command
tells you about them.`
	cmd.Example = `  sandpit settings ls
  sandpit settings set resources.memory 8GiB
  sandpit settings unset resources.memory
  sandpit settings edit`
	cmd.AddCommand(a.settingsLsCmd(), a.settingsGetCmd(), a.settingsSetCmd(), a.settingsUnsetCmd(), a.settingsPathCmd(), a.settingsEditCmd())
	return cmd
}

// settingsFile is the settings file of the local daemon.
type settingsFile struct {
	path string
	c    *client.Client
	// running tells if the daemon answers.
	running bool
}

// settingsFile finds the settings file. It is the file of the daemon when
// the daemon runs, because the daemon can have another configuration folder
// than this shell.
func (a *app) settingsFile(cmd *cobra.Command) (*settingsFile, error) {
	c, err := a.client()
	if err != nil {
		return nil, err
	}
	if err := a.localDaemon(cmd, c); err != nil {
		return nil, err
	}
	p, err := a.d.Paths()
	if err != nil {
		return nil, err
	}
	f := &settingsFile{path: p.SettingsFile(), c: c}
	ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Second)
	defer cancel()
	st, err := c.DaemonSettings(ctx)
	var ae *client.Error
	f.running = err == nil || errors.As(err, &ae)
	if err != nil || st.File == f.path {
		return f, nil
	}
	// The daemon makes its configuration folder when it starts. With no
	// such folder here, the daemon has another file system, for example in
	// a container: a file at this path would have no effect.
	if fi, err := os.Stat(filepath.Dir(st.File)); err != nil || !fi.IsDir() || !filepath.IsAbs(st.File) {
		return nil, &sandpitError{msg: fmt.Sprintf("the daemon has its settings file at %s, but this computer has no such folder", clean(st.File)),
			hint: "Run the command where the daemon runs."}
	}
	f.path = st.File
	return f, nil
}

// load reads the file. data is its text.
func (f *settingsFile) load() (s config.Settings, data []byte, err error) {
	data, err = os.ReadFile(f.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return s, nil, &sandpitError{msg: err.Error()}
	}
	if s, err = config.Load(f.path); err != nil {
		return s, data, settingsError(err)
	}
	return s, data, nil
}

// settingsError adds a hint to an error of package config.
func settingsError(err error) error {
	var fe *config.FileError
	var ke *config.KeyError
	switch {
	case errors.As(err, &fe):
		return &sandpitError{msg: fmt.Sprintf("the settings file %s has an error: %v", fe.Path, fe.Err), hint: "Correct the file: sandpit settings edit"}
	case errors.As(err, &ke):
		hint := "List the keys: sandpit settings ls"
		if len(ke.Near) > 0 {
			hint = "Use " + strings.Join(ke.Near, " or ") + "."
		}
		return &sandpitError{msg: ke.Error(), hint: hint}
	}
	return &sandpitError{msg: err.Error()}
}

// settingJSON is one key for --format json.
type settingJSON struct {
	Key         string `json:"key"`
	Value       any    `json:"value"`
	Source      string `json:"source"`
	Type        string `json:"type"`
	Applies     string `json:"applies"`
	Description string `json:"description"`
}

// setting is a key with its value.
type setting struct {
	key config.Key
	val config.Value
	// file tells if the file sets the key.
	file bool
}

func (s setting) json() settingJSON {
	return settingJSON{Key: s.key.Name, Value: s.val.Any, Source: s.source(), Type: string(s.key.Type), Applies: string(s.key.Applies), Description: s.key.Doc}
}

func (s setting) source() string {
	if s.file {
		return "file"
	}
	return "default"
}

func newSetting(k config.Key, s config.Settings, data []byte) (setting, error) {
	v, err := k.Value(s.Resolved())
	if err != nil {
		return setting{}, &sandpitError{msg: fmt.Sprintf("read %s: %v", k.Name, err)}
	}
	return setting{key: k, val: v, file: k.InFile(data)}, nil
}

func (a *app) settingsLsCmd() *cobra.Command {
	var wide, changed bool
	cmd := &cobra.Command{
		Use:   "ls [KEY...]",
		Short: "List the settings with their values",
		Long: `Ls lists the keys of the settings file with their values. SOURCE is file for
a key that the file sets, else default. Give a KEY or the name of a group,
for example resources, to see only these keys.

The table hides the password of the upstream proxy, and it shows only the
names of the event sinks and of the driver plug-ins. The output of --format
json has the full values.`,
		Example: `  sandpit settings ls
  sandpit settings ls approvals mcp.helper --wide
  sandpit settings ls --changed`,
		ValidArgsFunction: completeSettings(-1),
		RunE: func(cmd *cobra.Command, args []string) error {
			keys := config.Keys()
			if len(args) > 0 {
				keys = nil
				for _, name := range args {
					sub := config.KeysBelow(name)
					if len(sub) == 0 {
						k, err := config.FindKey(name)
						if err != nil {
							return settingsError(err)
						}
						sub = []config.Key{k}
					}
					keys = append(keys, sub...)
				}
			}
			f, err := a.settingsFile(cmd)
			if err != nil {
				return err
			}
			s, data, err := f.load()
			if err != nil {
				return err
			}
			var list []setting
			for _, k := range keys {
				x, err := newSetting(k, s, data)
				if err != nil {
					return err
				}
				if len(x.val.Entries) == 0 {
					list = append(list, x)
					continue
				}
				// One row for each entry of a map.
				for _, e := range x.val.Entries {
					ek, err := config.FindKey(k.Name + "." + e)
					if err != nil {
						return settingsError(err)
					}
					if x, err = newSetting(ek, s, data); err != nil {
						return err
					}
					list = append(list, x)
				}
			}
			if changed {
				list = slices.DeleteFunc(list, func(x setting) bool { return !x.file })
			}
			switch {
			case a.jsonOut():
				out := []settingJSON{}
				for _, x := range list {
					out = append(out, x.json())
				}
				return a.printJSON(out)
			case a.quiet:
				for _, x := range list {
					fmt.Fprintln(a.out, clean(x.key.Name))
				}
				return nil
			case len(list) == 0:
				fmt.Fprintf(a.out, "The settings file sets no keys: %s\n", clean(f.path))
				return nil
			}
			cols := []string{"KEY", "VALUE", "SOURCE"}
			if wide {
				cols = append(cols, "APPLIES", "DESCRIPTION")
			}
			t := newTable(a.out, cols...)
			for _, x := range list {
				row := []string{x.key.Name, oneLine(x.key.Short(x.val)), x.source()}
				if wide {
					row = append(row, string(x.key.Applies), x.key.Doc)
				}
				t.row(row...)
			}
			return t.flush()
		},
	}
	cmd.Flags().BoolVar(&wide, "wide", false, "also show when a change applies, and a description")
	cmd.Flags().BoolVar(&changed, "changed", false, "show only the keys that the settings file sets")
	return cmd
}

func (a *app) settingsGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "get KEY",
		Short: "Print the value of a setting",
		Long: `Get prints the value of one key: the value in the settings file, or the
default. A list has one item on each line. A map and a list of entries, for
example event_sinks, are YAML. The output has the full value, also a
password in the URL of the upstream proxy.`,
		Example: `  sandpit settings get approvals.timeout
  sandpit settings get agents.claude`,
		Args:              exactArgs(1, "one KEY"),
		ValidArgsFunction: completeSettings(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			k, err := config.FindKey(args[0])
			var ke *config.KeyError
			if errors.As(err, &ke) && ke.Group {
				return &sandpitError{msg: ke.Error(), hint: "See the keys of the group: sandpit settings ls " + shellquote.Word(args[0])}
			}
			if err != nil {
				return settingsError(err)
			}
			f, err := a.settingsFile(cmd)
			if err != nil {
				return err
			}
			s, data, err := f.load()
			if err != nil {
				return err
			}
			x, err := newSetting(k, s, data)
			if err != nil {
				return err
			}
			if a.jsonOut() {
				return a.printJSON(x.json())
			}
			if x.val.Any == nil {
				return &cmdError{msg: fmt.Sprintf("the settings file does not set %s", clean(k.Name))}
			}
			if x.val.Text != "" || k.Type == config.TypeText {
				fmt.Fprintln(a.out, clean(x.val.Text))
			}
			return nil
		},
	}
}

func (a *app) settingsSetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "set KEY VALUE...",
		Short: "Change a setting",
		Long: `Set writes the value of one key to the settings file, and makes the daemon
read the file again.

Give the items of a list as more than one VALUE. Put -- before a VALUE that
starts with "-". A list of entries, for example event_sinks, is one VALUE in
YAML or JSON. For a long value, use "sandpit settings edit".

An entry of a map has its name after the key: agents.claude, or
credentials.rate_limits.anthropic.`,
		Example: `  sandpit settings set approvals.enabled true
  sandpit settings set resources.memory 8GiB
  sandpit settings set hooks.start /usr/local/bin/one /usr/local/bin/two
  sandpit settings set agents.claude registry.example.com/team/claude-code:1
  sandpit settings set event_sinks '[{"name": "local", "type": "jsonl", "path": "/home/me/events.jsonl"}]'`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				if k, v, ok := strings.Cut(args[0], "="); ok {
					return usagef(cmd, "put a space between the key and the value: sandpit settings set %s %s", shellquote.Word(k), shellquote.Word(v))
				}
			}
			if len(args) < 2 {
				return usagef(cmd, "give a KEY and a VALUE; to remove a key, use sandpit settings unset")
			}
			return nil
		},
		ValidArgsFunction: completeSettings(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			k, err := config.FindKey(args[0])
			if err != nil {
				return settingsError(err)
			}
			f, err := a.settingsFile(cmd)
			if err != nil {
				return err
			}
			if err := paths.MakeDir(filepath.Dir(f.path)); err != nil {
				return &sandpitError{msg: err.Error()}
			}
			if err := config.SetKey(f.path, k, args[1:]); err != nil {
				return settingsError(err)
			}
			if err := a.settingsChanged(cmd.Context(), f, []config.Key{k}); err != nil {
				return err
			}
			if w := a.unknownEntry(cmd.Context(), f, k); w != "" {
				a.warnf("%s", w)
			}
			return nil
		},
	}
}

// unknownEntry returns a warning when the entry k of a map has a name that
// Sandpit does not know, for example agents.claud. Such an entry has no
// effect. It is not an error: a person can set the rate limit of a custom
// secret first, and then make the secret.
func (a *app) unknownEntry(ctx context.Context, f *settingsFile, k config.Key) string {
	mean := func(key string, near []string) string {
		if len(near) == 0 {
			return ""
		}
		return clean(" Did you mean " + key + strings.Join(near, " or "+key) + "?")
	}
	for _, key := range []string{"agents.", "agent_models.", "agent_ask."} {
		name, ok := strings.CutPrefix(k.Name, key)
		if !ok {
			continue
		}
		if key == "agent_models." {
			name, _, _ = strings.Cut(name, ".")
		}
		if _, known := agents.Lookup(name); known || name == config.AnyAgent && key != "agents." {
			return ""
		}
		// The daemon also knows the agent files of the user.
		if f.running && a.agentInfo(ctx, f.c, name) != nil {
			return ""
		}
		var names []string
		for _, ag := range agents.Builtin() {
			names = append(names, ag.Name)
		}
		hint := mean(key, nearest.Matches(name, names))
		if hint == "" {
			hint = " The agents are " + strings.Join(names, ", ") + "."
		}
		return fmt.Sprintf("No agent has the name %q, so %s has no effect.%s", name, clean(k.Name), hint)
	}
	name, ok := strings.CutPrefix(k.Name, "credentials.rate_limits.")
	if !ok || !f.running || name == config.AnyBinding || strings.HasPrefix(name, "kit:") || strings.HasPrefix(name, "mcp:") {
		return "" // Only the daemon knows the services and the custom secrets.
	}
	services, err := f.c.ListServices(ctx)
	if err != nil {
		return ""
	}
	secrets, err := f.c.ListSecrets(ctx)
	if err != nil {
		return ""
	}
	var names []string
	for _, s := range services {
		names = append(names, s.Name)
	}
	for _, s := range secrets {
		names = append(names, s.Name)
	}
	if slices.Contains(names, name) {
		return ""
	}
	return fmt.Sprintf("No service and no custom secret has the name %q, so %s has no effect now.%s", name, clean(k.Name), mean("credentials.rate_limits.", nearest.Matches(name, names)))
}

func (a *app) settingsUnsetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "unset KEY...",
		Short: "Remove a setting from the file, so that its default applies",
		Long: `Unset removes one or more keys from the settings file, and makes the daemon
read the file again. Then the defaults of the keys apply. KEY can also be a
group, for example approvals: then unset removes each key of the group.`,
		Example: `  sandpit settings unset resources.memory
  sandpit settings unset approvals agents.claude`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return usagef(cmd, "give one or more keys")
			}
			return nil
		},
		ValidArgsFunction: completeSettings(-1),
		RunE: func(cmd *cobra.Command, args []string) error {
			// Check all names before the first change.
			var keys []config.Key
			for _, name := range args {
				if sub := config.KeysBelow(name); len(sub) > 0 {
					keys = append(keys, sub...)
					continue
				}
				k, err := config.FindKey(name)
				if err != nil {
					return settingsError(err)
				}
				keys = append(keys, k)
			}
			f, err := a.settingsFile(cmd)
			if err != nil {
				return err
			}
			removed := false
			for _, name := range args {
				had, err := config.UnsetKey(f.path, name)
				if err != nil {
					return settingsError(err)
				}
				if !had {
					a.infof("The settings file does not set %s.", clean(name))
				}
				removed = removed || had
			}
			if !removed {
				return nil
			}
			return a.settingsChanged(cmd.Context(), f, keys)
		},
	}
}

func (a *app) settingsPathCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "path",
		Short: "Print the path of the settings file",
		Long: `Path prints the path of the settings file of the local daemon. The file does
not exist until something changes a setting.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f, err := a.settingsFile(cmd)
			if err != nil {
				return err
			}
			if a.jsonOut() {
				_, err := os.Stat(f.path)
				return a.printJSON(map[string]any{"file": f.path, "exists": err == nil})
			}
			fmt.Fprintln(a.out, clean(f.path))
			return nil
		},
	}
}

// settingsChanged prints the new values of keys, and makes the daemon read
// the file again. An error of the settings part of the reload is an error of
// the command.
func (a *app) settingsChanged(ctx context.Context, f *settingsFile, keys []config.Key) error {
	s, data, err := f.load()
	if err != nil {
		return err
	}
	var list []setting
	for _, k := range keys {
		x, err := newSetting(k, s, data)
		if err != nil {
			return err
		}
		list = append(list, x)
	}
	var res *api.ReloadResult
	if f.running {
		if res, err = a.reloadDaemon(ctx, f.c); err != nil {
			return a.savedNotReloaded(f, err)
		}
	}
	if a.jsonOut() {
		out := struct {
			Settings []settingJSON     `json:"settings"`
			Reload   *api.ReloadResult `json:"reload"`
		}{Settings: []settingJSON{}, Reload: res}
		for _, x := range list {
			out.Settings = append(out.Settings, x.json())
		}
		if err := a.printJSON(out); err != nil {
			return err
		}
	} else if !a.quiet {
		for _, x := range list {
			v := oneLine(x.key.Short(x.val))
			switch {
			case x.val.Any == nil:
				v = "no entry"
			case v == "":
				v = "empty"
			}
			if !x.file && x.val.Any != nil {
				v += " (default)"
			}
			fmt.Fprintf(a.out, "%s: %s\n", clean(x.key.Name), v)
		}
	}
	return a.settingsReloaded(f, res, keys)
}

// savedNotReloaded is the error for a file that is good, when the daemon
// could not read it again.
func (a *app) savedNotReloaded(f *settingsFile, err error) error {
	_, msg, hint := classify(err)
	return &cmdError{msg: fmt.Sprintf("the new settings are in %s, but the daemon did not read them: %s", f.path, msg), hint: hint}
}

// settingsReloaded tells when a change of keys applies. res is the result of
// the reload, or nil when the daemon does not run.
func (a *app) settingsReloaded(f *settingsFile, res *api.ReloadResult, keys []config.Key) error {
	if res == nil {
		a.infof("The daemon does not run. It reads the settings when it starts: sandpit daemon start")
		return nil
	}
	if !a.jsonOut() {
		a.reloadNotes(res)
	}
	for _, p := range res.Parts {
		if p.Name == "settings" && !p.Ok {
			return &cmdError{msg: "the daemon did not accept the settings file " + f.path, hint: "Correct the file: sandpit settings edit"}
		}
	}
	var when []string
	for _, k := range keys {
		if w := string(k.Applies); k.Applies != config.AppliesRestart && !slices.Contains(when, w) {
			when = append(when, w)
		}
	}
	if len(when) == 1 {
		a.infof("The change applies %s.", when[0])
	}
	return nil
}

// settingsHeader is the text of a new settings file in the editor.
const settingsHeader = `# The settings of the Sandpit daemon.
# To see all keys with their values: sandpit settings ls --wide
#
# approvals:
#   enabled: true
#   timeout: 2m
`

func (a *app) settingsEditCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "edit",
		Short: "Change the settings file in your editor",
		Long: `Edit opens a copy of the settings file in the editor of $VISUAL or $EDITOR.
With none of them, it uses nano or vi, or Notepad on Windows. When you close
the editor, Sandpit checks the copy, writes it to the settings file and
makes the daemon read it.

When the copy has an error, Sandpit shows the error and asks if you want to
edit the copy again. The settings file does not change until the copy is
good. An editor that runs in its own window must wait until you close the
file, for example "code --wait".`,
		Example: `  sandpit settings edit
  VISUAL="code --wait" sandpit settings edit`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f, err := a.settingsFile(cmd)
			if err != nil {
				return err
			}
			// Ctrl+C removes the copy of the file too.
			ctx, cancel := a.signalContext(cmd.Context())
			defer cancel()
			return a.settingsEdit(ctx, f)
		},
	}
}

// settingsEdit is the work of settingsEditCmd.
func (a *app) settingsEdit(ctx context.Context, f *settingsFile) error {
	fail := func(err error) error { return &sandpitError{msg: err.Error()} }
	old, err := os.ReadFile(f.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fail(err)
	}
	start := old
	if len(bytes.TrimSpace(old)) == 0 {
		start = []byte(settingsHeader)
	}
	// The folder has the mode 0700: the file can hold the password of a
	// proxy.
	dir, err := os.MkdirTemp("", "sandpit-settings-")
	if err != nil {
		return fail(err)
	}
	keep := false
	defer func() {
		if !keep {
			os.RemoveAll(dir)
		}
	}()
	tmp := filepath.Join(dir, "settings.yaml")
	if err := os.WriteFile(tmp, start, 0o600); err != nil {
		return fail(err)
	}
	var saved []byte
	for {
		if err := a.runEditor(ctx, tmp); err != nil {
			return err
		}
		data, err := os.ReadFile(tmp)
		if err != nil {
			return fail(err)
		}
		if bytes.Equal(data, start) {
			a.infof("No change.")
			return nil
		}
		if err := config.CheckChange(old, data); err != nil {
			fmt.Fprintf(a.errOut, "The new text has an error: %s\n", clean(err.Error()))
			if again, aerr := a.askAgain(); aerr != nil || !again {
				keep = true
				return &cmdError{msg: "the settings file did not change", hint: "Your text is in " + tmp}
			}
			continue
		}
		if err := paths.MakeDir(filepath.Dir(f.path)); err != nil {
			keep = true
			return &sandpitError{msg: err.Error(), hint: "Your text is in " + tmp}
		}
		if err := config.ReplaceFile(f.path, old, data); err != nil {
			keep = true
			return &sandpitError{msg: err.Error(), hint: "Your text is in " + tmp + ". Copy your changes to the file, or run the command again."}
		}
		saved = data
		break
	}
	fmt.Fprintf(a.errOut, "Saved %s.\n", clean(f.path))
	var res *api.ReloadResult
	if f.running {
		if res, err = a.reloadDaemon(ctx, f.c); err != nil {
			return a.savedNotReloaded(f, err)
		}
	} else if problems, err := config.CheckFile(saved); err == nil {
		// A daemon that runs gives these problems in the reload.
		for _, p := range problems {
			a.warnf("%s", oneLine(p))
		}
	}
	return a.settingsReloaded(f, res, nil)
}

// askAgain asks if the user wants to edit the text again. The default is
// yes.
func (a *app) askAgain() (bool, error) {
	if !a.canAsk() {
		return false, nil
	}
	fmt.Fprint(a.errOut, "Edit the text again? [Y/n] ")
	ans, err := a.readLine()
	if err != nil {
		return false, err
	}
	switch strings.ToLower(ans) {
	case "", "y", "yes":
		return true, nil
	}
	return false, nil
}

// runEditor opens the file in the editor of the user and waits until the
// editor ends.
func (a *app) runEditor(ctx context.Context, file string) error {
	ed := a.d.Getenv("VISUAL")
	if ed == "" {
		ed = a.d.Getenv("EDITOR")
	}
	if ed == "" {
		names := []string{"nano", "vi"}
		if runtime.GOOS == "windows" {
			names = []string{"notepad"}
		}
		for _, n := range names {
			if p, err := a.probes.lookPath(n); err == nil {
				ed = p
				break
			}
		}
		if ed == "" {
			return &sandpitError{msg: "no editor found: looked for " + strings.Join(names, " and "), hint: "Set the variable EDITOR to the command of your editor."}
		}
	}
	var c *exec.Cmd
	if runtime.GOOS == "windows" {
		args := append(strings.Fields(ed), file)
		c = exec.CommandContext(ctx, args[0], args[1:]...)
	} else {
		// As in git: the shell reads the value, so it can have arguments
		// and quotes.
		c = exec.CommandContext(ctx, "/bin/sh", "-c", ed+` "$@"`, ed, file)
	}
	// Only a file goes to the editor. For another reader, exec copies the
	// data, and the copy would also take the answer to the next question.
	if f, ok := a.stdin.(*os.File); ok {
		c.Stdin = f
	}
	c.Stdout, c.Stderr = a.out, a.errOut
	if err := c.Run(); err != nil {
		return &cmdError{msg: fmt.Sprintf("the editor %q failed: %v", ed, err), hint: "Set the variable EDITOR to the command of your editor. The settings file did not change."}
	}
	return nil
}

// completeSettings completes the names of the keys, for the first n
// arguments, or for all arguments when n is negative. For set, it also
// completes the value of a key that is true or false.
func completeSettings(n int) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
		var out []string
		if n >= 0 && len(args) >= n {
			if cmd.Name() == "set" && len(args) == 1 {
				if k, err := config.FindKey(args[0]); err == nil && k.Type == config.TypeBool {
					out = []string{"true", "false"}
				}
			}
			return out, cobra.ShellCompDirectiveNoFileComp
		}
		for _, k := range config.Keys() {
			if !slices.Contains(args, k.Name) {
				out = append(out, k.Name+"\t"+k.Doc)
			}
		}
		return out, cobra.ShellCompDirectiveNoFileComp
	}
}
