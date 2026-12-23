package services

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestRemoteAccess(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ra, err := e.set.System.RemoteAccess(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !ra.Ssh.Enabled || ra.Tls.Enabled {
		t.Fatalf("RemoteAccess = %+v, want the defaults of the fake", ra)
	}
	listen, ca := "0.0.0.0:7443", "ab:cd"
	names := []string{"build.example.com", "10.0.0.5"}
	e.srv.SetRemoteAccess(api.RemoteAccess{
		Ssh: api.RemoteSSHAccess{Enabled: true, Socket: ptr("/run/user/1000/sandpit/remote.sock")},
		Tls: api.RemoteTLSAccess{Enabled: true, Listen: &listen, CaSha256: &ca, Names: &names},
	})
	ra, err = e.set.System.RemoteAccess(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !ra.Tls.Enabled || *ra.Tls.Listen != listen || len(*ra.Tls.Names) != 2 || *ra.Ssh.Socket != "/run/user/1000/sandpit/remote.sock" {
		t.Fatalf("RemoteAccess = %+v", ra)
	}
}

func TestTokens(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	list, err := e.set.System.Tokens(ctx)
	if err != nil || list == nil || len(list) != 0 {
		t.Fatalf("Tokens = %#v, %v, want an empty list", list, err)
	}
	tok, value, err := e.srv.AddToken("laptop", api.TokenScope("run"), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.srv.AddToken("ci", api.TokenScope("read")); err != nil {
		t.Fatal(err)
	}
	list, err = e.set.System.Tokens(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("Tokens = %+v, %v", list, err)
	}
	// The front end gets no token value.
	b, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), value) {
		t.Fatal("Tokens returns the value of a token")
	}
	var found bool
	for _, x := range list {
		if x.Id == tok.Id {
			found = x.Name == "laptop" && x.Scope == "run"
		}
	}
	if !found {
		t.Fatalf("Tokens = %+v, want the token laptop", list)
	}
}

func TestRevokeToken(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	tok, _, err := e.srv.AddToken("laptop", api.TokenScope("admin"))
	if err != nil {
		t.Fatal(err)
	}

	// Cancel: the token stays.
	e.dialogs.answer = false
	ok, err := e.set.System.RevokeToken(ctx, tok.Id)
	if err != nil || ok {
		t.Fatalf("RevokeToken after Cancel = %v, %v", ok, err)
	}
	if list, _ := e.set.System.Tokens(ctx); len(list) != 1 {
		t.Fatalf("Tokens after Cancel = %+v", list)
	}
	if e.dialogs.titles[0] != "Revoke the token" || !strings.Contains(e.dialogs.messages[0], `"laptop" with the scope admin`) {
		t.Fatalf("dialog = %q, %q", e.dialogs.titles, e.dialogs.messages)
	}

	// Revoke: the token goes.
	e.dialogs.answer = true
	ok, err = e.set.System.RevokeToken(ctx, tok.Id)
	if err != nil || !ok {
		t.Fatalf("RevokeToken = %v, %v", ok, err)
	}
	if list, _ := e.set.System.Tokens(ctx); len(list) != 0 {
		t.Fatalf("Tokens after RevokeToken = %+v", list)
	}

	// An unknown or bad ID shows no dialog.
	n := e.dialogs.confirms()
	if _, err := e.set.System.RevokeToken(ctx, tok.Id); errCode(err) != CodeNotFound {
		t.Errorf("RevokeToken of a revoked token = %v, want not_found", err)
	}
	for _, id := range []string{"", "a\nb", strings.Repeat("x", 300)} {
		if _, err := e.set.System.RevokeToken(ctx, id); errCode(err) != CodeInvalid {
			t.Errorf("RevokeToken(%q) = %v, want invalid_argument", id, err)
		}
	}
	if e.dialogs.confirms() != n {
		t.Fatal("a refused call showed a dialog")
	}
}

func TestRevokeTokenNoDialogs(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.Dialogs = nil })
	tok, _, err := e.srv.AddToken("laptop", api.TokenScope("read"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.set.System.RevokeToken(context.Background(), tok.Id); errCode(err) != CodeUnavailable {
		t.Fatalf("RevokeToken = %v, want unavailable", err)
	}
	if list, _ := e.set.System.Tokens(context.Background()); len(list) != 1 {
		t.Fatal("the token went without a dialog")
	}
}
