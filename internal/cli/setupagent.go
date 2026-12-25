package cli

import (
	"context"
	"errors"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/pkg/api"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// This file has the steps of sandpit setup for the credentials, the agent
// and its template.

// ---- The credentials and the agent ----

// readSecrets reads the names of the secrets for all sandboxes.
func (s *setupRun) readSecrets(ctx context.Context) error {
	list, err := s.c.ListSecrets(ctx)
	if err != nil {
		return err
	}
	s.set = map[string]bool{}
	for _, x := range list {
		if x.Scope == secretScope("") {
			s.set[x.Name] = true
		}
	}
	return nil
}

// credentials imports the API keys of this computer.
func (s *setupRun) credentials(ctx context.Context) error {
	a := s.a
	if err := a.checkImportEnv(ctx, s.c); err != nil {
		var se *sandpitError
		if !errors.As(err, &se) {
			return err
		}
		s.say(stepSkip, stepCredentials, se.msg, "")
		return nil
	}
	found, err := a.findSecrets(ctx, s.c, secretScope(""), nil)
	if err != nil {
		return err
	}
	defer func() {
		for _, f := range found {
			wipe(f.value)
		}
	}()
	var left, failed []string
	for i := range found {
		f := &found[i]
		switch f.Status {
		case importLogin:
			s.logins[f.Service] = f.Source
			continue
		case importNotValid:
			a.warnf("cannot use %s for %s: %s", f.Source, f.Service, f.Hint)
			continue
		case importSet:
			continue
		}
		yes := s.o.importAll
		if !yes {
			q, def := importQuestion(*f)
			if yes, err = s.choose(ctx, q, def, false); err != nil {
				return err
			}
		}
		if !yes {
			left = append(left, f.Service)
			continue
		}
		if err := a.importSecret(ctx, s.c, secretScope(""), f); err != nil {
			failed = append(failed, f.Service+": "+f.Hint)
		}
	}
	if err := s.readSecrets(ctx); err != nil {
		return err
	}
	if len(failed) > 0 {
		return &cmdError{msg: "cannot import " + strings.Join(failed, "; ")}
	}
	var names []string
	for _, svc := range credentials.Services() {
		if s.set[svc.Name] {
			names = append(names, svc.Name)
		}
	}
	msg, status := "", stepOK
	if len(names) > 0 {
		msg = "the secret store has " + strings.Join(names, ", ")
	}
	if len(left) > 0 {
		if msg != "" {
			msg += ". "
		} else {
			status = stepSkip
		}
		msg += "Not imported: " + strings.Join(left, ", ") + ". To import: sandpit secret import " + strings.Join(left, " ")
	}
	if msg == "" {
		status, msg = stepSkip, "found no API keys on this computer"
	}
	s.say(status, stepCredentials, msg, "")
	return nil
}

// agentOrder is the order of the agents in the list of setup. The other
// agents of this version follow.
var agentOrder = []string{"claude", "codex", "gemini", "copilot", "opencode", "kiro"}

// setupAgents are the agents that setup offers: all agents of this version
// except the shell, which needs no preparation.
func setupAgents() []agents.Agent {
	var out []agents.Agent
	for _, ag := range agents.Builtin() {
		if ag.Available() && ag.Name != "shell" {
			out = append(out, ag)
		}
	}
	rank := func(ag agents.Agent) int {
		if i := slices.Index(agentOrder, ag.Name); i >= 0 {
			return i
		}
		return len(agentOrder)
	}
	slices.SortStableFunc(out, func(a, b agents.Agent) int { return rank(a) - rank(b) })
	return out
}

// modelServices returns the credential services that an agent can use for
// its model. One of them is sufficient.
func modelServices(ag agents.Agent) []string {
	var out []string
	for _, n := range ag.Services {
		if n != "github" && n != awsService {
			out = append(out, n)
		}
	}
	return out
}

// hasCredential tells if the agent has a credential for its model. With an
// AWS key, an agent can use Amazon Bedrock.
func (s *setupRun) hasCredential(ag agents.Agent) bool {
	svcs := modelServices(ag)
	if len(svcs) == 0 {
		return true
	}
	if slices.Contains(ag.Services, awsService) {
		svcs = append(svcs, awsService)
	}
	return slices.ContainsFunc(svcs, func(n string) bool { return s.set[n] })
}

// credentialCommand returns the command that gives the agent a credential.
func (s *setupRun) credentialCommand(ag agents.Agent) string {
	svcs := modelServices(ag)
	if len(svcs) == 0 {
		return ""
	}
	if def, ok := credentials.LookupService(svcs[0]); ok && def.OAuth != "" && ag.OAuth != nil {
		return "sandpit secret login " + svcs[0]
	}
	return "sandpit secret set " + svcs[0]
}

// selectAgent selects the agent, and gives it a credential.
func (s *setupRun) selectAgent(ctx context.Context) error {
	if s.set == nil {
		if err := s.readSecrets(ctx); err != nil {
			return err
		}
	}
	list := setupAgents()
	switch s.agent = s.o.agent; {
	case s.agent == "":
		// An agent with a template is the agent of an earlier setup, or of
		// an earlier run.
		for _, ag := range list {
			if _, ok := s.templateOf(ctx, ag.Name); ok && (s.agent == "" || s.hasCredential(ag)) {
				s.agent = ag.Name
				if s.hasCredential(ag) {
					break
				}
			}
		}
		if s.agent != "" {
			break
		}
		def := s.bestAgent(list)
		switch {
		case s.ask:
			opts := make([]option, 0, len(list)+1)
			for _, ag := range list {
				opts = append(opts, option{ag.Name, ag.Description + "."})
			}
			opts = append(opts, option{noAgent, "Prepare no agent now."})
			i, err := s.selectOne(ctx, "Which agent do you want to prepare?", opts, def)
			if err != nil {
				return err
			}
			s.agent = opts[i].name
		case s.o.yes:
			s.agent = list[def].Name
		default:
			s.say(stepSkip, stepAgent, "no agent is selected. To prepare one: sandpit setup --agent NAME", "")
			return nil
		}
	}
	if s.agent == noAgent {
		s.agent = ""
		s.say(stepSkip, stepAgent, "no agent is selected. To prepare one: sandpit setup --agent NAME", "")
		return nil
	}
	ag, _ := agents.Lookup(s.agent)
	if !s.hasCredential(ag) && s.ask {
		if err := s.askCredential(ctx, ag); err != nil {
			return err
		}
	}
	if !s.hasCredential(ag) {
		s.say(stepTodo, stepAgent, s.agent+" has no credential for its model", "Run: "+s.credentialCommand(ag))
		return nil
	}
	var with []string
	for _, n := range append(modelServices(ag), awsService) {
		if s.set[n] && slices.Contains(ag.Services, n) {
			with = append(with, n)
		}
	}
	if slices.Equal(with, []string{awsService}) {
		host := s.bedrockHost()
		if denied, _, err := policyHosts(ctx, s.c, "", []string{host}); err == nil && len(denied) > 0 {
			s.say(stepTodo, stepAgent, s.agent+" has only an AWS key, and the network policy blocks Amazon Bedrock",
				"Allow the Bedrock host of your region: "+allowCommand(denied))
			return nil
		}
	}
	s.say(stepOK, stepAgent, s.agent+", with the secret "+strings.Join(with, ", "), "")
	return nil
}

// bestAgent returns the index of the agent that fits this computer best: it
// has a secret, its program is here, or it has an account login here. An
// agent that works with the keys of many providers has less weight, because
// such a key can be for something else.
func (s *setupRun) bestAgent(list []agents.Agent) int {
	best, top := 0, 0
	for i, ag := range list {
		score := 0
		svcs := modelServices(ag)
		if len(svcs) == 1 && s.logins[svcs[0]] != "" {
			score += 2
		}
		if s.hasCredential(ag) {
			if score++; len(svcs) == 1 {
				score += 3
			}
		}
		if len(ag.Command) > 0 {
			if _, err := s.a.probes.lookPath(path.Base(ag.Command[0])); err == nil {
				score += 3
			}
		}
		if score > top {
			best, top = i, score
		}
	}
	return best
}

// askCredential asks how to give the agent a credential: a login, a key or
// nothing now.
func (s *setupRun) askCredential(ctx context.Context, ag agents.Agent) error {
	a := s.a
	svcs := modelServices(ag)
	svc := svcs[0]
	if len(svcs) > 1 {
		opts := make([]option, 0, len(svcs)+1)
		for _, n := range svcs {
			opts = append(opts, option{name: n})
		}
		opts = append(opts, option{"later", "Set no credential now."})
		i, err := s.selectOne(ctx, "For which provider do you have an API key for "+ag.Name+"?", opts, 0)
		if err != nil || i == len(svcs) {
			return err
		}
		svc = svcs[i]
		return s.askKey(ctx, svc)
	}
	type choice struct {
		option
		run func() error
	}
	var list []choice
	if ag.OAuth != nil && len(a.loginMethods(ctx, s.c, svc)) > 0 {
		text := "Log in with your account, for example a subscription."
		if from := s.logins[svc]; from != "" {
			text = "Log in with your account, as in " + strings.TrimPrefix(from, "the ") + "."
		}
		list = append(list, choice{option{"login", text}, func() error {
			cmd := a.secretLoginCmd()
			cmd.SetContext(ctx)
			return a.oauthLogin(cmd, svc, loginOpts{timeout: defaultLoginTimeout})
		}})
	}
	if svc == "copilot" {
		if f, err := a.findSecrets(ctx, s.c, secretScope(""), []string{svc}); err == nil && len(f) > 0 && f[0].Status == importNew {
			defer wipe(f[0].value)
			list = append(list, choice{option{"gh", "Use the token of " + strings.TrimPrefix(f[0].Source, "the login of ") + "."}, func() error {
				return a.importSecret(ctx, s.c, secretScope(""), &f[0])
			}})
		}
	}
	list = append(list, choice{option{"key", "Type an API key or a token."}, func() error { return s.askKey(ctx, svc) }},
		choice{option{"later", "Set no credential now."}, func() error { return nil }})
	opts := make([]option, len(list))
	for i, l := range list {
		opts[i] = l.option
	}
	i, err := s.selectOne(ctx, ag.Name+" needs a credential for "+svc+". The sandbox never sees it.", opts, 0)
	if err != nil {
		return err
	}
	if err := list[i].run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// The agent gets a todo line, and setup goes on.
		_, msg, _ := classify(err)
		a.warnf("the credential is not set: %s", clean(msg))
	}
	return s.readSecrets(ctx)
}

// askKey asks for the key of a service with no echo, and stores it.
func (s *setupRun) askKey(ctx context.Context, svc string) error {
	a := s.a
	v, err := a.readNoEcho(ctx, "Key for "+svc+" (it does not show; Enter to set it later): ")
	if err != nil {
		return &setupEnd{err}
	}
	defer wipe(v)
	def, _ := credentials.LookupService(svc)
	key := []byte(strings.TrimSpace(string(v)))
	defer wipe(key)
	problem, skip := checkFoundValue(def, key)
	switch {
	case skip:
		return nil
	case problem != "":
		return &cmdError{msg: problem}
	}
	if err := a.putSecret(ctx, s.c, secretScope(""), svc, string(key), false); err != nil {
		return err
	}
	s.set[svc] = true
	return nil
}

// ---- The template ----

// templateOf returns the reference of the template of an agent, and tells
// if the daemon has it.
func (s *setupRun) templateOf(ctx context.Context, agent string) (ref string, ready bool) {
	if s.settings == nil {
		v := s.a.settingsFor(ctx, s.c)
		s.settings = &v
	}
	ref = strings.TrimSpace(s.settings.Agents[agent])
	if ref == "" {
		tp, ok := officialtemplates.ForAgent(agent)
		if !ok {
			return "", false
		}
		r, err := tp.Ref(s.settings.BaseImage())
		if err != nil {
			return "", false
		}
		ref = r
	}
	ready, err := s.a.hasTemplate(ctx, s.c, ref)
	return ref, err == nil && ready
}

// deniedBuild returns the hosts that the first run of the agent needs for the
// build of its template and that the network policy denies, for example with
// the preset deny-all. The hosts of the model are not a problem: each agent
// has rules for them. It returns none when the daemon has the template, or
// pulls it itself.
func (s *setupRun) deniedBuild(ctx context.Context) []string {
	ref, ready := s.templateOf(ctx, s.agent)
	name, _, official := officialtemplates.ParseRef(ref)
	if ready || !official {
		return nil
	}
	tp, ok := officialtemplates.Lookup(name)
	if !ok {
		return nil
	}
	denied, _, err := policyHosts(ctx, s.c, "", buildHosts(tp))
	if err != nil {
		return nil // The build makes the same check, and tells the error.
	}
	return denied
}

// bedrockHost is the host of Amazon Bedrock for the region of the user. An
// agent has no rule for it, because each region has its own host.
func (s *setupRun) bedrockHost() string {
	region := strings.TrimSpace(s.a.d.Getenv("AWS_REGION"))
	if region == "" {
		region = strings.TrimSpace(s.a.d.Getenv("AWS_DEFAULT_REGION"))
	}
	if !awsRegion.MatchString(region) {
		region = "us-east-1"
	}
	return "bedrock-runtime." + region + ".amazonaws.com:443"
}

// awsRegion matches the name of an AWS region.
var awsRegion = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]{1,2}$`)

// prepareTemplate makes the template of the agent, which the first run
// needs.
func (s *setupRun) prepareTemplate(ctx context.Context) error {
	if s.agent == "" {
		return nil
	}
	ref, ready := s.templateOf(ctx, s.agent)
	if !ready {
		if denied := s.deniedBuild(ctx); len(denied) > 0 {
			s.say(stepTodo, stepTemplate, "the network policy blocks the hosts that the build of the template of "+s.agent+" needs: "+strings.Join(denied, ", "),
				"Run: "+allowCommand(denied)+". The first run of "+s.agent+" then builds the template. After that, you can remove the rule: sandpit policy ls, then sandpit policy rm ID")
			return nil
		}
		yes, err := s.choose(ctx, "Prepare the template of "+s.agent+" now? It downloads about 1.5 GB and takes some minutes. If not, the first run does it.", true, true)
		if err != nil {
			return err
		}
		if !yes {
			s.say(stepSkip, stepTemplate, "the first run of "+s.agent+" prepares its template", "")
			return nil
		}
		if err := s.a.ensureOfficial(ctx, s.c, api.SandboxCreate{Agent: s.agent}); err != nil {
			return err
		}
		if ref, ready = s.templateOf(ctx, s.agent); !ready {
			// The settings give another template, which the daemon pulls at
			// the first run.
			s.say(stepSkip, stepTemplate, "the first run of "+s.agent+" gets its template "+ref, "")
			return nil
		}
	}
	s.template = ref
	s.say(stepOK, stepTemplate, "the template of "+s.agent+" is ready", "")
	return nil
}
