// Package doctor runs the checks of "sandpit doctor" for the desktop app.
//
// The app runs the CLI as "sandpit --no-input --format json doctor", so the
// checks also work when the daemon does not run. The CLI ends with exit
// code 0 when all checks pass and with exit code 1 when a check fails. Run
// reads the JSON output in both cases.
//
// The output can hold text from the host and from the daemon, so Parse
// treats it as untrusted: it reads at most MaxOutput bytes and MaxChecks
// checks, replaces control characters, bidi controls and bad UTF-8 with
// spaces, and cuts long texts.
package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Limits of the package.
const (
	// MaxOutput is the largest output in bytes that Parse reads.
	MaxOutput = 1 << 20
	// MaxChecks is the most checks that Parse returns.
	MaxChecks = 256
	// MaxKeys is the most SSH keys of one check.
	MaxKeys = 64
	// Timeout is the longest time that Run waits for the CLI.
	Timeout = 30 * time.Second
)

// The states of a check.
const (
	StatusOK   = "ok"
	StatusWarn = "warn"
	StatusFail = "fail"
	StatusInfo = "info"
)

// Check is the result of one check.
type Check struct {
	// Name is the name of the check, for example "runsc" or "daemon".
	Name string `json:"name"`
	// Status is ok, warn, fail or info. Parse makes an unknown status
	// warn.
	Status string `json:"status"`
	// Message tells the result.
	Message string `json:"message"`
	// Hint tells what to do. It can be empty.
	Hint string `json:"hint,omitempty"`
	// Keys are the public keys of the SSH agent check.
	Keys []Key `json:"keys,omitempty"`
}

// Key is a public key of the SSH agent of the host.
type Key struct {
	Fingerprint string `json:"fingerprint"`
	Type        string `json:"type,omitempty"`
	Comment     string `json:"comment,omitempty"`
}

// Args are the arguments of the CLI for Run.
var Args = []string{"--no-input", "--format", "json", "doctor"}

// Result is the result of one run of the CLI.
type Result struct {
	// Stdout is the standard output.
	Stdout []byte
	// Stderr is the end of the standard error output.
	Stderr string
	// Code is the exit code.
	Code int
}

// RunFunc runs the CLI with args. It returns an error only when the CLI
// could not run, for example when it is missing.
type RunFunc func(ctx context.Context, args ...string) (Result, error)

// Run runs the doctor checks with the CLI. It waits at most Timeout.
func Run(ctx context.Context, run RunFunc) ([]Check, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	res, err := run(ctx, Args...)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("sandpit doctor did not end within %s", Timeout)
		}
		return nil, fmt.Errorf("run sandpit doctor: %w", err)
	}
	if res.Code != 0 && res.Code != 1 {
		msg := fmt.Sprintf("sandpit doctor ended with exit code %d", res.Code)
		if e := lastLine(res.Stderr); e != "" {
			msg += ": " + e
		}
		return nil, errors.New(msg)
	}
	return Parse(res.Stdout)
}

// Parse reads the JSON output of "sandpit --format json doctor".
func Parse(data []byte) ([]Check, error) {
	if len(data) > MaxOutput {
		return nil, fmt.Errorf("the output of sandpit doctor has more than %d bytes", MaxOutput)
	}
	var raw []struct {
		Name    string `json:"name"`
		Status  string `json:"status"`
		Message string `json:"message"`
		Hint    string `json:"hint"`
		Keys    []Key  `json:"keys"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, errors.New("the output of sandpit doctor is not a JSON list of checks")
	}
	if len(raw) > MaxChecks {
		raw = raw[:MaxChecks]
	}
	out := make([]Check, 0, len(raw))
	for _, r := range raw {
		c := Check{
			Name:    cleanText(r.Name, 128),
			Status:  status(r.Status),
			Message: cleanText(r.Message, 2048),
			Hint:    cleanText(r.Hint, 2048),
		}
		for i, k := range r.Keys {
			if i == MaxKeys {
				break
			}
			c.Keys = append(c.Keys, Key{
				Fingerprint: cleanText(k.Fingerprint, 256),
				Type:        cleanText(k.Type, 64),
				Comment:     cleanText(k.Comment, 256),
			})
		}
		out = append(out, c)
	}
	return out, nil
}

// status returns a known state, or warn for any other text.
func status(s string) string {
	switch s {
	case StatusOK, StatusWarn, StatusFail, StatusInfo:
		return s
	}
	return StatusWarn
}

// lastLine returns the last line of the text that is not empty, cleaned.
func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return cleanText(lines[len(lines)-1], 500)
}

// cleanText makes text from the CLI safe to show: it replaces control
// characters, bidi controls and bad UTF-8 with spaces. It cuts the text to
// at most max bytes and then adds "..." to show the cut.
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
