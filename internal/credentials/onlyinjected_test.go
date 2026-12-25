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
	inj := NewInjectorOptions(InjectorOptions{Store: secrets.NewMemory(), Settings: onlyInjected()})
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("x:"+attackerKey))
	mixed := "Basic " + base64.StdEncoding.EncodeToString([]byte(placeholder(sb, "github")+":"+attackerKey))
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
		{"GitHub, placeholder and own key", "https://github.com/a/b.git/git-receive-pack", sb, [2]string{"Authorization", mixed}, false, false, "github"},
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
			http.Header{"Authorization": {"Bearer " + attackerKey + " " + placeholder(sb, "google")}}, false,
			map[string]string{"X-Goog-Api-Key": realGoogle}, ""},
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

// FuzzPrepareGuest makes sure that no credential of the guest goes to a
// model API, and that the parts of a request with no credential stay.
func FuzzPrepareGuest(f *testing.F) {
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
