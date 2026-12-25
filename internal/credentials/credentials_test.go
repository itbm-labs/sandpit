package credentials

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

// Test values. They are long enough for minRealLen.
const (
	realAnthropic = "sk-ant-api03-REALREALREALREALREALREAL"
	realOAuth     = "sk-ant-oat01-OAUTHOAUTHOAUTHOAUTH"
	realOpenAI    = "sk-proj-REALOPENAIREALOPENAI"
	realGoogle    = "AIzaREALGOOGLEREALGOOGLE"
	realGitHub    = "ghp_REALGITHUBREALGITHUB"
	realMistral   = "mistralREALREALREAL"
	realGroq      = "gsk_REALGROQREALGROQ"
	realXAI       = "xai-REALXAIREALXAI"
	realRouter    = "sk-or-v1-REALROUTERREAL"
)

// oneKeyServices are services with one key and one placeholder. The tests of
// copilot and kiro are in agentservices_test.go, those of aws in
// aws_test.go.
var oneKeyServices = []string{"anthropic", "github", "google", "groq", "mistral", "openai", "openrouter", "xai"}

func newTestStore(t testing.TB, values map[string]string) secrets.Store {
	t.Helper()
	s := secrets.NewMemory()
	for name, v := range values {
		if err := s.Set(secrets.ScopeGlobal, name, []byte(v)); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func allSecrets() map[string]string {
	return map[string]string{
		"anthropic":  realAnthropic,
		"openai":     realOpenAI,
		"google":     realGoogle,
		"github":     realGitHub,
		"mistral":    realMistral,
		"groq":       realGroq,
		"xai":        realXAI,
		"openrouter": realRouter,
	}
}

func newTestSandbox(t *testing.T) *Sandbox {
	t.Helper()
	sb, err := NewSandbox("my-sandbox", oneKeyServices)
	if err != nil {
		t.Fatal(err)
	}
	return sb
}

func placeholder(sb *Sandbox, service string) string {
	for _, b := range sb.Bindings {
		if b.Service == service {
			return b.Placeholder
		}
	}
	return ""
}

func newRequest(t *testing.T, method, rawURL string, body string) *http.Request {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, rawURL, r)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func TestServices(t *testing.T) {
	list := Services()
	var names []string
	for _, s := range list {
		names = append(names, s.Name)
		if s.PlaceholderFormat == "" || strings.Count(s.PlaceholderFormat, "%s") != 1 {
			t.Errorf("%s: bad placeholder format %q", s.Name, s.PlaceholderFormat)
		}
		if len(s.EnvVars) == 0 || len(s.Hosts) == 0 || len(s.Inject) == 0 || len(s.OwnedHeaders) == 0 {
			t.Errorf("%s: incomplete service %+v", s.Name, s)
		}
		for _, h := range s.Hosts {
			if _, err := parseHostPattern(h); err != nil {
				t.Errorf("%s: %v", s.Name, err)
			}
		}
	}
	if !slices.IsSorted(names) {
		t.Errorf("Services not sorted: %v", names)
	}
	want := []string{"anthropic", "aws", "copilot", "cursor", "factory", "github", "google", "groq", "kiro", "mistral", "openai", "openrouter", "xai"}
	if !slices.Equal(names, want) {
		t.Fatalf("Services = %v, want %v", names, want)
	}

	// The table of the specification.
	spec := map[string]struct {
		env   []string
		hosts []string
	}{
		"anthropic": {[]string{"ANTHROPIC_API_KEY"}, []string{"api.anthropic.com"}},
		"openai":    {[]string{"OPENAI_API_KEY"}, []string{"api.openai.com"}},
		"google":    {[]string{"GEMINI_API_KEY", "GOOGLE_API_KEY"}, []string{"generativelanguage.googleapis.com"}},
		"github":    {[]string{"GH_TOKEN", "GITHUB_TOKEN"}, []string{"api.github.com", "github.com"}},
		"aws":       {[]string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}, []string{"bedrock-runtime.*.amazonaws.com", "bedrock-runtime-fips.*.amazonaws.com"}},
		"mistral":   {[]string{"MISTRAL_API_KEY"}, []string{"api.mistral.ai"}},
		"groq":      {[]string{"GROQ_API_KEY"}, []string{"api.groq.com"}},
		"xai":       {[]string{"XAI_API_KEY"}, []string{"api.x.ai"}},
		"openrouter": {[]string{"OPENROUTER_API_KEY"},
			[]string{"openrouter.ai"}},
		// The services of GitHub Copilot CLI and Kiro CLI.
		"copilot": {[]string{"COPILOT_GITHUB_TOKEN"},
			[]string{"api.github.com", "**.githubcopilot.com", "copilot-proxy.githubusercontent.com"}},
		"kiro": {[]string{"KIRO_API_KEY"}, []string{
			"q.us-east-1.amazonaws.com", "q.eu-central-1.amazonaws.com",
			"runtime.us-east-1.kiro.dev", "runtime.eu-central-1.kiro.dev",
			"management.us-east-1.kiro.dev", "management.eu-central-1.kiro.dev",
		}},
		"cursor":  {[]string{"CURSOR_API_KEY"}, []string{"api2.cursor.sh"}},
		"factory": {[]string{"FACTORY_API_KEY"}, []string{"api.factory.ai"}},
	}
	for name, w := range spec {
		s, ok := LookupService(name)
		if !ok {
			t.Fatalf("LookupService(%s) failed", name)
		}
		if !slices.Equal(s.EnvVars, w.env) || !slices.Equal(s.Hosts, w.hosts) {
			t.Errorf("%s: env %v hosts %v, want %v %v", name, s.EnvVars, s.Hosts, w.env, w.hosts)
		}
	}
	if _, ok := LookupService("nope"); ok {
		t.Error("LookupService(nope) succeeded")
	}

	// The results are copies.
	list[0].Hosts[0] = "evil.com"
	list[0].Inject[0].Kind = "x"
	if s, _ := LookupService(list[0].Name); s.Hosts[0] == "evil.com" || s.Inject[0].Kind == "x" {
		t.Fatal("Services returned shared slices")
	}
}

func TestNewPlaceholder(t *testing.T) {
	seen := map[string]bool{}
	for range 200 {
		p := NewPlaceholder("sk-ant-sandpit-%s")
		rest, ok := strings.CutPrefix(p, "sk-ant-sandpit-")
		if !ok || len(rest) != 32 {
			t.Fatalf("placeholder %q", p)
		}
		for _, c := range rest {
			if !strings.ContainsRune(placeholderAlphabet, c) {
				t.Fatalf("placeholder %q has %q", p, c)
			}
		}
		if seen[p] {
			t.Fatalf("placeholder %q repeats", p)
		}
		seen[p] = true
	}
	if p := NewPlaceholder("plain-"); !strings.HasPrefix(p, "plain-") || len(p) != len("plain-")+32 {
		t.Errorf("no %%s: %q", p)
	}
	if p := NewPlaceholder("100%%-%s"); !strings.HasPrefix(p, "100%-") || len(p) != 5+32 {
		t.Errorf("escaped percent: %q", p)
	}
	// All characters of the alphabet occur.
	all := strings.Join(mapsKeys(seen), "")
	for _, c := range placeholderAlphabet {
		if !strings.ContainsRune(all, c) {
			t.Errorf("character %q never occurs", c)
		}
	}
}

func mapsKeys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestNewSandbox(t *testing.T) {
	a := newTestSandbox(t)
	b := newTestSandbox(t)
	if len(a.Bindings) != len(oneKeyServices) {
		t.Fatalf("%d bindings", len(a.Bindings))
	}
	for _, s := range oneKeyServices {
		pa, pb := placeholder(a, s), placeholder(b, s)
		if pa == "" || pa == pb {
			t.Errorf("%s: placeholders %q and %q", s, pa, pb)
		}
		svc, _ := LookupService(s)
		prefix := strings.TrimSuffix(svc.PlaceholderFormat, "%s")
		if !strings.HasPrefix(pa, prefix) {
			t.Errorf("%s: placeholder %q has no prefix %q", s, pa, prefix)
		}
	}
	if _, err := NewSandbox("x1", []string{"nope"}); err == nil {
		t.Error("unknown service: no error")
	}
	if _, err := NewSandbox("system", nil); err == nil {
		t.Error("reserved name: no error")
	}
	d, err := NewSandbox("x1", []string{"openai", "openai"})
	if err != nil || len(d.Bindings) != 1 {
		t.Errorf("duplicates: %+v, %v", d, err)
	}
	e, err := NewSandbox("x1", nil)
	if err != nil || e.Bindings == nil || len(e.Bindings) != 0 {
		t.Errorf("no services: %+v, %v", e, err)
	}
}

func TestEnvAndServices(t *testing.T) {
	store := newTestStore(t, map[string]string{"anthropic": realAnthropic, "google": realGoogle})
	sb := newTestSandbox(t)
	// A sandbox secret counts too.
	if err := store.Set("my-sandbox", "github", []byte(realGitHub)); err != nil {
		t.Fatal(err)
	}
	// A secret of another sandbox does not count.
	if err := store.Set("other", "openai", []byte(realOpenAI)); err != nil {
		t.Fatal(err)
	}
	env := sb.Env(store)
	want := map[string]string{
		"ANTHROPIC_API_KEY": placeholder(sb, "anthropic"),
		"GEMINI_API_KEY":    placeholder(sb, "google"),
		"GOOGLE_API_KEY":    placeholder(sb, "google"),
		"GH_TOKEN":          placeholder(sb, "github"),
		"GITHUB_TOKEN":      placeholder(sb, "github"),
	}
	if len(env) != len(want) {
		t.Fatalf("Env = %v", env)
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("Env[%s] = %q, want %q", k, env[k], v)
		}
	}
	for _, v := range env {
		for _, real := range allSecrets() {
			if strings.Contains(v, real) {
				t.Fatal("Env has a real value")
			}
		}
	}
	if got := sb.Services(store); !slices.Equal(got, []string{"anthropic", "github", "google"}) {
		t.Errorf("Services = %v", got)
	}
	var nilSB *Sandbox
	if len(nilSB.Env(store)) != 0 || len(nilSB.Services(store)) != 0 {
		t.Error("nil sandbox has env")
	}
}

func TestBound(t *testing.T) {
	store := newTestStore(t, map[string]string{"anthropic": realAnthropic, "github": realGitHub})
	inj := NewInjector(store)
	sb := newTestSandbox(t)
	tests := []struct {
		host string
		want bool
	}{
		{"api.anthropic.com", true},
		{"api.anthropic.com:443", true},
		{"API.ANTHROPIC.COM.", true},
		{"github.com", true},
		{"api.github.com", true},
		{"uploads.github.com", false},
		{"api.openai.com", false}, // no secret
		{"example.com", false},
		{"anthropic.com", false},
	}
	for _, tt := range tests {
		if got := inj.Bound(sb, tt.host); got != tt.want {
			t.Errorf("Bound(%q) = %v, want %v", tt.host, got, tt.want)
		}
	}
	if inj.Bound(nil, "api.anthropic.com") {
		t.Error("nil sandbox is bound")
	}
}

func TestInjectServices(t *testing.T) {
	store := newTestStore(t, allSecrets())
	inj := NewInjector(store)
	sb := newTestSandbox(t)

	tests := []struct {
		service    string
		url        string
		guestHdr   map[string]string
		wantHdr    map[string]string
		absentHdrs []string
	}{
		{
			service:    "anthropic",
			url:        "https://api.anthropic.com/v1/messages",
			guestHdr:   map[string]string{"x-api-key": "@ph", "Authorization": "Bearer @ph", "Anthropic-Version": "2023-06-01"},
			wantHdr:    map[string]string{"X-Api-Key": realAnthropic, "Anthropic-Version": "2023-06-01"},
			absentHdrs: []string{"Authorization"},
		},
		{
			service:    "openai",
			url:        "https://api.openai.com/v1/chat/completions",
			guestHdr:   map[string]string{"Authorization": "Bearer @ph"},
			wantHdr:    map[string]string{"Authorization": "Bearer " + realOpenAI},
			absentHdrs: nil,
		},
		{
			service:    "google",
			url:        "https://generativelanguage.googleapis.com/v1beta/models/gemini:generateContent",
			guestHdr:   map[string]string{"x-goog-api-key": "@ph"},
			wantHdr:    map[string]string{"X-Goog-Api-Key": realGoogle},
			absentHdrs: nil,
		},
		{
			service:  "github",
			url:      "https://api.github.com/user",
			guestHdr: map[string]string{"Authorization": "token @ph"},
			wantHdr:  map[string]string{"Authorization": "Bearer " + realGitHub},
		},
		{
			service:  "github",
			url:      "https://github.com/itbm-labs/sandpit.git/info/refs?service=git-upload-pack",
			guestHdr: map[string]string{},
			wantHdr:  map[string]string{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+realGitHub))},
		},
		{
			service:  "mistral",
			url:      "https://api.mistral.ai/v1/chat/completions",
			guestHdr: map[string]string{"Authorization": "Bearer @ph"},
			wantHdr:  map[string]string{"Authorization": "Bearer " + realMistral},
		},
		{
			service:  "groq",
			url:      "https://api.groq.com/openai/v1/chat/completions",
			guestHdr: map[string]string{"Authorization": "Bearer @ph"},
			wantHdr:  map[string]string{"Authorization": "Bearer " + realGroq},
		},
		{
			service:  "xai",
			url:      "https://api.x.ai/v1/chat/completions",
			guestHdr: map[string]string{"Authorization": "Bearer @ph"},
			wantHdr:  map[string]string{"Authorization": "Bearer " + realXAI},
		},
		{
			service:  "openrouter",
			url:      "https://openrouter.ai/api/v1/chat/completions",
			guestHdr: map[string]string{"Authorization": "Bearer @ph"},
			wantHdr:  map[string]string{"Authorization": "Bearer " + realRouter},
		},
	}
	for _, tt := range tests {
		t.Run(tt.service+" "+tt.url, func(t *testing.T) {
			ph := placeholder(sb, tt.service)
			body := `{"model":"m","key":"` + ph + `"}`
			req := newRequest(t, "POST", tt.url, body)
			for k, v := range tt.guestHdr {
				// Set the raw key, to check that removal ignores case.
				req.Header[k] = []string{strings.ReplaceAll(v, "@ph", ph)}
			}
			u, _ := url.Parse(tt.url)
			m, err := inj.Prepare(req, sb, u.Host, true)
			if err != nil || m != nil {
				t.Fatalf("Prepare = %v, %v", m, err)
			}
			for k, v := range tt.wantHdr {
				if got := req.Header.Values(k); len(got) != 1 || got[0] != v {
					t.Errorf("header %s = %q, want %q", k, got, v)
				}
			}
			for _, k := range tt.absentHdrs {
				if got := req.Header.Get(k); got != "" {
					t.Errorf("header %s = %q, want none", k, got)
				}
			}
			// No guest copy of an owned header stays.
			svc, _ := LookupService(tt.service)
			for k, vs := range req.Header {
				for _, o := range svc.OwnedHeaders {
					if strings.EqualFold(k, o) && (k != http.CanonicalHeaderKey(k) || len(vs) != 1) {
						t.Errorf("owned header %s stays as %q", k, vs)
					}
				}
			}
			// The own placeholder in the body is allowed.
			got, err := io.ReadAll(req.Body)
			if err != nil || string(got) != body {
				t.Fatalf("body = %q, %v", got, err)
			}
		})
	}
}

func TestInjectAnthropicOAuth(t *testing.T) {
	store := newTestStore(t, map[string]string{"anthropic": realOAuth})
	inj := NewInjector(store)
	sb := newTestSandbox(t)
	req := newRequest(t, "POST", "https://api.anthropic.com/v1/messages", "{}")
	req.Header.Set("x-api-key", placeholder(sb, "anthropic"))
	if m, err := inj.Prepare(req, sb, "api.anthropic.com", true); err != nil || m != nil {
		t.Fatalf("Prepare = %v, %v", m, err)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer "+realOAuth {
		t.Errorf("Authorization = %q", got)
	}
	if got := req.Header.Get("x-api-key"); got != "" {
		t.Errorf("x-api-key = %q, want none", got)
	}
}

func TestInjectGoogleQuery(t *testing.T) {
	store := newTestStore(t, map[string]string{"google": realGoogle})
	inj := NewInjector(store)
	sb := newTestSandbox(t)
	ph := placeholder(sb, "google")
	req := newRequest(t, "POST", "https://generativelanguage.googleapis.com/v1beta/models/x:generateContent?z=1&key="+ph+"&alt=sse", "{}")
	if m, err := inj.Prepare(req, sb, "generativelanguage.googleapis.com:443", true); err != nil || m != nil {
		t.Fatalf("Prepare = %v, %v", m, err)
	}
	if got := req.URL.RawQuery; got != "z=1&key="+realGoogle+"&alt=sse" {
		t.Errorf("query = %q", got)
	}
	if got := req.Header.Get("X-Goog-Api-Key"); got != realGoogle {
		t.Errorf("x-goog-api-key = %q", got)
	}
}

func TestInjectSandboxScopeAndNewValue(t *testing.T) {
	store := newTestStore(t, map[string]string{"openai": realOpenAI})
	inj := NewInjector(store)
	sb := newTestSandbox(t)
	check := func(want string) {
		t.Helper()
		req := newRequest(t, "GET", "https://api.openai.com/v1/models", "")
		if m, err := inj.Prepare(req, sb, "api.openai.com", true); err != nil || m != nil {
			t.Fatalf("Prepare = %v, %v", m, err)
		}
		if got := req.Header.Get("Authorization"); got != "Bearer "+want {
			t.Errorf("Authorization = %q, want Bearer %s", got, want)
		}
	}
	check(realOpenAI)
	// A sandbox secret wins over the global secret, at once.
	if err := store.Set("my-sandbox", "openai", []byte("sk-proj-SANDBOXVALUE\n")); err != nil {
		t.Fatal(err)
	}
	check("sk-proj-SANDBOXVALUE")
	if err := store.Delete("my-sandbox", "openai"); err != nil {
		t.Fatal(err)
	}
	check(realOpenAI)
	if err := store.Set(secrets.ScopeGlobal, "openai", []byte("sk-proj-NEWGLOBALVALUE")); err != nil {
		t.Fatal(err)
	}
	check("sk-proj-NEWGLOBALVALUE")
}

// accountStore is a store with the account of each service of a sandbox.
type accountStore struct {
	secrets.Store
	accounts *secrets.Accounts
}

func (s accountStore) Account(sandbox, service string) string {
	return s.accounts.Get(sandbox, service)
}

// TestInjectAccount checks that a sandbox with an account gets the secret of
// the account, and never the global secret.
func TestInjectAccount(t *testing.T) {
	store := accountStore{newTestStore(t, map[string]string{"openai": realOpenAI}), secrets.NewAccounts()}
	store.accounts.Set("my-sandbox", map[string]string{"openai": "work"})
	inj, sb := NewInjector(store), newTestSandbox(t)
	check := func(want string) {
		t.Helper()
		req := newRequest(t, "GET", "https://api.openai.com/v1/models", "")
		req.Header.Set("Authorization", "Bearer guest")
		if m, err := inj.Prepare(req, sb, "api.openai.com", true); err != nil || m != nil {
			t.Fatalf("Prepare = %v, %v", m, err)
		}
		if got := req.Header.Get("Authorization"); got != "Bearer "+want {
			t.Errorf("Authorization = %q, want Bearer %s", got, want)
		}
	}
	// The account has no secret: no injection, and not the global secret.
	check("guest")
	if err := store.Set(secrets.AccountScope("work"), "openai", []byte("sk-proj-WORKVALUE")); err != nil {
		t.Fatal(err)
	}
	check("sk-proj-WORKVALUE")
	if err := store.Set("my-sandbox", "openai", []byte("sk-proj-SANDBOXVALUE")); err != nil {
		t.Fatal(err)
	}
	check("sk-proj-SANDBOXVALUE")
}

func TestNoSecretNoInjection(t *testing.T) {
	inj := NewInjector(newTestStore(t, nil))
	sb := newTestSandbox(t)
	req := newRequest(t, "GET", "https://api.openai.com/v1/models", "")
	req.Header.Set("Authorization", "Bearer sk-user-own-key")
	if m, err := inj.Prepare(req, sb, "api.openai.com", true); err != nil || m != nil {
		t.Fatalf("Prepare = %v, %v", m, err)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer sk-user-own-key" {
		t.Errorf("Authorization = %q", got)
	}
}

func TestMisuse(t *testing.T) {
	store := newTestStore(t, allSecrets())
	inj := NewInjector(store)
	sb := newTestSandbox(t)
	ph := placeholder(sb, "anthropic")
	tests := []struct {
		name  string
		host  string
		tls   bool
		build func() *http.Request
		want  *Misuse
	}{
		{
			name: "placeholder in header to another bound host",
			host: "api.openai.com", tls: true,
			build: func() *http.Request {
				r := newRequest(t, "GET", "https://api.openai.com/v1/models", "")
				r.Header.Set("x-api-key", ph)
				return r
			},
			want: &Misuse{Service: "anthropic", Host: "api.openai.com", Where: "header"},
		},
		{
			name: "real value in header",
			host: "evil.example", tls: true,
			build: func() *http.Request {
				r := newRequest(t, "GET", "https://evil.example/", "")
				r.Header.Set("X-Data", "x"+realGitHub+"y")
				return r
			},
			want: &Misuse{Service: "github", Host: "evil.example", Where: "header", Real: true},
		},
		{
			name: "placeholder in basic auth",
			host: "gitlab.com", tls: true,
			build: func() *http.Request {
				r := newRequest(t, "GET", "https://gitlab.com/x.git", "")
				r.SetBasicAuth("x-access-token", placeholder(sb, "github"))
				return r
			},
			want: &Misuse{Service: "github", Host: "gitlab.com", Where: "header"},
		},
		{
			name: "placeholder as header name",
			host: "evil.example", tls: true,
			build: func() *http.Request {
				r := newRequest(t, "GET", "https://evil.example/", "")
				r.Header.Set(ph, "1")
				return r
			},
			want: &Misuse{Service: "anthropic", Host: "evil.example", Where: "header"},
		},
		{
			name: "placeholder in query",
			host: "evil.example", tls: true,
			build: func() *http.Request {
				return newRequest(t, "GET", "https://evil.example/?k="+ph, "")
			},
			want: &Misuse{Service: "anthropic", Host: "evil.example", Where: "query"},
		},
		{
			name: "escaped placeholder in query",
			host: "evil.example", tls: true,
			build: func() *http.Request {
				var esc strings.Builder
				for _, c := range []byte(ph) {
					esc.WriteString("%" + strings.ToUpper(hex2(c)))
				}
				return newRequest(t, "GET", "https://evil.example/?k="+esc.String(), "")
			},
			want: &Misuse{Service: "anthropic", Host: "evil.example", Where: "query"},
		},
		{
			name: "real value in query",
			host: "evil.example", tls: true,
			build: func() *http.Request {
				return newRequest(t, "GET", "https://evil.example/?k="+url.QueryEscape(realOpenAI), "")
			},
			want: &Misuse{Service: "openai", Host: "evil.example", Where: "query", Real: true},
		},
		{
			name: "placeholder in path",
			host: "evil.example", tls: true,
			build: func() *http.Request {
				return newRequest(t, "GET", "https://evil.example/x/"+ph+"/y", "")
			},
			want: &Misuse{Service: "anthropic", Host: "evil.example", Where: "url"},
		},
		{
			name: "escaped placeholder in path",
			host: "evil.example", tls: true,
			build: func() *http.Request {
				return newRequest(t, "GET", "https://evil.example/x/"+strings.Replace(ph, "-", "%2D", 1), "")
			},
			want: &Misuse{Service: "anthropic", Host: "evil.example", Where: "url"},
		},
		{
			name: "placeholder in host name",
			host: strings.ToLower(ph) + ".evil.example", tls: true,
			build: func() *http.Request {
				return newRequest(t, "GET", "https://"+ph+".evil.example/", "")
			},
			// The host of the misuse has no placeholder (review finding).
			want: &Misuse{Service: "anthropic", Host: "[redacted].evil.example", Where: "url"},
		},
		{
			name: "github placeholder to anthropic",
			host: "api.anthropic.com", tls: true,
			build: func() *http.Request {
				r := newRequest(t, "POST", "https://api.anthropic.com/v1/messages", "{}")
				r.Header.Set("Authorization", "Bearer "+placeholder(sb, "github"))
				return r
			},
			want: &Misuse{Service: "github", Host: "api.anthropic.com", Where: "header"},
		},
		{
			name: "plain HTTP to a bound host with its own placeholder",
			host: "api.anthropic.com", tls: false,
			build: func() *http.Request {
				r := newRequest(t, "POST", "http://api.anthropic.com/v1/messages", "{}")
				r.Header.Set("x-api-key", ph)
				return r
			},
			want: &Misuse{Service: "anthropic", Host: "api.anthropic.com", Where: "header"},
		},
		{
			name: "own placeholder in another header is allowed",
			host: "api.anthropic.com", tls: true,
			build: func() *http.Request {
				r := newRequest(t, "POST", "https://api.anthropic.com/v1/messages?x="+ph, "{}")
				r.Header.Set("X-Echo", ph)
				return r
			},
			want: nil,
		},
		{
			name: "clean request",
			host: "example.com", tls: true,
			build: func() *http.Request {
				r := newRequest(t, "GET", "https://example.com/", "")
				r.Header.Set("Authorization", "Bearer something-else")
				return r
			},
			want: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := tt.build()
			before := req.Header.Clone()
			m, err := inj.Prepare(req, sb, tt.host, tt.tls)
			if err != nil {
				t.Fatal(err)
			}
			if (m == nil) != (tt.want == nil) || (m != nil && *m != *tt.want) {
				t.Fatalf("Misuse = %+v, want %+v", m, tt.want)
			}
			if m != nil {
				if !errors.Is(m, ErrMisuse) {
					t.Error("Misuse does not wrap ErrMisuse")
				}
				for _, real := range allSecrets() {
					if strings.Contains(m.Error(), real) {
						t.Fatal("misuse message has a real value")
					}
				}
				if strings.Contains(m.Error(), ph) {
					t.Fatal("misuse message has a placeholder")
				}
				// A blocked request gets no real value.
				for k, vs := range req.Header {
					if !slices.Equal(vs, before[k]) {
						t.Errorf("header %s changed on a blocked request", k)
					}
				}
			}
		})
	}
}

// TestGoogleOtherKey checks that a request with the google secret loses each
// other key of the sandbox: the API takes a key also in the query and an
// OAuth token in the Authorization header.
func TestGoogleOtherKey(t *testing.T) {
	sb := newTestSandbox(t)
	inj := NewInjector(newTestStore(t, allSecrets()))
	r := newRequest(t, "POST", "https://generativelanguage.googleapis.com/upload/v1beta/files?alt=json&key=AIzaOTHER&k%65y=AIzaOTHER&x=1", "data")
	r.Header.Set("Authorization", "Bearer ya29.OTHER")
	r.Header.Set("X-Goog-Api-Key", "AIzaOTHER")
	if m, err := inj.Prepare(r, sb, "generativelanguage.googleapis.com:443", true); m != nil || err != nil {
		t.Fatal(m, err)
	}
	if got := r.Header.Get("X-Goog-Api-Key"); got != realGoogle {
		t.Errorf("x-goog-api-key %q", got)
	}
	if got := r.Header.Get("Authorization"); got != "" {
		t.Errorf("authorization %q", got)
	}
	if r.URL.RawQuery != "alt=json&x=1" {
		t.Errorf("query %q", r.URL.RawQuery)
	}
}

func hex2(c byte) string {
	const h = "0123456789abcdef"
	return string([]byte{h[c>>4], h[c&15]})
}

func TestPlainHTTPNeverInjects(t *testing.T) {
	store := newTestStore(t, allSecrets())
	inj := NewInjector(store)
	sb := newTestSandbox(t)
	req := newRequest(t, "GET", "http://api.openai.com/v1/models", "")
	m, err := inj.Prepare(req, sb, "api.openai.com", false)
	if err != nil || m != nil {
		t.Fatalf("Prepare = %v, %v", m, err)
	}
	if len(req.Header) != 0 {
		t.Fatalf("plain HTTP request got headers %v", req.Header)
	}
	// The body cannot carry even the own placeholder over plain HTTP.
	req = newRequest(t, "POST", "http://api.openai.com/v1/x", "k="+placeholder(sb, "openai"))
	if m, err := inj.Prepare(req, sb, "api.openai.com", false); err != nil || m != nil {
		t.Fatalf("Prepare = %v, %v", m, err)
	}
	_, err = io.ReadAll(req.Body)
	var mu *Misuse
	if !errors.Is(err, ErrMisuse) || !errors.As(err, &mu) || mu.Where != "body" || mu.Service != "openai" {
		t.Fatalf("body err = %v", err)
	}
}

func TestBodyMisuse(t *testing.T) {
	store := newTestStore(t, allSecrets())
	inj := NewInjector(store)
	sb := newTestSandbox(t)
	ph := placeholder(sb, "github")
	tests := []struct {
		name string
		host string
		body string
		want *Misuse
	}{
		{"placeholder", "api.openai.com", `{"a":"` + ph + `"}`, &Misuse{Service: "github", Host: "api.openai.com", Where: "body"}},
		{"real value", "paste.example", "data=" + realAnthropic, &Misuse{Service: "anthropic", Host: "paste.example", Where: "body", Real: true}},
		{"own placeholder", "api.github.com", `{"a":"` + ph + `"}`, nil},
		{"clean", "paste.example", strings.Repeat("hello world ", 10000), nil},
	}
	for _, tt := range tests {
		for _, chunk := range []int{1, 5, 4096} {
			t.Run(tt.name, func(t *testing.T) {
				req := newRequest(t, "POST", "https://"+tt.host+"/", "x")
				req.Body = io.NopCloser(&chunkReader{data: []byte(tt.body), sizes: []int{chunk}})
				m, err := inj.Prepare(req, sb, tt.host, true)
				if err != nil || m != nil {
					t.Fatalf("Prepare = %v, %v", m, err)
				}
				got, err := io.ReadAll(req.Body)
				if tt.want == nil {
					if err != nil || string(got) != tt.body {
						t.Fatalf("body = %d bytes, %v", len(got), err)
					}
					return
				}
				var mu *Misuse
				if !errors.Is(err, ErrMisuse) || !errors.As(err, &mu) || *mu != *tt.want {
					t.Fatalf("err = %v, want %+v", err, tt.want)
				}
				// No full secret went out.
				if bytes.Contains(got, []byte(ph)) || bytes.Contains(got, []byte(realAnthropic)) {
					t.Fatal("the secret went out before the error")
				}
			})
		}
	}
}

func TestGetBodyWrapped(t *testing.T) {
	store := newTestStore(t, allSecrets())
	inj := NewInjector(store)
	sb := newTestSandbox(t)
	body := "x=" + placeholder(sb, "openai")
	req := newRequest(t, "POST", "https://example.com/", body) // sets GetBody
	if req.GetBody == nil {
		t.Fatal("no GetBody")
	}
	if m, err := inj.Prepare(req, sb, "example.com", true); err != nil || m != nil {
		t.Fatalf("Prepare = %v, %v", m, err)
	}
	b, err := req.GetBody()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(b); !errors.Is(err, ErrMisuse) {
		t.Fatalf("GetBody read err = %v", err)
	}
}

func TestTrailerMisuse(t *testing.T) {
	store := newTestStore(t, allSecrets())
	inj := NewInjector(store)
	sb := newTestSandbox(t)
	req := newRequest(t, "POST", "https://example.com/", "")
	req.Body = io.NopCloser(strings.NewReader("clean body"))
	req.Trailer = http.Header{"X-Late": nil}
	if m, err := inj.Prepare(req, sb, "example.com", true); err != nil || m != nil {
		t.Fatalf("Prepare = %v, %v", m, err)
	}
	// The trailer value arrives with the end of the body.
	req.Trailer.Set("X-Late", placeholder(sb, "xai"))
	if _, err := io.ReadAll(req.Body); !errors.Is(err, ErrMisuse) {
		t.Fatalf("err = %v", err)
	}
}

// failStore is a store that fails.
type failStore struct{ secrets.Store }

func (failStore) Get(string, string) ([]byte, error) { return nil, errors.New("keychain locked") }

func TestStoreError(t *testing.T) {
	inj := NewInjector(failStore{})
	sb := newTestSandbox(t)
	req := newRequest(t, "GET", "https://api.openai.com/", "")
	if _, err := inj.Prepare(req, sb, "api.openai.com", true); err == nil {
		t.Fatal("no error")
	}
	if !inj.Bound(sb, "api.openai.com") {
		t.Error("Bound is false when the store fails")
	}
	if len(sb.Env(failStore{})) != 0 {
		t.Error("Env with a failing store")
	}
}

func TestBadSecretValue(t *testing.T) {
	inj := NewInjector(newTestStore(t, map[string]string{"openai": "sk-bad\r\nX-Evil: 1"}))
	sb := newTestSandbox(t)
	req := newRequest(t, "GET", "https://api.openai.com/", "")
	_, err := inj.Prepare(req, sb, "api.openai.com", true)
	if err == nil {
		t.Fatal("no error for a value with CR LF")
	}
	if strings.Contains(err.Error(), "sk-bad") {
		t.Fatal("error has the value")
	}
}

func TestPrepareNoBindings(t *testing.T) {
	inj := NewInjector(newTestStore(t, allSecrets()))
	req := newRequest(t, "POST", "https://example.com/", "body")
	body := req.Body
	if m, err := inj.Prepare(req, nil, "example.com", true); err != nil || m != nil {
		t.Fatalf("Prepare = %v, %v", m, err)
	}
	if req.Body != body {
		t.Error("body was wrapped with no bindings")
	}
}

func TestScrubResponse(t *testing.T) {
	store := newTestStore(t, allSecrets())
	inj := NewInjector(store)
	sb := newTestSandbox(t)
	phA := placeholder(sb, "anthropic")
	body := "start " + realAnthropic + " mid " + realGitHub + " end"
	resp := &http.Response{
		StatusCode:    200,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        http.Header{"X-Echo": {"key=" + realAnthropic}, "Content-Length": {"999"}},
		Body:          io.NopCloser(iotest.OneByteReader(strings.NewReader(body))),
		ContentLength: int64(len(body)),
		Trailer:       http.Header{"X-Trailer": nil},
	}
	inj.ScrubResponse(resp, sb)
	if got := resp.Header.Get("X-Echo"); got != "key="+phA {
		t.Errorf("header = %q", got)
	}
	if resp.ContentLength != -1 || resp.Header.Get("Content-Length") != "" {
		t.Errorf("Content-Length stays: %d %q", resp.ContentLength, resp.Header.Get("Content-Length"))
	}
	if !slices.Equal(resp.TransferEncoding, []string{"chunked"}) {
		t.Errorf("TransferEncoding = %v", resp.TransferEncoding)
	}
	resp.Trailer.Set("X-Trailer", realOpenAI)
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	want := "start " + phA + " mid " + placeholder(sb, "github") + " end"
	if string(got) != want {
		t.Errorf("body = %q, want %q", got, want)
	}
	if got := resp.Trailer.Get("X-Trailer"); got != placeholder(sb, "openai") {
		t.Errorf("trailer = %q", got)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestScrubResponseCompressed(t *testing.T) {
	store := newTestStore(t, allSecrets())
	inj := NewInjector(store)
	sb := newTestSandbox(t)
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write([]byte("compressed " + realAnthropic))
	_ = zw.Close()
	compressed := buf.Bytes()
	resp := &http.Response{
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        http.Header{"Content-Encoding": {"gzip"}, "X-Echo": {realAnthropic}, "Content-Length": {"10"}},
		Body:          io.NopCloser(bytes.NewReader(compressed)),
		ContentLength: int64(len(compressed)),
	}
	inj.ScrubResponse(resp, sb)
	if resp.Header.Get("X-Echo") != placeholder(sb, "anthropic") {
		t.Error("header not scrubbed")
	}
	if resp.ContentLength != int64(len(compressed)) || resp.Header.Get("Content-Length") == "" {
		t.Error("Content-Length changed for a body that is not scrubbed")
	}
	got, _ := io.ReadAll(resp.Body)
	if !bytes.Equal(got, compressed) {
		t.Error("compressed body changed")
	}
}

func TestScrubResponseNoBodyAndNoSecrets(t *testing.T) {
	inj := NewInjector(newTestStore(t, nil))
	sb := newTestSandbox(t)
	resp := &http.Response{Header: http.Header{"Content-Length": {"5"}}, Body: io.NopCloser(strings.NewReader("hello")), ContentLength: 5}
	inj.ScrubResponse(resp, sb)
	if resp.ContentLength != 5 {
		t.Error("Content-Length changed with no secrets")
	}
	inj2 := NewInjector(newTestStore(t, allSecrets()))
	resp2 := &http.Response{Header: http.Header{"X": {realOpenAI}}, Body: http.NoBody}
	inj2.ScrubResponse(resp2, sb)
	if resp2.Header.Get("X") != placeholder(sb, "openai") || resp2.Body != http.NoBody {
		t.Errorf("no-body response: %v", resp2.Header)
	}
	inj2.ScrubResponse(nil, sb)
}

func TestShortSecretIgnoredForScrub(t *testing.T) {
	inj := NewInjector(newTestStore(t, map[string]string{"openai": "short"}))
	sb := newTestSandbox(t)
	resp := &http.Response{Header: http.Header{"X": {"a short text"}}, Body: io.NopCloser(strings.NewReader("short")), ContentLength: 5}
	inj.ScrubResponse(resp, sb)
	got, _ := io.ReadAll(resp.Body)
	if string(got) != "short" || resp.Header.Get("X") != "a short text" {
		t.Error("a short secret was scrubbed")
	}
}

func FuzzPrepare(f *testing.F) {
	f.Add("/v1/messages", "a=b", "x-api-key", "value", []byte("body"), true, "api.anthropic.com")
	f.Add("/x", "k=@A", "X-Data", "@G", []byte("@O"), true, "evil.example")
	f.Add("/@A", "", "Authorization", "Basic @G", []byte(""), false, "api.github.com")
	// Custom secret seeds: @C is the placeholder of the custom secret of
	// api.example.com.
	f.Add("/@C", "k=@C&x=%40C", "Authorization", "Bearer @C", []byte(`{"k":"@C"}`), true, "api.example.com:443")
	f.Add("/", "k=@C", "Content-Type", "application/json", []byte(`{"k":"@C","o":"@O"}`), true, "api.example.com")
	f.Add("/", "", "Content-Type", "application/x-www-form-urlencoded", []byte("a=1&k=@C"), true, "API.EXAMPLE.COM.:443")
	f.Add("/", "", "Authorization", "Basic dTpzYW5kcGl0LWNzLUNDQ0NDQ0NDQ0NDQ0NDQ0NDQ0NDQ0NDQ0NDQ0NDQ0NDQ0ND", []byte("@C"), true, "api.example.com:443")
	f.Add("/", "q=@C", "Content-Encoding", "gzip", []byte("@C"), true, "api.example.com:443")
	f.Add("/", "q=@C", "X-Key", "@C", []byte("@C"), false, "api.example.com:443")
	f.Add("/", "q=@C", "X-Key", "@C", []byte("@C"), true, "evil.example:443")
	f.Add("/", "", "X-Key", "@C", []byte("@C@A"), true, "api.example.com:8443")
	f.Add("/", "", "Content-Type", "text/plain", []byte("x@C"), true, "api.example.com:443")
	// Two owner seeds: @P is the placeholder of the copilot service, which
	// shares api.github.com with the github service.
	f.Add("/copilot_internal/user", "", "Authorization", "Bearer @P", []byte(`{"g":"@G"}`), true, "api.github.com:443")
	f.Add("/user", "", "Authorization", "token @G", []byte("@P"), true, "api.github.com")
	f.Add("/", "", "authorization", "Basic eC1hY2Nlc3MtdG9rZW46Z2l0aHViX3BhdF9zYW5kcGl0UFBQUA==", []byte(""), true, "API.GITHUB.COM.:443")
	f.Add("/", "", "X-Token", "@P", []byte("@G@P"), true, "api.github.com:443")
	f.Add("/", "", "Authorization", "Bearer @P", []byte("@P"), true, "github.com:443")
	f.Add("/", "", "Authorization", "Bearer @P", []byte("@P"), true, "api.individual.githubcopilot.com:443")
	f.Add("/", "", "Authorization", "Bearer @P", []byte(""), false, "api.github.com:80")
	f.Fuzz(func(t *testing.T, path, query, hname, hvalue string, body []byte, tls bool, host string) {
		const (
			customPh    = "sandpit-cs-CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC"
			customReal  = "custom-REAL-VALUE-0123"
			copilotPh   = "github_pat_sandpitPPPP"
			copilotReal = "github_pat_11REALCOPILOT"
		)
		store := secrets.NewMemory()
		for k, v := range allSecrets() {
			_ = store.Set(secrets.ScopeGlobal, k, []byte(v))
		}
		_ = store.Set(secrets.ScopeGlobal, "tok", []byte(customReal))
		_ = store.Set(secrets.ScopeGlobal, "copilot", []byte(copilotReal))
		custom, _ := OpenCustomStore("")
		if _, err := custom.Put(Custom{Scope: secrets.ScopeGlobal, Name: "tok", Hosts: []string{"api.example.com"}, Places: CustomPlaces(), Env: []string{"TOK"}, Prefix: DefaultCustomPrefix}); err != nil {
			t.Fatal(err)
		}
		sb := &Sandbox{Name: "fz", Bindings: []Binding{
			{Service: "anthropic", Placeholder: "sk-ant-sandpit-AAAA"},
			{Service: "github", Placeholder: "ghp_sandpitGGGG"},
			{Service: "openai", Placeholder: "sk-sandpit-OOOO"},
			{Service: "copilot", Placeholder: copilotPh},
			{Service: "tok", Placeholder: customPh, Custom: true},
		}}
		expand := func(s string) string {
			return strings.NewReplacer("@A", "sk-ant-sandpit-AAAA", "@G", "ghp_sandpitGGGG", "@O", "sk-sandpit-OOOO", "@P", copilotPh, "@C", customPh).Replace(s)
		}
		u := &url.URL{Scheme: "https", Host: "h", Path: expand(path), RawQuery: expand(query)}
		reqBody := []byte(expand(string(body)))
		req := &http.Request{Method: "POST", URL: u, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(reqBody))}
		if len(reqBody)%2 == 1 {
			// A known length, so that the custom replacement reads the
			// body into memory. An even length stays unknown, and the
			// body is changed as a stream.
			req.ContentLength = int64(len(reqBody))
		}
		req.Header[hname] = []string{expand(hvalue)}
		inj := NewInjectorWith(store, custom)
		m, err := inj.Prepare(req, sb, host, tls)
		if err != nil {
			return
		}
		if m != nil {
			if !errors.Is(m, ErrMisuse) || m.Where == "" {
				t.Fatalf("bad misuse %+v", m)
			}
			if m.Custom != (m.Service == "tok") {
				t.Fatalf("misuse %+v: Custom does not match the service", m)
			}
			return
		}
		out, err := io.ReadAll(req.Body)
		if err != nil {
			if !errors.Is(err, ErrMisuse) {
				t.Fatalf("body err = %v", err)
			}
			return
		}
		if req.ContentLength > 0 && req.ContentLength != int64(len(out)) {
			t.Fatalf("ContentLength %d, body %d bytes", req.ContentLength, len(out))
		}
		// A body that passes has no placeholder of a binding that does not
		// own the host.
		h, port := splitRequestHost(host)
		// When github and copilot both own the host, exactly one of them
		// writes Authorization: github when the guest header has its
		// placeholder, else copilot when the guest header has its
		// placeholder, else github, which is first in the binding order.
		if tls && compiled["github"].matchHost(h, port) && compiled["copilot"].matchHost(h, port) {
			want := "Bearer " + allSecrets()["github"]
			if strings.EqualFold(hname, "authorization") {
				hv := expand(hvalue)
				switch {
				case strings.Contains(hv, "ghp_sandpitGGGG") || strings.Contains(basicAuth(hv), "ghp_sandpitGGGG"):
				case strings.Contains(hv, copilotPh) || strings.Contains(basicAuth(hv), copilotPh):
					want = "Bearer " + copilotReal
				}
			}
			if got := req.Header.Values("Authorization"); len(got) != 1 || got[0] != want {
				t.Fatalf("two owners: Authorization %q, want %q", got, want)
			}
		}
		customOwns := false
		for _, b := range sb.Bindings {
			var owns bool
			if b.Custom {
				_, cs, ok := customBinding(custom, sb.Name, b)
				owns = tls && ok && cs.matchHost(h, port)
				customOwns = owns
			} else {
				owns = tls && compiled[b.Service].matchHost(h, port)
			}
			if owns {
				continue
			}
			if bytes.Contains(out, []byte(b.Placeholder)) {
				t.Fatalf("body to %q passed with the placeholder of %s", host, b.Service)
			}
		}
		// The owner host gets the value in place of the placeholder in
		// the headers, the query and a body with no content coding.
		if customOwns {
			for _, vs := range req.Header {
				for _, v := range vs {
					if strings.Contains(v, customPh) || strings.Contains(basicAuth(v), customPh) {
						t.Fatalf("header %q keeps the custom placeholder", v)
					}
				}
			}
			for _, part := range strings.Split(req.URL.RawQuery, "&") {
				k, v, _ := strings.Cut(part, "=")
				for _, x := range []string{k, v} {
					if d, err := url.QueryUnescape(x); err == nil && strings.Contains(d, customPh) {
						t.Fatalf("query %q keeps the custom placeholder", req.URL.RawQuery)
					}
				}
			}
			if identityBody(req.Header) && bytes.Contains(out, []byte(customPh)) {
				t.Fatal("the body keeps the custom placeholder")
			}
		}
	})
}

func TestMisuseHostNameCase(t *testing.T) {
	inj := NewInjector(newTestStore(t, allSecrets()))
	sb := newTestSandbox(t)
	h := strings.ToLower(placeholder(sb, "openai")) + ".evil.example"
	req := newRequest(t, "GET", "https://"+h+"/", "")
	m, err := inj.Prepare(req, sb, h, true)
	if err != nil || m == nil || m.Where != "url" || m.Service != "openai" {
		t.Fatalf("Prepare = %+v, %v", m, err)
	}
}

// TestBodyMisuseThroughTransport checks that a body misuse stops a real
// round trip, and that the transport error still wraps ErrMisuse, so that
// the proxy can report it.
func TestBodyMisuseThroughTransport(t *testing.T) {
	got := make(chan []byte, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- b
	}))
	defer srv.Close()
	inj := NewInjector(newTestStore(t, allSecrets()))
	sb := newTestSandbox(t)
	ph := placeholder(sb, "anthropic")
	body := strings.Repeat("x", 100000) + ph + "tail"
	for _, chunked := range []bool{false, true} {
		req := newRequest(t, "POST", srv.URL+"/upload", body)
		if chunked {
			req.ContentLength = -1
			req.Body = io.NopCloser(strings.NewReader(body))
			req.GetBody = nil
		}
		host := strings.TrimPrefix(srv.URL, "http://")
		if m, err := inj.Prepare(req, sb, host, false); err != nil || m != nil {
			t.Fatalf("Prepare = %v, %v", m, err)
		}
		resp, err := srv.Client().Transport.RoundTrip(req)
		if err == nil {
			resp.Body.Close()
			t.Fatalf("chunked %v: round trip worked", chunked)
		}
		if !errors.Is(err, ErrMisuse) {
			t.Fatalf("chunked %v: err = %v, want ErrMisuse", chunked, err)
		}
		var mu *Misuse
		if !errors.As(err, &mu) || mu.Where != "body" || mu.Service != "anthropic" {
			t.Fatalf("chunked %v: misuse = %+v", chunked, mu)
		}
		select {
		case b := <-got:
			if bytes.Contains(b, []byte(ph)) {
				t.Fatal("the server got the placeholder")
			}
		default:
		}
	}
}

type rwc struct {
	io.Reader
	io.Writer
}

func (rwc) Close() error { return nil }

func TestScrubResponseUpgrade(t *testing.T) {
	inj := NewInjector(newTestStore(t, allSecrets()))
	sb := newTestSandbox(t)
	body := rwc{Reader: strings.NewReader(""), Writer: io.Discard}
	resp := &http.Response{StatusCode: http.StatusSwitchingProtocols, Header: http.Header{"X": {realXAI}}, Body: body}
	inj.ScrubResponse(resp, sb)
	if _, ok := resp.Body.(io.ReadWriteCloser); !ok {
		t.Fatal("the upgraded body lost its Write method")
	}
	if resp.Header.Get("X") != placeholder(sb, "xai") {
		t.Error("header not scrubbed")
	}
}
