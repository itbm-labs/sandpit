package policy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// Limits of decision hooks.
const (
	defaultHookTimeout = 2 * time.Second
	maxHookOutput      = 64 << 10
	maxHookReason      = 200
)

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

func hookInput(req Request) HookInput {
	in := HookInput{
		Sandbox: req.Sandbox,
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

func (h *execHook) decideReason(ctx context.Context, req Request) (Action, string, error) {
	in, err := json.Marshal(hookInput(req))
	if err != nil {
		return "", "", err
	}
	ctx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, h.path)
	cmd.Stdin = bytes.NewReader(in)
	out := &limitedBuffer{max: maxHookOutput}
	cmd.Stdout = out
	cmd.Stderr = io.Discard
	cmd.Env = hookEnv()
	cmd.WaitDelay = 100 * time.Millisecond
	if err := cmd.Run(); err != nil {
		return "", "", fmt.Errorf("decision hook %s: %w", h.name, err)
	}
	return parseHookOutput(out.Bytes())
}

// hookEnv is the environment of an exec hook. It has only a few variables
// of the daemon, so that the hook never gets a secret from the environment.
func hookEnv() []string {
	env := []string{"SANDPIT_HOOK=decision"}
	for _, k := range []string{"PATH", "HOME", "USER", "LOGNAME", "LANG", "LC_ALL", "TZ", "TMPDIR"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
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
