package client

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestOrgShapes checks the requests of the organisation policy calls.
func TestOrgShapes(t *testing.T) {
	pol := api.OrgPolicy{Dir: "/etc/sandpit/org", State: api.OrgPolicyStateActive, Name: ptr("acme"), Serial: ptr(int64(7))}
	runShapes(t, []shapeCase{
		{
			name: "OrgPolicy", method: http.MethodGet, path: "/v1/policy/org",
			call:   func(ctx context.Context, c *Client) (any, error) { return c.OrgPolicy(ctx) },
			status: http.StatusOK, answer: pol,
			check: func(t *testing.T, v any) {
				if got := decodeAs[api.OrgPolicy](t, v); got.State != api.OrgPolicyStateActive || got.Serial == nil || *got.Serial != 7 {
					t.Errorf("policy %+v", got)
				}
			},
		},
		{
			name: "ReloadOrgPolicy", method: http.MethodPost, path: "/v1/policy/org/reload", key: true,
			call:   func(ctx context.Context, c *Client) (any, error) { return c.ReloadOrgPolicy(ctx) },
			status: http.StatusOK, answer: pol,
		},
	})
}

// TestOrgLocked checks that a change that the organisation policy locks
// gives an *Error with the code forbidden and the reason org_locked.
func TestOrgLocked(t *testing.T) {
	c, _ := newShapeClient(t, func(w http.ResponseWriter, _ *http.Request) {
		writeTestJSON(w, http.StatusForbidden, api.Error{Code: CodeForbidden, Message: "the organisation policy locks the preset", Reason: ptr(ReasonOrgLocked)})
	})
	_, err := c.ReloadOrgPolicy(context.Background())
	var e *Error
	if !errors.As(err, &e) || !IsForbidden(err) || e.Reason != ReasonOrgLocked {
		t.Fatalf("error %#v, want forbidden with the reason %s", err, ReasonOrgLocked)
	}
}
