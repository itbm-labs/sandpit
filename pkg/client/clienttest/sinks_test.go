package clienttest

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func TestEventSinks(t *testing.T) {
	c, s := newStubClient(t)
	ctx := context.Background()
	items, err := c.EventSinks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Errorf("items = %+v, want none", items)
	}
	types := []string{"network.decision"}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	s.SetEventSinks([]api.EventSink{
		{Name: "siem", Type: api.EventSinkTypeOtlp, Protocol: ptr(api.EventSinkProtocolGRPC), Format: api.EventSinkFormatOcsf, State: api.EventSinkStateOk, Locked: true, Delivered: ptr(int64(5)), LastSuccess: &now},
		{Name: "file", Type: api.EventSinkTypeJsonl, Format: api.EventSinkFormatSandpit, Types: &types, State: api.EventSinkStateFailing, LastError: ptr("disk full")},
	})
	// A change of the slice of the test does not change the fake.
	types[0] = "changed"
	items, err = c.EventSinks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].Name != "siem" || !items[0].Locked || *items[0].Protocol != api.EventSinkProtocolGRPC || *items[0].Delivered != 5 {
		t.Fatalf("items = %+v", items)
	}
	if items[1].Types == nil || (*items[1].Types)[0] != "network.decision" || *items[1].LastError != "disk full" {
		t.Errorf("file = %+v", items[1])
	}
}

func TestEventSinkCredential(t *testing.T) {
	c, s := newStubClient(t)
	ctx := context.Background()
	s.SetEventSinks([]api.EventSink{
		{Name: "web", Type: api.EventSinkTypeHTTP, Format: api.EventSinkFormatSandpit, State: api.EventSinkStateOk},
		{Name: "file", Type: api.EventSinkTypeJsonl, Format: api.EventSinkFormatSandpit, State: api.EventSinkStateOk},
	})
	const secret = "Bearer sk-fake-sink-secret"
	if err := c.PutEventSinkCredential(ctx, "web", api.EventSinkCredential{Headers: map[string]string{"Authorization": secret}}); err != nil {
		t.Fatal(err)
	}
	if got := s.EventSinkCredential("web"); got["Authorization"] != secret {
		t.Errorf("credential = %v", got)
	}
	// The list never has a value.
	items, err := c.EventSinks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range items {
		if e.LastError != nil && strings.Contains(*e.LastError, "sk-fake") {
			t.Errorf("the list holds the value: %+v", e)
		}
	}
	for _, tc := range []struct {
		name, sink string
		headers    map[string]string
		status     int
		code       string
	}{
		{"unknown sink", "nope", map[string]string{"Authorization": secret}, http.StatusNotFound, "not_found"},
		{"jsonl sink", "file", map[string]string{"Authorization": secret}, http.StatusBadRequest, "invalid_argument"},
		{"bad name", "Bad", map[string]string{"Authorization": secret}, http.StatusBadRequest, "invalid_argument"},
		{"reserved header", "web", map[string]string{"Content-Type": secret}, http.StatusBadRequest, "invalid_argument"},
		{"grpc header", "web", map[string]string{"grpc-timeout": secret}, http.StatusBadRequest, "invalid_argument"},
		{"duplicate header", "web", map[string]string{"X-Key": secret, "x-key": secret}, http.StatusBadRequest, "invalid_argument"},
		{"bad value", "web", map[string]string{"Authorization": " " + secret}, http.StatusBadRequest, "invalid_argument"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := c.PutEventSinkCredential(ctx, tc.sink, api.EventSinkCredential{Headers: tc.headers})
			var e *client.Error
			if !errors.As(err, &e) || e.Status != tc.status || e.Code != tc.code {
				t.Fatalf("error = %v, want %d %s", err, tc.status, tc.code)
			}
			if strings.Contains(err.Error(), "sk-fake") {
				t.Errorf("the error holds the value: %v", err)
			}
		})
	}
	if got := s.EventSinkCredential("web"); got["Authorization"] != secret || len(got) != 1 {
		t.Errorf("a refused request changed the credential: %v", got)
	}
	// An empty object removes the credential, also of a name with no
	// sink.
	if err := c.PutEventSinkCredential(ctx, "web", api.EventSinkCredential{}); err != nil {
		t.Fatal(err)
	}
	if got := s.EventSinkCredential("web"); got != nil {
		t.Errorf("credential after the remove = %v", got)
	}
	if err := c.PutEventSinkCredential(ctx, "gone", api.EventSinkCredential{}); err != nil {
		t.Errorf("remove of a name with no sink: %v", err)
	}
}
