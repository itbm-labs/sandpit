package client

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestSinkShapes checks the requests of the event sink calls.
func TestSinkShapes(t *testing.T) {
	sink := api.EventSink{Name: "siem", Type: api.EventSinkTypeOtlp, Format: api.EventSinkFormatOcsf, State: api.EventSinkStateOk, Delivered: ptr(int64(12))}
	runShapes(t, []shapeCase{
		{
			name: "EventSinks", method: http.MethodGet, path: "/v1/system/sinks",
			call:   func(ctx context.Context, c *Client) (any, error) { return c.EventSinks(ctx) },
			status: http.StatusOK, answer: map[string]any{"items": []any{sink}},
			check: func(t *testing.T, v any) {
				if got := v.([]api.EventSink); len(got) != 1 || got[0].Name != "siem" || got[0].Format != api.EventSinkFormatOcsf {
					t.Errorf("sinks %+v", got)
				}
			},
		},
		{
			name: "PutEventSinkCredential", method: http.MethodPut, path: "/v1/system/sinks/siem/credential", key: true,
			body: `{"headers":{"Authorization":"Bearer abc"}}`,
			call: func(ctx context.Context, c *Client) (any, error) {
				return nil, c.PutEventSinkCredential(ctx, "siem", api.EventSinkCredential{Headers: map[string]string{"Authorization": "Bearer abc"}})
			},
			status: http.StatusNoContent,
		},
		{
			name: "PutEventSinkCredential/remove", method: http.MethodPut, path: "/v1/system/sinks/siem/credential", key: true,
			body: `{"headers":{}}`,
			call: func(ctx context.Context, c *Client) (any, error) {
				return nil, c.PutEventSinkCredential(ctx, "siem", api.EventSinkCredential{})
			},
			status: http.StatusNoContent,
		},
	})
}

// TestSinkCredentialError checks that an error does not show a header
// value.
func TestSinkCredentialError(t *testing.T) {
	const value = "Bearer sink-secret-0123"
	c, _ := newShapeClient(t, func(w http.ResponseWriter, _ *http.Request) {
		writeTestJSON(w, http.StatusNotFound, api.Error{Code: CodeNotFound, Message: "no event sink has the name siem"})
	})
	err := c.PutEventSinkCredential(context.Background(), "siem", api.EventSinkCredential{Headers: map[string]string{"Authorization": value}})
	if !IsNotFound(err) || strings.Contains(err.Error(), value) {
		t.Fatalf("error %v, want not found without the header value", err)
	}
}
