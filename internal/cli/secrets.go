package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
)

// maxSecret is the largest secret value that the CLI reads.
const maxSecret = 64 << 10

func (a *app) secretCmd() *cobra.Command {
	cmd := groupCmd("secret", "Manage credentials")
	cmd.Long = `Secret manages the credentials of the sandboxes. The daemon keeps each
secret in the OS keychain (or in an encrypted file on a headless host). The
proxy writes the secret into the requests to the bound hosts. A sandbox sees
only a placeholder. No command shows a secret value.`
	cmd.AddCommand(a.secretSetCmd(), a.secretSetCustomCmd(), a.secretLsCmd(), a.secretRmCmd(), a.secretLoginCmd(), a.secretImportEnvCmd(), a.servicesCmd())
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
func (a *app) readSecret(name string, fromStdin bool) ([]byte, error) {
	return a.readSecretFor("secret set", fmt.Sprintf("sandpit secret set %s --value-stdin < FILE", name), name, fromStdin)
}

// readSecretFor is readSecret for the command use, for example "secret
// set-custom". retry is the command line in the hint for --no-input.
func (a *app) readSecretFor(use, retry, name string, fromStdin bool) ([]byte, error) {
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
	fmt.Fprintf(a.errOut, "Value for %s (no echo): ", clean(name))
	b, err := a.term.ReadPassword()
	fmt.Fprintln(a.errOut)
	if err != nil {
		return nil, &cmdError{msg: "read the secret: " + err.Error()}
	}
	return bytes.TrimSpace(b), nil
}

func (a *app) secretSetCmd() *cobra.Command {
	var (
		sandbox   string
		fromStdin bool
	)
	cmd := &cobra.Command{
		Use:   "set SERVICE [--sandbox NAME] [--value-stdin]",
		Short: "Set the secret of a service",
		Long: `Set stores the secret of a built-in service, for example anthropic, in the
keychain. In a terminal, set asks for the value with no echo. Else it reads
the value from stdin. The command line never holds the value, so the value
is not in the shell history or the process list.

The scope is global, or one sandbox with --sandbox. A sandbox secret wins
over a global secret. List the services with "sandpit services".

The value of aws is an AWS key. In a terminal, set asks for the access key
ID, the secret access key and an optional session token. On stdin, set
reads the key as JSON in the credential_process format of the AWS CLI.

For a custom secret that exists, set changes only the value. The host and
the variables stay the same. To make a custom secret, use
"sandpit secret set-custom".`,
		Example: `  sandpit secret set anthropic
  sandpit secret set github --sandbox claude-my-app
  pass show openai | sandpit secret set openai --value-stdin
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
			c, err := a.client()
			if err != nil {
				return err
			}
			var v []byte
			if name == awsService && !fromStdin && a.term.StdinIsTerminal() {
				v, err = a.readAWSKey()
			} else {
				v, err = a.readSecret(name, fromStdin)
			}
			if err != nil {
				return err
			}
			defer wipe(v)
			if len(v) == 0 {
				return &cmdError{msg: "the secret is empty"}
			}
			return a.putSecret(cmd.Context(), c, secretScope(sandbox), name, string(v))
		},
	}
	cmd.Flags().StringVar(&sandbox, "sandbox", "", "scope: one sandbox (default: global)")
	cmd.Flags().BoolVar(&fromStdin, "value-stdin", false, "read the value from stdin")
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
func (a *app) readAWSKey() ([]byte, error) {
	if a.noInput {
		return nil, &cmdError{
			msg:  "secret set needs a value, and --no-input does not let it ask",
			hint: "Give the key on stdin: aws configure export-credentials --format process | sandpit secret set aws --value-stdin",
		}
	}
	ask := func(prompt string) ([]byte, error) {
		fmt.Fprint(a.errOut, prompt)
		b, err := a.term.ReadPassword()
		fmt.Fprintln(a.errOut)
		if err != nil {
			return nil, &cmdError{msg: "read the secret: " + err.Error()}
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

func (a *app) putSecret(ctx context.Context, c *client.Client, scope, name, value string) error {
	s, err := c.PutSecret(ctx, scope, name, value)
	if err != nil {
		return err
	}
	if a.jsonOut() {
		return a.printJSON(s)
	}
	store := str(s.Store)
	if store != "" {
		store = " in the " + store + " store"
	}
	_, err = fmt.Fprintf(a.out, "Secret %s is set for %s%s.\n", clean(s.Name), clean(s.Scope), clean(store))
	if err == nil && s.Scope != "global" && s.Kind != api.SecretKindCustom {
		a.infof("A running agent reads its placeholders at start. Restart it if the service is new for the sandbox.")
	}
	return err
}

func (a *app) secretSetCustomCmd() *cobra.Command {
	var (
		host, prefix, sandbox string
		env                   []string
		fromStdin             bool
	)
	cmd := &cobra.Command{
		Use:   "set-custom NAME --host HOST [--env VAR]... [--prefix P] [--sandbox NAME] [--value-stdin]",
		Short: "Set a custom secret for one host",
		Long: `Set-custom stores a secret of your own for one host, for example the API key
of a service that is not built in. In a terminal, set-custom asks for the
value with no echo. Else it reads the value from stdin. The command line
never holds the value.

A sandbox gets a placeholder in each variable of --env. With no --env, the
variable is NAME in upper case, with "_" for each "-" and ".". The
placeholder is the prefix and 32 random characters. The default prefix is
sandpit-cs-. Give --prefix when a tool checks the start of the key.

The gateway replaces the placeholder with the value only in HTTPS requests
to HOST: in the header values, in the query and in the body. It does not
change the URL path. The placeholder or the value in a request to another
host is misuse, and the gateway blocks the request.

HOST is one host name or IP address, with an optional :PORT. Wildcards are
not valid. The value must have at least 8 bytes. The scope is global, or
one sandbox with --sandbox. Set-custom warns when a variable is also a
variable of a built-in service, and when the network policy does not allow
HOST.

A sandbox gets the placeholder at its next start. A new value or a new host
has an effect at once. Run set-custom again to replace the definition. To
change only the value, run "sandpit secret set NAME".`,
		Example: `  sandpit secret set-custom stripe --host api.stripe.com --env STRIPE_API_KEY --prefix sk_test_
  pass show jira | sandpit secret set-custom jira --host jira.example.com:8443 --value-stdin
  sandpit secret set-custom grafana --host grafana.example.com --sandbox claude-my-app`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 1 {
				return usagef(cmd, "secret set-custom takes only the NAME; give the value at the prompt or on stdin (--value-stdin), never as an argument")
			}
			if len(args) == 0 {
				return usagef(cmd, "secret set-custom needs a NAME, for example: sandpit secret set-custom stripe --host api.stripe.com")
			}
			if host == "" {
				return usagef(cmd, "secret set-custom needs the host that gets the value: --host HOST")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			c, err := a.client()
			if err != nil {
				return err
			}
			// The hint for --no-input repeats the definition and the scope.
			retry := fmt.Sprintf("sandpit secret set-custom %s --host %s", name, host)
			if e := splitList(env); len(e) > 0 {
				retry += " --env " + strings.Join(e, ",")
			}
			if cmd.Flags().Changed("prefix") {
				retry += fmt.Sprintf(" --prefix %q", prefix)
			}
			if sandbox != "" {
				retry += " --sandbox " + sandbox
			}
			retry += " --value-stdin < FILE"
			v, err := a.readSecretFor("secret set-custom", retry, name, fromStdin)
			if err != nil {
				return err
			}
			defer wipe(v)
			if len(v) == 0 {
				return &cmdError{msg: "the secret is empty"}
			}
			spec := api.CustomSecretSpec{Host: host}
			if e := splitList(env); len(e) > 0 {
				spec.Env = &e
			}
			if cmd.Flags().Changed("prefix") {
				spec.Prefix = &prefix
			}
			s, err := c.PutCustomSecret(cmd.Context(), secretScope(sandbox), name, string(v), spec)
			if err != nil {
				return err
			}
			if a.jsonOut() {
				if err := a.printJSON(s); err != nil {
					return err
				}
			} else {
				store := str(s.Store)
				if store != "" {
					store = " in the " + store + " store"
				}
				if _, err := fmt.Fprintf(a.out, "Custom secret %s is set for %s%s: host %s, variables %s.\n",
					clean(s.Name), clean(s.Scope), clean(store), clean(join(s.Hosts)), clean(strings.Join(strs(s.Env), ", "))); err != nil {
					return err
				}
			}
			a.customWarnings(cmd.Context(), c, s, sandbox)
			a.infof("A sandbox gets the placeholder at its next start. Restart a running sandbox to use a new custom secret.")
			return nil
		},
	}
	cmd.Flags().StringVar(&host, "host", "", "the one host that gets the value: HOST or HOST:PORT (required)")
	cmd.Flags().StringArrayVar(&env, "env", nil, "a guest variable that gets the placeholder; repeat it, or give names with commas (default: NAME in upper case)")
	cmd.Flags().StringVar(&prefix, "prefix", "", "the start of the placeholder, at most 32 of A-Z, a-z, 0-9, '.', '_', '~' and '-' (default: sandpit-cs-)")
	cmd.Flags().StringVar(&sandbox, "sandbox", "", "scope: one sandbox (default: global)")
	cmd.Flags().BoolVar(&fromStdin, "value-stdin", false, "read the value from stdin")
	return cmd
}

// customWarnings warns when a guest variable of the custom secret s is
// also a variable of a built-in service, and when the network policy does
// not allow its host. The secret is set already, so a check that fails
// gives no warning and no error.
func (a *app) customWarnings(ctx context.Context, c *client.Client, s *api.Secret, sandbox string) {
	if services, err := c.ListServices(ctx); err == nil {
		for _, e := range strs(s.Env) {
			for _, svc := range services {
				if slices.Contains(svc.Env, e) {
					a.warnf("the variable %s is also a variable of the built-in service %s. In a sandbox, %s gets the placeholder of the custom secret %s, not the placeholder of %s.",
						clean(e), clean(svc.Name), clean(e), clean(s.Name), clean(svc.Name))
				}
			}
		}
	}
	hosts := strs(s.Hosts)
	if len(hosts) == 0 {
		return
	}
	req, err := parseDestination(hosts[0])
	if err != nil {
		return
	}
	scopeFlag := ""
	if sandbox != "" {
		req.Sandbox = &sandbox
		scopeFlag = " --sandbox " + sandbox
	}
	res, err := c.CheckPolicy(ctx, req)
	if err != nil {
		return
	}
	dest := fmt.Sprintf("%s:%d", clean(res.Host), res.Port)
	switch res.Decision {
	case api.PolicyCheckResultDecisionDeny:
		a.warnf("the network policy does not allow %s (rule %s), so a sandbox cannot use the secret. Allow the host with: sandpit policy allow network %s%s",
			dest, clean(res.RuleId), clean(hosts[0]), clean(scopeFlag))
	case api.PolicyCheckResultDecisionAsk:
		a.warnf("the network policy allows %s only after an approval (rule %s). Allow the host with: sandpit policy allow network %s%s",
			dest, clean(res.RuleId), clean(hosts[0]), clean(scopeFlag))
	}
}

func (a *app) secretLoginCmd() *cobra.Command {
	return &cobra.Command{
		Use:                "login SERVICE",
		Short:              "Log in with OAuth on the host (phase 3)",
		DisableFlagParsing: true,
		RunE:               func(*cobra.Command, []string) error { return phase("OAuth login", 3) },
	}
}

func (a *app) secretLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List secret names and scopes (never values)",
		Args:    noArgs,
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
			t := newTable(a.out, "NAME", "SCOPE", "KIND", "VARIABLES", "HOSTS", "STORE", "UPDATED")
			for _, s := range list {
				updated := ""
				if s.UpdatedAt != nil {
					updated = ago(*s.UpdatedAt)
				}
				t.row(s.Name, s.Scope, string(s.Kind), join(s.Env), join(s.Hosts), str(s.Store), updated)
			}
			return t.flush()
		},
	}
}

func (a *app) secretRmCmd() *cobra.Command {
	var sandbox string
	cmd := &cobra.Command{
		Use:     "rm NAME... [--sandbox NAME]",
		Aliases: []string{"remove"},
		Short:   "Remove secrets",
		Long: `Rm removes the secrets of services and custom secrets from the store. For a
custom secret, rm also removes the definition: the host and the variables.`,
		Args: minArgs(1, "one or more secret names"),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			return a.each(args, func(name string) error {
				if err := c.DeleteSecret(cmd.Context(), secretScope(sandbox), name); err != nil {
					return err
				}
				_, err := fmt.Fprintln(a.out, clean(name))
				return err
			})
		},
	}
	cmd.Flags().StringVar(&sandbox, "sandbox", "", "scope: one sandbox (default: global)")
	return cmd
}

func (a *app) secretImportEnvCmd() *cobra.Command {
	var sandbox, service string
	cmd := &cobra.Command{
		Use:   "import-env VAR [--service SERVICE] [--sandbox NAME]",
		Short: "Copy an environment variable of this shell into the secret store",
		Long: `Import-env reads the variable VAR from the environment of this command, one
time, and stores it as the secret of a service. The daemon never reads the
shell environment by itself. The default service is the service that uses
VAR, for example anthropic for ANTHROPIC_API_KEY.

For aws, give AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY or AWS_SESSION_TOKEN.
Import-env then reads all three variables and stores them as one AWS key.
AWS_SESSION_TOKEN is optional.`,
		Example: `  sandpit secret import-env ANTHROPIC_API_KEY
  sandpit secret import-env MY_TOKEN --service github
  sandpit secret import-env AWS_ACCESS_KEY_ID`,
		Args: exactArgs(1, "one variable name"),
		RunE: func(cmd *cobra.Command, args []string) error {
			v := args[0]
			if strings.ContainsAny(v, "= ") {
				return usagef(cmd, "give the name of the variable, not its value")
			}
			value := a.d.Getenv(v)
			if value == "" {
				return &cmdError{msg: fmt.Sprintf("the variable %s is not set or is empty", v)}
			}
			c, err := a.client()
			if err != nil {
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
			return a.putSecret(cmd.Context(), c, secretScope(sandbox), svc, value)
		},
	}
	cmd.Flags().StringVar(&service, "service", "", "the service of the secret (default: the service that uses VAR)")
	cmd.Flags().StringVar(&sandbox, "sandbox", "", "scope: one sandbox (default: global)")
	return cmd
}

// serviceAvailable tells if the daemon supports the service. A daemon that
// does not send the available field supports only the phase 1 services.
func serviceAvailable(s api.Service) bool {
	if s.Available != nil {
		return *s.Available
	}
	return s.Phase <= 1
}

func (a *app) servicesCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "services",
		Short: "List the built-in credential services",
		Long: `Services lists the built-in credential services of the daemon. The PHASE
column shows the roadmap phase of each service. The AVAILABLE column shows
"yes" for a service that you can use now. It shows "later" for a service
that comes in a later phase. You cannot set a secret for that service yet.`,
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
			t := newTable(a.out, "NAME", "VARIABLES", "HOSTS", "INJECTION", "PHASE", "AVAILABLE")
			for _, s := range list {
				avail := "later"
				if serviceAvailable(s) {
					avail = "yes"
				}
				t.row(s.Name, strings.Join(s.Env, ","), strings.Join(s.Hosts, ","), str(s.Injection), fmt.Sprint(s.Phase), avail)
			}
			return t.flush()
		},
	}
}
