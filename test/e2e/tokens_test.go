//go:build e2e

package e2e

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The tests of the token commands of the CLI (docs/remote.md). They use
// the local socket: with no token it gives the admin scope, and with
// SANDPIT_TOKEN it gives the scope of the token. TestLocalToken checks the
// same rules with the SDK.

// tokenEnv returns the options of a CLI command with the token value.
func tokenEnv(value string) RunOptions {
	return RunOptions{Env: []string{"SANDPIT_TOKEN=" + value}}
}

// createToken runs "sandpit --format json token create NAME ARGS..." and
// returns the result.
func createToken(t testing.TB, d *Daemon, name string, args ...string) api.TokenCreated {
	t.Helper()
	r := d.MustRun(t, append([]string{"--format", "json", "token", "create", name}, args...)...)
	var created api.TokenCreated
	if err := json.Unmarshal([]byte(r.Stdout), &created); err != nil {
		// The stdout can have the token value, so the message leaves it out.
		t.Fatalf("read the output of token create: %v\n--- stderr:\n%s", err, r.Stderr)
	}
	if _, _, err := tokens.Parse(created.Value); err != nil {
		t.Fatalf("token create gave a value that is not a token: %v", err)
	}
	return created
}

// TestToken checks "sandpit token create", "token ls" and "token rm": the
// value goes to stdout once, ls never shows a value, the options of create
// and their errors, and a revoke that stops the token at once. No log and
// no file of the daemon has a token value.
func TestToken(t *testing.T) {
	d := NewDaemon(t, WithoutTemplate())
	ws := NewWorkspace(t)

	// The text output: the value alone on stdout, the details on stderr.
	r := d.MustRun(t, "token", "create", "laptop", "--scope", "run", "--root", ws, "--description", "the laptop of the tests")
	value := strings.TrimSpace(r.Stdout)
	id, _, err := tokens.Parse(value)
	if err != nil {
		// The stdout can have the token value, so the message leaves it out.
		t.Fatalf("token create wrote a stdout of %d bytes that is not one token: %v\n--- stderr:\n%s", len(r.Stdout), err, r.Stderr)
	}
	switch {
	case strings.Contains(r.Stderr, value):
		t.Errorf("the stderr of token create has the token value")
	case !strings.Contains(r.Stderr, id) || !strings.Contains(r.Stderr, "only time"):
		t.Errorf("the stderr of token create:\n%s", r.Stderr)
	}

	// The JSON output, an expiry and a token that never expires.
	before := time.Now()
	ci := createToken(t, d, "ci", "--scope", "read", "--expires", "12h")
	if ci.Token.Scope != api.TokenScopeRead || ci.Token.ExpiresAt == nil ||
		ci.Token.ExpiresAt.Before(before.Add(11*time.Hour)) || ci.Token.ExpiresAt.After(before.Add(13*time.Hour)) {
		t.Errorf("token create --expires 12h: %+v", ci.Token)
	}
	forever := createToken(t, d, "forever", "--scope", "admin", "--expires", "never")
	if forever.Token.ExpiresAt != nil && !forever.Token.ExpiresAt.IsZero() {
		t.Errorf("token create --expires never: expires at %v", forever.Token.ExpiresAt)
	}

	// The errors of create.
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"token", "create", "laptop", "--scope", "run"}, `another token has the name "laptop"`},
		{[]string{"token", "create", "Bad Name", "--scope", "run"}, "is not valid"},
		{[]string{"token", "create", "noscope"}, "needs --scope"},
		{[]string{"token", "create", "badscope", "--scope", "owner"}, "must be read, run or admin"},
		{[]string{"token", "create", "badexpiry", "--scope", "read", "--expires", "soon"}, "--expires"},
		{[]string{"token", "create", "readroot", "--scope", "read", "--root", ws}, "only a run token can have --root"},
	} {
		r := d.Run(t, tc.args...)
		if r.Code == 0 || !strings.Contains(r.Stderr, tc.want) {
			t.Errorf("want an error with %q:\n%s", tc.want, r)
		}
	}

	// ls shows the tokens and their roots, and never a value.
	r = d.MustRun(t, "token", "ls")
	for _, want := range []string{"laptop", id, "run", ws, "ci", "read", "forever", "admin", "never"} {
		if !strings.Contains(r.Stdout, want) {
			t.Errorf("token ls has no %q:\n%s", want, r.Stdout)
		}
	}
	var list api.TokenList
	if err := json.Unmarshal([]byte(d.MustRun(t, "--format", "json", "token", "ls").Stdout), &list); err != nil || len(list.Items) != 3 {
		t.Errorf("token ls --format json: %+v, %v; want 3 tokens", list, err)
	}
	if q := strings.Fields(d.MustRun(t, "token", "ls", "-q").Stdout); len(q) != 3 {
		t.Errorf("token ls -q: %q, want 3 names", q)
	}
	noTokenIn(t, d.Paths.TokensFile())

	// The token works until rm revokes it, by its name or its ID.
	if r := d.RunWith(t, tokenEnv(value), "ls"); r.Code != 0 {
		t.Errorf("ls with the run token: %s", r)
	}
	d.MustRun(t, "token", "rm", "laptop")
	wantFail(t, d.RunWith(t, tokenEnv(value), "ls"), 125, "the token is not valid or revoked")
	d.MustRun(t, "token", "rm", ci.Token.Id)
	wantFail(t, d.RunWith(t, tokenEnv(ci.Value), "ls"), 125, "the token is not valid or revoked")
	if r := d.Run(t, "token", "rm", "laptop"); r.Code == 0 {
		t.Errorf("token rm of a token that is gone:\n%s", r)
	}
	if q := strings.Fields(d.MustRun(t, "token", "ls", "-q").Stdout); len(q) != 1 || q[0] != "forever" {
		t.Errorf("the tokens after rm: %q, want forever", q)
	}

	// A restart keeps the tokens.
	d.Restart(t)
	if r := d.RunWith(t, tokenEnv(forever.Value), "token", "ls"); r.Code != 0 {
		t.Errorf("token ls with the admin token after a restart: %s", r)
	}

	noTokenIn(t, d.LogPath, d.Paths.DaemonLog(), d.Paths.TokensFile())
	noSecretIn(t, []string{d.LogPath, d.Paths.DaemonLog(), d.Paths.TokensFile()},
		tokenSecret(t, value), tokenSecret(t, ci.Value), tokenSecret(t, forever.Value))
}

// TestTokenScopes checks the scopes of tokens with the CLI and
// SANDPIT_TOKEN on the local socket: read, run with roots, run with no
// roots and admin. A run token can use only the folders in its roots,
// publish ports only on the loopback address, and pull templates only from
// a registry.
func TestTokenScopes(t *testing.T) {
	d := NewDaemon(t)
	ws := NewWorkspace(t)
	other := NewWorkspace(t)
	read := tokenEnv(createToken(t, d, "read", "--scope", "read").Value)
	run := tokenEnv(createToken(t, d, "run", "--scope", "run", "--root", ws).Value)
	noRoots := tokenEnv(createToken(t, d, "noroots", "--scope", "run").Value)
	admin := tokenEnv(createToken(t, d, "admin", "--scope", "admin").Value)

	for _, tc := range []struct {
		name  string
		o     RunOptions
		scope api.TokenScope
	}{
		{"read", read, api.TokenScopeRead},
		{"run", run, api.TokenScopeRun},
		{"admin", admin, api.TokenScopeAdmin},
		{"no token", RunOptions{}, api.TokenScopeAdmin},
	} {
		wantAccess(t, tc.name, systemInfo(t, d, tc.o), tc.scope, api.ClientAccessTransportLocal)
	}

	create := func(o RunOptions, args ...string) Result {
		t.Helper()
		name := UniqueName("scope")
		r := d.RunWith(t, o, append([]string{"--format", "json", "create", "shell", "--template", Template(), "--name", name, "--no-start"}, args...)...)
		if r.Code == 0 {
			d.CleanupSandbox(t, name)
		}
		return r
	}

	// read: it can list, and it cannot make a sandbox.
	if r := d.RunWith(t, read, "ls"); r.Code != 0 {
		t.Errorf("ls with a read token: %s", r)
	}
	wantFail(t, create(read, "--mode", "mountless"), 125, "needs the run scope; the token has the read scope")

	// run with roots: the workspace and the mounts must be in a root.
	if r := create(run, ws); r.Code != 0 {
		t.Errorf("create in the roots: %s", r)
	}
	wantFail(t, create(run, other), 125, "is not in the roots of the token")
	wantFail(t, create(run, ws, "--mount", other+":/mnt/other"), 125, "is not in the roots of the token")
	if r := create(run, "--mode", "mountless"); r.Code != 0 {
		t.Errorf("create a mountless sandbox with a run token: %s", r)
	}

	// run with no roots: only mountless sandboxes.
	wantFail(t, create(noRoots, ws), 125, "the token has no roots")
	if r := create(noRoots, "--mode", "mountless"); r.Code != 0 {
		t.Errorf("create a mountless sandbox with a run token with no roots: %s", r)
	}

	// The policy and the tokens need admin.
	wantFail(t, d.RunWith(t, run, "policy", "allow", "network", "example.org"), 125, "needs the admin scope")
	wantFail(t, d.RunWith(t, run, "token", "ls"), 125, "needs the admin scope")
	if r := d.RunWith(t, admin, "token", "ls"); r.Code != 0 {
		t.Errorf("token ls with an admin token: %s", r)
	}

	// A run token publishes ports only on the loopback address.
	name := UniqueName("ports")
	d.MustRun(t, "create", "shell", "--template", Template(), "--mode", "mountless", "--name", name)
	d.CleanupSandbox(t, name)
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	wantFail(t, d.RunWith(t, run, "port", "publish", name, publishSpec("0.0.0.0", freeHostPort(t, "0.0.0.0"), 8080)), 125, "admin")
	if r := d.RunWith(t, run, "port", "publish", name, publishSpec("127.0.0.1", freeHostPort(t, "127.0.0.1"), 8080)); r.Code != 0 {
		t.Errorf("port publish on 127.0.0.1 with a run token: %s", r)
	}

	// A run token cannot pull a template from files of the daemon host.
	// The daemon refuses before it reads the file.
	archive := filepath.Join(t.TempDir(), "template.tar")
	wantFail(t, d.RunWith(t, run, "template", "pull", "docker-archive:"+archive), 125, "admin")
}
