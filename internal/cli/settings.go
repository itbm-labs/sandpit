package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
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
	"github.com/itbm-labs/sandpit/internal/settings"
	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// This file has the commands of "sandpit settings". For the local daemon,
// they read and change the settings file itself with package config, and
// then make the daemon read the file again. So they also work when the
// daemon does not run, or cannot start. For another daemon, they use the
// API: the daemon has the file, and hides the passwords and the tokens.

func (a *app) settingsCmd() *cobra.Command {
	cmd := groupCmd("settings", "Show and change the settings of the daemon")
	cmd.Long = `Settings shows and changes the settings file of the daemon, settings.yaml. A
key has the name of its group and its own name, for example
approvals.timeout. "sandpit settings ls" shows all keys.

A change keeps the comments and the other keys of the file. Sandpit checks
the new value first, and it does not write a file that the daemon cannot
read. Then the daemon reads the file again: you do not have to reload or
restart it. Some keys apply only when the daemon starts, and the command
tells you about them.

The commands also work for the daemon of another host (--host), when your
token has the scope admin. A key that names a program or a file of that
host, or that opens the host to other computers, changes only on the host
itself.`
	cmd.Example = `  sandpit settings ls
  sandpit settings set resources.memory 8GiB
  sandpit settings unset resources.memory
  sandpit settings edit`
	cmd.AddCommand(a.settingsLsCmd(), a.settingsGetCmd(), a.settingsSetCmd(), a.settingsUnsetCmd(), a.settingsPathCmd(), a.settingsEditCmd())
	return cmd
}

// settingsFile is the settings file of a daemon.
type settingsFile struct {
	// path is the path of the file on the computer of the daemon.
	path string
	c    *client.Client
	// running tells if the daemon answers.
	running bool
	// api tells that the commands read and change the file through the API,
	// because this computer does not have it.
	api bool
}

// settingsFile finds the settings file. For the local daemon, it is the
// file of the daemon when the daemon runs, because the daemon can have
// another configuration folder than this shell.
func (a *app) settingsFile(cmd *cobra.Command) (*settingsFile, error) {
	c, err := a.client()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Second)
	defer cancel()
	if a.localDaemon(cmd, c) != nil {
		if c.Remote() {
			// A connection through ssh can need more time.
			ctx = cmd.Context()
		}
		st, err := c.DaemonSettings(ctx)
		if err != nil {
			return nil, err
		}
		return &settingsFile{path: st.File, c: c, running: true, api: true}, nil
	}
	return a.localSettings(ctx, c)
}

// localSettings finds the settings file of the local daemon.
func (a *app) localSettings(ctx context.Context, c *client.Client) (*settingsFile, error) {
	p, err := a.d.Paths()
	if err != nil {
		return nil, err
	}
	f := &settingsFile{path: p.SettingsFile(), c: c}
	st, err := c.DaemonSettings(ctx)
	var ae *client.Error
	f.running = err == nil || errors.As(err, &ae)
	if err != nil || st.File == f.path {
		return f, nil
	}
	f.path = st.File
	// The daemon makes its configuration folder when it starts. With no
	// such folder here, the daemon has another file system, for example in
	// a container: a file at this path would have no effect.
	fi, err := os.Stat(filepath.Dir(st.File))
	f.api = err != nil || !fi.IsDir() || !filepath.IsAbs(st.File)
	return f, nil
}

// load reads the file of the local daemon. data is its text.
func (f *settingsFile) load() (s config.Settings, data []byte, err error) {
	data, err = os.ReadFile(f.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return s, nil, settingsError(err)
	}
	if s, err = config.Load(f.path); err != nil {
		return s, data, settingsError(err)
	}
	return s, data, nil
}

// settingsList is the settings of a daemon.
type settingsList struct {
	all []api.Setting
	// restart are the keys with a new value that applies only after a
	// restart of the daemon.
	restart []string
}

// list returns the settings. For the local daemon, the values are from the
// file, with the passwords and the tokens. The daemon adds what the file
// does not have: the values of its environment and of the organisation
// policy.
func (a *app) list(ctx context.Context, f *settingsFile) (*settingsList, error) {
	var res *api.SettingsList
	if f.running {
		var err error
		res, err = f.c.Settings(ctx)
		switch {
		case err == nil:
		case f.api:
			return nil, a.oldSettings(err)
		case !noEndpoint(err):
			a.warnf("the list has no values of the organisation policy and of the environment of the daemon: %s", oneLine(err.Error()))
		}
	}
	if f.api {
		if res.Error != nil {
			a.warnf("The settings file has an error: %s. The daemon uses the settings from before the error.", strings.TrimSuffix(oneLine(*res.Error), "."))
		}
		return &settingsList{all: res.Settings, restart: strs(res.RestartKeys)}, nil
	}
	s, data, err := f.load()
	if err != nil {
		return nil, err
	}
	all, err := settings.List(s, data)
	if err != nil {
		return nil, &sandpitError{msg: err.Error()}
	}
	out := &settingsList{all: all}
	if res == nil {
		return out, nil
	}
	out.restart = strs(res.RestartKeys)
	for i, x := range all {
		d, err := settings.Find(res.Settings, x.Key)
		if err != nil {
			continue // An older daemon does not have the key.
		}
		switch d.Source {
		case api.SettingSourceOrganisation, api.SettingSourceEnvironment, api.SettingSourceSystem:
			all[i] = d
		}
		all[i].Note = d.Note
	}
	return out, nil
}

// oldSettings adds a hint to the error of a daemon that has no settings
// calls.
func (a *app) oldSettings(err error) error {
	if noEndpoint(err) {
		return &sandpitError{msg: "the daemon has no call for its settings, because it is older than this CLI",
			hint: "Run the command on the computer of the daemon, or update Sandpit there."}
	}
	return err
}

// settingsAccessHint is the hint for the settings file, or another file of
// its folder, that the user cannot read or write because of its owner or its
// mode. A command with sudo can make such a file.
func settingsAccessHint(file string) string {
	if runtime.GOOS == "windows" {
		return "Your user has no access to the file. Look at its owner and its permissions with: icacls " + shellquote.Command(file)
	}
	target := file
	// With no access to the folder, a change of the file has no effect.
	if _, err := os.Stat(file); err != nil {
		target = filepath.Dir(file)
	}
	return "Your user has no access to the file. Correct its owner and its mode: " + sudoChown([]string{target}) + " && chmod u+rwX " + shellquote.Command(target)
}

// isAccessText tells if the text of an error of the daemon is about the
// access to a file.
func isAccessText(s string) bool {
	return strings.Contains(s, "permission denied") || strings.Contains(s, "Access is denied")
}

// settingsError adds a hint to an error of package config.
func settingsError(err error) error {
	var fe *config.FileError
	var ke *config.KeyError
	var pe *fs.PathError
	switch {
	case errors.Is(err, fs.ErrPermission) && errors.As(err, &pe):
		return &sandpitError{msg: err.Error(), hint: settingsAccessHint(pe.Path)}
	case errors.As(err, &fe):
		return &sandpitError{msg: fmt.Sprintf("the settings file %s has an error: %v", fe.Path, fe.Err), hint: "Correct the file: sandpit settings edit"}
	case errors.As(err, &ke):
		hint := "List the keys: sandpit settings ls"
		if len(ke.Near) > 0 {
			hint = "Use " + strings.Join(ke.Near, " or ") + "."
		}
		return &sandpitError{msg: ke.Error(), hint: hint}
	case errors.Is(err, config.ErrFileChanged), errors.Is(err, config.ErrLocked):
		return &sandpitError{msg: err.Error(), hint: "Run the command again."}
	}
	return &sandpitError{msg: err.Error()}
}

func (a *app) settingsLsCmd() *cobra.Command {
	var wide, changed bool
	cmd := &cobra.Command{
		Use:   "ls [KEY...]",
		Short: "List the settings with their values",
		Long: `Ls lists the keys of the settings file with the values that the daemon uses.
SOURCE is the place of the value:

  file          the settings file sets the key
  default       no place sets the key
  environment   a variable of the daemon, for example HTTPS_PROXY
  organisation  the organisation policy does not permit another value

Give a KEY or the name of a group, for example resources, to see only these
keys. When the daemon does not run, the list has only the values of the file
and the defaults.

The table hides the password of the upstream proxy, and it shows only the
names of the event sinks and of the driver plug-ins. The output of --format
json has the full values. For the daemon of another host, no output has the
passwords and the tokens.`,
		Example: `  sandpit settings ls
  sandpit settings ls approvals mcp.helper --wide
  sandpit settings ls --changed`,
		ValidArgsFunction: completeSettings(-1),
		RunE: func(cmd *cobra.Command, args []string) error {
			f, err := a.settingsFile(cmd)
			if err != nil {
				return err
			}
			l, err := a.list(cmd.Context(), f)
			if err != nil {
				return err
			}
			list, err := settings.Select(l.all, args)
			if err != nil {
				return settingsError(err)
			}
			if changed {
				list = slices.DeleteFunc(list, func(x api.Setting) bool { return x.Source == api.SettingSourceDefault })
			}
			switch {
			case a.jsonOut():
				return a.printJSON(append([]api.Setting{}, list...))
			case a.quiet:
				for _, x := range list {
					fmt.Fprintln(a.out, clean(x.Key))
				}
				return nil
			case len(list) == 0:
				fmt.Fprintf(a.out, "The settings file sets no keys: %s\n", clean(f.path))
				return nil
			}
			cols := []string{"KEY", "VALUE", "SOURCE"}
			if wide {
				cols = append(cols, "DEFAULT", "APPLIES", "DESCRIPTION")
			}
			t := newTable(a.out, cols...)
			for _, x := range list {
				row := []string{x.Key, oneLine(x.Summary), string(x.Source)}
				if wide {
					row = append(row, oneLine(x.DefaultSummary), x.Applies, x.Description)
				}
				t.row(row...)
			}
			if err := t.flush(); err != nil {
				return err
			}
			a.settingsNotes(list)
			a.restartNote(l.restart)
			return nil
		},
	}
	cmd.Flags().BoolVar(&wide, "wide", false, "also show the default, when a change applies, and a description")
	cmd.Flags().BoolVar(&changed, "changed", false, "leave out the keys with the source default")
	return cmd
}

// settingsNotes prints the notes of the settings.
func (a *app) settingsNotes(list []api.Setting) {
	for _, x := range list {
		if x.Note != nil {
			a.infof("%s: %s", clean(x.Key), oneLine(*x.Note))
		}
	}
}

func (a *app) settingsGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "get KEY",
		Short: "Print the value of a setting",
		Long: `Get prints the value of one key that the daemon uses. A list has one item on
each line. A map and a list of entries, for example event_sinks, are YAML.

For the local daemon, the output has the full value, also a password in the
URL of the upstream proxy. For the daemon of another host, the output does
not have the passwords and the tokens.`,
		Example: `  sandpit settings get approvals.timeout
  sandpit settings get agents.claude`,
		Args:              exactArgs(1, "one KEY"),
		ValidArgsFunction: completeSettings(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			f, err := a.settingsFile(cmd)
			if err != nil {
				return err
			}
			l, err := a.list(cmd.Context(), f)
			if err != nil {
				return err
			}
			x, err := settings.Find(l.all, args[0])
			var ke *config.KeyError
			if errors.As(err, &ke) && ke.Group {
				return &sandpitError{msg: ke.Error(), hint: "See the keys of the group: " + a.sandpitCmd("settings ls "+shellquote.Word(args[0]))}
			}
			if err != nil {
				return settingsError(err)
			}
			if a.jsonOut() {
				return a.printJSON(x)
			}
			if x.Value == nil {
				return &cmdError{msg: fmt.Sprintf("the settings file does not set %s", clean(x.Key))}
			}
			if x.Text != "" || x.Type == string(config.TypeText) {
				fmt.Fprintln(a.out, clean(x.Text))
			}
			a.settingsNotes([]api.Setting{x})
			return nil
		},
	}
}

func (a *app) settingsSetCmd() *cobra.Command {
	var fromStdin bool
	cmd := &cobra.Command{
		Use:   "set KEY {VALUE... | --value-stdin}",
		Short: "Change a setting",
		Long: `Set writes the value of one key to the settings file, and makes the daemon
read the file again.

Give the items of a list as more than one VALUE. Put -- before a VALUE that
starts with "-". A list of entries, for example event_sinks, is one VALUE in
YAML or JSON. For a long value, use "sandpit settings edit".

A VALUE on the command line stays in the history of your shell, and the other
users of this computer can see it in the list of the processes. So for a value
with a password, for example the URL of a proxy, use --value-stdin: the
command then reads the VALUE from stdin. In a terminal, it asks for the VALUE
with no echo.

An entry of a map has its name after the key, for example
credentials.rate_limits.anthropic. An entry of agents has the keys template
and version: agents.claude.version. The key agents.claude is the template.`,
		Example: `  sandpit settings set approvals.enabled true
  sandpit settings set resources.memory 8GiB
  sandpit settings set hooks.start /usr/local/bin/one /usr/local/bin/two
  sandpit settings set agents.claude registry.example.com/team/claude-code:1
  sandpit settings set event_sinks '[{"name": "local", "type": "jsonl", "path": "/home/me/events.jsonl"}]'
  sandpit settings set network.upstream_proxy --value-stdin`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				if k, v, ok := strings.Cut(args[0], "="); ok {
					return usagef(cmd, "put a space between the key and the value: sandpit settings set %s %s", shellquote.Word(k), shellquote.Word(v))
				}
			}
			switch {
			case fromStdin && len(args) != 1:
				return usagef(cmd, "with --value-stdin, give only the KEY")
			case !fromStdin && len(args) < 2:
				return usagef(cmd, "give a KEY and a VALUE; to remove a key, use sandpit settings unset")
			}
			return nil
		},
		ValidArgsFunction: completeSettings(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			values := args[1:]
			if fromStdin {
				// Look at the name before the question.
				if _, err := config.FindKey(args[0]); err != nil {
					return settingsError(err)
				}
				v, err := a.readSetting(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				values = []string{v}
			}
			f, err := a.changeSettings(cmd, api.SettingsChange{Set: &[]api.SettingValue{{Key: args[0], Values: values}}})
			if err != nil {
				return err
			}
			if w := a.unknownEntry(cmd.Context(), f, args[0]); w != "" {
				a.warnf("%s", w)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&fromStdin, "value-stdin", false, "read the VALUE from stdin, or ask for it with no echo in a terminal")
	return cmd
}

// unknownEntry returns a warning when key, an entry of a map, has a name that
// Sandpit does not know, for example agents.claud. Such an entry has no
// effect. It is not an error: a person can set the rate limit of a custom
// secret first, and then make the secret.
func (a *app) unknownEntry(ctx context.Context, f *settingsFile, key string) string {
	mean := func(key string, near []string) string {
		if len(near) == 0 {
			return ""
		}
		return clean(" Did you mean " + key + strings.Join(near, " or "+key) + "?")
	}
	for _, group := range []string{"agents.", "agent_models.", "agent_ask."} {
		name, ok := strings.CutPrefix(key, group)
		if !ok {
			continue
		}
		if group != "agent_ask." {
			// Without the key of the entry, for example .version.
			name, _, _ = strings.Cut(name, ".")
		}
		if _, known := agents.Lookup(name); known || name == config.AnyAgent && group != "agents." {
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
		hint := mean(group, nearest.Matches(name, names))
		if hint == "" {
			hint = " The agents are " + strings.Join(names, ", ") + "."
		}
		return fmt.Sprintf("No agent has the name %q, so %s has no effect.%s", name, clean(key), hint)
	}
	name, ok := strings.CutPrefix(key, "credentials.rate_limits.")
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
	return fmt.Sprintf("No service and no custom secret has the name %q, so %s has no effect now.%s", name, clean(key), mean("credentials.rate_limits.", nearest.Matches(name, names)))
}

// maxSettingInput is the largest VALUE that settings set reads from stdin.
// Package config has a lower limit for one key.
const maxSettingInput = 256 << 10

// readSetting reads the value of the key from stdin, or from a prompt with no
// echo in a terminal.
func (a *app) readSetting(ctx context.Context, key string) (string, error) {
	if a.canAsk() {
		ctx, cancel := a.signalContext(ctx)
		defer cancel()
		b, err := a.readNoEcho(ctx, "Value for "+key+" (no echo): ")
		defer wipe(b)
		if err != nil {
			return "", err
		}
		v := strings.TrimSpace(string(b))
		if v == "" {
			return "", &cmdError{msg: "no value: the settings file did not change"}
		}
		return v, nil
	}
	b, err := io.ReadAll(io.LimitReader(a.stdin, maxSettingInput+1))
	defer wipe(b)
	switch {
	case err != nil:
		return "", &cmdError{msg: "read the value from stdin: " + err.Error()}
	case len(b) > maxSettingInput:
		return "", &cmdError{msg: fmt.Sprintf("the value is longer than %d bytes", maxSettingInput)}
	}
	return string(bytes.TrimSuffix(bytes.TrimSuffix(b, []byte("\n")), []byte("\r"))), nil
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
			_, err := a.changeSettings(cmd, api.SettingsChange{Unset: &args})
			return err
		},
	}
}

// changeSettings is the work of set and unset. It writes all changes in one
// step, makes the daemon read the file again and prints the new values.
func (a *app) changeSettings(cmd *cobra.Command, ch api.SettingsChange) (*settingsFile, error) {
	f, err := a.settingsFile(cmd)
	if err != nil {
		return nil, err
	}
	res, err := a.writeSettings(cmd.Context(), f, ch)
	if err != nil {
		return nil, err
	}
	for _, name := range res.NotSet {
		a.infof("The settings file does not set %s.", clean(name))
	}
	if len(deref(ch.Set)) == 0 && len(res.NotSet) == len(deref(ch.Unset)) {
		return f, nil
	}
	if a.jsonOut() {
		if err := a.printJSON(res); err != nil {
			return nil, err
		}
	} else if !a.quiet {
		for _, x := range res.Settings {
			fmt.Fprintf(a.out, "%s: %s\n", clean(x.Key), settingText(x))
		}
	}
	a.settingsNotes(res.Settings)
	return f, a.settingsReloaded(f, res.Reload, res.Settings)
}

// settingsChange is a api.SettingsChangeResult with no reload when the
// daemon does not run.
type settingsChange struct {
	File     string            `json:"file"`
	Settings []api.Setting     `json:"settings"`
	NotSet   []string          `json:"not_set"`
	Reload   *api.ReloadResult `json:"reload"`
}

// settingText is the value of x on one line, with its source when that is
// not the file.
func settingText(x api.Setting) string {
	v := oneLine(x.Summary)
	switch {
	case x.Value == nil:
		return "no entry"
	case v == "":
		v = "empty"
	}
	switch x.Source {
	case api.SettingSourceDefault:
		v += " (default)"
	case api.SettingSourceOrganisation:
		v += " (organisation policy)"
	case api.SettingSourceEnvironment:
		v += " (environment of the daemon)"
	case api.SettingSourceSystem:
		v += " (settings of the operating system)"
	}
	return v
}

// writeSettings changes the settings in the file, or through the API when
// this computer does not have the file.
func (a *app) writeSettings(ctx context.Context, f *settingsFile, ch api.SettingsChange) (*settingsChange, error) {
	if f.api {
		return a.changeAPI(ctx, f, ch)
	}
	return a.changeFile(ctx, f, ch)
}

// changeAPI changes the settings of a daemon through the API.
func (a *app) changeAPI(ctx context.Context, f *settingsFile, ch api.SettingsChange) (*settingsChange, error) {
	res, err := f.c.ChangeSettings(ctx, ch)
	if err != nil {
		return nil, a.oldSettings(err)
	}
	return &settingsChange{File: res.File, Settings: res.Settings, NotSet: res.NotSet, Reload: &res.Reload}, nil
}

// changeFile changes the settings file of the local daemon.
func (a *app) changeFile(ctx context.Context, f *settingsFile, ch api.SettingsChange) (*settingsChange, error) {
	var names []string
	var set []config.KeyValues
	for _, x := range deref(ch.Set) {
		k, err := config.FindKey(x.Key)
		if err != nil {
			return nil, settingsError(err)
		}
		set = append(set, config.KeyValues{Key: k, Values: x.Values})
		names = append(names, k.Name)
	}
	for _, name := range deref(ch.Unset) {
		if sub := config.KeysBelow(name); len(sub) > 0 {
			for _, k := range sub {
				names = append(names, k.Name)
			}
			continue
		}
		names = append(names, name)
	}
	if len(set) > 0 {
		if err := paths.MakeDir(filepath.Dir(f.path)); err != nil {
			return nil, &sandpitError{msg: err.Error()}
		}
	}
	res := &settingsChange{File: f.path, Settings: []api.Setting{}, NotSet: []string{}}
	missing, err := config.ChangeFile(f.path, set, deref(ch.Unset))
	if err != nil {
		return nil, settingsError(err)
	}
	res.NotSet = append(res.NotSet, missing...)
	if len(set) == 0 && len(missing) == len(deref(ch.Unset)) {
		return res, nil
	}
	if f.running {
		if res.Reload, err = a.reloadDaemon(ctx, f.c); err != nil {
			return nil, a.savedNotReloaded(f, err)
		}
	}
	l, err := a.list(ctx, f)
	if err != nil {
		return nil, err
	}
	for i, name := range names {
		if slices.Contains(names[:i], name) {
			continue
		}
		x, err := settings.Find(l.all, name)
		if err != nil {
			return nil, settingsError(err)
		}
		res.Settings = append(res.Settings, x)
	}
	return res, nil
}

func (a *app) settingsPathCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "path",
		Short: "Print the path of the settings file",
		Long: `Path prints the path of the settings file on the computer of the daemon. The
file does not exist until something changes a setting.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f, err := a.settingsFile(cmd)
			if err != nil {
				return err
			}
			if !a.jsonOut() {
				fmt.Fprintln(a.out, clean(f.path))
				return nil
			}
			out := map[string]any{"file": f.path}
			if !f.api {
				_, err := os.Stat(f.path)
				out["exists"] = err == nil
			}
			return a.printJSON(out)
		},
	}
}

// savedNotReloaded is the error for a file that is good, when the daemon
// could not read it again.
func (a *app) savedNotReloaded(f *settingsFile, err error) error {
	_, msg, hint := classify(err)
	return &cmdError{msg: fmt.Sprintf("the new settings are in %s, but the daemon did not read them: %s", f.path, msg), hint: hint}
}

// settingsReloaded tells when a change applies. res is the result of the
// reload, or nil when the daemon does not run. An error of the settings part
// of the reload is an error of the command.
func (a *app) settingsReloaded(f *settingsFile, res *api.ReloadResult, changed []api.Setting) error {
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
	// reloadNotes has the keys that need a restart.
	when := slices.DeleteFunc(settings.Applies(changed), func(w string) bool { return w == string(config.AppliesRestart) })
	if len(when) == 1 {
		a.infof("The change applies %s.", clean(when[0]))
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
good. When you change nothing and the settings file has an error, edit shows
the error and returns exit code 125. An editor that runs in its own window
must wait until you close the file, for example "code --wait".

Edit works only on the computer of the daemon, because the API does not give
the passwords and the tokens of the file.`,
		Example: `  sandpit settings edit
  VISUAL="code --wait" sandpit settings edit`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f, err := a.settingsFile(cmd)
			if err != nil {
				return err
			}
			if f.api {
				return &sandpitError{msg: "settings edit works only on the computer of the daemon, because the API does not give the passwords and the tokens of the file",
					hint: "Change one key: " + a.sandpitCmd("settings set KEY VALUE") + ". Or run sandpit settings edit on that computer."}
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
		return settingsError(err)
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
			if _, err := config.CheckFile(old); err != nil {
				return &sandpitError{msg: fmt.Sprintf("the settings file %s still has an error: %v", f.path, err), hint: "Correct the file: sandpit settings edit"}
			}
			return nil
		}
		if err := config.CheckChange(old, data); err != nil {
			fmt.Fprintf(a.errOut, "The new text has an error: %s\n", clean(err.Error()))
			// The answer no gives the exit code 1. With no question, the
			// wrong text is an error.
			ask := a.canAsk()
			if again, aerr := a.askAgain(); aerr != nil || !again {
				keep = true
				msg, hint := "the settings file did not change", "Your text is in "+tmp
				if ask && aerr == nil {
					return &stopError{code: exitFailed, msg: msg, hint: hint}
				}
				return &cmdError{msg: msg, hint: hint}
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
