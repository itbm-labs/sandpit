package clienttest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
)

// The test helpers of the stub files. Each stub file of a feature has a
// test file of the same name, for example kits_test.go, that checks the
// gate of the feature: each SDK call of the feature gets 501
// not_implemented with the text of the daemon. The owner of a feature
// rewrites its stub file and its test file together, and keeps this file.

// stubCall is one SDK call of a stub file.
type stubCall struct {
	name string
	call func(ctx context.Context, c *client.Client) error
}

// newStubClient starts a fake daemon and returns a client for it.
func newStubClient(t *testing.T) (*client.Client, *Server) {
	t.Helper()
	srv := New(t)
	c, err := client.New(srv.Host(), client.WithPollInterval(5*time.Millisecond, 20*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	return c, srv
}

// expectStubs checks that each call gives a *client.Error with the status
// 501, the code not_implemented and the text of the daemon for feature.
func expectStubs(t *testing.T, feature string, calls []stubCall) {
	t.Helper()
	c, _ := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, sc := range calls {
		t.Run(sc.name, func(t *testing.T) {
			expectStubError(t, feature, sc.call(ctx, c))
		})
	}
}

// expectStubError checks that err is the 501 answer of the daemon for
// feature.
func expectStubError(t *testing.T, feature string, err error) {
	t.Helper()
	want := phaseErr(feature, 4).Message
	var e *client.Error
	if !errors.As(err, &e) {
		t.Fatalf("error %v (%T), want a *client.Error", err, err)
	}
	if e.Status != http.StatusNotImplemented || e.Code != client.CodeNotImplemented || !client.IsNotImplemented(err) ||
		e.Message != want || e.Reason != "" {
		t.Errorf("error %+v, want 501 not_implemented %q", e, want)
	}
}

// closeErr closes v when the call returned one, and returns err.
func closeErr[T interface{ Close() error }](v T, err error) error {
	if err == nil {
		_ = v.Close()
	}
	return err
}

// TestWriteAPIError checks the status of the answer of a hook error, as in
// the daemon: 401 with a WWW-Authenticate header for unauthenticated, and
// the reason and the hint in the body.
func TestWriteAPIError(t *testing.T) {
	for _, tc := range []struct {
		e      api.Error
		status int
		auth   bool
	}{
		{api.Error{Code: "unauthenticated", Message: "the request needs a valid token"}, http.StatusUnauthorized, true},
		{api.Error{Code: "forbidden", Message: "locked", Reason: ptr("org_locked"), Hint: ptr("Ask your administrator.")}, http.StatusForbidden, false},
		{*phaseErr("Kit support", 4), http.StatusNotImplemented, false},
	} {
		w := httptest.NewRecorder()
		writeAPIError(w, &tc.e)
		if w.Code != tc.status {
			t.Errorf("%s: HTTP %d, want %d", tc.e.Code, w.Code, tc.status)
		}
		if got := w.Header().Get("WWW-Authenticate"); (got != "") != tc.auth {
			t.Errorf("%s: WWW-Authenticate %q", tc.e.Code, got)
		}
		var got api.Error
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || !reflect.DeepEqual(got, tc.e) {
			t.Errorf("%s: body %s (%v), want %+v", tc.e.Code, w.Body.Bytes(), err, tc.e)
		}
	}
}
