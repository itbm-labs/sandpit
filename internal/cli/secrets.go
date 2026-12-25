package cli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/hostopen"
	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// maxSecret is the largest secret value that the CLI reads.
const maxSecret = 64 << 10

func (a *app) secretCmd() *cobra.Command {
	cmd := groupCmd("secret", "Manage credentials")
	cmd.Long = `Secret manages the credentials of the sandboxes. The daemon keeps each
secret in the OS keychain. On a host with no keychain, for example a server,
it uses a file: sandpit doctor tells if this file is encrypted. The proxy
writes the secret into the requests to the bound hosts. A sandbox sees only a
placeholder. No command shows a secret value.

For a service with an OAuth login, for example a Claude or ChatGPT
subscription or a Google account, "sandpit secret login" runs the login on
the host. The tokens stay on the host.

A secret can also get its value from a credential helper: a program on the
host that reads a password manager or a secret manager. The value stays in
that manager. Set such a secret with "sandpit secret set NAME --helper
HELPER --key KEY". List the helpers with "sandpit secret helpers ls".

A secret is for all sandboxes (the global scope), for one sandbox
(--sandbox), or for an account (--account). An account has another secret
for a service, for example a key for your work. Only the sandboxes that you
make with --account use it.`
	cmd.AddCommand(a.secretSetCmd(), a.secretSetCustomCmd(), a.secretLsCmd(), a.secretVerifyCmd(), a.secretRmCmd(), a.secretLoginCmd(), a.secretImportCmd(), a.secretImportEnvCmd(), a.servicesCmd(), a.secretHelpersCmd())
	return cmd
}

func secretScope(sandbox string) string {
	if sandbox == "" {
		return "global"
	}
	return sandbox
}

// wipe overwrites a secret buffer.
func wipe(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// readSecret reads a secret value from stdin or from a prompt with no
// echo. It never takes the value from the command line.
func (a *app) readSecret(ctx context.Context, name string, fromStdin bool) ([]byte, error) {
	return a.readSecretFor(ctx, "secret set", fmt.Sprintf("sandpit secret set %s --value-stdin < FILE", name), name, fromStdin)
}

// readSecretFor is readSecret for the command use, for example "secret
// set-custom". retry is the command line in the hint for --no-input.
func (a *app) readSecretFor(ctx context.Context, use, retry, name string, fromStdin bool) ([]byte, error) {
	if fromStdin || !a.term.StdinIsTerminal() {
		b, err := io.ReadAll(io.LimitReader(a.stdin, maxSecret+1))
		if err != nil {
			return nil, &cmdError{msg: "read the secret from stdin: " + err.Error()}
		}
		if len(b) > maxSecret {
			wipe(b)
			return nil, &cmdError{msg: fmt.Sprintf("the secret is longer than %d bytes", maxSecret)}
		}
		v := bytes.TrimSuffix(bytes.TrimSuffix(b, []byte("\n")), []byte("\r"))
		return v, nil
	}
	if a.noInput {
		return nil, &cmdError{
			msg:  use + " needs a value, and --no-input does not let it ask",
			hint: "Give the value on stdin: " + clean(retry),
		}
	}
	b, err := a.readKey(ctx, fmt.Sprintf("Value for %s (no echo): ", name))
	if err != nil {
		return nil, err
	}
	return bytes.TrimSpace(b), nil
}

// readSecretFile reads a secret value from the file p on this computer,
// with one line end at the end removed. The CLI sends the value to the
// daemon, also when the daemon is on a remote host. The errors name the
// file, never the value.
func (a *app) readSecretFile(p string) ([]byte, error) {
	file, err := a.absPath(p)
	if err != nil {
		return nil, err
	}
	// Check the type before the open: the open of a FIFO waits for a
	// writer.
	fi, err := os.Stat(file)
	if err != nil {
		return nil, &cmdError{msg: fmt.Sprintf("read the secret file %s: %s", file, pathErrText(err))}
	}
	if !fi.Mode().IsRegular() {
		return nil, &cmdError{msg: fmt.Sprintf("the secret file %s is not a file", file)}
	}
	f, err := os.Open(file)
	if err != nil {
		return nil, &cmdError{msg: fmt.Sprintf("read the secret file %s: %s", file, pathErrText(err))}
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, &cmdError{msg: fmt.Sprintf("the secret file %s is not a file", file)}
	}
	b, err := io.ReadAll(io.LimitReader(f, maxSecret+1))
	if err != nil {
		wipe(b)
		return nil, &cmdError{msg: fmt.Sprintf("read the secret file %s: %s", file, pathErrText(err))}
	}
	if len(b) > maxSecret {
		wipe(b)
		return nil, &cmdError{msg: fmt.Sprintf("the secret in %s is longer than %d bytes", file, maxSecret)}
	}
	return bytes.TrimSuffix(bytes.TrimSuffix(b, []byte("\n")), []byte("\r")), nil
}

// secretSource checks the flags that give a secret value: --value-stdin
// and --from-file go one at a time.
func secretSource(cmd *cobra.Command, fromStdin bool, fromFile string) error {
	if fromStdin && fromFile != "" {
		return usagef(cmd, "give the value on stdin (--value-stdin) or in a file (--from-file), not both")
	}
	if cmd.Flags().Changed("from-file") && strings.TrimSpace(fromFile) == "" {
		return usagef(cmd, "--from-file needs the path of a file")
	}
	return nil
}

func (a *app) secretSetCmd() *cobra.Command {
	var (
		sf        secretScopeFlags
		fromStdin bool
		fromFile  string
		oauth     bool
		verify    bool
		hf        helperFlags
	)
	cmd := &cobra.Command{
		Use:   "set SERVICE [--sandbox NAME | --account NAME] [--verify] [--value-stdin | --from-file FILE | --oauth | --helper HELPER --key KEY [--cache D]]",
		Short: "Set the secret of a service",
		Long: `Set stores the secret of a built-in service, for example anthropic, in the
keychain. In a terminal, set asks for the value with no echo. Else it reads
the value from stdin. With --from-file FILE, set reads the value from a
file on this computer. The command line never holds the value, so the value
is not in the shell history or the process list. On a remote host
(--host), the CLI reads the value here and sends it to the daemon on the
server.

The scope is global, or one sandbox with --sandbox. A sandbox secret wins
over a global secret. List the services with "sandpit services".

With --account NAME, the secret is for the account NAME. Only a sandbox that
you make with "sandpit run --account NAME" uses it. This sandbox does not
use the global secret of the service.

A running sandbox gets a new secret at once. A process that runs keeps its
variables, so set names the sandboxes where you must start the agent again.

Set warns when the value does not look like a value of the service. With
--verify, the daemon then asks the server of the service if it accepts the
value. Set returns exit code 1 when the server refuses it. The secret stays
set. Set also warns when the host has no keychain and cannot encrypt the
secret file of the daemon.

The value of aws is an AWS key. In a terminal, set asks for the access key
ID, the secret access key and an optional session token. On stdin, set
reads the key as JSON in the credential_process format of the AWS CLI.

For a custom secret that exists, set changes only the value. The host and
the variables stay the same. To make a custom secret, use
"sandpit secret set-custom".

For another name that a kit credential uses, set stores a kit secret. A
kit secret has no host and no guest variable. Only the kit credential with
this name sends the value. In the global scope, the kit credential can be
in a sandbox or in a kit on the host.

With --oauth, set takes no value. It runs an OAuth login on the host with
the default method, as "sandpit secret login SERVICE" does. For the other
options of a login, use "sandpit secret login".

With --helper, set takes no value. The secret gets its value from the
credential helper HELPER, with the key KEY. The daemon runs the program
sandpit-credential-HELPER on the host when a sandbox needs the value. The
daemon removes the value that its store has for the secret. The daemon
keeps the value of the helper in memory for the time of --cache. The
default is the setting credential_helpers.cache_ttl (5 minutes). The time
is 0, or from 10s to 24h. Set runs the helper one time. When the helper
fails, set shows its error and returns exit code 1, and the secret stays
set. --helper also works for a custom secret that exists. List the helpers
with "sandpit secret helpers ls", and the keys of a helper with "sandpit
secret helpers keys HELPER".`,
		Example: `  sandpit secret set anthropic
  sandpit secret set github --sandbox claude-my-app
  sandpit secret set github --account work --verify
  sandpit secret set openai --oauth
  pass show openai | sandpit secret set openai --value-stdin
  sandpit secret set github --from-file ~/.config/tokens/github
  sandpit secret set github --helper pass --key tokens/github --cache 1h
  aws configure export-credentials --format process | sandpit secret set aws --value-stdin`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 1 {
				return usagef(cmd, "secret set takes only the SERVICE name; give the value at the prompt or on stdin (--value-stdin), never as an argument")
			}
			if len(args) == 0 {
				return usagef(cmd, "secret set needs a SERVICE name, for example: sandpit secret set anthropic")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if err := secretSource(cmd, fromStdin, fromFile); err != nil {
				return err
			}
			if err := hf.check(cmd, fromStdin || fromFile != "" || oauth); err != nil {
				return err
			}
			scope, err := sf.scope(cmd)
			if err != nil {
				return err
			}
			if verify && oauth {
				return usagef(cmd, "--verify goes with a value, not with --oauth: the login itself shows that the service accepts it")
			}
			if hf.helper != "" {
				ref, err := hf.ref(cmd)
				if err != nil {
					return err
				}
				c, err := a.client()
				if err != nil {
					return err
				}
				return a.setHelperSecret(cmd.Context(), c, scope, name, ref, verify)
			}
			if oauth {
				if fromStdin || fromFile != "" {
					return usagef(cmd, "--oauth runs a login and takes no value, so do not give --value-stdin or --from-file with it")
				}
				return a.oauthLogin(cmd.Context(), cmd.CommandPath(), name, loginOpts{scope: scope, timeout: defaultLoginTimeout})
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			// Check the name before the question for the value.
			if err := a.checkSecret(cmd.Context(), c, scope, name, nil); err != nil {
				return err
			}
			var v []byte
			switch {
			case fromFile != "":
				v, err = a.readSecretFile(fromFile)
			case name == awsService && !fromStdin && a.term.StdinIsTerminal():
				v, err = a.readAWSKey(cmd.Context())
			default:
				v, err = a.readSecret(cmd.Context(), name, fromStdin)
			}
			if err != nil {
				return err
			}
			defer wipe(v)
			if len(v) == 0 {
				return &cmdError{msg: "the secret is empty"}
			}
			return a.putSecret(cmd.Context(), c, scope, name, string(v), verify)
		},
	}
	sf.add(cmd, a)
	cmd.Flags().BoolVar(&fromStdin, "value-stdin", false, "read the value from stdin")
	cmd.Flags().StringVar(&fromFile, "from-file", "", "read the value from FILE on this computer")
	cmd.Flags().BoolVar(&oauth, "oauth", false, "run an OAuth login on the host in place of a value (see: sandpit secret login)")
	cmd.Flags().BoolVar(&verify, "verify", false, "ask the service if it accepts the value")
	hf.add(cmd)
	return cmd
}

// awsService is the credential service whose value is an AWS key.
const awsService = "aws"

// The variables of an AWS key in the environment of the AWS CLI and SDKs.
const (
	awsKeyIDVar  = "AWS_ACCESS_KEY_ID"
	awsSecretVar = "AWS_SECRET_ACCESS_KEY"
	awsTokenVar  = "AWS_SESSION_TOKEN"
)

// awsKeyJSON returns an AWS key in the credential_process format, which
// the daemon checks and stores. An empty token is left out.
func awsKeyJSON(id, secret, token []byte) ([]byte, error) {
	b, err := json.Marshal(struct {
		Version         int    `json:"Version"`
		AccessKeyID     string `json:"AccessKeyId"`
		SecretAccessKey string `json:"SecretAccessKey"`
		SessionToken    string `json:"SessionToken,omitempty"`
	}{1, string(id), string(secret), string(token)})
	if err != nil {
		return nil, &cmdError{msg: "make the aws secret: " + err.Error()}
	}
	return b, nil
}

// readAWSKey asks for the parts of an AWS key with no echo. It returns the
// key in the credential_process format.
func (a *app) readAWSKey(ctx context.Context) ([]byte, error) {
	if a.noInput {
		return nil, &cmdError{
			msg:  "secret set needs a value, and --no-input does not let it ask",
			hint: "Give the key on stdin: aws configure export-credentials --format process | sandpit secret set aws --value-stdin",
		}
	}
	ask := func(prompt string) ([]byte, error) {
		b, err := a.readKey(ctx, prompt)
		if err != nil {
			return nil, err
		}
		return bytes.TrimSpace(b), nil
	}
	id, err := ask("AWS access key ID (no echo): ")
	defer wipe(id)
	if err != nil {
		return nil, err
	}
	if len(id) == 0 {
		return nil, &cmdError{msg: "the access key ID is empty"}
	}
	secret, err := ask("AWS secret access key (no echo): ")
	defer wipe(secret)
	if err != nil {
		return nil, err
	}
	if len(secret) == 0 {
		return nil, &cmdError{msg: "the secret access key is empty"}
	}
	token, err := ask("AWS session token (no echo; press Enter if you have none): ")
	defer wipe(token)
	if err != nil {
		return nil, err
	}
	return awsKeyJSON(id, secret, token)
}

func (a *app) putSecret(ctx context.Context, c *client.Client, scope, name, value string, verify bool) error {
	s, err := c.PutSecret(ctx, scope, name, value)
	if err != nil {
		return err
	}
	return a.secretDone(ctx, c, s, verify)
}

// customFlags are the options of secret set-custom that give the definition.
type customFlags struct {
	hosts, env, in []string
	prefix         string
	keepValue      bool
}

// spec returns the definition of the options.
func (f *customFlags) spec(cmd *cobra.Command) (api.CustomSecretSpec, error) {
	var spec api.CustomSecretSpec
	hosts := splitList(f.hosts)
	switch {
	case len(hosts) == 1 && !strings.Contains(hosts[0], "*"):
		// An older daemon knows only host.
		spec.Host = &hosts[0]
	case len(hosts) > 0:
		spec.Hosts = &hosts
	case !f.keepValue:
		return spec, usagef(cmd, "secret set-custom needs the host that gets the value: --host HOST")
	}
	places, err := placesOf(cmd, f.in)
	if err != nil {
		return spec, err
	}
	if len(places) > 0 {
		spec.Places = &places
	}
	if e := splitList(f.env); len(e) > 0 {
		spec.Env = &e
	}
	if cmd.Flags().Changed("prefix") {
		spec.Prefix = &f.prefix
	}
	return spec, nil
}

// args returns the options as text for a command line in a hint.
func (f *customFlags) args(cmd *cobra.Command) string {
	var b strings.Builder
	for _, h := range splitList(f.hosts) {
		b.WriteString(" --host " + shellquote.Word(h))
	}
	if in := splitList(f.in); len(in) > 0 {
		b.WriteString(" --in " + strings.Join(in, ","))
	}
	if e := splitList(f.env); len(e) > 0 {
		b.WriteString(" --env " + strings.Join(e, ","))
	}
	if cmd.Flags().Changed("prefix") {
		fmt.Fprintf(&b, " --prefix %q", f.prefix)
	}
	return b.String()
}

func (a *app) secretSetCustomCmd() *cobra.Command {
	var (
		cf        customFlags
		sandbox   string
		fromStdin bool
		fromFile  string
		allow     bool
		hf        helperFlags
	)
	cmd := &cobra.Command{
		Use:   "set-custom NAME --host HOST [--host HOST]... [--in header,query,body] [--env VAR]... [--prefix P] [--sandbox NAME] [--allow] [--value-stdin | --from-file FILE | --keep-value | --helper HELPER --key KEY [--cache D]]",
		Short: "Set a custom secret for one or more hosts",
		Long: `Set-custom stores a secret of your own for one or more hosts, for example the
API key of a service that is not built in. In a terminal, set-custom asks for
the value with no echo. Else it reads the value from stdin. With --from-file
FILE, set-custom reads the value from a file on this computer. The command
line never holds the value.

A sandbox gets a placeholder in each variable of --env. With no --env, the
variable is NAME in upper case, with "_" for each "-" and ".". The
placeholder is the prefix and 32 random characters. The default prefix is
sandpit-cs-. Give --prefix when a tool checks the start of the key.

The gateway replaces the placeholder with the value only in HTTPS requests
to the hosts of --host, and only in the header values. When the service needs
the value in the query of the URL or in the body, give the places with --in,
for example --in header,body. An agent that can write the value into a body
can also write it into a text that it reads again, for example a comment or a
file on the same service. So give only the places that the service needs. The
gateway does not change the URL path. The placeholder in another place, and
the placeholder or the value in a request to another host, stops the request.

HOST is a host name or an IP address, with an optional :PORT. Give --host
again for each host, 32 at most. "*.example.com" is for the names with one
more label, and "**.example.com" is for all names below example.com. The
domain must belong to one owner: "*.com" and "*.github.io" are not valid. Give
the exact names when you know them. Put a wildcard in quotes, because the
shell also uses the character.

The value must have at least 8 bytes. The scope is global, or one sandbox with
--sandbox. Set-custom warns when a variable is also a variable of a built-in
service, and when the network policy does not allow a host. With --allow,
set-custom adds an allow rule for these hosts, in the same scope.

A running sandbox gets the placeholder at once. A process that runs keeps
its variables, so start the agent again: set-custom names the sandboxes. A
stopped sandbox gets the placeholder at its next start. A new value or a new
host has an effect at once. Run set-custom again to replace the definition.
With --keep-value, set-custom asks for no value: it changes only the parts of
the definition that you give, and keeps the value and the other parts. To
change only the value, run "sandpit secret set NAME".

With --helper, set-custom takes no value. The new custom secret gets its
value from the credential helper HELPER, with the key KEY, as with
"sandpit secret set NAME --helper". NAME must be new in the scope. To change
the helper of a custom secret that exists, run "sandpit secret set NAME
--helper HELPER --key KEY".`,
		Example: `  sandpit secret set-custom stripe --host api.stripe.com --env STRIPE_API_KEY --prefix sk_test_
  pass show jira | sandpit secret set-custom jira --host jira.example.com:8443 --value-stdin
  sandpit secret set-custom grafana --host grafana.example.com --sandbox claude-my-app --allow
  sandpit secret set-custom tracker --host api.example.com --host uploads.example.com
  sandpit secret set-custom tracker --in header,body --keep-value
  sandpit secret set-custom jira --host jira.example.com --helper vault --key kv/jira`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 1 {
				return usagef(cmd, "secret set-custom takes only the NAME; give the value at the prompt or on stdin (--value-stdin), never as an argument")
			}
			if len(args) == 0 {
				return usagef(cmd, "secret set-custom needs a NAME, for example: sandpit secret set-custom stripe --host api.stripe.com")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if err := secretSource(cmd, fromStdin, fromFile); err != nil {
				return err
			}
			if err := hf.check(cmd, fromStdin || fromFile != ""); err != nil {
				return err
			}
			if cf.keepValue && (fromStdin || fromFile != "" || hf.helper != "") {
				return usagef(cmd, "--keep-value keeps the value that the secret has, so do not give --value-stdin, --from-file or --helper with it")
			}
			spec, err := cf.spec(cmd)
			if err != nil {
				return err
			}
			var ref api.SecretHelperRef
			if hf.helper != "" {
				if ref, err = hf.ref(cmd); err != nil {
					return err
				}
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			scope := secretScope(sandbox)
			switch {
			case hf.helper != "":
				return a.setCustomHelper(cmd.Context(), c, sandbox, name, spec, ref, allow)
			case cf.keepValue:
				s, err := c.RedefineCustomSecret(cmd.Context(), scope, name, spec)
				if err != nil {
					return err
				}
				return a.customDone(cmd.Context(), c, s, sandbox, allow)
			}
			// Check the definition before the question for the value.
			if err := a.checkSecret(cmd.Context(), c, scope, name, &spec); err != nil {
				return err
			}
			// The hint for --no-input repeats the definition and the scope.
			retry := "sandpit secret set-custom " + name + cf.args(cmd)
			if sandbox != "" {
				retry += " --sandbox " + sandbox
			}
			if allow {
				retry += " --allow"
			}
			retry += " --value-stdin < FILE"
			var v []byte
			if fromFile != "" {
				v, err = a.readSecretFile(fromFile)
			} else {
				v, err = a.readSecretFor(cmd.Context(), "secret set-custom", retry, name, fromStdin)
			}
			if err != nil {
				return err
			}
			defer wipe(v)
			if len(v) == 0 {
				return &cmdError{msg: "the secret is empty"}
			}
			s, err := c.PutCustomSecret(cmd.Context(), scope, name, string(v), spec)
			if err != nil {
				return err
			}
			return a.customDone(cmd.Context(), c, s, sandbox, allow)
		},
	}
	cmd.Flags().StringArrayVar(&cf.hosts, "host", nil, "a host that gets the value: HOST, HOST:PORT or a wildcard such as '*.example.com'; repeat it, or give hosts with commas (required)")
	cmd.Flags().StringArrayVar(&cf.in, "in", nil, "the places of a request that get the value: header, query and body; repeat it, or give places with commas (default: header)")
	cmd.Flags().StringArrayVar(&cf.env, "env", nil, "a guest variable that gets the placeholder; repeat it, or give names with commas (default: NAME in upper case)")
	cmd.Flags().StringVar(&cf.prefix, "prefix", "", "the start of the placeholder, at most 32 of A-Z, a-z, 0-9, '.', '_', '~' and '-' (default: sandpit-cs-)")
	cmd.Flags().BoolVar(&cf.keepValue, "keep-value", false, "change the definition of a custom secret, and keep its value")
	cmd.Flags().StringVar(&sandbox, "sandbox", "", "scope: one sandbox (default: global)")
	_ = cmd.RegisterFlagCompletionFunc("sandbox", a.completeSandboxes)
	cmd.Flags().BoolVar(&allow, "allow", false, "allow the hosts in the network policy, in the same scope")
	cmd.Flags().BoolVar(&fromStdin, "value-stdin", false, "read the value from stdin")
	cmd.Flags().StringVar(&fromFile, "from-file", "", "read the value from FILE on this computer")
	hf.add(cmd)
	return cmd
}

// customDone prints the custom secret s that set-custom made, and the
// warnings for it. With allow, it adds a policy rule for the hosts that the
// policy does not allow.
func (a *app) customDone(ctx context.Context, c *client.Client, s *api.Secret, sandbox string, allow bool) error {
	if a.jsonOut() {
		if err := a.printJSON(s); err != nil {
			return err
		}
	} else {
		store := str(s.Store)
		if store != "" {
			store = " in the " + store + " store"
		}
		hosts := strs(s.Hosts)
		text := "host " + strings.Join(hosts, ", ")
		if len(hosts) != 1 {
			text = "hosts " + strings.Join(hosts, ", ")
		}
		if p := placesText(s); p != "" && !headerOnly(s) {
			text += ", places " + p
		}
		if _, err := fmt.Fprintf(a.out, "Custom secret %s is set for %s%s: %s, variables %s.\n",
			clean(s.Name), clean(scopeName(s.Scope)), clean(store), clean(text), clean(strings.Join(strs(s.Env), ", "))); err != nil {
			return err
		}
		a.secretWarnings(s)
		a.plainStoreWarning(s)
	}
	a.customEnvWarnings(ctx, c, s)
	if err := a.customPolicy(ctx, c, s, sandbox, allow); err != nil {
		return err
	}
	if s.Sandboxes == nil {
		// A daemon of an earlier version.
		a.infof("A sandbox gets the placeholder at its next start. Restart a running sandbox to use a new custom secret.")
		return nil
	}
	a.infof("A stopped sandbox gets the placeholder at its next start.")
	a.tellSandboxes(ctx, c, *s.Sandboxes)
	return nil
}

// customEnvWarnings warns when a guest variable of the custom secret s is
// also a variable of a built-in service. The secret is set already, so a
// check that fails gives no warning and no error.
func (a *app) customEnvWarnings(ctx context.Context, c *client.Client, s *api.Secret) {
	services, err := c.ListServices(ctx)
	if err != nil {
		return
	}
	for _, e := range strs(s.Env) {
		for _, svc := range services {
			if slices.Contains(svc.Env, e) {
				a.warnf("the variable %s is also a variable of the built-in service %s. In a sandbox, %s gets the placeholder of the custom secret %s, not the placeholder of %s.",
					clean(e), clean(svc.Name), clean(e), clean(s.Name), clean(svc.Name))
			}
		}
	}
}

// maxPolicyChecks limits the policy checks for one custom secret: a secret
// can have 32 hosts, and a user can have many sandboxes.
const maxPolicyChecks = 100

// customPolicy warns when the network policy does not allow a host of the
// custom secret s. For a global secret, it also looks at the rules of each
// sandbox: a rule can allow the host in only some sandboxes. With allow, it
// adds a rule in place of the warning. A check that fails gives no warning
// and no error.
func (a *app) customPolicy(ctx context.Context, c *client.Client, s *api.Secret, sandbox string, allow bool) error {
	scopeFlag := ""
	if sandbox != "" {
		scopeFlag = " --sandbox " + sandbox
	}
	var denied []string
	for _, host := range strs(s.Hosts) {
		res := a.checkSecretHost(ctx, c, host, sandbox)
		if res == nil || res.Decision == api.PolicyCheckResultDecisionAllow {
			continue
		}
		denied = append(denied, host)
		if allow {
			continue
		}
		dest := fmt.Sprintf("%s:%d", clean(hostOnly(host)), res.Port)
		cmd := clean("sandpit policy allow network " + shellquote.Word(host) + scopeFlag)
		switch boxes := a.sandboxesWith(ctx, c, host, sandbox, len(denied)); {
		case len(boxes) > 0:
			a.warnf("the network policy allows %s only in the sandbox %s, so only this sandbox can use the secret. To allow the host in all sandboxes, run: %s",
				dest, clean(strings.Join(boxes, ", ")), cmd)
		case res.Decision == api.PolicyCheckResultDecisionAsk:
			a.warnf("the network policy allows %s only after an approval (rule %s). Allow the host with: %s", dest, clean(res.RuleId), cmd)
		default:
			a.warnf("the network policy does not allow %s (rule %s), so a sandbox cannot use the secret. Allow the host with: %s", dest, clean(res.RuleId), cmd)
		}
	}
	if !allow || len(denied) == 0 {
		return nil
	}
	req := api.PolicyRuleCreate{Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: denied}
	if sandbox != "" {
		req.Sandbox = &sandbox
	}
	r, err := c.CreatePolicyRule(ctx, req)
	if err != nil {
		_, msg, hint := classify(err)
		return &cmdError{msg: fmt.Sprintf("the secret %s is set, but Sandpit did not allow its hosts: %s", clean(s.Name), msg), hint: hint}
	}
	a.infof("Added rule %s: %s (%s).", clean(r.Id), ruleSummary(*r), clean(ruleScope(*r)))
	for _, w := range strs(r.Warnings) {
		a.warnf("%s", oneLine(w))
	}
	return nil
}

// hostOnly returns a host of a custom secret with no port.
func hostOnly(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	return host
}

// checkSecretHost asks the policy about a host of a custom secret. For a
// wildcard, it asks about one name that the wildcard has. It returns nil when
// the check is not possible.
func (a *app) checkSecretHost(ctx context.Context, c *client.Client, host, sandbox string) *api.PolicyCheckResult {
	if i := strings.LastIndex(host, "*."); i >= 0 {
		host = "any." + host[i+len("*."):]
	}
	req, err := parseDestination(host)
	if err != nil {
		return nil
	}
	if sandbox != "" {
		req.Sandbox = &sandbox
	}
	res, err := c.CheckPolicy(ctx, req)
	if err != nil {
		return nil
	}
	return res
}

// sandboxesWith returns the sandboxes whose policy allows a host that the
// global policy does not allow. It returns nil for a secret of one sandbox.
// n is the number of hosts so far, for the limit of the checks.
func (a *app) sandboxesWith(ctx context.Context, c *client.Client, host, sandbox string, n int) []string {
	if sandbox != "" {
		return nil
	}
	list, err := c.ListSandboxes(ctx, nil)
	if err != nil || len(list)*n > maxPolicyChecks {
		return nil
	}
	var out []string
	for _, sb := range list {
		if res := a.checkSecretHost(ctx, c, host, sb.Name); res != nil && res.Decision == api.PolicyCheckResultDecisionAllow {
			out = append(out, sb.Name)
		}
	}
	return out
}

// Limits and defaults of an OAuth login on the host.
const (
	// defaultLoginTimeout is the default of secret login --timeout. The
	// daemon also stops a browser or manual login after 10 minutes, and a
	// device login at the time limit of the provider.
	defaultLoginTimeout = 10 * time.Minute
	// loginStartTimeout limits the call that starts a login. The daemon
	// answers when the loopback listener or the device code is ready.
	loginStartTimeout = 2 * time.Minute
	// loginCancelTimeout limits the call that cancels a login after
	// Ctrl-C, after the --timeout or after an error of the CLI.
	loginCancelTimeout = 10 * time.Second
	// maxLoginCode is the longest code of a manual login. The daemon
	// takes at most 4096 bytes.
	maxLoginCode = 4096
	// maxCodeTries is how many times the CLI asks for the code of a
	// manual login in a terminal, when the code is not valid.
	maxCodeTries = 3
)

// errNoCode tells that stdin ended before the code of a manual login.
var errNoCode = &cmdError{
	msg:  "stdin has no code: a manual login reads the code from stdin when stdin is not a terminal",
	hint: "Write the code that the page of the provider shows to stdin, or run the command in a terminal.",
}

// loginOpts are the options of an OAuth login on the host.
type loginOpts struct {
	// scope is the scope of a login of a service, and sandbox is the
	// scope of the login of an MCP server. "" is the global scope.
	scope     string
	sandbox   string
	method    string
	noBrowser bool
	timeout   time.Duration
}

func (a *app) secretLoginCmd() *cobra.Command {
	o := loginOpts{timeout: defaultLoginTimeout}
	var sf secretScopeFlags
	cmd := &cobra.Command{
		Use:   "login SERVICE [--sandbox NAME | --account NAME] [--method browser|manual|device] [--no-browser] [--timeout 10m]",
		Short: "Log in to a service with OAuth on the host",
		Long: `Login runs an OAuth login of a service on the host, for example with your
Claude or ChatGPT subscription or your Google account. The daemon keeps the
tokens in the secret store. A sandbox gets only placeholder tokens. The
daemon refreshes the tokens on the host. The LOGIN column of "sandpit
services" shows the services that have a login, and their methods.

Gemini CLI works with a login of google only when the account has a Gemini
Code Assist Standard or Enterprise licence. With another account, set a paid
API key: sandpit secret set google.

The methods are:

  - browser: login opens the page of the provider in a browser on this
    computer. After the sign-in, the page sends the browser to a loopback
    address of the daemon.
  - manual: you open the page of the provider, and after the sign-in the
    page shows a code. Login asks for the code with no echo. When stdin is
    not a terminal, login reads the code from the first line of stdin.
  - device: you open a page of the provider on any computer, and type the
    code that login shows.

The default method is browser. In an SSH session, and on Linux with no
DISPLAY and no WAYLAND_DISPLAY, the default is the manual or the device
method of the service, because these methods need no browser on this
computer. With --no-browser, login shows the URL and does not open it.

On a remote host (--host), the browser method does not work, and the
default is the manual or the device method. The tokens stay on the server.

The scope is global, one sandbox with --sandbox, or an account with
--account. A login replaces the secret of the service in that scope, also an
API key. Running sandboxes that use the login get its agent files at once.
Login names the sandboxes where you must start the agent again. Other
sandboxes get the files at their next start.

Login waits until the login is complete, at most for the time of
--timeout. With --timeout 0, only the time limit of the daemon applies.
Ctrl-C cancels the login. With --format json, login writes the operation
of the login as one JSON line when the login starts, and again when the
login is complete.`,
		Example: `  sandpit secret login anthropic
  sandpit secret login openai --method device
  sandpit secret login anthropic --sandbox claude-my-app --method manual
  sandpit secret login google --method manual`,
		Args: exactArgs(1, "one SERVICE name"),
		RunE: func(cmd *cobra.Command, args []string) error {
			scope, err := sf.scope(cmd)
			if err != nil {
				return err
			}
			o.scope = scope
			return a.oauthLogin(cmd.Context(), cmd.CommandPath(), args[0], o)
		},
	}
	sf.add(cmd, a)
	cmd.Flags().StringVar(&o.method, "method", "", "the method: browser, manual or device (default: browser, or the method that needs no browser on this computer)")
	cmd.Flags().BoolVar(&o.noBrowser, "no-browser", false, "show the URL, and do not open a browser")
	cmd.Flags().DurationVar(&o.timeout, "timeout", o.timeout, "the longest time to wait for the login; 0 means the time limit of the daemon")
	return cmd
}

// oauthLogin runs the OAuth login of a service on the host: it starts the
// login operation, tells the user what to do, gives the code of a manual
// login to the daemon, and waits for the end of the login. Ctrl-C and the
// timeout cancel the login on the daemon. No output and no error has the
// code. path is the command path for a usage error.
func (a *app) oauthLogin(parent context.Context, path, service string, o loginOpts) error {
	if o.method != "" && !api.SecretLoginMethod(o.method).Valid() {
		return &usageError{msg: fmt.Sprintf("unknown --method %q: use browser, manual or device", o.method), cmd: path}
	}
	if o.timeout < 0 {
		return &usageError{msg: "--timeout must be 0 or more", cmd: path}
	}
	c, err := a.client()
	if err != nil {
		return err
	}
	ctx, stop := a.signalContext(parent)
	defer stop()

	noDisplay := headless(a.d.Getenv, runtime.GOOS)
	method := api.SecretLoginMethod(o.method)
	if method == "" {
		// On a remote host, the default is a method that needs no
		// browser on the server.
		method = defaultLoginMethod(a.loginMethods(ctx, c, service), noDisplay || c.Remote())
	}
	if method == api.SecretLoginMethodBrowser && c.Remote() {
		hint := "Use --method manual or --method device (see: sandpit services)."
		if o.method == "" {
			hint = "This service has only the browser login. Run the login on the server, in a session with a browser."
		}
		return &usageError{
			msg: "a browser login does not work with a remote host: after the sign-in, the browser must open a loopback address of the daemon on the server. " + hint,
			cmd: path,
		}
	}
	if method == api.SecretLoginMethodManual && a.noInput && a.term.StdinIsTerminal() {
		return &cmdError{
			msg:  "a manual login needs the code that the page of the provider shows, and --no-input does not let the CLI ask for it",
			hint: "Run the command without --no-input, write the code to stdin, or use another method (see: sandpit services).",
		}
	}
	scope := secretScope(o.scope)

	// The start is short, and Ctrl-C does not stop it: the CLI needs the
	// ID of the operation to cancel the login on the daemon.
	sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), loginStartTimeout)
	op, err := c.StartSecretLogin(sctx, scope, service, api.SecretLoginRequest{Method: method})
	scancel()
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		a.cancelLogin(ctx, c, op.Id)
		return errLoginCancelled
	}
	if op.Login == nil {
		a.cancelLogin(ctx, c, op.Id)
		return &sandpitError{msg: "the daemon did not return the data of the login"}
	}
	if a.jsonOut() {
		if err := a.printJSONLine(op); err != nil {
			a.cancelLogin(ctx, c, op.Id)
			return err
		}
	}

	wctx := ctx
	var deadline time.Time
	if o.timeout > 0 {
		var cancel context.CancelFunc
		wctx, cancel = context.WithTimeout(ctx, o.timeout)
		defer cancel()
		deadline, _ = wctx.Deadline()
	}
	if e := op.Login.ExpiresAt; e != nil && (deadline.IsZero() || e.Before(deadline)) {
		deadline = *e
	}
	if need, ok := agents.LoginCredential(service); ok && need.LoginNote != "" {
		a.infof("The login of the service %s has a condition: %s. With another account, set %s: %s", service, need.LoginNote, need.KeyName, setSecretCommand(service))
	}
	final, err := a.runLogin(wctx, c, op, service, deadline, !o.noBrowser && !noDisplay)
	if err != nil {
		if final == nil || final.FinishedAt == nil {
			a.cancelLogin(ctx, c, op.Id)
		}
		switch {
		case ctx.Err() != nil:
			return errLoginCancelled
		case wctx.Err() != nil:
			return &cmdError{
				msg:  fmt.Sprintf("the login did not complete in %s", o.timeout),
				hint: fmt.Sprintf("Start the login again: sandpit secret login %s. To wait longer, give --timeout, for example --timeout 15m.", service),
			}
		}
		return err
	}
	if a.jsonOut() {
		if err := a.printJSONLine(final); err != nil {
			return err
		}
		// The JSON of the operation has no store, so the warning goes to
		// stderr here too.
		a.loginStoreWarning(ctx, c)
		return nil
	}
	msg := fmt.Sprintf("Secret %s is set for %s with an OAuth login", service, scopeName(scope))
	if l := final.Login; l != nil && str(l.AccountEmail) != "" {
		msg += " (account " + str(l.AccountEmail) + ")"
	}
	if _, err := fmt.Fprintln(a.out, clean(msg)+"."); err != nil {
		return err
	}
	a.loginStoreWarning(ctx, c)
	a.infof("The tokens stay on the host. Running sandboxes that use the login get its agent files now. Other sandboxes get them at their next start.")
	if l := final.Login; l != nil && l.Sandboxes != nil {
		a.tellSandboxes(ctx, c, *l.Sandboxes)
	}
	return nil
}

// errLoginCancelled is the error of a login that Ctrl-C cancelled.
var errLoginCancelled = &stopError{code: exitInterrupted, msg: "the login was cancelled"}

// runLogin tells the user what to do for a login that started, gives the
// code of a manual login and waits for the end of the login. With open,
// it opens the URL of the login in a browser. It returns the last state of
// the operation that it knows, which can be nil, and the error.
func (a *app) runLogin(ctx context.Context, c *client.Client, op *api.Operation, service string, deadline time.Time, open bool) (*api.Operation, error) {
	l := op.Login
	if err := a.showLoginSteps(ctx, c, service, l, deadline, open, op.Kind == api.OperationKindMcpLogin); err != nil {
		return nil, err
	}
	if l.Method == api.SecretLoginMethodManual {
		if err := a.sendLoginCode(ctx, c, op.Id, op.Kind == api.OperationKindMcpLogin); err != nil {
			return nil, err
		}
	}
	return c.Wait(ctx, op.Id)
}

// showLoginSteps tells the user what to do for the login l, on stderr. It
// opens the URL of the login in a browser when open is true. mcp is true
// for the login of an MCP server (sandpit mcp login): its manual answer is
// the address that the browser shows after the sign-in, not a code on the
// page of the provider. The texts come from the daemon and the provider,
// so they go through clean.
func (a *app) showLoginSteps(ctx context.Context, c *client.Client, service string, l *api.SecretLogin, deadline time.Time, open, mcp bool) error {
	w := a.errOut
	link := str(l.AuthorizeUrl)
	if l.Method == api.SecretLoginMethodDevice {
		link = str(l.VerificationUri)
		if str(l.UserCode) == "" {
			link = ""
		}
	}
	if link == "" {
		return &sandpitError{msg: "the daemon did not return the URL of the login"}
	}
	switch l.Method {
	case api.SecretLoginMethodDevice:
		fmt.Fprintf(w, "To log in to %s, open this page in a browser on any computer:\n\n  %s\n\nType this code on the page: %s\n", clean(service), oneLine(link), oneLine(str(l.UserCode)))
	case api.SecretLoginMethodManual:
		fmt.Fprintf(w, "To log in to %s, open this URL in a browser:\n\n  %s\n\n", clean(service), oneLine(link))
		if mcp {
			fmt.Fprintln(w, "After the sign-in, the browser goes to an address that does not open. Copy the full address from the address bar of the browser.")
		} else {
			fmt.Fprintln(w, "After the sign-in, the page shows a code. Copy all of the code.")
		}
	default:
		fmt.Fprintf(w, "To log in to %s, open this URL in a browser on this computer:\n\n  %s\n\n", clean(service), oneLine(link))
	}
	switch {
	case open:
		if err := a.openLoginURL(ctx, c, link); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			fmt.Fprintf(w, "Sandpit could not open a browser (%s). Open the URL yourself.\n", oneLine(err.Error()))
		} else {
			fmt.Fprintln(w, "Sandpit opened the URL in your browser.")
		}
	case l.Method == api.SecretLoginMethodBrowser && headless(a.d.Getenv, runtime.GOOS):
		other := "use another method (see: sandpit services)"
		if mcp {
			other = "use --method manual"
		}
		fmt.Fprintf(w, "After the sign-in, the browser must open %s on this computer. In an SSH session, %s.\n", oneLine(str(l.RedirectUri)), other)
	}
	if l.Method != api.SecretLoginMethodManual {
		until := ""
		if !deadline.IsZero() {
			until = " until " + deadline.Local().Format("15:04:05")
		}
		fmt.Fprintf(w, "Waiting for the login%s. Press Ctrl-C to cancel.\n", until)
	}
	return nil
}

// sendLoginCode reads the code of a manual login and gives it to the
// operation opID. In a terminal, it asks for the code with no echo, and
// asks again when the code is not valid. Else it reads one line of stdin.
// The code goes only to the daemon. mcp is true for the login of an MCP
// server: its answer is the address that the browser shows after the
// sign-in, so the prompt asks for the address.
func (a *app) sendLoginCode(ctx context.Context, c *client.Client, opID string, mcp bool) error {
	interactive := a.term.StdinIsTerminal()
	prompt := "Code (no echo): "
	if mcp {
		prompt = "Address (no echo): "
	}
	for try := 1; ; try++ {
		code, err := a.readLoginCode(ctx, interactive, prompt)
		if err == nil {
			_, err = c.SubmitOperationCode(ctx, opID, string(code))
			wipe(code)
			if err == nil {
				return nil
			}
		}
		var ae *client.Error
		var ce *cmdError
		again := errors.As(err, &ae) && ae.Code == client.CodeInvalid ||
			errors.As(err, &ce) && ce != errNoCode
		if !interactive || !again || try >= maxCodeTries || ctx.Err() != nil {
			return err
		}
		a.warnf("%s", oneLine(apiMessage(err)))
	}
}

// readLoginCode reads the code of a manual login: from the terminal with
// no echo after prompt when interactive is true, else one line of stdin.
// The read runs in a goroutine, so that Ctrl-C and the timeout stop the
// wait. The code has no white space around it, and has 1 to maxLoginCode
// bytes.
func (a *app) readLoginCode(ctx context.Context, interactive bool, prompt string) ([]byte, error) {
	type result struct {
		b   []byte
		err error
	}
	ch := make(chan result, 1)
	var restore func() error
	if interactive {
		fmt.Fprint(a.errOut, prompt)
		// MakeRaw keeps the mode of the terminal. ReadPassword changes
		// the mode while it reads, and sets it back only when it returns.
		// When Ctrl-C stops the wait first, restore sets the mode back, so
		// that the terminal shows what the user types after the command.
		if r, err := a.term.MakeRaw(); err == nil {
			restore = r
		}
		go func() {
			b, err := a.term.ReadPassword()
			ch <- result{b, err}
		}()
	} else {
		go func() {
			b, err := a.readCodeLine()
			ch <- result{b, err}
		}()
	}
	var r result
	select {
	case r = <-ch:
	case <-ctx.Done():
		r.err = ctx.Err()
	}
	if restore != nil {
		_ = restore()
	}
	if interactive {
		fmt.Fprintln(a.errOut)
	}
	if r.err != nil {
		wipe(r.b)
		var ce *cmdError
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case errors.Is(r.err, io.EOF):
			return nil, errNoCode
		case errors.As(r.err, &ce):
			return nil, r.err
		}
		return nil, &cmdError{msg: "read the code: " + r.err.Error()}
	}
	code := bytes.TrimSpace(r.b)
	switch {
	case len(code) == 0:
		wipe(r.b)
		return nil, &cmdError{msg: "the code is empty"}
	case len(code) > maxLoginCode:
		wipe(r.b)
		return nil, &cmdError{msg: fmt.Sprintf("the code is longer than %d bytes", maxLoginCode)}
	}
	return code, nil
}

// readCodeLine reads one line of stdin, of at most maxLoginCode bytes and
// a line end. It returns io.EOF when stdin ends before the first byte.
func (a *app) readCodeLine() ([]byte, error) {
	if a.lines == nil {
		a.lines = bufio.NewReader(a.stdin)
	}
	var b []byte
	for {
		ch, err := a.lines.ReadByte()
		switch {
		case err != nil && errors.Is(err, io.EOF) && len(b) > 0:
			return b, nil
		case err != nil:
			return b, err
		case ch == '\n':
			return b, nil
		case len(b) > maxLoginCode:
			// Too long: drop the rest of the line.
			wipe(b)
			for ch != '\n' && err == nil {
				ch, err = a.lines.ReadByte()
			}
			return nil, &cmdError{msg: fmt.Sprintf("the code is longer than %d bytes", maxLoginCode)}
		}
		b = append(b, ch)
	}
}

// cancelLogin cancels the login operation opID on the daemon, also after
// Ctrl-C. It ignores an error, for example for a login that has ended.
func (a *app) cancelLogin(ctx context.Context, c *client.Client, opID string) {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), loginCancelTimeout)
	defer cancel()
	if _, err := c.CancelOperation(cctx, opID); err == nil {
		a.infof("Sandpit cancelled the login on the daemon.")
	}
}

// loginMethods returns the login methods of the service from the daemon,
// or nil when the daemon does not list them. The daemon checks the
// service and the method when the login starts.
func (a *app) loginMethods(ctx context.Context, c *client.Client, service string) []api.SecretLoginMethod {
	list, err := c.ListServices(ctx)
	if err != nil {
		return nil
	}
	for _, s := range list {
		if s.Name == service && s.LoginMethods != nil {
			return *s.LoginMethods
		}
	}
	return nil
}

// defaultLoginMethod returns the method of a login when the user gives
// none: browser, or with noDisplay the first of manual and device that the
// service has. A service with no browser login gets its first method.
func defaultLoginMethod(methods []api.SecretLoginMethod, noDisplay bool) api.SecretLoginMethod {
	if noDisplay {
		for _, m := range []api.SecretLoginMethod{api.SecretLoginMethodManual, api.SecretLoginMethodDevice} {
			if slices.Contains(methods, m) {
				return m
			}
		}
	}
	if len(methods) == 0 || slices.Contains(methods, api.SecretLoginMethodBrowser) {
		return api.SecretLoginMethodBrowser
	}
	return methods[0]
}

// headless tells if the CLI runs where it cannot show a browser: in an SSH
// session, or on Linux and the other Unix systems (not macOS) with no
// DISPLAY and no WAYLAND_DISPLAY. goos is a value of runtime.GOOS.
func headless(getenv func(string) string, goos string) bool {
	for _, v := range []string{"SSH_CONNECTION", "SSH_CLIENT", "SSH_TTY"} {
		if getenv(v) != "" {
			return true
		}
	}
	switch goos {
	case "darwin", "ios", "windows", "android", "js", "wasip1", "plan9":
		return false
	}
	return getenv("DISPLAY") == "" && getenv("WAYLAND_DISPLAY") == ""
}

// openLoginURL opens the URL of a login in the browser of this computer,
// with the oauth.open_command setting of the daemon, else with the BROWSER
// variable or the program of the system (see package hostopen). The URL
// must be an https URL. No error has the query of the URL.
func (a *app) openLoginURL(ctx context.Context, c *client.Client, link string) error {
	u, err := url.Parse(link)
	if err != nil {
		return errors.New("the URL is not valid")
	}
	return hostopen.Opener{Command: a.openCommand(ctx, c), Getenv: a.d.Getenv}.Open(ctx, u)
}

// openCommand returns the oauth.open_command setting of a local daemon:
// the CLI and the daemon are on the same host, so the CLI opens a login URL
// with the same program as the daemon. When the CLI cannot read the
// settings, it warns and returns nil. For a remote host, it returns nil:
// the setting names a program of the server, and the CLI opens the URL on
// this computer.
func (a *app) openCommand(ctx context.Context, c *client.Client) []string {
	if c.Remote() {
		return nil
	}
	file := ""
	if info, err := c.SystemInfo(ctx); err == nil {
		file = info.Paths["settings"]
	}
	if file == "" {
		p, err := a.d.Paths()
		if err != nil {
			return nil
		}
		file = p.SettingsFile()
	}
	s, err := config.Load(file)
	if err != nil {
		a.warnf("cannot read the settings %s: %s. The CLI opens the URL with the BROWSER variable or the program of the system.", clean(file), oneLine(err.Error()))
		return nil
	}
	return s.OAuth.OpenCommand
}

func (a *app) secretLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List secret names and scopes (never values)",
		Long: `Ls lists the secrets: the names, the scopes, the kinds, the guest variables
and the hosts, never the values. The KIND column shows service, custom, or
oauth for the OAuth login of a service (sandpit secret login).

For an OAuth login, the EXPIRES column tells when the access token expires.
The daemon refreshes the token on the host when a sandbox uses it, so an
expired token is not an error. "login needed" tells that the refresh
failed: log in again with "sandpit secret login".

For a secret that gets its value from a credential helper, the STORE
column shows helper:HELPER. Ls does not run the helper.

The STATE column shows what the daemon knows about the value since its
start:

  - ok: the server of the service accepted the value in a check, or the
    credential helper gave the value.
  - refused: a server refused the value with HTTP 401 or 403.
  - helper failed: the credential helper did not give the value.
  - login needed: the refresh of the OAuth login failed.
  - "-": the daemon does not know.

For each secret that does not work, ls tells on stderr what to do. To check a
secret now, use "sandpit secret verify".`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			list, err := c.ListSecrets(cmd.Context())
			if err != nil {
				return err
			}
			switch {
			case a.jsonOut():
				return a.printJSON(list)
			case a.quiet:
				for _, s := range list {
					fmt.Fprintln(a.out, clean(s.Name))
				}
				return nil
			}
			t := newTable(a.out, "NAME", "SCOPE", "KIND", "STATE", "VARIABLES", "HOSTS", "STORE", "UPDATED", "EXPIRES")
			for i := range list {
				s := &list[i]
				updated := ""
				if s.UpdatedAt != nil {
					updated = ago(*s.UpdatedAt)
				}
				kind := string(s.Kind)
				if s.Oauth != nil {
					kind = "oauth"
				}
				t.row(s.Name, scopeName(s.Scope), kind, secretState(s), join(s.Env), secretHosts(s), str(s.Store), updated, oauthExpires(s.Oauth))
			}
			if err := t.flush(); err != nil {
				return err
			}
			a.secretProblems(list)
			return nil
		},
	}
}

// oauthExpires tells when the access token of an OAuth login expires, for
// the EXPIRES column of secret ls. It is empty for another secret.
func oauthExpires(o *api.SecretOAuth) string {
	switch {
	case o == nil:
		return ""
	case o.NeedsLogin:
		return "login needed"
	case o.ExpiresAt == nil:
		return ""
	}
	return until(*o.ExpiresAt)
}

// until tells how long it is until t, for example "in 5 hours". A time
// that has passed gives "expired".
func until(t time.Time) string {
	d := time.Until(t)
	switch {
	case d <= 0:
		return "expired"
	case d < time.Minute:
		return "in less than 1 minute"
	case d < time.Hour:
		return "in " + plural(int(d/time.Minute), "minute")
	case d < 48*time.Hour:
		return "in " + plural(int(d/time.Hour), "hour")
	}
	return "in " + plural(int(d/(24*time.Hour)), "day")
}

func (a *app) secretRmCmd() *cobra.Command {
	var sf secretScopeFlags
	cmd := &cobra.Command{
		Use:     "rm NAME... [--sandbox NAME | --account NAME]",
		Aliases: []string{"remove"},
		Short:   "Remove secrets",
		Long: `Rm removes the secrets of services and custom secrets from the store. For a
custom secret, rm also removes the definition: the host and the variables.

For an OAuth login, rm removes the tokens from the host. For openai, the
daemon also tells the provider to revoke the tokens. The daemon tries this
for at most 15 seconds, and removes the tokens also when it fails.

For a secret that gets its value from a credential helper, rm removes the
link to the helper. The value stays in the password manager or the secret
manager of the helper.`,
		Args: minArgs(1, "one or more secret names"),
		RunE: func(cmd *cobra.Command, args []string) error {
			scope, err := sf.scope(cmd)
			if err != nil {
				return err
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			return a.each(args, func(name string) error {
				if err := c.DeleteSecret(cmd.Context(), scope, name); err != nil {
					return err
				}
				_, err := fmt.Fprintln(a.out, clean(name))
				return err
			})
		},
	}
	sf.add(cmd, a)
	return cmd
}

func (a *app) secretImportEnvCmd() *cobra.Command {
	var (
		service string
		sf      secretScopeFlags
	)
	cmd := &cobra.Command{
		Use:   "import-env VAR [--service SERVICE] [--sandbox NAME | --account NAME]",
		Short: "Copy an environment variable of this shell into the secret store",
		Long: `Import-env reads the variable VAR from the environment of this command, one
time, and stores it as the secret of a service. The daemon never reads the
shell environment by itself. The default service is the service that uses
VAR, for example anthropic for ANTHROPIC_API_KEY. To find all keys of this
computer, use "sandpit secret import".

For aws, give AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY or AWS_SESSION_TOKEN.
Import-env then reads all three variables and stores them as one AWS key.
AWS_SESSION_TOKEN is optional.

To find and import many secrets at a time, use "sandpit secret import".

The organisation policy can turn import-env off (secrets.import_env: off).`,
		Example: `  sandpit secret import-env ANTHROPIC_API_KEY
  sandpit secret import-env MY_TOKEN --service github
  sandpit secret import-env AWS_ACCESS_KEY_ID`,
		Args: exactArgs(1, "one variable name"),
		RunE: func(cmd *cobra.Command, args []string) error {
			v := args[0]
			if strings.ContainsAny(v, "= ") {
				return usagef(cmd, "give the name of the variable, not its value")
			}
			scope, err := sf.scope(cmd)
			if err != nil {
				return err
			}
			value := a.d.Getenv(v)
			if value == "" {
				return &cmdError{msg: fmt.Sprintf("the variable %s is not set or is empty", v)}
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			if err := a.checkImportEnv(cmd.Context(), c); err != nil {
				return err
			}
			svc := service
			if svc == "" && v == awsTokenVar {
				svc = awsService
			}
			if svc == "" {
				services, err := c.ListServices(cmd.Context())
				if err != nil {
					return err
				}
				for _, s := range services {
					for _, e := range s.Env {
						if e == v {
							svc = s.Name
						}
					}
				}
				if svc == "" {
					return &cmdError{msg: fmt.Sprintf("no built-in service uses %s", v), hint: "Name the service: sandpit secret import-env " + v + " --service SERVICE (see: sandpit services)"}
				}
			}
			if svc == awsService && (v == awsKeyIDVar || v == awsSecretVar || v == awsTokenVar) {
				// The parts of an AWS key are in three variables.
				id, secret := a.d.Getenv(awsKeyIDVar), a.d.Getenv(awsSecretVar)
				for _, p := range [][2]string{{awsKeyIDVar, id}, {awsSecretVar, secret}} {
					if p[1] == "" {
						return &cmdError{msg: fmt.Sprintf("the variable %s is not set or is empty; the aws secret needs %s and %s", p[0], awsKeyIDVar, awsSecretVar)}
					}
				}
				b, err := awsKeyJSON([]byte(id), []byte(secret), []byte(a.d.Getenv(awsTokenVar)))
				if err != nil {
					return err
				}
				defer wipe(b)
				value = string(b)
			}
			return a.putSecret(cmd.Context(), c, scope, svc, value, false)
		},
	}
	cmd.Flags().StringVar(&service, "service", "", "the service of the secret (default: the service that uses VAR)")
	sf.add(cmd, a)
	return cmd
}

// serviceAvailable tells if the daemon supports the service. The field is
// optional. A daemon that does not send it lists only services that it
// supports.
func serviceAvailable(s api.Service) bool {
	return s.Available == nil || *s.Available
}

func (a *app) servicesCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "services",
		Short: "List the built-in credential services",
		Long: `Services lists the built-in credential services of the daemon.

The SET column shows the scopes that have a secret for the service: global,
the name of a sandbox, or the name of an account. It shows "not available"
for a service that this daemon does not support. A later version of Sandpit
can support it.

The VARIABLES column shows the guest variables that get the placeholder of
the secret. The HOSTS column shows the hosts that get the real value. The
INJECTION column shows how the gateway writes the value into a request.

The LOGIN column shows the methods of the OAuth login of a service, for
"sandpit secret login". A service with no methods takes only an API key or
a token.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			list, err := c.ListServices(cmd.Context())
			if err != nil {
				return err
			}
			switch {
			case a.jsonOut():
				return a.printJSON(list)
			case a.quiet:
				for _, s := range list {
					fmt.Fprintln(a.out, clean(s.Name))
				}
				return nil
			}
			// The table is also useful when the daemon cannot list the
			// secrets, for example with a token of a small scope.
			var set map[string][]string
			if secs, err := c.ListSecrets(cmd.Context()); err == nil {
				set = map[string][]string{}
				for _, s := range secs {
					set[s.Name] = append(set[s.Name], scopeName(s.Scope))
				}
			}
			t := newTable(a.out, "NAME", "SET", "VARIABLES", "HOSTS", "INJECTION", "LOGIN")
			for _, s := range list {
				scopes := strings.Join(set[s.Name], ", ")
				switch {
				case !serviceAvailable(s):
					scopes = "not available"
				case set == nil:
					scopes = "?"
				}
				var login []string
				if s.LoginMethods != nil {
					for _, m := range *s.LoginMethods {
						login = append(login, string(m))
					}
				}
				t.row(s.Name, scopes, strings.Join(s.Env, ","), strings.Join(s.Hosts, ","), str(s.Injection), strings.Join(login, ","))
			}
			return t.flush()
		},
	}
}

// Limits of the cache time of a helper value, as in the daemon.
const (
	minHelperCache = 10 * time.Second
	maxHelperCache = 24 * time.Hour
)

// helperFlags are the flags --helper, --key and --cache of secret set and
// secret set-custom.
type helperFlags struct {
	helper, key string
	cache       time.Duration
}

// add adds the flags to cmd.
func (f *helperFlags) add(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.helper, "helper", "", "get the value from the credential helper HELPER (see: sandpit secret helpers ls)")
	cmd.Flags().StringVar(&f.key, "key", "", "the key of the value in the helper (with --helper)")
	cmd.Flags().DurationVar(&f.cache, "cache", 0, "how long the daemon keeps the value of the helper in memory: 0, or 10s to 24h (default: the setting credential_helpers.cache_ttl)")
}

// check checks the flags. value tells that the command line also gives a
// value or a login.
func (f *helperFlags) check(cmd *cobra.Command, value bool) error {
	switch {
	case cmd.Flags().Changed("helper") && f.helper == "":
		return usagef(cmd, "--helper needs the name of a credential helper (see: sandpit secret helpers ls)")
	case f.helper == "" && (cmd.Flags().Changed("key") || cmd.Flags().Changed("cache")):
		return usagef(cmd, "--key and --cache go with --helper")
	case f.helper != "" && value:
		return usagef(cmd, "a secret from a credential helper takes no value, so do not give --value-stdin, --from-file or --oauth with --helper")
	}
	return nil
}

// ref returns the reference of the flags. The CLI checks the cache time,
// and the daemon checks the helper name and the key.
func (f *helperFlags) ref(cmd *cobra.Command) (api.SecretHelperRef, error) {
	if f.key == "" {
		return api.SecretHelperRef{}, usagef(cmd, "--helper needs the key of the value in the helper: --key KEY (see: sandpit secret helpers keys %s)", f.helper)
	}
	ref := api.SecretHelperRef{Helper: f.helper, Key: f.key}
	if cmd.Flags().Changed("cache") {
		d := f.cache
		if d != 0 && (d < minHelperCache || d > maxHelperCache || d%time.Second != 0) {
			return api.SecretHelperRef{}, usagef(cmd, "--cache must be 0, or a whole number of seconds from 10s to 24h, for example 5m")
		}
		n := int(d / time.Second)
		ref.CacheSeconds = &n
	}
	return ref, nil
}

// helperText tells where the value of a helper secret comes from.
func helperText(s *api.Secret) string {
	return "the credential helper " + clean(str(s.Helper)) + " gives its value"
}

// setHelperSecret makes the secret name a helper secret, and prints it. The
// daemon runs the helper one time. When the helper fails, the CLI returns
// its error. With verify, the CLI then asks the service if it accepts the
// value.
func (a *app) setHelperSecret(ctx context.Context, c *client.Client, scope, name string, ref api.SecretHelperRef, verify bool) error {
	s, err := c.SetSecretHelper(ctx, scope, name, ref)
	if err != nil {
		return err
	}
	if a.jsonOut() {
		if err := a.printJSON(s); err != nil {
			return err
		}
	} else {
		if _, err := fmt.Fprintf(a.out, "Secret %s is set for %s: %s.\n", clean(s.Name), clean(scopeName(s.Scope)), helperText(s)); err != nil {
			return err
		}
		a.newSecretNote(ctx, c, s)
	}
	if err := a.helperNote(s); err != nil || !verify {
		return err
	}
	res, err := c.VerifySecret(ctx, s.Scope, s.Name)
	if err != nil {
		_, msg, _ := classify(err)
		a.warnf("Sandpit did not check the value: %s", oneLine(msg))
		return nil
	}
	return a.verified(s.Name, res, false)
}

// setCustomHelper makes a new custom secret that gets its value from a
// credential helper. The API takes a definition only with a value, so the
// CLI sends a random value first. The daemon removes it when the secret
// becomes a helper secret. When that fails, the CLI removes the new
// secret. A secret that exists stays as it is, so that its value is never
// lost.
func (a *app) setCustomHelper(ctx context.Context, c *client.Client, sandbox, name string, spec api.CustomSecretSpec, ref api.SecretHelperRef, allow bool) error {
	scope := secretScope(sandbox)
	scopeName := scope
	if sandbox != "" {
		sb, err := c.GetSandbox(ctx, sandbox)
		if err != nil {
			return err
		}
		scopeName = sb.Name
	}
	list, err := c.ListSecrets(ctx)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(list, func(s api.Secret) bool { return s.Scope == scopeName && s.Name == name }) {
		opt := ""
		if sandbox != "" {
			opt = " --sandbox " + sandbox
		}
		return &cmdError{
			msg:  fmt.Sprintf("the scope %s already has a secret %s", clean(scopeName), clean(name)),
			hint: fmt.Sprintf("To get its value from the helper, run: sandpit secret set %s --helper %s --key KEY%s. To change its definition, remove it first with: sandpit secret rm %s%s", name, ref.Helper, opt, name, opt),
		}
	}
	helpers, err := c.SecretHelpers(ctx)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(helpers, func(h api.SecretHelper) bool { return h.Name == ref.Helper }) {
		return &cmdError{
			msg:  fmt.Sprintf("the daemon has no credential helper %s", clean(ref.Helper)),
			hint: "List the helpers with: sandpit secret helpers ls",
		}
	}
	if _, err := c.PutCustomSecret(ctx, scope, name, rand.Text(), spec); err != nil {
		return err
	}
	s, err := c.SetSecretHelper(ctx, scope, name, ref)
	if err != nil {
		if derr := c.DeleteSecret(ctx, scope, name); derr != nil {
			a.warnf("cannot remove the new custom secret %s: %s. Remove it with: sandpit secret rm %s", clean(name), oneLine(derr.Error()), clean(name))
		}
		return err
	}
	if err := a.customDone(ctx, c, s, sandbox, allow); err != nil {
		return err
	}
	if !a.jsonOut() {
		a.infof("The value of %s comes from the credential helper %s.", clean(s.Name), clean(str(s.Helper)))
	}
	return a.helperNote(s)
}

func (a *app) secretHelpersCmd() *cobra.Command {
	cmd := groupCmd("helpers", "List the credential helpers and their keys")
	cmd.Long = `Helpers lists the credential helpers of the daemon and their keys. A
credential helper is a program on the host of the daemon. It gives the
values of secrets from a password manager or a secret manager, so the
values do not go in the secret store of Sandpit.

The program of the helper HELPER is sandpit-credential-HELPER. The daemon
looks for it in the folders of the setting credential_helpers.dirs, and
then in the folder of the daemon program. The program and its folder must
belong to the user of the daemon or to root. Other users must not be able
to change them.

To give a secret its value from a helper, run "sandpit secret set NAME
--helper HELPER --key KEY".`
	cmd.AddCommand(a.secretHelpersLsCmd(), a.secretHelpersKeysCmd())
	return cmd
}

func (a *app) secretHelpersLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List the credential helpers of the daemon",
		Long: `Ls lists the credential helpers that the daemon finds and that the
organisation policy allows. The daemon runs each helper with the verb
version. The VERSION column shows "-" when the helper gives no version,
when the verb fails, or when the daemon does not run the program because it
is not safe. For a program that is not safe, the PROBLEM column tells why.
When the verb fails, the daemon log tells why.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			list, err := c.SecretHelpers(cmd.Context())
			if err != nil {
				return err
			}
			switch {
			case a.jsonOut():
				return a.printJSON(list)
			case a.quiet:
				for _, h := range list {
					fmt.Fprintln(a.out, clean(h.Name))
				}
				return nil
			}
			if len(list) == 0 {
				a.infof("The daemon finds no credential helper. Put a program named sandpit-credential-HELPER in a folder of the setting credential_helpers.dirs.")
				return nil
			}
			head := []string{"NAME", "VERSION", "PATH"}
			// An older daemon does not send the problem.
			problems := slices.ContainsFunc(list, func(h api.SecretHelper) bool { return str(h.Problem) != "" })
			if problems {
				head = append(head, "PROBLEM")
			}
			t := newTable(a.out, head...)
			for _, h := range list {
				row := []string{h.Name, str(h.Version), h.Path}
				if problems {
					row = append(row, oneLine(str(h.Problem)))
				}
				t.row(row...)
			}
			if err := t.flush(); err != nil {
				return err
			}
			if problems {
				a.infof("The daemon does not run a program with a problem. The program and its folder must belong to the user of the daemon or to root, and other users must not be able to change them. To remove the write access, run for example: chmod go-w PROGRAM")
			}
			return nil
		},
	}
}

func (a *app) secretHelpersKeysCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "keys HELPER",
		Short: "List the keys of a credential helper",
		Long: `Keys runs the credential helper HELPER with the verb list on the host of the
daemon, and shows the keys that it gives. A key is the name of a value in
the helper, for "sandpit secret set NAME --helper HELPER --key KEY". Keys
shows no values. Not all helpers can list their keys.

The names of the keys can tell what the secrets are, so keys needs the
admin scope.`,
		Example: `  sandpit secret helpers keys pass
  sandpit secret helpers keys vault -q`,
		Args: exactArgs(1, "the name of a credential helper"),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			keys, err := c.SecretHelperKeys(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			switch {
			case a.jsonOut():
				return a.printJSON(keys)
			case a.quiet:
				for _, k := range keys {
					fmt.Fprintln(a.out, clean(k.Key))
				}
				return nil
			}
			if len(keys) == 0 {
				a.infof("The credential helper %s gives no keys.", clean(args[0]))
				return nil
			}
			t := newTable(a.out, "KEY", "DESCRIPTION")
			for _, k := range keys {
				t.row(k.Key, str(k.Description))
			}
			return t.flush()
		},
	}
}

// secretSandboxes tells what the running sandboxes need for the secret s of a
// built-in service that the user set.
func (a *app) secretSandboxes(ctx context.Context, c *client.Client, s *api.Secret) {
	switch {
	case s.Sandboxes != nil:
		a.tellSandboxes(ctx, c, *s.Sandboxes)
	case s.Scope != "global" && s.Kind != api.SecretKindCustom:
		// A daemon of an earlier version.
		a.infof("A running agent reads its placeholders at start. Restart it if the service is new for the sandbox.")
	}
}

// tellSandboxes names the running sandboxes whose agent does not have a new
// credential, with the commands that give it. The other sandboxes need
// nothing. The commands go on with the conversation of the agent, when the
// agent can do it: a plain attach would show an empty one.
func (a *app) tellSandboxes(ctx context.Context, c *client.Client, list []api.CredentialSandbox) {
	var agent, restart []string
	for _, s := range list {
		switch s.Restart {
		case api.CredentialRestartAgent:
			agent = append(agent, clean(s.Name))
		case api.CredentialRestartSandbox:
			restart = append(restart, clean(s.Name))
		}
	}
	if len(agent)+len(restart) == 0 {
		return
	}
	resume := map[string]string{}
	// With no list, the commands do not continue the conversation.
	if boxes, err := c.ListSandboxes(ctx, nil); err == nil {
		for _, sb := range boxes {
			if canResume(&sb) {
				resume[clean(sb.Name)] = namedRun(&sb) + " --continue"
			}
		}
	}
	command := func(name, plain string) string {
		if s := resume[name]; s != "" {
			return s
		}
		return "sandpit " + plain + " " + name
	}
	switch len(agent) {
	case 0:
	case 1:
		a.infof("The agent of sandbox %s runs since before the change. To use the credential, exit the agent, then run: %s", agent[0], command(agent[0], "attach"))
	default:
		a.infof("The agents of these sandboxes run since before the change: %s. To use the credential, exit each agent, then run its command:", strings.Join(agent, ", "))
		for _, name := range agent {
			a.infof("  %s", command(name, "attach"))
		}
	}
	switch len(restart) {
	case 0:
	case 1:
		a.infof("Sandbox %s gets the credential at its next start. Run: sandpit stop %s && %s", restart[0], restart[0], command(restart[0], "start"))
	default:
		a.infof("These sandboxes get the credential at their next start: %s. Run for each sandbox:", strings.Join(restart, ", "))
		for _, name := range restart {
			a.infof("  sandpit stop %s && %s", name, command(name, "start"))
		}
	}
}
