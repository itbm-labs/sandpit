package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/modelserver"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// lookupModelHost resolves the host name of a model server. Tests change it.
var lookupModelHost = func(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// The model server of a sandbox.
//
// A create request, or the setting agent_models, can give the agent another
// model server than the model service of the agent: a server on this
// computer, for example Ollama, a server on the network, or OpenRouter
// (package modelserver). The create asks the server for its models, so that
// it fails with a clear error when the server does not run or does not have
// the model. The sandbox keeps the server and the model (Sandbox.Model), and
// they do not change after the create.
//
// Each start gives the agent the settings of its model adapter
// (agents.ModelAdapter): variables in guestEnv, and configuration files in
// modelFiles.
//
// The network. The sandbox gets template rules for the server and for
// nothing else (modelRules). A server on this computer, or with a private
// address, gets HTTP rules too: only the calls that an agent makes work, so
// a sandbox cannot remove or load models. Such a server also needs a rule
// for its address, because no name rule can open a private address. The
// manager resolves the name at the create, and again at each start.
//
// Credentials. The sandbox does not get the credential services of the model
// providers and the rules of their hosts, because the agent does not use
// them. When the server is on the internet, the sandbox gets the service or
// the custom secret that is bound to its host (modelService, modelKey). The
// agent then sends a placeholder, as for its own model service. Each other
// server gets the fixed text modelNoKey as the key. The gateway writes a
// credential only into a TLS request, so a server with http:// gets no key.

// modelNoKey is the key of a server that needs none. Most agents do not start
// with no key. It does not look like a placeholder of Sandpit, which the
// gateway would report as a misuse.
const modelNoKey = "no-key"

// assumedWindow is the context window of a local server that does not tell
// it, in tokens. The agents need about 64000 tokens. Without a value, some
// agents expect the window of a large hosted model, and then the server cuts
// the start of the conversation with no error.
const assumedWindow = 65536

const (
	// modelWarnTimeout limits the check of the server at a later start.
	modelWarnTimeout = 3 * time.Second
	// resolveTimeout limits a name lookup for the rules of a server.
	resolveTimeout = 5 * time.Second
	// maxModelAddrs is the largest number of addresses of a server.
	maxModelAddrs = 16
)

// ModelConfig is the model server of a sandbox.
type ModelConfig struct {
	// Provider is the name of a provider (modelserver.Names).
	Provider string `json:"provider"`
	// Name is the name of the model.
	Name string `json:"name"`
	// BaseURL is the URL of the server, as a program on this computer uses
	// it.
	BaseURL string `json:"base_url"`
	// Context is the context window in tokens, or 0 when it is not known.
	Context int `json:"context_window,omitempty"`
	// Addresses are the private addresses of a server whose BaseURL has a
	// host name.
	Addresses []netip.Addr `json:"addresses,omitempty"`
}

func (c *ModelConfig) clone() *ModelConfig {
	if c == nil {
		return nil
	}
	out := *c
	out.Addresses = slices.Clone(c.Addresses)
	return &out
}

// check checks the values of a state file.
func (c *ModelConfig) check() error {
	if c == nil {
		return nil
	}
	if _, err := c.endpoint(); err != nil {
		return err
	}
	if len(c.Addresses) > maxModelAddrs {
		return errors.New("too many addresses")
	}
	for _, a := range c.Addresses {
		if !validModelAddr(a) {
			return fmt.Errorf("bad address %s", a)
		}
	}
	return errors.Join(modelserver.CheckName(c.Name), modelserver.CheckContext(c.Context))
}

// validModelAddr tells if a rule can open the private address a for a model
// server: never this computer, and never a link-local address, where a cloud
// has its metadata service.
func validModelAddr(a netip.Addr) bool {
	return a.IsValid() && a.Zone() == "" && !a.Is4In6() && policy.IsPrivate(a) &&
		!a.IsLoopback() && !a.IsUnspecified() && !a.IsLinkLocalUnicast() && !a.IsMulticast()
}

// endpoint returns the place of the server. The create checked the values,
// so an error means a state file that somebody changed.
func (c *ModelConfig) endpoint() (modelserver.Endpoint, error) {
	return modelserver.Parse(c.Provider, c.BaseURL)
}

// ModelRequest is the model server of a create request. An empty field gets
// the value of the setting agent_models, or the default value of the
// provider.
type ModelRequest struct {
	// Provider is the name of a provider. modelserver.None turns the server
	// of the settings off.
	Provider string
	Name     string
	BaseURL  string
	Context  int
}

// IsZero tells if the request has no value.
func (r *ModelRequest) IsZero() bool { return r == nil || *r == ModelRequest{} }

// modelPlan is the checked model server of a create request.
type modelPlan struct {
	// cfg has an empty Name until checkModel finds the only model of the
	// server.
	cfg ModelConfig
	// urls are the base URLs that checkModel tries.
	urls []string
	// models are the models of the server, after fetchModels.
	models []modelserver.Model
	// noCredentials tells that the sandbox gets no credentials
	// (Sandbox.NoCredentials).
	noCredentials bool
	// checked tells that checkModel ran.
	checked bool
	// warnings go to the new sandbox.
	warnings []string
}

// planModel finds the model server of a create request. It returns nil when
// the agent uses its own model service. The warning tells that the settings
// have a server for each agent, and that this agent cannot use one. planModel
// makes no connection.
func planModel(ag agents.Agent, req *ModelRequest, s config.Settings) (plan *modelPlan, warning string, xerr *Error) {
	var r ModelRequest
	if req != nil {
		r = *req
	}
	if r.Provider == modelserver.None {
		if r != (ModelRequest{Provider: modelserver.None}) {
			return nil, "", errInvalid("Remove the other values.", "the provider %s has no model, no base URL and no context window", modelserver.None)
		}
		return nil, "", nil
	}
	def, exact, ok := s.ModelFor(ag.Name)
	switch {
	case r.Provider == "" && !ok:
		if r.IsZero() {
			return nil, "", nil
		}
		return nil, "", errInvalid(
			"Give the server with --provider, for example: --provider ollama --model NAME. To select a model of the model service of the agent, use the arguments of the agent, for example: sandpit run "+ag.Name+" -- --model NAME",
			"a model needs a model provider")
	case r.IsZero() && !exact && !slices.Contains(ag.ModelProviders(), def.Provider):
		// The settings give each agent a server, but not this one. The
		// shell uses no model.
		if ag.Name == helperAgent {
			return nil, "", nil
		}
		return nil, "The setting agent_models has a model server for all agents, but " + ag.Name + " cannot use it. The agent uses its own model service.", nil
	case ok && (r.Provider == "" || r.Provider == def.Provider):
		if r.BaseURL == "" || r.BaseURL == def.BaseURL {
			r.BaseURL = def.BaseURL
			if r.Name == "" || r.Name == def.Name {
				r.Name = def.Name
				r.Context = cmp.Or(r.Context, def.ContextWindow)
			}
		}
		r.Provider = def.Provider
	}

	p, known := modelserver.Lookup(r.Provider)
	if !known {
		return nil, "", errInvalid("Use one of: "+strings.Join(modelserver.Names(), ", ")+". To use the model service of the agent, use: "+modelserver.None,
			"the model provider %q is not known", cleanText(r.Provider, 40))
	}
	if ag.Model == nil {
		return nil, "", errInvalid(modelAgentsHint(p), "the agent %s cannot use another model server", ag.Name)
	}
	if !ag.CanUse(p) {
		return nil, "", errInvalid(modelAgentsHint(p), "the agent %s needs a server with the API %s, and %s does not have it", ag.Name, apiTitle(ag.Model.API), p.Title)
	}
	if r.Name != "" {
		if err := modelserver.CheckName(r.Name); err != nil {
			return nil, "", errInvalid("", "bad model: %v", err)
		}
	}
	if err := modelserver.CheckContext(r.Context); err != nil {
		return nil, "", errInvalid("", "%v", err)
	}
	urls := p.URLs
	if r.BaseURL != "" {
		urls = []string{r.BaseURL}
	}
	if len(urls) == 0 {
		return nil, "", errInvalid("Give the URL with --base-url, for example: --base-url https://models.example.com/v1", "the provider %s needs a base URL", p.Name)
	}
	plan = &modelPlan{cfg: ModelConfig{Provider: p.Name, Name: r.Name, Context: r.Context}}
	for _, u := range urls {
		e, err := modelserver.Parse(p.Name, u)
		if err != nil {
			return nil, "", errInvalid("", "%v", err)
		}
		plan.urls = append(plan.urls, e.String())
	}
	plan.cfg.BaseURL = plan.urls[0]
	return plan, "", nil
}

// apiTitle is the name of an API of the package agents in a message.
func apiTitle(api string) string {
	switch api {
	case agents.APIAnthropic:
		return "Anthropic messages"
	case agents.APIOpenAIResponses:
		return "OpenAI responses"
	}
	return "OpenAI chat completions"
}

// modelAgentsHint names the built-in agents that can use the provider.
func modelAgentsHint(p modelserver.Provider) string {
	var names []string
	for _, a := range agents.Builtin() {
		if a.Available() && a.CanUse(p) {
			names = append(names, a.Name)
		}
	}
	return "Use one of the agents: " + strings.Join(names, ", ") + ". An agent of your own needs the key model in its agent file."
}

// modelClient returns the client for the checks of model servers.
func (m *manager) modelClient() *modelserver.Client {
	c := &modelserver.Client{RootCAs: m.modelRoots}
	if proxy := m.modelProxy; proxy != nil {
		c.Proxy = func(r *http.Request) (*url.URL, error) { return proxy(r.URL) }
	}
	return c
}

// checkNewModel runs checkModel for a new sandbox. It does nothing when the
// create uses a sandbox that exists: the sandbox keeps its model server, and
// a server that does not run must not stop the user from opening it.
func (m *manager) checkNewModel(ctx context.Context, plan *modelPlan, name, agent string, mode Mode, ws workspace.Info, kr *kitRequest) *Error {
	if plan == nil || plan.checked {
		return nil
	}
	m.mu.Lock()
	exists := false
	e := m.byName[name]
	if name == "" {
		e = m.findReuseLocked(agent, mode, ws, kr)
	}
	if e != nil {
		// A create makes a sandbox again whose create did not end.
		exists = !e.incompleteLocked()
	}
	m.mu.Unlock()
	if exists {
		return nil
	}
	return m.checkModel(ctx, plan, name)
}

// assumeModel accepts the plan of a moved sandbox with no request to the
// server: the server of the other computer can have another state here.
func (m *manager) assumeModel(ctx context.Context, plan *modelPlan) *Error {
	if plan == nil {
		return nil
	}
	e, err := modelserver.Parse(plan.cfg.Provider, plan.cfg.BaseURL)
	if err != nil {
		return errInvalid("", "%v", err)
	}
	if plan.cfg.Name == "" {
		return errInvalid("", "the model server has no model")
	}
	addrs, xerr := resolveModelHost(ctx, e)
	if xerr != nil {
		return xerr
	}
	plan.cfg.Addresses, plan.checked = addrs, true
	return nil
}

// fetchModels asks the server of the plan for its models. It selects the
// first base URL of the plan that a server answers at. The list is empty for
// a server with no list, for example because the list needs a key. The
// daemon never sends a key. timeout limits each request; 0 means the default.
func (m *manager) fetchModels(ctx context.Context, plan *modelPlan, timeout time.Duration) (modelserver.Endpoint, *Error) {
	var (
		e   modelserver.Endpoint
		err error
	)
	client := m.modelClient()
	client.Timeout = timeout
	for _, u := range plan.urls {
		var perr error
		if e, perr = modelserver.Parse(plan.cfg.Provider, u); perr != nil {
			return e, errInvalid("", "%v", perr)
		}
		plan.models, err = client.Models(ctx, e)
		if ctx.Err() != nil {
			return e, newError(CodeUnavailable, "", "the check of the model server was stopped")
		}
		var status *modelserver.StatusError
		if err == nil || errors.As(err, &status) || errors.Is(err, modelserver.ErrNotServer) {
			plan.cfg.BaseURL = u
			break
		}
	}
	if err != nil && (!errors.Is(err, modelserver.ErrNoList) || e.Provider.Complete) {
		return e, modelServerError(e.Provider, plan.urls, err)
	}
	return e, nil
}

// checkModel checks that the server of the plan runs and has the model, and
// fills the configuration of the plan. name is the name of the new sandbox,
// or empty.
func (m *manager) checkModel(ctx context.Context, plan *modelPlan, name string) *Error {
	e, xerr := m.fetchModels(ctx, plan, 0)
	if xerr != nil {
		return xerr
	}
	if xerr := plan.selectModel(e.Provider); xerr != nil {
		return xerr
	}
	if plan.cfg.Context == 0 && (e.Local || isPrivateIP(e)) {
		plan.cfg.Context = assumedWindow
	}
	if !e.Local {
		addrs, xerr := resolveModelHost(ctx, e)
		if xerr != nil {
			return xerr
		}
		plan.cfg.Addresses = addrs
		if xerr := m.checkModelKey(plan, e, name); xerr != nil {
			return xerr
		}
	}
	plan.checked = true
	return nil
}

// selectModel finds the model of the plan in the models of the server. With
// no name in the request, it takes the only model.
func (plan *modelPlan) selectModel(p modelserver.Provider) *Error {
	url, models := plan.cfg.BaseURL, plan.models
	get := ""
	if p.Get != "" {
		get = "Get the model with: " + fmt.Sprintf(p.Get, cmp.Or(plan.cfg.Name, "NAME"))
	}
	if plan.cfg.Name == "" {
		switch {
		case len(models) == 1:
			plan.cfg.Name = models[0].Name
		case len(models) > 1:
			return errInvalid("Give one of them with --model.", "%s at %s has more than one model: %s", p.Title, url, modelserver.NameList(models, ""))
		case p.Complete:
			return errInvalid(cmp.Or(get, "Start the server with a model."), "%s at %s has no model", p.Title, url)
		default:
			return errInvalid("Give the name of the model with --model.", "%s at %s does not give a list of its models", p.Title, url)
		}
	}
	found, ok := p.Find(models, plan.cfg.Name)
	switch {
	case ok:
		plan.cfg.Context = cmp.Or(plan.cfg.Context, found.Context)
	case !p.Complete:
		if len(models) > 0 {
			plan.warnings = append(plan.warnings, "The model list of "+url+" does not have the model "+plan.cfg.Name+". If the agent gets an error for the model, correct the name.")
		}
	case len(models) == 0:
		return errInvalid(cmp.Or(get, "Start the server with the model."), "%s at %s has no model", p.Title, url)
	default:
		hint := "Give one of the models of the server with --model."
		if get != "" {
			hint = get + ". Or give one of the models of the server with --model."
		}
		return errInvalid(hint, "%s at %s does not have the model %s. It has: %s", p.Title, url, plan.cfg.Name, modelserver.NameList(models, plan.cfg.Name))
	}
	return nil
}

// ModelCheck is the result of CheckModel.
type ModelCheck struct {
	// Model is the model server that a new sandbox of the agent gets, or nil
	// when the agent uses its own model service.
	Model *ModelConfig
	// Models are the models of the server. The list is empty when the server
	// does not give it.
	Models []modelserver.Model
	// Warnings are the warnings that the new sandbox gets.
	Warnings []string
}

// CheckModel does the check of a model server for a new sandbox of the
// agent, and makes no sandbox. req is as in CreateRequest. With list, it
// gets only the models of the server: a model name that is empty or that the
// server does not have is then no error, and Model has the name of req.
func (m *Manager) CheckModel(ctx context.Context, agent string, req *ModelRequest, list bool) (*ModelCheck, error) {
	out, xerr := m.impl.modelCheck(ctx, agent, req, list)
	if xerr != nil {
		return nil, xerr
	}
	return out, nil
}

func (m *manager) modelCheck(ctx context.Context, agent string, req *ModelRequest, list bool) (*ModelCheck, *Error) {
	ag, _, xerr := m.resolveAgent(agent)
	if xerr != nil {
		return nil, xerr
	}
	plan, note, xerr := planModel(ag, req, m.settings())
	if xerr != nil {
		return nil, xerr
	}
	out := &ModelCheck{}
	if note != "" {
		out.Warnings = append(out.Warnings, note)
	}
	if plan == nil {
		return out, nil
	}
	if list {
		_, xerr = m.fetchModels(ctx, plan, 0)
	} else {
		xerr = m.checkModel(ctx, plan, "")
	}
	if xerr != nil {
		return nil, xerr
	}
	out.Model, out.Models = plan.cfg.clone(), plan.models
	out.Warnings = append(out.Warnings, plan.warnings...)
	return out, nil
}

// modelServerError is the error of a server that does not give its models.
func modelServerError(p modelserver.Provider, urls []string, err error) *Error {
	where := strings.Join(urls, " and ")
	start := "Check the URL, and start the server."
	if p.Start != "" {
		start = "Start the server with: " + p.Start + ". If it listens at another address, give the address with --base-url."
	}
	text := cleanText(err.Error(), maxErrText)
	var status *modelserver.StatusError
	switch {
	case errors.As(err, &status) && (status.Status == http.StatusUnauthorized || status.Status == http.StatusForbidden):
		return newError(CodeUnavailable, "Start the server with no key. Only the programs on this computer and the sandboxes with a rule can use it.",
			"%s at %s needs a key, and Sandpit does not write a key into a request to such a server", p.Title, where)
	case errors.As(err, &status), errors.Is(err, modelserver.ErrNotServer):
		return newError(CodeUnavailable, "Check the port and the path of the base URL. Another program can use the port.",
			"the server at %s does not answer as %s: %s", where, p.Title, text)
	}
	return newError(CodeUnavailable, start, "%s does not answer at %s: %s", p.Title, where, text)
}

// isPrivateIP tells if the base URL has a private address.
func isPrivateIP(e modelserver.Endpoint) bool {
	ip, ok := e.IP()
	return ok && policy.IsPrivate(ip)
}

// resolveModelHost returns the private addresses of a server whose base URL
// has a host name. A name that the daemon cannot resolve has none: an
// upstream proxy can still know it.
func resolveModelHost(ctx context.Context, e modelserver.Endpoint) ([]netip.Addr, *Error) {
	if _, ok := e.IP(); ok || e.Local {
		return nil, nil
	}
	rctx, cancel := context.WithTimeout(ctx, resolveTimeout)
	defer cancel()
	all, err := lookupModelHost(rctx, e.Host)
	if err != nil {
		return nil, nil
	}
	var out []netip.Addr
	for _, a := range all {
		a = a.WithZone("").Unmap()
		switch {
		case !policy.IsPrivate(a) || slices.Contains(out, a):
		case a.IsLoopback() || a.IsUnspecified():
			return nil, errInvalid("For a server on this computer, use localhost in the base URL.", "the host name %s is the loopback address %s", e.Host, a)
		case !validModelAddr(a):
			return nil, errInvalid("Use another address of the server.", "the host name %s has the address %s, which a sandbox cannot use", e.Host, a)
		case len(out) < maxModelAddrs:
			out = append(out, a)
		}
	}
	slices.SortFunc(out, netip.Addr.Compare)
	return out, nil
}

// checkModelKey looks for the credential of a server that is not on this
// computer. OpenRouter does not work with no key.
func (m *manager) checkModelKey(plan *modelPlan, e modelserver.Endpoint, name string) *Error {
	service := modelService(e)
	if plan.noCredentials {
		if e.Provider.Name == modelserver.OpenRouter {
			return errInvalid("Make the sandbox with credentials, or use a model server that needs no key.",
				"%s needs an API key, and a sandbox with no credentials cannot use one", e.Provider.Title)
		}
		return nil
	}
	custom := credentials.CustomForHost(m.custom, name, e.Host, e.Port)
	have := len(custom) > 0
	if service != "" && m.sec != nil {
		if c, err := credentials.NewSandbox(cmp.Or(name, defaultSecretScope), []string{service}); err == nil {
			c.SetKeyOnly([]string{service})
			have = have || len(c.Services(m.sec)) > 0
		}
	}
	switch {
	case have && !e.TLS:
		plan.warnings = append(plan.warnings, "The base URL "+plan.cfg.BaseURL+" does not use https, so Sandpit does not send the key of the server.")
	case have || !e.TLS:
	case e.Provider.Name == modelserver.OpenRouter && service != "":
		return errInvalid("Set the key with: sandpit secret set "+service, "%s needs an API key, and there is no secret %s", e.Provider.Title, service)
	case service != "":
		plan.warnings = append(plan.warnings, "There is no key for "+e.Host+". If the server needs one, set it with: sandpit secret set "+service)
	default:
		plan.warnings = append(plan.warnings, "There is no key for "+e.Host+". If the server needs one, set it with: sandpit secret set-custom NAME --host "+e.Host)
	}
	return nil
}

// defaultSecretScope is a sandbox name for a look at the global secrets.
const defaultSecretScope = "new-sandbox"

// modelService returns the built-in credential service of a model provider
// that is bound to the host of the server, or "".
func modelService(e modelserver.Endpoint) string {
	if e.Local || !e.TLS {
		return ""
	}
	for _, s := range credentials.ServicesForHost(e.Host, e.Port) {
		if agents.IsModelService(s) {
			return s
		}
	}
	return ""
}

// apply changes the adapter ag for the model server: other credential
// services, no rules of the model providers, and the state paths of the
// configuration files.
func (c *ModelConfig) apply(ag agents.Agent) agents.Agent {
	if c == nil {
		return ag
	}
	ag = ag.WithModelServer()
	if e, err := c.endpoint(); err == nil {
		if s := modelService(e); s != "" {
			ag.Services = append(ag.Services, s)
			// The agent sends a key, and not the login of another program.
			ag.KeyOnly = append(ag.KeyOnly, s)
		}
	}
	return ag
}

// modelSettings returns the settings of the agent for the model server of
// the sandbox. key is the key that the agent sends.
func (sb *Sandbox) modelSettings(key string) (agents.ModelSettings, bool) {
	if sb.Model == nil {
		return agents.ModelSettings{}, false
	}
	ag, ok := sb.adapter(nil)
	if !ok || ag.Model == nil {
		return agents.ModelSettings{}, false
	}
	e, err := sb.Model.endpoint()
	if err != nil {
		return agents.ModelSettings{}, false
	}
	s := agents.ModelServer{Name: sb.Model.Name, URL: e.OpenAIURL(), Key: key, Context: sb.Model.Context, Local: e.Local || isPrivateIP(e) || len(sb.Model.Addresses) > 0}
	if ag.Model.API == agents.APIAnthropic {
		s.URL = e.AnthropicURL()
	}
	return ag.ModelSettings(s)
}

// modelKey returns the key that the agent sends to its model server: the
// placeholder of the credential that is bound to the host, or modelNoKey.
// env holds the guest variables of the credentials of the sandbox.
func (sb *Sandbox) modelKey(env map[string]string, custom credentials.CustomLookup) string {
	e, err := sb.Model.endpoint()
	if err != nil || e.Local || !e.TLS {
		return modelNoKey
	}
	for _, c := range credentials.CustomForHost(custom, sb.Name, e.Host, e.Port) {
		if len(c.Env) > 0 && env[c.Env[0]] != "" {
			return env[c.Env[0]]
		}
	}
	if svc, ok := credentials.LookupService(modelService(e)); ok && len(svc.EnvVars) > 0 && env[svc.EnvVars[0]] != "" {
		return env[svc.EnvVars[0]]
	}
	return modelNoKey
}

// modelEnv returns the variables of the agent for its model server, or nil.
// env holds the guest variables of the credentials of the sandbox.
func modelEnv(sb *Sandbox, env map[string]string, custom credentials.CustomLookup) map[string]string {
	if sb.Model == nil {
		return nil
	}
	set, _ := sb.modelSettings(sb.modelKey(env, custom))
	return set.Env
}

// modelFiles adds the configuration files of the agent for its model server
// to the guest configuration of a start. The files do not hold the key.
func (m *manager) modelFiles(sb *Sandbox, spec *backend.Spec) {
	set, ok := sb.modelSettings("")
	if !ok {
		return
	}
	files := append(slices.Clip(spec.Guest.Files), guestAgentFiles(set.Files)...)
	var keys []guestproto.TOMLKeys
	for _, k := range set.Keys {
		keys = append(keys, guestproto.TOMLKeys{Path: k.Path, Set: maps.Clone(k.Set)})
	}
	if err := errors.Join(guestproto.ValidateAgentFiles(files), guestproto.ValidateTOMLKeys(keys)); err != nil {
		m.log.Warn("the agent does not get the files for its model server", "sandbox", sb.Name, "err", cleanText(err.Error(), maxErrText))
		return
	}
	spec.Guest.Files, spec.Guest.TOMLKeys = files, keys
}

// modelRules returns the template rules that open the model server for the
// sandbox name.
func modelRules(name string, c *ModelConfig) []policy.Rule {
	if c == nil {
		return nil
	}
	e, err := c.endpoint()
	if err != nil {
		return nil
	}
	rule := policy.Rule{Action: policy.Allow, Kind: policy.KindNetwork, Sandbox: name, Source: policy.SourceTemplate}
	hosts := []string{e.HostPort()}
	for _, a := range c.Addresses {
		hosts = append(hosts, netip.AddrPortFrom(a, e.Port).String())
	}
	var rules []policy.Rule
	for _, h := range hosts {
		r := rule
		r.Hosts = []string{h}
		rules = append(rules, r)
	}
	if !e.Local && !isPrivateIP(e) && len(c.Addresses) == 0 {
		return rules
	}
	get, post := e.Paths()
	for _, x := range []struct {
		methods, paths []string
	}{{[]string{http.MethodGet, http.MethodHead}, get}, {[]string{http.MethodPost}, post}} {
		r := rule
		r.Kind, r.Hosts, r.Methods, r.Paths = policy.KindHTTP, slices.Clone(hosts), x.methods, x.paths
		rules = append(rules, r)
	}
	return rules
}

// checkModelPolicy tells that a deny rule or the organisation policy does not
// let the sandbox reach its model server.
func (m *manager) checkModelPolicy(ctx context.Context, name string, c *ModelConfig) *Error {
	if c == nil || m.pol == nil {
		return nil
	}
	e, err := c.endpoint()
	if err != nil {
		return errInvalid("", "%v", err)
	}
	req := policy.Request{Sandbox: name, Host: e.Host, Port: e.Port}
	if e.Local {
		req.IP = netconf.HostServicesIP
	} else if ip, ok := e.IP(); ok {
		req.Host, req.IP = "", ip
	}
	d := m.pol.Decide(ctx, req)
	if d.Action != policy.Deny {
		return nil
	}
	return newError(CodeForbidden, "See the rules with: sandpit policy ls", "the network policy does not let the sandbox reach the model server %s: %s",
		c.BaseURL, cleanText(d.Reason, maxErrText))
}

// refreshModel resolves the host name of the model server again before a
// start, and sets the rules when a private address changed. A server that had
// only public addresses at the create never gets a rule for a private
// address: its name could then open an address of the local network. The
// caller holds the operation lock. It returns true when the sandbox changed.
func (m *manager) refreshModel(ctx context.Context, e *entry) bool {
	sb, ag := m.snapshot(e)
	if sb.Model == nil || len(sb.Model.Addresses) == 0 {
		return false
	}
	ep, err := sb.Model.endpoint()
	if err != nil {
		return false
	}
	addrs, xerr := resolveModelHost(ctx, ep)
	if xerr != nil || len(addrs) == 0 || slices.Equal(addrs, sb.Model.Addresses) {
		return false
	}
	model := sb.Model.clone()
	model.Addresses = addrs
	if err := m.setTemplateRules(sb.Name, ag.Rules, model); err != nil {
		return false
	}
	m.update(e, func(s *Sandbox) { s.Model = model })
	m.log.Info("the model server of the sandbox has new addresses", "sandbox", sb.Name, "addresses", addrs)
	return true
}

// warnModel adds modelWarning to the sandbox in the answer of a start. The
// state of the sandbox does not get it, because the server can start later.
func (m *manager) warnModel(ctx context.Context, sb *Sandbox) {
	if w := m.modelWarning(ctx, sb); w != "" {
		sb.Warnings = append(sb.Warnings, w)
	}
}

// modelWarning asks the model server of a sandbox that exists for its models,
// and tells when the agent cannot work, or returns "". It asks only a server
// on this computer or on the local network.
func (m *manager) modelWarning(ctx context.Context, sb *Sandbox) string {
	if sb.Model == nil {
		return ""
	}
	e, err := sb.Model.endpoint()
	if err != nil {
		return ""
	}
	if !e.Local && !isPrivateIP(e) && len(sb.Model.Addresses) == 0 {
		// A service on the internet. The user cannot start it.
		return ""
	}
	plan := &modelPlan{cfg: *sb.Model.clone(), urls: []string{sb.Model.BaseURL}}
	_, xerr := m.fetchModels(ctx, plan, modelWarnTimeout)
	if xerr == nil {
		xerr = plan.selectModel(e.Provider)
	}
	if xerr == nil || ctx.Err() != nil {
		return ""
	}
	return sentence(xerr.Message) + " " + sentence(xerr.Hint)
}

// sentence makes a sentence from the text of an error.
func sentence(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + strings.TrimSuffix(s[1:], ".") + "."
}

// checkReuseModel checks the model of a request against a sandbox that
// exists.
func checkReuseModel(sb *Sandbox, req *ModelRequest) *Error {
	if req.IsZero() {
		return nil
	}
	hint := "The model server is fixed at create. Give another name with --name, or remove the sandbox (sandpit rm " + sb.Name + ") and make it again."
	have := sb.Model
	if have == nil {
		if req.Provider == modelserver.None {
			return nil
		}
		return newError(CodeConflict, hint, "sandbox %s exists and uses the model service of the agent", sb.Name)
	}
	same := req.Provider == "" || req.Provider == have.Provider
	if same && req.Name != "" {
		p, _ := modelserver.Lookup(have.Provider)
		_, same = p.Find([]modelserver.Model{{Name: have.Name}}, req.Name)
	}
	if same && req.BaseURL != "" {
		e, err := modelserver.Parse(have.Provider, req.BaseURL)
		if err != nil {
			return errInvalid("", "%v", err)
		}
		old, err := have.endpoint()
		same = err == nil && e.Same(old)
	}
	if same && (req.Context == 0 || req.Context == have.Context) {
		return nil
	}
	return newError(CodeConflict, hint, "sandbox %s exists with another model: %s on %s", sb.Name, have.Name, have.BaseURL)
}
