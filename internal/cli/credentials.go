package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The credential of a new sandbox.
//
// An agent with no credential shows a login page in the sandbox, or stops.
// So run and create look for the credential of the agent before they make a
// sandbox, and before the build of a template, which can take minutes. When
// the host has none, the CLI offers the login or the key entry in a terminal.
// Else it prints a warning with the commands, and goes on.
//
// The CLI reads only the names of the secrets. It asks nothing when the user
// gives the agent a login or another provider with --env, and for a sandbox
// with kits, which can bring their own credentials. For an agent from an agent
// file, it only prints the warning, because the file does not tell if the
// agent needs a key of its services.

// maxCredentialAsks is how many times ensureCredential shows the choices.
const maxCredentialAsks = 5

// setSecretCommand is the command that sets the secret of a service.
func setSecretCommand(service string) string { return "sandpit secret set " + service }

// loginCommand is the command that runs the OAuth login of a service.
func loginCommand(service string) string { return "sandpit secret login " + service }

// ensureCredential looks for the credential that the agent of a new sandbox
// needs. An error means that the user stopped the command. A daemon that
// does not list the secrets, for example with a token of a small scope, gives
// no question and no warning.
func (a *app) ensureCredential(ctx context.Context, c *client.Client, req api.SandboxCreate) error {
	ag, builtin := agents.Lookup(req.Agent)
	need, ok := ag.Credential()
	if !builtin {
		ag, need, ok = a.fileCredential(ctx, c, req.Agent)
	}
	if !ok || envCredential(need, req.Env) {
		return nil
	}
	// The daemon refuses an account that has no secret for its service.
	accounts := val(req.Accounts)
	if slices.ContainsFunc(need.Services, func(s string) bool { return accounts[s] != "" }) {
		return nil
	}
	list, err := c.ListSecrets(ctx)
	if err != nil {
		return nil
	}
	have, ended := storedCredential(ag, need, list)
	if have {
		return nil
	}
	// create returns a sandbox that exists.
	if sb, err := a.findSandbox(ctx, c, req); err != nil || sb != nil {
		return nil
	}
	switch {
	case !builtin && len(need.Services) > 1:
		a.warnf("the agent %s has no credential: the host has no secret for any of the services %s. Set one, for example with: %s",
			clean(ag.Name), clean(strings.Join(need.Services, ", ")), clean(setSecretCommand(need.Services[0])))
		return nil
	case !builtin:
		a.warnCredential(ctx, c, ag, need, ended)
		return nil
	case len(need.Services) > 1:
		return a.offerProviderKey(ctx, c, ag, need)
	}
	return a.offerCredential(ctx, c, ag, need, ended)
}

// fileCredential returns the credential of the agent name of an agent file. ag
// has the login of the built-in agent that the file extends. ok is false for
// an agent with no services, and for another agent.
func (a *app) fileCredential(ctx context.Context, c *client.Client, name string) (ag agents.Agent, need agents.Credential, ok bool) {
	info := a.agentInfo(ctx, c, name)
	if info == nil || info.Source != api.AgentSourceUser || len(strs(info.Services)) == 0 {
		return ag, need, false
	}
	services := slices.Clone(strs(info.Services))
	base, extends := agents.Lookup(str(info.Extends))
	if extends {
		ag = base
		if need, ok = base.Credential(); !ok && slices.Equal(services, base.Services) {
			return ag, need, false // As the built-in agent, for example the shell.
		}
	}
	ag.Name = info.Name
	if envCredential(need, info.Env) {
		return ag, need, false // For example Amazon Bedrock in the env of the file.
	}
	// The other services of an extended agent are not for its login.
	if both := slices.DeleteFunc(slices.Clone(need.Services), func(s string) bool { return !slices.Contains(services, s) }); len(both) > 0 {
		need.Services = both
		return ag, need, true
	}
	// The secret of GitHub is for Git, when the agent has another service.
	if len(services) > 1 {
		services = slices.DeleteFunc(services, func(s string) bool { return s == "github" })
	}
	// The texts of the built-in agent are for the key of another service.
	need.Services, need.KeyName, need.LoginNote = services, "an API key", ""
	return ag, need, true
}

// envCredential tells if the variables of --env give the agent a login or
// another provider.
func envCredential(need agents.Credential, env *map[string]string) bool {
	if env == nil {
		return false
	}
	names := slices.Clone(need.Env)
	for _, s := range need.Services {
		names = append(names, serviceVars(s)...)
	}
	return slices.ContainsFunc(names, func(n string) bool { return (*env)[n] != "" })
}

// serviceVars returns the guest variables of a built-in service.
func serviceVars(service string) []string {
	svc, _ := credentials.LookupService(service)
	return svc.EnvVars
}

// storedCredential tells if a new sandbox of the agent gets one of the
// services that it needs from the global scope: an API key, an OAuth login
// that the agent can use, or a custom secret with a variable of the service.
// ended is true when the host has only a login that does not work any more.
func storedCredential(ag agents.Agent, need agents.Credential, list []api.Secret) (have, ended bool) {
	for _, s := range list {
		if s.Scope != "global" {
			continue
		}
		for _, n := range need.Services {
			switch {
			case s.Kind == api.SecretKindCustom:
				if slices.ContainsFunc(strs(s.Env), func(e string) bool { return slices.Contains(serviceVars(n), e) }) {
					return true, false
				}
			case s.Name != n:
			case s.Oauth == nil:
				return true, false
			case !ag.UsesLogin(n):
				// Only the agent of the service gets the files of a login.
			case s.Oauth.NeedsLogin:
				ended = true
			default:
				return true, false
			}
		}
	}
	return false, ended
}

// canOffer tells if ensureCredential can ask. The question and the result of
// a command go to the terminal, so stdout must be one too.
func (a *app) canOffer() bool {
	return a.canAsk() && a.term.StdoutIsTerminal() && !a.quiet && !a.jsonOut()
}

// credentialChoice is one line of the choices of offerCredential.
type credentialChoice struct {
	text string
	// do gives the credential to the daemon. Nil goes on with none.
	do func() error
}

// credentialProblem tells what is wrong with the credential of a service, and
// if the agent can use a login of the service.
func (a *app) credentialProblem(ctx context.Context, c *client.Client, ag agents.Agent, service string, ended bool) (what string, login bool) {
	what = "the host has no secret for the service " + service
	if ended {
		what = "the login of the service " + service + " does not work any more"
	}
	return what, ag.UsesLogin(service) && len(a.loginMethods(ctx, c, service)) > 0
}

// warnCredential warns that the agent has no credential for the only service
// that it needs, and gives the commands.
func (a *app) warnCredential(ctx context.Context, c *client.Client, ag agents.Agent, need agents.Credential, ended bool) {
	service := need.Services[0]
	what, login := a.credentialProblem(ctx, c, ag, service, ended)
	how := "Set " + need.KeyName + " with: " + setSecretCommand(service)
	if login {
		note := ""
		if need.LoginNote != "" {
			note = " (" + need.LoginNote + ")"
		}
		how = "Log in with: " + loginCommand(service) + note + ". Or set " + need.KeyName + " with: " + setSecretCommand(service)
	}
	a.noCredential = service
	a.warnf("the agent %s has no credential: %s. %s", clean(ag.Name), clean(what), clean(how))
}

// offerCredential tells that the agent has no credential for the only
// service that it needs. In a terminal, it offers the login, the key of the
// shell and the key entry.
func (a *app) offerCredential(ctx context.Context, c *client.Client, ag agents.Agent, need agents.Credential, ended bool) error {
	if !a.canOffer() {
		a.warnCredential(ctx, c, ag, need, ended)
		return nil
	}
	service := need.Services[0]
	what, login := a.credentialProblem(ctx, c, ag, service, ended)

	var choices []credentialChoice
	if v := a.shellKey(ctx, c, service); v != "" {
		choices = append(choices, credentialChoice{
			text: fmt.Sprintf("Use the value of %s in this shell (sandpit secret import-env %s)", v, v),
			do:   func() error { return a.putSecret(ctx, c, "global", service, a.d.Getenv(v), false) },
		})
	}
	choices = append(choices, credentialChoice{
		text: fmt.Sprintf("Set %s (%s)", need.KeyName, setSecretCommand(service)),
		do:   func() error { return a.enterKey(ctx, c, service) },
	})
	if login {
		text := "Log in on the host"
		if need.LoginNote != "" {
			text += "; " + need.LoginNote
		}
		l := credentialChoice{
			text: fmt.Sprintf("%s (%s)", text, loginCommand(service)),
			do: func() error {
				return a.oauthLogin(ctx, loginCommand(service), service, loginOpts{timeout: defaultLoginTimeout})
			},
		}
		if need.KeyFirst {
			choices = append(choices, l)
		} else {
			choices = append([]credentialChoice{l}, choices...)
		}
	}
	choices = append(choices, credentialChoice{text: "Continue with no credential"})

	for range maxCredentialAsks {
		fmt.Fprintf(a.errOut, "The agent %s needs a credential, and %s:\n", ag.Name, what)
		for i, ch := range choices {
			fmt.Fprintf(a.errOut, "  %d) %s\n", i+1, ch.text)
		}
		fmt.Fprint(a.errOut, "Choice [1]: ")
		ans, err := a.readLine()
		if err != nil {
			fmt.Fprintln(a.errOut)
			return &sandpitError{msg: "no answer: " + err.Error(), hint: "To make the sandbox with no question, give --no-input."}
		}
		n := 1
		if ans != "" {
			if n, err = strconv.Atoi(ans); err != nil || n < 1 || n > len(choices) {
				a.warnf("type a number from 1 to %d", len(choices))
				continue
			}
		}
		do := choices[n-1].do
		if do == nil {
			a.noCredential = service
			return nil
		}
		if err := do(); err != nil {
			if errors.Is(err, errLoginCancelled) {
				return &stopError{code: exitInterrupted, msg: "the login was cancelled, so Sandpit did not make a sandbox"}
			}
			if errors.Is(err, context.Canceled) {
				return errKeyCancelled
			}
			if ctx.Err() != nil {
				return err
			}
			a.warnError(err)
			continue
		}
		return nil
	}
	return &sandpitError{msg: "the agent " + ag.Name + " has no credential", hint: "To make the sandbox with no credential, give --no-input."}
}

// offerProviderKey is offerCredential for an agent that works with many
// model providers: it asks for the service.
func (a *app) offerProviderKey(ctx context.Context, c *client.Client, ag agents.Agent, need agents.Credential) error {
	services := strings.Join(need.Services, ", ")
	if !a.canOffer() {
		a.warnf("the agent %s has no API key of a model provider. Set the key of one service, for example with: %s. The services are %s",
			ag.Name, setSecretCommand(need.Services[0]), services)
		return nil
	}
	for range maxCredentialAsks {
		fmt.Fprintf(a.errOut, "The agent %s needs the API key of a model provider, and the host has none.\nThe services are %s.\nType a service to set its key, or press Enter to continue with no key: ", ag.Name, services)
		ans, err := a.readLine()
		if err != nil {
			fmt.Fprintln(a.errOut)
			return &sandpitError{msg: "no answer: " + err.Error(), hint: "To make the sandbox with no question, give --no-input."}
		}
		if ans == "" {
			return nil
		}
		if !slices.Contains(need.Services, ans) {
			a.warnf("%s is not one of the services", oneLine(ans))
			continue
		}
		if err := a.enterKey(ctx, c, ans); err != nil {
			if errors.Is(err, context.Canceled) {
				return errKeyCancelled
			}
			if ctx.Err() != nil {
				return err
			}
			a.warnError(err)
			continue
		}
		return nil
	}
	return &sandpitError{msg: "the agent " + ag.Name + " has no API key", hint: "To make the sandbox with no key, give --no-input."}
}

// errKeyCancelled is Ctrl-C at the entry of a key for a new sandbox.
var errKeyCancelled = &stopError{code: exitInterrupted, msg: "the key entry was cancelled, so Sandpit did not make a sandbox"}

// enterKey asks for the key of a service with no echo, and stores it in the
// global scope.
func (a *app) enterKey(ctx context.Context, c *client.Client, service string) error {
	var v []byte
	var err error
	if service == awsService {
		v, err = a.readAWSKey(ctx)
	} else {
		v, err = a.readSecret(ctx, service, false)
	}
	if err != nil {
		return err
	}
	defer wipe(v)
	if len(v) == 0 {
		return &cmdError{msg: "the secret is empty"}
	}
	return a.putSecret(ctx, c, "global", service, string(v), false)
}

// shellKey returns the name of a variable of the service that is set in this
// shell, or "" when there is none or when the organisation policy does not
// allow secrets from the environment.
func (a *app) shellKey(ctx context.Context, c *client.Client, service string) string {
	for _, v := range serviceVars(service) {
		if strings.TrimSpace(a.d.Getenv(v)) != "" {
			if a.checkImportEnv(ctx, c) != nil {
				return ""
			}
			return v
		}
	}
	return ""
}

// warnError prints an error that does not end the command as a warning, with
// its hint.
func (a *app) warnError(err error) {
	_, msg, hint := classify(err)
	a.warnf("%s", oneLine(msg))
	if hint != "" {
		fmt.Fprintf(a.errOut, "Hint: %s\n", clean(hint))
	}
}
