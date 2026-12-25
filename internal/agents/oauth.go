package agents

import (
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"
)

// The OAuth adapters.
//
// An agent that can sign in with a subscription account has an OAuth
// adapter (Agent.OAuth). The daemon keeps the real tokens of the login on
// the host (package oauth), and the guest gets only placeholder tokens. At
// each start, the daemon gives the placeholders of the sandbox to the
// adapter, and the adapter returns the credential files of the agent. The
// guest agent writes these files before the agent starts, so the agent is
// signed in. After a login, the daemon sends the files to a running
// sandbox too.
//
// The guest agent merges the top-level JSON keys of each file into the
// file in the home folder of the agent user (see guestproto.AgentFile).
// A file with a Marker keeps all of its data when a merge key holds a
// value with no marker key, because Sandpit did not write that value. An
// example is a login that the user made in the sandbox. So each object
// value that an adapter writes has the key FileMarker. Each other value
// (a string, a number or null) must be the same for all tokens, because
// it can have no marker: a value that changes would keep the file of an
// earlier start.
//
// Package agents does not import package oauth. GuestTokens and GuestFile
// are plain copies of the types of package oauth and package guestproto,
// and the sandbox manager converts them.

// FileMarker is the JSON key that marks a value that Sandpit wrote in an
// agent file. Its value is true. The agents ignore the key.
const FileMarker = "sandpit_placeholders"

// OAuth is the OAuth adapter of an agent.
type OAuth struct {
	// Service is the credential service that keeps the OAuth login, for
	// example "anthropic". The adapter applies only to a sandbox that
	// binds the service.
	Service string
	// Files returns the credential files of the agent for the
	// placeholder tokens of a sandbox. The text of an error never
	// contains a token.
	Files func(GuestTokens) ([]GuestFile, error)
}

// GuestTokens are the placeholder tokens of one sandbox for the OAuth
// service of an agent, and the data of the login that the files show.
// They have the fields of oauth.GuestTokens. No field is a real token, but
// a placeholder works in its own sandbox, so do not log it.
type GuestTokens struct {
	// Access is the placeholder of the access token. It must not be
	// empty.
	Access string
	// Refresh is the placeholder of the refresh token, or empty.
	Refresh string
	// ID is the placeholder of the ID token, or empty.
	ID string
	// ExpiresAt is the expiry time of the real access token, or zero
	// when it is not known.
	ExpiresAt time.Time
	// Scopes are the scopes of the login.
	Scopes []string
	// Account is the account of the login.
	Account GuestAccount
}

// LogValue makes log/slog write the expiry time and the account email,
// but no placeholder.
func (t GuestTokens) LogValue() slog.Value {
	return slog.GroupValue(
		slog.Time("expires_at", t.ExpiresAt),
		slog.String("account", t.Account.Email),
	)
}

// GuestAccount is the account of a login. It has the fields of
// oauth.Account. The values come from a provider or a guest, so they are
// only text to show.
type GuestAccount struct {
	// Email is the email address of the account.
	Email string
	// ID is the account ID: the account UUID of anthropic, or the
	// ChatGPT account ID of openai.
	ID string
	// OrgID and OrgName name the organisation of the account.
	OrgID   string
	OrgName string
	// Plan is the subscription plan, for example "pro".
	Plan string
	// Tier is the rate limit tier of the plan.
	Tier string
}

// GuestFile is one agent file: a JSON file in the home folder of the
// agent user. It has the fields of guestproto.AgentFile, which tells how
// the guest agent merges the file.
type GuestFile struct {
	// Path is relative to the home folder of the agent user, for example
	// ".codex/auth.json".
	Path string
	// Merge holds the top-level JSON keys to write into the file.
	Merge map[string]json.RawMessage
	// KeepIfSet keeps the value of a key that the file has already.
	KeepIfSet bool
	// Marker is the key that marks the object values that Sandpit
	// writes (FileMarker), or empty.
	Marker string
	// Mode holds the permission bits of the file. Zero keeps the mode of
	// the old file, or gives 0600 to a new file.
	Mode uint32
	// Format, Under and OwnedPrefix tell the format of the file, where the
	// merge keys go and which entries belong to Sandpit (see
	// guestproto.AgentFile). Only a guest agent with
	// guestproto.FeatureAgentFiles2 reads them. The OAuth adapters leave
	// them empty.
	Format      string
	Under       string
	OwnedPrefix string
	// Rule and Owned tell when the guest agent writes a value and which
	// text values belong to Sandpit (see guestproto.AgentFile). Only a
	// guest agent with guestproto.FeatureAgentFiles3 reads them. The setup
	// adapters use them.
	Rule  string
	Owned []string
}

// LogValue makes log/slog write the path and the merge keys, but no
// value.
func (f GuestFile) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("path", f.Path),
		slog.Any("keys", slices.Sorted(maps.Keys(f.Merge))),
	)
}

// clone returns a deep copy of f.
func (f GuestFile) clone() GuestFile {
	if f.Merge != nil {
		m := make(map[string]json.RawMessage, len(f.Merge))
		for k, v := range f.Merge {
			m[k] = slices.Clone(v)
		}
		f.Merge = m
	}
	f.Owned = slices.Clone(f.Owned)
	return f
}

// Errors of the adapters. They never contain a token.
var (
	errNoAccess  = errors.New("the login has no access token")
	errNoIDToken = errors.New("the login has no ID token, and Codex needs one")
)

// rawJSON encodes v. The values of this file always encode.
func rawJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic("agents: " + err.Error())
	}
	return b
}

// optional returns nil for an empty text, so that it encodes as null.
func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// Claude Code (@anthropic-ai/claude-code 2.1.332).
//
// Claude Code reads its login from ~/.claude/.credentials.json, key
// claudeAiOauth, and the account from ~/.claude.json, key oauthAccount.
// It uses the login for inference only when the scopes have
// user:inference. It refreshes the access token at the token endpoint of
// platform.claude.com, which the gateway answers on the host.

// claudeScopes are the scopes of the credentials file when the login has
// no scopes: the scopes of a refresh of Claude Code.
var claudeScopes = []string{
	"user:profile", "user:inference", "user:sessions:claude_code",
	"user:mcp_servers", "user:file_upload", "user:plugins",
}

// claudeCredentials is the value of the key claudeAiOauth. The fields have
// the order of Claude Code.
type claudeCredentials struct {
	AccessToken  string  `json:"accessToken"`
	RefreshToken *string `json:"refreshToken"`
	// ExpiresAt is in milliseconds since the Unix epoch, or null.
	ExpiresAt        *int64   `json:"expiresAt"`
	Scopes           []string `json:"scopes"`
	SubscriptionType *string  `json:"subscriptionType"`
	RateLimitTier    *string  `json:"rateLimitTier"`
	// Marker is the key FileMarker.
	Marker bool `json:"sandpit_placeholders"`
}

// claudeAccount is the value of the key oauthAccount.
type claudeAccount struct {
	AccountUUID      string `json:"accountUuid,omitempty"`
	EmailAddress     string `json:"emailAddress,omitempty"`
	OrganizationUUID string `json:"organizationUuid,omitempty"`
	OrganizationName string `json:"organizationName,omitempty"`
	// Marker is the key FileMarker.
	Marker bool `json:"sandpit_placeholders"`
}

// claudeFiles is the Files function of the claude adapter. The credentials
// file has mode 0600, as Claude Code writes it. The account goes into
// ~/.claude.json only when the login has an account ID or an email
// address. The account has the marker, so the guest agent replaces an
// account that Sandpit wrote, also one that a template layer holds from
// an earlier login, and keeps an account that Claude Code wrote.
func claudeFiles(t GuestTokens) ([]GuestFile, error) {
	if t.Access == "" {
		return nil, errNoAccess
	}
	creds := claudeCredentials{
		AccessToken:      t.Access,
		RefreshToken:     optional(t.Refresh),
		Scopes:           slices.Clone(t.Scopes),
		SubscriptionType: optional(t.Account.Plan),
		RateLimitTier:    optional(t.Account.Tier),
		Marker:           true,
	}
	if len(creds.Scopes) == 0 {
		creds.Scopes = slices.Clone(claudeScopes)
	}
	if !t.ExpiresAt.IsZero() {
		ms := t.ExpiresAt.UnixMilli()
		creds.ExpiresAt = &ms
	}
	files := []GuestFile{{
		Path:   ".claude/.credentials.json",
		Merge:  map[string]json.RawMessage{"claudeAiOauth": rawJSON(creds)},
		Marker: FileMarker,
		Mode:   0o600,
	}}
	if a := t.Account; a.ID != "" || a.Email != "" {
		files = append(files, GuestFile{
			Path: ".claude.json",
			Merge: map[string]json.RawMessage{"oauthAccount": rawJSON(claudeAccount{
				AccountUUID:      a.ID,
				EmailAddress:     a.Email,
				OrganizationUUID: a.OrgID,
				OrganizationName: a.OrgName,
				Marker:           true,
			})},
			Marker: FileMarker,
		})
	}
	return files, nil
}

// Codex CLI (@openai/codex 0.172.0).
//
// Codex reads its login from ~/.codex/auth.json. It needs the ID token: it
// reads the account and the plan from its claims. The placeholders of the
// access and ID tokens keep the claims of the real tokens, so Codex sees
// the real expiry time. Codex uses the login only when the file has
// last_refresh. It reads last_refresh only when the access token has no
// expiry time, and then it refreshes the tokens at the token endpoint,
// which the gateway answers on the host.

// codexLastRefresh is the value of last_refresh. It is a fixed time, so
// that the file is the same at each start for the same placeholders, and
// the guest agent replaces a file that Sandpit wrote (see the package
// comment of the OAuth adapters).
const codexLastRefresh = "1970-01-01T00:00:00Z"

// codexTokens is the value of the key tokens.
type codexTokens struct {
	IDToken      string `json:"id_token"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	// AccountID is the ChatGPT account ID, or null.
	AccountID *string `json:"account_id"`
	// Marker is the key FileMarker.
	Marker bool `json:"sandpit_placeholders"`
}

// codexFiles is the Files function of the codex adapter. OPENAI_API_KEY is
// null: an API key that the user set in the file has no marker, so the
// guest agent keeps that file.
func codexFiles(t GuestTokens) ([]GuestFile, error) {
	switch {
	case t.Access == "":
		return nil, errNoAccess
	case t.ID == "":
		return nil, errNoIDToken
	}
	tokens := codexTokens{
		IDToken:      t.ID,
		AccessToken:  t.Access,
		RefreshToken: t.Refresh,
		AccountID:    optional(t.Account.ID),
		Marker:       true,
	}
	return []GuestFile{{
		Path: ".codex/auth.json",
		Merge: map[string]json.RawMessage{
			"OPENAI_API_KEY": json.RawMessage("null"),
			"auth_mode":      rawJSON("chatgpt"),
			"last_refresh":   rawJSON(codexLastRefresh),
			"tokens":         rawJSON(tokens),
		},
		Marker: FileMarker,
		Mode:   0o600,
	}}, nil
}

// Gemini CLI (@google/gemini-cli 0.71.1).
//
// Gemini CLI reads its Google login from ~/.gemini/oauth_creds.json: the
// fields of a token answer of Google, and expiry_date in milliseconds since
// the Unix epoch. It uses the login when the auth type in
// ~/.gemini/settings.json is oauth-personal (security.auth.selectedType).
// At the start, it checks the access token at the tokeninfo endpoint of
// oauth2.googleapis.com, where the gateway writes the real token. It
// refreshes the token at the token endpoint when it expires within five
// minutes, and the gateway answers the refresh on the host. It reads the
// account from ~/.gemini/google_accounts.json, key active. When that file
// has no account, Gemini CLI asks www.googleapis.com for it, which Sandpit
// does not bind.
//
// The values of oauth_creds.json are strings and numbers, which can have no
// marker. So each file of Gemini CLI uses KeepIfSet: Sandpit writes a key
// only when the file does not have it. A login that the user makes with
// Gemini CLI in the sandbox writes its own placeholders, and Sandpit keeps
// them. The placeholders of a sandbox stay the same from start to start, so
// the file of an earlier start still works.

// geminiScopes are the scopes of oauth_creds.json when the login has no
// scopes: the scopes of a login of Gemini CLI.
var geminiScopes = []string{
	"https://www.googleapis.com/auth/cloud-platform",
	"https://www.googleapis.com/auth/userinfo.email",
	"https://www.googleapis.com/auth/userinfo.profile",
}

// geminiAuthType is the auth type of a Google login in the settings of
// Gemini CLI.
const geminiAuthType = "oauth-personal"

// geminiFiles is the Files function of the gemini adapter. The credentials
// file has mode 0600, as Gemini CLI writes it. The account goes into
// ~/.gemini/google_accounts.json only when the login has an email address.
func geminiFiles(t GuestTokens) ([]GuestFile, error) {
	if t.Access == "" {
		return nil, errNoAccess
	}
	scopes := t.Scopes
	if len(scopes) == 0 {
		scopes = geminiScopes
	}
	creds := map[string]json.RawMessage{
		"access_token": rawJSON(t.Access),
		"scope":        rawJSON(strings.Join(scopes, " ")),
		"token_type":   rawJSON("Bearer"),
	}
	if t.Refresh != "" {
		creds["refresh_token"] = rawJSON(t.Refresh)
	}
	if t.ID != "" {
		creds["id_token"] = rawJSON(t.ID)
	}
	if !t.ExpiresAt.IsZero() {
		creds["expiry_date"] = rawJSON(t.ExpiresAt.UnixMilli())
	}
	files := []GuestFile{
		{
			Path:      ".gemini/oauth_creds.json",
			Merge:     creds,
			KeepIfSet: true,
			Mode:      0o600,
		},
		{
			Path: ".gemini/settings.json",
			Merge: map[string]json.RawMessage{"security": rawJSON(map[string]any{
				"auth": map[string]any{"selectedType": geminiAuthType},
			})},
			KeepIfSet: true,
		},
	}
	if t.Account.Email != "" {
		files = append(files, GuestFile{
			Path:      ".gemini/google_accounts.json",
			Merge:     map[string]json.RawMessage{"active": rawJSON(t.Account.Email)},
			KeepIfSet: true,
		})
	}
	return files, nil
}

// oauthFiles calls the Files function of an adapter and returns copies of
// the files, sorted by path.
func oauthFiles(o *OAuth, t GuestTokens) ([]GuestFile, error) {
	if o == nil || o.Files == nil {
		return nil, nil
	}
	files, err := o.Files(t)
	if err != nil {
		return nil, err
	}
	out := make([]GuestFile, len(files))
	for i, f := range files {
		out[i] = f.clone()
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// AgentFiles returns the credential files of the OAuth adapter of a for
// the placeholder tokens of a sandbox, sorted by path. It returns no files
// and no error when a has no OAuth adapter. The text of an error never
// contains a token.
func (a Agent) AgentFiles(t GuestTokens) ([]GuestFile, error) { return oauthFiles(a.OAuth, t) }
