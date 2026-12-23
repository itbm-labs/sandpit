// Package builtin has the credential helpers that come with Sandpit. Each
// helper is a program sandpit-credential-<name> (cmd/sandpit-credential-*)
// that speaks the helper protocol of package credhelper. It gets a value
// from the command-line tool of a password manager or a secret manager:
//
//   - 1password runs "op read". The key is a secret reference,
//     op://VAULT/ITEM/[SECTION/]FIELD, with an optional query such as
//     ?attribute=otp. The helper cannot list keys (exit code 4).
//   - vault runs "vault kv get" of the KV secrets engine. The key is
//     PATH#FIELD, for example secret/app/db#password.
//   - aws runs "aws secretsmanager get-secret-value". The key is the name
//     or the ARN of the secret, with an optional #FIELD for a secret that
//     is a JSON object.
//   - gcp runs "gcloud secrets versions access". The key is
//     projects/PROJECT/[locations/LOCATION/]secrets/SECRET[/versions/VERSION].
//     The default version is latest.
//   - azure runs "az keyvault secret show". The key is
//     VAULT/NAME[/VERSION], with the name of the key vault.
//
// A helper runs the tool with a fixed argv and no shell, and reads the
// JSON output of the tool (op read gives the plain value). On Windows, az
// and gcloud are batch files, which cmd.exe runs: the helper then refuses
// an argument with a character that cmd.exe reads (see checkBatchArgs).
// Sandpit does not include the tools. A helper finds its tool in PATH,
// then in a few usual install folders (see Helper.Tool). The tool runs
// with the environment of the helper, which the daemon limits (see
// package credhelper), plus some variables that stop questions and
// colours. The tool reads its own configuration and login state from
// HOME, for example ~/.aws or ~/.config/gcloud. Other variables, for example
// VAULT_ADDR or AWS_PROFILE, reach the tool only when the setting
// credential_helpers.pass_env names them.
//
// The tools take the parts of the key as arguments, because they have no
// other input for them. So, while a tool runs, the process list of the
// host shows the key, but never the value.
//
// A helper writes no value to stderr. Its error text has a short summary
// of the error output of the tool, without the parts of the key (a part
// shorter than 3 characters goes only where it is a full word).
package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/version"
)

// The protocol of package credhelper. The package does not import
// credhelper, so that the helper programs stay small; a test checks that
// the values agree.
const (
	// protocolVersion is credhelper.ProtocolVersion.
	protocolVersion = 1
	// programPrefix is credhelper.ProgramPrefix.
	programPrefix = "sandpit-credential-"

	verbGet     = "get"
	verbList    = "list"
	verbVersion = "version"

	// The exit codes: credhelper.ExitOK, ExitNotFound, ExitNeedsLogin and
	// ExitBadRequest. exitFailed is any other code.
	exitOK         = 0
	exitFailed     = 1
	exitNotFound   = 2
	exitNeedsLogin = 3
	exitBadRequest = 4

	// maxKeyLen is credhelper.MaxKeyLen.
	maxKeyLen = 4096
	// maxValueSize is credhelper.MaxValueSize.
	maxValueSize = 64 << 10
	// maxOutput is credhelper.MaxOutput.
	maxOutput = 1 << 20
	// maxListKeys is credhelper.MaxListKeys.
	maxListKeys = 10000
	// maxDescription is credhelper.MaxDescription.
	maxDescription = 256
	// maxHelperVersion is credhelper.MaxHelperVersion.
	maxHelperVersion = 64

	// maxRequest is the largest request on stdin. A key of maxKeyLen
	// bytes in JSON with escapes fits.
	maxRequest = 64 << 10
)

// Helper is a built-in credential helper.
type Helper struct {
	// Name is the helper name: the program is sandpit-credential-<Name>.
	Name string
	// Tool is the file name of the command-line tool, with no folder and
	// no ".exe". The helper looks for it in the folders of PATH, then in
	// the folders of toolDirs.
	Tool string
	// toolName is the name of the tool for messages, for example
	// "the AWS CLI".
	toolName string
	// env are more variables for the tool, as KEY=VALUE. They replace
	// the variables of the same name.
	env []string
	// get returns the value of a key. It returns a *failure on error.
	get func(ctx context.Context, t *tool, key string) ([]byte, error)
	// list returns the keys. It is nil when the helper cannot list keys:
	// then listHint tells the user how to find a key.
	list     func(ctx context.Context, t *tool) ([]Key, error)
	listHint string
}

// Key is a key that the verb list gives.
type Key struct {
	Key         string `json:"key"`
	Description string `json:"description,omitempty"`
}

// The built-in helpers.
var (
	OnePassword = &Helper{
		Name: "1password", Tool: "op", toolName: "the 1Password CLI (op)",
		get: opGet, listHint: opListHint,
	}
	Vault = &Helper{
		Name: "vault", Tool: "vault", toolName: "the Vault CLI (vault)",
		get: vaultGet, list: vaultList,
	}
	AWS = &Helper{
		Name: "aws", Tool: "aws", toolName: "the AWS CLI (aws)",
		env: []string{"AWS_PAGER=", "AWS_CLI_AUTO_PROMPT=off"},
		get: awsGet, list: awsList,
	}
	GCP = &Helper{
		Name: "gcp", Tool: "gcloud", toolName: "the Google Cloud CLI (gcloud)",
		env: []string{"CLOUDSDK_CORE_DISABLE_PROMPTS=1", "CLOUDSDK_COMPONENT_MANAGER_DISABLE_UPDATE_CHECK=1"},
		get: gcpGet, list: gcpList,
	}
	Azure = &Helper{
		Name: "azure", Tool: "az", toolName: "the Azure CLI (az)",
		env: []string{"AZURE_CORE_ONLY_SHOW_ERRORS=1", "AZURE_CORE_NO_COLOR=1"},
		get: azureGet, list: azureList,
	}
)

// All returns the built-in helpers, sorted by name.
func All() []*Helper { return []*Helper{OnePassword, AWS, Azure, GCP, Vault} }

// Program returns the file name of the helper program, with no ".exe".
func (h *Helper) Program() string { return programPrefix + h.Name }

// Main runs the helper h as the program: with the arguments, the standard
// streams and the environment of the process. It returns the exit code.
func Main(h *Helper) int {
	return Run(context.Background(), h, os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.Environ())
}

// Run runs the helper h with the arguments args (with no program name).
// It reads the request from stdin, writes the answer to stdout and the
// error text to stderr. env is the environment of the helper as
// KEY=VALUE: the tool gets it, and the helper finds the tool in its PATH.
// Run returns the exit code of the protocol.
func Run(ctx context.Context, h *Helper, args []string, stdin io.Reader, stdout, stderr io.Writer, env []string) int {
	if len(args) != 1 {
		return h.report(stderr, badRequest("use: %s get|list|version (the request is JSON on stdin)", h.Program()))
	}
	switch args[0] {
	case verbVersion:
		return h.writeAnswer(stdout, stderr, versionAnswer(h))
	case verbGet:
		key, err := readGetRequest(stdin)
		if err != nil {
			return h.report(stderr, err)
		}
		t, err := newTool(h, env)
		if err != nil {
			return h.report(stderr, err)
		}
		v, err := h.get(ctx, t, key)
		if err != nil {
			return h.report(stderr, err)
		}
		defer clear(v)
		data, err := valueAnswer(v)
		if err != nil {
			return h.report(stderr, err)
		}
		defer clear(data)
		return h.writeAnswer(stdout, stderr, data)
	case verbList:
		if err := readListRequest(stdin); err != nil {
			return h.report(stderr, err)
		}
		if h.list == nil {
			return h.report(stderr, badRequest("this helper cannot list keys. %s", h.listHint))
		}
		t, err := newTool(h, env)
		if err != nil {
			return h.report(stderr, err)
		}
		keys, err := h.list(ctx, t)
		if err != nil {
			return h.report(stderr, err)
		}
		return h.writeAnswer(stdout, stderr, listAnswer(keys))
	}
	return h.report(stderr, badRequest("unknown verb: use get, list or version"))
}

// writeAnswer writes the answer data and a new line to stdout.
func (h *Helper) writeAnswer(stdout, stderr io.Writer, data []byte) int {
	if _, err := stdout.Write(append(data, '\n')); err != nil {
		return h.report(stderr, failed("cannot write the answer: %v", err))
	}
	return exitOK
}

// report writes the text of err to stderr and returns its exit code.
func (h *Helper) report(stderr io.Writer, err error) int {
	code := exitFailed
	var f *failure
	if errors.As(err, &f) {
		code = f.code
	}
	fmt.Fprintf(stderr, "%s: %s\n", h.Program(), cleanText(err.Error(), 1000))
	return code
}

// failure is an error of a helper with its exit code. Its text never has
// the value.
type failure struct {
	code int
	msg  string
}

func (f *failure) Error() string { return f.msg }

func newFailure(code int, format string, args ...any) error {
	return &failure{code: code, msg: fmt.Sprintf(format, args...)}
}

// notFound: the secret manager has no value for the key (exit code 2).
func notFound(format string, args ...any) error {
	return newFailure(exitNotFound, format, args...)
}

// needsLogin: the user must log in to the tool, or unlock it (exit code 3).
func needsLogin(format string, args ...any) error {
	return newFailure(exitNeedsLogin, format, args...)
}

// badRequest: the request or the key is not valid (exit code 4).
func badRequest(format string, args ...any) error {
	return newFailure(exitBadRequest, format, args...)
}

// failed: another error (exit code 1).
func failed(format string, args ...any) error {
	return newFailure(exitFailed, format, args...)
}

// versionAnswer returns the answer of the verb version.
func versionAnswer(h *Helper) []byte {
	out := struct {
		Version       int    `json:"version"`
		Name          string `json:"name"`
		HelperVersion string `json:"helper_version,omitempty"`
	}{Version: protocolVersion, Name: h.Name}
	if v := version.Version; len(v) <= maxHelperVersion && validKey(v) {
		out.HelperVersion = v
	}
	b, _ := json.Marshal(out)
	return b
}

// valueAnswer returns the answer of the verb get. The value must be UTF-8
// text of 1 to maxValueSize bytes, because the protocol has the value as
// a JSON string.
func valueAnswer(v []byte) ([]byte, error) {
	switch {
	case len(v) == 0:
		return nil, notFound("the secret is empty")
	case len(v) > maxValueSize:
		return nil, failed("the secret is larger than %d bytes, the limit of Sandpit", maxValueSize)
	case !utf8.Valid(v):
		return nil, failed("the secret is binary data, not UTF-8 text; Sandpit can use only text")
	}
	var b bytes.Buffer
	b.Grow(len(v) + 32)
	b.WriteString(`{"version":1,"value":`)
	enc := json.NewEncoder(&b)
	if err := enc.Encode(string(v)); err != nil {
		return nil, failed("cannot encode the value")
	}
	// Remove the new line of Encode.
	out := bytes.TrimSuffix(b.Bytes(), []byte("\n"))
	return append(out, '}'), nil
}

// listAnswer returns the answer of the verb list. It keeps the valid keys
// with no duplicates, at most maxListKeys of them, and cuts the
// descriptions. It stops before the answer is larger than maxOutput.
func listAnswer(keys []Key) []byte {
	type answer struct {
		Version int   `json:"version"`
		Keys    []Key `json:"keys"`
	}
	out := answer{Version: protocolVersion, Keys: make([]Key, 0, min(len(keys), maxListKeys))}
	seen := make(map[string]bool, len(keys))
	// size is an upper limit of the length of the JSON answer: a
	// character of a key or a description takes at most 6 bytes in JSON.
	size := 64
	for _, k := range keys {
		if len(out.Keys) == maxListKeys {
			break
		}
		if !validKey(k.Key) || seen[k.Key] {
			continue
		}
		// cleanText can add "..." after max bytes.
		d := cleanText(k.Description, maxDescription-len("..."))
		n := 6*(len(k.Key)+len(d)) + 40
		if size+n > maxOutput {
			break
		}
		size += n
		seen[k.Key] = true
		out.Keys = append(out.Keys, Key{Key: k.Key, Description: d})
	}
	b, _ := json.Marshal(out)
	return b
}

// request is the JSON request on stdin. A field that this version does
// not know is ignored.
type request struct {
	Version *int    `json:"version"`
	Key     *string `json:"key"`
}

// readRequest reads the request on stdin.
func readRequest(stdin io.Reader) (request, error) {
	data, err := io.ReadAll(io.LimitReader(stdin, maxRequest+1))
	if err != nil {
		return request{}, failed("cannot read the request: %v", err)
	}
	defer clear(data)
	return parseRequest(data)
}

// parseRequest parses a request. The error never has a part of data.
func parseRequest(data []byte) (request, error) {
	if len(data) > maxRequest {
		return request{}, badRequest("the request is larger than %d bytes", maxRequest)
	}
	var r request
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&r); err != nil {
		return request{}, badRequest("the request is not a JSON object of the helper protocol")
	}
	if _, err := dec.Token(); err != io.EOF {
		return request{}, badRequest("the request has more data after the JSON object")
	}
	if r.Version == nil {
		return request{}, badRequest("the request has no protocol version")
	}
	if *r.Version != protocolVersion {
		return request{}, badRequest("the request uses protocol version %d; this helper uses version %d", *r.Version, protocolVersion)
	}
	return r, nil
}

// readGetRequest reads the request of the verb get and returns its key.
func readGetRequest(stdin io.Reader) (string, error) {
	r, err := readRequest(stdin)
	if err != nil {
		return "", err
	}
	if r.Key == nil {
		return "", badRequest("the request has no key")
	}
	if !validKey(*r.Key) {
		return "", badRequest("the key is not valid: a key has 1 to %d printable characters", maxKeyLen)
	}
	return *r.Key, nil
}

// readListRequest reads the request of the verb list. An empty stdin is
// also a request, so that a person can run the verb by hand.
func readListRequest(stdin io.Reader) error {
	data, err := io.ReadAll(io.LimitReader(stdin, maxRequest+1))
	if err != nil {
		return failed("cannot read the request: %v", err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	_, err = parseRequest(data)
	return err
}

// validKey is credhelper.ValidKey: 1 to maxKeyLen bytes of UTF-8 with
// printable characters only.
func validKey(s string) bool {
	if len(s) == 0 || len(s) > maxKeyLen || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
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
