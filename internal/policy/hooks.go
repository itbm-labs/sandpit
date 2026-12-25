package policy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/realpath"
)

// Limits of decision hooks.
const (
	defaultHookTimeout = 2 * time.Second
	maxHookOutput      = 64 << 10
	maxHookReason      = 200
	// hookLogEvery is the shortest time between two log lines about the
	// failures of one hook. The guest starts the connections, so it must
	// not be able to fill the log.
	hookLogEvery = time.Minute
)

// PhaseDNS is a decision for a DNS query of the sandbox (see
// Engine.DecideDNS). Only decision hooks see it. The request has the
// host name, port 0 and no address.
const PhaseDNS Phase = PhaseHTTP + 1

// The values of HookInput.Phase.
const (
	HookPhaseConnection = "connection"
	HookPhaseHTTP       = "http"
	HookPhaseDNS        = "dns"
)

// HookInput is the JSON that a decision hook receives. Phase is
// "connection", "http" or "dns". At the "dns" phase the sandbox asks for
// the address of Host, Port is 0, and IP, Method and Path are empty. The
// engine asks a hook at the "dns" phase only for a name that no rule lets
// resolve. A hook that allows the name at this phase still decides each
// connection to it.
type HookInput struct {
	Sandbox string `json:"sandbox"`
	Phase   string `json:"phase"`
	Host    string `json:"host"`
	IP      string `json:"ip,omitempty"`
	Port    uint16 `json:"port"`
	Method  string `json:"method,omitempty"`
	Path    string `json:"path,omitempty"`
}

// DNSDecision is the answer of the DNS filter for a name (see
// Engine.DecideDNS).
type DNSDecision struct {
	// Allowed tells if the gateway may resolve the name.
	Allowed bool
	// RuleID is the rule of the decision when a decision hook decided:
	// RuleOrgHookPrefix or RuleHookPrefix and the name of the hook. It is
	// RuleOrgNotAllowed when the hooks of the organisation abstain in the
	// closed mode. Else it is "", and the caller finds the rule.
	RuleID string
	// Reason tells why a decision hook decided. It is "" when no hook
	// decided.
	Reason string
}

// DecideDNS tells if the gateway may resolve name for the sandbox. When
// the rules let the name resolve or refuse it (see DNSAllowed), DecideDNS
// gives the same answer and asks no hook. When no rule lets the name
// resolve, DecideDNS asks the decision hooks with PhaseDNS, port 0 and no
// address. The hooks of the organisation come first, when no organisation
// allow rule can match the name. In the closed mode of the organisation
// policy, the name is refused when they abstain. Then the decision hooks
// of the settings come. The first hook that allows or denies decides. So
// with approvals off, a name that only a decision hook allows resolves,
// and the hook then decides each connection to it.
func (e *Engine) DecideDNS(ctx context.Context, sandbox, name string) DNSDecision {
	return e.impl.decideDNS(ctx, sandbox, name)
}

// hookPhase is the value of HookInput.Phase for a phase.
func hookPhase(p Phase) string {
	switch p {
	case PhaseHTTP:
		return HookPhaseHTTP
	case PhaseDNS:
		return HookPhaseDNS
	default:
		return HookPhaseConnection
	}
}

// reasonHook is a hook that also gives the reason of its decision. The
// hooks of NewExecHook and NewHTTPHook implement it.
type reasonHook interface {
	decideReason(ctx context.Context, req Request) (Action, string, error)
}

// hookRequest is the request that a hook receives: the normalised host and
// address, and the path with no query string, because a query string can
// hold secrets.
func hookRequest(req Request, t *target) Request {
	out := Request{
		Sandbox: req.Sandbox,
		Host:    t.name,
		Port:    t.port,
		Phase:   req.Phase,
	}
	if len(t.ips) > 0 {
		out.IP = t.ips[len(t.ips)-1]
	}
	if req.Phase == PhaseHTTP {
		out.Method = req.Method
		out.Path = stripQuery(req.Path)
	}
	return out
}

// runHook calls a hook. An error, a panic or a result other than Allow or
// Deny means abstain.
func runHook(ctx context.Context, h DecisionHook, req Request) (a Action, reason string) {
	defer func() {
		if recover() != nil {
			a, reason = "", ""
		}
	}()
	var err error
	if rh, ok := h.(reasonHook); ok {
		a, reason, err = rh.decideReason(ctx, req)
	} else {
		a, err = h.Decide(ctx, req)
	}
	if err != nil || a != Allow && a != Deny {
		return "", ""
	}
	return a, safeText(reason, maxHookReason)
}

// logHook is a hook that writes its failures to the log of the daemon.
type logHook struct {
	DecisionHook
	log *slog.Logger
	now func() time.Time

	mu     sync.Mutex
	last   time.Time
	failed int
}

func newLogHook(h DecisionHook, log *slog.Logger) *logHook {
	return &logHook{DecisionHook: h, log: log, now: time.Now}
}

func (h *logHook) Decide(ctx context.Context, req Request) (Action, error) {
	a, _, err := h.decideReason(ctx, req)
	return a, err
}

func (h *logHook) decideReason(ctx context.Context, req Request) (a Action, reason string, err error) {
	if rh, ok := h.DecisionHook.(reasonHook); ok {
		a, reason, err = rh.decideReason(ctx, req)
	} else {
		a, err = h.DecisionHook.Decide(ctx, req)
	}
	// A connection that the guest closed is not a failure of the hook.
	if err != nil && ctx.Err() == nil {
		h.report(err)
	}
	return a, reason, err
}

// report writes one log line for the failures since the last line.
func (h *logHook) report(err error) {
	h.mu.Lock()
	h.failed++
	n, now := h.failed, h.now()
	if !h.last.IsZero() && now.Sub(h.last) < hookLogEvery {
		h.mu.Unlock()
		return
	}
	h.last, h.failed = now, 0
	h.mu.Unlock()
	hint := "Run the program by hand with the JSON of a decision on its standard input, or examine the endpoint. A hook must answer in its timeout."
	if errors.Is(err, errUnsafeHook) {
		hint = HookFileHint
	}
	h.log.Warn("decision hook failed, so it did not decide", "hook", h.Name(), "error", safeText(err.Error(), 500), "failures", n, "hint", hint)
}

func hookInput(req Request) HookInput {
	in := HookInput{
		Sandbox: req.Sandbox,
		Phase:   hookPhase(req.Phase),
		Host:    req.Host,
		Port:    req.Port,
		Method:  req.Method,
		Path:    stripQuery(req.Path),
	}
	if req.IP.IsValid() {
		in.IP = req.IP.String()
	}
	return in
}

// parseHookOutput reads the JSON output of a hook.
func parseHookOutput(data []byte) (Action, string, error) {
	var out HookOutput
	if err := json.Unmarshal(bytes.TrimSpace(data), &out); err != nil {
		return "", "", fmt.Errorf("bad hook output: %w", err)
	}
	switch out.Decision {
	case string(Allow), string(Deny):
		return Action(out.Decision), out.Reason, nil
	case "":
		return "", "", nil
	default:
		return "", "", fmt.Errorf("bad hook decision %q", out.Decision)
	}
}

// execHook runs an executable for each decision.
type execHook struct {
	path    string
	name    string
	timeout time.Duration
}

func newExecHook(path string, timeout time.Duration) DecisionHook {
	if timeout <= 0 {
		timeout = defaultHookTimeout
	}
	return &execHook{path: path, name: filepath.Base(path), timeout: timeout}
}

func (h *execHook) Name() string { return h.name }

func (h *execHook) Decide(ctx context.Context, req Request) (Action, error) {
	a, _, err := h.decideReason(ctx, req)
	return a, err
}

// decideReason runs the program of the hook. The program must pass
// CheckHookFile before each run, else the hook abstains.
func (h *execHook) decideReason(ctx context.Context, req Request) (Action, string, error) {
	real, err := CheckHookFile(h.path)
	if err != nil {
		return "", "", fmt.Errorf("decision hook %s: %w", h.name, err)
	}
	in, err := json.Marshal(hookInput(req))
	if err != nil {
		return "", "", err
	}
	ctx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, real)
	cmd.Args[0] = h.path
	cmd.Stdin = bytes.NewReader(in)
	out := &limitedBuffer{max: maxHookOutput}
	cmd.Stdout = out
	cmd.Stderr = io.Discard
	cmd.Env = HookEnv("SANDPIT_HOOK=decision")
	cmd.WaitDelay = 100 * time.Millisecond
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = fmt.Errorf("no decision in %s", h.timeout)
		}
		return "", "", fmt.Errorf("decision hook %s: %w", h.name, err)
	}
	return parseHookOutput(out.Bytes())
}

// hookEnvNames are the variables of the daemon environment that a hook
// program gets. A secret, a token or a proxy setting is never in this
// list. On Windows, the variables that programs need to start are also
// in the list (hookEnvWindows).
var hookEnvNames = []string{"PATH", "HOME", "USER", "LOGNAME", "LANG", "LC_ALL", "TZ", "TMPDIR"}

// hookEnvWindows are the more variables of a hook program on Windows.
var hookEnvWindows = []string{
	"SystemRoot", "SystemDrive", "windir", "ComSpec", "PATHEXT", "TEMP", "TMP",
	"USERPROFILE", "USERNAME", "APPDATA", "LOCALAPPDATA", "ProgramData", "ProgramFiles",
}

// HookEnv returns the environment of a hook program: the variables of the
// daemon environment in the allow-list (PATH, HOME, USER, LOGNAME, LANG,
// LC_ALL, TZ and TMPDIR, and on Windows also SystemRoot, SystemDrive,
// windir, ComSpec, PATHEXT, TEMP, TMP, USERPROFILE, USERNAME, APPDATA,
// LOCALAPPDATA, ProgramData and ProgramFiles), then vars ("KEY=value").
// No other variable of the daemon goes to a hook, so that a hook never
// gets a secret from the environment of the daemon. The decision hooks
// and the lifecycle hooks use it.
func HookEnv(vars ...string) []string {
	names := hookEnvNames
	if runtime.GOOS == "windows" {
		names = append(slices.Clone(names), hookEnvWindows...)
	}
	env := make([]string, 0, len(names)+len(vars))
	for _, k := range names {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return append(env, vars...)
}

// CheckHookFile checks the program of a hook before a run. The path must
// be absolute, and the program must be a regular, executable file. The
// file, the folder that has the path, and the folder of the file after
// the symbolic links must each belong to the daemon user or to root (on
// Windows: the daemon user, SYSTEM, Administrators or TrustedInstaller).
// The group and other users must not be able to write to them. It
// returns the path of the program with no symbolic links: run that path,
// so that a change of a link after the check has no effect. The error
// tells the problem. It can have host paths.
func CheckHookFile(path string) (string, error) {
	return checkHookFile(defaultHookOwner(), path)
}

// HookFileHint tells the user how to make a hook program pass
// CheckHookFile.
const HookFileHint = "Make the hook program and its folder belong to the user of the daemon or to root, and remove the write access of the group and of other users (for example with chmod go-w)."

// errUnsafeHook is the cause of each problem of CheckHookFile.
var errUnsafeHook = errors.New("the hook program is not safe to run")

func checkHookFile(o hookOwner, path string) (string, error) {
	unsafe := func(problem string) error { return fmt.Errorf("%w: %s", errUnsafeHook, problem) }
	if !filepath.IsAbs(path) {
		return "", unsafe(fmt.Sprintf("%q is not an absolute path", safeText(path, 200)))
	}
	path = filepath.Clean(path)
	dir := filepath.Dir(path)
	if problem := o.check(dir, true); problem != "" {
		return "", unsafe(problem)
	}
	real, err := realpath.Eval(path)
	if err != nil {
		return "", unsafe(fmt.Sprintf("cannot follow the links of %s: %v", path, hookPathErr(err)))
	}
	if !filepath.IsAbs(real) {
		if real, err = filepath.Abs(real); err != nil {
			return "", unsafe(fmt.Sprintf("cannot find the absolute path of %s: %v", path, hookPathErr(err)))
		}
	}
	if rd := filepath.Dir(real); rd != dir {
		if problem := o.check(rd, true); problem != "" {
			return "", unsafe(problem)
		}
	}
	if problem := o.check(real, false); problem != "" {
		return "", unsafe(problem)
	}
	return real, nil
}

// hookPathErr returns the cause of a path error, with no path, because
// the caller names the path.
func hookPathErr(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// limitedBuffer is a buffer that refuses more than max bytes.
type limitedBuffer struct {
	bytes.Buffer
	max int
}

var errHookOutputTooLarge = errors.New("the hook output is too large")

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > b.max {
		return 0, errHookOutputTooLarge
	}
	return b.Buffer.Write(p)
}

// httpHook posts each decision to an HTTP endpoint.
type httpHook struct {
	url     string
	name    string
	timeout time.Duration
	client  *http.Client
}

func newHTTPHook(rawURL string, timeout time.Duration) DecisionHook {
	if timeout <= 0 {
		timeout = defaultHookTimeout
	}
	name := "http"
	if u, err := url.Parse(rawURL); err == nil && u.Host != "" {
		// Only the host: the URL can have credentials or a token.
		name = u.Host
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	return &httpHook{
		url:     rawURL,
		name:    name,
		timeout: timeout,
		client: &http.Client{
			Transport: tr,
			Timeout:   timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (h *httpHook) Name() string { return h.name }

func (h *httpHook) Decide(ctx context.Context, req Request) (Action, error) {
	a, _, err := h.decideReason(ctx, req)
	return a, err
}

func (h *httpHook) decideReason(ctx context.Context, req Request) (Action, string, error) {
	in, err := json.Marshal(hookInput(req))
	if err != nil {
		return "", "", err
	}
	ctx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, h.url, bytes.NewReader(in))
	if err != nil {
		return "", "", fmt.Errorf("decision hook %s: %w", h.name, err)
	}
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("Accept", "application/json")
	hr.Header.Set("User-Agent", "sandpit-decision-hook")
	resp, err := h.client.Do(hr)
	if err != nil {
		// Only the cause: the URL can have credentials or a token.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		if errors.Is(err, context.DeadlineExceeded) {
			err = fmt.Errorf("no decision in %s", h.timeout)
		}
		return "", "", fmt.Errorf("decision hook %s: %w", h.name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("decision hook %s: HTTP status %d", h.name, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHookOutput+1))
	if err != nil {
		return "", "", fmt.Errorf("decision hook %s: %w", h.name, err)
	}
	if len(body) > maxHookOutput {
		return "", "", fmt.Errorf("decision hook %s: %w", h.name, errHookOutputTooLarge)
	}
	return parseHookOutput(body)
}
