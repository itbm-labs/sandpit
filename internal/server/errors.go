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

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/diskspace"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// maxJSONBody is the largest JSON request body.
const maxJSONBody = 1 << 20

// codeUnauthenticated is the error code of a request without a valid
// token. It gives 401.
const codeUnauthenticated = "unauthenticated"

// maxReasonLen is the longest Error.reason.
const maxReasonLen = 64

// apiError is an error answer of the API.
type apiError struct {
	Status  int
	Code    string
	Message string
	Hint    string
	// Reason is the stable detail code of Error.reason, or "".
	Reason string
}

func (e *apiError) Error() string { return e.Message }

func newError(status int, code, format string, args ...any) *apiError {
	return &apiError{Status: status, Code: code, Message: fmt.Sprintf(format, args...)}
}

func (e *apiError) withHint(h string) *apiError {
	e.Hint = h
	return e
}

// withReason sets the stable detail code of Error.reason. The value must
// be one of the values of api/openapi.yaml.
func (e *apiError) withReason(reason string) *apiError {
	e.Reason = reason
	return e
}

// errorReason returns the reason of an error that has an ErrorReason
// method, or "". A reason that is not a stable code (1 to 64 lowercase
// letters, digits and '_') gives "", so that no free text gets into
// Error.reason.
func errorReason(err error) string {
	var re interface{ ErrorReason() string }
	if !errors.As(err, &re) {
		return ""
	}
	r := re.ErrorReason()
	if !validReason(r) {
		return ""
	}
	return r
}

// validReason tells if r is a stable code: 1 to 64 lowercase letters,
// digits and '_'.
func validReason(r string) bool {
	if r == "" || len(r) > maxReasonLen {
		return false
	}
	for _, c := range r {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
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

// unauthenticated is the error for a request without a valid token: 401
// with the code unauthenticated.
func unauthenticated(format string, args ...any) *apiError {
	return newError(http.StatusUnauthorized, codeUnauthenticated, format, args...)
}

func unavailable(format string, args ...any) *apiError {
	return newError(http.StatusServiceUnavailable, sandbox.CodeUnavailable, format, args...)
}

// unavailableFeature is the error for a feature that this version of
// Sandpit does not have, for example a built-in credential service that
// is not available: 501 with the code not_implemented.
func unavailableFeature(feature string) *apiError {
	return newError(http.StatusNotImplemented, sandbox.CodeNotImplemented,
		"%s is not available in this version of Sandpit.", feature)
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
	case codeUnauthenticated:
		return http.StatusUnauthorized, true
	case sandbox.CodeNotImplemented:
		return http.StatusNotImplemented, true
	case sandbox.CodeUnavailable:
		return http.StatusServiceUnavailable, true
	case sandbox.CodeTooManyRequests:
		return http.StatusTooManyRequests, true
	case sandbox.CodeInternal:
		return http.StatusInternalServerError, true
	}
	return http.StatusInternalServerError, false
}

// toAPIError maps an error of a daemon package to an API error. It copies
// the reason of an error that has an ErrorReason method into
// apiError.Reason, when the API error has no reason yet.
func toAPIError(err error) *apiError {
	e := toAPIErrorNoReason(err)
	if e.Reason != "" {
		return e
	}
	if r := errorReason(err); r != "" {
		c := *e
		c.Reason = r
		return &c
	}
	return e
}

// toAPIErrorNoReason maps an error of a daemon package to an API error,
// with no reason from an ErrorReason method.
func toAPIErrorNoReason(err error) *apiError {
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
		id := "ID"
		var ce *policy.ConflictError
		if errors.As(err, &ce) {
			id = ce.ID
		}
		return conflict("%s", err.Error()).withHint("Remove the old rule first: sandpit policy rm " + id)
	case errors.Is(err, policy.ErrRuleNotFound):
		return notFound("%s", err.Error()).withHint("List the rules with: sandpit policy ls")
	case errors.Is(err, approvals.ErrNotFound):
		return notFound("%s", err.Error()).withHint("The request got an answer already, or its time ended. List the requests that wait with: sandpit approvals")
	case errors.Is(err, secrets.ErrNotFound):
		return notFound("%s", err.Error()).withHint("List the secrets and their scopes with: sandpit secret ls")
	case errors.Is(err, templates.ErrNotFound):
		return notFound("%s", err.Error())
	case errors.Is(err, templates.ErrInUse):
		return conflict("%s", err.Error()).withHint("Remove the sandboxes that use the template first.")
	case errors.Is(err, backend.ErrNotRunning):
		return conflict("%s", err.Error()).withHint("Start the sandbox first: sandpit start NAME")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return unavailable("the request was cancelled: %s", err.Error())
	case diskspace.IsFull(err):
		return unavailable("%s: %s", diskspace.Message, err.Error()).withHint(diskspace.Hint)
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
	if validReason(e.Reason) {
		r := e.Reason
		out.Reason = &r
	}
	return out
}

// writeError writes an error answer.
func (s *server) writeError(w http.ResponseWriter, r *http.Request, err error) {
	e := toAPIError(err)
	if e.Status >= 500 && e.Status != http.StatusNotImplemented {
		s.log.Warn("api error", "method", r.Method, "path", r.URL.Path, "status", e.Status, "code", e.Code, "error", e.Message)
	}
	if e.Status == http.StatusUnauthorized {
		// RFC 6750: a 401 answer names the scheme of the token.
		w.Header().Set("WWW-Authenticate", `Bearer realm="sandpit"`)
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
