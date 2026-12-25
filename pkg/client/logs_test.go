package client

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestSandboxLogs checks the request, the entries and the ends of
// SandboxLogs.
func TestSandboxLogs(t *testing.T) {
	var query string
	body := `{"source":"agent","message":"one"}` + "\n\n" + `{"source":"helper","message":"two","new_field":1}` + "\n"
	c, _ := newShapeClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/sandboxes/none/logs":
			writeTestJSON(w, http.StatusNotFound, api.Error{Code: CodeNotFound, Message: "no sandbox none"})
		case "/v1/sandboxes/old/logs":
			writeTestJSON(w, http.StatusNotFound, api.Error{Code: CodeNotFound, Message: noEndpoint + "GET " + r.URL.Path})
		case "/v1/sandboxes/cut/logs":
			w.Header().Set("Content-Length", "200")
			_, _ = io.WriteString(w, body+`{"source":"ag`)
		default:
			query = r.URL.RawQuery
			w.Header().Set("Content-Type", ndjsonType)
			_, _ = io.WriteString(w, body)
		}
	})
	ctx := context.Background()
	var got []api.SandboxLogEntry
	add := func(e api.SandboxLogEntry) error {
		got = append(got, e)
		return nil
	}
	want := []api.SandboxLogEntry{{Source: "agent", Message: "one"}, {Source: "helper", Message: "two"}}
	if err := c.SandboxLogs(ctx, "box", LogOptions{}, add); err != nil || !reflect.DeepEqual(got, want) || query != "" {
		t.Errorf("entries %+v, query %q, error %v", got, query, err)
	}
	if err := c.SandboxLogs(ctx, "box", LogOptions{Source: api.LogSourceHelper, Tail: ptr(0), Follow: true}, add); err != nil || query != "source=helper&tail=0&follow=true" {
		t.Errorf("query %q, error %v", query, err)
	}
	// The error of the function ends the call.
	stop := errors.New("stop")
	n := 0
	err := c.SandboxLogs(ctx, "box", LogOptions{}, func(api.SandboxLogEntry) error { n++; return stop })
	if !errors.Is(err, stop) || n != 1 {
		t.Errorf("error %v after %d entries", err, n)
	}
	if err := c.SandboxLogs(ctx, "none", LogOptions{}, add); !IsNotFound(err) || IsUnknownCall(err) {
		t.Errorf("unknown sandbox: %v", err)
	}
	if err := c.SandboxLogs(ctx, "old", LogOptions{}, add); !IsUnknownCall(err) {
		t.Errorf("old daemon: %v", err)
	}
	// A connection that breaks is not the end of the logs.
	got = nil
	if err := c.SandboxLogs(ctx, "cut", LogOptions{}, add); err == nil || !strings.Contains(err.Error(), "logs of the sandbox") || len(got) != 2 {
		t.Errorf("broken connection: %+v, error %v", got, err)
	}
}

// TestPruneTemplates checks the request and the errors of PruneTemplates.
func TestPruneTemplates(t *testing.T) {
	old := false
	c, requests := newShapeClient(t, func(w http.ResponseWriter, r *http.Request) {
		if old {
			writeTestJSON(w, http.StatusNotFound, api.Error{Code: CodeNotFound, Message: noEndpoint + "POST /v1/templates/prune"})
			return
		}
		writeTestJSON(w, http.StatusOK, api.TemplatePruneResult{Templates: []api.Template{{Id: "aaa"}}, FreedBytes: 5})
	})
	res, err := c.PruneTemplates(context.Background(), true, false)
	if err != nil || len(res.Templates) != 1 || res.FreedBytes != 5 || len(requests()) != 1 {
		t.Errorf("result %+v, error %v", res, err)
	}
	old = true
	if _, err := c.PruneTemplates(context.Background(), false, true); !IsUnknownCall(err) {
		t.Errorf("old daemon: %v", err)
	}
}
