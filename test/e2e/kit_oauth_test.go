//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The service of the kit credential of TestKitOAuth and its paths.
const (
	kitOAuthService = "e2e-kit-oauth"
	kitOAuthFile    = ".kit/credentials.json"
)

// kitOAuthServer is the fake token endpoint of the kit of TestKitOAuth at
// https://example.net/oauth/token. A code exchange gets new tokens that
// expire within oauth.GuestRefreshMargin, so that each refresh of the
// guest goes to the token endpoint. A refresh must give the refresh token
// of the last answer, and gets new tokens.
type kitOAuthServer struct {
	mu        sync.Mutex
	access    string
	refresh   string
	codes     []string
	refreshes []string
	issued    []string
	errors    []string
}

func (s *kitOAuthServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/oauth/token" {
		http.NotFound(w, r)
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	req, err := oauth.ParseTokenRequest(r.Header.Get("Content-Type"), body)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.errors = append(s.errors, "the token request does not parse")
		tokenError(w, http.StatusBadRequest, "invalid_request", "bad request")
		return
	}
	switch req.GrantType {
	case oauth.GrantAuthorizationCode:
		s.codes = append(s.codes, req.Code)
	case oauth.GrantRefreshToken:
		s.refreshes = append(s.refreshes, req.RefreshToken)
		if s.refresh == "" || req.RefreshToken != s.refresh {
			tokenError(w, http.StatusBadRequest, "invalid_grant", "the refresh token is not valid")
			return
		}
	default:
		tokenError(w, http.StatusBadRequest, "unsupported_grant_type", "no")
		return
	}
	s.access, s.refresh = fakeSecret("e2e-kit-access-"), fakeSecret("e2e-kit-refresh-")
	s.issued = append(s.issued, s.access, s.refresh)
	jsonAnswer(w, http.StatusOK, map[string]any{
		"access_token": s.access, "refresh_token": s.refresh, "token_type": "Bearer", "expires_in": 120,
	})
}

// current returns the tokens of the last answer.
func (s *kitOAuthServer) current() (access, refresh string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.access, s.refresh
}

// secrets returns all the tokens that the server gave.
func (s *kitOAuthServer) secrets() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.issued...)
}

// kitOAuthCaps are the capabilities of the kit of TestKitOAuth:
//
//   - network-policy@2: the runtime phase allows example.net and
//     example.com.
//   - e2e-kit-oauth: optional, runtime phase, the oauth form with the
//     token endpoint example.net/oauth/token, the resource host
//     example.com and the credential file ~/.kit/credentials.json.
func kitOAuthCaps(t *testing.T) []spec.Capability {
	t.Helper()
	net := map[string]any{"runtime": map[string]any{"allow": []any{"example.net", "example.com"}}}
	c, err := spec.CapabilityWithConfig(e2eCap(t, "credential@1", true), spec.Credential{
		Service: kitOAuthService, Phase: spec.Phases{"runtime"}, OAuth: &spec.OAuth{
			TokenEndpoint: &spec.TokenEndpoint{Host: "example.net", Path: "/oauth/token"},
			ResourceHosts: []string{"example.com"},
			CredentialFile: &spec.CredentialFile{Path: "~/" + kitOAuthFile, Structure: map[string]any{
				"oauth": map[string]any{"accessToken": "{{.AccessToken}}", "refreshToken": "{{.RefreshToken}}", "expiresAt": "{{.ExpiresAt}}"},
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return []spec.Capability{kitNetCap(t, "network-policy@2", net), *c}
}

// kitTokenAnswer is the answer of the token endpoint to the guest.
type kitTokenAnswer struct {
	Access    string `json:"access_token"`
	Refresh   string `json:"refresh_token"`
	ExpiresIn int64  `json:"expires_in"`
}

// postToken sends the form body to the token endpoint of the kit from the
// guest, and returns the answer.
func postToken(t *testing.T, d *Daemon, name, form string) (kitTokenAnswer, guestHTTP) {
	t.Helper()
	g := d.wantStatus(t, name, fetch{URL: "https://example.net/oauth/token", Direct: true, PostData: form}, http.StatusOK)
	var a kitTokenAnswer
	if err := json.Unmarshal([]byte(strings.TrimSpace(g.Body)), &a); err != nil {
		t.Fatalf("the answer of the token endpoint is not JSON: %v", err)
	}
	return a, g
}

// TestKitOAuth checks the oauth form of credential@1 against FakeNet: the
// warning of the create, a start with no login, a login of the guest
// through the token endpoint of the kit, the real token in the requests
// to the resource host, the sentinel in the answers, a refresh of the
// guest that goes upstream with the real refresh token, the credential
// file of a start with a login, a restart of the daemon, and that the
// guest and the daemon log have no real token.
func TestKitOAuth(t *testing.T) {
	d, f := netDaemon(t, nil)
	srv := &kitOAuthServer{}
	f.Handle("example.net", srv)
	c := d.Client()
	ctx, cancel := context.WithTimeout(context.Background(), kitTestTimeout)
	defer cancel()
	ref, _ := newE2EKit(t, d, e2eKit{caps: kitOAuthCaps(t)})
	refs := []api.KitRefArgs{{Ref: ref}}
	if _, err := c.PutKitGrant(ctx, api.KitGrantRequest{Kits: refs}); err != nil {
		t.Fatalf("PutKitGrant: %v", err)
	}
	access, refresh := oauth.DefaultKitSentinels(kitOAuthService)
	code := fakeSecret("e2e-kit-code-")
	verifier := fakeSecret("e2e-kit-verifier-") + strings.Repeat("v", 16)
	hidden := func() []string { return append([]string{code, verifier}, srv.secrets()...) }

	// The create works with no login, and tells how to log in.
	name := UniqueName("kitoauth")
	if err := createKitSandbox(ctx, t, d, name, "", false, refs...); err != nil {
		t.Fatalf("create a kit sandbox: %v", err)
	}
	if w := sandboxWarnings(t, d, name); !strings.Contains(w, "The kit credential "+kitOAuthService+" has no secret. It is optional, so the kits start without it. To use it, log in from the sandbox.") {
		t.Errorf("the warnings of the create:\n%s", w)
	}

	// The start with no login: the proxy owns the token endpoint, and
	// the guest has no credential file.
	d.MustRun(t, "start", name)
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	if r := d.Exec(t, name, "sh", "-c", `test -e "$HOME/`+kitOAuthFile+`"`); r.Code == 0 {
		t.Error("the guest has a credential file before the login")
	}

	// The login of the guest: the code goes to the token endpoint, and
	// the guest gets only the sentinels.
	form := "grant_type=authorization_code&code=" + code + "&code_verifier=" + verifier +
		"&client_id=e2e-kit-cli&redirect_uri=http://localhost:45678/callback"
	ans, g := postToken(t, d, name, form)
	if ans.Access != access || ans.Refresh != refresh || ans.ExpiresIn <= 0 {
		t.Fatalf("the answer of the login: access %d characters, refresh %d characters, expires_in %d; want the sentinels",
			len(ans.Access), len(ans.Refresh), ans.ExpiresIn)
	}
	if containsAny(g.Res.Stdout+g.Res.Stderr, hidden()) {
		t.Fatal("the guest got a real token from the login")
	}
	srv.mu.Lock()
	codes := append([]string(nil), srv.codes...)
	srv.mu.Unlock()
	if len(codes) != 1 || codes[0] != code {
		t.Fatalf("the token endpoint got %d codes, want the code of the guest", len(codes))
	}
	realAccess, realRefresh := srv.current()

	// The resource host gets the real token for the sentinel. The echo
	// of FakeNet has the token, and the guest gets the sentinel.
	for _, direct := range []bool{false, true} {
		g := d.wantStatus(t, name, fetch{URL: "https://example.com/kit-oauth", Direct: direct, Headers: []string{"Authorization: Bearer " + access}}, http.StatusOK)
		if containsAny(g.Res.Stdout+g.Res.Stderr, hidden()) {
			t.Errorf("the guest got a real token in the answer (direct %v)", direct)
		}
		if !strings.Contains(g.Body, access) {
			t.Errorf("the echo of the resource host does not have the sentinel (direct %v)", direct)
		}
		if got := f.LastRequestTo(t, "example.com").Header.Get("Authorization"); got != "Bearer "+realAccess {
			t.Errorf("Authorization at the resource host (direct %v): a value of %d characters, want Bearer and the real token", direct, len(got))
		}
	}

	// The refresh of the guest goes upstream with the real refresh
	// token, and the guest gets the sentinels again.
	ans, g = postToken(t, d, name, "grant_type=refresh_token&refresh_token="+refresh+"&client_id=e2e-kit-cli")
	if ans.Access != access || ans.Refresh != refresh {
		t.Fatal("the answer of the refresh does not have the sentinels")
	}
	if containsAny(g.Res.Stdout+g.Res.Stderr, hidden()) {
		t.Fatal("the guest got a real token from the refresh")
	}
	srv.mu.Lock()
	refreshes := append([]string(nil), srv.refreshes...)
	srv.mu.Unlock()
	if len(refreshes) != 1 || refreshes[0] != realRefresh {
		t.Fatalf("the token endpoint got %d refreshes, want one with the real refresh token", len(refreshes))
	}
	newAccess, _ := srv.current()
	d.wantStatus(t, name, fetch{URL: "https://example.com/kit-oauth-refreshed", Headers: []string{"Authorization: Bearer " + access}}, http.StatusOK)
	if got := f.LastRequestTo(t, "example.com").Header.Get("Authorization"); got != "Bearer "+newAccess {
		t.Errorf("Authorization at the resource host after the refresh: a value of %d characters, want the new token", len(got))
	}

	// A start with the login writes the credential file with the
	// sentinels.
	d.MustRun(t, "stop", name)
	d.MustRun(t, "start", name)
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	raw := d.Sh(t, name, `cat "$HOME/`+kitOAuthFile+`"`)
	var file struct {
		OAuth struct {
			Access    string `json:"accessToken"`
			Refresh   string `json:"refreshToken"`
			ExpiresAt any    `json:"expiresAt"`
		} `json:"oauth"`
	}
	if err := json.Unmarshal([]byte(raw), &file); err != nil {
		t.Fatalf("the credential file is not JSON: %v", err)
	}
	if file.OAuth.Access != access || file.OAuth.Refresh != refresh || file.OAuth.ExpiresAt == nil {
		t.Errorf("the credential file does not have the sentinels and the expiry")
	}
	if mode := strings.TrimSpace(d.Sh(t, name, `stat -c %a "$HOME/`+kitOAuthFile+`"`)); mode != "600" {
		t.Errorf("the mode of the credential file is %s, want 600", mode)
	}
	if w := sandboxWarnings(t, d, name); strings.Contains(w, kitOAuthService) {
		t.Errorf("the warnings after a start with a login:\n%s", w)
	}

	// A new daemon makes the binding active again.
	d.Restart(t)
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	d.wantStatus(t, name, fetch{URL: "https://example.com/kit-oauth-daemon-restart", Direct: true, Headers: []string{"Authorization: Bearer " + access}}, http.StatusOK)
	if got := f.LastRequestTo(t, "example.com").Header.Get("Authorization"); got != "Bearer "+newAccess {
		t.Errorf("Authorization at the resource host after the restart of the daemon: a value of %d characters", len(got))
	}

	// No real token in the guest or in the daemon log.
	if out := d.Sh(t, name, `env; cat "$HOME/`+kitOAuthFile+`"`); containsAny(out, hidden()) {
		t.Error("the guest has a real token")
	}
	if containsAny(readFile(t, d.LogPath), hidden()) {
		t.Error("the daemon log has a real token, the code or the verifier")
	}
	srv.mu.Lock()
	errs := append([]string(nil), srv.errors...)
	srv.mu.Unlock()
	if len(errs) != 0 {
		t.Errorf("the token endpoint: %s", fmt.Sprint(errs))
	}
}
