package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The sources of an imported secret, other than a file.
const (
	importFromEnv = "environment"
	importFromGH  = "gh auth token"
)

// ghTimeout limits a run of "gh auth token".
const ghTimeout = 10 * time.Second

// What import does with a secret that it found.
const (
	importSet     = "set"
	importReplace = "replace"
	importKeep    = "keep"
	importSkip    = "skip"
)

// importItem is a secret that import found. The JSON form is the output of
// the command. It never has the value.
type importItem struct {
	Service string `json:"service"`
	// Source is importFromEnv, importFromGH or the path of a file.
	Source string `json:"source"`
	// Variable is the variable of the value, or "" for gh.
	Variable string `json:"variable,omitempty"`
	// Action is set, replace, keep or skip.
	Action string `json:"action"`
	// Reason tells why import keeps or skips the secret.
	Reason string `json:"reason,omitempty"`
	// Warnings are the warnings of the daemon for the value.
	Warnings []string `json:"warnings,omitempty"`
	// Done tells that the daemon stored the value.
	Done bool `json:"done"`

	value []byte
}

// importOpts are the options of secret import.
type importOpts struct {
	files              []string
	noEnv, noGH        bool
	force, yes, dryRun bool
}

func (a *app) secretImportCmd() *cobra.Command {
	var (
		o  importOpts
		sf secretScopeFlags
	)
	cmd := &cobra.Command{
		Use:   "import [SERVICE]... [--env-file FILE]... [--sandbox NAME | --account NAME] [--force] [--dry-run] [--yes]",
		Short: "Find the keys on this computer and store them as secrets",
		Long: `Import looks for the keys of the built-in services on this computer and
stores them as secrets. It looks in this order:

  - in each .env file that you give with --env-file
  - in the environment of this command
  - for github, in the login of the GitHub CLI ("gh auth token")

Import never looks for .env files by itself. The first value that it finds for
a service counts. With SERVICE names, import looks only for these services.

Import first shows a table: the services, where the values come from, and
what it will do. It never shows a value. Then it asks before it stores the
values. With --yes, it does not ask. With --dry-run, it only shows the table.

A secret that exists in the scope stays as it is. To replace it, give
--force. Import never replaces a secret that gets its value from a credential
helper. It also skips a value that is a placeholder, and a value that uses
another variable or a command.

Import only a file that you trust. An agent can change a .env file in its
workspace. A key of another person in this file sends your requests to the
account of this person.

The token of the GitHub CLI can do most of what you can do on GitHub. A
fine-grained token with few permissions is safer.

The organisation policy can turn import off (secrets.import_env: off).`,
		Example: `  sandpit secret import
  sandpit secret import github anthropic --dry-run
  sandpit secret import --env-file ~/work/.env --account work --yes`,
		RunE: func(cmd *cobra.Command, args []string) error {
			scope, err := sf.scope(cmd)
			if err != nil {
				return err
			}
			if a.jsonOut() && !o.yes && !o.dryRun {
				return usagef(cmd, "with --format json, give --yes to store the values, or --dry-run")
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			if err := a.checkImportEnv(cmd.Context(), c); err != nil {
				return err
			}
			return a.importSecrets(cmd, c, scope, args, o)
		},
	}
	cmd.Flags().StringArrayVar(&o.files, "env-file", nil, "look in the .env file FILE too (repeatable)")
	cmd.Flags().BoolVar(&o.noEnv, "no-env", false, "do not look in the environment")
	cmd.Flags().BoolVar(&o.noGH, "no-gh", false, "do not ask the GitHub CLI for its token")
	cmd.Flags().BoolVar(&o.force, "force", false, "replace the secrets that exist")
	cmd.Flags().BoolVar(&o.dryRun, "dry-run", false, "show what import finds, and store nothing")
	cmd.Flags().BoolVarP(&o.yes, "yes", "y", false, "store the values with no question")
	sf.add(cmd, a)
	return cmd
}

// importSecrets finds the keys, shows them, and stores them after the
// user agrees.
func (a *app) importSecrets(cmd *cobra.Command, c *client.Client, scope string, names []string, o importOpts) error {
	ctx := cmd.Context()
	services, err := c.ListServices(ctx)
	if err != nil {
		return err
	}
	for _, n := range names {
		if !slices.ContainsFunc(services, func(s api.Service) bool { return s.Name == n }) {
			// The daemon knows the names that are near.
			if err := a.checkSecret(ctx, c, scope, n, nil); err != nil {
				return err
			}
			return &cmdError{msg: fmt.Sprintf("%s is not a built-in credential service", clean(n)), hint: "List the services with: sandpit services"}
		}
	}
	items, err := a.findKeys(ctx, services, names, o)
	if err != nil {
		return err
	}
	defer func() {
		for _, it := range items {
			wipe(it.value)
		}
	}()
	if len(items) == 0 {
		if a.jsonOut() {
			return a.printJSON([]importItem{})
		}
		hint := "Give a .env file with --env-file FILE, or set a secret with: sandpit secret set SERVICE"
		return &cmdError{msg: "import found no key of a built-in service", hint: hint}
	}
	if err := a.planImport(ctx, c, scope, items, o.force); err != nil {
		return err
	}
	n := 0
	for _, it := range items {
		if it.Action == importSet || it.Action == importReplace {
			n++
		}
	}
	if !a.jsonOut() {
		if err := a.printImport(items); err != nil {
			return err
		}
	}
	switch {
	case o.dryRun || n == 0:
		if a.jsonOut() {
			return a.printJSON(items)
		}
		if n == 0 {
			a.infof("There is nothing to store.")
		}
		return nil
	case !o.yes:
		again := strings.TrimSpace(cmd.CommandPath() + " " + strings.Join(names, " "))
		for _, f := range o.files {
			again += " --env-file " + shellquote.Word(f)
		}
		for _, f := range []struct {
			set  bool
			name string
		}{{o.noEnv, "no-env"}, {o.noGH, "no-gh"}, {o.force, "force"}} {
			if f.set {
				again += " --" + f.name
			}
		}
		if err := a.confirm(fmt.Sprintf("Store %s for %s?", plural(n, "secret"), clean(scopeName(scope))), clean(again+scopeOption(scope)+" --yes")); err != nil {
			return err
		}
	}
	var failed error
	for _, it := range items {
		if it.Action != importSet && it.Action != importReplace {
			continue
		}
		s, err := c.PutSecret(ctx, scope, it.Service, string(it.value))
		if err != nil {
			_, msg, _ := classify(err)
			it.Reason = oneLine(msg)
			fmt.Fprintf(a.errOut, "Error: %s: %s\n", clean(it.Service), it.Reason)
			failed = &exitError{code: exitFailed}
			continue
		}
		it.Done = true
		if !a.jsonOut() {
			if _, err := fmt.Fprintf(a.out, "Secret %s is set for %s.\n", clean(s.Name), clean(scopeName(s.Scope))); err != nil {
				return err
			}
		}
	}
	if a.jsonOut() {
		if err := a.printJSON(items); err != nil {
			return err
		}
		return failed
	}
	a.infof("Sandboxes that run now get a new service at their next start. To check a secret, run: sandpit secret verify SERVICE%s", clean(scopeOption(scope)))
	return failed
}

// findKeys looks for the keys of the services in the .env files, in the
// environment and in the login of the GitHub CLI. names limits the services.
func (a *app) findKeys(ctx context.Context, services []api.Service, names []string, o importOpts) ([]*importItem, error) {
	type source struct {
		name string
		vars map[string]envFileVar
	}
	var sources []source
	known := map[string]bool{}
	for _, s := range services {
		for _, e := range s.Env {
			known[e] = true
		}
	}
	known[awsTokenVar] = true
	for _, f := range o.files {
		file, vars, err := a.readEnvFile(f)
		if err != nil {
			return nil, err
		}
		m := map[string]envFileVar{}
		var other []string
		for _, v := range vars {
			m[v.name] = v
			if !known[v.name] {
				other = append(other, v.name)
			}
		}
		if n := len(other); n > 0 {
			more := ""
			if n > 5 {
				other, more = other[:5], fmt.Sprintf(" and %d more", n-5)
			}
			a.infof("No built-in service uses these variables of %s: %s%s. For a key of another service, use: sandpit secret set-custom NAME --host HOST", oneLine(file), clean(strings.Join(other, ", ")), more)
		}
		sources = append(sources, source{file, m})
	}
	if !o.noEnv {
		m := map[string]envFileVar{}
		for name := range known {
			if v := a.d.Getenv(name); v != "" {
				m[name] = envFileVar{name: name, value: v}
			}
		}
		sources = append(sources, source{importFromEnv, m})
	}
	var items []*importItem
	for _, s := range services {
		if len(names) > 0 && !slices.Contains(names, s.Name) || !serviceAvailable(s) {
			continue
		}
		// it is the first value that import can use, else the first value
		// that it skips.
		var it *importItem
		for _, src := range sources {
			next := serviceItem(s, src.vars)
			if s.Name == awsService {
				next = awsItem(src.vars)
			}
			if next == nil || it != nil && next.Action == importSkip {
				continue
			}
			it = next
			it.Service, it.Source = s.Name, src.name
			if it.Action != importSkip {
				break
			}
		}
		if (it == nil || it.Action == importSkip) && s.Name == "github" && !o.noGH {
			if token := a.ghToken(ctx); token != "" {
				it = &importItem{Service: s.Name, Source: importFromGH, value: []byte(token)}
			}
		}
		if it != nil {
			items = append(items, it)
		}
	}
	return items, nil
}

// serviceItem returns the first variable of the service that has a value in
// vars, or nil.
func serviceItem(s api.Service, vars map[string]envFileVar) *importItem {
	for _, e := range s.Env {
		v, ok := vars[e]
		if !ok || strings.TrimSpace(v.value) == "" {
			continue
		}
		it := &importItem{Variable: e, value: []byte(strings.TrimSpace(v.value))}
		if v.note != "" {
			it.Action, it.Reason = importSkip, v.note
		}
		return it
	}
	return nil
}

// awsItem returns the AWS key of vars, or nil. The key has two or three
// variables.
func awsItem(vars map[string]envFileVar) *importItem {
	id, secret, token := vars[awsKeyIDVar], vars[awsSecretVar], vars[awsTokenVar]
	if id.value == "" && secret.value == "" {
		return nil
	}
	it := &importItem{Variable: awsKeyIDVar}
	for _, v := range []envFileVar{id, secret, token} {
		if v.note != "" {
			it.Action, it.Reason = importSkip, v.note
			return it
		}
	}
	if id.value == "" || secret.value == "" {
		it.Action, it.Reason = importSkip, "the key needs "+awsKeyIDVar+" and "+awsSecretVar
		return it
	}
	b, err := awsKeyJSON([]byte(id.value), []byte(secret.value), []byte(token.value))
	if err != nil {
		it.Action, it.Reason = importSkip, "the key is not valid"
		return it
	}
	it.value = b
	return it
}

// planImport sets what import does with each item: it looks at the secrets
// of the scope, and asks the daemon about each value.
func (a *app) planImport(ctx context.Context, c *client.Client, scope string, items []*importItem, force bool) error {
	list, err := c.ListSecrets(ctx)
	if err != nil {
		return err
	}
	name := scope
	if secrets.ScopeSandbox(scope) != "" {
		// The list has the name of the sandbox, and the user can give its ID.
		sb, err := c.GetSandbox(ctx, scope)
		if err != nil {
			return err
		}
		name = sb.Name
	}
	for _, it := range items {
		if it.Action == importSkip {
			continue
		}
		it.Action = importSet
		i := slices.IndexFunc(list, func(s api.Secret) bool { return s.Scope == name && s.Name == it.Service })
		if i >= 0 {
			switch have := list[i]; {
			case str(have.Helper) != "":
				it.Action, it.Reason = importKeep, "the credential helper "+*have.Helper+" gives the value"
				continue
			case !force && have.Oauth != nil:
				it.Action, it.Reason = importKeep, "it is an OAuth login; replace it with --force"
				continue
			case !force:
				it.Action, it.Reason = importKeep, "it is set; replace it with --force"
				continue
			}
			it.Action = importReplace
		}
		s, err := c.CheckSecretValue(ctx, scope, it.Service, string(it.value))
		var ae *client.Error
		switch {
		case err == nil:
			it.Warnings = strs(s.Warnings)
		case errors.As(err, &ae) && ae.Code == client.CodeInvalid && strings.HasPrefix(ae.Message, "value is required"):
			// An older daemon checks the value only when it stores it.
		case errors.As(err, &ae) && ae.Code == client.CodeInvalid:
			it.Action, it.Reason = importSkip, oneLine(ae.Message)
		default:
			return err
		}
	}
	return nil
}

// printImport writes the table of the items. The table has no value and no
// part of a value.
func (a *app) printImport(items []*importItem) error {
	t := newTable(a.out, "SERVICE", "SOURCE", "VARIABLE", "ACTION", "NOTE")
	for _, it := range items {
		t.row(it.Service, it.Source, it.Variable, it.Action, it.Reason)
	}
	if err := t.flush(); err != nil {
		return err
	}
	for _, it := range items {
		for _, w := range it.Warnings {
			a.warnf("%s: %s", clean(it.Service), oneLine(w))
		}
		if it.Source == importFromGH && (it.Action == importSet || it.Action == importReplace) {
			a.infof("The token of the GitHub CLI can do most of what you can do on GitHub. A fine-grained token is safer: https://github.com/settings/personal-access-tokens")
		}
	}
	return nil
}

// readEnvFile reads a .env file on this computer. It returns the absolute
// path for the output. No message has a part of a line.
func (a *app) readEnvFile(p string) (string, []envFileVar, error) {
	if strings.TrimSpace(p) == "" {
		return "", nil, &cmdError{msg: "--env-file needs the path of a file"}
	}
	file, err := a.absPath(p)
	if err != nil {
		return "", nil, err
	}
	fail := func(text string) (string, []envFileVar, error) {
		return "", nil, &cmdError{msg: fmt.Sprintf("read the file %s: %s", oneLine(file), text)}
	}
	// Check the type before the open: the open of a FIFO waits for a writer.
	fi, err := os.Stat(file)
	switch {
	case err != nil:
		return fail(pathErrText(err))
	case !fi.Mode().IsRegular():
		return fail("it is not a file")
	}
	f, err := os.Open(file)
	if err != nil {
		return fail(pathErrText(err))
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxEnvFile+1))
	defer wipe(b)
	switch {
	case err != nil:
		return fail(pathErrText(err))
	case len(b) > maxEnvFile:
		return fail(fmt.Sprintf("it is larger than %d bytes", maxEnvFile))
	}
	vars, bad := parseEnvFile(b)
	if len(bad) > 0 {
		a.warnf("import does not understand %s of %s, and ignores it", linesText(bad), oneLine(file))
	}
	return file, vars, nil
}

// ghToken returns the token of the GitHub CLI for github.com, or "" when the
// CLI is not installed or has no login.
func (a *app) ghToken(ctx context.Context) string {
	if a.d.GitHubToken != nil {
		return a.d.GitHubToken(ctx)
	}
	return ghAuthToken(ctx)
}

// ghAuthToken runs "gh auth token".
func ghAuthToken(ctx context.Context) string {
	gh, err := exec.LookPath("gh")
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, ghTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, gh, "auth", "token", "--hostname", "github.com")
	// A program that gh starts can keep the pipe open.
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	defer wipe(out)
	if err != nil || len(out) > 1024 {
		return ""
	}
	return string(bytes.TrimSpace(out))
}
