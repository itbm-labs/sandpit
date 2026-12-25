package credentials

import (
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// Test values of the services of GitHub Copilot CLI and Kiro CLI.
const (
	realCopilot = "github_pat_11REALCOPILOTREALCOPILOT"
	realKiro    = "ksk_REALKIROREALKIROREAL"
)

// agentSandbox returns a sandbox with the bindings of the services in the
// order of svcs, and a store with the secrets of the services in values.
func agentSandbox(t *testing.T, svcs []string, values map[string]string) (*Sandbox, *Injector) {
	t.Helper()
	sb, err := NewSandbox("my-sandbox", svcs)
	if err != nil {
		t.Fatal(err)
	}
	return sb, NewInjector(newTestStore(t, values))
}

// TestAgentServiceHosts checks the hosts that the services of one agent
// bind.
func TestAgentServiceHosts(t *testing.T) {
	tests := []struct {
		service string
		host    string
		want    bool
	}{
		{"copilot", "api.github.com", true},
		{"copilot", "api.individual.githubcopilot.com", true},
		{"copilot", "API.Individual.GitHubCopilot.com.", true},
		{"copilot", "api.individual.githubcopilot.com:443", true},
		{"copilot", "api.business.githubcopilot.com", true},
		{"copilot", "api.githubcopilot.com", true},
		{"copilot", "copilot-proxy.githubusercontent.com", true},
		{"copilot", "githubcopilot.com", false},
		{"copilot", "github.com", false},
		{"copilot", "uploads.github.com", false},
		{"copilot", "raw.githubusercontent.com", false},
		{"copilot", "githubcopilot.com.evil.example", false},
		{"copilot", "collector.github.com", false},
		{"copilot", "copilot-telemetry.githubusercontent.com", false},
		{"kiro", "q.us-east-1.amazonaws.com", true},
		{"kiro", "q.eu-central-1.amazonaws.com", true},
		{"kiro", "runtime.us-east-1.kiro.dev", true},
		{"kiro", "runtime.eu-central-1.kiro.dev:443", true},
		{"kiro", "management.us-east-1.kiro.dev", true},
		{"kiro", "management.eu-central-1.kiro.dev", true},
		{"kiro", "q.us-west-2.amazonaws.com", false},
		{"kiro", "bedrock-runtime.us-east-1.amazonaws.com", false},
		{"kiro", "prod.us-east-1.auth.desktop.kiro.dev", false},
		{"kiro", "telemetry.us-east-1.kiro.dev", false},
		{"kiro", "client-telemetry.us-east-1.amazonaws.com", false},
		{"kiro", "app.kiro.dev", false},
		{"cursor", "api2.cursor.sh", true},
		{"cursor", "api3.cursor.sh", false},
		{"cursor", "agent.api5.cursor.sh", false},
		{"cursor", "cursor.com", false},
		{"factory", "api.factory.ai", true},
		{"factory", "telemetry.factory.ai", false},
		{"factory", "app.factory.ai", false},
	}
	for _, tt := range tests {
		h, port := splitRequestHost(tt.host)
		if got := compiled[tt.service].matchHost(h, port); got != tt.want {
			t.Errorf("%s binds %q: %v, want %v", tt.service, tt.host, got, tt.want)
		}
	}

	sb, inj := agentSandbox(t, []string{"copilot", "kiro"}, map[string]string{"copilot": realCopilot})
	if !inj.Bound(sb, "api.individual.githubcopilot.com") {
		t.Error("Bound(api.individual.githubcopilot.com) = false")
	}
	if inj.Bound(sb, "q.us-east-1.amazonaws.com") {
		t.Error("Bound(q.us-east-1.amazonaws.com) = true with no kiro secret")
	}
}

// TestNoVariableInTwoServices checks that each guest variable belongs to
// one service only. Otherwise the guest gets the placeholder of one
// service for both.
func TestNoVariableInTwoServices(t *testing.T) {
	owner := map[string]string{}
	for _, s := range Services() {
		for _, v := range s.EnvVars {
			if o, ok := owner[v]; ok {
				t.Errorf("variable %s is in the services %s and %s", v, o, s.Name)
			}
			owner[v] = s.Name
		}
	}
	if owner["COPILOT_GITHUB_TOKEN"] != "copilot" || owner["KIRO_API_KEY"] != "kiro" || owner["GH_TOKEN"] != "github" {
		t.Errorf("owners %v", owner)
	}
}

// TestAgentPlaceholders checks the placeholder prefixes of the copilot and
// kiro services, and the guest variables.
func TestAgentPlaceholders(t *testing.T) {
	sb, _ := agentSandbox(t, []string{"github", "copilot", "kiro"}, nil)
	for svc, prefix := range map[string]string{"copilot": "github_pat_sandpit", "kiro": "ksk_sandpit", "github": "ghp_sandpit"} {
		p := placeholder(sb, svc)
		rest, ok := strings.CutPrefix(p, prefix)
		if !ok || len(rest) != placeholderRandomLen {
			t.Errorf("%s: placeholder %q, want the prefix %q and %d characters", svc, p, prefix, placeholderRandomLen)
		}
	}
	// Copilot CLI refuses a classic token, which starts with ghp_.
	if strings.HasPrefix(placeholder(sb, "copilot"), "ghp_") {
		t.Error("the copilot placeholder looks like a classic token")
	}
	// No prefix of a new service starts the prefix of another service, so
	// that a placeholder tells its service.
	prefixes := map[string]string{}
	for _, s := range Services() {
		prefixes[s.Name] = strings.TrimSuffix(s.PlaceholderFormat, "%s")
	}
	for _, n := range []string{"copilot", "kiro", "cursor", "factory"} {
		for o, p := range prefixes {
			if o != n && (strings.HasPrefix(p, prefixes[n]) || strings.HasPrefix(prefixes[n], p)) {
				t.Errorf("the prefixes of %s (%q) and %s (%q) overlap", n, prefixes[n], o, p)
			}
		}
	}

	store := newTestStore(t, map[string]string{"github": realGitHub, "copilot": realCopilot, "kiro": realKiro})
	env := sb.Env(store)
	want := map[string]string{
		"GH_TOKEN":             placeholder(sb, "github"),
		"GITHUB_TOKEN":         placeholder(sb, "github"),
		"COPILOT_GITHUB_TOKEN": placeholder(sb, "copilot"),
		"KIRO_API_KEY":         placeholder(sb, "kiro"),
	}
	if len(env) != len(want) {
		t.Fatalf("Env = %v", env)
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("Env[%s] = %q, want %q", k, env[k], v)
		}
	}
}

// TestAgentServicesInject checks the bearer injection of copilot and kiro
// on their own hosts.
func TestAgentServicesInject(t *testing.T) {
	sb, inj := agentSandbox(t, []string{"copilot", "kiro"}, map[string]string{"copilot": realCopilot, "kiro": realKiro})
	tests := []struct {
		service, host, path string
		real                string
	}{
		{"copilot", "api.individual.githubcopilot.com", "/chat/completions", realCopilot},
		{"copilot", "api.githubcopilot.com", "/mcp/readonly", realCopilot},
		{"copilot", "copilot-proxy.githubusercontent.com", "/v1/engines", realCopilot},
		{"copilot", "api.github.com", "/copilot_internal/user", realCopilot},
		{"kiro", "q.us-east-1.amazonaws.com", "/", realKiro},
		{"kiro", "runtime.eu-central-1.kiro.dev", "/", realKiro},
		{"kiro", "management.us-east-1.kiro.dev", "/", realKiro},
	}
	for _, tt := range tests {
		ph := placeholder(sb, tt.service)
		req := guestRequest(t, "POST", tt.path, [][2]string{
			{"Authorization", "Bearer " + ph},
			{"TokenType", "API_KEY"},
		}, `{"k":"`+ph+`"}`, tt.host+":443")
		prepareOK(t, inj, req, sb, tt.host+":443")
		if got := req.Header.Values("Authorization"); len(got) != 1 || got[0] != "Bearer "+tt.real {
			t.Errorf("%s: Authorization %q", tt.host, got)
		}
		// The proxy does not own the token type header of Kiro CLI.
		if req.Header.Get("TokenType") != "API_KEY" {
			t.Errorf("%s: TokenType %q", tt.host, req.Header.Get("TokenType"))
		}
		// Its own placeholder in the body goes to its own host.
		if got := readBody(t, req); got != `{"k":"`+ph+`"}` {
			t.Errorf("%s: body %q", tt.host, got)
		}
	}
}

// TestCopilotMisuse checks that the copilot placeholder and value are
// blocked on the hosts that only the github service binds, and on other
// hosts.
func TestCopilotMisuse(t *testing.T) {
	sb, inj := agentSandbox(t, []string{"github", "copilot"}, map[string]string{"github": realGitHub, "copilot": realCopilot})
	ph := placeholder(sb, "copilot")
	tests := []struct {
		name  string
		host  string
		hdr   [2]string
		body  string
		where string
		real  bool
	}{
		{"placeholder to github.com", "github.com", [2]string{"Authorization", "Bearer " + ph}, "", "header", false},
		{"git password to github.com", "github.com", [2]string{"Authorization", "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+ph))}, "", "header", false},
		{"value to github.com", "github.com", [2]string{"X-Token", realCopilot}, "", "header", true},
		{"placeholder to uploads.github.com", "uploads.github.com", [2]string{"Authorization", "token " + ph}, "", "header", false},
		{"body to example.com", "example.com", [2]string{"X-A", "1"}, `{"t":"` + ph + `"}`, "body", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := guestRequest(t, "POST", "/x", [][2]string{tt.hdr}, tt.body, tt.host+":443")
			m, err := inj.Prepare(req, sb, tt.host+":443", true)
			if err == nil && m == nil && tt.where == "body" {
				_, err = io.ReadAll(req.Body)
				m, _ = err.(*Misuse)
			}
			if m == nil || m.Service != "copilot" || m.Where != tt.where || m.Real != tt.real {
				t.Fatalf("misuse %+v, err %v", m, err)
			}
			if strings.Contains(m.Error(), ph) || strings.Contains(m.Error(), realCopilot) {
				t.Errorf("misuse error %q has a secret", m.Error())
			}
		})
	}
}

// TestTwoOwners checks the owner selection on api.github.com, which the
// github and copilot services both bind.
func TestTwoOwners(t *testing.T) {
	both := map[string]string{"github": realGitHub, "copilot": realCopilot}
	tests := []struct {
		name    string
		order   []string
		secrets map[string]string
		// hdrs get "@G" and "@P" replaced with the github and copilot
		// placeholders. The test encodes the rest of a value that starts
		// with "Basic " after the replacement.
		hdrs [][2]string
		body string
		// want is the Authorization header after Prepare.
		want string
	}{
		{"copilot placeholder", []string{"github", "copilot"}, both,
			[][2]string{{"Authorization", "Bearer @P"}}, "", "Bearer " + realCopilot},
		{"copilot placeholder as token", []string{"github", "copilot"}, both,
			[][2]string{{"Authorization", "token @P"}}, "", "Bearer " + realCopilot},
		{"github placeholder", []string{"github", "copilot"}, both,
			[][2]string{{"Authorization", "token @G"}}, "", "Bearer " + realGitHub},
		{"github placeholder, copilot first", []string{"copilot", "github"}, both,
			[][2]string{{"Authorization", "Bearer @G"}}, "", "Bearer " + realGitHub},
		{"no placeholder", []string{"github", "copilot"}, both,
			nil, "", "Bearer " + realGitHub},
		{"no placeholder, copilot first", []string{"copilot", "github"}, both,
			nil, "", "Bearer " + realCopilot},
		{"own token of the guest", []string{"github", "copilot"}, both,
			[][2]string{{"Authorization", "Bearer gho_guestown"}}, "", "Bearer " + realGitHub},
		{"copilot placeholder in Basic auth", []string{"github", "copilot"}, both,
			[][2]string{{"Authorization", "Basic x-access-token:@P"}}, "", "Bearer " + realCopilot},
		{"github placeholder in Basic auth", []string{"copilot", "github"}, both,
			[][2]string{{"authorization", "Basic u:@G"}}, "", "Bearer " + realGitHub},
		{"two values, the first binding wins", []string{"github", "copilot"}, both,
			[][2]string{{"Authorization", "Bearer @P"}, {"Authorization", "Bearer @G"}}, "", "Bearer " + realGitHub},
		{"copilot placeholder in a header it does not own", []string{"github", "copilot"}, both,
			[][2]string{{"X-Token", "@P"}}, "", "Bearer " + realGitHub},
		// No fallback: the copilot request never gets the github secret.
		{"copilot placeholder, no copilot secret", []string{"github", "copilot"}, map[string]string{"github": realGitHub},
			[][2]string{{"Authorization", "Bearer @P"}}, "", "Bearer @P"},
		{"no placeholder, no copilot secret", []string{"copilot", "github"}, map[string]string{"github": realGitHub},
			nil, "", "Bearer " + realGitHub},
		{"no placeholder, no github secret", []string{"github", "copilot"}, map[string]string{"copilot": realCopilot},
			nil, "", "Bearer " + realCopilot},
		{"github placeholder, no github secret", []string{"github", "copilot"}, map[string]string{"copilot": realCopilot},
			[][2]string{{"Authorization", "token @G"}}, "", "token @G"},
		{"no secret", []string{"github", "copilot"}, nil,
			[][2]string{{"Authorization", "Bearer @P"}}, "", "Bearer @P"},
		// The placeholder of the other owner can go to the host of both.
		{"other placeholder in the body", []string{"github", "copilot"}, both,
			[][2]string{{"Authorization", "Bearer @G"}}, `{"a":"@P"}`, "Bearer " + realGitHub},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sb, inj := agentSandbox(t, tt.order, tt.secrets)
			expand := strings.NewReplacer("@G", placeholder(sb, "github"), "@P", placeholder(sb, "copilot")).Replace
			var hdrs [][2]string
			for _, h := range tt.hdrs {
				v := expand(h[1])
				if rest, ok := strings.CutPrefix(v, "Basic "); ok {
					v = "Basic " + base64.StdEncoding.EncodeToString([]byte(rest))
				}
				hdrs = append(hdrs, [2]string{h[0], v})
			}
			body := expand(tt.body)
			req := guestRequest(t, "POST", "/copilot_internal/user", hdrs, body, "api.github.com:443")
			prepareOK(t, inj, req, sb, "api.github.com:443")
			if got := req.Header.Values("Authorization"); len(got) != 1 || got[0] != expand(tt.want) {
				t.Errorf("Authorization %q, want %q", got, expand(tt.want))
			}
			if got := readBody(t, req); got != body {
				t.Errorf("body %q, want %q", got, body)
			}
		})
	}
}

// TestTwoOwnersMisuse checks that the owner selection does not change the
// misuse checks: a placeholder of a service that does not own the host is
// still blocked, and plain HTTP has no owner.
func TestTwoOwnersMisuse(t *testing.T) {
	sb, inj := agentSandbox(t, []string{"github", "copilot", "openai"},
		map[string]string{"github": realGitHub, "copilot": realCopilot, "openai": realOpenAI})
	req := guestRequest(t, "POST", "/x", [][2]string{{"Authorization", "Bearer " + placeholder(sb, "copilot")}},
		`{"o":"`+placeholder(sb, "openai")+`"}`, "api.github.com:443")
	if m, err := inj.Prepare(req, sb, "api.github.com:443", true); err != nil || m != nil {
		t.Fatalf("Prepare: misuse %v, err %v", m, err)
	}
	if _, err := io.ReadAll(req.Body); err == nil {
		t.Fatal("the openai placeholder in the body went to api.github.com")
	} else if m, ok := err.(*Misuse); !ok || m.Service != "openai" {
		t.Fatalf("body err %v", err)
	}
	// Plain HTTP: both placeholders are misuse.
	for _, svc := range []string{"github", "copilot"} {
		req := guestRequest(t, "GET", "/x", [][2]string{{"Authorization", "Bearer " + placeholder(sb, svc)}}, "", "api.github.com:80")
		if m, err := inj.Prepare(req, sb, "api.github.com:80", false); err != nil || m == nil || m.Service != svc {
			t.Errorf("plain HTTP with the %s placeholder: misuse %+v, err %v", svc, m, err)
		}
	}
}

// TestTwoOwnersScrub checks that a response from a host with two owners
// loses the values of both.
func TestTwoOwnersScrub(t *testing.T) {
	sb, inj := agentSandbox(t, []string{"github", "copilot"}, map[string]string{"github": realGitHub, "copilot": realCopilot})
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"X-Echo": {realCopilot}},
		Body:       io.NopCloser(strings.NewReader(realGitHub + " " + realCopilot)),
	}
	inj.ScrubResponse(resp, sb)
	got, _ := io.ReadAll(resp.Body)
	if string(got) != placeholder(sb, "github")+" "+placeholder(sb, "copilot") || resp.Header.Get("X-Echo") != placeholder(sb, "copilot") {
		t.Errorf("scrubbed %q, header %q", got, resp.Header.Get("X-Echo"))
	}
	if r := inj.Redact(sb, "a "+realCopilot+" "+placeholder(sb, "github")); r != "a "+Redacted+" "+Redacted {
		t.Errorf("Redact = %q", r)
	}
}

// withQueryTwin adds a service that binds the host of google with the same
// rule, for the test. Google is the only built-in service with a query
// parameter, so the owner selection by the query needs a second one.
func withQueryTwin(t *testing.T) {
	t.Helper()
	svc := Service{
		Name:              "twin",
		EnvVars:           []string{"TWIN_API_KEY"},
		Hosts:             []string{"generativelanguage.googleapis.com"},
		Inject:            []InjectRule{{Kind: InjectHeader, Header: "x-goog-api-key", QueryParam: "key"}},
		OwnedHeaders:      []string{"x-goog-api-key"},
		PlaceholderFormat: "AIzaTwin%s",
		available:         true,
	}
	compiled[svc.Name] = compileServices([]Service{svc})[svc.Name]
	t.Cleanup(func() { delete(compiled, svc.Name) })
}

// TestTwoOwnersQuery checks the owner selection by the query parameter of
// the rule.
func TestTwoOwnersQuery(t *testing.T) {
	withQueryTwin(t)
	const realTwin = "AIzaREALTWINREALTWIN"
	sb, inj := agentSandbox(t, []string{"google", "twin"}, map[string]string{"google": realGoogle, "twin": realTwin})
	const host = "generativelanguage.googleapis.com:443"
	for _, tt := range []struct {
		svc, query, want, wantQuery string
	}{
		{"twin", "alt=sse&key=@T", realTwin, "alt=sse&key=" + realTwin},
		// A value with no placeholder is another key, and goes.
		{"twin", "key=%40T", realGoogle, ""},
		{"google", "key=@G", realGoogle, "key=" + realGoogle},
		{"none", "alt=sse", realGoogle, "alt=sse"},
		// A placeholder in another parameter does not select.
		{"none", "x=@T", realGoogle, "x=@T"},
	} {
		expand := strings.NewReplacer("@T", placeholder(sb, "twin"), "@G", placeholder(sb, "google")).Replace
		req := httptest.NewRequest("POST", "https://"+host+"/v1beta/models/x:generateContent?"+expand(tt.query), nil)
		prepareOK(t, inj, req, sb, host)
		if got := req.Header.Get("X-Goog-Api-Key"); got != tt.want {
			t.Errorf("%s: x-goog-api-key %q, want %q", tt.query, got, tt.want)
		}
		if got := req.URL.RawQuery; got != expand(tt.wantQuery) {
			t.Errorf("%s: query %q, want %q", tt.query, got, expand(tt.wantQuery))
		}
	}
}

// TestTwoOwnersWithCustom checks that a custom secret for a host with two
// owners still replaces its placeholder.
func TestTwoOwnersWithCustom(t *testing.T) {
	store := newTestStore(t, map[string]string{"github": realGitHub, "copilot": realCopilot, "gh-extra": "extra-REALEXTRAVALUE"})
	cs, _ := OpenCustomStore("")
	if _, err := cs.Put(Custom{Scope: "global", Name: "gh-extra", Hosts: []string{"api.github.com"}, Env: []string{"GH_EXTRA"}, Prefix: "extra-"}); err != nil {
		t.Fatal(err)
	}
	sb, err := NewSandbox("my-sandbox", []string{"github", "copilot"})
	if err != nil {
		t.Fatal(err)
	}
	sb.EnsureCustom(cs)
	ph := customPlaceholder(t, sb, "gh-extra")
	inj := NewInjectorWith(store, cs)
	req := guestRequest(t, "POST", "/x", [][2]string{
		{"Authorization", "Bearer " + placeholder(sb, "copilot")},
		{"X-Extra", ph},
	}, "", "api.github.com:443")
	prepareOK(t, inj, req, sb, "api.github.com:443")
	if req.Header.Get("Authorization") != "Bearer "+realCopilot || req.Header.Get("X-Extra") != "extra-REALEXTRAVALUE" {
		t.Errorf("headers %v", req.Header)
	}
}

// TestSelectOwnerKeeps checks that selectOwner keeps all owners when
// only one built-in service owns the host, and that it keeps the custom
// secret owners when it selects.
func TestSelectOwnerKeeps(t *testing.T) {
	store := newTestStore(t, map[string]string{"github": realGitHub, "copilot": realCopilot, "openai": realOpenAI, "c1": "c1-REALVALUE", "c2": "c2-REALVALUE"})
	cs, _ := OpenCustomStore("")
	for name, host := range map[string]string{"c1": "api.openai.com", "c2": "api.github.com"} {
		if _, err := cs.Put(Custom{Scope: "global", Name: name, Hosts: []string{host}, Env: []string{strings.ToUpper(name)}, Prefix: name + "-"}); err != nil {
			t.Fatal(err)
		}
	}
	sb, err := NewSandbox("my-sandbox", []string{"github", "copilot", "openai"})
	if err != nil {
		t.Fatal(err)
	}
	sb.EnsureCustom(cs)
	v, err := NewInjectorWith(store, cs).Load(sb)
	if err != nil {
		t.Fatal(err)
	}
	ownersOf := func(host string) []value {
		var out []value
		for _, x := range v.vals {
			if x.cs.matchHost(host, 443) {
				out = append(out, x)
			}
		}
		return out
	}
	names := func(vs []value) []string {
		var out []string
		for _, x := range vs {
			out = append(out, x.b.Service)
		}
		return out
	}
	req := httptest.NewRequest("GET", "https://api.openai.com/", nil)
	if got := names(selectOwner(req, ownersOf("api.openai.com"), "api.openai.com", 443)); !slices.Equal(got, []string{"openai", "c1"}) {
		t.Errorf("api.openai.com: owners %v", got)
	}
	req = httptest.NewRequest("GET", "https://api.github.com/", nil)
	req.Header.Set("Authorization", "Bearer "+placeholder(sb, "copilot"))
	if got := names(selectOwner(req, ownersOf("api.github.com"), "api.github.com", 443)); !slices.Equal(got, []string{"copilot", "c2"}) {
		t.Errorf("api.github.com: owners %v", got)
	}
}

// TestInjectFactory checks the bearer injection of the factory service.
func TestInjectFactory(t *testing.T) {
	const real = "fk-REALFACTORYREALFACTORY"
	sb, inj := agentSandbox(t, []string{"factory"}, map[string]string{"factory": real})
	r := httptest.NewRequest("POST", "https://api.factory.ai/api/llm/a/v1/messages", strings.NewReader("{}"))
	r.Header.Set("Authorization", "Bearer "+placeholder(sb, "factory"))
	if m, err := inj.Prepare(r, sb, "api.factory.ai", true); m != nil || err != nil {
		t.Fatalf("misuse %v, err %v", m, err)
	}
	if got := r.Header.Values("Authorization"); !slices.Equal(got, []string{"Bearer " + real}) {
		t.Errorf("authorization %q", got)
	}
	// The telemetry host is not bound.
	r = httptest.NewRequest("POST", "https://telemetry.factory.ai/api/ingest", nil)
	r.Header.Set("Authorization", "Bearer "+placeholder(sb, "factory"))
	if m, err := inj.Prepare(r, sb, "telemetry.factory.ai", true); err != nil || m == nil || m.Service != "factory" {
		t.Errorf("telemetry host: misuse %v, err %v", m, err)
	}
}
