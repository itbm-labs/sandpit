//go:build e2e

package e2e

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// TestLocalToken checks API tokens on the local socket of a real daemon:
// the admin makes a run token, the token has the run scope only, a host
// folder outside its roots is refused, a wrong token gets 401, the token
// stays after a restart, and a revoke stops it at once. No log has the
// token value.
func TestLocalToken(t *testing.T) {
	d := NewDaemon(t, WithoutTemplate())
	admin := d.Client()
	ctx := Context(t)

	// With no token, the local socket gives the admin scope.
	info, err := admin.SystemInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.Client == nil || info.Client.Scope != api.TokenScopeAdmin || info.Client.Transport != api.ClientAccessTransportLocal {
		t.Errorf("client with no token: %+v", info.Client)
	}
	if info.DaemonId == nil || len(*info.DaemonId) != 32 {
		t.Fatalf("daemon_id %v, want 32 hexadecimal digits", info.DaemonId)
	}
	daemonID := *info.DaemonId

	ws := NewWorkspace(t)
	created, err := admin.CreateToken(ctx, api.TokenCreate{Name: "e2e-run", Scope: api.TokenScopeRun, Roots: &[]string{ws}})
	if err != nil {
		t.Fatal(err)
	}
	secret := created.Value[len(tokens.Prefix)+tokens.IDLength+1:]
	run, err := client.New(hostURL(d.Paths.Socket()), client.WithToken(created.Value), client.WithUserAgent("sandpit-e2e"))
	if err != nil {
		t.Fatal(err)
	}
	readTok, err := admin.CreateToken(ctx, api.TokenCreate{Name: "e2e-read", Scope: api.TokenScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	read, err := client.New(hostURL(d.Paths.Socket()), client.WithToken(readTok.Value), client.WithUserAgent("sandpit-e2e"))
	if err != nil {
		t.Fatal(err)
	}

	// The run token can list sandboxes, and the daemon knows who it is.
	if _, err := run.ListSandboxes(ctx, nil); err != nil {
		t.Fatalf("list sandboxes with the run token: %v", err)
	}
	info, err = run.SystemInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.Client == nil || info.Client.Scope != api.TokenScopeRun || info.Client.Transport != api.ClientAccessTransportLocal ||
		info.Client.TokenId == nil || *info.Client.TokenId != created.Token.Id {
		t.Errorf("client with the run token: %+v", info.Client)
	}

	// A change of policy needs the admin scope.
	_, err = run.UpdatePolicy(ctx, api.PolicyUpdate{})
	var e *client.Error
	if !client.IsForbidden(err) || !errors.As(err, &e) || e.Reason != client.ReasonInsufficientScope {
		t.Errorf("policy change with the run token: %v, want 403 insufficient_scope", err)
	}
	// A token cannot make a token unless it has the admin scope.
	if _, err := read.CreateToken(ctx, api.TokenCreate{Name: "x", Scope: api.TokenScopeRead}); !client.IsForbidden(err) {
		t.Errorf("create a token with the read token: %v, want 403", err)
	}
	// A run token cannot use a host folder outside its roots. The daemon
	// refuses the request before it looks for the template.
	other := t.TempDir()
	if _, err := run.CreateSandbox(ctx, api.SandboxCreate{Agent: "shell", Workspace: &other}); !client.IsForbidden(err) {
		t.Errorf("create with a workspace outside the roots: %v, want 403", err)
	}
	// A read token cannot make a sandbox.
	if _, err := read.CreateSandbox(ctx, api.SandboxCreate{Agent: "shell"}); !client.IsForbidden(err) {
		t.Errorf("create with the read token: %v, want 403", err)
	}

	// A wrong token gets 401.
	wrong := created.Value[:len(created.Value)-10] + strings.Repeat("A", 10)
	if wrong == created.Value {
		wrong = created.Value[:len(created.Value)-10] + strings.Repeat("B", 10)
	}
	bad, err := client.New(hostURL(d.Paths.Socket()), client.WithToken(wrong), client.WithUserAgent("sandpit-e2e"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bad.ListSandboxes(ctx, nil); !client.IsUnauthenticated(err) {
		t.Errorf("list with a wrong token: %v, want 401", err)
	}

	// The token and the daemon ID stay after a restart.
	d.Restart(t)
	ctx = Context(t)
	if _, err := run.ListSandboxes(ctx, nil); err != nil {
		t.Fatalf("list sandboxes with the run token after a restart: %v", err)
	}
	info, err = admin.SystemInfo(ctx)
	if err != nil || info.DaemonId == nil || *info.DaemonId != daemonID {
		t.Errorf("daemon_id after a restart: %v, %v; want %s", info.DaemonId, err, daemonID)
	}

	// A revoke stops the token at once.
	if err := admin.DeleteToken(ctx, created.Token.Id); err != nil {
		t.Fatal(err)
	}
	if _, err := run.ListSandboxes(ctx, nil); !client.IsUnauthenticated(err) {
		t.Errorf("list with a revoked token: %v, want 401", err)
	}
	list, err := admin.ListTokens(ctx)
	if err != nil || len(list) != 1 || list[0].Name != "e2e-read" {
		t.Errorf("tokens after the revoke: %+v, %v", list, err)
	}

	// No file of the daemon has the secret part of a token.
	for _, path := range []string{d.LogPath, d.Paths.DaemonLog(), d.Paths.TokensFile()} {
		data, err := os.ReadFile(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			t.Fatal(err)
		}
		if strings.Contains(string(data), secret) {
			t.Errorf("%s holds the secret part of a token", path)
		}
	}
}
