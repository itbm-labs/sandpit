package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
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
			msg:  "secret set needs a value, and --no-input does not let it ask",
			hint: fmt.Sprintf("Give the value on stdin: sandpit secret set %s --value-stdin < FILE", name),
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
reads the key as JSON in the credential_process format of the AWS CLI.`,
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
	if err == nil && s.Scope != "global" {
		a.infof("A running agent reads its placeholders at start. Restart it if the service is new for the sandbox.")
	}
	return err
}

func (a *app) secretSetCustomCmd() *cobra.Command {
	return &cobra.Command{
		Use:                "set-custom NAME --host HOST",
		Short:              "Set a custom secret for one host (phase 2)",
		DisableFlagParsing: true,
		RunE:               func(*cobra.Command, []string) error { return phase("Custom secrets for one host", 2) },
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
			t := newTable(a.out, "NAME", "SCOPE", "KIND", "HOSTS", "STORE", "UPDATED")
			for _, s := range list {
				updated := ""
				if s.UpdatedAt != nil {
					updated = ago(*s.UpdatedAt)
				}
				t.row(s.Name, s.Scope, string(s.Kind), join(s.Hosts), str(s.Store), updated)
			}
			return t.flush()
		},
	}
}

func (a *app) secretRmCmd() *cobra.Command {
	var sandbox string
	cmd := &cobra.Command{
		Use:     "rm SERVICE... [--sandbox NAME]",
		Aliases: []string{"remove"},
		Short:   "Remove secrets",
		Args:    minArgs(1, "one or more SERVICE names"),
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
