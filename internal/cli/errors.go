package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/itbm/sandpit/pkg/client"
)

// Exit codes.
const (
	exitOK      = 0
	exitFailed  = 1
	exitSandpit = 125
)

// phaseError is a feature of a later phase of the roadmap.
type phaseError struct {
	feature string
	phase   int
}

func (e *phaseError) Error() string {
	return fmt.Sprintf("%s comes in phase %d of the Sandpit roadmap.", e.feature, e.phase)
}

// phase returns the error for a feature of a later phase. Use it for each
// such feature, so that the message is the same everywhere.
func phase(feature string, n int) error { return &phaseError{feature: feature, phase: n} }

// usageError is a bad command line. It is a Sandpit error (exit 125), as in
// Docker, so that exit code 1 stays free for the command of exec.
type usageError struct {
	msg string
	cmd string
}

func (e *usageError) Error() string { return e.msg }

// cmdError is a command that failed (exit 1), with an optional hint.
type cmdError struct {
	msg  string
	hint string
}

func (e *cmdError) Error() string { return e.msg }

// sandpitError is a Sandpit error that does not come from the API (exit
// 125), with an optional hint.
type sandpitError struct {
	msg  string
	hint string
}

func (e *sandpitError) Error() string { return e.msg }

// exitError carries the exit code of an agent or a command. The CLI prints
// nothing for it.
type exitError struct{ code int }

func (e *exitError) Error() string { return fmt.Sprintf("exit code %d", e.code) }

// report prints err and returns the exit code.
func (a *app) report(err error) int {
	if err == nil {
		return exitOK
	}
	code, msg, hint := classify(err)
	if msg != "" {
		fmt.Fprintf(a.errOut, "Error: %s\n", clean(strings.TrimSuffix(msg, "\n")))
		if hint != "" {
			fmt.Fprintf(a.errOut, "Hint: %s\n", clean(hint))
		}
	}
	return code
}

// classify maps an error to the exit code, the message and the hint.
func classify(err error) (code int, msg, hint string) {
	var (
		ex  *exitError
		ph  *phaseError
		ue  *usageError
		ce  *cmdError
		se  *sandpitError
		ae  *client.Error
		un  *client.UnreachableError
		ref *client.UnsafeEntryError
	)
	switch {
	case errors.As(err, &ex):
		code := ex.code
		if code < 0 || code > 255 {
			code = exitFailed
		}
		return code, "", ""
	case errors.As(err, &ph):
		return exitSandpit, ph.Error(), ""
	case errors.As(err, &ue):
		return exitSandpit, ue.msg, fmt.Sprintf("Run '%s --help'.", ue.cmd)
	case errors.As(err, &un):
		return exitSandpit, err.Error(), "Start the daemon with: sandpit daemon start"
	case errors.As(err, &ae):
		if ae.Code == client.CodeNotImplemented {
			return exitSandpit, ae.Message, ae.Hint
		}
		// client.Error.Error adds the hint. Print the hint on its own line.
		return exitSandpit, strings.Replace(err.Error(), ae.Error(), ae.Message, 1), ae.Hint
	case errors.As(err, &se):
		return exitSandpit, err.Error(), se.hint
	case errors.As(err, &ce):
		return exitFailed, err.Error(), ce.hint
	case errors.As(err, &ref):
		hint := "The tar stream from the sandbox has an unsafe entry. Nothing was written out of the target folder."
		if strings.Contains(ref.Reason, "link") {
			hint += " To copy the file that a link at SRC points to, use -L."
		}
		return exitFailed, err.Error(), hint
	case errors.Is(err, context.Canceled):
		return exitFailed, "cancelled", ""
	}
	return exitFailed, err.Error(), ""
}

// apiMessage returns the message of an API error without the hint, else
// the error text.
func apiMessage(err error) string {
	var ae *client.Error
	if errors.As(err, &ae) {
		return ae.Message
	}
	return err.Error()
}
