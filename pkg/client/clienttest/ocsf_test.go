package clienttest

import (
	"context"
	"testing"

	"github.com/itbm/sandpit/pkg/client"
)

// TestOCSFStub checks the OCSF export and the streamEventsOCSF hook: as in
// the daemon, GET /v1/events with format=ocsf answers 501.
func TestOCSFStub(t *testing.T) {
	expectStubs(t, "The OCSF export", []stubCall{
		{"PolicyLogOCSF", func(ctx context.Context, c *client.Client) error { return closeErr(c.PolicyLogOCSF(ctx, nil)) }},
		{"OCSFEvents", func(ctx context.Context, c *client.Client) error {
			return closeErr(c.OCSFEvents(ctx, client.EventFilter{NoReconnect: true}))
		}},
	})
}
