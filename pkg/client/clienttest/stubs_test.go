package clienttest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The test helpers of the fake files. Each fake file of a feature has a
// test file of the same name, for example kits_test.go, that checks the
// fake with the SDK calls of the feature.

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
		{api.Error{Code: "not_implemented", Message: "Kit support is not available in this version of Sandpit."}, http.StatusNotImplemented, false},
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
