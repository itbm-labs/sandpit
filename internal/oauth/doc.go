// Package oauth keeps the OAuth logins of agents on the host.
//
// An agent such as Claude Code, Codex or Gemini CLI can sign in with an
// account instead of an API key. The daemon keeps the real tokens on the
// host, in the secret store. A guest gets only placeholder tokens. The
// gateway puts the real token into each request to the API host of the
// provider, and it does each token refresh on the host.
//
// This package has the parts that do not need the daemon:
//
//   - Provider: the client ID, the endpoints, the redirect forms and the
//     limits of each built-in provider (anthropic, openai and google). The
//     values come from the pinned agent versions. Tests make their own
//     providers with the URLs of fake servers.
//   - Token: the OAuth record that the secret store keeps for a service
//     and a scope. The stored form is JSON with the marker
//     "sandpit_oauth": 1, so that IsToken can tell it from an API key.
//   - TokenRequest and TokenResponse: strict parsers of the token endpoint
//     messages that a guest sends and that a provider answers.
//   - NewPKCE and NewState: the random values of a login on the host.
//   - JWTClaims, JWTExpiry and PlaceholderJWT: the JSON Web Token helpers.
//     Codex reads the claims of its tokens, so its placeholders keep the
//     real header and payload and get a random signature.
//   - State: the placeholders that each sandbox got, in a file of the state
//     folder. It keeps the current generation and the 2 earlier
//     generations of each sandbox and service. It holds no real token.
//   - Refresher: the token refresh on the host. It refreshes a record of
//     the secret store shortly before its access token expires. For each
//     record, it makes at most one upstream refresh at a time and at most
//     one in each 30 seconds. It writes the new record only when the
//     stored record still has the refresh token that it sent. When the
//     provider refuses the refresh token, it marks the record with
//     NeedsLogin and sends an alert.
//   - ParseBrowserURL, Provider.MatchAuthorize and Decide: the checks of a
//     URL from the BROWSER shim of a sandbox. ParseBrowserURL takes only
//     https URLs on port 443 with an ASCII host, and makes the canonical
//     form that the daemon opens. MatchAuthorize tells if a URL is a login
//     URL of a provider. Decide applies a rate limit (BrowserLimiter), the
//     network policy of the sandbox as for an HTTP GET request, and the
//     earlier answers of browser approvals (BrowserGrants). It opens
//     nothing and asks nothing: the caller does that.
//   - Proxy: the OAuth endpoints of the providers in the gateway (see
//     proxy.go). A code exchange of the agent client goes to the
//     provider. The proxy keeps the real tokens in the secret scope of the
//     sandbox, and gives the guest new placeholders. The host answers a
//     refresh that has a refresh placeholder: the proxy refreshes the
//     record with the Refresher when it expires within
//     GuestRefreshMargin. A guest refresh token never goes to the
//     provider. A token exchange and a blocked endpoint get a
//     *BlockedError, which the gateway sends to the guest with the rule ID
//     policy.RuleOAuthBlocked. A revoke gets a local answer, and the proxy
//     forgets the placeholders of the service in the sandbox. The proxy
//     reads at most MaxTokenRequest bytes of a request and
//     MaxTokenResponse bytes of an answer.
//   - GuestTokens, BrowserRequest, BrowserResult, Redirector, LoginMethod,
//     HostLogin and LoginResult: the types that the sandbox manager, the
//     gateway and the API server share with this package.
//
// Manager joins these parts for the daemon. It holds the State, the
// Refresher and the Proxy of the gateway. It gives the sandbox manager the
// placeholders and handles the URLs of the BROWSER shim: it opens a login
// URL on the host, and first opens the redirect forward of the login in
// the sandbox (see guestlogin.go).
//
// The Manager also runs the logins on the host (StartHostLogin, SubmitCode
// and Cancel; see hostlogin.go). A browser login listens on a loopback
// port of the host for the redirect of the provider. In a manual login,
// the user copies a code from the browser. In a device login, the user
// types a code on a page of the provider. The Manager exchanges the code
// on the host and saves the record in the global scope or in the scope of
// a sandbox.
//
// All data from a guest is untrusted. The parsers set a size limit on each
// input, refuse duplicate keys and refuse bad UTF-8. No error text or log
// value of this package contains a token, a code, a PKCE verifier or a
// state value. The fmt output of Token, TokenRequest and TokenResponse also
// has none of them. HostLogin.AuthorizeURL, BrowserRequest.URL and
// BrowserDecision.URL have the state value of a login: show them only to
// the user.
package oauth
