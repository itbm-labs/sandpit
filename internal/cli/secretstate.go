package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// secretScopeFlags are the options --sandbox and --account of the secret
// commands. With no option, the scope is global.
type secretScopeFlags struct {
	sandbox, account string
}

// add adds the options to cmd.
func (f *secretScopeFlags) add(cmd *cobra.Command, a *app) {
	cmd.Flags().StringVar(&f.sandbox, "sandbox", "", "scope: one sandbox (default: global)")
	cmd.Flags().StringVar(&f.account, "account", "", "scope: an account, for the sandboxes that you make with --account NAME")
	_ = cmd.RegisterFlagCompletionFunc("sandbox", a.completeSandboxes)
}

// scope checks the options and returns the scope.
func (f *secretScopeFlags) scope(cmd *cobra.Command) (string, error) {
	if !cmd.Flags().Changed("account") {
		return secretScope(f.sandbox), nil
	}
	if f.sandbox != "" {
		return "", usagef(cmd, "give the scope with --sandbox or with --account, not both")
	}
	if !secrets.ValidAccount(f.account) {
		return "", usagef(cmd, "--account needs the name of an account: 1 to %d lower case letters, digits and \"-\", for example work", secrets.MaxAccountName)
	}
	return secrets.AccountScope(f.account), nil
}

// scopeName returns a scope for a text or a table: "global", the name of a
// sandbox, or "account NAME".
func scopeName(scope string) string {
	if a, ok := secrets.ScopeAccount(scope); ok {
		return "account " + a
	}
	return scope
}

// checkSecret asks the daemon if it can set the secret, so that the user
// does not type a value for nothing. spec is the definition of a custom
// secret, or nil. A daemon that does not know this check gives no error, but
// it also has no accounts.
func (a *app) checkSecret(ctx context.Context, c *client.Client, scope, name string, spec *api.CustomSecretSpec) error {
	err := c.CheckSecret(ctx, scope, name, spec)
	var ae *client.Error
	if errors.As(err, &ae) && ae.Code == client.CodeInvalid && strings.HasPrefix(ae.Message, "value is required") {
		if _, ok := secrets.ScopeAccount(scope); ok {
			return &sandpitError{msg: "the daemon has no accounts for secrets, because it is older than this CLI", hint: oldDaemonHint}
		}
		return nil
	}
	return err
}

// secretWarnings prints the warnings of the daemon for a new value.
func (a *app) secretWarnings(s *api.Secret) {
	for _, w := range strs(s.Warnings) {
		a.warnf("%s", oneLine(w))
	}
}

// plainStoreWarning warns one time in each command when the daemon keeps the
// value in a file that is not encrypted.
func (a *app) plainStoreWarning(s *api.Secret) {
	if str(s.Store) != secrets.BackendFile || a.plainStoreTold {
		return
	}
	a.plainStoreTold = true
	a.warnf("the secret file of the daemon is not encrypted. Protect the home folder of the user, and do not put it in backups that other people can read. To see how to use a keychain or an encrypted file, run: %s", a.sandpitCmd("doctor"))
}

// loginStoreWarning gives the warning of plainStoreWarning after a login. The
// operation of a login does not name the store, so this asks the daemon. The
// login is complete already, so an error gives no warning.
func (a *app) loginStoreWarning(ctx context.Context, c *client.Client) {
	if a.plainStoreTold {
		return
	}
	if info, err := c.SystemInfo(ctx); err == nil {
		a.plainStoreWarning(&api.Secret{Store: &info.SecretStore})
	}
}

// secretDone prints a secret that the CLI set, and the warnings of the
// daemon for its value. With verify, it asks the service if it accepts the
// value.
func (a *app) secretDone(ctx context.Context, c *client.Client, s *api.Secret, verify bool) error {
	var res *api.SecretVerification
	if verify {
		r, err := c.VerifySecret(ctx, s.Scope, s.Name)
		if err != nil {
			// The secret is set, so this is not an error of the command.
			_, msg, _ := classify(err)
			a.warnf("Sandpit did not check the value: %s", oneLine(msg))
		} else {
			res = r
		}
	}
	if a.jsonOut() {
		if res != nil {
			s.Status = verificationStatus(res)
		}
		if err := a.printJSON(s); err != nil {
			return err
		}
	} else {
		store := str(s.Store)
		if store != "" {
			store = " in the " + store + " store"
		}
		if _, err := fmt.Fprintf(a.out, "Secret %s is set for %s%s.\n", clean(s.Name), clean(scopeName(s.Scope)), clean(store)); err != nil {
			return err
		}
		a.secretWarnings(s)
		a.plainStoreWarning(s)
		a.newSecretNote(ctx, c, s)
	}
	if res == nil {
		return nil
	}
	return a.verified(s.Name, res, false)
}

// newSecretNote tells how a sandbox gets the secret of an account, and which
// running sandboxes need a restart for a new secret.
func (a *app) newSecretNote(ctx context.Context, c *client.Client, s *api.Secret) {
	if account, ok := secrets.ScopeAccount(s.Scope); ok {
		a.infof("A sandbox uses it only when you make the sandbox with this account. For example, run: sandpit run AGENT --account %s=%s", clean(s.Name), account)
		if s.Sandboxes == nil {
			return
		}
	}
	a.secretSandboxes(ctx, c, s)
}

// verificationStatus returns the result of a check as the state of the
// secret, or nil when the check gave no answer.
func verificationStatus(v *api.SecretVerification) *api.SecretStatus {
	st := &api.SecretStatus{Message: v.Message, Hint: v.Hint, Host: v.Host, HttpStatus: v.HttpStatus}
	switch v.Result {
	case api.SecretVerificationAccepted:
		st.State = api.SecretStateOk
	case api.SecretVerificationRefused:
		st.State = api.SecretStateRejected
	default:
		return nil
	}
	return st
}

// verified prints the result of a check of the secret name. A refused value
// is an error. With must, a check with no answer is an error too.
func (a *app) verified(name string, v *api.SecretVerification, must bool) error {
	switch {
	case v.Result == api.SecretVerificationAccepted:
		a.infof("%s", oneLine(v.Message))
		return nil
	case v.Result == api.SecretVerificationRefused:
		return &stopError{code: exitFailed, msg: fmt.Sprintf("the secret %s does not work: %s", clean(name), oneLine(v.Message)), hint: str(v.Hint)}
	case must:
		return &stopError{code: exitFailed, msg: fmt.Sprintf("Sandpit cannot tell if the secret %s works: %s", clean(name), oneLine(v.Message)), hint: str(v.Hint)}
	}
	a.warnf("Sandpit cannot tell if the secret %s works: %s", clean(name), oneLine(v.Message))
	return nil
}

func (a *app) secretVerifyCmd() *cobra.Command {
	var sf secretScopeFlags
	cmd := &cobra.Command{
		Use:   "verify SERVICE [--sandbox NAME | --account NAME]",
		Short: "Ask a service if it accepts a stored secret",
		Long: `Verify asks the server of a built-in service if it accepts the stored value.
The daemon sends one request that costs nothing, for example a request for
the list of models. The value goes only to the host of the service. A secret
of a credential helper runs the helper.

Verify returns exit code 0 when the server accepts the value, and exit code 1
when the server refuses it or gives no clear answer. Some services have no
such request. For these services, verify gives an error, with exit code 125.

"sandpit secret ls" shows the result in the STATE column until the daemon
stops or the value changes.`,
		Example: `  sandpit secret verify github
  sandpit secret verify anthropic --account work`,
		Args: exactArgs(1, "one SERVICE name"),
		RunE: func(cmd *cobra.Command, args []string) error {
			scope, err := sf.scope(cmd)
			if err != nil {
				return err
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			res, err := c.VerifySecret(cmd.Context(), scope, args[0])
			if err != nil {
				return err
			}
			if a.jsonOut() {
				if err := a.printJSON(res); err != nil {
					return err
				}
			} else if res.Result == api.SecretVerificationAccepted {
				_, err := fmt.Fprintf(a.out, "The secret %s works: %s\n", clean(args[0]), oneLine(res.Message))
				return err
			}
			if res.Result == api.SecretVerificationAccepted {
				return nil
			}
			return a.verified(args[0], res, true)
		},
	}
	sf.add(cmd, a)
	return cmd
}

// secretState returns the STATE column of secret ls: "ok", "refused",
// "helper failed", "login needed", or "" when the daemon does not know.
func secretState(s *api.Secret) string {
	switch {
	case s.Oauth != nil && s.Oauth.NeedsLogin:
		return "login needed"
	case s.Status == nil:
		return ""
	}
	switch s.Status.State {
	case api.SecretStateOk:
		return "ok"
	case api.SecretStateRejected:
		return "refused"
	case api.SecretStateHelperFailed:
		return "helper failed"
	}
	return string(s.Status.State)
}

// secretProblem returns what is wrong with a secret and what to do, or ""
// for a secret with no known problem.
func secretProblem(s *api.Secret) (msg, hint string) {
	st := s.Status
	switch {
	case s.Oauth != nil && s.Oauth.NeedsLogin:
		return "The login needs a new sign-in.", "To log in again, run: sandpit secret login " + s.Name + secrets.ScopeFlag(s.Scope)
	case st == nil || st.State == api.SecretStateOk:
		return "", ""
	}
	msg = strings.TrimSuffix(st.Message, ".")
	if st.Time != nil {
		msg += ", " + ago(*st.Time)
	}
	if box := str(st.Sandbox); box != "" {
		msg += ", for the sandbox " + box
	}
	return msg + ".", str(st.Hint)
}

// secretProblems prints a warning for each secret with a known problem.
func (a *app) secretProblems(list []api.Secret) {
	for i := range list {
		if msg, hint := secretProblem(&list[i]); msg != "" {
			a.warnf("%s", oneLine(strings.TrimSpace(fmt.Sprintf("the secret %s (%s) does not work. %s %s", list[i].Name, scopeName(list[i].Scope), msg, hint))))
		}
	}
}

// helperNote prints the result of the first run of a credential helper. A
// helper that failed gives an error: the reference is set, but the secret
// has no value now.
func (a *app) helperNote(s *api.Secret) error {
	a.secretWarnings(s)
	if s.Status == nil || s.Status.State != api.SecretStateHelperFailed {
		return nil
	}
	// The hint of the daemon can end with a command, so it comes last.
	hint := strings.TrimSpace("The secret is set, and the daemon runs the helper again when a sandbox needs the value. " + str(s.Status.Hint))
	return &stopError{code: exitFailed, msg: fmt.Sprintf("the secret %s has no value: %s", clean(s.Name), oneLine(strings.TrimSuffix(s.Status.Message, "."))), hint: hint}
}

// secretPlaces are the values of --in.
var secretPlaces = []api.SecretPlace{api.SecretPlaceHeader, api.SecretPlaceQuery, api.SecretPlaceBody}

// placesOf reads the values of --in.
func placesOf(cmd *cobra.Command, in []string) ([]api.SecretPlace, error) {
	var out []api.SecretPlace
	for _, v := range splitList(in) {
		p := api.SecretPlace(strings.ToLower(v))
		if !slices.Contains(secretPlaces, p) {
			return nil, usagef(cmd, "unknown place %q for --in: use header, query or body", v)
		}
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	if len(out) == 0 && cmd.Flags().Changed("in") {
		return nil, usagef(cmd, "--in needs one or more of header, query and body")
	}
	return out, nil
}

// headerOnly tells if a custom secret goes only in the header values. A
// daemon that does not send the places is older: its custom secrets go in
// all places.
func headerOnly(s *api.Secret) bool {
	return s.Places != nil && len(*s.Places) == 1 && (*s.Places)[0] == api.SecretPlaceHeader
}

// placesText names the places of a custom secret, for example "header,
// body". It is empty when the daemon does not tell them.
func placesText(s *api.Secret) string {
	if s.Places == nil {
		return ""
	}
	out := make([]string, len(*s.Places))
	for i, p := range *s.Places {
		out[i] = string(p)
	}
	return strings.Join(out, ", ")
}

// secretHosts returns the HOSTS column of secret ls. For a custom secret
// that does not go only in the headers, it also names the places.
func secretHosts(s *api.Secret) string {
	hosts := join(s.Hosts)
	if s.Kind != api.SecretKindCustom || headerOnly(s) || placesText(s) == "" {
		return hosts
	}
	return hosts + " (" + placesText(s) + ")"
}
