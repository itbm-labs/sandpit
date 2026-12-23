//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The Gemini CLI tests use the google provider of FakeOAuth. With no
// display, Gemini CLI uses the manual login of Google: it shows the
// authorize URL, the user signs in on the host, and the page of Google
// shows a code with no state value. The user gives the code to Gemini
// CLI, which exchanges it with its PKCE verifier and its client secret.
// The page of Google is not on FakeNet: the test reads the code from the
// redirect to it.

// The agent files of Gemini CLI, in the home folder of the agent user.
const (
	geminiCredsFile    = ".gemini/oauth_creds.json"
	geminiSettingsFile = ".gemini/settings.json"
	geminiAccountsFile = ".gemini/google_accounts.json"
)

// geminiMintWait is longer than the time in which a guest refresh gives
// the same placeholders again (30 seconds in package oauth). After it, a
// guest refresh makes a new generation of placeholders.
const geminiMintWait = 32 * time.Second

// The forms of the placeholders that a guest gets for a Google login.
var (
	geminiAccessRE  = regexp.MustCompile(`^ya29\.sandpit[A-Za-z0-9]{43}$`)
	geminiRefreshRE = regexp.MustCompile(`^1//sandpit[A-Za-z0-9]{43}$`)
)

// geminiFile is the oauth_creds.json file of Gemini CLI.
type geminiFile struct {
	Access     string `json:"access_token"`
	Refresh    string `json:"refresh_token"`
	ID         string `json:"id_token"`
	Scope      string `json:"scope"`
	TokenType  string `json:"token_type"`
	ExpiryDate int64  `json:"expiry_date"`
}

// waitGeminiFile waits until oauth_creds.json of the sandbox has an access
// token that check accepts, and returns the file.
func (e *oauthEnv) waitGeminiFile(t *testing.T, sandbox string, check func(geminiFile) error) geminiFile {
	t.Helper()
	var c geminiFile
	path := e.agentFile(t, sandbox, geminiCredsFile)
	Poll(t, oauthTimeout, "the oauth_creds.json file of Gemini CLI in "+sandbox, func() error {
		s, err := e.guestFile(t, sandbox, path)
		if err != nil {
			return err
		}
		c = geminiFile{}
		if err := json.Unmarshal([]byte(s), &c); err != nil {
			return fmt.Errorf("the file is not JSON: %v", err)
		}
		if c.Access == "" {
			return errors.New("the file has no access token")
		}
		return check(c)
	})
	return c
}

// checkGeminiFile fails the test when oauth_creds.json does not have the
// placeholder forms of a Google login, the scopes, Bearer and an expiry
// time in the future.
func checkGeminiFile(t *testing.T, c geminiFile) {
	t.Helper()
	if !geminiAccessRE.MatchString(c.Access) || !geminiRefreshRE.MatchString(c.Refresh) {
		t.Errorf("oauth_creds.json does not have the placeholder forms of a Google login")
	}
	if c.TokenType != "Bearer" || !strings.Contains(c.Scope, "https://www.googleapis.com/auth/cloud-platform") {
		t.Errorf("oauth_creds.json has token_type %q and scope %q, want Bearer and the scopes of the login", c.TokenType, c.Scope)
	}
	if c.ExpiryDate <= time.Now().UnixMilli() {
		t.Errorf("oauth_creds.json has expiry_date %d, want a time in the future in milliseconds", c.ExpiryDate)
	}
}

// checkGeminiConfig fails the test when settings.json of the sandbox does
// not select the Google login, or google_accounts.json does not have the
// account of the login.
func (e *oauthEnv) checkGeminiConfig(t *testing.T, sandbox string) {
	t.Helper()
	s, err := e.guestFile(t, sandbox, e.agentFile(t, sandbox, geminiSettingsFile))
	if err != nil {
		t.Errorf("read ~/%s: %v", geminiSettingsFile, err)
	} else {
		var cfg struct {
			Security struct {
				Auth struct {
					SelectedType string `json:"selectedType"`
				} `json:"auth"`
			} `json:"security"`
		}
		if err := json.Unmarshal([]byte(s), &cfg); err != nil || cfg.Security.Auth.SelectedType != "oauth-personal" {
			t.Errorf("~/%s has the auth type %q (%v), want oauth-personal", geminiSettingsFile, cfg.Security.Auth.SelectedType, err)
		}
	}
	s, err = e.guestFile(t, sandbox, e.agentFile(t, sandbox, geminiAccountsFile))
	if err != nil {
		t.Errorf("read ~/%s: %v", geminiAccountsFile, err)
		return
	}
	var acc struct {
		Active string `json:"active"`
	}
	if err := json.Unmarshal([]byte(s), &acc); err != nil || acc.Active != fakeGeminiEmail {
		t.Errorf("~/%s has the active account %q (%v), want %s", geminiAccountsFile, acc.Active, err, fakeGeminiEmail)
	}
}

// googleCode acts as the user of a manual Google login: it opens the
// authorize URL, signs in, and returns the code of the redirect to the
// manual page of Google.
func (e *oauthEnv) googleCode(t *testing.T, authURL string) string {
	t.Helper()
	goo, _ := oauth.LookupProvider(oauth.ProviderGoogle)
	c := e.f.Client(t)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := c.Get(authURL)
	if err != nil {
		t.Fatalf("open the authorize URL: %v", errors.Unwrap(err))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
	res.Body.Close()
	loc := res.Header.Get("Location")
	if res.StatusCode != http.StatusFound || !strings.HasPrefix(loc, goo.ManualRedirectURL+"?") {
		t.Fatalf("the authorize URL: want a redirect to the manual page of Google, got status %d", res.StatusCode)
	}
	u, err := url.Parse(loc)
	if err != nil || u.Query().Get("code") == "" {
		t.Fatalf("the redirect to the manual page of Google has no code")
	}
	return u.Query().Get("code")
}

// manualURL runs "oauthclient manual-url" in the sandbox, and returns the
// authorize URL of the manual login. oauthclient keeps the state value and
// the PKCE verifier in the session file of the sandbox.
func (e *oauthEnv) manualURL(t *testing.T, sandbox, provider, session string) string {
	t.Helper()
	r := e.d.RunWith(t, RunOptions{Timeout: loginTimeout}, "exec", sandbox, "--", oauthClientGuest,
		"manual-url", "-provider", provider, "-session", session)
	e.keep(r.Stdout, r.Stderr)
	lines := strings.Split(strings.TrimSpace(r.Stdout), "\n")
	var res struct {
		AuthorizeURL string `json:"authorize_url"`
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &res); err != nil || r.Code != 0 || res.AuthorizeURL == "" {
		t.Fatalf("oauthclient manual-url: %v\n%s", err, r)
	}
	return res.AuthorizeURL
}

// googleLogin runs "sandpit secret login google" with a display, so that
// the CLI opens the login URL in fakebrowser, and returns the operation at
// the end of the login.
func (e *oauthEnv) googleLogin(t *testing.T) api.Operation {
	t.Helper()
	r := e.run(t, RunOptions{Env: displayEnv, Timeout: loginTimeout}, "--format", "json", "secret", "login", "google")
	if r.Code != 0 {
		t.Fatalf("the browser login failed: %s", r)
	}
	op := lastOp(t, r)
	wantLoginOp(t, op, api.SecretLoginMethodBrowser, fakeGeminiEmail)
	return op
}

// clientInput runs oauthclient in the sandbox with input on stdin, and
// returns its result.
func (e *oauthEnv) clientInput(t *testing.T, sandbox, input string, args ...string) clientResult {
	t.Helper()
	r := e.d.RunWith(t, RunOptions{Stdin: strings.NewReader(input), Timeout: loginTimeout},
		append([]string{"exec", "-i", sandbox, "--", oauthClientGuest}, args...)...)
	e.keep(r.Stdout, r.Stderr)
	lines := strings.Split(strings.TrimSpace(r.Stdout), "\n")
	var res clientResult
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &res); err != nil || r.Code != 0 {
		t.Fatalf("oauthclient %s: %v\n%s", args[0], err, r)
	}
	return res
}

// TestOAuthGeminiGuest checks a manual Google login of Gemini CLI in a
// sandbox: the gateway saves the real tokens of the code exchange on the
// host, and the guest gets placeholders, its agent files, API calls with
// the real token, and refreshes on the host that keep the refresh
// placeholder, because the Google library of Gemini CLI keeps its first
// refresh token.
func TestOAuthGeminiGuest(t *testing.T) {
	e := newOAuthEnv(t, guestExpiresIn, nil)
	d, fo := e.d, e.fo
	goo, _ := oauth.LookupProvider(oauth.ProviderGoogle)
	name := UniqueName("gemini")
	d.Create(t, "gemini", NewWorkspace(t), "--name", name)
	e.copyClient(t, name)

	authURL := e.manualURL(t, name, "google", "/tmp/session.json")
	u, err := url.Parse(authURL)
	if err != nil || "https://"+u.Host+u.Path != goo.AuthorizeURLs[0] || u.Query().Get("redirect_uri") != goo.ManualRedirectURL ||
		u.Query().Get("access_type") != "offline" || u.Query().Get("client_id") != goo.ClientID {
		t.Fatalf("the manual login of the guest: want an authorize URL of Google with the manual redirect URI and offline access")
	}
	code := e.googleCode(t, authURL)
	res := e.clientInput(t, name, code+"\n", "manual-code", "-provider", "google", "-session", "/tmp/session.json", "-out", "/tmp/login.json")
	if res.Status != http.StatusOK || res.ExpiresIn != guestExpiresIn {
		t.Fatalf("the code exchange of the guest: status %d (%s %s), expires_in %d; want 200 and %d",
			res.Status, res.Error, res.Detail, res.ExpiresIn, guestExpiresIn)
	}
	tok := e.guestTokens(t, name, "/tmp/login.json")
	if !geminiAccessRE.MatchString(tok.Access) || !geminiRefreshRE.MatchString(tok.Refresh) {
		t.Fatalf("the guest did not get placeholders in the form of a Google login")
	}
	if n, gen := fo.LastLogin(oauth.ProviderGoogle); n != 1 || gen != 1 {
		t.Fatalf("the provider has login %d generation %d, want login 1 generation 1", n, gen)
	}

	t.Run("event and secret", func(t *testing.T) {
		e.waitEvent(t, "oauth.login", "the login event of the guest login", func(m map[string]any) bool {
			return dataStr(m, "origin") == "sandbox" && dataStr(m, "scope") == name && dataStr(m, "service") == "google" &&
				dataStr(m, "state") == "succeeded" && dataStr(m, "account_email") == fakeGeminiEmail
		})
		e.wantOAuthSecret(t, name, "google", oauth.ProviderGoogle, "sandbox", fakeGeminiEmail)
		if vs := e.visits(t); len(vs) != 0 {
			t.Errorf("a manual login of the guest opened %d URLs in the browser", len(vs))
		}
	})

	t.Run("agent files", func(t *testing.T) {
		c := e.waitGeminiFile(t, name, func(c geminiFile) error {
			if c.Access != tok.Access || c.Refresh != tok.Refresh {
				return errors.New("the file does not have the placeholders of the login")
			}
			return nil
		})
		checkGeminiFile(t, c)
		if mode := strings.TrimSpace(d.Sh(t, name, "stat -c %a "+e.agentFile(t, name, geminiCredsFile))); mode != "600" {
			t.Errorf("oauth_creds.json has the mode %s, want 600", mode)
		}
		e.checkGeminiConfig(t, name)
	})

	t.Run("api and tokeninfo", func(t *testing.T) {
		if r := e.client(t, name, "api", "-provider", "google", "-in", "/tmp/login.json"); r.Status != http.StatusOK {
			t.Fatalf("an API call with the placeholder: status %d (%s), want 200", r.Status, r.Error)
		}
		if u := fo.Uses(); len(u) == 0 || u[len(u)-1] != (fakeUse{oauth.ProviderGoogle, 1, 1, "cloudcode-pa.googleapis.com", "/v1internal:loadCodeAssist"}) {
			t.Errorf("the API host did not get the real access token of the login: %+v", u)
		}
		if r := e.client(t, name, "tokeninfo", "-in", "/tmp/login.json"); r.Status != http.StatusOK {
			t.Fatalf("a tokeninfo request with the placeholder: status %d (%s), want 200", r.Status, r.Error)
		}
		if u := fo.Uses(); u[len(u)-1] != (fakeUse{oauth.ProviderGoogle, 1, 1, "oauth2.googleapis.com", "/tokeninfo"}) {
			t.Errorf("the tokeninfo endpoint did not get the real access token of the login: %+v", u[len(u)-1])
		}
		if n := fo.Count(countTokenInfo); n != 1 {
			t.Errorf("the provider got %d tokeninfo requests, want 1", n)
		}
	})

	var tok1 tokenAnswer
	t.Run("refresh keeps the refresh placeholder", func(t *testing.T) {
		// The token expires within oauth.GuestRefreshMargin, so the host
		// refreshes it upstream. Google gives no new refresh token, and
		// the guest keeps its refresh placeholder.
		r := e.client(t, name, "refresh", "-provider", "google", "-in", "/tmp/login.json", "-out", "/tmp/refresh1.json")
		if r.Status != http.StatusOK || r.ExpiresIn < guestExpiresIn-30 || r.ExpiresIn > guestExpiresIn {
			t.Fatalf("the refresh of the guest: status %d (%s), expires_in %d; want 200 and about %d", r.Status, r.Error, r.ExpiresIn, guestExpiresIn)
		}
		if n := fo.Count(countRefresh); n != 1 {
			t.Errorf("the provider got %d refreshes, want 1", n)
		}
		tok1 = e.guestTokens(t, name, "/tmp/refresh1.json")
		if !geminiAccessRE.MatchString(tok1.Access) || tok1.Access == tok.Access || tok1.Refresh != tok.Refresh {
			t.Errorf("the refresh of the guest: want a new access placeholder and the same refresh placeholder")
		}
		if r := e.client(t, name, "api", "-provider", "google", "-in", "/tmp/refresh1.json"); r.Status != http.StatusOK {
			t.Fatalf("an API call with the new placeholder: status %d (%s), want 200", r.Status, r.Error)
		}
		if u := fo.Uses(); u[len(u)-1].Gen != 2 {
			t.Errorf("the API host got generation %d of the tokens, want generation 2", u[len(u)-1].Gen)
		}

		// Gemini CLI sends its first refresh token each time. It must
		// work after more new generations than the state keeps.
		for i := 2; i <= oauth.Generations; i++ {
			time.Sleep(geminiMintWait)
			path := fmt.Sprintf("/tmp/refresh%d.json", i)
			r := e.client(t, name, "refresh", "-provider", "google", "-in", "/tmp/login.json", "-out", path)
			if r.Status != http.StatusOK {
				t.Fatalf("refresh %d of the guest with the first refresh placeholder: status %d (%s), want 200", i, r.Status, r.Error)
			}
			if n := fo.Count(countRefresh); n != i {
				t.Errorf("after refresh %d, the provider got %d refreshes", i, n)
			}
			ti := e.guestTokens(t, name, path)
			if ti.Refresh != tok.Refresh || ti.Access == tok1.Access {
				t.Errorf("refresh %d of the guest: want a new access placeholder and the same refresh placeholder", i)
			}
			tok1 = ti
		}
		if _, gen := fo.LastLogin(oauth.ProviderGoogle); gen != oauth.Generations+1 {
			t.Errorf("the login has generation %d, want %d", gen, oauth.Generations+1)
		}
		if r := e.client(t, name, "api", "-provider", "google", "-in", fmt.Sprintf("/tmp/refresh%d.json", oauth.Generations)); r.Status != http.StatusOK {
			t.Errorf("an API call with the last placeholder: status %d (%s), want 200", r.Status, r.Error)
		}
	})

	t.Run("no placeholder upstream and no token in the guest", func(t *testing.T) {
		e.checkNoPlaceholderUpstream(t, tok.Access, tok.Refresh, tok.ID, tok1.Access)
		paths := []string{"/tmp/login.json", e.agentFile(t, name, geminiCredsFile), e.agentFile(t, name, geminiSettingsFile), e.agentFile(t, name, geminiAccountsFile)}
		for i := 1; i <= oauth.Generations; i++ {
			paths = append(paths, fmt.Sprintf("/tmp/refresh%d.json", i))
		}
		e.checkNoTokenInGuest(t, name, paths...)
	})

	t.Run("no secret in logs", func(t *testing.T) {
		e.checkNoSecrets(t, name)
		e.checkFakeErrors(t)
	})
}

// TestOAuthGeminiHost checks the Google logins on the host: the browser
// method with a loopback redirect, the agent files of Gemini CLI at the
// start of a sandbox, the manual method into a sandbox scope with a code
// that has no state value, the headless default, and "secret rm" with no
// upstream revoke.
func TestOAuthGeminiHost(t *testing.T) {
	e := newOAuthEnv(t, 3600, nil)
	d, fo := e.d, e.fo
	goo, _ := oauth.LookupProvider(oauth.ProviderGoogle)
	sh := d.CreateShell(t, "")

	t.Run("browser", func(t *testing.T) {
		before := len(e.visits(t))
		e.googleLogin(t)
		v := e.newVisits(t, before, 1)[0]
		wantParams := []string{"access_type", "client_id", "code_challenge", "code_challenge_method", "redirect_uri", "response_type", "scope", "state"}
		if v.Host != "accounts.google.com" || "https://"+v.Host+v.Path != goo.AuthorizeURLs[0] || !slices.Equal(v.Params, wantParams) {
			t.Errorf("fakebrowser loaded %s%s with the parameters %v; want %s with %v", v.Host, v.Path, v.Params, goo.AuthorizeURLs[0], wantParams)
		}
		if len(v.Steps) != 2 || v.Steps[0].Status != http.StatusFound || v.Steps[1].Status != http.StatusOK ||
			!strings.HasPrefix(v.Steps[1].Host, "127.0.0.1:") || v.Steps[1].Path != goo.RedirectPaths[0] {
			t.Errorf("fakebrowser: want a redirect to the loopback listener of the daemon on 127.0.0.1 that answers 200, got %+v", v.Steps)
		}
		if n := fo.Count(countExchange); n != 1 {
			t.Errorf("the provider got %d code exchanges, want 1", n)
		}
		e.wantOAuthSecret(t, "global", "google", oauth.ProviderGoogle, "host", fakeGeminiEmail)
		e.waitEvent(t, "oauth.login", "the login event of the host login", func(m map[string]any) bool {
			return dataStr(m, "origin") == "host" && dataStr(m, "scope") == "global" && dataStr(m, "service") == "google" &&
				dataStr(m, "state") == "succeeded" && dataStr(m, "account_email") == fakeGeminiEmail
		})
	})

	// The sandbox starts after the login, so it gets the agent files at
	// its start.
	name := UniqueName("gemini")
	d.Create(t, "gemini", NewWorkspace(t), "--name", name)
	var c geminiFile
	t.Run("files at start", func(t *testing.T) {
		sec := e.wantOAuthSecret(t, "global", "google", oauth.ProviderGoogle, "host", fakeGeminiEmail)
		c = e.waitGeminiFile(t, name, func(geminiFile) error { return nil })
		checkGeminiFile(t, c)
		if c.ExpiryDate != sec.Oauth.ExpiresAt.UnixMilli() {
			t.Errorf("oauth_creds.json has expiry_date %d, want the expiry of the login %d", c.ExpiryDate, sec.Oauth.ExpiresAt.UnixMilli())
		}
		if mode := strings.TrimSpace(d.Sh(t, name, "stat -c %a "+e.agentFile(t, name, geminiCredsFile))); mode != "600" {
			t.Errorf("oauth_creds.json has the mode %s, want 600", mode)
		}
		e.checkGeminiConfig(t, name)
		if vars := d.guestVars(t, name, "GEMINI_API_KEY", "GOOGLE_API_KEY"); len(vars) > 0 {
			t.Errorf("a sandbox with a Google login has an API key variable")
		}
		e.copyClient(t, name)
		creds := e.agentFile(t, name, geminiCredsFile)
		if r := e.client(t, name, "api", "-provider", "google", "-in", creds); r.Status != http.StatusOK {
			t.Errorf("an API call with the placeholder of oauth_creds.json: status %d (%s), want 200", r.Status, r.Error)
		}
		if r := e.client(t, name, "tokeninfo", "-in", creds); r.Status != http.StatusOK {
			t.Errorf("a tokeninfo request with the placeholder of oauth_creds.json: status %d (%s), want 200", r.Status, r.Error)
		}
		if u := fo.Uses(); len(u) < 2 || u[len(u)-2].Login != 1 || u[len(u)-1].Login != 1 {
			t.Errorf("the provider did not get the real access token of the host login: %+v", u)
		}
	})

	t.Run("restart keeps the placeholders", func(t *testing.T) {
		if c.Access == "" {
			t.Skip("the sandbox has no Gemini CLI login")
		}
		d.MustRun(t, "stop", "-t", "1", name)
		d.MustRun(t, "start", name)
		e.waitGeminiFile(t, name, func(c2 geminiFile) error {
			if c2.Access != c.Access || c2.Refresh != c.Refresh {
				return errors.New("the placeholders changed at the restart")
			}
			return nil
		})
	})

	t.Run("manual into a sandbox scope", func(t *testing.T) {
		before, exchanges := len(e.visits(t)), fo.Count(countExchange)
		p := e.startCLI(t, displayEnv, "--format", "json", "secret", "login", "google", "--sandbox", sh.Name, "--method", "manual", "--no-browser")
		op := p.op(t)
		u, err := url.Parse(str(op.Login.AuthorizeUrl))
		if err != nil || op.Login.Method != api.SecretLoginMethodManual || u.Query().Get("redirect_uri") != goo.ManualRedirectURL {
			t.Fatalf("the manual login: want an authorize URL with the manual redirect URI %s:\n%s", goo.ManualRedirectURL, p.result())
		}
		// The page of Google shows only the code, with no state value.
		code := e.googleCode(t, u.String())
		if _, err := io.WriteString(p.stdin, code+"\n"); err != nil {
			t.Fatal(err)
		}
		p.stdin.Close()
		r := p.wait(t, e)
		if r.Code != 0 {
			t.Fatalf("the manual login failed: %s", r)
		}
		wantLoginOp(t, lastOp(t, r), api.SecretLoginMethodManual, fakeGeminiEmail)
		e.wantOAuthSecret(t, sh.Name, "google", oauth.ProviderGoogle, "host", fakeGeminiEmail)
		if n := fo.Count(countExchange); n != exchanges+1 {
			t.Errorf("the manual login made %d code exchanges, want 1", n-exchanges)
		}
		if n := len(e.visits(t)); n != before {
			t.Errorf("a login with --no-browser opened %d URLs", n-before)
		}
	})

	t.Run("headless default is manual", func(t *testing.T) {
		before := len(e.visits(t))
		r := e.run(t, RunOptions{Env: headlessEnv}, "secret", "login", "google")
		if r.Code == 0 || !strings.Contains(r.Stderr, "stdin has no code") || !strings.Contains(r.Stderr, "the page shows a code") {
			t.Errorf("a login with no display and no stdin: want the manual method and the error about stdin: %s", r)
		}
		if n := len(e.visits(t)); n != before {
			t.Errorf("a login with no display opened %d URLs", n-before)
		}
	})

	t.Run("rm sends no revoke", func(t *testing.T) {
		if r := e.run(t, RunOptions{}, "secret", "rm", "google"); r.Code != 0 {
			t.Fatalf("secret rm google: %s", r)
		}
		Poll(t, oauthTimeout, "the removal of the Google login", func() error {
			if e.secret(t, "global", "google") != nil {
				return errors.New("the secret is still there")
			}
			return nil
		})
		if n := fo.Count(countRevoke); n != 0 {
			t.Errorf("the provider got %d revoke requests, want none: Google has no revoke endpoint in Sandpit", n)
		}
		for _, q := range e.f.Requests() {
			if strings.Contains(q.Path, "revoke") {
				t.Errorf("%s %s%s: secret rm google sent a revoke request", q.Method, q.Host, q.Path)
			}
		}
	})

	t.Run("no secret in logs", func(t *testing.T) {
		if c.Access != "" {
			e.checkNoPlaceholderUpstream(t, c.Access, c.Refresh, c.ID)
			e.checkNoTokenInGuest(t, name, e.agentFile(t, name, geminiCredsFile),
				e.agentFile(t, name, geminiSettingsFile), e.agentFile(t, name, geminiAccountsFile))
		}
		e.checkNoSecrets(t, sh.Name, name)
		e.checkFakeErrors(t)
	})
}
