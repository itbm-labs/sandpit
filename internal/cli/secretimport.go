package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// This file finds the API keys that the user has on this computer already,
// and copies them into the secret store: sandpit secret import and sandpit
// setup. It reads the variables of the built-in services, and the files and
// tools where the agents keep a key. It never shows a value, not a part of
// it either.
//
// The CLI uses its own table of the services for the names of the
// variables. So a daemon, also a remote one, cannot select which variables
// the CLI reads.
//
// The CLI never copies an account login (OAuth tokens) of an agent. The
// sandbox and the agent on the host would then share one refresh token, and
// the refresh of one ends the login of the other.

// The states of a key in the output of secret import.
const (
	importNew      = "new"      // the CLI can import the key
	importSet      = "set"      // the store has a secret for the service
	importDone     = "imported" // the CLI imported the key
	importReplaced = "replaced" // the CLI imported the key over another secret
	importSkipped  = "skipped"  // the user did not want the key
	importFailed   = "failed"   // the daemon refused the key
	importNotValid = "not_valid"
	importLogin    = "login" // an account login, which the CLI does not copy
)

// foundSecret is a credential that the CLI found on this computer.
type foundSecret struct {
	Service string `json:"service"`
	// Source names the place in the words of the user, for example
	// "the variable ANTHROPIC_API_KEY". It never has a part of the value.
	Source string `json:"source"`
	Status string `json:"status"`
	// Hint tells what to do, for example the command of a login.
	Hint string `json:"hint,omitempty"`
	// value is the secret. It has no JSON field, so no output can have it.
	value []byte
}

// importLimit is the largest file of an agent that the CLI reads.
const importLimit = 1 << 20

// ghToken is the format of the output of "gh auth token".
var ghToken = regexp.MustCompile(`^[A-Za-z0-9_.-]{20,1000}$`)

// homeDir returns the home folder of the user, or "".
func (a *app) homeDir() string {
	if h := a.d.Getenv("HOME"); h != "" {
		return h
	}
	h, _ := os.UserHomeDir()
	return h
}

// checkFoundValue returns why v cannot be the secret of s, or "". skip
// is true when v is not a key of the user at all.
func checkFoundValue(s credentials.Service, v []byte) (problem string, skip bool) {
	if len(v) == 0 {
		return "", true
	}
	for _, f := range append([]string{s.PlaceholderFormat}, mapValues(s.VarFormats)...) {
		// The value is a placeholder of Sandpit, for example when the CLI
		// runs in a sandbox.
		if pre, _, ok := strings.Cut(f, "%s"); ok && pre != "" && strings.HasPrefix(string(v), pre) {
			return "", true
		}
	}
	if len(v) > maxSecret {
		return fmt.Sprintf("the value is larger than %d KiB", maxSecret>>10), false
	}
	if strings.IndexFunc(string(v), func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) >= 0 {
		return "the value has a space or a control character, so it is not a key", false
	}
	return "", false
}

func mapValues(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// newFound makes the entry of a value. ok is false when the value is not a
// key of the user.
func newFound(s credentials.Service, source string, v string) (f foundSecret, ok bool) {
	b := []byte(strings.TrimSpace(v))
	problem, skip := checkFoundValue(s, b)
	if skip {
		return f, false
	}
	f = foundSecret{Service: s.Name, Source: source, Status: importNew, value: b}
	if problem != "" {
		wipe(b)
		f.Status, f.Hint, f.value = importNotValid, problem, nil
	}
	return f, true
}

// envSecret finds the key of s in the variables of this shell. The first
// variable of the service that has a key wins.
func (a *app) envSecret(s credentials.Service) (foundSecret, bool) {
	if s.Name == awsService {
		return a.envAWSKey(s)
	}
	for _, v := range s.EnvVars {
		if f, ok := newFound(s, "the variable "+v, a.d.Getenv(v)); ok {
			return f, true
		}
	}
	return foundSecret{}, false
}

// envAWSKey makes the aws secret from its two or three variables.
func (a *app) envAWSKey(s credentials.Service) (foundSecret, bool) {
	id, okID := newFound(s, "", a.d.Getenv(awsKeyIDVar))
	key, okKey := newFound(s, "", a.d.Getenv(awsSecretVar))
	token, okToken := newFound(s, "", a.d.Getenv(awsTokenVar))
	defer func() { wipe(id.value); wipe(key.value); wipe(token.value) }()
	f := foundSecret{Service: s.Name, Source: "the variables " + awsKeyIDVar + " and " + awsSecretVar, Status: importNew}
	switch {
	case !okID && !okKey:
		return f, false
	case !okID, !okKey:
		missing := awsSecretVar
		if !okID {
			missing = awsKeyIDVar
		}
		f.Status, f.Hint = importNotValid, "the variable "+missing+" is not set"
		return f, true
	}
	for _, p := range []foundSecret{id, key, token} {
		if p.Status == importNotValid {
			f.Status, f.Hint = importNotValid, p.Hint
			return f, true
		}
	}
	if okToken {
		f.Hint = "the key has a session token, so it expires; a credential helper gets a new key each time (sandpit secret helpers ls)"
	}
	b, err := awsKeyJSON(id.value, key.value, token.value)
	if err != nil {
		return f, false
	}
	f.value = b
	return f, true
}

// agentFile reads a file of an agent as JSON. It returns false when the
// file does not exist or has another format.
func agentFile(p string, v any) bool {
	raw, err := readSmallFile(p, importLimit)
	if err != nil {
		return false
	}
	defer wipe(raw)
	return json.Unmarshal(raw, v) == nil
}

// isObject tells if a JSON value is an object with a key in it.
func isObject(raw json.RawMessage) bool {
	var m map[string]json.RawMessage
	return json.Unmarshal(raw, &m) == nil && len(m) > 0
}

// ghAuthToken returns the token of the GitHub CLI for github.com, or "". gh
// keeps the token in the keychain or in a file. Its command reads both, with
// no call to GitHub.
func (a *app) ghAuthToken() string {
	if _, err := a.probes.lookPath("gh"); err != nil {
		return ""
	}
	t, err := a.probes.stdout("gh", "auth", "token", "--hostname", "github.com")
	if t = strings.TrimSpace(t); err != nil || !ghToken.MatchString(t) {
		return ""
	}
	return t
}

// agentSecrets finds the keys and the account logins of the agents on this
// computer, for the service s. named is true when the user gave the name of
// the service.
func (a *app) agentSecrets(s credentials.Service, home string, named bool) []foundSecret {
	var out []foundSecret
	add := func(source, value string) {
		if f, ok := newFound(s, source, value); ok {
			out = append(out, f)
		}
	}
	login := func(source string) {
		out = append(out, foundSecret{Service: s.Name, Source: source, Status: importLogin,
			Hint: "Sandpit does not copy an account login; log in for the sandboxes with: sandpit secret login " + s.Name})
	}
	dir := func(variable string, parts ...string) string {
		if d := a.d.Getenv(variable); d != "" {
			return d
		}
		return filepath.Join(append([]string{home}, parts...)...)
	}
	switch s.Name {
	case "openai":
		var f struct {
			Key    string          `json:"OPENAI_API_KEY"`
			Tokens json.RawMessage `json:"tokens"`
		}
		if agentFile(filepath.Join(dir("CODEX_HOME", ".codex"), "auth.json"), &f) {
			// A ChatGPT login can also have a key in the file. The login is
			// what the user selected.
			if isObject(f.Tokens) {
				login("the ChatGPT login of Codex")
			} else {
				add("the login of Codex with an API key", f.Key)
			}
		}
	case "anthropic":
		var f struct {
			OAuth json.RawMessage `json:"claudeAiOauth"`
		}
		found := agentFile(filepath.Join(dir("CLAUDE_CONFIG_DIR", ".claude"), ".credentials.json"), &f) && isObject(f.OAuth)
		if !found && a.probes.goos == "darwin" {
			// The command shows the attributes of the item. It shows the
			// value only with -w or -g.
			_, err := a.probes.stdout("security", "find-generic-password", "-s", "Claude Code-credentials")
			found = err == nil
		}
		if found {
			login("the account login of Claude Code")
		}
	case "google":
		var f struct {
			Refresh string `json:"refresh_token"`
		}
		if agentFile(filepath.Join(home, ".gemini", "oauth_creds.json"), &f) && f.Refresh != "" {
			login("the Google login of Gemini CLI")
		}
	case "github":
		add("the login of the GitHub CLI (gh)", a.ghAuthToken())
	case "copilot":
		// Copilot CLI takes the token of gh, but not a classic token. The
		// user selects it by name, because the token has more rights than
		// Copilot needs.
		if named {
			if t := a.ghAuthToken(); strings.HasPrefix(t, "gho_") || strings.HasPrefix(t, "github_pat_") {
				add("the login of the GitHub CLI (gh)", t)
			}
		}
	}
	// OpenCode has the keys of all its providers in one file. The names of
	// its providers are the names of the services.
	if s.Name != awsService && s.Name != "github" && s.Name != "copilot" {
		var f map[string]json.RawMessage
		if agentFile(filepath.Join(dir("XDG_DATA_HOME", ".local", "share"), "opencode", "auth.json"), &f) {
			var p struct {
				Type string `json:"type"`
				Key  string `json:"key"`
			}
			if json.Unmarshal(f[s.Name], &p) == nil && p.Type == "api" {
				add("the login of OpenCode with an API key", p.Key)
			}
		}
	}
	return out
}

// findSecrets finds the credentials of this computer for the services
// names, or for all services when names is empty. Each service has at most
// one key, and the key of a variable wins, and at most one account login. A
// key of a service that has a secret in the scope has the state set.
func (a *app) findSecrets(ctx context.Context, c *client.Client, scope string, names []string) ([]foundSecret, error) {
	services, err := c.ListServices(ctx)
	if err != nil {
		return nil, err
	}
	known := map[string]api.Service{}
	for _, s := range services {
		if serviceAvailable(s) {
			known[s.Name] = s
		}
	}
	list, err := c.ListSecrets(ctx)
	if err != nil {
		return nil, err
	}
	set := map[string]bool{}
	for _, s := range list {
		if s.Scope == scope {
			set[s.Name] = true
		}
	}
	home := a.homeDir()
	out := []foundSecret{}
	for _, s := range credentials.Services() {
		svc, ok := known[s.Name]
		if !ok || len(names) > 0 && !slices.Contains(names, s.Name) {
			continue
		}
		var all []foundSecret
		if f, ok := a.envSecret(s); ok {
			all = append(all, f)
		}
		all = append(all, a.agentSecrets(s, home, slices.Contains(names, s.Name))...)
		key, login := false, false
		for _, f := range all {
			switch {
			case f.Status == importLogin:
				if login || set[s.Name] || svc.LoginMethods == nil || len(*svc.LoginMethods) == 0 {
					continue
				}
				login = true
			case key:
				wipe(f.value)
				continue
			default:
				key = f.Status == importNew
				if key && set[s.Name] {
					f.Status = importSet
				}
			}
			out = append(out, f)
		}
	}
	return out, nil
}

// broadSecret tells if a secret gives an agent rights that it does not need
// for its work with a model. The CLI then does not import the key by
// default. All built-in agents get the github service.
func broadSecret(service string) bool { return service == "github" }

// importQuestion is the question for a key. def is the answer of the Enter
// key.
func importQuestion(f foundSecret) (question string, def bool) {
	if f.Status == importSet {
		return fmt.Sprintf("A secret for %s is set already. Replace it with %s?", f.Service, f.Source), false
	}
	if broadSecret(f.Service) {
		return fmt.Sprintf("Import %s from %s? The agents can then use all rights of this token.", f.Service, f.Source), false
	}
	return fmt.Sprintf("Import %s from %s?", f.Service, f.Source), true
}

// importSecret stores the key of f, and changes the state of f. In the
// JSON mode it prints nothing.
func (a *app) importSecret(ctx context.Context, c *client.Client, scope string, f *foundSecret) error {
	was := f.Status
	var err error
	if a.jsonOut() {
		_, err = c.PutSecret(ctx, scope, f.Service, string(f.value))
	} else {
		err = a.putSecret(ctx, c, scope, f.Service, string(f.value))
	}
	wipe(f.value)
	f.value = nil
	if err != nil {
		f.Status, f.Hint = importFailed, clean(err.Error())
		return err
	}
	f.Status = importDone
	if was == importSet {
		f.Status = importReplaced
	}
	return nil
}

func (a *app) secretImportCmd() *cobra.Command {
	var (
		all, dryRun, force bool
		sandbox            string
	)
	cmd := &cobra.Command{
		Use:   "import [SERVICE...] [--all] [--dry-run] [--force] [--sandbox NAME]",
		Short: "Find the API keys on this computer and copy them into the secret store",
		Long: `Import looks for the keys of the built-in services on this computer, and
copies the keys that you select into the secret store:

  - the variables of the services in this shell, for example
    ANTHROPIC_API_KEY (see: sandpit services),
  - the API keys that Codex and OpenCode keep in their files,
  - the token of the GitHub CLI (gh). Import uses it for the service
    github, and for copilot when you give that name.

In a terminal, import asks for each key. With the name of a service, import
copies the key of that service and does not ask. With --all, import copies
each key that it finds, also the GitHub token, and does not ask. A secret
that is set already stays, unless you agree to replace it or give --force.

Import never shows a value or a part of it. --dry-run shows only the names
and the places, and changes nothing.

Import does not copy an account login of an agent, for example a Claude or
ChatGPT subscription. The agent on this computer and the sandboxes would
share one login, and one of them would lose it. Import shows the command of
the login in its place: sandpit secret login SERVICE.

The organisation policy can turn import off (secrets.import_env: off).`,
		Example: `  sandpit secret import
  sandpit secret import --dry-run
  sandpit secret import anthropic openai
  sandpit secret import --all`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if all && len(args) > 0 {
				return usagef(cmd, "give the names of services or --all, not both")
			}
			for _, n := range args {
				if _, ok := credentials.LookupService(n); !ok {
					return usagef(cmd, "no built-in service has the name %q; see: sandpit services", clean(n))
				}
			}
			ask := !all && !dryRun && len(args) == 0
			if ask && !a.canAsk() {
				return &cmdError{msg: "secret import cannot ask which keys to import, because it has no terminal or has --no-input",
					hint: "See the keys with: sandpit secret import --dry-run. Import them with: sandpit secret import --all"}
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			if err := a.checkImportEnv(ctx, c); err != nil {
				return err
			}
			scope := secretScope(sandbox)
			list, err := a.findSecrets(ctx, c, scope, args)
			if err != nil {
				return err
			}
			defer func() {
				for _, f := range list {
					wipe(f.value)
				}
			}()
			failed := 0
			for i := range list {
				f := &list[i]
				if dryRun || f.Status != importNew && f.Status != importSet {
					continue
				}
				replace := f.Status == importSet
				yes := !replace || force
				if ask && !(replace && force) || !yes && a.canAsk() && !all {
					q, def := importQuestion(*f)
					if yes, err = a.askDefault(ctx, q, def); err != nil {
						return err
					}
					if !yes && !replace {
						f.Status = importSkipped
					}
				}
				if !yes {
					continue
				}
				if err := a.importSecret(ctx, c, scope, f); err != nil {
					failed++
					a.warnf("cannot import %s: %s", f.Service, f.Hint)
				}
			}
			if err := a.printImport(list, args, dryRun, ask); err != nil {
				return err
			}
			for _, n := range args {
				has := func(status ...string) bool {
					return slices.ContainsFunc(list, func(f foundSecret) bool { return f.Service == n && slices.Contains(status, f.Status) })
				}
				switch {
				case has(importNew, importSet, importDone, importReplaced, importFailed):
				case has(importLogin):
					return &cmdError{msg: "found no key for " + n + " on this computer, only an account login", hint: "Log in for the sandboxes with: sandpit secret login " + n}
				default:
					return &cmdError{msg: "found no key for " + n + " on this computer", hint: "Set it with: sandpit secret set " + n}
				}
			}
			if failed > 0 {
				return &cmdError{msg: fmt.Sprintf("could not import %d of the keys", failed)}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "import each key that import finds, and ask nothing")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show what import finds, and change nothing")
	cmd.Flags().BoolVarP(&force, "force", "f", false, "replace the secrets that are set already")
	cmd.Flags().StringVar(&sandbox, "sandbox", "", "scope: one sandbox (default: global)")
	return cmd
}

// printImport prints the result of secret import. importSecret printed a
// line for each new secret already.
func (a *app) printImport(list []foundSecret, names []string, dryRun, asked bool) error {
	if a.jsonOut() {
		return a.printJSON(list)
	}
	if dryRun && len(list) > 0 {
		if a.quiet {
			for _, f := range list {
				if f.Status == importNew {
					fmt.Fprintln(a.out, f.Service)
				}
			}
			return nil
		}
		t := newTable(a.out, "SERVICE", "FOUND IN", "STATE")
		for _, f := range list {
			t.row(f.Service, f.Source, importState(f))
		}
		return t.flush()
	}
	for _, f := range list {
		switch f.Status {
		case importSet:
			if !asked {
				a.infof("%s is set already. To replace it with %s: sandpit secret import %s --force", f.Service, f.Source, f.Service)
			}
		case importLogin:
			a.infof("%s: found %s. %s", f.Service, f.Source, f.Hint)
		case importNotValid:
			a.infof("%s: cannot use %s: %s", f.Service, f.Source, f.Hint)
		case importDone, importReplaced:
			if f.Hint != "" {
				a.infof("%s: %s", f.Service, f.Hint)
			}
		}
	}
	if len(list) == 0 && len(names) == 0 {
		a.infof("Found no keys in the variables of this shell or in the files of the agents. Set a key with: sandpit secret set SERVICE. Log in with an account: sandpit secret login SERVICE.")
	}
	return nil
}

// importState is the text of a state in the table of --dry-run.
func importState(f foundSecret) string {
	switch f.Status {
	case importNew:
		if broadSecret(f.Service) {
			return "can be imported; the agents then get all rights of the token"
		}
		return "can be imported"
	case importSet:
		return "is set already"
	case importNotValid:
		return "cannot be used: " + f.Hint
	}
	return f.Hint
}
