package credentials

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

// builtin are the built-in services, sorted by name. The table follows the
// specification, "Built-in services in phase 1". Phase 2 adds aws, and the
// services of the agents Copilot CLI (copilot) and Kiro CLI (kiro). Phase
// 4 adds the services of Cursor CLI (cursor) and Factory Droid (factory).
// Set available to true only when this version of Sandpit supports the
// service. A guest variable must not be in two services. OAuth names a
// provider of package oauth whose Service is the name of the service.
var builtin = []Service{
	{
		// Claude Code. An OAuth record (a Claude.ai or Console login) binds
		// api.anthropic.com and the token hosts platform.claude.com and
		// console.anthropic.com.
		Name:              "anthropic",
		EnvVars:           []string{"ANTHROPIC_API_KEY"},
		Hosts:             []string{"api.anthropic.com"},
		Inject:            []InjectRule{{Kind: InjectAnthropic}},
		OwnedHeaders:      []string{"x-api-key", "authorization"},
		PlaceholderFormat: "sk-ant-sandpit-%s",
		OAuth:             "anthropic",
		Phase:             1,
		available:         true,
	},
	{
		// Amazon Bedrock. The proxy signs each request again with SigV4,
		// so the guest needs no real key. The guest gets no
		// AWS_SESSION_TOKEN: the proxy writes the session token itself.
		// The control plane (bedrock.<region>.amazonaws.com) is not bound,
		// because the signer signs only for the runtime hosts.
		Name:    "aws",
		EnvVars: []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"},
		Hosts:   []string{"bedrock-runtime.*.amazonaws.com", "bedrock-runtime-fips.*.amazonaws.com"},
		Inject:  []InjectRule{{Kind: InjectSigV4}},
		OwnedHeaders: []string{
			"authorization", "x-amz-date", "x-amz-security-token", "x-amz-content-sha256",
		},
		PlaceholderFormat: "AKIASANDPIT%s",
		VarFormats: map[string]string{
			"AWS_ACCESS_KEY_ID":     "AKIASANDPIT%s",
			"AWS_SECRET_ACCESS_KEY": "sandpit-aws-%s",
		},
		ValueFormat: ValueAWS,
		Phase:       2,
		available:   true,
	},
	{
		// GitHub Copilot CLI. Copilot CLI reads COPILOT_GITHUB_TOKEN before
		// GH_TOKEN and GITHUB_TOKEN. It refuses a classic token (prefix
		// ghp_), so the placeholder has the prefix of a fine-grained token.
		// The service shares api.github.com with the github service. For a
		// request to that host, Prepare selects one owner (see
		// selectOwner). The service never uses the secret of the github
		// service.
		Name:              "copilot",
		EnvVars:           []string{"COPILOT_GITHUB_TOKEN"},
		Hosts:             []string{"api.github.com", "**.githubcopilot.com", "copilot-proxy.githubusercontent.com"},
		Inject:            []InjectRule{{Kind: InjectBearer}},
		OwnedHeaders:      []string{"authorization"},
		PlaceholderFormat: "github_pat_sandpit%s",
		Phase:             2,
		available:         true,
	},
	{
		// Cursor CLI. It sends the API key only to the exchange endpoint,
		// which gives a short-lived access token and a refresh token. It
		// sends the access token in all other requests. With an API key,
		// it never uses the refresh token: it exchanges the key again. The
		// template makes the CLI use HTTP/1.1, and then it sends all
		// requests to this host. The names of the calls (Connect RPC) that
		// make or read another credential of the account have one of the
		// Blocked texts.
		Name:         "cursor",
		EnvVars:      []string{"CURSOR_API_KEY"},
		Hosts:        []string{"api2.cursor.sh"},
		Inject:       []InjectRule{{Kind: InjectSession}},
		OwnedHeaders: []string{"authorization"},
		Session: &SessionExchange{
			Host:   "api2.cursor.sh",
			Path:   "/auth/exchange_user_api_key",
			Tokens: []string{"accessToken", "refreshToken"},
			Blocked: []string{
				"apikey", "accesstoken", "bearertoken", "refreshtoken", "scimtoken",
				"servicetoken", "sessiontoken", "secret", "serviceaccount", "mint",
			},
		},
		PlaceholderFormat: "crsr_sandpit%s",
		Phase:             4,
		available:         true,
	},
	{
		// Factory Droid with a Factory API key (keys that start with fk-).
		// The models of Factory have the same host as its API.
		Name:              "factory",
		EnvVars:           []string{"FACTORY_API_KEY"},
		Hosts:             []string{"api.factory.ai"},
		Inject:            []InjectRule{{Kind: InjectBearer}},
		OwnedHeaders:      []string{"authorization"},
		PlaceholderFormat: "fk-sandpit%s",
		Phase:             4,
		available:         true,
	},
	{
		Name:    "github",
		EnvVars: []string{"GH_TOKEN", "GITHUB_TOKEN"},
		Hosts:   []string{"api.github.com", "github.com"},
		Inject: []InjectRule{
			{Hosts: []string{"api.github.com"}, Kind: InjectBearer},
			// Git over HTTPS.
			{Hosts: []string{"github.com"}, Kind: InjectBasicPassword, BasicUser: "x-access-token"},
		},
		OwnedHeaders:      []string{"authorization"},
		PlaceholderFormat: "ghp_sandpit%s",
		Phase:             1,
		available:         true,
	},
	{
		// Gemini CLI. An API key binds generativelanguage.googleapis.com.
		// An OAuth record (a login with a Google account) binds the Code
		// Assist API cloudcode-pa.googleapis.com and oauth2.googleapis.com,
		// which has the token endpoint and the tokeninfo endpoint. Other
		// Google hosts that take the access token are not bound.
		Name:              "google",
		EnvVars:           []string{"GEMINI_API_KEY", "GOOGLE_API_KEY"},
		Hosts:             []string{"generativelanguage.googleapis.com"},
		Inject:            []InjectRule{{Kind: InjectHeader, Header: "x-goog-api-key", QueryParam: "key"}},
		OwnedHeaders:      []string{"x-goog-api-key"},
		PlaceholderFormat: "AIzaSandpit%s",
		OAuth:             "google",
		Phase:             1,
		available:         true,
	},
	{
		Name:              "groq",
		EnvVars:           []string{"GROQ_API_KEY"},
		Hosts:             []string{"api.groq.com"},
		Inject:            []InjectRule{{Kind: InjectBearer}},
		OwnedHeaders:      []string{"authorization"},
		PlaceholderFormat: "gsk_sandpit%s",
		Phase:             1,
		available:         true,
	},
	{
		// Kiro CLI with an API key (KIRO_API_KEY, keys that start with
		// ksk_). The CLI sends the key as a bearer token, with the header
		// "TokenType: API_KEY", which the proxy does not change. The hosts
		// are the endpoints of the CLI in the regions us-east-1 and
		// eu-central-1. The sign-in and telemetry hosts are not bound.
		Name:    "kiro",
		EnvVars: []string{"KIRO_API_KEY"},
		Hosts: []string{
			"q.us-east-1.amazonaws.com", "q.eu-central-1.amazonaws.com",
			"runtime.us-east-1.kiro.dev", "runtime.eu-central-1.kiro.dev",
			"management.us-east-1.kiro.dev", "management.eu-central-1.kiro.dev",
		},
		Inject:            []InjectRule{{Kind: InjectBearer}},
		OwnedHeaders:      []string{"authorization"},
		PlaceholderFormat: "ksk_sandpit%s",
		Phase:             2,
		available:         true,
	},
	{
		Name:              "mistral",
		EnvVars:           []string{"MISTRAL_API_KEY"},
		Hosts:             []string{"api.mistral.ai"},
		Inject:            []InjectRule{{Kind: InjectBearer}},
		OwnedHeaders:      []string{"authorization"},
		PlaceholderFormat: "sk-sandpit-%s",
		Phase:             1,
		available:         true,
	},
	{
		// Codex. An OAuth record (a ChatGPT login) binds chatgpt.com and
		// the token host auth.openai.com, but not api.openai.com.
		Name:              "openai",
		EnvVars:           []string{"OPENAI_API_KEY"},
		Hosts:             []string{"api.openai.com"},
		Inject:            []InjectRule{{Kind: InjectBearer}},
		OwnedHeaders:      []string{"authorization"},
		PlaceholderFormat: "sk-sandpit-%s",
		OAuth:             "openai",
		Phase:             1,
		available:         true,
	},
	{
		Name:              "openrouter",
		EnvVars:           []string{"OPENROUTER_API_KEY"},
		Hosts:             []string{"openrouter.ai"},
		Inject:            []InjectRule{{Kind: InjectBearer}},
		OwnedHeaders:      []string{"authorization"},
		PlaceholderFormat: "sk-or-v1-sandpit%s",
		Phase:             1,
		available:         true,
	},
	{
		Name:              "xai",
		EnvVars:           []string{"XAI_API_KEY"},
		Hosts:             []string{"api.x.ai"},
		Inject:            []InjectRule{{Kind: InjectBearer}},
		OwnedHeaders:      []string{"authorization"},
		PlaceholderFormat: "xai-sandpit%s",
		Phase:             1,
		available:         true,
	},
}

// compiledService is a service with parsed host patterns.
type compiledService struct {
	svc   Service
	hosts []hostPattern
	rules [][]hostPattern // per rule; nil means all hosts of the service
}

var compiled = compileServices(builtin)

func compileServices(list []Service) map[string]*compiledService {
	out := make(map[string]*compiledService, len(list))
	for _, s := range list {
		cs := &compiledService{svc: s}
		for _, h := range s.Hosts {
			p, err := parseHostPattern(h)
			if err != nil {
				panic(fmt.Sprintf("credentials: built-in service %s: %v", s.Name, err))
			}
			cs.hosts = append(cs.hosts, p)
		}
		for _, r := range s.Inject {
			var ps []hostPattern
			for _, h := range r.Hosts {
				p, err := parseHostPattern(h)
				if err != nil {
					panic(fmt.Sprintf("credentials: built-in service %s: %v", s.Name, err))
				}
				ps = append(ps, p)
			}
			cs.rules = append(cs.rules, ps)
		}
		out[s.Name] = cs
	}
	return out
}

// matchHost tells if the service binds host.
func (cs *compiledService) matchHost(host string, port uint16) bool {
	for _, p := range cs.hosts {
		if p.match(host, port) {
			return true
		}
	}
	return false
}

// rule returns the first injection rule that matches host.
func (cs *compiledService) rule(host string, port uint16) (InjectRule, bool) {
	for i, r := range cs.svc.Inject {
		ps := cs.rules[i]
		if len(ps) == 0 {
			return r, true
		}
		for _, p := range ps {
			if p.match(host, port) {
				return r, true
			}
		}
	}
	return InjectRule{}, false
}

func cloneService(s Service) Service {
	s.EnvVars = slices.Clone(s.EnvVars)
	s.Hosts = slices.Clone(s.Hosts)
	s.OwnedHeaders = slices.Clone(s.OwnedHeaders)
	s.Inject = slices.Clone(s.Inject)
	for i := range s.Inject {
		s.Inject[i].Hosts = slices.Clone(s.Inject[i].Hosts)
	}
	s.VarFormats = maps.Clone(s.VarFormats)
	if s.Session != nil {
		x := *s.Session
		x.Tokens = slices.Clone(x.Tokens)
		x.Blocked = slices.Clone(x.Blocked)
		s.Session = &x
	}
	return s
}

func services() []Service {
	out := make([]Service, len(builtin))
	for i, s := range builtin {
		out[i] = cloneService(s)
	}
	return out
}

func lookupService(name string) (Service, bool) {
	cs, ok := compiled[name]
	if !ok {
		return Service{}, false
	}
	return cloneService(cs.svc), true
}

// placeholderAlphabet has 62 characters.
const placeholderAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// placeholderRandomLen is the number of random characters.
const placeholderRandomLen = 32

func randomString(n int) string {
	out := make([]byte, 0, n)
	var buf [64]byte
	for len(out) < n {
		_, _ = rand.Read(buf[:]) // crypto/rand.Read never fails.
		for _, b := range buf {
			// 248 is the largest multiple of 62 that fits in a byte, so
			// that each character has the same chance.
			if b >= 248 {
				continue
			}
			out = append(out, placeholderAlphabet[b%62])
			if len(out) == n {
				break
			}
		}
	}
	return string(out)
}

func newPlaceholder(format string) string {
	r := randomString(placeholderRandomLen)
	if strings.Count(format, "%s") == 1 && strings.Count(format, "%") == 1 {
		return strings.Replace(format, "%s", r, 1)
	}
	if strings.Count(format, "%s") == 1 {
		return fmt.Sprintf(format, r)
	}
	// A format with no %s gets the random part at the end.
	return format + r
}

// validSandboxScope tells if name can be the secret scope of a sandbox.
func validSandboxScope(name string) bool {
	return secrets.ValidName(name) && name != secrets.ScopeGlobal && name != secrets.ScopeSystem
}

func newSandbox(name string, svcs []string) (*Sandbox, error) {
	if !validSandboxScope(name) {
		return nil, fmt.Errorf("invalid sandbox name %q for credentials", name)
	}
	sb := &Sandbox{Name: name, Bindings: []Binding{}}
	seen := make(map[string]bool, len(svcs))
	for _, n := range svcs {
		if seen[n] {
			continue
		}
		seen[n] = true
		cs, ok := compiled[n]
		if !ok {
			return nil, fmt.Errorf("unknown credential service %q", n)
		}
		if !cs.svc.Available() {
			return nil, fmt.Errorf("credential service %s is not available in this version of Sandpit", n)
		}
		sb.Bindings = append(sb.Bindings, newBinding(cs.svc))
	}
	return sb, nil
}

// newBinding makes a binding of svc with new placeholders: one for each
// variable with a format in VarFormats, and the placeholder of the
// binding. The placeholder of the binding is the placeholder of the first
// variable when that variable has its own format.
func newBinding(svc Service) Binding {
	b := Binding{Service: svc.Name}
	for _, v := range svc.EnvVars {
		f, ok := svc.VarFormats[v]
		if !ok {
			continue
		}
		if b.Vars == nil {
			b.Vars = make(map[string]string, len(svc.VarFormats))
		}
		b.Vars[v] = newPlaceholder(f)
	}
	if len(svc.EnvVars) > 0 && b.Vars[svc.EnvVars[0]] != "" {
		b.Placeholder = b.Vars[svc.EnvVars[0]]
	} else {
		b.Placeholder = newPlaceholder(svc.PlaceholderFormat)
	}
	return b
}

func (s *Sandbox) ensureServices(svcs []string) bool {
	if s == nil {
		return false
	}
	have := make(map[string]bool, len(s.Bindings))
	for _, b := range s.Bindings {
		if !b.Custom {
			have[b.Service] = true
		}
	}
	added := false
	for _, n := range svcs {
		cs, ok := compiled[n]
		if !ok || !cs.svc.Available() || have[n] {
			continue
		}
		have[n] = true
		s.Bindings = append(s.Bindings, newBinding(cs.svc))
		added = true
	}
	return added
}

// placeholders returns the placeholders of the binding: Placeholder and
// the values of Vars, with no duplicates and no empty text.
func (b Binding) placeholders() []string {
	var out []string
	if b.Placeholder != "" {
		out = append(out, b.Placeholder)
	}
	for _, k := range slices.Sorted(maps.Keys(b.Vars)) {
		if p := b.Vars[k]; p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// varPlaceholder returns the placeholder of the guest variable name.
func (b Binding) varPlaceholder(name string) string {
	if p := b.Vars[name]; p != "" {
		return p
	}
	return b.Placeholder
}

// lookupSecret reads the secret of a service: the sandbox scope first, then
// the global scope. It trims white space, because a value from a file or
// from "echo" often ends with a new line. A missing or empty value gives
// secrets.ErrNotFound.
func lookupSecret(store secrets.Store, sandbox, service string) ([]byte, error) {
	v, _, err := lookupSecretScope(store, sandbox, service)
	return v, err
}

// lookupSecretScope is lookupSecret, and it also returns the scope of the
// value.
func lookupSecretScope(store secrets.Store, sandbox, service string) ([]byte, string, error) {
	if store == nil {
		return nil, "", secrets.ErrNotFound
	}
	scopes := []string{secrets.ScopeGlobal}
	if validSandboxScope(sandbox) {
		scopes = []string{sandbox, secrets.ScopeGlobal}
	}
	for _, scope := range scopes {
		v, err := store.Get(scope, service)
		if errors.Is(err, secrets.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, "", fmt.Errorf("read the secret of service %s: %w", service, err)
		}
		v = bytes.TrimSpace(v)
		if len(v) == 0 {
			continue
		}
		return v, scope, nil
	}
	return nil, "", secrets.ErrNotFound
}

// activeBindings returns the bindings of available services whose secret
// exists. It never returns a custom secret binding.
func (s *Sandbox) activeBindings(store secrets.Store) []Binding {
	if s == nil {
		return nil
	}
	var out []Binding
	for _, b := range s.Bindings {
		if b.Custom {
			continue
		}
		cs, ok := compiled[b.Service]
		if !ok || !cs.svc.Available() || b.Placeholder == "" {
			continue
		}
		if v, err := lookupSecret(store, s.Name, b.Service); err != nil || !b.takes(cs.svc, v) {
			continue
		}
		out = append(out, b)
	}
	return out
}

func (s *Sandbox) env(store secrets.Store) map[string]string {
	out := make(map[string]string)
	for _, b := range s.activeBindings(store) {
		svc := compiled[b.Service].svc
		if svc.OAuth != "" {
			// An OAuth record gives the agent placeholder tokens in its
			// credential files, never an API key variable.
			if v, err := lookupSecret(store, s.Name, b.Service); err == nil && ValueFormatOf(svc, v) == ValueOAuth {
				continue
			}
		}
		for _, v := range svc.EnvVars {
			out[v] = b.varPlaceholder(v)
		}
	}
	return out
}

func (s *Sandbox) servicesWithSecret(store secrets.Store) []string {
	var out []string
	for _, b := range s.activeBindings(store) {
		out = append(out, b.Service)
	}
	sort.Strings(out)
	return slices.Compact(out)
}
