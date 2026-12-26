package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// The tests of OAuth logins run against the login rules of the clienttest
// fake. A browser or device login completes after OpPolls polls, and a
// manual login after the code "CODE#" + clienttest.LoginState(id).

// loginOp returns the last operation of the kind secret.login of the fake,
// or nil.
func loginOp(h *harness) *api.Operation {
	h.srv.Lock()
	defer h.srv.Unlock()
	var last *api.Operation
	for _, op := range h.srv.Operations {
		if op.Kind == api.OperationKindSecretLogin && (last == nil || op.Id > last.Id) {
			c := *op
			last = &c
		}
	}
	return last
}

// goodCode returns the code that completes the manual login of the
// operation id.
func goodCode(id string) string { return "AUTHCODE-0123456789#" + clienttest.LoginState(id) }

// codeOnlyInSubmit fails the test when the code is in the output, or in a
// request other than the POST of the code.
func codeOnlyInSubmit(t *testing.T, h *harness, code string) {
	t.Helper()
	if strings.Contains(h.out(), code) || strings.Contains(h.errs(), code) {
		t.Errorf("the code is in the output: stdout %q, stderr %q", h.out(), h.errs())
	}
	h.srv.Lock()
	defer h.srv.Unlock()
	for _, r := range h.srv.Requests {
		if r.Method == "POST" && strings.HasPrefix(r.Path, "/v1/operations/") && strings.HasSuffix(r.Path, "/code") {
			continue
		}
		if strings.Contains(r.Path, code) || strings.Contains(r.Query, code) || strings.Contains(string(r.Body), code) {
			t.Errorf("the code is in the request %s %s", r.Method, r.Path)
		}
	}
}

// loginRequest returns the method of the last login request to scope and
// service.
func loginRequest(t *testing.T, h *harness, scope, service string) api.SecretLoginMethod {
	t.Helper()
	var req api.SecretLoginRequest
	h.body("POST", "/v1/secrets/"+scope+"/"+service+"/login", &req)
	return req.Method
}

// cancels returns the number of DELETE requests of the operation id.
func cancels(h *harness, id string) int { return len(h.srv.RequestsTo("DELETE", "/v1/operations/"+id)) }

// runWithTerm runs the CLI with term as the terminal of stdin.
func (h *harness) runWithTerm(term Terminal, args ...string) int {
	h.t.Helper()
	h.stdout.mu.Lock()
	h.stdout.buf.Reset()
	h.stdout.mu.Unlock()
	h.stderr.mu.Lock()
	h.stderr.buf.Reset()
	h.stderr.mu.Unlock()
	d := h.deps()
	d.Terminal = term
	a := newApp(d)
	root := a.rootCmd()
	root.SetArgs(args)
	return a.report(root.Execute())
}

// codeTerm is a terminal whose ReadPassword gives the code of the current
// login. With block, ReadPassword waits until block closes.
type codeTerm struct {
	fakeTerm
	h     *harness
	code  func(id string) string
	block chan struct{}

	mu    sync.Mutex
	reads int
}

func (c *codeTerm) ReadPassword() ([]byte, error) {
	c.mu.Lock()
	c.reads++
	c.mu.Unlock()
	if c.block != nil {
		<-c.block
		return nil, io.EOF
	}
	op := loginOp(c.h)
	if op == nil {
		return nil, io.EOF
	}
	return []byte(" " + c.code(op.Id) + " \n"), nil
}

func (c *codeTerm) readCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads
}

// codeReader is a stdin that gives one line with the code of the current
// login. It waits for the login operation first.
type codeReader struct {
	h    *harness
	line func(id string) string
	r    *bytes.Reader
}

func (c *codeReader) Read(p []byte) (int, error) {
	if c.r == nil {
		deadline := time.Now().Add(10 * time.Second)
		op := loginOp(c.h)
		for op == nil && time.Now().Before(deadline) {
			time.Sleep(2 * time.Millisecond)
			op = loginOp(c.h)
		}
		if op == nil {
			return 0, io.EOF
		}
		c.r = bytes.NewReader([]byte(c.line(op.Id)))
	}
	return c.r.Read(p)
}

// withDisplay makes the CLI see a display, so that a login opens a browser.
func withDisplay(h *harness) { h.env["DISPLAY"] = ":0" }

// overSSH makes the CLI see an SSH session, so that a login opens no
// browser and picks a method that needs none.
func overSSH(h *harness) { h.env["SSH_CONNECTION"] = "192.0.2.1 50000 192.0.2.2 22" }

// fakeOpener writes a settings file whose oauth.open_command is a script
// that writes its arguments to a file, and returns the path of that file.
// With fail, the script exits with status 3.
func fakeOpener(t *testing.T, h *harness, fail bool) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake opener is a shell script")
	}
	dir := t.TempDir()
	args := filepath.Join(dir, "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + args + "'\n"
	if fail {
		script += "exit 3\n"
	}
	prog := filepath.Join(dir, "open-browser")
	if err := os.WriteFile(prog, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(h.paths.ConfigDir, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := "oauth:\n  open_command: [\"" + prog + "\", \"--new-window\"]\n"
	if err := os.WriteFile(h.paths.SettingsFile(), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	return args
}

func TestSecretLoginBrowserNoBrowser(t *testing.T) {
	h := newHarness(t)
	withDisplay(h)
	args := fakeOpener(t, h, false)
	h.mustRun(0, "secret", "login", "anthropic", "--no-browser")
	if m := loginRequest(t, h, "global", "anthropic"); m != api.SecretLoginMethodBrowser {
		t.Errorf("method %q, want browser", m)
	}
	op := loginOp(h)
	if op == nil || op.State != api.OperationStateSucceeded {
		t.Fatalf("operation %+v", op)
	}
	for _, want := range []string{
		"To log in to anthropic, open this URL in a browser on this computer:",
		"https://auth.example.test/oauth/authorize?state=" + clienttest.LoginState(op.Id),
		"Waiting for the login until ",
		"Press Ctrl-C to cancel.",
		"Running sandboxes that use the login get its agent files now.",
	} {
		if !strings.Contains(h.errs(), want) {
			t.Errorf("stderr has no %q: %q", want, h.errs())
		}
	}
	if strings.Contains(h.errs(), "opened the URL") {
		t.Errorf("--no-browser opened the URL: %q", h.errs())
	}
	if _, err := os.Stat(args); err == nil {
		t.Error("--no-browser ran the open command")
	}
	if h.out() != "Secret anthropic is set for global with an OAuth login (account user@example.com).\n" {
		t.Errorf("stdout %q", h.out())
	}
	if n := cancels(h, op.Id); n != 0 {
		t.Errorf("%d cancels", n)
	}

	// ls shows the login as KIND oauth with an expiry, and no token.
	h.mustRun(0, "secret", "ls")
	row := tableLine(h.out(), "anthropic")
	if !strings.Contains(h.out(), "EXPIRES") || !strings.Contains(row, " oauth ") || !strings.Contains(row, "in ") {
		t.Errorf("ls = %q", h.out())
	}
}

func TestSecretLoginOpensBrowser(t *testing.T) {
	h := newHarness(t)
	withDisplay(h)
	args := fakeOpener(t, h, false)
	h.mustRun(0, "secret", "login", "anthropic")
	if m := loginRequest(t, h, "global", "anthropic"); m != api.SecretLoginMethodBrowser {
		t.Errorf("method %q, want browser with a display", m)
	}
	op := loginOp(h)
	if !strings.Contains(h.errs(), "Sandpit opened the URL in your browser.") {
		t.Errorf("stderr %q", h.errs())
	}
	b, err := os.ReadFile(args)
	if err != nil {
		t.Fatalf("the open command did not run: %v", err)
	}
	want := "--new-window\nhttps://auth.example.test/oauth/authorize?state=" + clienttest.LoginState(op.Id) + "\n"
	if string(b) != want {
		t.Errorf("arguments of the open command %q, want %q", b, want)
	}
}

func TestSecretLoginSandboxScope(t *testing.T) {
	h := newHarness(t)
	overSSH(h)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "codex", State: api.SandboxStateRunning})
	h.mustRun(0, "secret", "login", "openai", "--sandbox", "box")
	if m := loginRequest(t, h, "box", "openai"); m != api.SecretLoginMethodDevice {
		t.Errorf("method %q, want device", m)
	}
	if !strings.HasPrefix(h.out(), "Secret openai is set for box with an OAuth login") {
		t.Errorf("stdout %q", h.out())
	}
	// An unknown sandbox is an API error.
	if code := h.run("secret", "login", "openai", "--sandbox", "nosuch"); code != 125 || !strings.Contains(h.errs(), "no sandbox") {
		t.Errorf("unknown sandbox: exit %d, %q", code, h.errs())
	}
}

func TestSecretLoginOpenFails(t *testing.T) {
	h := newHarness(t)
	withDisplay(h)
	fakeOpener(t, h, true)
	h.mustRun(0, "secret", "login", "anthropic", "--method", "browser")
	if !strings.Contains(h.errs(), "Sandpit could not open a browser (") || !strings.Contains(h.errs(), "Open the URL yourself.") {
		t.Errorf("stderr %q", h.errs())
	}
	// The error of the opener has no query of the URL. Only the line of
	// the URL has it.
	op := loginOp(h)
	for _, l := range strings.Split(h.errs(), "\n") {
		if strings.Contains(l, "could not open") && strings.Contains(l, clienttest.LoginState(op.Id)) {
			t.Errorf("the error of the opener has the state: %q", l)
		}
	}
}

func TestSecretLoginManualStdin(t *testing.T) {
	h := newHarness(t)
	overSSH(h)
	h.stdin = &codeReader{h: h, line: func(id string) string { return goodCode(id) + "\r\n" }}
	h.mustRun(0, "secret", "login", "anthropic")
	if m := loginRequest(t, h, "global", "anthropic"); m != api.SecretLoginMethodManual {
		t.Errorf("method %q, want manual over SSH", m)
	}
	op := loginOp(h)
	if op.State != api.OperationStateSucceeded {
		t.Errorf("state %s", op.State)
	}
	var body api.LoginCode
	h.body("POST", "/v1/operations/"+op.Id+"/code", &body)
	if body.Code != goodCode(op.Id) {
		t.Errorf("code %q, want %q", body.Code, goodCode(op.Id))
	}
	for _, want := range []string{"open this URL in a browser:", "the page shows a code"} {
		if !strings.Contains(h.errs(), want) {
			t.Errorf("stderr has no %q: %q", want, h.errs())
		}
	}
	if strings.Contains(h.errs(), "Code (no echo)") {
		t.Errorf("a prompt with no terminal: %q", h.errs())
	}
	codeOnlyInSubmit(t, h, "AUTHCODE-0123456789")

	// --no-input with stdin that is not a terminal: the code comes from
	// stdin, so no question is needed.
	h.stdin = &codeReader{h: h, line: func(id string) string { return goodCode(id) }}
	h.mustRun(0, "--no-input", "secret", "login", "anthropic", "--method", "manual")

	// A code of another login: the daemon refuses it, and the CLI cancels
	// the login.
	h.stdin = &codeReader{h: h, line: func(string) string { return "AUTHCODE-0123456789#other-state\n" }}
	if code := h.run("secret", "login", "anthropic", "--method", "manual"); code != 125 || !strings.Contains(h.errs(), "the code is for another login") {
		t.Errorf("wrong state: exit %d, %q", code, h.errs())
	}
	op = loginOp(h)
	if n := cancels(h, op.Id); n != 1 {
		t.Errorf("%d cancels after a refused code", n)
	}
	codeOnlyInSubmit(t, h, "AUTHCODE-0123456789")

	// No code on stdin.
	h.stdin = strings.NewReader("")
	if code := h.run("secret", "login", "anthropic", "--method", "manual"); code != 125 || !strings.Contains(h.errs(), "stdin has no code") {
		t.Errorf("empty stdin: exit %d, %q", code, h.errs())
	}
	if n := cancels(h, loginOp(h).Id); n != 1 {
		t.Errorf("%d cancels after empty stdin", n)
	}

	// A line that is too long.
	h.stdin = strings.NewReader(strings.Repeat("a", maxLoginCode+10) + "\n")
	if code := h.run("secret", "login", "anthropic", "--method", "manual"); code != 125 || !strings.Contains(h.errs(), "longer than 4096 bytes") {
		t.Errorf("long code: exit %d, %q", code, h.errs())
	}
}

func TestSecretLoginManualPrompt(t *testing.T) {
	h := newHarness(t)
	overSSH(h)
	term := &codeTerm{fakeTerm: fakeTerm{isTerm: true}, h: h, code: goodCode}
	if code := h.runWithTerm(term, "secret", "login", "anthropic"); code != 0 {
		t.Fatalf("exit %d: %s %s", code, h.out(), h.errs())
	}
	if !strings.Contains(h.errs(), "Code (no echo): \n") {
		t.Errorf("no prompt: %q", h.errs())
	}
	if term.readCount() != 1 || term.raw != 1 || term.restored != 1 {
		t.Errorf("reads %d, raw %d, restored %d", term.readCount(), term.raw, term.restored)
	}
	codeOnlyInSubmit(t, h, "AUTHCODE-0123456789")

	// A code in a bad form: the CLI asks again, at most 3 times, then
	// cancels the login.
	bad := &codeTerm{fakeTerm: fakeTerm{isTerm: true}, h: h, code: func(string) string { return "no-state-here" }}
	if code := h.runWithTerm(bad, "secret", "login", "anthropic", "--method", "manual"); code != 125 {
		t.Errorf("bad code: exit %d, %q", code, h.errs())
	}
	if bad.readCount() != maxCodeTries || strings.Count(h.errs(), "Code (no echo)") != maxCodeTries ||
		strings.Count(h.errs(), "Warning: the code is not valid") != maxCodeTries-1 {
		t.Errorf("reads %d, stderr %q", bad.readCount(), h.errs())
	}
	if n := cancels(h, loginOp(h).Id); n != 1 {
		t.Errorf("%d cancels after bad codes", n)
	}
	codeOnlyInSubmit(t, h, "no-state-here")

	// --no-input in a terminal: no login starts.
	before := len(h.srv.RequestsTo("POST", "/v1/secrets/global/anthropic/login"))
	if code := h.runWithTerm(&codeTerm{fakeTerm: fakeTerm{isTerm: true}, h: h, code: goodCode}, "--no-input", "secret", "login", "anthropic"); code != 125 ||
		!strings.Contains(h.errs(), "--no-input does not let the CLI ask") || !strings.Contains(h.errs(), "Hint: Run the command without --no-input") {
		t.Errorf("--no-input: exit %d, %q", code, h.errs())
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/secrets/global/anthropic/login")); n != before {
		t.Errorf("--no-input started a login")
	}
}

func TestSecretLoginCancelAtPrompt(t *testing.T) {
	h := newHarness(t)
	overSSH(h)
	term := &codeTerm{fakeTerm: fakeTerm{isTerm: true}, h: h, block: make(chan struct{})}
	defer close(term.block)
	done := make(chan int, 1)
	go func() { done <- h.runWithTerm(term, "secret", "login", "anthropic") }()
	waitUntil(t, "the prompt", func() bool { return term.readCount() == 1 })
	waitUntil(t, "SIGINT", func() bool { return h.signal(os.Interrupt) })
	if code := <-done; code != 130 || !strings.Contains(h.errs(), "Error: the login was cancelled") {
		t.Errorf("exit %d, %q", code, h.errs())
	}
	op := loginOp(h)
	if n := cancels(h, op.Id); n != 1 || op.State != api.OperationStateFailed {
		t.Errorf("%d cancels, state %s", n, op.State)
	}
	// The terminal mode is back, although ReadPassword did not return.
	term.fakeTerm.mu.Lock()
	raw, restored := term.raw, term.restored
	term.fakeTerm.mu.Unlock()
	if raw != 1 || restored != 1 {
		t.Errorf("raw %d, restored %d", raw, restored)
	}
}

func TestSecretLoginDevice(t *testing.T) {
	h := newHarness(t)
	overSSH(h)
	h.mustRun(0, "secret", "login", "openai")
	if m := loginRequest(t, h, "global", "openai"); m != api.SecretLoginMethodDevice {
		t.Errorf("method %q, want device over SSH", m)
	}
	for _, want := range []string{
		"To log in to openai, open this page in a browser on any computer:",
		"https://auth.example.test/device",
		"Type this code on the page: FAKE-1234",
		"Waiting for the login until ",
	} {
		if !strings.Contains(h.errs(), want) {
			t.Errorf("stderr has no %q: %q", want, h.errs())
		}
	}
	if strings.Contains(h.errs(), "opened the URL") || strings.Contains(h.errs(), "could not open") {
		t.Errorf("a login over SSH tried to open a browser: %q", h.errs())
	}

	// secret set --oauth runs the same login.
	h.mustRun(0, "secret", "set", "openai", "--oauth")
	if !strings.Contains(h.errs(), "FAKE-1234") || !strings.HasPrefix(h.out(), "Secret openai is set for global with an OAuth login") {
		t.Errorf("set --oauth: %q %q", h.out(), h.errs())
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/secrets/global/openai/login")); n != 2 {
		t.Errorf("%d login requests", n)
	}
	if n := len(h.srv.RequestsTo("PUT", "/v1/secrets/global/openai")); n != 0 {
		t.Errorf("set --oauth sent a value")
	}
}

// The CLI tells the condition of a Google login before the URL. The other
// services have none.
func TestSecretLoginCondition(t *testing.T) {
	h := newHarness(t)
	h.allServices()
	withDisplay(h)
	h.mustRun(0, "secret", "login", "google", "--no-browser")
	const want = "The login of the service google has a condition: it needs a Gemini Code Assist Standard or Enterprise licence. With another account, set a paid API key: sandpit secret set google\n"
	i, j := strings.Index(h.errs(), want), strings.Index(h.errs(), "To log in to google")
	if i < 0 || j < i {
		t.Errorf("stderr %q", h.errs())
	}
	h.mustRun(0, "secret", "login", "anthropic", "--no-browser")
	if strings.Contains(h.errs(), "has a condition") {
		t.Errorf("a condition for anthropic: %q", h.errs())
	}
}

func TestSecretLoginBrowserOverSSH(t *testing.T) {
	h := newHarness(t)
	overSSH(h)
	h.mustRun(0, "secret", "login", "anthropic", "--method", "browser")
	if !strings.Contains(h.errs(), "the browser must open http://localhost:54545/callback on this computer") {
		t.Errorf("stderr %q", h.errs())
	}
	if strings.Contains(h.errs(), "opened the URL") {
		t.Errorf("a login over SSH opened a browser: %q", h.errs())
	}
}

func TestSecretLoginCancel(t *testing.T) {
	h := newHarness(t)
	withDisplay(h)
	h.srv.Lock()
	h.srv.OpPolls = 1 << 30
	h.srv.Unlock()
	done := make(chan int, 1)
	go func() { done <- h.run("secret", "login", "anthropic", "--no-browser") }()
	waitUntil(t, "the wait for the login", func() bool {
		op := loginOp(h)
		return op != nil && len(h.srv.RequestsTo("GET", "/v1/operations/"+op.Id)) > 0
	})
	waitUntil(t, "SIGINT", func() bool { return h.signal(os.Interrupt) })
	if code := <-done; code != 130 || !strings.Contains(h.errs(), "Error: the login was cancelled") {
		t.Errorf("exit %d, %q", code, h.errs())
	}
	op := loginOp(h)
	if n := cancels(h, op.Id); n != 1 {
		t.Errorf("%d cancels", n)
	}
	if op.State != api.OperationStateFailed || op.Error == nil || op.Error.Code != "conflict" {
		t.Errorf("operation %+v", op)
	}
	if !strings.Contains(h.errs(), "Sandpit cancelled the login on the daemon.") {
		t.Errorf("stderr %q", h.errs())
	}
}

func TestSecretLoginTimeout(t *testing.T) {
	h := newHarness(t)
	withDisplay(h)
	h.srv.Lock()
	h.srv.OpPolls = 1 << 30
	h.srv.Unlock()
	if code := h.run("secret", "login", "anthropic", "--no-browser", "--timeout", "150ms"); code != 125 ||
		!strings.Contains(h.errs(), "Error: the login did not complete in 150ms") || !strings.Contains(h.errs(), "Hint: Start the login again: sandpit secret login anthropic") {
		t.Errorf("exit %d, %q", code, h.errs())
	}
	if n := cancels(h, loginOp(h).Id); n != 1 {
		t.Errorf("%d cancels", n)
	}
}

func TestSecretLoginJSON(t *testing.T) {
	h := newHarness(t)
	withDisplay(h)
	h.mustRun(0, "--format", "json", "secret", "login", "anthropic", "--no-browser")
	lines := strings.Split(strings.TrimSpace(h.out()), "\n")
	if len(lines) != 2 {
		t.Fatalf("stdout %q, want two JSON lines", h.out())
	}
	var start, end api.Operation
	if err := json.Unmarshal([]byte(lines[0]), &start); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &end); err != nil {
		t.Fatal(err)
	}
	if start.Kind != api.OperationKindSecretLogin || start.State != api.OperationStateRunning || start.Login == nil || str(start.Login.AuthorizeUrl) == "" {
		t.Errorf("first line %s", lines[0])
	}
	if end.Id != start.Id || end.State != api.OperationStateSucceeded || end.Login == nil || str(end.Login.AccountEmail) != "user@example.com" {
		t.Errorf("last line %s", lines[1])
	}
	// The steps are on stderr.
	if !strings.Contains(h.errs(), "open this URL") {
		t.Errorf("stderr %q", h.errs())
	}
}

// TestSecretLoginPlainStore checks the warning for a secret file that is not
// encrypted: a login gives it one time, on stderr, and no other store gives it.
func TestSecretLoginPlainStore(t *testing.T) {
	const warning = "Warning: the secret file of the daemon is not encrypted. "
	h := newHarness(t)
	// Over SSH, the login of openai uses the device method, which opens no
	// browser.
	overSSH(h)
	args := func(format string, set bool) []string {
		if set {
			return []string{"--format", format, "secret", "set", "openai", "--oauth"}
		}
		return []string{"--format", format, "secret", "login", "openai"}
	}
	for store, want := range map[string]int{"file": 1, "keychain": 0, "file+systemd-creds": 0, "file+dpapi": 0} {
		h.srv.Lock()
		h.srv.Info.SecretStore = store
		h.srv.Unlock()
		for _, set := range []bool{false, true} {
			h.mustRun(0, args("table", set)...)
			if n := strings.Count(h.errs(), warning); n != want || strings.Contains(h.out(), "Warning") {
				t.Errorf("%s: %d warnings, want %d: stdout %q, stderr %q", store, n, want, h.out(), h.errs())
			}
			h.mustRun(0, args("json", set)...)
			if n := strings.Count(h.errs(), warning); n != want {
				t.Errorf("%s: JSON: %d warnings, want %d: %q", store, n, want, h.errs())
			}
			for line := range strings.Lines(h.out()) {
				if !json.Valid([]byte(line)) {
					t.Errorf("%s: stdout has a line that is not JSON: %q", store, line)
				}
			}
		}
	}

	// A login that fails stores nothing, so it gives no warning.
	h.srv.Lock()
	h.srv.Info.SecretStore = "file"
	h.srv.Unlock()
	h.stdin = strings.NewReader("")
	if code := h.run("secret", "login", "anthropic", "--method", "manual"); code != 125 || strings.Contains(h.errs(), warning) {
		t.Errorf("failed login: exit %d, stderr %q", code, h.errs())
	}
}

func TestSecretLoginErrors(t *testing.T) {
	h := newHarness(t)
	overSSH(h)
	for _, tc := range []struct {
		args []string
		code int
		msg  string
	}{
		{[]string{"secret", "login"}, 125, "takes one SERVICE name"},
		{[]string{"secret", "login", "anthropic", "openai"}, 125, "takes one SERVICE name"},
		{[]string{"secret", "login", "anthropic", "--method", "magic"}, 125, `unknown --method "magic"`},
		{[]string{"secret", "login", "anthropic", "--timeout", "-1s"}, 125, "--timeout must be 0 or more"},
		{[]string{"secret", "login", "github"}, 125, "the service github has no OAuth login"},
		{[]string{"secret", "login", "nosuch"}, 125, "nosuch is not a built-in credential service"},
		{[]string{"secret", "login", "openai", "--method", "manual"}, 125, "has no login with this method"},
		{[]string{"secret", "set", "openai", "--oauth", "--value-stdin"}, 125, "--oauth runs a login and takes no value"},
	} {
		if code := h.run(tc.args...); code != tc.code || !strings.Contains(h.errs(), tc.msg) {
			t.Errorf("%v: exit %d, %q; want %d and %q", tc.args, code, h.errs(), tc.code, tc.msg)
		}
	}
	h.run("secret", "login", "github")
	if !strings.Contains(h.errs(), "Hint: Set an API key with: sandpit secret set github") {
		t.Errorf("no hint: %q", h.errs())
	}

	// A login that fails on the daemon.
	h.srv.Lock()
	h.srv.FailLogin = &api.Error{Code: "unavailable", Message: "the provider did not answer"}
	h.srv.Unlock()
	if code := h.run("secret", "login", "openai"); code != 125 || !strings.Contains(h.errs(), "Error: the provider did not answer") {
		t.Errorf("failed login: exit %d, %q", code, h.errs())
	}
	if n := cancels(h, loginOp(h).Id); n != 0 {
		t.Errorf("%d cancels of a login that ended", n)
	}
}

func TestSecretLsOAuth(t *testing.T) {
	h := newHarness(t)
	now := time.Now().UTC()
	h.srv.Lock()
	h.srv.Secrets["global/anthropic"] = api.Secret{
		Scope: "global", Name: "anthropic", Kind: api.SecretKindService, UpdatedAt: &now, Store: ptr("file"),
		Oauth: &api.SecretOAuth{Provider: "anthropic", Origin: api.SecretOAuthOriginHost, ExpiresAt: ptr(now.Add(3*time.Hour + time.Minute))},
	}
	h.srv.Secrets["box/openai"] = api.Secret{
		Scope: "box", Name: "openai", Kind: api.SecretKindService, UpdatedAt: &now, Store: ptr("file"),
		Oauth: &api.SecretOAuth{Provider: "openai", Origin: api.SecretOAuthOriginSandbox, NeedsLogin: true, ExpiresAt: ptr(now.Add(-time.Hour))},
	}
	h.srv.Secrets["global/github"] = api.Secret{Scope: "global", Name: "github", Kind: api.SecretKindService, UpdatedAt: &now, Store: ptr("file")}
	h.srv.Unlock()
	h.mustRun(0, "secret", "ls")
	if f := strings.Fields(tableLine(h.out(), "anthropic")); len(f) < 3 || f[2] != "oauth" || !strings.Contains(tableLine(h.out(), "anthropic"), "in 3 hours") {
		t.Errorf("anthropic row %q", tableLine(h.out(), "anthropic"))
	}
	if row := tableLine(h.out(), "openai"); !strings.Contains(row, " oauth ") || !strings.Contains(row, "login needed") {
		t.Errorf("openai row %q", row)
	}
	if f := strings.Fields(tableLine(h.out(), "github")); len(f) < 3 || f[2] != "service" || f[len(f)-1] != "-" {
		t.Errorf("github row %q", tableLine(h.out(), "github"))
	}
}

func TestServicesLogin(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "services")
	lines := strings.Split(strings.TrimSpace(h.out()), "\n")
	if f := strings.Fields(lines[0]); f[len(f)-1] != "LOGIN" {
		t.Errorf("header %q", lines[0])
	}
	want := map[string]string{"anthropic": "browser,manual", "openai": "browser,device", "github": "-"}
	for name, login := range want {
		f := strings.Fields(tableLine(h.out(), name))
		if len(f) == 0 || f[len(f)-1] != login {
			t.Errorf("%s row %q, want LOGIN %s", name, tableLine(h.out(), name), login)
		}
	}
}

// browserApproval returns a pending browser approval for the URL.
func browserApproval(id, u string) api.Approval {
	kind := api.ApprovalKindBrowser
	return api.Approval{
		Id: id, Kind: &kind, Sandbox: "box", Host: "docs.example.com", Port: 443, CreatedAt: time.Now(),
		ExpiresAt: time.Now().Add(time.Minute), State: api.ApprovalStatePending,
		Process: &api.ProcessInfo{Command: ptr("node"), Pid: ptr(7)},
		Browser: &api.BrowserApproval{Url: u, Host: "docs.example.com", Path: "/guide"},
		Warning: ptr("The URL comes from the sandbox. Open it only if you expect it."),
	}
}

func TestApprovalsBrowser(t *testing.T) {
	h := newHarness(t)
	short := "https://docs.example.com/guide?x=1"
	long := "https://docs.example.com/guide?q=" + strings.Repeat("a", 200) + "&end=1"
	evil := browserApproval("ap-evil", "https://docs.example.com/\u202egnp.exe")
	h.srv.Lock()
	h.srv.Approvals = []api.Approval{browserApproval("ap-short", short), browserApproval("ap-long", long), evil}
	h.srv.Unlock()

	h.mustRun(0, "approvals")
	if row := tableLine(h.out(), "ap-short"); !strings.Contains(row, "browser") || !strings.Contains(row, short) || !strings.Contains(row, "node (7)") {
		t.Errorf("short row %q", row)
	}
	row := tableLine(h.out(), "ap-long")
	if strings.Contains(row, long) || !strings.Contains(row, "https://docs.example.com/guide?q=aaa") || !strings.Contains(row, "...") {
		t.Errorf("long row %q", row)
	}
	if !strings.Contains(h.out(), "Full URL of ap-long: "+long+"\n") || strings.Contains(h.out(), "Full URL of ap-short") {
		t.Errorf("full URLs: %q", h.out())
	}
	if strings.Contains(h.out(), "\u202e") || !strings.Contains(h.out(), `\u202e`) {
		t.Errorf("bidi control in the output: %q", h.out())
	}

	h.mustRun(0, "approve", "ap-long", "--scope", "sandbox")
	if h.out() != "Allowed the URL "+long+" for box (sandbox).\n" || !strings.Contains(h.errs(), "Open it only if you expect it.") {
		t.Errorf("approve: %q, %q", h.out(), h.errs())
	}
	h.mustRun(0, "deny", "ap-short")
	if h.out() != "Denied the URL "+short+" for box.\n" {
		t.Errorf("deny: %q", h.out())
	}

	// --follow shows the full URL of a new request.
	done := make(chan int, 1)
	go func() { done <- h.run("approvals", "-f") }()
	waitUntil(t, "the event stream", func() bool { return len(h.srv.RequestsTo("GET", "/v1/approvals")) >= 2 })
	ap := browserApproval("ap-new", long)
	h.srv.Publish("approval.requested", "box", eventData(t, ap))
	ap.State = api.ApprovalStateDenied
	h.srv.Publish("approval.resolved", "box", eventData(t, ap))
	waitUntil(t, "the resolved line", func() bool { return strings.Contains(h.out(), "Resolved ap-new:") })
	if !strings.Contains(h.out(), "Request ap-new: box wants to open "+long+" in the browser of the host (expires ") ||
		!strings.Contains(h.out(), "Resolved ap-new: "+long+" is denied.") {
		t.Errorf("follow output %q", h.out())
	}
	waitUntil(t, "SIGINT", func() bool { return h.signal(os.Interrupt) })
	if code := <-done; code != 0 {
		t.Errorf("approvals -f: exit %d", code)
	}
}

func TestHeadless(t *testing.T) {
	for _, tc := range []struct {
		env  map[string]string
		goos string
		want bool
	}{
		{map[string]string{}, "linux", true},
		{map[string]string{"DISPLAY": ":0"}, "linux", false},
		{map[string]string{"WAYLAND_DISPLAY": "wayland-0"}, "freebsd", false},
		{map[string]string{"DISPLAY": ":0", "SSH_CONNECTION": "a b c d"}, "linux", true},
		{map[string]string{"SSH_TTY": "/dev/pts/1"}, "darwin", true},
		{map[string]string{"SSH_CLIENT": "a b c"}, "windows", true},
		{map[string]string{}, "darwin", false},
		{map[string]string{}, "windows", false},
	} {
		if got := headless(func(k string) string { return tc.env[k] }, tc.goos); got != tc.want {
			t.Errorf("headless(%v, %s) = %v, want %v", tc.env, tc.goos, got, tc.want)
		}
	}
}

func TestDefaultLoginMethod(t *testing.T) {
	b, m, d := api.SecretLoginMethodBrowser, api.SecretLoginMethodManual, api.SecretLoginMethodDevice
	for _, tc := range []struct {
		methods   []api.SecretLoginMethod
		noDisplay bool
		want      api.SecretLoginMethod
	}{
		{[]api.SecretLoginMethod{b, m}, false, b},
		{[]api.SecretLoginMethod{b, m}, true, m},
		{[]api.SecretLoginMethod{b, d}, true, d},
		{[]api.SecretLoginMethod{b, d}, false, b},
		{[]api.SecretLoginMethod{b}, true, b},
		{[]api.SecretLoginMethod{d}, false, d},
		{nil, true, b},
		{nil, false, b},
	} {
		if got := defaultLoginMethod(tc.methods, tc.noDisplay); got != tc.want {
			t.Errorf("defaultLoginMethod(%v, %v) = %s, want %s", tc.methods, tc.noDisplay, got, tc.want)
		}
	}
}

func TestUntilAndCutText(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		t    time.Time
		want string
	}{
		{now.Add(-time.Second), "expired"},
		{now.Add(30 * time.Second), "in less than 1 minute"},
		{now.Add(90 * time.Second), "in 1 minute"},
		{now.Add(5*time.Hour + time.Minute), "in 5 hours"},
		{now.Add(72*time.Hour + time.Minute), "in 3 days"},
	} {
		if got := until(tc.t); got != tc.want {
			t.Errorf("until(%v) = %q, want %q", time.Until(tc.t), got, tc.want)
		}
	}
	if got := cutText("abcdef", 6); got != "abcdef" {
		t.Errorf("cutText = %q", got)
	}
	if got := cutText("abcdefg", 6); got != "abc..." {
		t.Errorf("cutText = %q", got)
	}
	if got := cutText("ééééééé", 6); got != "ééé..." {
		t.Errorf("cutText = %q", got)
	}
}
