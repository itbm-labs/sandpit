package credhelper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// MaxParallel is the largest number of helper processes that a Runner
// runs at the same time. More calls wait.
const MaxParallel = 8

// Options configure NewRunner.
type Options struct {
	// Config returns the configuration. The runner calls it for each
	// call, so that a change of the settings applies at once. Nil means
	// an empty Config, with no folder.
	Config func() Config
}

// Runner runs credential helpers. It is safe for concurrent use. It keeps
// no values: the cache is in secrets.HelperStore.
type Runner struct {
	config    func() Config
	owner     ownerRule
	lookupEnv func(string) (string, bool)
	sem       chan struct{}
}

// NewRunner returns a runner.
func NewRunner(o Options) *Runner {
	cfg := o.Config
	if cfg == nil {
		cfg = func() Config { return Config{} }
	}
	return &Runner{
		config:    cfg,
		owner:     defaultOwnerRule(),
		lookupEnv: os.LookupEnv,
		sem:       make(chan struct{}, MaxParallel),
	}
}

// Get runs the verb get of the helper name for key. The key goes on
// stdin. It returns an *Error on failure: for example ErrNotFound for exit
// code 2 and ErrNeedsLogin for exit code 3.
func (r *Runner) Get(ctx context.Context, name, key string) (Value, error) {
	c := r.config()
	if !ValidKey(key) {
		return Value{}, &Error{Helper: cleanText(name, MaxNameLen), Verb: VerbGet, Code: -1, Err: ErrInvalid,
			Reason: fmt.Sprintf("a key has 1 to %d printable characters", MaxKeyLen)}
	}
	if name == ExecName {
		return r.execGet(ctx, c, key)
	}
	path, err := r.find(c, name)
	if err != nil {
		return Value{}, withVerb(err, VerbGet)
	}
	res, err := r.run(ctx, c, name, path, VerbGet, encodeGetRequest(key), c.timeout())
	if err != nil {
		return Value{}, err
	}
	defer res.wipe()
	if e := classify(name, VerbGet, res, c.timeout(), []byte(key)); e != nil {
		return Value{}, e
	}
	v, perr := ParseGetOutput(res.stdout)
	if perr != nil {
		// The output can have the value in a form that the parser does
		// not accept. Remove it from the stderr text too.
		return Value{}, parseError(name, VerbGet, res, perr, []byte(key), looseValue(res.stdout))
	}
	return v, nil
}

// List runs the verb list of the helper name. It returns an *Error on
// failure: for example ErrBadRequest when the helper cannot list its
// keys.
func (r *Runner) List(ctx context.Context, name string) ([]Key, error) {
	c := r.config()
	if name == ExecName {
		return execKeys(c), nil
	}
	path, err := r.find(c, name)
	if err != nil {
		return nil, withVerb(err, VerbList)
	}
	res, err := r.run(ctx, c, name, path, VerbList, encodeListRequest(), c.timeout())
	if err != nil {
		return nil, err
	}
	defer res.wipe()
	if e := classify(name, VerbList, res, c.timeout()); e != nil {
		return nil, e
	}
	keys, perr := ParseListOutput(res.stdout)
	if perr != nil {
		return nil, parseError(name, VerbList, res, perr)
	}
	return keys, nil
}

// Version runs the verb version of the helper name, with at most
// VersionTimeout. It returns an *Error on failure.
func (r *Runner) Version(ctx context.Context, name string) (VersionInfo, error) {
	c := r.config()
	path, err := r.find(c, name)
	if err != nil {
		return VersionInfo{}, withVerb(err, VerbVersion)
	}
	return r.version(ctx, c, name, path)
}

func (r *Runner) version(ctx context.Context, c Config, name, path string) (VersionInfo, error) {
	timeout := min(c.timeout(), VersionTimeout)
	res, err := r.run(ctx, c, name, path, VerbVersion, nil, timeout)
	if err != nil {
		return VersionInfo{}, err
	}
	defer res.wipe()
	if e := classify(name, VerbVersion, res, timeout); e != nil {
		return VersionInfo{}, e
	}
	v, perr := ParseVersionOutput(res.stdout)
	if perr != nil {
		return VersionInfo{}, parseError(name, VerbVersion, res, perr)
	}
	return v, nil
}

// Helpers returns the helper programs in the folders of the search,
// sorted by name. It runs the verb version of each safe program. A
// program that is not safe has a Problem and does not run. When two
// folders have the same helper, only the first one is in the list.
func (r *Runner) Helpers(ctx context.Context) []Helper {
	c := r.config()
	list := helperFiles(c)
	var wg sync.WaitGroup
	for i := range list {
		h := &list[i]
		real, problem, reason := r.checkProgram(filepath.Dir(h.Path), h.Path)
		if problem != "" {
			h.Problem, h.Reason = problem, reason
			continue
		}
		h.Path = real
		wg.Go(func() {
			v, err := r.version(ctx, c, h.Name, real)
			if err != nil {
				h.VersionError = err.Error()
				return
			}
			h.Protocol, h.Version = v.Protocol, v.HelperVersion
		})
	}
	wg.Wait()
	if len(c.Commands) > 0 {
		list = append(list, Helper{Name: ExecName, Path: execPath, Protocol: ProtocolVersion})
	}
	sortHelpers(list)
	return list
}

// withVerb sets the verb of an *Error.
func withVerb(err error, verb string) error {
	var e *Error
	if errors.As(err, &e) {
		e.Verb = verb
	}
	return err
}

// result is the result of a helper process that exited.
type result struct {
	stdout   []byte
	stderr   []byte
	code     int
	overflow bool
}

// wipe clears the output, which can have a secret value.
func (res *result) wipe() {
	clear(res.stdout)
	clear(res.stderr)
}

// run runs the helper program path with the verb and the stdin. It
// returns an *Error when the program did not run, did not exit in time
// or the caller cancelled the call. A nil stdin gives an empty stdin.
func (r *Runner) run(ctx context.Context, c Config, name, path, verb string, stdin []byte, timeout time.Duration) (*result, error) {
	// The argv has the path and the verb only. The key goes on stdin, so
	// that other users cannot see it in the process list.
	return r.runArgs(ctx, c, name, verb, []string{path, verb}, stdin, timeout)
}

// runArgs is run for the program argv[0] with the other items of argv as
// its arguments.
func (r *Runner) runArgs(ctx context.Context, c Config, name, verb string, argv []string, stdin []byte, timeout time.Duration) (*result, error) {
	path := argv[0]
	select {
	case r.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, &Error{Helper: name, Verb: verb, Code: -1, Err: ctx.Err()}
	}
	defer func() { <-r.sem }()

	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, path, argv[1:]...)
	cmd.Args = argv
	cmd.Dir = filepath.Dir(path)
	cmd.Env = r.env(c.PassEnv)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	out := &capWriter{max: MaxOutput, stop: true}
	errOut := &capWriter{max: MaxStderr}
	cmd.Stdout, cmd.Stderr = out, errOut
	cmd.WaitDelay = time.Second
	setProcess(cmd)

	err := cmd.Run()
	res := &result{stdout: out.buf, stderr: errOut.buf, overflow: out.over}
	var ee *exec.ExitError
	switch {
	case ctx.Err() != nil:
		res.wipe()
		return nil, &Error{Helper: name, Verb: verb, Code: -1, Err: ctx.Err()}
	case errors.Is(cctx.Err(), context.DeadlineExceeded):
		res.wipe()
		return nil, &Error{Helper: name, Verb: verb, Code: -1, Err: ErrTimeout, Hint: hintFor(name, ErrTimeout, timeout)}
	case err == nil, errors.Is(err, exec.ErrWaitDelay):
		// ErrWaitDelay: the helper exited with code 0, but a program
		// that it started kept its output open.
		res.code = 0
	case errors.As(err, &ee):
		res.code = ee.ExitCode()
	case out.over:
		// The copy of stdout stopped at the limit. The process exited
		// with code 0.
		res.code = 0
	default:
		res.wipe()
		return nil, &Error{Helper: name, Verb: verb, Code: -1, Err: ErrFailed,
			Detail: fmt.Sprintf("cannot run %s: %v", path, err), Hint: hintFor(name, ErrFailed, timeout)}
	}
	return res, nil
}

// classify returns the error of a result whose exit code is not 0 or
// whose output is too large, or nil. secrets are removed from the stderr
// text.
func classify(name, verb string, res *result, timeout time.Duration, secrets ...[]byte) *Error {
	var class error
	reason := ""
	switch {
	case res.overflow:
		class, reason = ErrBadOutput, fmt.Sprintf("the output is larger than %d bytes", MaxOutput)
	case res.code == ExitOK:
		return nil
	case res.code == ExitNotFound:
		class = ErrNotFound
	case res.code == ExitNeedsLogin:
		class = ErrNeedsLogin
	case res.code == ExitBadRequest:
		class = ErrBadRequest
	default:
		class = ErrFailed
	}
	return &Error{
		Helper: name,
		Verb:   verb,
		Code:   res.code,
		Err:    class,
		Reason: reason,
		Stderr: cleanStderr(res.stderr, secrets...),
		Hint:   hintFor(name, class, timeout),
	}
}

// parseError returns the error of an output that the parser refused.
func parseError(name, verb string, res *result, perr error, secrets ...[]byte) *Error {
	reason := ""
	var oe *outputError
	if errors.As(perr, &oe) {
		reason = oe.reason
	}
	return &Error{
		Helper: name,
		Verb:   verb,
		Code:   res.code,
		Err:    ErrBadOutput,
		Reason: reason,
		Stderr: cleanStderr(res.stderr, secrets...),
		Hint:   hintFor(name, ErrBadOutput, 0),
	}
}

// looseValue returns the value of a get output that the strict parser
// refused, or nil. It is only for the removal of the value from stderr.
func looseValue(stdout []byte) []byte {
	var v struct {
		Value string `json:"value"`
	}
	if json.Unmarshal(stdout, &v) != nil || v.Value == "" {
		return nil
	}
	return []byte(v.Value)
}

// baseEnv are the variables of the daemon that each helper gets.
var baseEnv = []string{"PATH", "HOME", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS"}

// windowsEnv are more variables that each helper gets on Windows: the
// folders of the user, which have the role of HOME there, and the system
// folder.
var windowsEnv = []string{"USERPROFILE", "APPDATA", "LOCALAPPDATA", "SystemRoot"}

// maxEnvName is the largest length of a variable name.
const maxEnvName = 256

// env returns the environment of a helper: EnvMarker=1, and the variables
// of baseEnv (windowsEnv on Windows) and of pass that the daemon has.
func (r *Runner) env(pass []string) []string {
	names := append([]string{}, baseEnv...)
	if runtime.GOOS == "windows" {
		names = append(names, windowsEnv...)
	}
	names = append(names, pass...)
	env := []string{EnvMarker + "=1"}
	seen := map[string]bool{envKey(EnvMarker): true}
	for _, n := range names {
		k := envKey(n)
		if !validEnvName(n) || seen[k] {
			continue
		}
		seen[k] = true
		if v, ok := r.lookupEnv(n); ok {
			env = append(env, n+"="+v)
		}
	}
	return env
}

// envKey returns the key of a variable name for the duplicate check. The
// names are not case sensitive on Windows.
func envKey(n string) string {
	if runtime.GOOS == "windows" {
		return strings.ToUpper(n)
	}
	return n
}

// validEnvName tells if n is a variable name of letters, digits and "_"
// that does not start with a digit.
func validEnvName(n string) bool {
	if n == "" || len(n) > maxEnvName {
		return false
	}
	for i := 0; i < len(n); i++ {
		c := n[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_':
		case c >= '0' && c <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}

// errOutputTooLarge stops the copy of stdout at the limit.
var errOutputTooLarge = errors.New("the output is too large")

// capWriter keeps at most max bytes. With stop, a write over the limit
// fails, so that the copy of the output stops and the helper gets an
// error for its next write. Without stop, it discards the rest.
type capWriter struct {
	buf  []byte
	max  int
	over bool
	stop bool
}

func (w *capWriter) Write(p []byte) (int, error) {
	room := w.max - len(w.buf)
	if len(p) <= room {
		w.buf = append(w.buf, p...)
		return len(p), nil
	}
	if room > 0 {
		w.buf = append(w.buf, p[:room]...)
	}
	w.over = true
	if w.stop {
		return max(room, 0), errOutputTooLarge
	}
	return len(p), nil
}
