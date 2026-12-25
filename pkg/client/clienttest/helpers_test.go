package clienttest

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// expectAPIError checks the status, the code and the reason of err.
func expectHelperError(t *testing.T, err error, status int, code, reason string) *client.Error {
	t.Helper()
	var e *client.Error
	if !errors.As(err, &e) {
		t.Fatalf("error %v (%T), want a *client.Error", err, err)
	}
	if e.Status != status || e.Code != code || e.Reason != reason || e.Message == "" {
		t.Fatalf("error %+v, want %d %s %q", e, status, code, reason)
	}
	return e
}

func TestSecretHelpers(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	list, err := c.SecretHelpers(ctx)
	if err != nil || list == nil || len(list) != 0 {
		t.Fatalf("helpers %v %v", list, err)
	}
	srv.SetSecretHelpers(
		api.SecretHelper{Name: "pass", Path: "/usr/libexec/sandpit/sandpit-credential-pass"},
		api.SecretHelper{Name: "vault", Path: "/home/me/.config/sandpit/helpers/sandpit-credential-vault", Version: ptr("1.2.0")},
	)
	srv.SetSecretHelperKeys("vault", api.SecretHelperKey{Key: "kv/github", Description: ptr("GitHub token")})

	list, err = c.SecretHelpers(ctx)
	if err != nil || len(list) != 2 || list[1].Name != "vault" || *list[1].Version != "1.2.0" {
		t.Fatalf("helpers %+v %v", list, err)
	}
	keys, err := c.SecretHelperKeys(ctx, "vault")
	if err != nil || len(keys) != 1 || keys[0].Key != "kv/github" {
		t.Fatalf("keys %+v %v", keys, err)
	}
	keys, err = c.SecretHelperKeys(ctx, "pass")
	if err != nil || keys == nil || len(keys) != 0 {
		t.Fatalf("keys %+v %v", keys, err)
	}
	_, err = c.SecretHelperKeys(ctx, "none")
	expectHelperError(t, err, http.StatusNotFound, "not_found", "")
	_, err = c.SecretHelperKeys(ctx, "Bad")
	expectHelperError(t, err, http.StatusBadRequest, "invalid_argument", "")

	// A service secret.
	sec, err := c.SetSecretHelper(ctx, "global", "github", api.SecretHelperRef{Helper: "vault", Key: "kv/github", CacheSeconds: ptr(60)})
	if err != nil || sec.Helper == nil || *sec.Helper != "vault" || sec.Store == nil || *sec.Store != "helper:vault" ||
		sec.Kind != api.SecretKindService {
		t.Fatalf("secret %+v %v", sec, err)
	}
	ref, ok := srv.SecretHelperRef("global", "github")
	if !ok || ref.Key != "kv/github" || ref.CacheSeconds == nil || *ref.CacheSeconds != 60 {
		t.Fatalf("reference %+v %v", ref, ok)
	}
	all, err := c.ListSecrets(ctx)
	if err != nil || len(all) != 1 || all[0].Helper == nil {
		t.Fatalf("secrets %+v %v", all, err)
	}

	// A value write over a helper secret is a conflict.
	_, err = c.PutSecret(ctx, "global", "github", "ghp_value")
	e := expectHelperError(t, err, http.StatusConflict, "conflict", "")
	if e.Hint == "" {
		t.Errorf("no hint: %+v", e)
	}
	// The removal removes the reference.
	if err := c.DeleteSecret(ctx, "global", "github"); err != nil {
		t.Fatal(err)
	}
	if _, ok := srv.SecretHelperRef("global", "github"); ok {
		t.Fatal("the reference stays")
	}
	if _, err := c.PutSecret(ctx, "global", "github", "ghp_value"); err != nil {
		t.Fatal(err)
	}
	// A helper secret replaces a value.
	if _, err := c.SetSecretHelper(ctx, "global", "github", api.SecretHelperRef{Helper: "pass", Key: "github"}); err != nil {
		t.Fatal(err)
	}
	srv.Lock()
	_, hasValue := srv.SecretValues["global/github"]
	srv.Unlock()
	if hasValue {
		t.Fatal("the value stays")
	}
}

func TestSecretHelperCustom(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	srv.SetSecretHelpers(api.SecretHelper{Name: "vault", Path: "/opt/sandpit-credential-vault"})

	_, err := c.SetSecretHelper(ctx, "global", "MY_TOKEN", api.SecretHelperRef{Helper: "vault", Key: "kv/token"})
	e := expectHelperError(t, err, http.StatusBadRequest, "invalid_argument", "")
	if e.Hint == "" {
		t.Errorf("no hint: %+v", e)
	}
	if _, err := c.PutCustomSecret(ctx, "global", "MY_TOKEN", "temporary-value", api.CustomSecretSpec{Hosts: &[]string{"api.example.com"}}); err != nil {
		t.Fatal(err)
	}
	sec, err := c.SetSecretHelper(ctx, "global", "MY_TOKEN", api.SecretHelperRef{Helper: "vault", Key: "kv/token"})
	if err != nil || sec.Kind != api.SecretKindCustom || sec.Hosts == nil || (*sec.Hosts)[0] != "api.example.com" || sec.Env == nil {
		t.Fatalf("secret %+v %v", sec, err)
	}
	// A new definition is a value write too.
	_, err = c.PutCustomSecret(ctx, "global", "MY_TOKEN", "other-value-123", api.CustomSecretSpec{Hosts: &[]string{"api.example.com"}})
	expectHelperError(t, err, http.StatusConflict, "conflict", "")
}

func TestSecretHelperInvalid(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	srv.SetSecretHelpers(api.SecretHelper{Name: "vault", Path: "/opt/sandpit-credential-vault"})
	for _, ref := range []api.SecretHelperRef{
		{Helper: "Vault", Key: "k"},
		{Helper: "vault"},
		{Helper: "vault", Key: "a\nb"},
		{Helper: "vault", Key: "k", CacheSeconds: ptr(5)},
		{Helper: "vault", Key: "k", CacheSeconds: ptr(86401)},
	} {
		_, err := c.SetSecretHelper(ctx, "global", "github", ref)
		expectHelperError(t, err, http.StatusBadRequest, "invalid_argument", "")
	}
	_, err := c.SetSecretHelper(ctx, "global", "github", api.SecretHelperRef{Helper: "pass", Key: "k"})
	expectHelperError(t, err, http.StatusNotFound, "not_found", "")

	// An OAuth login stays until the user removes it.
	srv.Lock()
	srv.Secrets["global/anthropic"] = api.Secret{Scope: "global", Name: "anthropic", Kind: api.SecretKindService,
		Oauth: &api.SecretOAuth{Provider: "anthropic", Origin: api.SecretOAuthOriginHost}}
	srv.Unlock()
	_, err = c.SetSecretHelper(ctx, "global", "anthropic", api.SecretHelperRef{Helper: "vault", Key: "k"})
	expectHelperError(t, err, http.StatusConflict, "conflict", "")
}

func TestSecretHelperOrg(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	srv.SetSecretHelpers(
		api.SecretHelper{Name: "pass", Path: "/opt/sandpit-credential-pass"},
		api.SecretHelper{Name: "vault", Path: "/opt/sandpit-credential-vault"},
	)
	srv.SetOrgPolicy(api.OrgPolicy{State: api.OrgPolicyStateActive, Constraints: &api.OrgConstraints{Helpers: &[]string{"vault"}}})
	list, err := c.SecretHelpers(ctx)
	if err != nil || len(list) != 1 || list[0].Name != "vault" {
		t.Fatalf("helpers %+v %v", list, err)
	}
	_, err = c.SetSecretHelper(ctx, "global", "github", api.SecretHelperRef{Helper: "pass", Key: "k"})
	expectHelperError(t, err, http.StatusForbidden, "forbidden", client.ReasonOrgLocked)
	_, err = c.SecretHelperKeys(ctx, "pass")
	expectHelperError(t, err, http.StatusForbidden, "forbidden", client.ReasonOrgLocked)
	if _, err := c.SetSecretHelper(ctx, "global", "github", api.SecretHelperRef{Helper: "vault", Key: "k"}); err != nil {
		t.Fatal(err)
	}

	// A policy that is not valid allows no helper.
	srv.SetOrgPolicy(api.OrgPolicy{State: api.OrgPolicyStateInvalid})
	list, err = c.SecretHelpers(ctx)
	if err != nil || len(list) != 0 {
		t.Fatalf("helpers %+v %v", list, err)
	}
	_, err = c.SetSecretHelper(ctx, "global", "github", api.SecretHelperRef{Helper: "vault", Key: "k"})
	expectHelperError(t, err, http.StatusForbidden, "forbidden", client.ReasonOrgLocked)
}
