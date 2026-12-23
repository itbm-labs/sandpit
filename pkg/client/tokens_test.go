package client

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// testTokenValue is a token value that no error may show.
const testTokenValue = "spt_secret_value_0123456789"

// TestTokenShapes checks the requests of the token calls.
func TestTokenShapes(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	tok := api.Token{Id: "t1", Name: "ci", Scope: api.TokenScopeRun, CreatedAt: now}
	runShapes(t, []shapeCase{
		{
			name: "ListTokens", method: http.MethodGet, path: "/v1/tokens",
			call:   func(ctx context.Context, c *Client) (any, error) { return c.ListTokens(ctx) },
			status: http.StatusOK, answer: map[string]any{"items": []any{tok}},
			check: func(t *testing.T, v any) {
				if got := v.([]api.Token); len(got) != 1 || got[0].Name != "ci" {
					t.Errorf("tokens %+v", got)
				}
			},
		},
		{
			name: "CreateToken", method: http.MethodPost, path: "/v1/tokens",
			contentType: "application/json",
			body:        `{"name":"ci","scope":"run","expires_in":3600,"roots":["/work"]}`,
			call: func(ctx context.Context, c *Client) (any, error) {
				return c.CreateToken(ctx, api.TokenCreate{Name: "ci", Scope: api.TokenScopeRun, ExpiresIn: ptr(int64(3600)), Roots: &[]string{"/work"}})
			},
			status: http.StatusCreated, answer: api.TokenCreated{Token: tok, Value: testTokenValue},
			check: func(t *testing.T, v any) {
				if got := decodeAs[api.TokenCreated](t, v); got.Value != testTokenValue || got.Token.Id != "t1" {
					t.Errorf("created %+v", got)
				}
			},
		},
		{
			name: "DeleteToken", method: http.MethodDelete, path: "/v1/tokens/ci",
			call:   func(ctx context.Context, c *Client) (any, error) { return nil, c.DeleteToken(ctx, "ci") },
			status: http.StatusNoContent,
		},
	})
}

// TestCreateTokenWrongAnswer checks that an answer with a token value but
// a wrong status gives an error without the value.
func TestCreateTokenWrongAnswer(t *testing.T) {
	c, _ := newShapeClient(t, func(w http.ResponseWriter, _ *http.Request) {
		writeTestJSON(w, http.StatusOK, api.TokenCreated{Token: api.Token{Id: "t1"}, Value: testTokenValue})
	})
	_, err := c.CreateToken(context.Background(), api.TokenCreate{Name: "ci", Scope: api.TokenScopeRun})
	if err == nil {
		t.Fatal("no error for HTTP 200")
	}
	if strings.Contains(err.Error(), testTokenValue) {
		t.Errorf("the error %q shows the token value", err)
	}
}
