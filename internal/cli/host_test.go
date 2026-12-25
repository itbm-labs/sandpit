//go:build !windows

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/hostcreds"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// TestHostAddSSH checks host add over a fake ssh: it makes a token on the
// server with "sandpit token create", keeps only the value in the
// keychain, checks the connection and never shows the value.
func TestHostAddSSH(t *testing.T) {
	rh := newRemoteHarness(t, "cli")
	old := localHostname
	localHostname = func() (string, error) { return "My-Laptop.example.com", nil }
	t.Cleanup(func() { localHostname = old })

	rh.mustRun(0, "host", "add", "build", rh.fake.sshURL())
	if got := rh.fake.tokenNames(); len(got) != 1 || got[0] != "my-laptop-build" {
		t.Fatalf("tokens on the server: %q", got)
	}
	calls := rh.sshCalls()
	want := "-o BatchMode=yes -- me@build.example sandpit --host local token create my-laptop-build --scope run --format json"
	if len(calls) == 0 || calls[0] != want {
		t.Errorf("ssh arguments %q, want %q", calls, want)
	}
	if !strings.Contains(rh.out(), "Saved host build: "+rh.fake.sshURL()+" (access run over ssh") {
		t.Errorf("host add output:\n%s", rh.out())
	}
	h, err := rh.store().Get("build")
	if err != nil {
		t.Fatal(err)
	}
	if h.Scope != "run" || h.TokenName != "my-laptop-build" || h.TokenID == "" || h.Token != hostcreds.TokenRef("build") {
		t.Errorf("saved host: %+v", h)
	}
	c, err := rh.store().Credentials(h)
	if err != nil || !strings.HasPrefix(c.Token, "sandpit_") {
		t.Fatalf("credentials: %v", err)
	}
	file, err := os.ReadFile(rh.paths.HostsFile())
	if err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{rh.out(), rh.errs(), string(file)} {
		if strings.Contains(out, c.Token) {
			t.Fatalf("the token value is in the output or the hosts file:\n%s", out)
		}
	}
	// The check of the connection used the new token.
	if reqs := rh.fake.requests("GET", "/v1/system/info"); len(reqs) == 0 || reqs[len(reqs)-1].Token != c.Token {
		t.Errorf("the check did not use the new token: %+v", reqs)
	}

	// --scope admin, and JSON output.
	rh.mustRun(0, "--format", "json", "host", "add", "ops", rh.fake.sshURL(), "--scope", "admin")
	var v hostView
	if err := json.Unmarshal([]byte(rh.out()), &v); err != nil || v.Name != "ops" || v.Scope != "admin" || v.Auth != "token" || v.TokenName != "my-laptop-ops" {
		t.Errorf("host add JSON: %v\n%s", err, rh.out())
	}

	// ls, use and rm.
	rh.mustRun(0, "host", "use", "build")
	rh.mustRun(0, "host", "ls")
	lines := strings.Split(strings.TrimSpace(rh.out()), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "NAME") || !strings.Contains(lines[1], "build") || !strings.HasSuffix(lines[1], "*") || strings.HasSuffix(lines[2], "*") {
		t.Errorf("host ls:\n%s", rh.out())
	}
	rh.mustRun(0, "-q", "host", "ls")
	if rh.out() != "build\nops\n" {
		t.Errorf("host ls -q: %q", rh.out())
	}
	rh.mustRun(0, "--format", "json", "host", "ls")
	var views []hostView
	if err := json.Unmarshal([]byte(rh.out()), &views); err != nil || len(views) != 2 || !views[0].Current || views[1].Current {
		t.Errorf("host ls JSON: %v\n%s", err, rh.out())
	}
	if strings.Contains(rh.out(), "sandpit_") {
		t.Error("host ls JSON has a token value")
	}
	rh.mustRun(0, "host", "rm", "build")
	if rh.out() != "build\n" || !strings.Contains(rh.errs(), "sandpit token rm my-laptop-build") {
		t.Errorf("host rm: %q %q", rh.out(), rh.errs())
	}
	if cur, _ := rh.store().Current(); cur != "" {
		t.Errorf("current host after rm: %q", cur)
	}
	if _, err := rh.secrets.Get(hostcreds.SecretScope, "build.token"); err == nil {
		t.Error("host rm left the token in the keychain")
	}
	// A second add with the same name makes a token with the same name on
	// the server: the server refuses it, and the error shows its hint.
	if code := rh.run("host", "add", "ops2", rh.fake.sshURL(), "--scope", "admin"); code != 0 {
		t.Fatalf("host add ops2: exit %d\n%s", code, rh.errs())
	}
	rh.mustRun(0, "host", "rm", "ops2")
	if code := rh.run("host", "add", "ops2", rh.fake.sshURL()); code != 125 ||
		!strings.Contains(rh.errs(), "Error: sandpit token create on the server: another token has this name") ||
		!strings.Contains(rh.errs(), "Hint: Use another name, or revoke the token: sandpit token rm my-laptop-ops2") {
		t.Errorf("host add with a token name that exists: exit %d\n%s", code, rh.errs())
	}
	if _, err := rh.store().Get("ops2"); err == nil {
		t.Error("a failed host add saved the host")
	}
}

// TestHostAddSSHFailures checks host add over a fake ssh that writes more
// than 64 KiB, output that is not JSON, or an error.
func TestHostAddSSHFailures(t *testing.T) {
	for _, tc := range []struct {
		mode string
		msg  string
		hint string
	}{
		{"big", "sandpit token create on the server wrote more than 65536 bytes", "shell start-up files"},
		{"badjson", "the answer of sandpit token create on the server is not valid: the output is not one JSON object", "shell start-up files"},
		{"empty", "sandpit token create on the server gave no output", " --scope run -q. Then give the value to sandpit host add on stdin, with --token-stdin."},
		{"fail", "sandpit token create on the server: another token has this name", "Hint: Use another name, or revoke the token"},
		{"denied", "make a token on the server through ssh: ssh exited with code 255: me@build: Permission denied (publickey).", "Hint: Add your SSH key"},
		{"nosandpit", "sandpit: command not found", "Hint: Install Sandpit on the server"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			rh := newRemoteHarness(t, tc.mode)
			code := rh.run("host", "add", "build", rh.fake.sshURL())
			if code != 125 || !strings.Contains(rh.errs(), tc.msg) || !strings.Contains(rh.errs(), tc.hint) {
				t.Errorf("exit %d\n%s", code, rh.errs())
			}
			if strings.Contains(rh.errs(), "xxxxxxxx") || strings.Contains(rh.errs(), "Welcome") {
				t.Errorf("the error has the output of the server:\n%s", rh.errs())
			}
			if hosts, _, err := rh.store().List(); err != nil || len(hosts) != 0 {
				t.Errorf("hosts after a failed add: %v %v", hosts, err)
			}
		})
	}
	// No ssh program.
	rh := newRemoteHarness(t, "cli")
	rh.env["SANDPIT_SSH_COMMAND"] = rh.paths.ConfigDir + "/no-ssh"
	if code := rh.run("host", "add", "build", rh.fake.sshURL()); code != 125 || !strings.Contains(rh.errs(), "Hint: Install OpenSSH") {
		t.Errorf("no ssh program: exit %d\n%s", code, rh.errs())
	}
}

// TestHostAddTokenStdin checks host add with a token on stdin: it checks
// the token with the daemon first, and saves the host only then.
func TestHostAddTokenStdin(t *testing.T) {
	rh := newRemoteHarness(t, "cli")
	rh.fake.requireToken = true
	tok, value := rh.fake.addToken("ci", api.TokenScopeRead, nil)

	rh.stdin = strings.NewReader(value + "\n")
	rh.mustRun(0, "host", "add", "ci", rh.fake.sshURL(), "--token-stdin")
	h, err := rh.store().Get("ci")
	if err != nil || h.Scope != "read" || h.TokenID != tok.Id || h.TokenName != "ci" {
		t.Fatalf("saved host %+v, %v", h, err)
	}
	if strings.Contains(rh.out()+rh.errs(), value) {
		t.Error("the output has the token value")
	}
	// The ssh program made no token.
	if got := rh.fake.tokenNames(); len(got) != 1 {
		t.Errorf("tokens: %q", got)
	}
	// A token that the daemon does not accept: the host is not saved.
	_, other := newTokenValue()
	rh.stdin = strings.NewReader(other)
	if code := rh.run("host", "add", "bad", rh.fake.sshURL(), "--token-stdin"); code != 125 ||
		!strings.Contains(rh.errs(), "host bad is not saved: the request needs a valid API token") {
		t.Errorf("unknown token: exit %d\n%s", code, rh.errs())
	}
	if strings.Contains(rh.errs(), other) {
		t.Error("the error has the token value")
	}
	if _, err := rh.store().Get("bad"); err == nil {
		t.Error("the host with a bad token was saved")
	}
	// Not a token.
	rh.stdin = strings.NewReader("hunter2-not-a-token")
	if code := rh.run("host", "add", "bad", rh.fake.sshURL(), "--token-stdin"); code != 125 || strings.Contains(rh.errs(), "hunter2") {
		t.Errorf("not a token: exit %d\n%s", code, rh.errs())
	}
	// Too much input.
	rh.stdin = strings.NewReader(strings.Repeat("a", maxTokenInput+1))
	if code := rh.run("host", "add", "bad", rh.fake.sshURL(), "--token-stdin"); code != 125 || !strings.Contains(rh.errs(), "longer than 4096 bytes") {
		t.Errorf("long input: exit %d\n%s", code, rh.errs())
	}
	// In a terminal, add asks with no echo.
	rh.term.isTerm = true
	rh.term.password = value
	rh.mustRun(0, "host", "add", "ci2", rh.fake.sshURL(), "--token-stdin")
	if !strings.Contains(rh.errs(), "Token for host ci2 (no echo)") {
		t.Errorf("prompt: %q", rh.errs())
	}
	if code := rh.run("--no-input", "host", "add", "ci3", rh.fake.sshURL(), "--token-stdin"); code != 125 || !strings.Contains(rh.errs(), "--no-input") {
		t.Errorf("--no-input: exit %d\n%s", code, rh.errs())
	}
}

// TestHostAddRefuses checks the command lines that host add refuses before
// it connects.
func TestHostAddRefuses(t *testing.T) {
	rh := newRemoteHarness(t, "cli")
	tok, value := rh.fake.addToken("x", api.TokenScopeRun, nil)
	if _, err := rh.store().Add(hostcreds.Host{Name: "build", URL: rh.fake.sshURL(), TokenID: tok.Id}, hostcreds.Credentials{Token: value}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"host", "add", "Build", "ssh://me@b"}, 125, `the host name "Build" is not valid`},
		{[]string{"host", "add", "local", "ssh://me@b"}, 125, "is not valid"},
		{[]string{"host", "add", "build", "ssh://me@b"}, 125, "a saved host has the name build"},
		{[]string{"host", "add", "lab", "tcp://lab:7443"}, 125, "needs a client bundle"},
		{[]string{"host", "add", "lab", "http://lab"}, 125, "the URL of host lab"},
		{[]string{"host", "add", "lab", "ssh://me:hunter2@lab"}, 125, "the URL of host lab"},
		{[]string{"host", "add", "lab"}, 125, "takes NAME and URL"},
		{[]string{"host", "add", "lab", "ssh://me@b", "--bundle", "f", "--token-stdin"}, 125, "cannot go together"},
		{[]string{"host", "add", "lab", "ssh://me@b", "--token-stdin", "--scope", "admin"}, 125, "--scope is only"},
		{[]string{"host", "add", "lab", "ssh://me@b", "--scope", "root"}, 125, "the token scope must be read, run or admin"},
		{[]string{"host", "rm", "nope"}, 125, `no saved host has the name "nope"`},
		{[]string{"host", "use", "nope"}, 125, `no saved host has the name "nope"`},
	} {
		code := rh.run(tc.args...)
		if code != tc.code || !strings.Contains(rh.errs(), tc.want) {
			t.Errorf("sandpit %s: exit %d, want %d and %q\n%s", strings.Join(tc.args, " "), code, tc.code, tc.want, rh.errs())
		}
		if strings.Contains(rh.errs(), "hunter2") {
			t.Errorf("sandpit %s: the error has the password", strings.Join(tc.args, " "))
		}
	}
	if calls := rh.sshCalls(); len(calls) != 0 {
		t.Errorf("a refused add ran ssh: %q", calls)
	}
	// host use local, and the warning for SANDPIT_HOST.
	rh.mustRun(0, "host", "use", "build")
	if !strings.Contains(rh.out(), "The current host is build.") || !strings.Contains(rh.errs(), "SANDPIT_HOST is set") {
		t.Errorf("host use: %q %q", rh.out(), rh.errs())
	}
	rh.mustRun(0, "host", "use", "local")
	if cur, _ := rh.store().Current(); cur != "" || !strings.Contains(rh.out(), "the local daemon") {
		t.Errorf("host use local: current %q, output %q", cur, rh.out())
	}
	// Two names to rm: one error does not stop the other.
	if code := rh.run("host", "rm", "nope", "build"); code != 125 || rh.out() != "build\n" {
		t.Errorf("host rm nope build: exit %d, %q %q", code, rh.out(), rh.errs())
	}
}

// TestBootstrapError checks the error of a failed ssh command of host add:
// a known ssh failure gets the hint of the SDK, and an error of the CLI on
// the server shows its error and hint lines.
func TestBootstrapError(t *testing.T) {
	ctx := context.Background()
	exitErr := func(code int) error {
		err := exec.Command("sh", "-c", "exit "+strconv.Itoa(code)).Run()
		if err == nil {
			t.Fatal("no exit error")
		}
		return err
	}
	var se *sandpitError
	err := bootstrapError(ctx, exitErr(1), "Error: no token\x1b[31m\nHint: do this\n", "remove hint")
	if !errors.As(err, &se) || se.msg != "sandpit token create on the server: no token [31m" || se.hint != "do this" {
		t.Errorf("CLI error: %#v", err)
	}
	err = bootstrapError(ctx, exitErr(1), "Error: no hint here\n", "remove hint")
	if !errors.As(err, &se) || se.hint != "remove hint" {
		t.Errorf("CLI error with no hint: %#v", err)
	}
	err = bootstrapError(ctx, errors.New("exec: \"ssh\": executable file not found in $PATH"), "", "remove hint")
	if !errors.As(err, &se) || !strings.Contains(se.msg, "cannot start the ssh program") || !strings.Contains(se.hint, client.EnvSSHCommand) {
		t.Errorf("no ssh: %#v", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := bootstrapError(cctx, exitErr(1), "", ""); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}
