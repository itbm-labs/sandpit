package agents_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/oauth"
)

// update writes the golden files of the OAuth adapters again:
//
//	go test ./internal/agents -run TestOAuthGolden -update
var update = flag.Bool("update", false, "write the golden files in testdata/oauth again")

// The tokens of the golden files. They are fake values in the forms of
// the placeholders of package oauth.
var (
	goldenExpiry = time.Date(2026, 12, 6, 12, 30, 0, 0, time.UTC)

	claudeFull = agents.GuestTokens{
		Access:    "sk-ant-oat01-sandpitAccessAccessAccessAccessAccessAccessAcc",
		Refresh:   "sk-ant-ort01-sandpitRefreshRefreshRefreshRefreshRefreshRefr",
		ExpiresAt: goldenExpiry,
		Scopes:    []string{"user:inference", "user:profile"},
		Account: agents.GuestAccount{
			Email:   "user@example.com",
			ID:      "00000000-0000-4000-8000-000000000001",
			OrgID:   "00000000-0000-4000-8000-000000000002",
			OrgName: "Example <Org> & Co",
			Plan:    "max",
			Tier:    "default_claude_max_5x",
		},
	}
	claudeMinimal = agents.GuestTokens{Access: "sk-ant-oat01-sandpitOnlyAccessOnlyAccessOnlyAccessOnlyAcce"}

	codexFull = agents.GuestTokens{
		Access:    "eyJhbGciOiJSUzI1NiJ9.eyJleHAiOjE3OTk5OTk5OTl9.sandpitAccessAccessAccessAccessAccessAccessAcc",
		Refresh:   "sandpitRefreshRefreshRefreshRefreshRefreshRefr",
		ID:        "eyJhbGciOiJSUzI1NiJ9.eyJlbWFpbCI6InVzZXJAZXhhbXBsZS5jb20ifQ.sandpitIdentityIdentityIdentityIdentityIdent",
		ExpiresAt: goldenExpiry,
		Scopes:    []string{"openid", "profile", "email", "offline_access"},
		Account:   agents.GuestAccount{Email: "user@example.com", ID: "acct-0001", Plan: "pro"},
	}
	codexMinimal = agents.GuestTokens{
		Access: "eyJhbGciOiJub25lIn0.e30.sandpitOnlyAccessOnlyAccessOnlyAccessOnlyAcce",
		ID:     "eyJhbGciOiJub25lIn0.e30.sandpitOnlyIdentityOnlyIdentityOnlyIdentityO",
	}

	geminiFull = agents.GuestTokens{
		Access:    "ya29.sandpitAccessAccessAccessAccessAccessAccessAcc",
		Refresh:   "1//sandpitRefreshRefreshRefreshRefreshRefreshRefr",
		ID:        "sandpitIdentityIdentityIdentityIdentityIdent",
		ExpiresAt: goldenExpiry,
		Scopes:    []string{"https://www.googleapis.com/auth/cloud-platform", "https://www.googleapis.com/auth/userinfo.email"},
		Account:   agents.GuestAccount{Email: "user@example.com"},
	}
	geminiMinimal = agents.GuestTokens{Access: "ya29.sandpitOnlyAccessOnlyAccessOnlyAccessOnlyAcce"}
)

// goldenFile is the form of an agent file in a golden file.
type goldenFile struct {
	Path      string                     `json:"path"`
	Mode      string                     `json:"mode,omitempty"`
	KeepIfSet bool                       `json:"keep_if_set,omitempty"`
	Marker    string                     `json:"marker,omitempty"`
	Merge     map[string]json.RawMessage `json:"merge"`
}

// renderGolden returns the text of the golden file of a list of agent
// files: indented JSON with sorted keys.
func renderGolden(t *testing.T, files []agents.GuestFile) []byte {
	t.Helper()
	out := make([]goldenFile, len(files))
	for i, f := range files {
		out[i] = goldenFile{Path: f.Path, KeepIfSet: f.KeepIfSet, Marker: f.Marker, Merge: f.Merge}
		if f.Mode != 0 {
			out[i].Mode = fmt.Sprintf("%04o", f.Mode)
		}
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

// TestOAuthGolden checks the agent files of each OAuth adapter against the
// golden files in testdata/oauth/<agent>.
func TestOAuthGolden(t *testing.T) {
	tests := []struct {
		agent, name string
		tokens      agents.GuestTokens
	}{
		{"claude", "full", claudeFull},
		{"claude", "minimal", claudeMinimal},
		{"codex", "full", codexFull},
		{"codex", "minimal", codexMinimal},
		{"gemini", "full", geminiFull},
		{"gemini", "minimal", geminiMinimal},
	}
	for _, tc := range tests {
		t.Run(tc.agent+"/"+tc.name, func(t *testing.T) {
			a, ok := agents.Lookup(tc.agent)
			if !ok || a.OAuth == nil {
				t.Fatalf("%s has no OAuth adapter", tc.agent)
			}
			files, err := a.AgentFiles(tc.tokens)
			if err != nil {
				t.Fatal(err)
			}
			got := renderGolden(t, files)
			path := filepath.Join("testdata", "oauth", tc.agent, tc.name+".json")
			if *update {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, got, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("%v (run the test with -update to write it)", err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("the files of %s differ from %s (run the test with -update after a deliberate change):\n%s", tc.agent, path, got)
			}
		})
	}
}

// guestFiles converts agent files as the sandbox manager does.
func guestFiles(files []agents.GuestFile) []guestproto.AgentFile {
	out := make([]guestproto.AgentFile, len(files))
	for i, f := range files {
		out[i] = guestproto.AgentFile{Path: f.Path, Merge: f.Merge, KeepIfSet: f.KeepIfSet, Marker: f.Marker, Mode: f.Mode}
	}
	return out
}

// oauthAgents returns the built-in adapters that have an OAuth adapter.
func oauthAgents(t *testing.T) []agents.Agent {
	t.Helper()
	var out []agents.Agent
	for _, a := range agents.Builtin() {
		if a.OAuth != nil {
			out = append(out, a)
		}
	}
	if len(out) < 2 {
		t.Fatalf("%d agents have an OAuth adapter", len(out))
	}
	return out
}

// TestOAuthFiles checks the rules that the guest agent needs: the files
// are valid agent files, and each value of a file with a marker either has
// the marker or is the same for all tokens. A value that changes and has
// no marker would make the guest agent keep the file of an earlier start.
func TestOAuthFiles(t *testing.T) {
	other := func(tk agents.GuestTokens) agents.GuestTokens {
		tk.Access += "2"
		tk.Refresh += "2"
		tk.ID += "2"
		tk.ExpiresAt = tk.ExpiresAt.Add(time.Hour)
		tk.Scopes = append(slices.Clone(tk.Scopes), "more")
		tk.Account.Email = "other@example.com"
		tk.Account.ID += "2"
		tk.Account.Plan = "team"
		return tk
	}
	tokens := map[string]agents.GuestTokens{"claude": claudeFull, "codex": codexFull, "gemini": geminiFull}
	for _, a := range oauthAgents(t) {
		t.Run(a.Name, func(t *testing.T) {
			tk, ok := tokens[a.Name]
			if !ok {
				t.Fatalf("no test tokens for %s", a.Name)
			}
			first, err := a.AgentFiles(tk)
			if err != nil {
				t.Fatal(err)
			}
			second, err := a.AgentFiles(other(tk))
			if err != nil {
				t.Fatal(err)
			}
			for _, files := range [][]agents.GuestFile{first, second} {
				if err := guestproto.ValidateAgentFiles(guestFiles(files)); err != nil {
					t.Fatal(err)
				}
			}
			if len(first) != len(second) {
				t.Fatalf("%d and %d files", len(first), len(second))
			}
			for i, f := range first {
				if f.Path != second[i].Path {
					t.Fatalf("paths %q and %q", f.Path, second[i].Path)
				}
				if f.Marker == "" && !f.KeepIfSet {
					t.Errorf("%s: no marker and no KeepIfSet: the file replaces a login that the user made", f.Path)
				}
				if f.Marker != "" && f.Marker != agents.FileMarker {
					t.Errorf("%s: marker %q, want %q", f.Path, f.Marker, agents.FileMarker)
				}
				if strings.Contains(f.Path, "credentials") || strings.Contains(f.Path, "creds") || strings.HasSuffix(f.Path, "auth.json") {
					if f.Mode != 0o600 {
						t.Errorf("%s: mode %#o, want 0600", f.Path, f.Mode)
					}
				}
				if f.Marker == "" {
					continue
				}
				for k, v := range f.Merge {
					var obj map[string]json.RawMessage
					if json.Unmarshal(v, &obj) == nil && obj != nil {
						if string(obj[f.Marker]) != "true" {
							t.Errorf("%s: the value of %s has no marker %s=true", f.Path, k, f.Marker)
						}
						continue
					}
					if w := second[i].Merge[k]; !bytes.Equal(v, w) {
						t.Errorf("%s: the value of %s has no marker and changes with the tokens: %s, then %s", f.Path, k, v, w)
					}
				}
			}
		})
	}
}

// TestOAuthFileValues checks the values that the agents read.
func TestOAuthFileValues(t *testing.T) {
	claude, _ := agents.Lookup("claude")
	files, err := claude.AgentFiles(claudeFull)
	if err != nil {
		t.Fatal(err)
	}
	var creds struct {
		ClaudeAiOauth struct {
			AccessToken      string   `json:"accessToken"`
			RefreshToken     string   `json:"refreshToken"`
			ExpiresAt        int64    `json:"expiresAt"`
			Scopes           []string `json:"scopes"`
			SubscriptionType string   `json:"subscriptionType"`
		} `json:"claudeAiOauth"`
	}
	decodeMerge(t, files, ".claude/.credentials.json", &creds)
	c := creds.ClaudeAiOauth
	if c.AccessToken != claudeFull.Access || c.RefreshToken != claudeFull.Refresh || c.ExpiresAt != goldenExpiry.UnixMilli() ||
		!slices.Equal(c.Scopes, claudeFull.Scopes) || c.SubscriptionType != "max" {
		t.Errorf("claudeAiOauth = %+v", c)
	}
	var acct struct {
		OAuthAccount map[string]any `json:"oauthAccount"`
	}
	decodeMerge(t, files, ".claude.json", &acct)
	if acct.OAuthAccount["accountUuid"] != claudeFull.Account.ID || acct.OAuthAccount["emailAddress"] != claudeFull.Account.Email ||
		acct.OAuthAccount["organizationName"] != claudeFull.Account.OrgName {
		t.Errorf("oauthAccount = %v", acct.OAuthAccount)
	}
	// The account has the marker, and the file is not KeepIfSet. A
	// template layer can hold the account of an earlier login in
	// ~/.claude.json, and a new login must replace that account. An
	// account that Claude Code wrote has no marker, so it stays.
	for _, f := range files {
		if f.Path != ".claude.json" {
			continue
		}
		if f.KeepIfSet || f.Marker != agents.FileMarker {
			t.Errorf(".claude.json: KeepIfSet %v, marker %q; want no KeepIfSet and the marker %q", f.KeepIfSet, f.Marker, agents.FileMarker)
		}
		var marked struct {
			OAuthAccount map[string]any `json:"oauthAccount"`
		}
		if err := json.Unmarshal(f.Merge["oauthAccount"], &marked.OAuthAccount); err != nil || marked.OAuthAccount[agents.FileMarker] != true {
			t.Errorf("oauthAccount has no %s=true: %s", agents.FileMarker, f.Merge["oauthAccount"])
		}
	}

	// With no scopes, the file has the scopes of a refresh of Claude
	// Code, which have user:inference. With no account, there is no
	// ~/.claude.json.
	files, err = claude.AgentFiles(claudeMinimal)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 {
		t.Errorf("%d files with no account, want 1", len(files))
	}
	decodeMerge(t, files, ".claude/.credentials.json", &creds)
	p, _ := oauth.ProviderForService("anthropic")
	if !slices.Equal(creds.ClaudeAiOauth.Scopes, p.RefreshScopes) || !slices.Contains(creds.ClaudeAiOauth.Scopes, "user:inference") {
		t.Errorf("default scopes %q, want the refresh scopes %q", creds.ClaudeAiOauth.Scopes, p.RefreshScopes)
	}

	codex, _ := agents.Lookup("codex")
	files, err = codex.AgentFiles(codexFull)
	if err != nil {
		t.Fatal(err)
	}
	var auth struct {
		APIKey      *string `json:"OPENAI_API_KEY"`
		AuthMode    string  `json:"auth_mode"`
		LastRefresh string  `json:"last_refresh"`
		Tokens      struct {
			IDToken      string  `json:"id_token"`
			AccessToken  string  `json:"access_token"`
			RefreshToken string  `json:"refresh_token"`
			AccountID    *string `json:"account_id"`
		} `json:"tokens"`
	}
	decodeMerge(t, files, ".codex/auth.json", &auth)
	tk := auth.Tokens
	if auth.APIKey != nil || auth.AuthMode != "chatgpt" || tk.IDToken != codexFull.ID || tk.AccessToken != codexFull.Access ||
		tk.RefreshToken != codexFull.Refresh || tk.AccountID == nil || *tk.AccountID != "acct-0001" {
		t.Errorf("auth.json = %+v", auth)
	}
	if _, err := time.Parse(time.RFC3339, auth.LastRefresh); err != nil {
		t.Errorf("last_refresh %q: %v", auth.LastRefresh, err)
	}

	gemini, _ := agents.Lookup("gemini")
	files, err = gemini.AgentFiles(geminiFull)
	if err != nil {
		t.Fatal(err)
	}
	var gc struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
		Scope        string `json:"scope"`
		TokenType    string `json:"token_type"`
		ExpiryDate   int64  `json:"expiry_date"`
	}
	decodeMerge(t, files, ".gemini/oauth_creds.json", &gc)
	if gc.AccessToken != geminiFull.Access || gc.RefreshToken != geminiFull.Refresh || gc.IDToken != geminiFull.ID ||
		gc.Scope != strings.Join(geminiFull.Scopes, " ") || gc.TokenType != "Bearer" || gc.ExpiryDate != goldenExpiry.UnixMilli() {
		t.Errorf("oauth_creds.json = %+v", gc)
	}
	var settings struct {
		Security struct {
			Auth struct {
				SelectedType string `json:"selectedType"`
			} `json:"auth"`
		} `json:"security"`
	}
	decodeMerge(t, files, ".gemini/settings.json", &settings)
	if settings.Security.Auth.SelectedType != "oauth-personal" {
		t.Errorf("settings.json has the auth type %q, want oauth-personal", settings.Security.Auth.SelectedType)
	}
	var accounts struct {
		Active string `json:"active"`
	}
	decodeMerge(t, files, ".gemini/google_accounts.json", &accounts)
	if accounts.Active != geminiFull.Account.Email {
		t.Errorf("google_accounts.json has the account %q", accounts.Active)
	}
	for _, f := range files {
		if !f.KeepIfSet || f.Marker != "" {
			t.Errorf("%s: KeepIfSet %v, marker %q; want KeepIfSet and no marker", f.Path, f.KeepIfSet, f.Marker)
		}
	}

	// With no scopes, the file has the scopes of a login of Gemini CLI.
	// With no refresh token, no ID token, no expiry time and no account,
	// the file has no such key, and there is no google_accounts.json.
	files, err = gemini.AgentFiles(geminiMinimal)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Errorf("%d files with no account, want 2", len(files))
	}
	gp, _ := oauth.ProviderForService("google")
	decodeMerge(t, files, ".gemini/oauth_creds.json", &gc)
	if gc.Scope != strings.Join(gp.Scopes, " ") {
		t.Errorf("default scope %q, want the scopes of the provider", gc.Scope)
	}
	for _, f := range files {
		for _, k := range []string{"refresh_token", "id_token", "expiry_date"} {
			if _, ok := f.Merge[k]; ok {
				t.Errorf("%s has %s with no value for it", f.Path, k)
			}
		}
	}
}

// decodeMerge decodes the merge keys of the file with the path into v.
func decodeMerge(t *testing.T, files []agents.GuestFile, path string, v any) {
	t.Helper()
	for _, f := range files {
		if f.Path != path {
			continue
		}
		b, err := json.Marshal(f.Merge)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, v); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Fatalf("no file %s", path)
}

// TestOAuthErrors checks that an adapter refuses tokens that the agent
// cannot use, and that the error text has no token.
func TestOAuthErrors(t *testing.T) {
	claude, _ := agents.Lookup("claude")
	codex, _ := agents.Lookup("codex")
	gemini, _ := agents.Lookup("gemini")
	noAccess := claudeFull
	noAccess.Access = ""
	geminiNoAccess := geminiFull
	geminiNoAccess.Access = ""
	noID := codexFull
	noID.ID = ""
	tests := []struct {
		a  agents.Agent
		tk agents.GuestTokens
	}{
		{claude, noAccess},
		{codex, noID},
		{codex, agents.GuestTokens{ID: codexFull.ID}},
		{gemini, geminiNoAccess},
	}
	for _, tc := range tests {
		files, err := tc.a.AgentFiles(tc.tk)
		if err == nil || files != nil {
			t.Errorf("%s: files %v, error %v", tc.a.Name, files, err)
			continue
		}
		for _, s := range []string{tc.tk.Access, tc.tk.Refresh, tc.tk.ID} {
			if s != "" && strings.Contains(err.Error(), s) {
				t.Errorf("%s: the error %q has a token", tc.a.Name, err)
			}
		}
	}
	shell, _ := agents.Lookup("shell")
	if files, err := shell.AgentFiles(claudeFull); files != nil || err != nil {
		t.Errorf("shell: files %v, error %v", files, err)
	}
}

// TestOAuthCopies checks that AgentFiles returns copies, sorted by path,
// and that the JSON form of an adapter has no OAuth field.
func TestOAuthCopies(t *testing.T) {
	claude, _ := agents.Lookup("claude")
	files, err := claude.AgentFiles(claudeFull)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.IsSortedFunc(files, func(a, b agents.GuestFile) int { return strings.Compare(a.Path, b.Path) }) {
		t.Errorf("files not sorted: %v", files)
	}
	files[0].Merge["x"] = json.RawMessage("1")
	again, _ := claude.AgentFiles(claudeFull)
	if _, ok := again[0].Merge["x"]; ok {
		t.Error("AgentFiles returns shared maps")
	}
	b, err := json.Marshal(claude)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(b)), "oauth") {
		t.Errorf("the JSON of an adapter has the OAuth adapter: %s", b)
	}
	for _, v := range []any{claudeFull, files[0]} {
		var buf bytes.Buffer
		logText(&buf, v)
		for _, s := range []string{claudeFull.Access, claudeFull.Refresh} {
			if strings.Contains(buf.String(), s) {
				t.Errorf("the log text of %T has a placeholder: %s", v, buf.String())
			}
		}
	}
}

// logText writes v as a log value with the text handler of log/slog.
func logText(w io.Writer, v any) {
	slog.New(slog.NewTextHandler(w, nil)).Info("test", "value", v)
}

// TestOAuthRules is the consistency test of the OAuth adapters: the
// service of each adapter has a built-in OAuth provider, the agent binds
// the service, and the rules of the agent and the rules label of its
// template Dockerfile allow each host of the provider. So the BROWSER
// policy check of a login URL, the token endpoint and the API pass in a
// sandbox that runs the agent with the default policy.
func TestOAuthRules(t *testing.T) {
	for _, a := range oauthAgents(t) {
		t.Run(a.Name, func(t *testing.T) {
			p, ok := oauth.ProviderForService(a.OAuth.Service)
			if !ok {
				t.Fatalf("the service %q has no OAuth provider", a.OAuth.Service)
			}
			if !slices.Contains(a.Services, a.OAuth.Service) {
				t.Errorf("the services %q do not have the OAuth service %s", a.Services, a.OAuth.Service)
			}
			hosts := providerHosts(t, p)
			dir, ok := templateDir(a.Template)
			if !ok {
				t.Fatalf("template %q is not an official template", a.Template)
			}
			data, err := os.ReadFile(filepath.Join(repoRoot, "templates", dir, "Dockerfile"))
			if err != nil {
				t.Fatal(err)
			}
			var label []string
			if err := json.Unmarshal([]byte(dockerfileLabels(t, string(data))["io.sandpit.agent.rules"]), &label); err != nil {
				t.Fatalf("rules label: %v", err)
			}
			for _, h := range hosts {
				rule := h + ":443"
				if !slices.Contains(a.Rules, rule) {
					t.Errorf("the adapter rules %q do not have %s", a.Rules, rule)
				}
				if !slices.Contains(label, rule) {
					t.Errorf("the rules label of templates/%s %q does not have %s", dir, label, rule)
				}
			}
		})
	}
}

// providerHosts returns the hosts of the endpoints of a provider that a
// sandbox can reach. The manual redirect page is left out: the browser of
// the user opens it on the host, and the guest never does. (The manual page
// of anthropic is on a token host, which is in the list.)
func providerHosts(t *testing.T, p oauth.Provider) []string {
	t.Helper()
	urls := append(append(slices.Clone(p.AuthorizeURLs), p.TokenURLs...), p.RevokeURL, p.ProfileURL)
	if d := p.Device; d != nil {
		urls = append(urls, d.UserCodeURL, d.TokenURL, d.VerificationURL, d.RedirectURI)
	}
	hosts := append(slices.Clone(p.APIHosts), p.TokenHosts...)
	for _, s := range urls {
		if s == "" {
			continue
		}
		u, err := url.Parse(s)
		if err != nil || u.Scheme != "https" || u.Port() != "" {
			t.Fatalf("provider %s: URL %q", p.Name, s)
		}
		hosts = append(hosts, u.Hostname())
	}
	slices.Sort(hosts)
	return slices.Compact(hosts)
}
