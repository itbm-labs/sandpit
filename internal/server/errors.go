package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"reflect"
	"strings"

	"github.com/itbm/sandpit/internal/approvals"
	"github.com/itbm/sandpit/internal/backend"
	"github.com/itbm/sandpit/internal/config"
	"github.com/itbm/sandpit/internal/policy"
	"github.com/itbm/sandpit/internal/sandbox"
	"github.com/itbm/sandpit/internal/secrets"
	"github.com/itbm/sandpit/internal/templates"
	"github.com/itbm/sandpit/pkg/api"
)

// maxJSONBody is the largest JSON request body.
const maxJSONBody = 1 << 20

// apiError is an error answer of the API.
type apiError struct {
	Status  int
	Code    string
	Message string
	Hint    string
}

func (e *apiError) Error() string { return e.Message }

func newError(status int, code, format string, args ...any) *apiError {
	return &apiError{Status: status, Code: code, Message: fmt.Sprintf(format, args...)}
}

func (e *apiError) withHint(h string) *apiError {
	e.Hint = h
	return e
}

func invalid(format string, args ...any) *apiError {
	return newError(http.StatusBadRequest, sandbox.CodeInvalid, format, args...)
}

func notFound(format string, args ...any) *apiError {
	return newError(http.StatusNotFound, sandbox.CodeNotFound, format, args...)
}

func conflict(format string, args ...any) *apiError {
	return newError(http.StatusConflict, sandbox.CodeConflict, format, args...)
}

func forbidden(format string, args ...any) *apiError {
	return newError(http.StatusForbidden, sandbox.CodeForbidden, format, args...)
}

func unavailable(format string, args ...any) *apiError {
	return newError(http.StatusServiceUnavailable, sandbox.CodeUnavailable, format, args...)
}

// phaseError is the error for a feature of a later phase of the roadmap.
func phaseError(feature string, phase int) *apiError {
	return newError(http.StatusNotImplemented, sandbox.CodeNotImplemented,
		"%s comes in phase %d of the Sandpit roadmap.", feature, phase)
}

// statusForCode maps a sandbox.Error code to an HTTP status code.
func statusForCode(code string) (int, bool) {
	switch code {
	case sandbox.CodeInvalid:
		return http.StatusBadRequest, true
	case sandbox.CodeNotFound:
		return http.StatusNotFound, true
	case sandbox.CodeConflict:
		return http.StatusConflict, true
	case sandbox.CodeForbidden:
		return http.StatusForbidden, true
	case sandbox.CodeNotImplemented:
		return http.StatusNotImplemented, true
	case sandbox.CodeUnavailable:
		return http.StatusServiceUnavailable, true
	case sandbox.CodeInternal:
		return http.StatusInternalServerError, true
	}
	return http.StatusInternalServerError, false
}

// toAPIError maps an error of a daemon package to an API error.
func toAPIError(err error) *apiError {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae
	}
	var fe *config.FileError
	if errors.As(err, &fe) {
		return conflict("%s", err.Error()).withHint("Fix the error in the settings file, then try again.")
	}
	var se *sandbox.Error
	if errors.As(err, &se) {
		status, ok := statusForCode(se.Code)
		code := se.Code
		if !ok {
			code = sandbox.CodeInternal
		}
		msg := se.Message
		if msg == "" {
			msg = http.StatusText(status)
		}
		return &apiError{Status: status, Code: code, Message: msg, Hint: se.Hint}
	}
	switch {
	case errors.Is(err, policy.ErrInvalid), errors.Is(err, approvals.ErrInvalidAnswer):
		return invalid("%s", err.Error())
	case errors.Is(err, policy.ErrConflict):
		return conflict("%s", err.Error()).withHint("Remove the old rule first: sandpit policy rm ID")
	case errors.Is(err, policy.ErrRuleNotFound), errors.Is(err, approvals.ErrNotFound),
		errors.Is(err, templates.ErrNotFound), errors.Is(err, secrets.ErrNotFound):
		return notFound("%s", err.Error())
	case errors.Is(err, templates.ErrInUse):
		return conflict("%s", err.Error()).withHint("Remove the sandboxes that use the template first.")
	case errors.Is(err, backend.ErrNotRunning):
		return conflict("%s", err.Error()).withHint("Start the sandbox first: sandpit start NAME")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return unavailable("the request was cancelled: %s", err.Error())
	}
	return newError(http.StatusInternalServerError, sandbox.CodeInternal, "%s", err.Error())
}

// apiErrorBody returns the JSON model of an error.
func apiErrorBody(e *apiError) api.Error {
	out := api.Error{Code: e.Code, Message: e.Message}
	if e.Hint != "" {
		h := e.Hint
		out.Hint = &h
	}
	return out
}

// writeError writes an error answer.
func (s *server) writeError(w http.ResponseWriter, r *http.Request, err error) {
	e := toAPIError(err)
	if e.Status >= 500 && e.Status != http.StatusNotImplemented {
		s.log.Warn("api error", "method", r.Method, "path", r.URL.Path, "status", e.Status, "code", e.Code, "error", e.Message)
	}
	writeJSON(w, e.Status, apiErrorBody(e))
}

// writeJSON writes v as a JSON answer.
func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		status = http.StatusInternalServerError
		b, _ = json.Marshal(api.Error{Code: sandbox.CodeInternal, Message: "cannot encode the answer: " + err.Error()})
	}
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(append(b, '\n'))
}

// readBody reads a request body of at most limit bytes.
func readBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return nil, newError(http.StatusRequestEntityTooLarge, sandbox.CodeInvalid,
				"the request body is larger than %d bytes", limit)
		}
		return nil, invalid("cannot read the request body: %s", err.Error())
	}
	return b, nil
}

// checkJSONType refuses a request body that is not JSON.
func checkJSONType(r *http.Request) error {
	ct := r.Header.Get("Content-Type")
	if ct == "" {
		return nil
	}
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil || (mt != "application/json" && !strings.HasSuffix(mt, "+json")) {
		return newError(http.StatusUnsupportedMediaType, sandbox.CodeInvalid,
			"the request body must be JSON (Content-Type: application/json)")
	}
	return nil
}

// decodeJSON reads a JSON request body into v. It refuses unknown fields,
// an empty body and data after the JSON value. It overwrites the body
// buffer at the end, because some bodies hold secret values.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) error {
	if err := checkJSONType(r); err != nil {
		return err
	}
	body, err := readBody(w, r, maxJSONBody)
	if err != nil {
		return err
	}
	defer clear(body)
	if len(bytes.TrimSpace(body)) == 0 {
		return invalid("the request needs a JSON body")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return invalid("bad JSON body: %s", jsonErrorText(err))
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return invalid("bad JSON body: there is data after the JSON value")
	}
	return nil
}

// jsonErrorText describes a JSON decode error. It never quotes the input,
// so that a secret value cannot get into the answer.
func jsonErrorText(err error) string {
	var se *json.SyntaxError
	if errors.As(err, &se) {
		return fmt.Sprintf("syntax error at byte %d", se.Offset)
	}
	var te *json.UnmarshalTypeError
	if errors.As(err, &te) {
		if te.Field != "" {
			return fmt.Sprintf("field %q must be of type %s, not %s", te.Field, jsonType(te.Type), te.Value)
		}
		return fmt.Sprintf("the body must be a JSON %s, not %s", jsonType(te.Type), te.Value)
	}
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return "the JSON value is not complete"
	}
	msg := err.Error()
	if strings.HasPrefix(msg, "json: unknown field ") {
		return "unknown field " + strings.TrimPrefix(msg, "json: unknown field ")
	}
	return strings.TrimPrefix(msg, "json: ")
}

// jsonType gives the JSON name of a Go type.
func jsonType(t reflect.Type) string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.String:
		return "string"
	case reflect.Bool:
		return "boolean"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return "number"
	case reflect.Slice, reflect.Array:
		return "array"
	}
	return "object"
}
