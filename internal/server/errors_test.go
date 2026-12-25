package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// reasonError is an error with a stable detail code, as sandbox.Error
// with a reason.
type reasonError struct {
	code, reason string
}

func (e *reasonError) Error() string       { return "refused" }
func (e *reasonError) ErrorReason() string { return e.reason }
func (e *reasonError) Unwrap() error {
	return &sandbox.Error{Code: e.code, Message: "the change is refused", Hint: "Ask the administrator."}
}

func writeErrorBody(t *testing.T, err error) (*httptest.ResponseRecorder, api.Error) {
	t.Helper()
	s := &server{log: slog.New(slog.DiscardHandler)}
	rec := httptest.NewRecorder()
	s.writeError(rec, httptest.NewRequest("GET", "/v1/policy", nil), err)
	var out api.Error
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.Bytes(), err)
	}
	return rec, out
}

func TestErrorReason(t *testing.T) {
	// The reason of an error with an ErrorReason method reaches the
	// JSON body. The rest comes from the wrapped sandbox.Error.
	rec, out := writeErrorBody(t, fmt.Errorf("remove rule: %w", &reasonError{code: sandbox.CodeForbidden, reason: "org_locked"}))
	if rec.Code != http.StatusForbidden || out.Code != "forbidden" || deref(out.Reason) != "org_locked" ||
		out.Message != "the change is refused" || deref(out.Hint) != "Ask the administrator." {
		t.Errorf("status %d, body %s", rec.Code, rec.Body.Bytes())
	}

	// An API error keeps its own reason.
	_, out = writeErrorBody(t, forbidden("this request needs the admin scope").withReason("insufficient_scope"))
	if deref(out.Reason) != "insufficient_scope" {
		t.Errorf("reason %v", out.Reason)
	}

	// An error with no reason has no reason field.
	rec, out = writeErrorBody(t, notFound("no rule"))
	if out.Reason != nil {
		t.Errorf("reason %q", *out.Reason)
	}
	var raw map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["reason"]; ok {
		t.Errorf("body %s has a reason field", rec.Body.Bytes())
	}

	// A reason that is not a stable code is dropped, so that no free
	// text gets into the field.
	for _, bad := range []string{"", "Org Locked", "org-locked", "org_locked\n", string(make([]byte, 65))} {
		_, out := writeErrorBody(t, &reasonError{code: sandbox.CodeForbidden, reason: bad})
		if out.Reason != nil {
			t.Errorf("reason %q gave %q", bad, *out.Reason)
		}
	}
	if !validReason("kit_capability_unsupported") || validReason("a b") {
		t.Error("validReason")
	}
}

func TestOperationErrorReason(t *testing.T) {
	s := &server{log: slog.New(slog.DiscardHandler)}
	op := s.apiOperation(&sandbox.Operation{ID: "op1", Kind: sandbox.OpCreate, State: sandbox.OpFailed,
		Err: &sandbox.Error{Code: sandbox.CodeInvalid, Message: "bad kit"}})
	if op.Error == nil || op.Error.Code != "invalid_argument" || op.Error.Reason != nil {
		t.Errorf("operation error %+v", op.Error)
	}
}

func TestUnauthenticated(t *testing.T) {
	rec, out := writeErrorBody(t, unauthenticated("the token is not valid"))
	if rec.Code != http.StatusUnauthorized || out.Code != "unauthenticated" || out.Message != "the token is not valid" {
		t.Errorf("status %d, body %s", rec.Code, rec.Body.Bytes())
	}
	if got := rec.Header().Get("WWW-Authenticate"); got != `Bearer realm="sandpit"` {
		t.Errorf("WWW-Authenticate %q", got)
	}
	// A sandbox.Error with the code unauthenticated also gives 401.
	rec, out = writeErrorBody(t, &sandbox.Error{Code: "unauthenticated", Message: "no token"})
	if rec.Code != http.StatusUnauthorized || out.Code != "unauthenticated" {
		t.Errorf("status %d, body %s", rec.Code, rec.Body.Bytes())
	}
	// Other errors have no WWW-Authenticate header.
	rec, _ = writeErrorBody(t, errors.New("disk full"))
	if rec.Code != http.StatusInternalServerError || rec.Header().Get("WWW-Authenticate") != "" {
		t.Errorf("status %d, header %v", rec.Code, rec.Header())
	}
}

func TestUnavailableFeature(t *testing.T) {
	// A feature that this version of Sandpit does not have: 501, the code
	// not_implemented, and the same message as the sandbox manager and the
	// CLI.
	rec, out := writeErrorBody(t, unavailableFeature("The later credential service"))
	if rec.Code != http.StatusNotImplemented || out.Code != "not_implemented" ||
		out.Message != "The later credential service is not available in this version of Sandpit." ||
		out.Hint != nil || out.Reason != nil {
		t.Errorf("status %d, body %s", rec.Code, rec.Body.Bytes())
	}
	// The error of the sandbox manager for an agent that is not available
	// also gives 501.
	rec, out = writeErrorBody(t, &sandbox.Error{Code: sandbox.CodeNotImplemented, Message: "The future agent is not available in this version of Sandpit."})
	if rec.Code != http.StatusNotImplemented || out.Code != "not_implemented" {
		t.Errorf("status %d, body %s", rec.Code, rec.Body.Bytes())
	}
}

func TestOperationReused(t *testing.T) {
	s := &server{log: slog.New(slog.DiscardHandler)}
	op := sandbox.Operation{ID: "op1", Kind: sandbox.OpStart, State: sandbox.OpRunning}
	for _, want := range []string{"", `"reused":true`, `"reused":false`} {
		if want != "" {
			reused := want == `"reused":true`
			op.Kind, op.Reused = sandbox.OpCreate, &reused
		}
		b, err := json.Marshal(s.apiOperation(&op))
		if err != nil {
			t.Fatal(err)
		}
		if want == "" && strings.Contains(string(b), "reused") || !strings.Contains(string(b), want) {
			t.Errorf("operation %s, want %s", b, want)
		}
	}
}

func TestOperationDownload(t *testing.T) {
	s := &server{log: slog.New(slog.DiscardHandler)}
	op := sandbox.Operation{ID: "op1", Kind: sandbox.OpTemplatePull, State: sandbox.OpRunning}
	if out := s.apiOperation(&op); out.Download != nil {
		t.Errorf("download %+v of an operation with none", out.Download)
	}
	op.Download = &sandbox.Download{DoneBytes: 3, TotalBytes: 7}
	b, err := json.Marshal(s.apiOperation(&op))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"download":{"done_bytes":3,"total_bytes":7}`) {
		t.Errorf("operation %s", b)
	}
	// The event of the operation does not have it.
	if b, err = json.Marshal(&op); err != nil || strings.Contains(string(b), "ownload") {
		t.Errorf("event data %s, %v", b, err)
	}
}
