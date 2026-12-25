package credentials

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

const (
	// realKit is the value of the test kit credential acme-token.
	realKit = "kit-REAL-acme-0123456789"
	// realKitBasic is the value of the test kit credential acme-basic.
	realKitBasic = "kit-REAL-basic-abcdefgh"
)

var kitPlaceholderRE = regexp.MustCompile(`^sandpit-kit-[A-Za-z0-9]{32}$`)

// kitAPIKey returns a credential request for service in phases with the
// API key k.
func kitAPIKey(service string, k spec.APIKey, phases ...string) spec.Credential {
	return spec.Credential{Service: service, Phase: spec.Phases(phases), APIKey: &k}
}

// TestServiceFromKit checks the mapping of a credential request to the
// Service of its binding.
func TestServiceFromKit(t *testing.T) {
	tests := []struct {
		name  string
		c     spec.Credential
		phase string
		want  Service
	}{
		{
			name:  "header with no format",
			c:     kitAPIKey("acme-token", spec.APIKey{Name: "ACME_TOKEN", Inject: []spec.Inject{{Domain: "API.Example.com", Header: "X-Api-Key"}}}, "runtime"),
			phase: "runtime",
			want: Service{Name: "kit:acme-token", EnvVars: []string{"ACME_TOKEN"}, Hosts: []string{"api.example.com"},
				Inject:       []InjectRule{{Hosts: []string{"api.example.com"}, Kind: InjectHeader, Header: "X-Api-Key"}},
				OwnedHeaders: []string{"x-api-key"}},
		},
		{
			name:  "header with the format %s",
			c:     kitAPIKey("acme-token", spec.APIKey{Name: "ACME_TOKEN", Inject: []spec.Inject{{Domain: "api.example.com", Header: "X-Api-Key", Format: "%s"}}}, "install", "runtime"),
			phase: "install",
			want: Service{Name: "kit:acme-token", EnvVars: []string{"ACME_TOKEN"}, Hosts: []string{"api.example.com"},
				Inject:       []InjectRule{{Hosts: []string{"api.example.com"}, Kind: InjectHeader, Header: "X-Api-Key"}},
				OwnedHeaders: []string{"x-api-key"}},
		},
		{
			name: "header with a format",
			c: kitAPIKey("acme-token", spec.APIKey{Name: "ACME_TOKEN", Inject: []spec.Inject{
				{Domain: "api.example.com", Header: "Authorization", Format: "Bearer %s"},
				{Domain: "*.example.net:8443", Header: "authorization", Format: "token %s %%"},
			}}, "runtime"),
			phase: "runtime",
			want: Service{Name: "kit:acme-token", EnvVars: []string{"ACME_TOKEN"}, Hosts: []string{"api.example.com", "*.example.net:8443"},
				Inject: []InjectRule{
					{Hosts: []string{"api.example.com"}, Kind: InjectFormat, Header: "Authorization", Format: "Bearer %s"},
					{Hosts: []string{"*.example.net:8443"}, Kind: InjectFormat, Header: "authorization", Format: "token %s %%"},
				},
				OwnedHeaders: []string{"authorization"}},
		},
		{
			name:  "basic scheme, inject only",
			c:     kitAPIKey("acme-basic", spec.APIKey{Inject: []spec.Inject{{Domain: "git.example.org", Scheme: "basic", Username: "x-access-token"}}}, "install"),
			phase: "install",
			want: Service{Name: "kit:acme-basic", Hosts: []string{"git.example.org"},
				Inject:       []InjectRule{{Hosts: []string{"git.example.org"}, Kind: InjectBasicPassword, BasicUser: "x-access-token"}},
				OwnedHeaders: []string{"authorization"}},
		},
		{
			name:  "basic scheme with no username",
			c:     kitAPIKey("acme-basic", spec.APIKey{Name: "GIT_PASS", Inject: []spec.Inject{{Domain: "**.example.org", Scheme: "basic"}}}, "runtime"),
			phase: "runtime",
			want: Service{Name: "kit:acme-basic", EnvVars: []string{"GIT_PASS"}, Hosts: []string{"**.example.org"},
				Inject:       []InjectRule{{Hosts: []string{"**.example.org"}, Kind: InjectBasicPassword}},
				OwnedHeaders: []string{"authorization"}},
		},
		{
			name:  "name only",
			c:     kitAPIKey("acme-token", spec.APIKey{Name: "acme_token", ProxyManaged: true}, "runtime"),
			phase: "runtime",
			want:  Service{Name: "kit:acme-token", EnvVars: []string{"acme_token"}, Hosts: []string{}, Inject: []InjectRule{}, OwnedHeaders: []string{}},
		},
		{
			name:  "IP address",
			c:     kitAPIKey("acme-token", spec.APIKey{Inject: []spec.Inject{{Domain: "10.0.0.7:8080", Header: "X-Key"}}}, "runtime"),
			phase: "runtime",
			want: Service{Name: "kit:acme-token", Hosts: []string{"10.0.0.7:8080"},
				Inject:       []InjectRule{{Hosts: []string{"10.0.0.7:8080"}, Kind: InjectHeader, Header: "X-Key"}},
				OwnedHeaders: []string{"x-key"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ServiceFromKit("registry.example/acme:1", tt.c, tt.phase)
			if err != nil {
				t.Fatal(err)
			}
			want := tt.want
			want.PlaceholderFormat, want.Phase, want.available = KitPlaceholderFormat, 4, true
			if want.EnvVars == nil {
				want.EnvVars = got.EnvVars
				if len(got.EnvVars) != 0 {
					t.Errorf("EnvVars = %q, want none", got.EnvVars)
				}
			}
			gj, _ := json.Marshal(got)
			wj, _ := json.Marshal(want)
			if string(gj) != string(wj) || got.available != want.available {
				t.Errorf("got  %s\nwant %s", gj, wj)
			}
			if _, err := compileKit(got); err != nil {
				t.Errorf("compileKit: %v", err)
			}
		})
	}
}

// TestServiceFromKitErrors checks the requests that ServiceFromKit
// refuses, and that no error text has a domain, a header, a format or a
// user name of the request.
func TestServiceFromKitErrors(t *testing.T) {
	const mark = "zqmark"
	inj := func(i spec.Inject) spec.Credential {
		return kitAPIKey("acme-token", spec.APIKey{Name: "ACME", Inject: []spec.Inject{i}}, "runtime")
	}
	many := make([]spec.Inject, maxKitInject+1)
	for i := range many {
		many[i] = spec.Inject{Domain: "h" + string(rune('a'+i%26)) + strings.Repeat("x", i/26) + ".example.com", Header: "X-Key"}
	}
	tests := []struct {
		name  string
		c     spec.Credential
		phase string
		oauth bool
	}{
		{name: "service not valid", c: kitAPIKey("kit:acme", spec.APIKey{Name: "A"}, "runtime"), phase: "runtime"},
		{name: "empty service", c: kitAPIKey("", spec.APIKey{Name: "A"}, "runtime"), phase: "runtime"},
		{name: "phase not valid", c: kitAPIKey("acme-token", spec.APIKey{Name: "A"}, "runtime"), phase: "start"},
		{name: "phase not asked", c: kitAPIKey("acme-token", spec.APIKey{Name: "A"}, "install"), phase: "runtime"},
		{name: "oauth passthrough", c: spec.Credential{Service: "acme-token", Phase: spec.Phases{"runtime"}, OAuth: &spec.OAuth{Passthrough: true}}, phase: "runtime", oauth: true},
		{name: "oauth sentinel not valid", c: spec.Credential{Service: "acme-token", Phase: spec.Phases{"runtime"}, OAuth: &spec.OAuth{
			Sentinels: &spec.Sentinels{AccessToken: mark + " x"},
		}}, phase: "runtime"},
		{name: "oauth resource host not valid", c: spec.Credential{Service: "acme-token", Phase: spec.Phases{"runtime"}, OAuth: &spec.OAuth{
			ResourceHosts: []string{"*." + mark},
		}}, phase: "runtime"},
		{name: "oauth token endpoint with no path on a resource host", c: spec.Credential{Service: "acme-token", Phase: spec.Phases{"runtime"}, OAuth: &spec.OAuth{
			TokenEndpoint: &spec.TokenEndpoint{Host: mark + ".example.com"},
			ResourceHosts: []string{mark + ".example.com"},
		}}, phase: "runtime"},
		{name: "no apiKey", c: spec.Credential{Service: "acme-token", Phase: spec.Phases{"runtime"}}, phase: "runtime"},
		{name: "no name and no inject", c: kitAPIKey("acme-token", spec.APIKey{}, "runtime"), phase: "runtime"},
		{name: "reserved variable", c: kitAPIKey("acme-token", spec.APIKey{Name: "PATH"}, "runtime"), phase: "runtime"},
		{name: "reserved variable in lower case", c: kitAPIKey("acme-token", spec.APIKey{Name: "https_proxy"}, "runtime"), phase: "runtime"},
		{name: "guest variable", c: kitAPIKey("acme-token", spec.APIKey{Name: "HOSTNAME"}, "runtime"), phase: "runtime"},
		{name: "Sandpit variable", c: kitAPIKey("acme-token", spec.APIKey{Name: "Sandpit_" + mark}, "runtime"), phase: "runtime"},
		{name: "loader variable", c: kitAPIKey("acme-token", spec.APIKey{Name: "LD_PRELOAD"}, "runtime"), phase: "runtime"},
		{name: "variable with a digit first", c: kitAPIKey("acme-token", spec.APIKey{Name: "1ACME"}, "runtime"), phase: "runtime"},
		{name: "variable with a dash", c: kitAPIKey("acme-token", spec.APIKey{Name: "ACME-" + mark}, "runtime"), phase: "runtime"},
		{name: "variable too long", c: kitAPIKey("acme-token", spec.APIKey{Name: strings.Repeat("A", maxKitEnvName+1)}, "runtime"), phase: "runtime"},
		{name: "too many rules", c: kitAPIKey("acme-token", spec.APIKey{Inject: many}, "runtime"), phase: "runtime"},
		{name: "all hosts", c: inj(spec.Inject{Domain: "*", Header: "X-" + mark}), phase: "runtime"},
		{name: "all hosts, two stars", c: inj(spec.Inject{Domain: "**", Header: "X-" + mark}), phase: "runtime"},
		{name: "top-level domain", c: inj(spec.Inject{Domain: "*." + mark, Header: "X-Key"}), phase: "runtime"},
		{name: "star in the middle", c: inj(spec.Inject{Domain: "api.*." + mark + ".com", Header: "X-Key"}), phase: "runtime"},
		{name: "dot at the end", c: inj(spec.Inject{Domain: mark + ".example.com.", Header: "X-Key"}), phase: "runtime"},
		{name: "dot before the port", c: inj(spec.Inject{Domain: mark + ".example.com.:443", Header: "X-Key"}), phase: "runtime"},
		{name: "domain with a space", c: inj(spec.Inject{Domain: mark + " example.com", Header: "X-Key"}), phase: "runtime"},
		{name: "domain with a path", c: inj(spec.Inject{Domain: mark + ".example.com/x", Header: "X-Key"}), phase: "runtime"},
		{name: "empty domain", c: inj(spec.Inject{Header: "X-" + mark}), phase: "runtime"},
		{name: "same domain two times", c: kitAPIKey("acme-token", spec.APIKey{Inject: []spec.Inject{
			{Domain: mark + ".example.com", Header: "X-A"}, {Domain: strings.ToUpper(mark) + ".example.com", Header: "X-B"},
		}}, "runtime"), phase: "runtime"},
		{name: "basic and header", c: inj(spec.Inject{Domain: "a.example.com", Scheme: "basic", Header: "X-" + mark}), phase: "runtime"},
		{name: "basic and format", c: inj(spec.Inject{Domain: "a.example.com", Scheme: "basic", Format: mark + " %s"}), phase: "runtime"},
		{name: "other scheme", c: inj(spec.Inject{Domain: "a.example.com", Scheme: "bearer-" + mark}), phase: "runtime"},
		{name: "username without basic", c: inj(spec.Inject{Domain: "a.example.com", Header: "X-Key", Username: mark}), phase: "runtime"},
		{name: "username with a colon", c: inj(spec.Inject{Domain: "a.example.com", Scheme: "basic", Username: mark + ":x"}), phase: "runtime"},
		{name: "username with a control character", c: inj(spec.Inject{Domain: "a.example.com", Scheme: "basic", Username: mark + "\n"}), phase: "runtime"},
		{name: "no header and no scheme", c: inj(spec.Inject{Domain: mark + ".example.com"}), phase: "runtime"},
		{name: "header not valid", c: inj(spec.Inject{Domain: "a.example.com", Header: "X " + mark}), phase: "runtime"},
		{name: "host header", c: inj(spec.Inject{Domain: "a.example.com", Header: "Host"}), phase: "runtime"},
		{name: "content length header", c: inj(spec.Inject{Domain: "a.example.com", Header: "content-length"}), phase: "runtime"},
		{name: "proxy header", c: inj(spec.Inject{Domain: "a.example.com", Header: "Proxy-Authorization"}), phase: "runtime"},
		{name: "header too long", c: inj(spec.Inject{Domain: "a.example.com", Header: strings.Repeat("X", maxKitHeader+1)}), phase: "runtime"},
		{name: "format with two values", c: inj(spec.Inject{Domain: "a.example.com", Header: "X-Key", Format: mark + " %s %s"}), phase: "runtime"},
		{name: "format with no value", c: inj(spec.Inject{Domain: "a.example.com", Header: "X-Key", Format: mark + " %%s"}), phase: "runtime"},
		{name: "format with another verb", c: inj(spec.Inject{Domain: "a.example.com", Header: "X-Key", Format: mark + " %s %d"}), phase: "runtime"},
		{name: "format with a percent at the end", c: inj(spec.Inject{Domain: "a.example.com", Header: "X-Key", Format: mark + " %s %"}), phase: "runtime"},
		{name: "format with a new line", c: inj(spec.Inject{Domain: "a.example.com", Header: "X-Key", Format: mark + "\n%s"}), phase: "runtime"},
		{name: "format too long", c: inj(spec.Inject{Domain: "a.example.com", Header: "X-Key", Format: mark + strings.Repeat("x", maxKitFormat) + "%s"}), phase: "runtime"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ServiceFromKit("registry.example/acme:1", tt.c, tt.phase)
			if err == nil {
				t.Fatal("no error")
			}
			if errors.Is(err, ErrKitOAuth) != tt.oauth {
				t.Errorf("errors.Is(err, ErrKitOAuth) = %v", !tt.oauth)
			}
			if strings.Contains(strings.ToLower(err.Error()), mark) {
				t.Errorf("the error has a value of the request: %v", err)
			}
		})
	}
}

// TestServiceFromKitText checks that a kit reference with control
// characters does not reach the error text.
func TestServiceFromKitText(t *testing.T) {
	_, err := ServiceFromKit("bad\x1b[31mkit\n", kitAPIKey("acme-token", spec.APIKey{}, "runtime"), "runtime")
	if err == nil || strings.ContainsAny(err.Error(), "\x1b\n") || !strings.Contains(err.Error(), "the credential acme-token of kit bad[31mkit") {
		t.Errorf("err = %q", err)
	}
	_, err = ServiceFromKit(strings.Repeat("k", 1000), kitAPIKey("acme-token", spec.APIKey{}, "runtime"), "runtime")
	if err == nil || len(err.Error()) > maxKitText+200 {
		t.Errorf("err = %q", err)
	}
}

// TestRenderKitFormat checks the header values of formats. The value is
// never read as a format.
func TestRenderKitFormat(t *testing.T) {
	tests := []struct{ f, v, want string }{
		{"Bearer %s", "abc", "Bearer abc"},
		{"%s", "abc", "abc"},
		{"token=%s; 100%%", "abc", "token=abc; 100%"},
		{"%%%s%%", "abc", "%abc%"},
		{"Bearer %s", "a%sb%%c%d", "Bearer a%sb%%c%d"},
	}
	for _, tt := range tests {
		if got := renderKitFormat(tt.f, tt.v); got != tt.want {
			t.Errorf("renderKitFormat(%q, %q) = %q, want %q", tt.f, tt.v, got, tt.want)
		}
		if !validKitFormat(tt.f) {
			t.Errorf("validKitFormat(%q) = false", tt.f)
		}
	}
}

// kitSetup returns a sandbox with the phase 1 services and the kit
// bindings acme-token and acme-basic, the store with their values, and an
// injector. Nothing is active.
func kitSetup(t *testing.T) (*Sandbox, secrets.Store, *Injector) {
	t.Helper()
	store := newTestStore(t, allSecrets())
	if err := store.Set(secrets.ScopeGlobal, "acme-token", []byte(" "+realKit+"\n")); err != nil {
		t.Fatal(err)
	}
	if err := store.Set(secrets.ScopeGlobal, "acme-basic", []byte(realKitBasic)); err != nil {
		t.Fatal(err)
	}
	sb := newTestSandbox(t)
	changed, err := sb.EnsureKit([]string{"acme-token", "acme-basic"})
	if err != nil || !changed {
		t.Fatalf("EnsureKit = %v, %v", changed, err)
	}
	return sb, store, NewInjector(store)
}

// kitDefs returns the definitions of acme-token and acme-basic in phase.
func kitDefs(t *testing.T, phase string) []Service {
	t.Helper()
	tok, err := ServiceFromKit("acme", kitAPIKey("acme-token", spec.APIKey{Name: "ACME_TOKEN", Inject: []spec.Inject{
		{Domain: "api.example.com", Header: "Authorization", Format: "Bearer %s"},
		{Domain: "up.example.com", Header: "X-Upload-Key"},
	}}, phase), phase)
	if err != nil {
		t.Fatal(err)
	}
	basic, err := ServiceFromKit("acme", kitAPIKey("acme-basic", spec.APIKey{Inject: []spec.Inject{
		{Domain: "git.example.org", Scheme: "basic", Username: "x-access-token"},
	}}, phase), phase)
	if err != nil {
		t.Fatal(err)
	}
	return []Service{tok, basic}
}

func kitPh(t *testing.T, sb *Sandbox, service string) string {
	t.Helper()
	p, ok := sb.KitPlaceholder(service)
	if !ok || !kitPlaceholderRE.MatchString(p) {
		t.Fatalf("KitPlaceholder(%s) = %q, %v", service, p, ok)
	}
	return p
}

// TestKitInject checks the injection of active kit bindings.
func TestKitInject(t *testing.T) {
	sb, _, inj := kitSetup(t)
	ph, bph := kitPh(t, sb, "acme-token"), kitPh(t, sb, "acme-basic")
	if err := sb.ActivateKit(kitDefs(t, "runtime")); err != nil {
		t.Fatal(err)
	}

	// The format rule.
	r := guestRequest(t, "GET", "/v1", [][2]string{{"Authorization", "Bearer " + ph}, {"X-Upload-Key", "keep"}}, "", "api.example.com:443")
	prepareOK(t, inj, r, sb, "api.example.com:443")
	if got := r.Header.Get("Authorization"); got != "Bearer "+realKit {
		t.Errorf("Authorization = %q", got)
	}
	// The header of the rule of another host stays.
	if got := r.Header.Get("X-Upload-Key"); got != "keep" {
		t.Errorf("X-Upload-Key = %q", got)
	}

	// The header rule. A request with no placeholder gets the value too.
	r = guestRequest(t, "PUT", "/f", [][2]string{{"X-Upload-Key", "guest"}, {"Authorization", "Bearer other"}}, "", "up.example.com:443")
	prepareOK(t, inj, r, sb, "up.example.com:443")
	if got := r.Header.Get("X-Upload-Key"); got != realKit {
		t.Errorf("X-Upload-Key = %q", got)
	}
	if got := r.Header.Get("Authorization"); got != "Bearer other" {
		t.Errorf("Authorization = %q", got)
	}

	// The basic scheme.
	r = guestRequest(t, "GET", "/repo.git/info/refs", [][2]string{{"Authorization", "Basic " + base64.StdEncoding.EncodeToString([]byte("x:"+bph))}}, "", "git.example.org:443")
	prepareOK(t, inj, r, sb, "git.example.org:443")
	if got, want := r.Header.Get("Authorization"), "Basic "+base64.StdEncoding.EncodeToString([]byte("x-access-token:"+realKitBasic)); got != want {
		t.Errorf("Authorization = %q, want %q", got, want)
	}

	// Bound: the active hosts with a value.
	for host, want := range map[string]bool{
		"api.example.com:443": true, "up.example.com": true, "git.example.org:443": true,
		"example.com:443": false, "other.example.org:443": false,
	} {
		if got := inj.Bound(sb, host); got != want {
			t.Errorf("Bound(%s) = %v, want %v", host, got, want)
		}
	}

	// The placeholder or the value to another host is a misuse.
	for _, v := range []string{ph, realKit, bph, realKitBasic} {
		r = guestRequest(t, "GET", "/", [][2]string{{"X-Leak", v}}, "", "example.net:443")
		m, err := inj.Prepare(r, sb, "example.net:443", true)
		if err != nil || m == nil || !strings.HasPrefix(m.Service, KitPrefix) {
			t.Errorf("misuse of %q: %+v, %v", v[:8], m, err)
		}
	}
	// A plain HTTP request to a bound host has no owner.
	r = guestRequest(t, "GET", "/", [][2]string{{"Authorization", "Bearer " + ph}}, "", "api.example.com:80")
	if m, err := inj.Prepare(r, sb, "api.example.com:80", false); err != nil || m == nil || m.Service != "kit:acme-token" || m.Real {
		t.Errorf("plain HTTP: %+v, %v", m, err)
	}
	// The value of the basic credential is a misuse at the host of the
	// other credential.
	r = guestRequest(t, "GET", "/", [][2]string{{"X-Leak", bph}}, "", "api.example.com:443")
	if m, err := inj.Prepare(r, sb, "api.example.com:443", true); err != nil || m == nil || m.Service != "kit:acme-basic" {
		t.Errorf("basic placeholder to the token host: %+v, %v", m, err)
	}
}

// TestKitPhases checks that only the bindings of the current phase are
// active, and that the copies of a sandbox share the activation.
func TestKitPhases(t *testing.T) {
	sb, _, inj := kitSetup(t)
	ph := kitPh(t, sb, "acme-token")
	cp := &Sandbox{Name: sb.Name, Bindings: slices.Clone(sb.Bindings)}
	req := func() *http.Request {
		return guestRequest(t, "GET", "/", [][2]string{{"Authorization", "Bearer " + ph}}, "", "api.example.com:443")
	}

	// Inactive: the placeholder is a misuse at each host.
	if sb.KitActive("acme-token") || inj.Bound(cp, "api.example.com:443") {
		t.Fatal("a new binding is active")
	}
	if m, err := inj.Prepare(req(), cp, "api.example.com:443", true); err != nil || m == nil {
		t.Errorf("inactive binding: %+v, %v", m, err)
	}

	// The install phase asks only for acme-token.
	defs := kitDefs(t, "install")
	if err := sb.ActivateKit(defs[:1]); err != nil {
		t.Fatal(err)
	}
	if !cp.KitActive("acme-token") || cp.KitActive("acme-basic") {
		t.Error("the copy does not share the activation")
	}
	r := req()
	prepareOK(t, inj, r, cp, "api.example.com:443")
	if r.Header.Get("Authorization") != "Bearer "+realKit {
		t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
	}
	if inj.Bound(cp, "git.example.org:443") {
		t.Error("an inactive binding binds a host")
	}

	// The runtime phase asks only for acme-basic: acme-token stops.
	if err := sb.ActivateKit(kitDefs(t, "runtime")[1:]); err != nil {
		t.Fatal(err)
	}
	if cp.KitActive("acme-token") || !cp.KitActive("acme-basic") {
		t.Error("the runtime phase did not change the activation")
	}
	if m, err := inj.Prepare(req(), cp, "api.example.com:443", true); err != nil || m == nil || m.Service != "kit:acme-token" {
		t.Errorf("install credential at run time: %+v, %v", m, err)
	}

	// DeactivateKit stops all.
	sb.DeactivateKit()
	if cp.KitActive("acme-basic") || inj.Bound(cp, "git.example.org:443") {
		t.Error("DeactivateKit left a binding active")
	}
}

// TestKitNoValue checks a binding with no usable value.
func TestKitNoValue(t *testing.T) {
	sb, store, inj := kitSetup(t)
	ph := kitPh(t, sb, "acme-token")
	if err := sb.ActivateKit(kitDefs(t, "runtime")); err != nil {
		t.Fatal(err)
	}
	// A value that is too short counts as missing.
	if err := store.Set(secrets.ScopeGlobal, "acme-token", []byte(" 1234567 ")); err != nil {
		t.Fatal(err)
	}
	if ok, err := HasKitValue(store, sb.Name, "acme-token"); ok || err != nil {
		t.Errorf("HasKitValue = %v, %v", ok, err)
	}
	if inj.Bound(sb, "api.example.com:443") {
		t.Error("Bound with no value")
	}
	// The request goes as the guest made it.
	r := guestRequest(t, "GET", "/", [][2]string{{"Authorization", "Bearer " + ph}}, "", "api.example.com:443")
	prepareOK(t, inj, r, sb, "api.example.com:443")
	if r.Header.Get("Authorization") != "Bearer "+ph {
		t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
	}
	// The sandbox scope comes before the global scope.
	if err := store.Set(sb.Name, "acme-token", []byte("kit-LOCAL-0123456789")); err != nil {
		t.Fatal(err)
	}
	if ok, err := HasKitValue(store, sb.Name, "acme-token"); !ok || err != nil {
		t.Errorf("HasKitValue = %v, %v", ok, err)
	}
	r = guestRequest(t, "GET", "/", [][2]string{{"Authorization", "Bearer " + ph}}, "", "api.example.com:443")
	prepareOK(t, inj, r, sb, "api.example.com:443")
	if r.Header.Get("Authorization") != "Bearer kit-LOCAL-0123456789" {
		t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
	}
	if ok, err := HasKitValue(store, sb.Name, "missing"); ok || err != nil {
		t.Errorf("HasKitValue(missing) = %v, %v", ok, err)
	}
	if ok, err := HasKitValue(store, sb.Name, "kit:bad"); ok || err != nil {
		t.Errorf("HasKitValue(kit:bad) = %v, %v", ok, err)
	}
}

// TestKitBuiltinValue checks a kit credential with the name of a built-in
// service: an API key works, but an OAuth record or an AWS key counts as
// missing, so a kit never gets a refresh token or the parts of a key.
func TestKitBuiltinValue(t *testing.T) {
	store := newTestStore(t, allSecrets())
	sb := newTestSandbox(t)
	if ok, err := HasKitValue(store, sb.Name, "anthropic"); !ok || err != nil {
		t.Errorf("HasKitValue(anthropic API key) = %v, %v", ok, err)
	}
	if err := store.Set(sb.Name, "anthropic", encodeToken(t, anthropicToken(time.Now().Add(time.Hour)))); err != nil {
		t.Fatal(err)
	}
	if ok, err := HasKitValue(store, sb.Name, "anthropic"); ok || err != nil {
		t.Errorf("HasKitValue(anthropic OAuth record) = %v, %v", ok, err)
	}
	aws, err := EncodeAWSSecret(AWSSecret{AccessKeyID: "AKIAKITTEST000000000", SecretAccessKey: "kit-aws-secret-0123456789abcdef"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(secrets.ScopeGlobal, "aws", aws); err != nil {
		t.Fatal(err)
	}
	if ok, err := HasKitValue(store, sb.Name, "aws"); ok || err != nil {
		t.Errorf("HasKitValue(aws) = %v, %v", ok, err)
	}

	// The proxy writes no value for the OAuth record.
	if _, err := sb.EnsureKit([]string{"anthropic"}); err != nil {
		t.Fatal(err)
	}
	def, err := ServiceFromKit("acme", kitAPIKey("anthropic", spec.APIKey{Name: "KIT_ANTHROPIC", Inject: []spec.Inject{
		{Domain: "api.example.com", Header: "X-Api-Key"},
	}}, "runtime"), "runtime")
	if err != nil {
		t.Fatal(err)
	}
	if err := sb.ActivateKit([]Service{def}); err != nil {
		t.Fatal(err)
	}
	ph, ok := sb.KitPlaceholder("anthropic")
	if !ok {
		t.Fatal("no placeholder")
	}
	inj := NewInjector(store)
	r := guestRequest(t, "GET", "/", [][2]string{{"X-Api-Key", ph}}, "", "api.example.com:443")
	prepareOK(t, inj, r, sb, "api.example.com:443")
	if got := r.Header.Get("X-Api-Key"); got != ph {
		t.Errorf("X-Api-Key = %q", got)
	}
}

// TestKitScrubAndRedact checks that the proxy removes the value of a kit
// credential from responses, logs and errors, also when the binding is
// inactive.
func TestKitScrubAndRedact(t *testing.T) {
	sb, _, inj := kitSetup(t)
	ph := kitPh(t, sb, "acme-token")
	for _, active := range []bool{false, true} {
		if active {
			if err := sb.ActivateKit(kitDefs(t, "runtime")); err != nil {
				t.Fatal(err)
			}
		}
		vals, err := inj.Load(sb)
		if err != nil {
			t.Fatal(err)
		}
		body := "a " + realKit + " b"
		resp := &http.Response{StatusCode: 200, ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{"X-Echo": {realKit}},
			Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}
		vals.ScrubResponse(resp)
		got, _ := io.ReadAll(resp.Body)
		if string(got) != "a "+ph+" b" || resp.Header.Get("X-Echo") != ph {
			t.Errorf("active %v: scrubbed body %q, header %q", active, got, resp.Header.Get("X-Echo"))
		}
		for _, s := range []string{"x " + ph + " y", "x " + realKit, "x " + realKitBasic} {
			if r := vals.Redact(s); strings.Contains(r, ph) || strings.Contains(r, realKit) || strings.Contains(r, realKitBasic) {
				t.Errorf("active %v: Redact = %q", active, r)
			}
		}
		sc := vals.Scrubber()
		if out := sc.String("v=" + realKit); strings.Contains(out, realKit) {
			t.Errorf("active %v: Scrubber = %q", active, out)
		}
	}
}

// TestKitShadowsCustom checks that a kit binding shadows a custom secret
// binding with the name of its secret: the custom secret owns no host in
// the sandbox, so its placeholder cannot carry the value around the
// phases of the kits.
func TestKitShadowsCustom(t *testing.T) {
	store := newTestStore(t, allSecrets())
	if err := store.Set(secrets.ScopeGlobal, "acme-token", []byte(realKit)); err != nil {
		t.Fatal(err)
	}
	cs, err := OpenCustomStore("")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cs.Put(Custom{Scope: secrets.ScopeGlobal, Name: "acme-token", Hosts: []string{"api.example.com"}, Env: []string{"ACME_CUSTOM"}, Prefix: DefaultCustomPrefix}); err != nil {
		t.Fatal(err)
	}
	sb := newTestSandbox(t)
	if !sb.EnsureCustom(cs) {
		t.Fatal("EnsureCustom added no binding")
	}
	cph := customPlaceholder(t, sb, "acme-token")
	inj := NewInjectorWith(store, cs)
	req := func(k, v string) *http.Request {
		return guestRequest(t, "GET", "/", [][2]string{{k, v}}, "", "api.example.com:443")
	}

	// With no kit binding, the custom secret works.
	r := req("X-Custom", cph)
	prepareOK(t, inj, r, sb, "api.example.com:443")
	if r.Header.Get("X-Custom") != realKit || !inj.Bound(sb, "api.example.com:443") {
		t.Fatal("the custom secret does not work with no kit binding")
	}

	// An inactive kit binding: no binding owns the host, and the custom
	// placeholder is a misuse.
	if _, err := sb.EnsureKit([]string{"acme-token"}); err != nil {
		t.Fatal(err)
	}
	if inj.Bound(sb, "api.example.com:443") {
		t.Error("a shadowed custom secret binds its host")
	}
	m, err := inj.Prepare(req("X-Custom", cph), sb, "api.example.com:443", true)
	if err != nil || m == nil || m.Service != "acme-token" || !m.Custom {
		t.Errorf("custom placeholder with an inactive kit binding: %+v, %v", m, err)
	}

	// An active kit binding writes the value only by its own rule. The
	// custom placeholder stays a misuse.
	def, err := ServiceFromKit("acme", kitAPIKey("acme-token", spec.APIKey{Name: "ACME_TOKEN", Inject: []spec.Inject{
		{Domain: "api.example.com", Header: "X-Api-Key"},
	}}, "runtime"), "runtime")
	if err != nil {
		t.Fatal(err)
	}
	if err := sb.ActivateKit([]Service{def}); err != nil {
		t.Fatal(err)
	}
	if !inj.Bound(sb, "api.example.com:443") {
		t.Error("the active kit binding does not bind its host")
	}
	if m, err := inj.Prepare(req("X-Custom", cph), sb, "api.example.com:443", true); err != nil || m == nil || m.Service != "acme-token" {
		t.Errorf("custom placeholder with an active kit binding: %+v, %v", m, err)
	}
	r = req("X-Api-Key", kitPh(t, sb, "acme-token"))
	prepareOK(t, inj, r, sb, "api.example.com:443")
	if r.Header.Get("X-Api-Key") != realKit {
		t.Error("the kit binding did not write its value")
	}

	// The value stays out of responses and records.
	vals, err := inj.Load(sb)
	if err != nil {
		t.Fatal(err)
	}
	if out := vals.Redact("v=" + realKit + " p=" + cph); strings.Contains(out, realKit) || strings.Contains(out, cph) {
		t.Errorf("Redact = %q", out)
	}
	resp := &http.Response{StatusCode: 200, ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{"X-Echo": {realKit}}, Body: http.NoBody}
	vals.ScrubResponse(resp)
	if strings.Contains(resp.Header.Get("X-Echo"), realKit) {
		t.Error("the response has the value")
	}
}

// TestEnsureKit checks the changes of the kit bindings.
func TestEnsureKit(t *testing.T) {
	sb, _, _ := kitSetup(t)
	before := slices.Clone(sb.Bindings)
	ph := kitPh(t, sb, "acme-token")
	other := placeholder(sb, "anthropic")

	// No change keeps the slice and the placeholders.
	if changed, err := sb.EnsureKit([]string{"acme-basic", "acme-token"}); changed || err != nil {
		t.Fatalf("EnsureKit = %v, %v", changed, err)
	}
	if !slices.EqualFunc(sb.Bindings, before, func(a, b Binding) bool { return a.Service == b.Service && a.Placeholder == b.Placeholder }) {
		t.Error("EnsureKit with no change changed the bindings")
	}

	// A service that goes becomes inactive, also in a copy.
	if err := sb.ActivateKit(kitDefs(t, "runtime")); err != nil {
		t.Fatal(err)
	}
	cp := &Sandbox{Name: sb.Name, Bindings: slices.Clone(sb.Bindings)}
	if changed, err := sb.EnsureKit([]string{"acme-token", "acme-new"}); !changed || err != nil {
		t.Fatalf("EnsureKit = %v, %v", changed, err)
	}
	if _, ok := sb.KitPlaceholder("acme-basic"); ok {
		t.Error("acme-basic still has a binding")
	}
	if cp.KitActive("acme-basic") {
		t.Error("a removed binding is still active in a copy")
	}
	if got := kitPh(t, sb, "acme-token"); got != ph || !sb.KitActive("acme-token") {
		t.Errorf("acme-token: placeholder changed (%v) or inactive", got != ph)
	}
	kitPh(t, sb, "acme-new")
	if placeholder(sb, "anthropic") != other {
		t.Error("EnsureKit changed a service binding")
	}
	// The copy keeps its slice.
	if _, ok := cp.KitPlaceholder("acme-basic"); !ok {
		t.Error("EnsureKit changed the slice of a copy")
	}

	// A service that is not a secret name is an error, with no change.
	n := len(sb.Bindings)
	if _, err := sb.EnsureKit([]string{"acme-token", "kit:x"}); err == nil || len(sb.Bindings) != n {
		t.Errorf("EnsureKit with a bad name: %v, %d bindings", err, len(sb.Bindings))
	}

	// Env and EnvWith give no kit variable.
	if err := sb.ActivateKit(kitDefs(t, "runtime")[:1]); err != nil {
		t.Fatal(err)
	}
	for k, v := range sb.Env(newTestStore(t, allSecrets())) {
		if strings.HasPrefix(v, "sandpit-kit-") || k == "ACME_TOKEN" {
			t.Errorf("Env has %s", k)
		}
	}

	// EnsureKit(nil) removes all kit bindings.
	if changed, err := sb.EnsureKit(nil); !changed || err != nil {
		t.Fatalf("EnsureKit(nil) = %v, %v", changed, err)
	}
	for _, b := range sb.Bindings {
		if isKitBinding(b) {
			t.Errorf("binding %s stays", b.Service)
		}
	}
}

// TestActivateKitErrors checks the definitions that ActivateKit refuses.
func TestActivateKitErrors(t *testing.T) {
	sb, _, _ := kitSetup(t)
	defs := kitDefs(t, "runtime")
	if err := sb.ActivateKit(defs[:1]); err != nil {
		t.Fatal(err)
	}
	other, err := ServiceFromKit("acme", kitAPIKey("acme-other", spec.APIKey{Name: "X"}, "runtime"), "runtime")
	if err != nil {
		t.Fatal(err)
	}
	builtin, _ := LookupService("anthropic")
	notKit := defs[0]
	notKit.available = false
	for name, d := range map[string][]Service{
		"a built-in service": {builtin},
		"no binding":         {other},
		"two definitions":    {defs[0], defs[0]},
		"not available":      {notKit},
		"a plain service":    {{Name: "kit:acme-token", Hosts: []string{"x.example.com"}}},
	} {
		if err := sb.ActivateKit(d); err == nil {
			t.Errorf("%s: no error", name)
		}
		if !sb.KitActive("acme-token") || sb.KitActive("acme-basic") {
			t.Errorf("%s: the activation changed", name)
		}
	}
}

// TestKitBindingJSON checks that the stored form of a kit binding keeps
// the secret name and the placeholder, and that a loaded binding is
// inactive.
func TestKitBindingJSON(t *testing.T) {
	sb, _, inj := kitSetup(t)
	ph := kitPh(t, sb, "acme-token")
	if err := sb.ActivateKit(kitDefs(t, "runtime")); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(sb)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), realKit) || strings.Contains(string(data), "api.example.com") {
		t.Errorf("the stored form has a value or a rule: %s", data)
	}
	var back Sandbox
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if back.KitActive("acme-token") || inj.Bound(&back, "api.example.com:443") {
		t.Error("a loaded binding is active")
	}
	if got := kitPh(t, &back, "acme-token"); got != ph {
		t.Error("the placeholder changed")
	}
	if changed, err := back.EnsureKit([]string{"acme-basic", "acme-token"}); changed || err != nil {
		t.Errorf("EnsureKit after a load = %v, %v", changed, err)
	}
	// A loaded binding with another secret name is replaced.
	back.Bindings[len(back.Bindings)-1].Kit.Secret = "other"
	if changed, err := back.EnsureKit([]string{"acme-basic", "acme-token"}); !changed || err != nil {
		t.Errorf("EnsureKit with a damaged binding = %v, %v", changed, err)
	}
}

// FuzzServiceFromKit checks that ServiceFromKit never panics, that each
// Service that it returns compiles and keeps its limits, and that no error
// text has a domain, a header, a format or a user name of the request.
func FuzzServiceFromKit(f *testing.F) {
	f.Add("acme-token", "runtime", "ACME_TOKEN", "api.example.com", "Authorization", "Bearer %s", "", "")
	f.Add("acme-token", "install", "", "*.example.com:8443", "", "", "basic", "x-access-token")
	f.Add("acme", "runtime", "A", "10.0.0.1", "X-Key", "%s", "", "")
	f.Add("acme", "runtime", "PATH", "**", "Host", "%d %s", "bearer", "u:p")
	f.Add("a#b", "start", "#", "#.example.com.", "X #", "#%s%", "#", "#")
	f.Fuzz(func(t *testing.T, service, phase, name, domain, header, format, scheme, user string) {
		c := spec.Credential{Service: service, Phase: spec.Phases{"install", "runtime"}, APIKey: &spec.APIKey{
			Name:   name,
			Inject: []spec.Inject{{Domain: domain, Header: header, Format: format, Scheme: scheme, Username: user}},
		}}
		svc, err := ServiceFromKit("fuzz-kit", c, phase)
		if err != nil {
			msg := err.Error()
			for _, v := range []string{domain, header, format, user} {
				// '#' is in no fixed text, kit or valid service name.
				if strings.Contains(v, "#") && strings.Contains(msg, v) {
					t.Fatalf("the error %q has the value %q", msg, v)
				}
			}
			return
		}
		cs, err := compileKit(svc)
		if err != nil {
			t.Fatalf("compileKit: %v", err)
		}
		if svc.Name != KitBindingName(service) || len(svc.Inject) != 1 || len(svc.Hosts) != 1 || len(cs.rules) != 1 || len(cs.rules[0]) != 1 {
			t.Fatalf("service %+v", svc)
		}
		if len(svc.EnvVars) > 0 && !validKitEnv(svc.EnvVars[0]) {
			t.Fatalf("guest variable %q", svc.EnvVars[0])
		}
		if h := svc.Hosts[0]; h != strings.ToLower(h) || h == "*" || h == "**" {
			t.Fatalf("host %q", h)
		}
		r := svc.Inject[0]
		switch r.Kind {
		case InjectHeader:
			if !validKitHeader(r.Header) || r.Format != "" {
				t.Fatalf("rule %+v", r)
			}
		case InjectFormat:
			v := renderKitFormat(r.Format, "VALUE-%s-%%")
			if !validKitHeader(r.Header) || !strings.Contains(v, "VALUE-%s-%%") || !validKitFormat(r.Format) {
				t.Fatalf("rule %+v", r)
			}
		case InjectBasicPassword:
			if strings.Contains(r.BasicUser, ":") || r.Header != "" || !validKitUser(r.BasicUser) {
				t.Fatalf("rule %+v", r)
			}
		default:
			t.Fatalf("rule kind %q", r.Kind)
		}
	})
}
