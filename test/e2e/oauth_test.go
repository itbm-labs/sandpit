//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The OAuth tests use a FakeOAuth on a FakeNet, and set the
// oauth.open_command setting of the daemon to fakebrowser (see
// testdata/fakebrowser). So the CLI (for a login on the host) and the
// daemon (for the BROWSER shim of a sandbox) open the login URLs with the
// same fake browser, which signs in at once. oauthclient (see
// testdata/oauthclient) acts as an agent in a guest.

const (
	// oauthTimeout is the longest wait for an event, an agent file or the
	// end of a login.
	oauthTimeout = 90 * time.Second
	// loginTimeout is the time limit of one login command.
	loginTimeout = 3 * time.Minute
	// oauthClientGuest is the path of oauthclient in a sandbox.
	oauthClientGuest = "/tmp/oauthclient"
	// guestExpiresIn is the lifetime of the access tokens in the guest
	// login test: less than oauth.GuestRefreshMargin, so that each guest
	// refresh refreshes upstream, and more than the test needs, so that
	// the refresh of the credential injector (one minute before the
	// expiry) does not run first.
	guestExpiresIn = 240
	// redirectGrace is the longest time until the redirect forward of a
	// guest login closes after the login: oauth.GuestLoginGrace, and some
	// time for a slow host.
	redirectGrace = oauth.GuestLoginGrace + 90*time.Second
)

// The agent files in a guest, in the home folder of the agent user. A root
// daemon runs the agent as root when root owns the workspace, so the home
// folder can be /root or /home/agent (see agentFile).
const (
	claudeCredentials = ".claude/.credentials.json"
	claudeConfig      = ".claude.json"
	codexAuth         = ".codex/auth.json"
)

// The forms of the placeholders that a guest gets for an OAuth login.
var (
	claudeAccessRE  = regexp.MustCompile(`^sk-ant-oat01-sandpit[A-Za-z0-9]{43}$`)
	claudeRefreshRE = regexp.MustCompile(`^sk-ant-ort01-sandpit[A-Za-z0-9]{43}$`)
	codexRefreshRE  = regexp.MustCompile(`^sandpit[A-Za-z0-9]{43}$`)
)

// The environments of a CLI command. With displayEnv, the CLI sees a
// display and opens the login URL in the browser. With headlessEnv, it
// sees no display, and never opens a browser. On macOS and Windows, the CLI
// always sees a display, but not in an SSH session.
var (
	displayEnv  = []string{"DISPLAY=:99", "WAYLAND_DISPLAY=", "SSH_CONNECTION=", "SSH_CLIENT=", "SSH_TTY="}
	headlessEnv = func() []string {
		env := []string{"DISPLAY=", "WAYLAND_DISPLAY=", "SSH_CONNECTION=", "SSH_CLIENT=", "SSH_TTY="}
		if runtime.GOOS != "linux" {
			env = append(env, "SSH_CONNECTION=192.0.2.1 50000 192.0.2.2 22")
		}
		return env
	}()
)

// oauthEnv is the set-up of an OAuth test: a FakeNet with a FakeOAuth, and
// a daemon whose open command is fakebrowser.
type oauthEnv struct {
	d  *Daemon
	f  *FakeNet
	fo *FakeOAuth
	ev *eventLog
	// browserLog is the log of fakebrowser. When failFile exists,
	// fakebrowser opens nothing and fails.
	browserLog, failFile string

	mu sync.Mutex
	// outputs are the outputs of the commands of the test, for the check
	// of secrets.
	outputs []string
}

// newOAuthEnv makes an oauthEnv. The access tokens of the FakeOAuth expire
// after expiresIn seconds. extra has more settings of the daemon.
func newOAuthEnv(t *testing.T, expiresIn int64, extra map[string]any) *oauthEnv {
	t.Helper()
	requireSuite(t)
	f := NewFakeNet(t)
	return newOAuthEnvWith(t, f, f.Settings(), expiresIn, extra)
}

// newOAuthEnvWith makes an oauthEnv on f with the network settings base.
func newOAuthEnvWith(t *testing.T, f *FakeNet, base map[string]any, expiresIn int64, extra map[string]any, opts ...DaemonOption) *oauthEnv {
	t.Helper()
	browser := hostProgram(t, "fakebrowser")
	dir := t.TempDir()
	e := &oauthEnv{
		f:          f,
		fo:         NewFakeOAuth(t, f, expiresIn),
		browserLog: filepath.Join(dir, "browser.jsonl"),
		failFile:   filepath.Join(dir, "no-browser"),
	}
	open := map[string]any{"oauth": map[string]any{"open_command": []string{
		browser, "-proxy", f.ProxyURL, "-ca", f.CAFile, "-log", e.browserLog, "-fail", e.failFile,
	}}}
	e.d = NewDaemon(t, append(opts, WithSettings(mergeMaps(mergeMaps(base, open), extra)))...)
	e.ev = collectEvents(t, e.d, "oauth.browser", "oauth.login", "oauth.refresh", "alert")
	return e
}

// keep adds an output to the outputs of the test.
func (e *oauthEnv) keep(s ...string) {
	e.mu.Lock()
	e.outputs = append(e.outputs, s...)
	e.mu.Unlock()
}

// run runs the CLI and keeps its output.
func (e *oauthEnv) run(t *testing.T, o RunOptions, args ...string) Result {
	t.Helper()
	r := e.d.RunWith(t, o, args...)
	e.keep(r.Stdout, r.Stderr)
	return r
}

// browserVisit is one line of the log of fakebrowser.
type browserVisit struct {
	Host   string   `json:"host"`
	Path   string   `json:"path"`
	Params []string `json:"params"`
	Result string   `json:"result"`
	Error  string   `json:"error"`
	Steps  []struct {
		Host   string `json:"host"`
		Path   string `json:"path"`
		Status int    `json:"status"`
		Error  string `json:"error"`
	} `json:"steps"`
}

// visits returns the URLs that fakebrowser loaded.
func (e *oauthEnv) visits(t *testing.T) []browserVisit {
	t.Helper()
	b, err := os.ReadFile(e.browserLog)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []browserVisit
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l == "" {
			continue
		}
		var v browserVisit
		if err := json.Unmarshal([]byte(l), &v); err != nil {
			t.Fatalf("read the log of fakebrowser: %v", err)
		}
		out = append(out, v)
	}
	return out
}

// newVisits waits until fakebrowser loaded n more URLs than before, and
// returns the new ones.
func (e *oauthEnv) newVisits(t *testing.T, before, n int) []browserVisit {
	t.Helper()
	var vs []browserVisit
	Poll(t, oauthTimeout, fmt.Sprintf("%d more URLs in fakebrowser", n), func() error {
		vs = e.visits(t)
		if len(vs) < before+n {
			return fmt.Errorf("fakebrowser loaded %d URLs", len(vs)-before)
		}
		return nil
	})
	if len(vs) > before+n {
		t.Errorf("fakebrowser loaded %d URLs, want %d", len(vs)-before, n)
	}
	return vs[before:]
}

// events returns the data of the events of the type, in order.
func (e *oauthEnv) events(typ string) []map[string]any {
	evs, _ := e.ev.events()
	var out []map[string]any
	for _, ev := range evs {
		if ev.Type == typ {
			out = append(out, ev.Data)
		}
	}
	return out
}

// waitEvent waits for an event of the type that matches, and returns its
// data.
func (e *oauthEnv) waitEvent(t *testing.T, typ, what string, match func(map[string]any) bool) map[string]any {
	t.Helper()
	var found map[string]any
	Poll(t, oauthTimeout, what, func() error {
		for _, m := range e.events(typ) {
			if match(m) {
				found = m
				return nil
			}
		}
		return fmt.Errorf("no %s event matches", typ)
	})
	return found
}

// dataStr returns the string value k of event data, or "".
func dataStr(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

// dataInt returns the number value k of event data, or 0.
func dataInt(m map[string]any, k string) int {
	f, _ := m[k].(float64)
	return int(f)
}

// secret returns the secret of the service in the scope from "secret ls",
// or nil.
func (e *oauthEnv) secret(t *testing.T, scope, service string) *api.Secret {
	t.Helper()
	r := e.d.MustRun(t, "--format", "json", "secret", "ls")
	e.keep(r.Stdout)
	var list []api.Secret
	if err := json.Unmarshal([]byte(r.Stdout), &list); err != nil {
		t.Fatalf("read the secret list: %v", err)
	}
	for _, s := range list {
		if s.Scope == scope && s.Name == service {
			return &s
		}
	}
	return nil
}

// wantOAuthSecret fails the test when the scope has no OAuth secret of the
// service with the provider, the origin and the account.
func (e *oauthEnv) wantOAuthSecret(t *testing.T, scope, service, provider, origin, email string) *api.Secret {
	t.Helper()
	s := e.secret(t, scope, service)
	switch {
	case s == nil:
		t.Fatalf("secret ls has no secret %s in the scope %s", service, scope)
	case s.Oauth == nil:
		t.Fatalf("the secret %s in the scope %s is not an OAuth login", service, scope)
	}
	o := s.Oauth
	if o.Provider != provider || string(o.Origin) != origin || str(o.AccountEmail) != email || o.NeedsLogin {
		t.Errorf("the OAuth secret %s in the scope %s: provider %q, origin %q, account %q, needs_login %v; want %s, %s, %s, false",
			service, scope, o.Provider, o.Origin, str(o.AccountEmail), o.NeedsLogin, provider, origin, email)
	}
	if o.ExpiresAt == nil || o.ExpiresAt.Before(time.Now()) {
		t.Errorf("the OAuth secret %s in the scope %s has no expiry time in the future", service, scope)
	}
	return s
}

// cliProc is a CLI command that runs while the test acts as the user, for
// example to give the code of a manual login.
type cliProc struct {
	args   []string
	stdin  io.WriteCloser
	lines  chan string
	mu     sync.Mutex
	stdout strings.Builder
	stderr strings.Builder
	done   chan struct{}
	code   int
}

// lockedWriter writes to a builder under a lock.
type lockedWriter struct {
	mu *sync.Mutex
	b  *strings.Builder
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

// startCLI starts the CLI with the extra environment env. The cleanup
// kills the command when it still runs.
func (e *oauthEnv) startCLI(t *testing.T, env []string, args ...string) *cliProc {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), loginTimeout+time.Minute)
	cmd := e.d.Command(ctx, args...)
	cmd.Env = append(cmd.Env, env...)
	cmd.WaitDelay = 5 * time.Second
	p := &cliProc{args: args, lines: make(chan string, 16), done: make(chan struct{}), code: -1}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	cmd.Stderr = lockedWriter{&p.mu, &p.stderr}
	p.stdin = stdin
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start sandpit %s: %v", strings.Join(args, " "), err)
	}
	go func() {
		defer close(p.done)
		defer cancel()
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			p.mu.Lock()
			p.stdout.WriteString(line + "\n")
			p.mu.Unlock()
			select {
			case p.lines <- line:
			default:
			}
		}
		_, _ = io.Copy(io.Discard, stdout)
		err := cmd.Wait()
		var ee interface{ ExitCode() int }
		switch {
		case err == nil:
			p.code = 0
		case errors.As(err, &ee) && ee.ExitCode() >= 0:
			p.code = ee.ExitCode()
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-p.done
	})
	return p
}

// result returns the result of the command so far.
func (p *cliProc) result() Result {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Result{Args: p.args, Stdout: p.stdout.String(), Stderr: p.stderr.String(), Code: p.code}
}

// op waits for the first JSON line of the command: the operation of the
// login when it starts.
func (p *cliProc) op(t *testing.T) api.Operation {
	t.Helper()
	select {
	case l := <-p.lines:
		var op api.Operation
		if err := json.Unmarshal([]byte(l), &op); err != nil || op.Login == nil {
			t.Fatalf("the first line of the login is not an operation with a login: %v\n%s", err, p.result())
		}
		return op
	case <-p.done:
		t.Fatalf("the login ended before it showed the operation:\n%s", p.result())
	case <-time.After(oauthTimeout):
		t.Fatalf("the login did not show the operation in %v:\n%s", oauthTimeout, p.result())
	}
	return api.Operation{}
}

// wait waits for the end of the command and returns its result. It keeps
// the output in e.
func (p *cliProc) wait(t *testing.T, e *oauthEnv) Result {
	t.Helper()
	select {
	case <-p.done:
	case <-time.After(loginTimeout + time.Minute):
		t.Fatalf("the command did not end:\n%s", p.result())
	}
	r := p.result()
	e.keep(r.Stdout, r.Stderr)
	return r
}

// lastOp returns the last operation in the JSON output of a login. The
// output has one line when the login starts, and one at its end.
func lastOp(t *testing.T, r Result) api.Operation {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(r.Stdout), "\n")
	if len(lines) != 2 {
		t.Fatalf("the JSON output of the login has %d lines, want 2:\n%s", len(lines), r)
	}
	var op api.Operation
	if err := json.Unmarshal([]byte(lines[1]), &op); err != nil || op.Login == nil {
		t.Fatalf("the last line of the login is not an operation with a login: %v\n%s", err, r)
	}
	return op
}

// wantLoginOp fails the test when the operation is not a login of the
// method that succeeded for the account.
func wantLoginOp(t *testing.T, op api.Operation, method api.SecretLoginMethod, email string) {
	t.Helper()
	if op.State != api.OperationStateSucceeded || op.Login.Method != method || str(op.Login.AccountEmail) != email {
		t.Errorf("the login operation: state %s, method %s, account %q; want succeeded, %s, %s",
			op.State, op.Login.Method, str(op.Login.AccountEmail), method, email)
	}
}

// browserLogin runs "sandpit secret login SERVICE ARGS..." with a display,
// so that the CLI opens the login URL in fakebrowser, and returns the
// operation at the end of the login.
func (e *oauthEnv) browserLogin(t *testing.T, service string, args ...string) api.Operation {
	t.Helper()
	r := e.run(t, RunOptions{Env: displayEnv, Timeout: loginTimeout},
		append([]string{"--format", "json", "secret", "login", service}, args...)...)
	if r.Code != 0 {
		t.Fatalf("the browser login failed: %s", r)
	}
	op := lastOp(t, r)
	wantLoginOp(t, op, api.SecretLoginMethodBrowser, fakeClaudeEmail)
	return op
}

// deviceLogin runs a device login of openai. The CLI opens the page of
// the code in fakebrowser, and the test approves the user code.
func (e *oauthEnv) deviceLogin(t *testing.T, args ...string) api.Operation {
	t.Helper()
	p := e.startCLI(t, displayEnv, append([]string{"--format", "json", "secret", "login", "openai", "--method", "device"}, args...)...)
	op := p.op(t)
	oai, _ := oauth.LookupProvider(oauth.ProviderOpenAI)
	if op.Login.Method != api.SecretLoginMethodDevice || str(op.Login.VerificationUri) != oai.Device.VerificationURL {
		t.Errorf("the device login: method %s, verification URI %q; want device, %s",
			op.Login.Method, str(op.Login.VerificationUri), oai.Device.VerificationURL)
	}
	if !e.fo.ApproveDevice(str(op.Login.UserCode)) {
		t.Fatalf("the provider has no device login with the user code of the CLI")
	}
	r := p.wait(t, e)
	if r.Code != 0 {
		t.Fatalf("the device login failed: %s", r)
	}
	final := lastOp(t, r)
	wantLoginOp(t, final, api.SecretLoginMethodDevice, fakeCodexEmail)
	return final
}

// clientResult is the output of oauthclient.
type clientResult struct {
	Status       int    `json:"status"`
	Error        string `json:"error"`
	Detail       string `json:"detail"`
	ExpiresIn    int64  `json:"expires_in"`
	RedirectPort int    `json:"redirect_port"`
	BrowserExit  *int   `json:"browser_exit"`
}

// client runs oauthclient in the sandbox and returns its result. The
// output of oauthclient has no token.
func (e *oauthEnv) client(t *testing.T, sandbox string, args ...string) clientResult {
	t.Helper()
	r := e.d.RunWith(t, RunOptions{Timeout: loginTimeout}, append([]string{"exec", sandbox, "--", oauthClientGuest}, args...)...)
	e.keep(r.Stdout, r.Stderr)
	lines := strings.Split(strings.TrimSpace(r.Stdout), "\n")
	var res clientResult
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &res); err != nil || r.Code != 0 {
		t.Fatalf("oauthclient %s: %v\n%s", args[0], err, r)
	}
	return res
}

// copyClient copies oauthclient into the sandbox.
func (e *oauthEnv) copyClient(t *testing.T, sandbox string) {
	t.Helper()
	e.d.MustRun(t, "cp", staticProgram(t, "oauthclient"), sandbox+":"+oauthClientGuest)
}

// agentFile returns the path in the sandbox of an agent file: rel in the
// home folder of the user of sandpit exec, which is the agent user.
func (e *oauthEnv) agentFile(t *testing.T, sandbox, rel string) string {
	t.Helper()
	home := strings.TrimSpace(e.d.Sh(t, sandbox, `printf '%s' "$HOME"`))
	if !strings.HasPrefix(home, "/") {
		t.Fatalf("the agent user of sandbox %s has no home folder", sandbox)
	}
	return strings.TrimSuffix(home, "/") + "/" + rel
}

// guestFile returns a file of the sandbox. It keeps the content for the
// check of secrets, and never writes it to the test log.
func (e *oauthEnv) guestFile(t *testing.T, sandbox, path string) (string, error) {
	t.Helper()
	r := e.d.Run(t, "exec", sandbox, "--", "cat", path)
	if r.Code != 0 {
		return "", fmt.Errorf("cat %s: exit code %d", path, r.Code)
	}
	e.keep(r.Stdout)
	return r.Stdout, nil
}

// tokenAnswer is a token answer that a guest got.
type tokenAnswer struct {
	Access    string `json:"access_token"`
	Refresh   string `json:"refresh_token"`
	ID        string `json:"id_token"`
	ExpiresIn int64  `json:"expires_in"`
}

// guestTokens reads a token answer that oauthclient wrote in the sandbox.
func (e *oauthEnv) guestTokens(t *testing.T, sandbox, path string) tokenAnswer {
	t.Helper()
	s, err := e.guestFile(t, sandbox, path)
	if err != nil {
		t.Fatal(err)
	}
	var a tokenAnswer
	if err := json.Unmarshal([]byte(s), &a); err != nil {
		t.Fatalf("the token answer %s in the guest is not JSON: %v", path, err)
	}
	return a
}

// claudeFile is the credentials file of Claude Code.
type claudeFile struct {
	OAuth struct {
		Access    string   `json:"accessToken"`
		Refresh   string   `json:"refreshToken"`
		ExpiresAt int64    `json:"expiresAt"`
		Scopes    []string `json:"scopes"`
		Marker    bool     `json:"sandpit_placeholders"`
	} `json:"claudeAiOauth"`
}

// waitClaudeFile waits until the credentials file of the sandbox has an
// access token that check accepts, and returns the file.
func (e *oauthEnv) waitClaudeFile(t *testing.T, sandbox string, check func(claudeFile) error) claudeFile {
	t.Helper()
	var c claudeFile
	path := e.agentFile(t, sandbox, claudeCredentials)
	Poll(t, oauthTimeout, "the credentials file of Claude Code in "+sandbox, func() error {
		s, err := e.guestFile(t, sandbox, path)
		if err != nil {
			return err
		}
		c = claudeFile{}
		if err := json.Unmarshal([]byte(s), &c); err != nil {
			return fmt.Errorf("the file is not JSON: %v", err)
		}
		if !c.OAuth.Marker {
			return errors.New("the file has no sandpit_placeholders marker")
		}
		return check(c)
	})
	return c
}

// claudeAccount returns the email address and the organisation of the
// account in ~/.claude.json of the sandbox.
func (e *oauthEnv) claudeAccount(t *testing.T, sandbox string) (email, org string) {
	t.Helper()
	s, err := e.guestFile(t, sandbox, e.agentFile(t, sandbox, claudeConfig))
	if err != nil {
		return "", ""
	}
	var cfg struct {
		Account struct {
			Email string `json:"emailAddress"`
			Org   string `json:"organizationUuid"`
		} `json:"oauthAccount"`
	}
	if json.Unmarshal([]byte(s), &cfg) != nil {
		return "", ""
	}
	return cfg.Account.Email, cfg.Account.Org
}

// codexFile is the auth.json file of Codex.
type codexFile struct {
	APIKey      *string `json:"OPENAI_API_KEY"`
	AuthMode    string  `json:"auth_mode"`
	LastRefresh string  `json:"last_refresh"`
	Tokens      struct {
		ID        string  `json:"id_token"`
		Access    string  `json:"access_token"`
		Refresh   string  `json:"refresh_token"`
		AccountID *string `json:"account_id"`
		Marker    bool    `json:"sandpit_placeholders"`
	} `json:"tokens"`
}

// waitCodexFile waits until the auth.json file of the sandbox has tokens
// that check accepts, and returns the file.
func (e *oauthEnv) waitCodexFile(t *testing.T, sandbox string, check func(codexFile) error) codexFile {
	t.Helper()
	var c codexFile
	path := e.agentFile(t, sandbox, codexAuth)
	Poll(t, oauthTimeout, "the auth.json file of Codex in "+sandbox, func() error {
		s, err := e.guestFile(t, sandbox, path)
		if err != nil {
			return err
		}
		c = codexFile{}
		if err := json.Unmarshal([]byte(s), &c); err != nil {
			return fmt.Errorf("the file is not JSON: %v", err)
		}
		if !c.Tokens.Marker {
			return errors.New("the file has no sandpit_placeholders marker")
		}
		return check(c)
	})
	return c
}

// checkCodexFile fails the test when the auth.json file is not a ChatGPT
// login of Sandpit with JSON Web Token placeholders.
func checkCodexFile(t *testing.T, c codexFile) {
	t.Helper()
	if c.APIKey != nil || c.AuthMode != "chatgpt" || c.LastRefresh != "1970-01-01T00:00:00Z" {
		t.Errorf("auth.json: OPENAI_API_KEY set %v, auth_mode %q, last_refresh %q; want null, chatgpt, 1970-01-01T00:00:00Z",
			c.APIKey != nil, c.AuthMode, c.LastRefresh)
	}
	if !oauth.IsPlaceholderJWT(c.Tokens.Access) || !oauth.IsPlaceholderJWT(c.Tokens.ID) || !codexRefreshRE.MatchString(c.Tokens.Refresh) {
		t.Errorf("auth.json does not have the placeholder forms of a ChatGPT login")
	}
	if str(c.Tokens.AccountID) != fakeCodexAccount {
		t.Errorf("auth.json has the account ID %q, want %s", str(c.Tokens.AccountID), fakeCodexAccount)
	}
	checkJWTPlaceholder(t, "the access token of auth.json", c.Tokens.Access)
}

// checkJWTPlaceholder fails the test when the placeholder of a JSON Web
// Token does not keep the header and the claims of the real token of
// FakeOAuth.
func checkJWTPlaceholder(t *testing.T, what, ph string) {
	t.Helper()
	if !oauth.IsPlaceholderJWT(ph) || !strings.HasPrefix(ph[strings.LastIndexByte(ph, '.')+1:], oauth.PlaceholderMark) {
		t.Errorf("%s is not a JSON Web Token placeholder", what)
		return
	}
	var claims struct {
		Email string `json:"email"`
		Exp   int64  `json:"exp"`
		Auth  struct {
			Account string `json:"chatgpt_account_id"`
		} `json:"https://api.openai.com/auth"`
	}
	if err := oauth.JWTClaims(ph, &claims); err != nil {
		t.Errorf("%s: read the claims: %v", what, err)
		return
	}
	if claims.Email != fakeCodexEmail || claims.Auth.Account != fakeCodexAccount || claims.Exp < time.Now().Unix() {
		t.Errorf("%s does not keep the claims of the real token: email %q, account %q, exp %d",
			what, claims.Email, claims.Auth.Account, claims.Exp)
	}
}

// checkNoPlaceholderUpstream fails the test when a request at FakeNet has
// one of the placeholders: the gateway must replace each one.
func (e *oauthEnv) checkNoPlaceholderUpstream(t *testing.T, placeholders ...string) {
	t.Helper()
	for _, q := range e.f.Requests() {
		all := headerValues(q.Header) + q.Path + q.Body
		for i, p := range placeholders {
			if p != "" && strings.Contains(all, p) {
				t.Errorf("%s %s got placeholder %d of the guest", q.Method, q.Host, i+1)
			}
		}
	}
}

// checkNoTokenInGuest fails the test when a file of the sandbox has a
// secret value of FakeOAuth.
func (e *oauthEnv) checkNoTokenInGuest(t *testing.T, sandbox string, paths ...string) {
	t.Helper()
	secrets := e.fo.Secrets()
	r := e.d.MustRun(t, "exec", sandbox, "--", "env")
	texts := map[string]string{"the environment": r.Stdout}
	for _, p := range paths {
		if s, err := e.guestFile(t, sandbox, p); err == nil {
			texts[p] = s
		}
	}
	for what, s := range texts {
		for i, v := range secrets {
			if strings.Contains(s, v) {
				t.Errorf("%s in sandbox %s has secret value %d of the fake provider", what, sandbox, i+1)
			}
		}
	}
}

// readOptional returns the content of a file, or "" when it does not
// exist.
func readOptional(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(b)
}

// checkNoSecrets checks that no output, log, record, event or file of the
// daemon has a token, a code, a PKCE verifier or a device ID of FakeOAuth,
// and that no log, record, event or file of the daemon has a state value
// or a user code. The CLI shows a state value only in a login URL.
// sandboxes are the sandboxes of the test that still exist.
func (e *oauthEnv) checkNoSecrets(t *testing.T, sandboxes ...string) {
	t.Helper()
	d := e.d
	secrets, shown, states := e.fo.Secrets(), e.fo.Shown(), e.fo.States()
	if len(secrets) == 0 {
		t.Fatalf("the fake provider gave no secret value")
	}
	find := func(s string, values []string) int {
		for i, v := range values {
			if strings.Contains(s, v) {
				return i + 1
			}
		}
		return 0
	}
	e.mu.Lock()
	outputs := slices.Clone(e.outputs)
	e.mu.Unlock()
	for i, out := range outputs {
		if n := find(out, secrets); n > 0 {
			t.Errorf("output %d of the test commands has secret value %d of the fake provider", i+1, n)
		}
		for _, st := range states {
			if strings.Count(out, st) != strings.Count(out, "state="+st) {
				t.Errorf("output %d of the test commands has a state value outside of a login URL", i+1)
			}
		}
	}

	// A not-opened event of a login URL has the URL by design, for the
	// desktop app. The tests use state values in those URLs that the fake
	// provider never saw.
	evs, _ := e.ev.events()
	var evText strings.Builder
	for _, ev := range evs {
		b, _ := json.Marshal(ev)
		evText.Write(b)
		evText.WriteByte('\n')
	}
	daemon := map[string]string{
		"the daemon log":  readOptional(t, d.LogPath),
		"the audit log":   readOptional(t, d.Paths.AuditLog()),
		"the policy log":  d.MustRun(t, "--format", "json", "policy", "log", "--limit", "5000").Stdout,
		"the events":      evText.String(),
		"secret ls":       d.MustRun(t, "--format", "json", "secret", "ls").Stdout,
		"the browser log": readOptional(t, e.browserLog),
	}
	for _, sb := range sandboxes {
		daemon["sandpit inspect "+sb] = d.MustRun(t, "--format", "json", "inspect", sb).Stdout
	}
	for what, s := range daemon {
		if n := find(s, secrets); n > 0 {
			t.Errorf("%s has secret value %d of the fake provider", what, n)
		}
		if n := find(s, shown); n > 0 {
			t.Errorf("%s has state value or user code %d of the fake provider", what, n)
		}
	}
	// The files of the daemon. The secret store, the sandbox disks and the
	// templates are left out.
	roots := []string{d.Paths.StateDir, d.Paths.DataDir, d.Paths.RuntimeDir, d.Paths.ConfigDir}
	if hits := filesWith(roots, notDaemonFiles, append(secrets, shown...)...); len(hits) > 0 {
		t.Errorf("these files of the daemon have a secret value, a state value or a user code of the fake provider: %v", hits)
	}
}

// checkFakeErrors fails the test when the fake provider found a protocol
// error.
func (e *oauthEnv) checkFakeErrors(t *testing.T) {
	t.Helper()
	if errs := e.fo.Errors(); len(errs) > 0 {
		t.Errorf("the fake provider found protocol errors:\n  %s", strings.Join(errs, "\n  "))
	}
}

// TestOAuthHostLogin checks the logins on the host against the fake
// provider: the browser method (the CLI opens the URL with fakebrowser,
// which follows the redirect to the loopback listener of the daemon), the
// manual method into a sandbox scope, "secret set --oauth", the device
// method, the headless default, and the upstream revoke of "secret rm".
func TestOAuthHostLogin(t *testing.T) {
	e := newOAuthEnv(t, 3600, nil)
	d, fo := e.d, e.fo
	ant, _ := oauth.LookupProvider(oauth.ProviderAnthropic)
	oai, _ := oauth.LookupProvider(oauth.ProviderOpenAI)
	sh := d.CreateShell(t, "")

	t.Run("browser", func(t *testing.T) {
		before := len(e.visits(t))
		e.browserLogin(t, "anthropic")
		vs := e.newVisits(t, before, 1)
		v := vs[0]
		wantParams := []string{"client_id", "code", "code_challenge", "code_challenge_method", "redirect_uri", "response_type", "scope", "state"}
		if v.Host != "claude.com" || "https://"+v.Host+v.Path != ant.AuthorizeURLs[0] || !slices.Equal(v.Params, wantParams) {
			t.Errorf("fakebrowser loaded %s%s with the parameters %v; want %s with %v", v.Host, v.Path, v.Params, ant.AuthorizeURLs[0], wantParams)
		}
		if len(v.Steps) != 2 || v.Steps[0].Status != http.StatusFound || v.Steps[1].Status != http.StatusOK ||
			!strings.HasPrefix(v.Steps[1].Host, "localhost:") || v.Steps[1].Path != ant.RedirectPaths[0] {
			t.Errorf("fakebrowser: want a redirect to the loopback listener of the daemon that answers 200, got %+v", v.Steps)
		}
		if n := fo.Count(countExchange); n != 1 {
			t.Errorf("the provider got %d code exchanges, want 1", n)
		}
		e.wantOAuthSecret(t, "global", "anthropic", oauth.ProviderAnthropic, "host", fakeClaudeEmail)
		e.waitEvent(t, "oauth.login", "the login event of the host login", func(m map[string]any) bool {
			return dataStr(m, "origin") == "host" && dataStr(m, "scope") == "global" && dataStr(m, "service") == "anthropic" &&
				dataStr(m, "state") == "succeeded" && dataStr(m, "account_email") == fakeClaudeEmail
		})
	})

	t.Run("manual into a sandbox scope", func(t *testing.T) {
		before := len(e.visits(t))
		p := e.startCLI(t, displayEnv, "--format", "json", "secret", "login", "anthropic", "--sandbox", sh.Name, "--method", "manual", "--no-browser")
		op := p.op(t)
		u, err := url.Parse(str(op.Login.AuthorizeUrl))
		if err != nil || op.Login.Method != api.SecretLoginMethodManual || u.Query().Get("redirect_uri") != ant.ManualRedirectURL {
			t.Fatalf("the manual login: want an authorize URL with the manual redirect URI %s:\n%s", ant.ManualRedirectURL, p.result())
		}
		// The test is the user: it opens the URL, signs in, and copies
		// the code from the page of the provider.
		c := e.f.Client(t)
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		res, err := c.Get(u.String())
		if err != nil {
			t.Fatalf("open the authorize URL: %v", errors.Unwrap(err))
		}
		res.Body.Close()
		loc := res.Header.Get("Location")
		if res.StatusCode != http.StatusFound || !strings.HasPrefix(loc, ant.ManualRedirectURL+"?") {
			t.Fatalf("the authorize URL: want a redirect to the manual page, got status %d", res.StatusCode)
		}
		res, err = c.Get(loc)
		if err != nil {
			t.Fatalf("open the manual page: %v", errors.Unwrap(err))
		}
		code, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		res.Body.Close()
		if _, err := io.WriteString(p.stdin, string(code)+"\n"); err != nil {
			t.Fatal(err)
		}
		p.stdin.Close()
		r := p.wait(t, e)
		if r.Code != 0 {
			t.Fatalf("the manual login failed: %s", r)
		}
		wantLoginOp(t, lastOp(t, r), api.SecretLoginMethodManual, fakeClaudeEmail)
		e.wantOAuthSecret(t, sh.Name, "anthropic", oauth.ProviderAnthropic, "host", fakeClaudeEmail)
		if n := len(e.visits(t)); n != before {
			t.Errorf("a login with --no-browser opened %d URLs", n-before)
		}
	})

	t.Run("secret set --oauth", func(t *testing.T) {
		before := fo.Count(countExchange)
		r := e.run(t, RunOptions{Env: displayEnv, Timeout: loginTimeout}, "secret", "set", "anthropic", "--oauth")
		want := "Secret anthropic is set for global with an OAuth login (account " + fakeClaudeEmail + ")."
		if r.Code != 0 || !strings.Contains(r.Stdout, want) {
			t.Fatalf("secret set --oauth: want exit code 0 and %q: %s", want, r)
		}
		if n := fo.Count(countExchange); n != before+1 {
			t.Errorf("secret set --oauth made %d code exchanges, want 1", n-before)
		}
		e.wantOAuthSecret(t, "global", "anthropic", oauth.ProviderAnthropic, "host", fakeClaudeEmail)
	})

	t.Run("device", func(t *testing.T) {
		before := len(e.visits(t))
		e.deviceLogin(t)
		vs := e.newVisits(t, before, 1)
		if v := vs[0]; "https://"+v.Host+v.Path != oai.Device.VerificationURL || len(v.Steps) != 1 || v.Steps[0].Status != http.StatusOK {
			t.Errorf("fakebrowser loaded %s%s (%+v), want the page of the device code %s", v.Host, v.Path, v.Steps, oai.Device.VerificationURL)
		}
		if n := fo.Count(countDeviceCode); n != 1 {
			t.Errorf("the provider gave %d user codes, want 1", n)
		}
		e.wantOAuthSecret(t, "global", "openai", oauth.ProviderOpenAI, "host", fakeCodexEmail)
	})

	t.Run("headless default is manual", func(t *testing.T) {
		before := len(e.visits(t))
		r := e.run(t, RunOptions{Env: headlessEnv}, "secret", "login", "anthropic")
		if r.Code == 0 || !strings.Contains(r.Stderr, "stdin has no code") || !strings.Contains(r.Stderr, "the page shows a code") {
			t.Errorf("a login with no display and no stdin: want the manual method and the error about stdin: %s", r)
		}
		if n := len(e.visits(t)); n != before {
			t.Errorf("a login with no display opened %d URLs", n-before)
		}
	})

	t.Run("rm revokes the openai login", func(t *testing.T) {
		n, _ := fo.LastLogin(oauth.ProviderOpenAI)
		before := len(fo.Revokes())
		e.run(t, RunOptions{}, "secret", "rm", "openai")
		Poll(t, oauthTimeout, "the upstream revoke of secret rm", func() error {
			if len(fo.Revokes()) == before {
				return errors.New("no revoke")
			}
			return nil
		})
		rv := fo.Revokes()[before]
		if rv.Kind != "refresh" || rv.Login != n || rv.ClientID != oai.ClientID {
			t.Errorf("the revoke of secret rm: kind %s, login %d, client %q; want the refresh token of login %d and the client %s",
				rv.Kind, rv.Login, rv.ClientID, n, oai.ClientID)
		}
		if s := e.secret(t, "global", "openai"); s != nil {
			t.Errorf("secret rm openai left the secret")
		}
	})

	t.Run("no secret in logs", func(t *testing.T) {
		e.checkNoSecrets(t, sh.Name)
		e.checkFakeErrors(t)
	})
}

// TestOAuthGuestLogin checks a login of an agent in a sandbox: oauthclient
// opens the authorize URL with the BROWSER shim, the daemon opens it in
// fakebrowser and forwards the redirect to the guest, and the gateway
// saves the real tokens of the code exchange on the host. The guest gets
// placeholders, its agent files, its refreshes on the host, and API calls
// with the real token.
func TestOAuthGuestLogin(t *testing.T) {
	e := newOAuthEnv(t, guestExpiresIn, nil)
	d, fo := e.d, e.fo
	name := UniqueName("claude")
	d.Create(t, "claude", NewWorkspace(t), "--name", name)
	e.copyClient(t, name)

	res := e.client(t, name, "login", "-provider", "anthropic", "-out", "/tmp/login.json")
	if res.Status != http.StatusOK || res.BrowserExit == nil || *res.BrowserExit != 0 || res.ExpiresIn != guestExpiresIn {
		t.Fatalf("the login of the guest: status %d (%s %s), browser exit %v, expires_in %d; want 200, 0, %d",
			res.Status, res.Error, res.Detail, res.BrowserExit, res.ExpiresIn, guestExpiresIn)
	}
	port := res.RedirectPort
	tok := e.guestTokens(t, name, "/tmp/login.json")
	if !claudeAccessRE.MatchString(tok.Access) || !claudeRefreshRE.MatchString(tok.Refresh) {
		t.Fatalf("the guest did not get placeholders in the form of Claude Code")
	}
	n, gen := fo.LastLogin(oauth.ProviderAnthropic)
	if n != 1 || gen != 1 {
		t.Fatalf("the provider has login %d generation %d, want login 1 generation 1", n, gen)
	}

	t.Run("events and secret", func(t *testing.T) {
		ev := e.waitEvent(t, "oauth.browser", "the browser event of the login", func(m map[string]any) bool {
			return dataStr(m, "sandbox") == name && dataStr(m, "decision") == "opened"
		})
		if ev["login"] != true || dataInt(ev, "redirect_port") != port || dataStr(ev, "url") != "" ||
			dataStr(ev, "host") != "claude.com" || dataStr(ev, "path") != "/cai/oauth/authorize" {
			t.Errorf("the browser event: login %v, redirect_port %d, host %q, path %q, url set %v; want a login URL of claude.com with port %d and no URL",
				ev["login"], dataInt(ev, "redirect_port"), dataStr(ev, "host"), dataStr(ev, "path"), dataStr(ev, "url") != "", port)
		}
		e.waitEvent(t, "oauth.login", "the login event of the guest login", func(m map[string]any) bool {
			return dataStr(m, "origin") == "sandbox" && dataStr(m, "scope") == name && dataStr(m, "service") == "anthropic" &&
				dataStr(m, "state") == "succeeded" && dataStr(m, "account_email") == fakeClaudeEmail
		})
		e.wantOAuthSecret(t, name, "anthropic", oauth.ProviderAnthropic, "sandbox", fakeClaudeEmail)
		vs := e.visits(t)
		if len(vs) != 1 || len(vs[0].Steps) != 2 || vs[0].Steps[1].Host != "localhost:"+strconv.Itoa(port) || vs[0].Steps[1].Status != http.StatusOK {
			t.Errorf("fakebrowser: want one URL whose redirect reached the guest on localhost:%d with status 200, got %+v", port, vs)
		}
	})

	t.Run("agent files", func(t *testing.T) {
		e.waitClaudeFile(t, name, func(c claudeFile) error {
			if c.OAuth.Access != tok.Access || c.OAuth.Refresh != tok.Refresh {
				return errors.New("the file does not have the placeholders of the login")
			}
			return nil
		})
		if mode := strings.TrimSpace(d.Sh(t, name, "stat -c %a "+e.agentFile(t, name, claudeCredentials))); mode != "600" {
			t.Errorf("the credentials file has the mode %s, want 600", mode)
		}
		if email, org := e.claudeAccount(t, name); email != fakeClaudeEmail || org != fakeClaudeOrg {
			t.Errorf("~/%s has the account %q of the organisation %q, want the account of the login", claudeConfig, email, org)
		}
	})

	var tok1 tokenAnswer
	t.Run("api and refresh", func(t *testing.T) {
		if r := e.client(t, name, "api", "-provider", "anthropic", "-in", "/tmp/login.json"); r.Status != http.StatusOK {
			t.Fatalf("an API call with the placeholder: status %d (%s), want 200", r.Status, r.Error)
		}
		if u := fo.Uses(); len(u) == 0 || u[len(u)-1] != (fakeUse{oauth.ProviderAnthropic, 1, 1, "api.anthropic.com", "/v1/models"}) {
			t.Errorf("the API host did not get the real access token of the login: %+v", u)
		}

		// The token expires within oauth.GuestRefreshMargin, so the host
		// refreshes it upstream, and the guest gets new placeholders.
		r := e.client(t, name, "refresh", "-provider", "anthropic", "-in", "/tmp/login.json", "-out", "/tmp/refresh1.json")
		if r.Status != http.StatusOK || r.ExpiresIn < guestExpiresIn-30 || r.ExpiresIn > guestExpiresIn {
			t.Fatalf("the refresh of the guest: status %d (%s), expires_in %d; want 200 and about %d", r.Status, r.Error, r.ExpiresIn, guestExpiresIn)
		}
		if n := fo.Count(countRefresh); n != 1 {
			t.Errorf("the provider got %d refreshes, want 1", n)
		}
		tok1 = e.guestTokens(t, name, "/tmp/refresh1.json")
		if !claudeAccessRE.MatchString(tok1.Access) || !claudeRefreshRE.MatchString(tok1.Refresh) || tok1.Access == tok.Access || tok1.Refresh == tok.Refresh {
			t.Errorf("the refresh of the guest did not give new placeholders in the form of Claude Code")
		}

		// A refresh soon after gets the same placeholders and no upstream
		// refresh.
		r = e.client(t, name, "refresh", "-provider", "anthropic", "-in", "/tmp/refresh1.json", "-out", "/tmp/refresh2.json")
		tok2 := e.guestTokens(t, name, "/tmp/refresh2.json")
		if r.Status != http.StatusOK || tok2.Access != tok1.Access || tok2.Refresh != tok1.Refresh {
			t.Errorf("a second refresh at once: status %d (%s); want 200 and the same placeholders", r.Status, r.Error)
		}
		if n := fo.Count(countRefresh); n != 1 {
			t.Errorf("after the second refresh, the provider got %d refreshes, want 1", n)
		}

		if r := e.client(t, name, "api", "-provider", "anthropic", "-in", "/tmp/refresh1.json"); r.Status != http.StatusOK {
			t.Fatalf("an API call with the new placeholder: status %d (%s), want 200", r.Status, r.Error)
		}
		if u := fo.Uses(); u[len(u)-1].Gen != 2 {
			t.Errorf("the API host got generation %d of the tokens, want the rotated generation 2", u[len(u)-1].Gen)
		}
	})

	t.Run("create api key is blocked", func(t *testing.T) {
		if r := e.client(t, name, "create-key", "-in", "/tmp/login.json"); r.Status != http.StatusForbidden {
			t.Errorf("the request that makes an API key: status %d, want 403", r.Status)
		}
		if n := fo.Count(countCreateKey); n != 0 {
			t.Errorf("the provider got %d requests that make an API key", n)
		}
		d.waitRecord(t, name, recordMatch{RuleID: policy.RuleOAuthBlocked})
	})

	t.Run("no placeholder upstream and no token in the guest", func(t *testing.T) {
		e.checkNoPlaceholderUpstream(t, tok.Access, tok.Refresh, tok1.Access, tok1.Refresh)
		e.checkNoTokenInGuest(t, name, "/tmp/login.json", "/tmp/refresh1.json", "/tmp/refresh2.json",
			e.agentFile(t, name, claudeCredentials), e.agentFile(t, name, claudeConfig))
	})

	t.Run("redirect forward closes", func(t *testing.T) {
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
		Poll(t, redirectGrace, "the end of the redirect forward on "+addr, func() error {
			c, err := net.DialTimeout("tcp", addr, 2*time.Second)
			if err != nil {
				return nil
			}
			c.Close()
			return errors.New("the host port is still open")
		})
	})

	t.Run("no secret in logs", func(t *testing.T) {
		e.checkNoSecrets(t, name)
		e.checkFakeErrors(t)
	})
}

// TestOAuthCodexGuest checks a guest login of Codex: the fixed redirect
// port, the JSON Web Token placeholders, the refusal of the token
// exchange, and the revoke that ends the login of the guest.
func TestOAuthCodexGuest(t *testing.T) {
	e := newOAuthEnv(t, 3600, nil)
	d, fo := e.d, e.fo
	oai, _ := oauth.LookupProvider(oauth.ProviderOpenAI)
	name := UniqueName("codex")
	d.Create(t, "codex", NewWorkspace(t), "--name", name)
	e.copyClient(t, name)

	res := e.client(t, name, "login", "-provider", "openai", "-out", "/tmp/login.json")
	if res.Status != http.StatusOK || res.BrowserExit == nil || *res.BrowserExit != 0 || res.RedirectPort != int(oai.LoopbackPorts[0]) {
		t.Fatalf("the login of the guest: status %d (%s %s), browser exit %v, port %d; want 200, 0, %d",
			res.Status, res.Error, res.Detail, res.BrowserExit, res.RedirectPort, oai.LoopbackPorts[0])
	}
	tok := e.guestTokens(t, name, "/tmp/login.json")
	checkJWTPlaceholder(t, "the access token", tok.Access)
	checkJWTPlaceholder(t, "the ID token", tok.ID)
	if !codexRefreshRE.MatchString(tok.Refresh) {
		t.Errorf("the refresh token of the guest is not a placeholder in the form sandpit<43 characters>")
	}
	n, _ := fo.LastLogin(oauth.ProviderOpenAI)
	e.wantOAuthSecret(t, name, "openai", oauth.ProviderOpenAI, "sandbox", fakeCodexEmail)

	c := e.waitCodexFile(t, name, func(c codexFile) error {
		if c.Tokens.Access != tok.Access || c.Tokens.ID != tok.ID || c.Tokens.Refresh != tok.Refresh {
			return errors.New("the file does not have the placeholders of the login")
		}
		return nil
	})
	checkCodexFile(t, c)

	if r := e.client(t, name, "api", "-provider", "openai", "-in", "/tmp/login.json"); r.Status != http.StatusOK {
		t.Errorf("an API call with the placeholder: status %d (%s), want 200", r.Status, r.Error)
	}
	if u := fo.Uses(); len(u) == 0 || u[len(u)-1] != (fakeUse{oauth.ProviderOpenAI, n, 1, "chatgpt.com", "/backend-api/codex/responses"}) {
		t.Errorf("the API host did not get the real access token of the login: %+v", u)
	}

	t.Run("token exchange is refused", func(t *testing.T) {
		r := e.client(t, name, "exchange", "-in", "/tmp/login.json")
		if r.Status != http.StatusBadRequest || r.Error != "unsupported_grant_type" {
			t.Errorf("the token exchange: status %d, error %q; want 400 unsupported_grant_type", r.Status, r.Error)
		}
		if n := fo.Count(countTokenExchange); n != 0 {
			t.Errorf("the provider got %d token exchanges", n)
		}
		d.waitRecord(t, name, recordMatch{RuleID: policy.RuleOAuthBlocked})
	})

	t.Run("revoke ends the login", func(t *testing.T) {
		if r := e.client(t, name, "revoke", "-in", "/tmp/login.json"); r.Status != http.StatusOK {
			t.Errorf("the revoke of the guest: status %d, want 200", r.Status)
		}
		Poll(t, oauthTimeout, "the upstream revoke", func() error {
			if len(fo.Revokes()) == 0 {
				return errors.New("no revoke")
			}
			return nil
		})
		rv := fo.Revokes()[0]
		if rv.Kind != "refresh" || rv.Login != n || rv.ClientID != oai.ClientID || rv.Hint != "refresh_token" || rv.Encoding != oauth.EncodingJSON {
			t.Errorf("the upstream revoke: %+v; want the real refresh token of login %d, the client %s, the hint refresh_token and JSON", rv, n, oai.ClientID)
		}
		Poll(t, oauthTimeout, "the removal of the login of the guest", func() error {
			if e.secret(t, name, "openai") != nil {
				return errors.New("the secret is still there")
			}
			if strings.Contains(readOptional(t, d.Paths.OAuthStateFile()), tok.Access) {
				return errors.New("the state file still has the placeholder")
			}
			return nil
		})
	})

	t.Run("no secret in logs", func(t *testing.T) {
		e.checkNoPlaceholderUpstream(t, tok.Access, tok.Refresh, tok.ID)
		e.checkNoTokenInGuest(t, name, "/tmp/login.json", e.agentFile(t, name, codexAuth))
		e.checkNoSecrets(t, name)
		e.checkFakeErrors(t)
	})
}

// TestOAuthFilesAtStart checks the agent files of a login on the host: a
// new sandbox gets them at its start, a restart keeps the placeholders, a
// running sandbox gets them at once after a login, and the removal of a
// sandbox forgets its placeholders.
func TestOAuthFilesAtStart(t *testing.T) {
	e := newOAuthEnv(t, 3600, nil)
	d, fo := e.d, e.fo
	e.browserLogin(t, "anthropic")
	sec := e.wantOAuthSecret(t, "global", "anthropic", oauth.ProviderAnthropic, "host", fakeClaudeEmail)

	name := UniqueName("claude")
	d.Create(t, "claude", NewWorkspace(t), "--name", name)
	c := e.waitClaudeFile(t, name, func(claudeFile) error { return nil })
	if !claudeAccessRE.MatchString(c.OAuth.Access) || !claudeRefreshRE.MatchString(c.OAuth.Refresh) || len(c.OAuth.Scopes) == 0 {
		t.Errorf("the credentials file does not have placeholders in the form of Claude Code and the scopes")
	}
	if c.OAuth.ExpiresAt != sec.Oauth.ExpiresAt.UnixMilli() {
		t.Errorf("the credentials file has expiresAt %d, want the expiry of the login %d", c.OAuth.ExpiresAt, sec.Oauth.ExpiresAt.UnixMilli())
	}
	if mode := strings.TrimSpace(d.Sh(t, name, "stat -c %a "+e.agentFile(t, name, claudeCredentials))); mode != "600" {
		t.Errorf("the credentials file has the mode %s, want 600", mode)
	}
	if email, _ := e.claudeAccount(t, name); email != fakeClaudeEmail {
		t.Errorf("~/%s has the account %q, want the account of the login", claudeConfig, email)
	}
	if vars := d.guestVars(t, name, "ANTHROPIC_API_KEY"); len(vars) > 0 {
		t.Errorf("a sandbox with an OAuth login has ANTHROPIC_API_KEY")
	}
	e.copyClient(t, name)
	if r := e.client(t, name, "api", "-provider", "anthropic", "-in", e.agentFile(t, name, claudeCredentials)); r.Status != http.StatusOK {
		t.Errorf("an API call with the placeholder of the credentials file: status %d (%s), want 200", r.Status, r.Error)
	}
	if u := fo.Uses(); len(u) == 0 || u[len(u)-1].Login != 1 {
		t.Errorf("the API host did not get the real access token of the host login: %+v", u)
	}

	t.Run("restart keeps the placeholders", func(t *testing.T) {
		d.MustRun(t, "stop", "-t", "1", name)
		d.MustRun(t, "start", name)
		e.waitClaudeFile(t, name, func(c2 claudeFile) error {
			if c2.OAuth.Access != c.OAuth.Access || c2.OAuth.Refresh != c.OAuth.Refresh {
				return errors.New("the placeholders changed at the restart")
			}
			return nil
		})
	})

	t.Run("running sandbox gets the files of a new login", func(t *testing.T) {
		cx := UniqueName("codex")
		d.Create(t, "codex", NewWorkspace(t), "--name", cx)
		if r := d.Exec(t, cx, "test", "-e", e.agentFile(t, cx, codexAuth)); r.Code == 0 {
			t.Fatalf("a codex sandbox has ~/%s before a login", codexAuth)
		}
		e.deviceLogin(t)
		checkCodexFile(t, e.waitCodexFile(t, cx, func(codexFile) error { return nil }))
		e.checkNoTokenInGuest(t, cx, e.agentFile(t, cx, codexAuth))
		e.checkNoSecrets(t, name, cx)
	})

	t.Run("rm forgets the placeholders", func(t *testing.T) {
		if !strings.Contains(readOptional(t, d.Paths.OAuthStateFile()), c.OAuth.Access) {
			t.Fatalf("the state file does not have the placeholder of the sandbox")
		}
		d.MustRun(t, "rm", "-f", name)
		Poll(t, oauthTimeout, "the removal of the placeholders of the sandbox", func() error {
			if strings.Contains(readOptional(t, d.Paths.OAuthStateFile()), c.OAuth.Access) {
				return errors.New("the state file still has the placeholder")
			}
			return nil
		})
	})

	t.Run("no secret in logs", func(t *testing.T) {
		e.checkNoPlaceholderUpstream(t, c.OAuth.Access, c.OAuth.Refresh)
		e.checkNoSecrets(t)
		e.checkFakeErrors(t)
	})
}

// freePort returns a free TCP port of 127.0.0.1 on the host.
func freePort(t *testing.T) uint16 {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return uint16(ln.Addr().(*net.TCPAddr).Port)
}

// sameURL tells if two URLs have the same scheme, host, path and query
// values.
func sameURL(a, b string) bool {
	ua, err1 := url.Parse(a)
	ub, err2 := url.Parse(b)
	if err1 != nil || err2 != nil || ua.Scheme != ub.Scheme || ua.Host != ub.Host || ua.EscapedPath() != ub.EscapedPath() {
		return false
	}
	qa, qb := ua.Query(), ub.Query()
	if len(qa) != len(qb) {
		return false
	}
	for k, v := range qa {
		if !slices.Equal(v, qb[k]) {
			return false
		}
	}
	return true
}

// TestOAuthBrowserPolicy checks the decisions of the daemon for the URLs
// of the BROWSER shim: a login URL opens, a URL with an unknown parameter
// waits for a browser approval, a deny rule for the authorize host stops
// the URL, an http URL and a URL with user info are refused, and a browser
// that fails gives the not-opened decision with the URL.
func TestOAuthBrowserPolicy(t *testing.T) {
	e := newOAuthEnv(t, 3600, map[string]any{"approvals": map[string]any{"enabled": true, "timeout": "90s"}})
	d := e.d
	ant, _ := oauth.LookupProvider(oauth.ProviderAnthropic)
	name := UniqueName("claude")
	d.Create(t, "claude", NewWorkspace(t), "--name", name)

	// The URLs of the test. Each one has its own state value. Only the
	// state of the login URL reaches the fake provider.
	redirect := ant.RedirectURI(freePort(t))
	loginURL := func() string {
		_, challenge := oauth.NewPKCE()
		u, err := ant.AuthorizeURL(redirect, oauth.NewState(), challenge)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	login := loginURL()
	const shim = `exec "$BROWSER" "$1"`
	open := func(u string) Result {
		t.Helper()
		r := d.RunWith(t, RunOptions{Timeout: loginTimeout}, "exec", name, "--", "sh", "-c", shim, "sh", u)
		e.keep(r.Stdout, r.Stderr)
		return r
	}
	newEvents := func(before int) []map[string]any {
		var out []map[string]any
		for _, m := range e.events("oauth.browser")[before:] {
			if dataStr(m, "sandbox") == name {
				out = append(out, m)
			}
		}
		return out
	}
	waitDecision := func(t *testing.T, before int, decision string) map[string]any {
		t.Helper()
		var found map[string]any
		Poll(t, oauthTimeout, "a browser event "+decision, func() error {
			for _, m := range newEvents(before) {
				if dataStr(m, "decision") == decision {
					found = m
					return nil
				}
			}
			return fmt.Errorf("no %s event", decision)
		})
		return found
	}

	t.Run("login URL opens", func(t *testing.T) {
		visits, evs := len(e.visits(t)), len(e.events("oauth.browser"))
		if r := open(login); r.Code != 0 {
			t.Fatalf("the shim with a login URL: want exit code 0: %s", r)
		}
		v := e.newVisits(t, visits, 1)[0]
		if v.Host != "claude.com" || len(v.Steps) == 0 || v.Steps[0].Status != http.StatusFound {
			t.Errorf("fakebrowser: want the authorize URL with a redirect, got %s %+v", v.Host, v.Steps)
		}
		ev := waitDecision(t, evs, "opened")
		if ev["login"] != true || "http://localhost:"+strconv.Itoa(dataInt(ev, "redirect_port"))+"/callback" != redirect || dataStr(ev, "url") != "" {
			t.Errorf("the event of a login URL: login %v, redirect_port %d, url set %v; want a login with the port of %s and no URL",
				ev["login"], dataInt(ev, "redirect_port"), dataStr(ev, "url") != "", redirect)
		}
	})

	t.Run("unknown parameter needs an approval", func(t *testing.T) {
		visits, evs := len(e.visits(t)), len(e.events("oauth.browser"))
		odd := loginURL() + "&e2e_extra=1"
		done := make(chan Result, 1)
		go func() {
			done <- d.run(RunOptions{Timeout: loginTimeout}, "exec", name, "--", "sh", "-c", shim, "sh", odd)
		}()
		ap := d.waitApproval(t, name, "claude.com")
		if ap.Kind == nil || *ap.Kind != api.ApprovalKindBrowser || ap.Browser == nil || ap.Browser.Login || !sameURL(ap.Browser.Url, odd) {
			t.Errorf("the approval of a URL with an unknown parameter: want a browser approval that shows the full URL and is not a login")
		}
		waitDecision(t, evs, "asked")
		if n := len(e.visits(t)); n != visits {
			t.Errorf("fakebrowser loaded %d URLs before the answer", n-visits)
		}
		d.MustRun(t, "approve", ap.Id, "--scope", "once")
		var r Result
		select {
		case r = <-done:
		case <-time.After(loginTimeout + time.Minute):
			t.Fatalf("the shim did not end after the approval")
		}
		e.keep(r.Stdout, r.Stderr)
		if r.Code != 0 {
			t.Errorf("the shim after the approval: want exit code 0: %s", r)
		}
		v := e.newVisits(t, visits, 1)[0]
		if !slices.Contains(v.Params, "e2e_extra") {
			t.Errorf("fakebrowser did not load the approved URL")
		}
		waitDecision(t, evs, "opened")
	})

	t.Run("deny rule stops the URL", func(t *testing.T) {
		visits, evs := len(e.visits(t)), len(e.events("oauth.browser"))
		rule := d.addRule(t, "deny", "network", "claude.com", "--sandbox", name)
		r := open(login)
		d.MustRun(t, "policy", "rm", rule.Id)
		if r.Code == 0 || !strings.Contains(r.Stderr, "sandpit-browser:") {
			t.Errorf("the shim with a denied URL: want a failure with the message of the shim: %s", r)
		}
		ev := waitDecision(t, evs, "denied")
		if dataStr(ev, "host") != "claude.com" || !strings.Contains(dataStr(ev, "reason"), "network policy") {
			t.Errorf("the event of a denied URL: host %q, reason %q; want claude.com and the network policy", dataStr(ev, "host"), dataStr(ev, "reason"))
		}
		if n := len(e.visits(t)); n != visits {
			t.Errorf("fakebrowser loaded %d URLs that the policy denies", n-visits)
		}
	})

	t.Run("http and user info are refused", func(t *testing.T) {
		u, _ := url.Parse(login)
		for _, bad := range []string{
			"http://" + u.Host + u.Path + "?" + u.RawQuery,
			"https://e2e-user:e2e-password@" + u.Host + u.Path + "?" + u.RawQuery,
		} {
			visits, evs := len(e.visits(t)), len(e.events("oauth.browser"))
			if r := open(bad); r.Code == 0 {
				t.Errorf("the shim with a URL that is not valid: want a failure: %s", r)
			}
			ev := waitDecision(t, evs, "denied")
			if ev["login"] == true {
				t.Errorf("a URL that is not valid counts as a login URL")
			}
			if strings.Contains(fmt.Sprint(ev), "e2e-password") {
				t.Errorf("the event has the user info of the URL")
			}
			if n := len(e.visits(t)); n != visits {
				t.Errorf("fakebrowser loaded %d URLs that are not valid", n-visits)
			}
		}
	})

	t.Run("failed browser gives not-opened", func(t *testing.T) {
		visits, evs := len(e.visits(t)), len(e.events("oauth.browser"))
		writeFile(t, e.failFile, "")
		defer os.Remove(e.failFile)
		// A new state value: the URL is in the event and in the output
		// of the shim by design.
		u := loginURL()
		r := open(u)
		if r.Code == 0 || !strings.Contains(r.Stderr, "sandpit-browser:") {
			t.Errorf("the shim with a browser that fails: want a failure with the message of the shim: %s", r)
		}
		lines := strings.Split(strings.TrimSpace(r.Stderr), "\n")
		if !sameURL(lines[len(lines)-1], u) {
			t.Errorf("the shim does not show the URL that the browser did not open")
		}
		ev := waitDecision(t, evs, "not-opened")
		if ev["login"] != true || !sameURL(dataStr(ev, "url"), u) {
			t.Errorf("the event of a login URL that did not open: want the login URL in the event")
		}
		if vs := e.newVisits(t, visits, 1); vs[0].Result != "no-browser" {
			t.Errorf("fakebrowser: want no-browser, got %s", vs[0].Result)
		}
	})

	t.Run("no secret in logs", func(t *testing.T) {
		e.checkNoSecrets(t, name)
	})
}

// TestAgentOAuth checks a login on the host with the real agents of the
// official templates claude-code, codex and gemini: the agent reads its
// agent files and calls its API host with the placeholder, and the API
// host gets the real token of the login. It needs the templates in
// SANDPIT_E2E_AGENT_TEMPLATES, as TestAgentSmoke does.
func TestAgentOAuth(t *testing.T) {
	m, err := parseTemplateRefs(os.Getenv("SANDPIT_E2E_AGENT_TEMPLATES"))
	if err != nil {
		t.Fatalf("SANDPIT_E2E_AGENT_TEMPLATES: %v", err)
	}
	if m["claude"] == "" && m["codex"] == "" && m["gemini"] == "" {
		t.Skip("the test needs the real template of claude, codex or gemini: set SANDPIT_E2E_AGENT_TEMPLATES=claude=REF,codex=REF,gemini=REF")
	}
	requireSuite(t)
	f := NewFakeNet(t)
	off := newOfflineProxy(t, f)
	// A short lifetime: the agents and the host refresh the tokens.
	e := newOAuthEnvWith(t, f, off.Settings(), 120, nil, WithoutTemplate())
	d, fo := e.d, e.fo

	for _, c := range []struct {
		agent, provider, host string
		login                 func(t *testing.T)
	}{
		{"claude", oauth.ProviderAnthropic, "api.anthropic.com", func(t *testing.T) { e.browserLogin(t, "anthropic") }},
		{"codex", oauth.ProviderOpenAI, "chatgpt.com", func(t *testing.T) { e.deviceLogin(t) }},
		{"gemini", oauth.ProviderGoogle, "cloudcode-pa.googleapis.com", func(t *testing.T) { e.googleLogin(t) }},
	} {
		t.Run(c.agent, func(t *testing.T) {
			ref := AgentTemplate(t, c.agent)
			c.login(t)
			n, _ := fo.LastLogin(c.provider)
			name := UniqueName(c.agent)
			d.PullTemplateRef(t, ref)
			d.Create(t, c.agent, NewWorkspace(t), "--name", name, "--template", ref, "--", "--version")
			Poll(t, smokeTimeout, "the end of the agent session", func() error {
				if s := d.Inspect(t, name).AgentSession; s == nil || s.Running || s.ExitCode == nil {
					return errors.New("the agent session did not stop")
				}
				return nil
			})
			uses, refreshes := len(fo.Uses()), fo.Count(countRefresh)
			// The agent runs with the home folder of the agent user,
			// which has the agent files of the login.
			r := d.RunWith(t, RunOptions{Timeout: smokeTimeout}, slices.Concat([]string{"exec", name, "--", "timeout", callTimeout}, smokeCalls[c.agent])...)
			e.keep(r.Stdout, r.Stderr)
			hit := false
			for _, u := range fo.Uses()[uses:] {
				if u.Provider == c.provider && u.Login == n && u.Host == c.host {
					hit = true
				}
			}
			if !hit {
				t.Errorf("the agent call did not reach %s with the real token of the login: %s", c.host, r)
			}
			t.Logf("the provider got %d refreshes during the agent call", fo.Count(countRefresh)-refreshes)
			d.MustRun(t, "stop", name)
		})
	}

	t.Run("no secret in logs", func(t *testing.T) {
		e.checkNoSecrets(t)
		e.checkFakeErrors(t)
	})
}
