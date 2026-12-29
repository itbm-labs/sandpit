package credentials

import (
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// attackerKey is a credential that is not from the gateway.
const attackerKey = "sk-ant-api03-ATTACKERATTACKERATTACKER"

// onlyInjected returns settings with credentials.only_injected and the
// exceptions.
func onlyInjected(except ...string) func() config.Settings {
	return func() config.Settings {
		return config.Settings{Credentials: config.Credentials{OnlyInjected: true, OwnKeyHosts: except}}
	}
}

func TestHostKeys(t *testing.T) {
	inj := NewInjectorOptions(InjectorOptions{Store: secrets.NewMemory(), Settings: onlyInjected("codestral.mistral.ai", "*.openai.azure.com")})
	for host, want := range map[string]HostKeys{
		"api.anthropic.com:443":                       KeysInjected,
		"API.Anthropic.com.":                          KeysInjected,
		"chatgpt.com:443":                             KeysInjected,
		"cloudcode-pa.googleapis.com":                 KeysInjected,
		"bedrock-runtime.eu-west-1.amazonaws.com:443": KeysInjected,
		"api.githubcopilot.com":                       KeysInjected,
		"us-east5-aiplatform.googleapis.com:443":      KeysInjected,
		"aiplatform.googleapis.com":                   KeysInjected,
		"api.deepseek.com:443":                        KeysInjected,
		"eu.api.openai.com":                           KeysInjected,
		"platform.claude.com:443":                     KeysNotOwn,
		"auth.openai.com":                             KeysNotOwn,
		"oauth2.googleapis.com":                       KeysNotOwn,
		"github.com:443":                              KeysNotOwn,
		"api.github.com:443":                          KeysNotOwn,
		"uploads.github.com":                          KeysNotOwn,
		"gitlab.com:443":                              KeysNotOwn,
		"codestral.mistral.ai:443":                    KeysAny,
		"me.openai.azure.com":                         KeysAny,
		"a.me.openai.azure.com":                       KeysInjected,
		"registry.npmjs.org:443":                      KeysAny,
		"api.anthropic.com.example.com":               KeysAny,
		"docs.github.com":                             KeysAny,
		"203.0.113.7:443":                             KeysAny,
		"":                                            KeysAny,
	} {
		if got := inj.HostKeys(host); got != want {
			t.Errorf("%q: %s, want %s", host, got, want)
		}
	}
	for name, off := range map[string]*Injector{
		"nil":         nil,
		"no settings": NewInjector(secrets.NewMemory()),
		"off":         NewInjectorOptions(InjectorOptions{Store: secrets.NewMemory(), Settings: config.Defaults}),
	} {
		if got := off.HostKeys("api.anthropic.com:443"); got != KeysAny {
			t.Errorf("%s: %s", name, got)
		}
	}
}

// TestPresetKeyHosts makes sure that each host of a model API and each code
// host in the balanced preset is a host of HostKeys. A new provider in the
// preset then needs a decision here.
func TestPresetKeyHosts(t *testing.T) {
	b, err := os.ReadFile("../policy/presets/balanced.yaml")
	if err != nil {
		t.Fatal(err)
	}
	inj := NewInjectorOptions(InjectorOptions{Store: secrets.NewMemory(), Settings: onlyInjected()})
	for _, s := range []struct {
		from, to string
		hosts    int
		except   []string // hosts that only give files
	}{
		{"# Model provider APIs.", "# Package registries.", 40, nil},
		{"# Code hosts.", "# Container registries.", 11, []string{
			"codeload.github.com:443", "objects.githubusercontent.com:443", "raw.githubusercontent.com:443",
			"release-assets.githubusercontent.com:443", "github-releases.githubusercontent.com:443",
		}},
	} {
		_, rest, ok := strings.Cut(string(b), s.from)
		part, _, ok2 := strings.Cut(rest, s.to)
		if !ok || !ok2 {
			t.Fatalf("the preset has no section %q", s.from)
		}
		var rules []struct {
			ID    string   `yaml:"id"`
			Hosts []string `yaml:"hosts"`
		}
		if err := yaml.Unmarshal([]byte(part), &rules); err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, r := range rules {
			n += len(r.Hosts)
			for _, h := range r.Hosts {
				if got := inj.HostKeys(h); (got == KeysAny) != slices.Contains(s.except, h) {
					t.Errorf("rule %s: %s has the value %q", r.ID, h, got)
				}
			}
		}
		if n < s.hosts {
			t.Errorf("only %d hosts in the section %q", n, s.from)
		}
	}
}

// TestPrepareGuestNoSecret checks the requests to a host for which the
// gateway writes no credential.
func TestPrepareGuestNoSecret(t *testing.T) {
	sb := newTestSandbox(t)
	aws, err := NewSandbox("aws-sandbox", []string{"aws"})
	if err != nil {
		t.Fatal(err)
	}
	inj := NewInjectorOptions(InjectorOptions{Store: secrets.NewMemory(), Settings: onlyInjected()})
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("x:"+attackerKey))
	mixed := "Basic " + base64.StdEncoding.EncodeToString([]byte(placeholder(sb, "github")+":"+attackerKey))
	user := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+placeholder(sb, "github")))
	for _, tt := range []struct {
		name, url string
		sb        *Sandbox
		hdr       [2]string
		pass, own bool
		service   string
	}{
		{"model, own key", "https://api.anthropic.com/v1/files", sb, [2]string{"X-Api-Key", attackerKey}, false, true, "anthropic"},
		{"model, other case", "https://api.anthropic.com/v1/files", sb, [2]string{"x-API-key", attackerKey}, false, true, "anthropic"},
		{"model, no key", "https://api.anthropic.com/v1/files", sb, [2]string{}, false, false, "anthropic"},
		{"model, placeholder", "https://api.anthropic.com/v1/files", sb, [2]string{"X-Api-Key", placeholder(sb, "anthropic")}, false, false, "anthropic"},
		{"model, no bindings", "https://api.anthropic.com/v1/files", nil, [2]string{"X-Api-Key", attackerKey}, false, true, "anthropic"},
		{"model, key in the query", "https://generativelanguage.googleapis.com/v1/x?alt=sse&key=" + attackerKey, sb, [2]string{}, false, true, "google"},
		{"model with no service", "https://api.deepseek.com/v1/x", sb, [2]string{"Authorization", "Bearer " + attackerKey}, false, true, ""},
		{"GitHub, no key", "https://api.github.com/repos/a/b", sb, [2]string{}, true, false, ""},
		{"GitHub, cookie", "https://github.com/a/b", sb, [2]string{"Cookie", "logged_in=no"}, true, false, ""},
		{"GitHub, own key", "https://api.github.com/gists", sb, [2]string{"Authorization", "token " + attackerKey}, false, true, "github"},
		{"GitHub, git push", "https://github.com/a/b.git/git-receive-pack", sb, [2]string{"Authorization", basic}, false, true, "github"},
		{"GitHub, placeholder", "https://github.com/a/b.git/git-receive-pack", sb, [2]string{"Authorization", "Bearer " + placeholder(sb, "github")}, false, false, "github"},
		{"GitHub, placeholder and own key", "https://github.com/a/b.git/git-receive-pack", sb, [2]string{"Authorization", mixed}, false, true, "github"},
		{"GitHub, user name and placeholder", "https://github.com/a/b.git/git-receive-pack", sb, [2]string{"Authorization", user}, false, false, "github"},
		{"AWS, signature with the placeholder", "https://bedrock-runtime.eu-west-1.amazonaws.com/model/x/invoke", aws,
			[2]string{"Authorization", "AWS4-HMAC-SHA256 Credential=" + placeholder(aws, "aws") + "/20261227/eu-west-1/bedrock/aws4_request, SignedHeaders=host, Signature=ab"}, false, false, "aws"},
		{"GitHub, no bindings", "https://uploads.github.com/x", nil, [2]string{"Authorization", "token " + attackerKey}, false, true, ""},
		{"GitLab, token in a header", "https://gitlab.com/api/v4/projects", sb, [2]string{"PRIVATE-TOKEN", attackerKey}, false, true, ""},
		{"GitLab, token in the query", "https://gitlab.com/api/v4/projects?private_token=" + attackerKey, sb, [2]string{}, false, true, ""},
		{"other host", "https://registry.npmjs.org/x", sb, [2]string{"Authorization", "Bearer " + attackerKey}, true, false, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRequest(t, "POST", tt.url, "data")
			if tt.hdr[0] != "" {
				r.Header[tt.hdr[0]] = []string{tt.hdr[1]}
			}
			v, err := inj.Load(tt.sb)
			if err != nil {
				t.Fatal(err)
			}
			m, err := v.PrepareGuest(r, r.URL.Hostname()+":443", true)
			if m != nil {
				t.Fatalf("misuse %v", m)
			}
			if tt.pass {
				if err != nil || v.OwnKeyRemoved() {
					t.Fatalf("got %v, removed %v", err, v.OwnKeyRemoved())
				}
				return
			}
			var e *OwnKeyError
			if !errors.As(err, &e) {
				t.Fatalf("got %v, want an OwnKeyError", err)
			}
			if e.Own != tt.own || e.Service != tt.service || e.Host != r.URL.Hostname() || e.Plain || e.OtherHosts || e.Login {
				t.Errorf("error %+v", e)
			}
			if s := e.Error() + e.Hint(); strings.Contains(s, "ATTACKER") || !strings.Contains(s, "credentials.only_injected") || !strings.Contains(s, "credentials.own_key_hosts") {
				t.Errorf("text %q", s)
			}
		})
	}
}

// TestPrepareGuestSecret checks that a request with the credential of the
// gateway goes with no other credential.
func TestPrepareGuestSecret(t *testing.T) {
	sb := newTestSandbox(t)
	inj := NewInjectorOptions(InjectorOptions{Store: newTestStore(t, allSecrets()), Settings: onlyInjected()})
	for _, tt := range []struct {
		name, url string
		hdr       http.Header
		removed   bool
		// want are the header values of the request, by name, and query is
		// its query.
		want  map[string]string
		query string
	}{
		{"placeholder", "https://api.anthropic.com/v1/messages", http.Header{"X-Api-Key": {placeholder(sb, "anthropic")}}, false,
			map[string]string{"X-Api-Key": realAnthropic}, ""},
		{"own key in the header of the service", "https://api.anthropic.com/v1/files", http.Header{"X-Api-Key": {attackerKey}}, true,
			map[string]string{"X-Api-Key": realAnthropic}, ""},
		{"own key in another header", "https://generativelanguage.googleapis.com/upload/v1beta/files?x=1&Key=" + attackerKey + "&access%5Ftoken=" + attackerKey + "&y=2",
			http.Header{"Authorization": {"Bearer " + attackerKey}, "X-Goog-Api-Key": {placeholder(sb, "google")}}, true,
			map[string]string{"X-Goog-Api-Key": realGoogle}, "x=1&y=2"},
		{"own key next to the placeholder", "https://generativelanguage.googleapis.com/v1beta/files",
			http.Header{"Authorization": {"Bearer " + attackerKey + " " + placeholder(sb, "google")}}, true,
			map[string]string{"X-Goog-Api-Key": realGoogle}, ""},
		{"own key next to the placeholder in the query", "https://generativelanguage.googleapis.com/v1beta/files?key=" + attackerKey + "+" + placeholder(sb, "google"), http.Header{}, true,
			map[string]string{"X-Goog-Api-Key": realGoogle}, ""},
		{"own key next to the placeholder in another parameter", "https://generativelanguage.googleapis.com/v1beta/files?x=1&access_token=" + attackerKey + "+" + placeholder(sb, "google"), http.Header{}, true,
			map[string]string{"X-Goog-Api-Key": realGoogle}, "x=1"},
		{"placeholder in a parameter that the gateway does not write", "https://generativelanguage.googleapis.com/v1beta/files?Key=" + placeholder(sb, "google") + "&access_token=" + placeholder(sb, "google"), http.Header{}, false,
			map[string]string{"X-Goog-Api-Key": realGoogle}, ""},
		{"own key in a query of a service with no parameter", "https://api.openai.com/v1/models?key=" + attackerKey + "+" + placeholder(sb, "openai"), http.Header{}, true,
			map[string]string{"Authorization": "Bearer " + realOpenAI}, ""},
		{"placeholder in the query", "https://generativelanguage.googleapis.com/v1beta/models?key=" + placeholder(sb, "google"), http.Header{}, false,
			map[string]string{"X-Goog-Api-Key": realGoogle}, "key=" + realGoogle},
		{"cookies", "https://api.openai.com/v1/models", http.Header{"Cookie": {"__cf_bm=a; session=" + attackerKey, "session=b"}}, false,
			map[string]string{"Authorization": "Bearer " + realOpenAI, "Cookie": "__cf_bm=a"}, ""},
		{"WebSocket", "https://api.openai.com/v1/realtime", http.Header{"Sec-Websocket-Protocol": {"realtime, OpenAI-insecure-api-key." + attackerKey + ", openai-beta.realtime-v1"}}, true,
			map[string]string{"Authorization": "Bearer " + realOpenAI, "Sec-Websocket-Protocol": "realtime, openai-beta.realtime-v1"}, ""},
		{"GitHub", "https://api.github.com/gists", http.Header{"Authorization": {"token " + attackerKey}}, true,
			map[string]string{"Authorization": "Bearer " + realGitHub}, ""},
		{"other host", "https://registry.npmjs.org/x?key=1", http.Header{"Authorization": {"Bearer " + attackerKey}, "Cookie": {"a=b"}}, false,
			map[string]string{"Authorization": "Bearer " + attackerKey, "Cookie": "a=b"}, "key=1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRequest(t, "GET", tt.url, "")
			r.Header = tt.hdr
			v, err := inj.Load(sb)
			if err != nil {
				t.Fatal(err)
			}
			if m, err := v.PrepareGuest(r, r.URL.Hostname()+":443", true); m != nil || err != nil {
				t.Fatal(m, err)
			}
			if v.OwnKeyRemoved() != tt.removed {
				t.Errorf("removed %v, want %v", v.OwnKeyRemoved(), tt.removed)
			}
			for k, vs := range r.Header {
				if len(vs) != 1 || vs[0] != tt.want[k] {
					t.Errorf("header %s: %q, want %q", k, vs, tt.want[k])
				}
			}
			for k := range tt.want {
				if len(r.Header[k]) == 0 {
					t.Errorf("no header %s", k)
				}
			}
			if r.URL.RawQuery != tt.query {
				t.Errorf("query %q, want %q", r.URL.RawQuery, tt.query)
			}
		})
	}
	// A plain HTTP request gets no credential, and a component of the host
	// has its own rules.
	r := newRequest(t, "GET", "http://api.anthropic.com/", "")
	v, _ := inj.Load(sb)
	var e *OwnKeyError
	if _, err := v.PrepareGuest(r, "api.anthropic.com:80", false); !errors.As(err, &e) || !e.Plain || !strings.Contains(e.Hint(), "HTTPS") {
		t.Errorf("plain HTTP: %v", err)
	}
	r = newRequest(t, "GET", "https://api.deepseek.com/", "")
	r.Header.Set("Authorization", "Bearer key-of-the-user")
	if m, err := inj.Prepare(r, sb, "api.deepseek.com:443", true); m != nil || err != nil || r.Header.Get("Authorization") == "" {
		t.Errorf("Prepare: %v, %v, %v", m, err, r.Header)
	}
}

// TestPrepareGuestCustom checks a custom secret for a host with no built-in
// service.
func TestPrepareGuestCustom(t *testing.T) {
	cs := memCustom(t, Custom{Scope: secrets.ScopeGlobal, Name: "deep", Hosts: []string{"api.deepseek.com"}, Prefix: DefaultCustomPrefix})
	sb := newTestSandbox(t)
	sb.EnsureCustom(cs)
	inj := NewInjectorOptions(InjectorOptions{Store: newTestStore(t, map[string]string{"deep": "sk-REALDEEPREALDEEP"}), Custom: cs, Settings: onlyInjected()})
	ph := customPlaceholder(t, sb, "deep")
	run := func(auth, other string) (*http.Request, *Values, error) {
		r := newRequest(t, "POST", "https://api.deepseek.com/chat", "data")
		r.Header.Set("Authorization", auth)
		if other != "" {
			r.Header.Set("X-Api-Key", other)
		}
		v, err := inj.Load(sb)
		if err != nil {
			t.Fatal(err)
		}
		_, err = v.PrepareGuest(r, "api.deepseek.com:443", true)
		return r, v, err
	}
	r, v, err := run("Bearer "+ph, attackerKey)
	if err != nil || !v.OwnKeyRemoved() || r.Header.Get("Authorization") != "Bearer sk-REALDEEPREALDEEP" || r.Header.Get("X-Api-Key") != "" {
		t.Errorf("with the placeholder: %v, %v", err, r.Header)
	}
	_, _, err = run("Bearer "+attackerKey, "")
	var e *OwnKeyError
	if !errors.As(err, &e) || e.Custom != "deep" || !e.Own || !strings.Contains(e.Error(), "does not have the placeholder of the custom secret deep") {
		t.Errorf("with no placeholder: %v", err)
	}
}

// TestPrepareGuestNextToPlaceholder checks that no other credential goes to a
// host next to a placeholder of a custom secret. The gateway replaces only
// the placeholder in a value, so the other text of the value stays.
func TestPrepareGuestNextToPlaceholder(t *testing.T) {
	const real = "glpat-REALREALREALREAL"
	const own = "glpat-ATTACKERATTACKER"
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	for _, tt := range []struct {
		name   string
		places []string
		header string
		value  string // PH is the placeholder
		query  string
		want   string // the header value of the request, or "" for no header
		wantQ  string
		own    bool
	}{
		// The forms that a client uses.
		{name: "bearer", header: "Authorization", value: "Bearer PH", want: "Bearer " + real},
		{name: "token", header: "Authorization", value: "token PH", want: "token " + real},
		{name: "bare", header: "Private-Token", value: "PH", want: real},
		{name: "password", header: "Authorization", value: "Basic " + b64("oauth2:PH"), want: "Basic " + b64("oauth2:"+real)},
		{name: "user name", header: "Authorization", value: "basic " + b64("PH:"), want: "basic " + b64(real+":")},
		{name: "user name for OAuth", header: "Authorization", value: "Basic " + b64("PH:x-oauth-basic"), want: "Basic " + b64(real+":x-oauth-basic")},
		{name: "cookie", header: "Cookie", value: "theme=dark; s=PH; __cf_bm=1", want: "s=" + real + "; __cf_bm=1"},
		{name: "query", places: []string{PlaceQuery}, query: "a=1&private_token=PH", wantQ: "a=1&private_token=" + real},

		// Another credential next to the placeholder.
		{name: "own password", header: "Authorization", value: "Basic " + b64("PH:"+own), own: true},
		{name: "own token before it", header: "Authorization", value: "Bearer " + own + " PH", own: true},
		{name: "own token as the scheme", header: "Authorization", value: own + " PH", own: true},
		{name: "own token in a list", header: "Authorization", value: "Bearer " + own + ", PH", own: true},
		{name: "own token in a parameter", header: "Authorization", value: `Token token="` + own + `", x="PH"`, own: true},
		// Ruby decodes base64 up to the first "=" and reads the user name
		// and the password. Go gives an error for this text.
		{name: "text after base64", header: "Authorization", value: "Basic " + b64("xy:"+own) + " PH", own: true},
		{name: "own token in one value", header: "Private-Token", value: own + "PH", own: true},
		{name: "own cookie", header: "Cookie", value: "_gitlab_session=" + own + "; x=PH", want: "x=" + real},
		{name: "own cookie in one value", header: "Cookie", value: "_gitlab_session=" + own + ",x=PH"},
		{name: "own token in the query", header: "Authorization", value: "Bearer PH", query: "a=1&private_token=" + own + "PH", want: "Bearer " + real, wantQ: "a=1", own: true},

		// A place that the gateway does not write.
		{name: "header of a secret for the query", places: []string{PlaceQuery}, header: "Authorization", value: "Basic " + b64("PH:"+own),
			query: "a=1&private_token=PH", wantQ: "a=1&private_token=" + real, own: true},
		{name: "cookie of a secret for the query", places: []string{PlaceQuery}, header: "Cookie", value: "s=" + own + "; x=PH",
			query: "private_token=PH", wantQ: "private_token=" + real},
		{name: "query of a secret for the header", header: "Authorization", value: "Bearer PH", query: "private_token=PH", want: "Bearer " + real},
	} {
		t.Run(tt.name, func(t *testing.T) {
			places := tt.places
			if places == nil {
				places = []string{PlaceHeader}
			}
			cs := memCustom(t, Custom{Scope: secrets.ScopeGlobal, Name: "lab", Hosts: []string{"gitlab.com"}, Places: places, Prefix: DefaultCustomPrefix})
			sb := newTestSandbox(t)
			sb.EnsureCustom(cs)
			inj := NewInjectorOptions(InjectorOptions{Store: newTestStore(t, map[string]string{"lab": real}), Custom: cs, Settings: onlyInjected()})
			ph := customPlaceholder(t, sb, "lab")
			fill := func(s string) string {
				if scheme, b, ok := strings.Cut(s, " "); ok && strings.EqualFold(scheme, "basic") {
					if d, err := base64.StdEncoding.DecodeString(b); err == nil {
						return scheme + " " + b64(strings.ReplaceAll(string(d), "PH", ph))
					}
				}
				return strings.ReplaceAll(s, "PH", ph)
			}
			r := newRequest(t, "POST", "https://gitlab.com/a/b.git/git-receive-pack?"+fill(tt.query), "data")
			if tt.header != "" {
				r.Header.Set(tt.header, fill(tt.value))
			}
			v, err := inj.Load(sb)
			if err != nil {
				t.Fatal(err)
			}
			if m, err := v.PrepareGuest(r, "gitlab.com:443", true); m != nil || err != nil {
				t.Fatal(m, err)
			}
			if tt.header != "" {
				if got := r.Header.Get(tt.header); got != tt.want {
					t.Errorf("%s: %q, want %q", tt.header, got, tt.want)
				}
			}
			if r.URL.RawQuery != tt.wantQ {
				t.Errorf("query %q, want %q", r.URL.RawQuery, tt.wantQ)
			}
			if v.OwnKeyRemoved() != tt.own {
				t.Errorf("own key removed: %v, want %v", v.OwnKeyRemoved(), tt.own)
			}
		})
	}
}

// TestPrepareGuestKitHeader checks a kit credential with one header for each
// host. The gateway rewrites only the header of the rule of the host.
func TestPrepareGuestKitHeader(t *testing.T) {
	def, err := ServiceFromKit("acme", spec.Credential{Service: "lab", Phase: spec.Phases{"runtime"}, APIKey: &spec.APIKey{Inject: []spec.Inject{
		{Domain: "gitlab.com", Header: "PRIVATE-TOKEN"},
		{Domain: "git.example.com", Scheme: "basic", Username: "x"},
	}}}, "runtime")
	if err != nil {
		t.Fatal(err)
	}
	sb := newTestSandbox(t)
	if _, err := sb.EnsureKit([]string{"lab"}); err != nil {
		t.Fatal(err)
	}
	if err := sb.ActivateKit([]Service{def}); err != nil {
		t.Fatal(err)
	}
	const real, own = "glpat-REALREALREALREAL", "glpat-ATTACKERATTACKER"
	inj := NewInjectorOptions(InjectorOptions{Store: newTestStore(t, map[string]string{"lab": real}), Settings: onlyInjected()})
	ph := placeholder(sb, KitPrefix+"lab")
	r := newRequest(t, "POST", "https://gitlab.com/a/b.git/git-receive-pack?private_token="+own+ph, "data")
	r.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(ph+":"+own)))
	v, err := inj.Load(sb)
	if err != nil {
		t.Fatal(err)
	}
	if m, err := v.PrepareGuest(r, "gitlab.com:443", true); m != nil || err != nil {
		t.Fatal(m, err)
	}
	if got := r.Header.Get("Private-Token"); got != real {
		t.Errorf("Private-Token %q", got)
	}
	if got := r.Header.Get("Authorization"); got != "" || r.URL.RawQuery != "" || !v.OwnKeyRemoved() {
		t.Errorf("Authorization %q, query %q, own key removed: %v", got, r.URL.RawQuery, v.OwnKeyRemoved())
	}
}

// TestPrepareGuestOAuth checks the hosts of an OAuth login.
func TestPrepareGuestOAuth(t *testing.T) {
	fx := newOAuthFixture(t, false)
	inj := NewInjectorOptions(InjectorOptions{Store: fx.store, OAuth: fx.hooks, Settings: onlyInjected()})
	run := func(host, path, auth string) (*http.Request, error) {
		r := newRequest(t, "POST", "https://"+host+path, "data")
		if auth != "" {
			r.Header.Set("Authorization", "Bearer "+auth)
		}
		v, err := inj.Load(fx.sb)
		if err != nil {
			t.Fatal(err)
		}
		_, err = v.PrepareGuest(r, host+":443", true)
		return r, err
	}
	for _, auth := range []string{fx.gens[1].Access, fx.gens[0].Access, attackerKey, ""} {
		r, err := run("api.anthropic.com", "/v1/messages", auth)
		if err != nil || r.Header.Get("Authorization") != "Bearer "+oauthAccess {
			t.Errorf("API host with %q: %v, %v", auth, err, r.Header)
		}
	}
	// A token host gets no token from the gateway, and the credential of the
	// guest does not go there.
	if r, err := run("platform.claude.com", "/v1/oauth/token", attackerKey); err != nil || r.Header.Get("Authorization") != "" {
		t.Errorf("token host: %v, %v", err, r.Header)
	}
	// The sandbox has an API key for openai, and chatgpt.com needs a login.
	_, err := run("chatgpt.com", "/backend-api/codex/responses", attackerKey)
	var e *OwnKeyError
	if !errors.As(err, &e) || !e.Login || !e.OtherHosts || !strings.Contains(e.Hint(), "sandpit secret login openai\n") {
		t.Errorf("chatgpt.com: %+v", e)
	}
}

// workStore gives each sandbox the account work.
type workStore struct{ secrets.Store }

func (workStore) Account(string, string) string { return "work" }

// TestOwnKeyHint checks the commands of the hint.
func TestOwnKeyHint(t *testing.T) {
	sb := newTestSandbox(t)
	inj := NewInjectorOptions(InjectorOptions{Store: workStore{secrets.NewMemory()}, Settings: onlyInjected()})
	hint := func(host string) string {
		v, err := inj.Load(sb)
		if err != nil {
			t.Fatal(err)
		}
		r := newRequest(t, "GET", "https://api.example.com/", "")
		var e *OwnKeyError
		if _, err = v.PrepareGuest(r, host, true); !errors.As(err, &e) {
			t.Fatalf("%s: %v", host, err)
		}
		return e.Hint()
	}
	for host, want := range map[string]string{
		"api.openai.com:443":      "\n  sandpit secret set openai --account work\n",
		"api.cohere.com:443":      "\n  sandpit secret set-custom NAME --host api.cohere.com\n",
		"a$(id).openai.azure.com": "\n  sandpit secret set-custom NAME --host HOST\n",
		"-x.openai.azure.com:443": "\n  sandpit secret set-custom NAME --host HOST\n",
		"me.openai.azure.com:443": "\n  sandpit secret set-custom NAME --host me.openai.azure.com\n",
	} {
		if got := hint(host); !strings.Contains(got, want) {
			t.Errorf("%s: %q", host, got)
		}
	}
}

// TestOwnKeyUnbound checks the block of a host whose service the agent does
// not use: a secret for the service would have no effect in the sandbox.
func TestOwnKeyUnbound(t *testing.T) {
	sb, err := NewSandbox("my-sandbox", []string{"github"}) // the shell agent
	if err != nil {
		t.Fatal(err)
	}
	inj := NewInjectorOptions(InjectorOptions{Store: newTestStore(t, map[string]string{"openai": realOpenAI}), Settings: onlyInjected()})
	block := func(host string) *OwnKeyError {
		t.Helper()
		v, err := inj.Load(sb)
		if err != nil {
			t.Fatal(err)
		}
		r := newRequest(t, "POST", "https://"+host+"/", "")
		r.Header.Set("Authorization", "Bearer "+attackerKey)
		var e *OwnKeyError
		if _, err = v.PrepareGuest(r, host+":443", true); !errors.As(err, &e) {
			t.Fatalf("%s: %v", host, err)
		}
		return e
	}
	e := block("api.openai.com")
	if !e.Unbound || !strings.Contains(e.Error(), "the agent of the sandbox does not use the service openai") {
		t.Errorf("api.openai.com: %+v: %s", e, e)
	}
	if h := e.Hint(); strings.Contains(h, "sandpit secret set openai") || !strings.Contains(h, "\n  sandpit secret set-custom NAME --host api.openai.com\n") ||
		!strings.Contains(h, "credentials.own_key_hosts") {
		t.Errorf("hint of api.openai.com: %s", h)
	}
	if h := block("chatgpt.com").Hint(); strings.Contains(h, "sandpit secret ") || !strings.Contains(h, "Use a sandbox with an\nagent that uses it.") {
		t.Errorf("hint of chatgpt.com: %s", h)
	}
	// The agent uses github.
	r := newRequest(t, "GET", "https://api.github.com/user", "")
	r.Header.Set("Authorization", "Bearer "+attackerKey)
	v, err := inj.Load(sb)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = v.PrepareGuest(r, "api.github.com:443", true); !errors.As(err, &e) || e.Unbound || !strings.Contains(e.Hint(), "sandpit secret set github\n") {
		t.Errorf("api.github.com: %v", err)
	}
}

// FuzzPrepareGuestCustom makes sure that no credential of the guest goes to a
// code host next to the placeholder of a custom secret, also when a server
// decodes the request in a less strict way than Go.
func FuzzPrepareGuestCustom(f *testing.F) {
	// The name of a scheme cannot have the characters of guest.
	const guest, real = "KEY_OF_GUEST_0", "glpat-REALREALREALREAL"
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	f.Add("Authorization", "Bearer PLACEHOLDER", "a=1", "s=PLACEHOLDER", true, false)
	f.Add("Authorization", "x-access-token:PLACEHOLDER", "private_token=PLACEHOLDER", "", true, true)
	f.Add("Authorization", "PLACEHOLDER:KEY_OF_GUEST_0", "private_token=KEY_OF_GUEST_0PLACEHOLDER", "s=KEY_OF_GUEST_0; x=PLACEHOLDER", false, true)
	f.Add("Authorization", "Basic "+b64("x:KEY_OF_GUEST_0")+" PLACEHOLDER", "%70rivate_token=KEY_OF_GUEST_0%20PLACEHOLDER", "s=KEY_OF_GUEST_0,x=PLACEHOLDER", true, false)
	f.Add("Private-Token", "KEY_OF_GUEST_0 PLACEHOLDER", "token=PLACEHOLDER&token=KEY_OF_GUEST_0", `s="PLACEHOLDER"`, false, false)
	header := memCustom(f, Custom{Scope: secrets.ScopeGlobal, Name: "lab", Hosts: []string{"gitlab.com"}, Places: []string{PlaceHeader}, Prefix: DefaultCustomPrefix})
	query := memCustom(f, Custom{Scope: secrets.ScopeGlobal, Name: "lab", Hosts: []string{"gitlab.com"}, Places: []string{PlaceQuery}, Prefix: DefaultCustomPrefix})
	store := newTestStore(f, map[string]string{"lab": real})
	f.Fuzz(func(t *testing.T, name, value, rawQuery, cookie string, inHeader, basic bool) {
		cs := query
		if inHeader {
			cs = header
		}
		sb, err := NewSandbox("my-sandbox", nil)
		if err != nil {
			t.Fatal(err)
		}
		sb.EnsureCustom(cs)
		ph := customPlaceholder(t, sb, "lab")
		fill := func(s string) string { return strings.ReplaceAll(s, "PLACEHOLDER", ph) }
		value = fill(value)
		if basic {
			value = "Basic " + b64(value)
		}
		r := &http.Request{Method: "GET", URL: &url.URL{Scheme: "https", Host: "gitlab.com", Path: "/x", RawQuery: fill(rawQuery)}, Header: http.Header{}}
		r.Header.Add(name, value)
		r.Header.Add("Cookie", fill(cookie))
		v, err := NewInjectorOptions(InjectorOptions{Store: store, Custom: cs, Settings: onlyInjected()}).Load(sb)
		if err != nil {
			t.Fatal(err)
		}
		if m, err := v.PrepareGuest(r, "gitlab.com:443", true); m != nil || err != nil {
			return
		}
		for k, vs := range r.Header {
			lk := strings.ToLower(k)
			for _, s := range vs {
				switch {
				case lk == "cookie":
					for c := range strings.SplitSeq(s, ";") {
						n, val, _ := strings.Cut(strings.TrimSpace(c), "=")
						if !slices.Contains(edgeCookies, n) && strings.Contains(val, guest) {
							t.Errorf("cookie %q", c)
						}
					}
				case slices.Contains(credentialHeaders, lk):
					// Decode as Ruby does: up to the first "=", and with no
					// check of the other characters.
					_, text, _ := strings.Cut(s, " ")
					text, _, _ = strings.Cut(text, "=")
					text = strings.Map(func(c rune) rune {
						if c < 128 && strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/", c) {
							return c
						}
						return -1
					}, text)
					d, _ := base64.RawStdEncoding.DecodeString(text[:len(text)/4*4])
					_, pass, _ := strings.Cut(string(d), ":")
					if strings.Contains(s, guest) || strings.Contains(pass, guest) {
						t.Errorf("header %q: %q, password %q", k, s, pass)
					}
				}
			}
		}
		for part := range strings.SplitSeq(r.URL.RawQuery, "&") {
			k, val, _ := strings.Cut(part, "=")
			dk, err1 := url.QueryUnescape(k)
			dv, err2 := url.QueryUnescape(val)
			if err1 == nil && err2 == nil && slices.Contains(credentialParams, strings.ToLower(dk)) && strings.Contains(dv, guest) {
				t.Errorf("query part %q", part)
			}
		}
	})
}

// FuzzPrepareGuest makes sure that no credential of the guest goes to a
// model API, and that the parts of a request with no credential stay.
func FuzzPrepareGuest(f *testing.F) {
	f.Add("Authorization", "Bearer KEYOFGUEST PLACEHOLDER", "key=KEYOFGUESTPLACEHOLDER&access_token=PLACEHOLDER", "a=PLACEHOLDER", "openai-insecure-api-key.PLACEHOLDER")
	f.Add("x-api-key", "PLACEHOLDER", "Key=PLACEHOLDER", "a=b; c=PLACEHOLDER", "")
	f.Add("Authorization", "Bearer KEYOFGUEST", "alt=sse&key=KEYOFGUEST", "a=KEYOFGUEST; __cf_bm=1", "realtime, openai-insecure-api-key.KEYOFGUEST")
	f.Add("x-goog-api-key", "KEYOFGUEST", "%6bey=KEYOFGUEST&key", ";;=;", ",,")
	f.Add("X-Trace", "1", "a=%zz&&b", "", "")
	sb, err := NewSandbox("my-sandbox", oneKeyServices)
	if err != nil {
		f.Fatal(err)
	}
	store := newTestStore(f, allSecrets())
	inj := NewInjectorOptions(InjectorOptions{Store: store, Settings: onlyInjected()})
	f.Fuzz(func(t *testing.T, name, value, query, cookie, proto string) {
		for _, s := range []*string{&value, &query, &cookie, &proto} {
			*s = strings.ReplaceAll(*s, "PLACEHOLDER", placeholder(sb, "openai"))
		}
		r := &http.Request{Method: "GET", URL: &url.URL{Scheme: "https", Host: "api.openai.com", Path: "/x", RawQuery: query}, Header: http.Header{}}
		r.Header.Add(name, value)
		r.Header.Add("Cookie", cookie)
		r.Header.Add("Sec-WebSocket-Protocol", proto)
		v, err := inj.Load(sb)
		if err != nil {
			t.Fatal(err)
		}
		if m, err := v.PrepareGuest(r, "api.openai.com:443", true); m != nil || err != nil {
			return
		}
		if got := r.Header.Values("Authorization"); len(got) != 1 || got[0] != "Bearer "+realOpenAI {
			t.Fatalf("authorization %q", got)
		}
		for k, vs := range r.Header {
			lk := strings.ToLower(k)
			for _, s := range vs {
				for _, h := range credentialHeaders {
					if lk == h && lk != "authorization" {
						t.Errorf("header %q: %q", k, s)
					}
				}
				if lk == "cookie" {
					for _, c := range strings.Split(s, ";") {
						if n, _, _ := strings.Cut(strings.TrimSpace(c), "="); !strings.HasPrefix(n, "__cf") && n != "cf_clearance" && n != "_cfuvid" {
							t.Errorf("cookie %q", c)
						}
					}
				}
				if lk == "sec-websocket-protocol" && strings.Contains(strings.ToLower(s), ","+wsKeyPrefix) {
					t.Errorf("subprotocol %q", s)
				}
			}
		}
		for _, part := range strings.Split(r.URL.RawQuery, "&") {
			k, _, _ := strings.Cut(part, "=")
			if d, err := url.QueryUnescape(k); err == nil && (d == "key" || d == "access_token") {
				t.Errorf("query part %q", part)
			}
		}
	})
}

// TestOwnKeysTime makes sure that a large request does not take long.
func TestOwnKeysTime(t *testing.T) {
	sb := newTestSandbox(t)
	inj := NewInjectorOptions(InjectorOptions{Store: newTestStore(t, allSecrets()), Settings: onlyInjected()})
	r := newRequest(t, "GET", "https://api.openai.com/", "")
	r.URL.RawQuery = strings.Repeat("key=a&", 1<<17)
	r.Header.Set("Cookie", strings.Repeat("a=b;", 1<<17))
	v, err := inj.Load(sb)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if m, err := v.PrepareGuest(r, "api.openai.com:443", true); m != nil || err != nil {
		t.Fatal(m, err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s", d)
	}
	if r.URL.RawQuery != "" || r.Header.Get("Cookie") != "" {
		t.Errorf("query of %d bytes, cookie of %d bytes", len(r.URL.RawQuery), len(r.Header.Get("Cookie")))
	}
}
