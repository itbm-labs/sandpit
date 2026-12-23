// Command oauthclient is a small OAuth client for the OAuth tests of the
// e2e suite. The tests copy it into a sandbox and run it with sandpit
// exec. It acts as an agent in the guest: it uses the client ID, the
// client secret, the endpoints and the encodings of the built-in providers
// of package oauth, as Claude Code, Codex and Gemini CLI do. It sends
// https requests through the proxy of HTTPS_PROXY, and trusts the CA of
// SSL_CERT_FILE.
//
// Usage:
//
//	oauthclient login -provider P -out FILE [-port N]
//	oauthclient manual-url -provider P -session FILE
//	oauthclient manual-code -provider P -session FILE -out FILE < CODE
//	oauthclient refresh -provider P -in FILE -out FILE
//	oauthclient api -provider P -in FILE
//	oauthclient exchange -in FILE
//	oauthclient revoke -in FILE
//	oauthclient create-key -in FILE
//	oauthclient tokeninfo -in FILE
//
// P is "anthropic", "openai" or "google". The commands are:
//
//   - login: listen on a loopback port (port 0 takes a free port; the
//     default is the first fixed port of the provider, or 0), open the
//     authorize URL with the program of BROWSER, wait for the redirect
//     with the code, check the state value, and exchange the code. The
//     answer of the token endpoint goes to the out file.
//   - manual-url: start a manual login, as Gemini CLI does with no
//     browser. Make a state value and a PKCE verifier, keep them in the
//     session file, and write the authorize URL with the manual redirect
//     URI of the provider in the result.
//   - manual-code: read the code that the page of the provider shows from
//     stdin, and exchange it with the PKCE verifier of the session file.
//     The answer of the token endpoint goes to the out file.
//   - refresh: send a refresh with the refresh token of the in file. The
//     answer goes to the out file.
//   - api: send a request to the API host of the provider with the access
//     token of the in file.
//   - exchange: send a token exchange (RFC 8693) of the ID token of the in
//     file to the token endpoint of openai, as Codex does to get an API
//     key.
//   - revoke: revoke the refresh token of the in file at the revoke
//     endpoint of openai.
//   - create-key: send the request of Claude Code that makes an API key
//     with the access token of the in file.
//   - tokeninfo: send the access token of the in file to the token
//     information endpoint of Google, as Gemini CLI does.
//
// An in file is the answer of a token endpoint, the credentials file of
// Claude Code, the auth.json file of Codex, or the oauth_creds.json file
// of Gemini CLI.
//
// Each command writes one JSON line to stdout: the HTTP status, the error
// code of an error answer, expires_in, for login the redirect port and
// the exit code of the browser, and for manual-url the authorize URL. The
// line has no token. The exit code is 0
// when the request got an answer, 1 when it did not, and 2 for a usage
// error.
package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/oauth"
)

// Limits of the client.
const (
	// maxFile is the largest in file.
	maxFile = 1 << 20
	// maxAnswer is the largest answer that the client reads.
	maxAnswer = 1 << 20
	// loginTimeout is the longest wait for the redirect of a login.
	loginTimeout = 3 * time.Minute
)

// result is the line that a command writes to stdout.
type result struct {
	Status       int    `json:"status"`
	Error        string `json:"error,omitempty"`
	Detail       string `json:"detail,omitempty"`
	ExpiresIn    int64  `json:"expires_in,omitempty"`
	RedirectPort int    `json:"redirect_port,omitempty"`
	BrowserExit  *int   `json:"browser_exit,omitempty"`
	AuthorizeURL string `json:"authorize_url,omitempty"`
}

// googleTokenInfoURL is the token information endpoint of Google.
const googleTokenInfoURL = "https://oauth2.googleapis.com/tokeninfo"

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	provider := fs.String("provider", oauth.ProviderAnthropic, "the provider: anthropic, openai or google")
	in := fs.String("in", "", "the file with the tokens")
	out := fs.String("out", "", "the file for the answer of the token endpoint")
	port := fs.Int("port", -1, "the loopback port of a login (0: a free port)")
	session := fs.String("session", "", "the file with the state of a manual login")
	_ = fs.Parse(os.Args[2:])
	p, ok := oauth.LookupProvider(*provider)
	if !ok {
		usage()
	}
	var r result
	var err error
	switch os.Args[1] {
	case "login":
		if *out == "" {
			usage()
		}
		r, err = login(p, *port, *out)
	case "manual-url":
		if *session == "" {
			usage()
		}
		r, err = manualURL(p, *session)
	case "manual-code":
		if *session == "" || *out == "" {
			usage()
		}
		r, err = manualCode(p, *session, *out)
	case "refresh":
		if *in == "" || *out == "" {
			usage()
		}
		r, err = refresh(p, *in, *out)
	case "api":
		r, err = api(p, *in)
	case "exchange":
		p, _ = oauth.LookupProvider(oauth.ProviderOpenAI)
		r, err = exchange(p, *in)
	case "revoke":
		p, _ = oauth.LookupProvider(oauth.ProviderOpenAI)
		r, err = revoke(p, *in)
	case "create-key":
		p, _ = oauth.LookupProvider(oauth.ProviderAnthropic)
		r, err = createKey(p, *in)
	case "tokeninfo":
		r, err = tokenInfo(*in)
	default:
		usage()
	}
	if err != nil {
		r.Detail = err.Error()
	}
	b, _ := json.Marshal(r)
	fmt.Println(string(b))
	if err != nil {
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: oauthclient login|manual-url|manual-code|refresh|api|exchange|revoke|create-key|tokeninfo [-provider P] [-in FILE] [-out FILE] [-port N] [-session FILE]")
	os.Exit(2)
}

// tokens are the tokens of an in file.
type tokens struct {
	Access, Refresh, ID string
}

// readTokens reads the tokens of an in file: the answer of a token
// endpoint, the credentials file of Claude Code or the auth.json file of
// Codex.
func readTokens(path string) (tokens, error) {
	if path == "" {
		return tokens{}, errors.New("no in file")
	}
	f, err := os.Open(path)
	if err != nil {
		return tokens{}, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil || len(b) > maxFile {
		return tokens{}, errors.New("the in file cannot be read or is too large")
	}
	var v struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		ID      string `json:"id_token"`
		Claude  *struct {
			Access  string `json:"accessToken"`
			Refresh string `json:"refreshToken"`
		} `json:"claudeAiOauth"`
		Codex *struct {
			Access  string `json:"access_token"`
			Refresh string `json:"refresh_token"`
			ID      string `json:"id_token"`
		} `json:"tokens"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return tokens{}, errors.New("the in file is not a JSON object")
	}
	t := tokens{v.Access, v.Refresh, v.ID}
	if c := v.Claude; c != nil {
		t = tokens{Access: c.Access, Refresh: c.Refresh}
	}
	if c := v.Codex; c != nil {
		t = tokens{c.Access, c.Refresh, c.ID}
	}
	return t, nil
}

// send sends a request and reads the answer. The answer goes to the out
// file when out is not empty.
func send(req *http.Request, out string) (result, []byte, error) {
	ctx, cancel := context.WithTimeout(req.Context(), 90*time.Second)
	defer cancel()
	res, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return result{}, nil, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer+1))
	if err != nil || len(b) > maxAnswer {
		return result{Status: res.StatusCode}, nil, errors.New("the answer cannot be read or is too large")
	}
	r := result{Status: res.StatusCode}
	var v struct {
		Error     json.RawMessage `json:"error"`
		ExpiresIn int64           `json:"expires_in"`
	}
	if json.Unmarshal(b, &v) == nil {
		r.ExpiresIn = v.ExpiresIn
		var s string
		var o struct {
			Type string `json:"type"`
		}
		switch {
		case json.Unmarshal(v.Error, &s) == nil:
			r.Error = s
		case json.Unmarshal(v.Error, &o) == nil:
			r.Error = o.Type
		}
	}
	if out != "" {
		if err := os.WriteFile(out, b, 0o600); err != nil {
			return r, b, err
		}
	}
	return r, b, nil
}

// postToken sends a token request to the first token URL of p.
func postToken(p oauth.Provider, tr oauth.TokenRequest, out string) (result, error) {
	ct, body, err := tr.Encode()
	if err != nil {
		return result{}, err
	}
	req, err := http.NewRequest(http.MethodPost, p.TokenURLs[0], bytes.NewReader(body))
	if err != nil {
		return result{}, err
	}
	req.Header.Set("Content-Type", ct)
	req.Header.Set("Accept", "application/json")
	r, _, err := send(req, out)
	return r, err
}

// login runs a login of the provider p with a loopback redirect.
func login(p oauth.Provider, port int, out string) (result, error) {
	if port < 0 {
		port = 0
		if len(p.LoopbackPorts) > 0 {
			port = int(p.LoopbackPorts[0])
		}
	}
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return result{}, err
	}
	defer ln.Close()
	got := uint16(ln.Addr().(*net.TCPAddr).Port)
	r := result{RedirectPort: int(got)}
	state := oauth.NewState()
	verifier, challenge := oauth.NewPKCE()
	redirect := p.RedirectURI(got)
	authURL, err := p.AuthorizeURL(redirect, state, challenge)
	if err != nil {
		return r, err
	}

	codes := make(chan string, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+p.RedirectPaths[0], func(w http.ResponseWriter, req *http.Request) {
		q := req.URL.Query()
		if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 || q.Get("code") == "" {
			http.Error(w, "The login answer is not valid.", http.StatusBadRequest)
			return
		}
		select {
		case codes <- q.Get("code"):
		default:
		}
		_, _ = io.WriteString(w, "<html><body>The login is complete. You can close this page.</body></html>")
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	// The browser program ends after the redirect, so the server must
	// already run.
	browser := os.Getenv("BROWSER")
	if browser == "" {
		return r, errors.New("BROWSER is not set")
	}
	exited := make(chan int, 1)
	go func() {
		cmd := exec.Command(browser, authURL)
		cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
		err := cmd.Run()
		code := 0
		var ee *exec.ExitError
		switch {
		case errors.As(err, &ee):
			code = ee.ExitCode()
		case err != nil:
			code = -1
		}
		exited <- code
	}()
	var code string
	select {
	case code = <-codes:
	case c := <-exited:
		r.BrowserExit = &c
		select {
		case code = <-codes:
		case <-time.After(loginTimeout):
			return r, errors.New("no redirect with a code came")
		}
	case <-time.After(loginTimeout):
		return r, errors.New("no redirect with a code came")
	}
	if r.BrowserExit == nil {
		select {
		case c := <-exited:
			r.BrowserExit = &c
		case <-time.After(30 * time.Second):
		}
	}
	tr := oauth.TokenRequest{
		Encoding:     p.TokenEncoding,
		GrantType:    oauth.GrantAuthorizationCode,
		ClientID:     p.ClientID,
		ClientSecret: p.ClientSecret,
		Code:         code,
		RedirectURI:  redirect,
		CodeVerifier: verifier,
	}
	if p.Name == oauth.ProviderAnthropic {
		// Claude Code sends the state value with the code.
		tr.State = state
	}
	tr2, err := postToken(p, tr, out)
	tr2.RedirectPort, tr2.BrowserExit = r.RedirectPort, r.BrowserExit
	return tr2, err
}

// refresh sends a refresh request with the refresh token of the in file.
func refresh(p oauth.Provider, in, out string) (result, error) {
	t, err := readTokens(in)
	if err != nil {
		return result{}, err
	}
	tr := oauth.TokenRequest{
		Encoding:     p.RefreshEncoding,
		GrantType:    oauth.GrantRefreshToken,
		ClientID:     p.ClientID,
		ClientSecret: p.ClientSecret,
		RefreshToken: t.Refresh,
	}
	if p.RefreshScopes != nil {
		tr.Scope = strings.Join(p.RefreshScopes, " ")
	}
	return postToken(p, tr, out)
}

// api sends a request to the API host of p with the access token of the in
// file: GET /v1/models for anthropic, POST /backend-api/codex/responses
// for openai, and POST /v1internal:loadCodeAssist for google.
func api(p oauth.Provider, in string) (result, error) {
	t, err := readTokens(in)
	if err != nil {
		return result{}, err
	}
	var req *http.Request
	switch p.Name {
	case oauth.ProviderAnthropic:
		req, err = http.NewRequest(http.MethodGet, "https://"+p.APIHosts[0]+"/v1/models", nil)
		if err == nil {
			req.Header.Set("anthropic-version", "2023-06-01")
			req.Header.Set("anthropic-beta", oauth.AnthropicBeta)
		}
	case oauth.ProviderGoogle:
		req, err = http.NewRequest(http.MethodPost, "https://"+p.APIHosts[0]+"/v1internal:loadCodeAssist",
			strings.NewReader(`{"metadata":{"ideType":"IDE_UNSPECIFIED","platform":"PLATFORM_UNSPECIFIED","pluginType":"GEMINI"}}`))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
		}
	default:
		req, err = http.NewRequest(http.MethodPost, "https://"+p.APIHosts[0]+"/backend-api/codex/responses",
			strings.NewReader(`{"model":"e2e","input":"Say hi"}`))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
		}
	}
	if err != nil {
		return result{}, err
	}
	req.Header.Set("Authorization", "Bearer "+t.Access)
	r, _, err := send(req, "")
	return r, err
}

// exchange sends the token exchange of Codex: the ID token for an API key.
func exchange(p oauth.Provider, in string) (result, error) {
	t, err := readTokens(in)
	if err != nil {
		return result{}, err
	}
	return postToken(p, oauth.TokenRequest{
		Encoding:         oauth.EncodingForm,
		GrantType:        oauth.GrantTokenExchange,
		ClientID:         p.ClientID,
		SubjectToken:     t.ID,
		SubjectTokenType: "urn:ietf:params:oauth:token-type:id_token",
		RequestedToken:   "openai-api-key",
	}, "")
}

// revoke revokes the refresh token of the in file at the revoke endpoint
// of p.
func revoke(p oauth.Provider, in string) (result, error) {
	t, err := readTokens(in)
	if err != nil {
		return result{}, err
	}
	body, err := json.Marshal(map[string]string{"token": t.Refresh, "token_type_hint": "refresh_token", "client_id": p.ClientID})
	if err != nil {
		return result{}, err
	}
	req, err := http.NewRequest(http.MethodPost, p.RevokeURL, bytes.NewReader(body))
	if err != nil {
		return result{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	r, _, err := send(req, "")
	return r, err
}

// createKey sends the request of Claude Code that makes an API key with
// the access token of the in file.
func createKey(p oauth.Provider, in string) (result, error) {
	t, err := readTokens(in)
	if err != nil {
		return result{}, err
	}
	if len(p.Blocked) == 0 {
		return result{}, errors.New("the provider has no blocked endpoint")
	}
	e := p.Blocked[0]
	req, err := http.NewRequest(e.Method, "https://"+e.Host+e.Path, strings.NewReader("{}"))
	if err != nil {
		return result{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+t.Access)
	req.Header.Set("anthropic-beta", oauth.AnthropicBeta)
	r, _, err := send(req, "")
	return r, err
}

// manualSession is the state of a manual login between manual-url and
// manual-code.
type manualSession struct {
	State    string `json:"state"`
	Verifier string `json:"verifier"`
}

// manualURL starts a manual login of p: it keeps a new state value and a
// new PKCE verifier in the session file, and returns the authorize URL
// with the manual redirect URI.
func manualURL(p oauth.Provider, session string) (result, error) {
	if p.ManualRedirectURL == "" {
		return result{}, errors.New("the provider has no manual redirect URI")
	}
	s := manualSession{State: oauth.NewState()}
	var challenge string
	s.Verifier, challenge = oauth.NewPKCE()
	authURL, err := p.AuthorizeURL(p.ManualRedirectURL, s.State, challenge)
	if err != nil {
		return result{}, err
	}
	b, err := json.Marshal(s)
	if err != nil {
		return result{}, err
	}
	if err := os.WriteFile(session, b, 0o600); err != nil {
		return result{}, err
	}
	return result{AuthorizeURL: authURL}, nil
}

// manualCode ends a manual login of p: it reads the code from stdin and
// exchanges it with the PKCE verifier of the session file.
func manualCode(p oauth.Provider, session, out string) (result, error) {
	b, err := os.ReadFile(session)
	if err != nil {
		return result{}, err
	}
	var s manualSession
	if err := json.Unmarshal(b, &s); err != nil || s.Verifier == "" {
		return result{}, errors.New("the session file is not valid")
	}
	line, err := io.ReadAll(io.LimitReader(os.Stdin, 4096))
	if err != nil {
		return result{}, err
	}
	code := strings.TrimSpace(string(line))
	if code == "" {
		return result{}, errors.New("stdin has no code")
	}
	tr := oauth.TokenRequest{
		Encoding:     p.TokenEncoding,
		GrantType:    oauth.GrantAuthorizationCode,
		ClientID:     p.ClientID,
		ClientSecret: p.ClientSecret,
		Code:         code,
		RedirectURI:  p.ManualRedirectURL,
		CodeVerifier: s.Verifier,
	}
	if p.Name == oauth.ProviderAnthropic {
		tr.State = s.State
	}
	return postToken(p, tr, out)
}

// tokenInfo sends the access token of the in file to the token information
// endpoint of Google, as the Google library of Gemini CLI does: a POST
// with no body and the token in the Authorization header.
func tokenInfo(in string) (result, error) {
	t, err := readTokens(in)
	if err != nil {
		return result{}, err
	}
	req, err := http.NewRequest(http.MethodPost, googleTokenInfoURL, nil)
	if err != nil {
		return result{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded;charset=UTF-8")
	req.Header.Set("Authorization", "Bearer "+t.Access)
	r, _, err := send(req, "")
	return r, err
}
