package client

import (
	"context"
	"net/http"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestHelperShapes checks the requests of the credential helper calls.
func TestHelperShapes(t *testing.T) {
	runShapes(t, []shapeCase{
		{
			name: "SetSecretHelper", method: http.MethodPut, path: "/v1/secrets/global/GITHUB_TOKEN/helper", key: true,
			body: `{"helper":"vault","key":"kv/github","cache_seconds":300}`,
			call: func(ctx context.Context, c *Client) (any, error) {
				return c.SetSecretHelper(ctx, "global", "GITHUB_TOKEN", api.SecretHelperRef{Helper: "vault", Key: "kv/github", CacheSeconds: ptr(300)})
			},
			status: http.StatusOK, answer: api.Secret{Name: "GITHUB_TOKEN", Scope: "global", Kind: api.SecretKindCustom, Helper: ptr("vault")},
			check: func(t *testing.T, v any) {
				if got := decodeAs[api.Secret](t, v); got.Helper == nil || *got.Helper != "vault" {
					t.Errorf("secret %+v", got)
				}
			},
		},
		{
			name: "SecretHelpers", method: http.MethodGet, path: "/v1/secret-helpers",
			call:   func(ctx context.Context, c *Client) (any, error) { return c.SecretHelpers(ctx) },
			status: http.StatusOK, answer: map[string]any{"items": []any{api.SecretHelper{Name: "vault", Path: "/usr/libexec/sandpit/helpers/vault"}}},
			check: func(t *testing.T, v any) {
				if got := v.([]api.SecretHelper); len(got) != 1 || got[0].Name != "vault" {
					t.Errorf("helpers %+v", got)
				}
			},
		},
		{
			name: "SecretHelperKeys", method: http.MethodGet, path: "/v1/secret-helpers/vault/keys",
			call:   func(ctx context.Context, c *Client) (any, error) { return c.SecretHelperKeys(ctx, "vault") },
			status: http.StatusOK, answer: map[string]any{"items": []any{api.SecretHelperKey{Key: "kv/github"}}},
			check: func(t *testing.T, v any) {
				if got := v.([]api.SecretHelperKey); len(got) != 1 || got[0].Key != "kv/github" {
					t.Errorf("keys %+v", got)
				}
			},
		},
	})
}
