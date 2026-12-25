// Package credhelper runs credential helpers. A credential helper is a
// program named sandpit-credential-<name> that gives secret values to the
// daemon, for example from a password manager or a cloud secret manager.
//
// The protocol has version ProtocolVersion. The daemon runs the helper
// with the argv [path, verb] and no shell. The verbs are:
//
//   - get: stdin is {"version":1,"key":"<key>"}. stdout is
//     {"version":1,"value":"<value>","expires_at":"<RFC 3339>"}, and
//     expires_at is optional.
//   - list: stdin is {"version":1}. stdout is
//     {"version":1,"keys":[{"key":"<key>","description":"<text>"}]}.
//   - version: stdin is empty. stdout is
//     {"version":1,"name":"<name>","helper_version":"<text>"}, and
//     helper_version is optional.
//
// The key goes on stdin and never in argv, so that other users cannot see
// it in the process list. The exit code tells the result: ExitOK (0),
// ExitNotFound (2: the helper has no value for the key), ExitNeedsLogin
// (3: the helper needs a login or is locked) and ExitBadRequest (4: the
// helper does not accept the request, for example a verb that it does not
// support). Each other exit code is a failure.
//
// The output must be one JSON object in UTF-8 with the fields of the
// protocol only, and at most MaxOutput bytes. The daemon reads at most
// MaxStderr bytes of stderr. It never logs stdout, and it removes the key
// and the value from stderr before it logs stderr. An error of this
// package never holds the key, the value, stdout or stderr: the Detail
// and Stderr fields of Error never go to a sandbox.
//
// The helper gets these variables of the daemon only: PATH, HOME,
// XDG_RUNTIME_DIR and DBUS_SESSION_BUS_ADDRESS (on Windows also
// USERPROFILE, APPDATA, LOCALAPPDATA and SystemRoot), the names of the
// setting credential_helpers.pass_env, and SANDPIT_CREDENTIAL_HELPER=1.
//
// The daemon finds a helper in the folders of credential_helpers.dirs,
// then in the folder of the daemon binary (Config). The helper file and
// its folder must belong to the daemon user or root, and the group and
// other users must not be able to write to them (see Runner.Find).
//
// The helper ExecName has no program. It runs a command of the setting
// credential_helpers.commands, which does not know the protocol (exec.go).
package credhelper

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// ProtocolVersion is the version of the helper protocol.
const ProtocolVersion = 1

// ProgramPrefix is the start of the file name of each helper program. On
// Windows the file name also ends with ".exe" (see ProgramName).
const ProgramPrefix = "sandpit-credential-"

// EnvMarker is the variable that each helper gets with the value "1".
const EnvMarker = "SANDPIT_CREDENTIAL_HELPER"

// The verbs of the protocol.
const (
	VerbGet     = "get"
	VerbList    = "list"
	VerbVersion = "version"
)

// The exit codes of the protocol. Each other exit code is a failure.
const (
	ExitOK         = 0
	ExitNotFound   = 2
	ExitNeedsLogin = 3
	ExitBadRequest = 4
)

// Limits of the protocol.
const (
	// MaxNameLen is the largest length of a helper name.
	MaxNameLen = 32
	// MaxKeyLen is the largest length of a key in bytes. The API has the
	// same limit.
	MaxKeyLen = 4096
	// MaxValueSize is the largest value that get gives. It is the limit
	// of the secret store (secrets.MaxValueSize).
	MaxValueSize = 64 << 10
	// MaxOutput is the largest stdout of a helper, for each verb.
	MaxOutput = 1 << 20
	// MaxStderr is the part of stderr that the daemon reads. It discards
	// the rest.
	MaxStderr = 4 << 10
	// MaxStderrText is the largest length of the stderr text in an Error,
	// after the daemon cleans it.
	MaxStderrText = 300
	// MaxListKeys is the largest number of keys that list gives.
	MaxListKeys = 10000
	// MaxDescription is the largest length of a key description, after
	// the daemon cleans it.
	MaxDescription = 256
	// MaxHelperVersion is the largest length of the helper_version text
	// of the verb version.
	MaxHelperVersion = 64
)

// ValidName tells if s is a valid helper name: 1 to 32 lower case letters,
// digits and "-", and the first character is a letter or a digit.
func ValidName(s string) bool {
	if len(s) == 0 || len(s) > MaxNameLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case c == '-' && i > 0:
		default:
			return false
		}
	}
	return true
}

// ValidKey tells if s is a valid key: 1 to MaxKeyLen bytes of UTF-8 with
// printable characters only. A space is printable.
func ValidKey(s string) bool {
	if len(s) == 0 || len(s) > MaxKeyLen || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// Value is a value that the verb get gives.
type Value struct {
	// Data is the value: 1 to MaxValueSize bytes.
	Data []byte
	// ExpiresAt is the time after which the value is not valid. It is zero
	// when the helper gives no time.
	ExpiresAt time.Time
}

// Key is a key that the verb list gives.
type Key struct {
	// Key is a valid key (ValidKey).
	Key string `json:"key"`
	// Description is a clean text of at most MaxDescription bytes, or "".
	Description string `json:"description,omitempty"`
}

// VersionInfo is the output of the verb version.
type VersionInfo struct {
	// Protocol is the protocol version of the helper: ProtocolVersion.
	Protocol int
	// Name is the name that the helper gives itself (ValidName). It can
	// be different from the name in the file name of the program.
	Name string
	// HelperVersion is the version of the helper program, or "".
	HelperVersion string
}

// The error classes. Each Error wraps one of them, so use errors.Is to
// find the class. The texts never hold data of a helper.
var (
	// ErrNotFound: the helper has no value for the key (exit code 2).
	ErrNotFound = errors.New("the helper has no value for the key")
	// ErrNeedsLogin: the helper needs a login or is locked (exit code 3).
	ErrNeedsLogin = errors.New("the helper needs a login or is locked")
	// ErrBadRequest: the helper does not accept the request (exit code
	// 4), for example a verb that it does not support.
	ErrBadRequest = errors.New("the helper does not accept the request")
	// ErrFailed: the helper failed, for example with another exit code.
	ErrFailed = errors.New("the helper failed")
	// ErrTimeout: the helper did not answer in time.
	ErrTimeout = errors.New("the helper did not answer in time")
	// ErrBadOutput: the output of the helper is not valid.
	ErrBadOutput = errors.New("the output of the helper is not valid")
	// ErrNoHelper: no folder has the helper program.
	ErrNoHelper = errors.New("the helper program is not installed")
	// ErrUnsafe: the helper program or its folder can be changed by
	// another user, so the daemon does not run it.
	ErrUnsafe = errors.New("the helper program is not safe to run")
	// ErrInvalid: the helper name or the key is not valid.
	ErrInvalid = errors.New("the helper name or the key is not valid")
)

// Error is the error of a helper call. Its text has the helper name, the
// class, an optional reason of the daemon and the exit code. It never has
// the key, the value, stdout or stderr, so it can go to a sandbox in a
// gateway answer.
type Error struct {
	// Helper is the helper name.
	Helper string
	// Verb is the verb of the call.
	Verb string
	// Code is the exit code of the helper, or -1 when the helper did not
	// exit normally or did not run.
	Code int
	// Err is the class: one of the Err variables of this package, or a
	// context error when the caller cancelled the call.
	Err error
	// Reason is a short text of the daemon for ErrBadOutput and
	// ErrInvalid, or "". It never has data of the helper.
	Reason string
	// Detail is more text for the daemon log, for example the path of an
	// unsafe program and the problem. It can have host paths. Never send
	// it to a sandbox.
	Detail string
	// Stderr is the cleaned start of stderr: the key and the value are
	// removed, control characters are replaced, and it has at most
	// MaxStderrText bytes. It is for the daemon log, and for the API client
	// that set the helper of a secret. Never send it to a sandbox.
	Stderr string
	// Hint tells the user what to do, or "". It can have host paths.
	Hint string
}

func (e *Error) Error() string {
	return fmt.Sprintf("credential helper %q: %s", e.Helper, e.ShortError())
}

// ShortError is the text of Error with no helper name.
func (e *Error) ShortError() string {
	var b strings.Builder
	b.WriteString(e.Err.Error())
	if e.Reason != "" {
		b.WriteString(": ")
		b.WriteString(e.Reason)
	}
	if e.Code > 0 {
		fmt.Fprintf(&b, " (exit code %d)", e.Code)
	}
	return b.String()
}

// Unwrap returns the class.
func (e *Error) Unwrap() error { return e.Err }

// ErrorHint returns the hint, for the API.
func (e *Error) ErrorHint() string { return e.Hint }

// hintFor returns the default hint of a class.
func hintFor(name string, class error, timeout time.Duration) string {
	switch {
	case errors.Is(class, ErrNotFound):
		return fmt.Sprintf("Check the key. To see the keys of the helper, run: sandpit secret helpers keys %s", name)
	case errors.Is(class, ErrNeedsLogin):
		return "Log in to the password manager or the secret manager of the helper, or unlock it. Then try again."
	case errors.Is(class, ErrBadRequest):
		return "Check the key format in the documentation of the helper."
	case errors.Is(class, ErrTimeout):
		return fmt.Sprintf("Make sure that the helper works. The limit is %s. To change it, set credential_helpers.timeout.", timeout)
	case errors.Is(class, ErrNoHelper):
		return fmt.Sprintf("Put the program %s in a folder of the setting credential_helpers.dirs.", ProgramName(name))
	case errors.Is(class, ErrBadOutput), errors.Is(class, ErrFailed):
		return "Run the helper by hand to find the problem. The daemon log has the start of its error output."
	}
	return ""
}

// encodeGetRequest returns the stdin of the verb get.
func encodeGetRequest(key string) []byte {
	b, _ := json.Marshal(struct {
		Version int    `json:"version"`
		Key     string `json:"key"`
	}{ProtocolVersion, key})
	return b
}

// encodeListRequest returns the stdin of the verb list.
func encodeListRequest() []byte {
	return []byte(fmt.Sprintf(`{"version":%d}`, ProtocolVersion))
}

// getOutput is the stdout of the verb get.
type getOutput struct {
	Version   int     `json:"version"`
	Value     *string `json:"value"`
	ExpiresAt string  `json:"expires_at"`
}

// listOutput is the stdout of the verb list.
type listOutput struct {
	Version int       `json:"version"`
	Keys    []listKey `json:"keys"`
}

type listKey struct {
	Key         string `json:"key"`
	Description string `json:"description"`
}

// versionOutput is the stdout of the verb version.
type versionOutput struct {
	Version       int    `json:"version"`
	Name          string `json:"name"`
	HelperVersion string `json:"helper_version"`
}

// badOutput returns an error of the class ErrBadOutput with a reason. The
// reason must not have data of the helper.
func badOutput(format string, args ...any) error {
	return &outputError{reason: fmt.Sprintf(format, args...)}
}

// outputError is a parse error. Its text never has data of the output.
type outputError struct{ reason string }

func (e *outputError) Error() string { return ErrBadOutput.Error() + ": " + e.reason }
func (e *outputError) Unwrap() error { return ErrBadOutput }

// decodeStrict reads one JSON object from data into v. data must be UTF-8
// and at most MaxOutput bytes. A field that the protocol does not have,
// and data after the object, are errors. The error never has a part of
// data.
func decodeStrict(data []byte, v any) error {
	if len(data) > MaxOutput {
		return badOutput("the output is larger than %d bytes", MaxOutput)
	}
	if !utf8.Valid(data) {
		return badOutput("the output is not valid UTF-8")
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return badOutput("the output is empty")
	}
	if trimmed[0] != '{' {
		return badOutput("the output is not a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return jsonError(err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return badOutput("the output has more data after the JSON object")
	}
	return nil
}

// jsonError returns a parse error with no part of the input in its text.
// A syntax error message can quote one input character, a type error can
// quote a number, and an unknown field error quotes the field name.
func jsonError(err error) error {
	var se *json.SyntaxError
	if errors.As(err, &se) {
		return badOutput("the output is not valid JSON (error at byte %d)", se.Offset)
	}
	var te *json.UnmarshalTypeError
	if errors.As(err, &te) {
		if te.Field != "" && validField(te.Field) {
			return badOutput("the field %q has a value of the wrong type", te.Field)
		}
		return badOutput("the output has a value of the wrong type")
	}
	if strings.HasPrefix(err.Error(), "json: unknown field") {
		return badOutput("the output has a field that protocol version %d does not have", ProtocolVersion)
	}
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return badOutput("the output ends before the end of the JSON object")
	}
	return badOutput("the output is not valid JSON")
}

// validField tells if a field path of a type error is one of the field
// names of the protocol, so that the error can name it.
func validField(f string) bool {
	switch f {
	case "version", "value", "expires_at", "keys", "keys.key", "keys.description", "name", "helper_version":
		return true
	}
	return false
}

// checkVersion checks the protocol version of an output.
func checkVersion(v int) error {
	if v != ProtocolVersion {
		return badOutput("the helper uses protocol version %d; Sandpit uses version %d", v, ProtocolVersion)
	}
	return nil
}

// ParseGetOutput reads the stdout of the verb get. The value must have 1
// to MaxValueSize bytes. expires_at, when it is there, must be an RFC 3339
// time. The error never has a part of data.
func ParseGetOutput(data []byte) (Value, error) {
	var out getOutput
	if err := decodeStrict(data, &out); err != nil {
		return Value{}, err
	}
	if err := checkVersion(out.Version); err != nil {
		return Value{}, err
	}
	if out.Value == nil {
		return Value{}, badOutput("the output has no value")
	}
	if len(*out.Value) == 0 {
		return Value{}, badOutput("the value is empty")
	}
	if len(*out.Value) > MaxValueSize {
		return Value{}, badOutput("the value is larger than %d bytes", MaxValueSize)
	}
	v := Value{Data: []byte(*out.Value)}
	if out.ExpiresAt != "" {
		t, err := time.Parse(time.RFC3339, out.ExpiresAt)
		if err != nil {
			return Value{}, badOutput("expires_at is not an RFC 3339 time")
		}
		v.ExpiresAt = t
	}
	return v, nil
}

// ParseListOutput reads the stdout of the verb list. It gives at most
// MaxListKeys keys, each valid (ValidKey), in the order of the helper and
// with no duplicates. It cleans each description. The error never has a
// part of data.
func ParseListOutput(data []byte) ([]Key, error) {
	var out listOutput
	if err := decodeStrict(data, &out); err != nil {
		return nil, err
	}
	if err := checkVersion(out.Version); err != nil {
		return nil, err
	}
	if len(out.Keys) > MaxListKeys {
		return nil, badOutput("the output has %d keys; the limit is %d", len(out.Keys), MaxListKeys)
	}
	keys := make([]Key, 0, len(out.Keys))
	seen := make(map[string]bool, len(out.Keys))
	for i, k := range out.Keys {
		if !ValidKey(k.Key) {
			return nil, badOutput("key %d is not valid: a key has 1 to %d printable characters", i+1, MaxKeyLen)
		}
		if seen[k.Key] {
			continue
		}
		seen[k.Key] = true
		keys = append(keys, Key{Key: k.Key, Description: cleanText(k.Description, MaxDescription)})
	}
	return keys, nil
}

// ParseVersionOutput reads the stdout of the verb version. The name must
// be valid (ValidName). helper_version, when it is there, must have at
// most MaxHelperVersion printable characters. The error never has a part
// of data.
func ParseVersionOutput(data []byte) (VersionInfo, error) {
	var out versionOutput
	if err := decodeStrict(data, &out); err != nil {
		return VersionInfo{}, err
	}
	if err := checkVersion(out.Version); err != nil {
		return VersionInfo{}, err
	}
	if !ValidName(out.Name) {
		return VersionInfo{}, badOutput("the name is not valid: a name has 1 to %d lower case letters, digits and '-'", MaxNameLen)
	}
	if len(out.HelperVersion) > MaxHelperVersion || out.HelperVersion != "" && !ValidKey(out.HelperVersion) {
		return VersionInfo{}, badOutput("helper_version must have at most %d printable characters", MaxHelperVersion)
	}
	return VersionInfo{Protocol: out.Version, Name: out.Name, HelperVersion: out.HelperVersion}, nil
}

// minRedact is the shortest key or value that cleanStderr removes from
// stderr. A shorter one would remove too much of the text, so cleanStderr
// then gives no text.
const minRedact = 4

// redacted replaces a key or a value in stderr.
const redacted = "[hidden]"

// hiddenStderr is the stderr text when cleanStderr cannot remove each
// secret safely.
const hiddenStderr = "(hidden: the text can have a secret)"

// cleanStderr returns the stderr text for the log. It reads at most
// MaxStderr bytes. It replaces control characters, removes each secret
// (the key and the value) and cuts the text to MaxStderrText bytes. It
// also removes the JSON forms of each secret (as on stdin), and the start
// of a secret that the MaxStderr limit cuts. When a secret is shorter than
// minRedact bytes, or the result still has a secret, it gives
// hiddenStderr. It gives "" for a text with no characters.
func cleanStderr(stderr []byte, secrets ...[]byte) string {
	cut := len(stderr) > MaxStderr
	if cut {
		stderr = stderr[:MaxStderr]
	}
	// cleanText gives at most one byte for each byte of the input, so
	// this limit does not cut the text.
	s := cleanText(string(stderr), len(stderr)+1)
	if s == "" {
		return ""
	}
	var forms []string
	for _, sec := range secrets {
		if len(sec) == 0 {
			continue
		}
		for _, f := range secretForms(sec) {
			if f == "" || slices.Contains(forms, f) {
				continue
			}
			if len(f) < minRedact {
				return hiddenStderr
			}
			forms = append(forms, f)
		}
	}
	for _, f := range forms {
		s = strings.ReplaceAll(s, f, redacted)
	}
	if cut {
		s = cutPartial(s, forms)
	}
	s = cleanText(s, MaxStderrText)
	// A secret can come back next to the redacted mark or at the cut.
	for _, f := range forms {
		if strings.Contains(s, f) {
			return hiddenStderr
		}
	}
	return s
}

// secretForms returns the forms of a secret that stderr can have: the
// secret, its clean text, and its JSON string forms with and without the
// HTML escapes (the stdin of the verb get has the escapes).
func secretForms(sec []byte) []string {
	raw := string(sec)
	forms := []string{raw, cleanText(raw, len(raw)+1)}
	for _, html := range []bool{true, false} {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(html)
		if enc.Encode(raw) != nil {
			continue
		}
		// Remove the quotes and the new line of Encode.
		if j := strings.TrimSuffix(b.String(), "\n"); len(j) >= 2 {
			forms = append(forms, j[1:len(j)-1])
		}
	}
	return forms
}

// cutPartial removes the start of a secret at the end of s, where the
// MaxStderr limit cut the secret. It replaces the longest end of s that
// is also the start of a form with the redacted mark. This can remove a
// few characters that are not a secret.
func cutPartial(s string, forms []string) string {
	for _, f := range forms {
		for i := max(0, len(s)-len(f)+1); i < len(s); i++ {
			if s[i] == f[0] && strings.HasPrefix(f, s[i:]) {
				s = s[:i] + redacted
				break
			}
		}
	}
	return s
}

// cleanText replaces control characters, line and paragraph separators,
// bidirectional controls and bytes that are not UTF-8 with spaces, and
// cuts the text to max bytes with "..." at the end.
func cleanText(s string, max int) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError && size <= 1 || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' ||
			unicode.Is(unicode.Bidi_Control, r) {
			r = ' '
		}
		if b.Len()+utf8.RuneLen(r) > max {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}
