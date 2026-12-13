// Command oauthclient is a small OAuth client for the OAuth tests of the
// e2e suite. The tests copy it into a sandbox and run it with sandpit
// exec. It acts as an agent in the guest: it uses the client ID, the
// endpoints and the encodings of the built-in providers of package oauth,
// as Claude Code and Codex do. It sends https requests through the proxy
// of HTTPS_PROXY, and trusts the CA of SSL_CERT_FILE.
//
// Usage:
//
//	oauthclient login -provider P -out FILE [-port N]
//	oauthclient refresh -provider P -in FILE -out FILE
//	oauthclient api -provider P -in FILE
//	oauthclient exchange -in FILE
//	oauthclient revoke -in FILE
//	oauthclient create-key -in FILE
//
// P is "anthropic" or "openai". The commands are:
//
//   - login: listen on a loopback port (port 0 takes a free port; the
//     default is the first fixed port of the provider, or 0), open the
//     authorize URL with the program of BROWSER, wait for the redirect
//     with the code, check the state value, and exchange the code. The
//     answer of the token endpoint goes to the out file.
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
//
// An in file is the answer of a token endpoint, the credentials file of
// Claude Code, or the auth.json file of Codex.
//
// Each command writes one JSON line to stdout: the HTTP status, the error
// code of an error answer, expires_in, and for login the redirect port and
// the exit code of the browser. The line has no token. The exit code is 0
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

	"github.com/itbm/sandpit/internal/oauth"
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
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	provider := fs.String("provider", oauth.ProviderAnthropic, "the provider: anthropic or openai")
	in := fs.String("in", "", "the file with the tokens")
	out := fs.String("out", "", "the file for the answer of the token endpoint")
	port := fs.Int("port", -1, "the loopback port of a login (0: a free port)")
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
	fmt.Fprintln(os.Stderr, "usage: oauthclient login|refresh|api|exchange|revoke|create-key [-provider P] [-in FILE] [-out FILE] [-port N]")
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
		RefreshToken: t.Refresh,
	}
	if p.RefreshScopes != nil {
		tr.Scope = strings.Join(p.RefreshScopes, " ")
	}
	return postToken(p, tr, out)
}

// api sends a request to the API host of p with the access token of the in
// file: GET /v1/models for anthropic, and POST /backend-api/codex/responses
// for openai.
func api(p oauth.Provider, in string) (result, error) {
	t, err := readTokens(in)
	if err != nil {
		return result{}, err
	}
	var req *http.Request
	if p.Name == oauth.ProviderAnthropic {
		req, err = http.NewRequest(http.MethodGet, "https://"+p.APIHosts[0]+"/v1/models", nil)
		if err == nil {
			req.Header.Set("anthropic-version", "2023-06-01")
			req.Header.Set("anthropic-beta", oauth.AnthropicBeta)
		}
	} else {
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
