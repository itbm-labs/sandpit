package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/itbm-labs/sandpit/internal/envfile"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// Exit codes. Each error of Sandpit itself has the code exitSandpit, so that
// the user of run and exec sees the difference between an error of Sandpit
// and an exit code of the agent or the command. exitFailed is only for a
// command that worked and has no good result (see stopError).
const (
	exitOK          = 0
	exitFailed      = 1
	exitSandpit     = 125
	exitInterrupted = 130
)

// unavailableError is a feature that this version of Sandpit does not
// have. It is a Sandpit error (exit 125).
type unavailableError struct {
	feature string
}

func (e *unavailableError) Error() string {
	return fmt.Sprintf("%s is not available in this version of Sandpit.", e.feature)
}

// unavailable returns the error for a feature that this version of
// Sandpit does not have. Use it for each such feature, so that the message
// is the same as the message of the daemon (API code not_implemented).
func unavailable(feature string) error { return &unavailableError{feature: feature} }

// usageError is a bad command line. It is a Sandpit error (exit 125), as in
// Docker, so that exit code 1 stays free for the command of exec.
type usageError struct {
	msg string
	cmd string
	// hint comes before the hint to run --help.
	hint string
}

func (e *usageError) Error() string { return e.msg }

// cmdError is a command that failed on the host (exit 125), with an optional
// hint.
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

// stopError is a command that stopped, and not because of an error of
// Sandpit. The code is exitFailed for the answer no to a question and for a
// check that found a problem, exitInterrupted for Ctrl-C, and exitWaitTimeout
// for the end of the time of sandpit wait.
type stopError struct {
	code int
	msg  string
	hint string
}

func (e *stopError) Error() string { return e.msg }

// errDeclined is the answer no to a question.
var errDeclined = &stopError{code: exitFailed, msg: "cancelled"}

// exitError carries the exit code of an agent or a command. The CLI prints
// nothing for it.
type exitError struct {
	code int
	// signal tells that a signal to the CLI ended the command. Then the
	// terminal can be gone.
	signal bool
}

func (e *exitError) Error() string { return fmt.Sprintf("exit code %d", e.code) }

// Exit codes of a command in the sandbox that does not start, as in a
// shell and in docker run.
const (
	exitCannotRun = 126
	exitNotFound  = 127
)

// startError is an API error for a command of exec that the guest cannot
// start. The CLI prints the error and returns exitNotFound or
// exitCannotRun.
type startError struct {
	code int
	err  error
}

func (e *startError) Error() string { return e.err.Error() }
func (e *startError) Unwrap() error { return e.err }

// hintError replaces the hint of err.
type hintError struct {
	err  error
	hint string
}

func (e *hintError) Error() string { return e.err.Error() }
func (e *hintError) Unwrap() error { return e.err }

// startErr returns a *startError when err tells that the guest cannot start
// the command of an exec. It returns other errors as they are.
func startErr(err error) error {
	if code := startFailureCode(err); code != 0 {
		return &startError{code: code, err: err}
	}
	return err
}

// startFailureCode returns exitNotFound when err tells that the guest did
// not find the command, exitCannotRun when the guest found it but cannot
// run it, and 0 for other errors.
//
// The API has no error code for these cases, so the CLI reads the message,
// as docker run does. The manager writes "sandbox NAME: " and the text of
// the guest agent. The guest agent (internal/guest/agent) writes
// `exec "CMD": ...` when it cannot find an executable file for CMD, and
// "start CMD: ..." when the start of the process fails.
func startFailureCode(err error) int {
	var ae *client.Error
	if !errors.As(err, &ae) {
		return 0
	}
	name, guest, ok := strings.Cut(ae.Message, ": ")
	if !ok || !strings.HasPrefix(name, "sandbox ") {
		return 0
	}
	notFound := strings.Contains(guest, "no such file or directory")
	switch {
	case strings.HasPrefix(guest, `exec "`):
		if notFound || strings.Contains(guest, "executable file not found in $PATH") {
			return exitNotFound
		}
		return exitCannotRun
	case strings.HasPrefix(guest, "start "):
		if notFound {
			return exitNotFound
		}
		return exitCannotRun
	}
	return 0
}

// report prints err and returns the exit code.
func (a *app) report(err error) int {
	if err == nil {
		return exitOK
	}
	code, _, _ := classify(err)
	if code == exitInterrupted && a.stopSignal != nil {
		if sig := a.stopSignal.Load(); sig != nil {
			code = signalExit(*sig)
		}
	}
	for _, e := range joinedErrors(err) {
		_, msg, hint := classify(e)
		hint = a.firstContact(e, hint)
		if msg == "" {
			continue
		}
		fmt.Fprintf(a.errOut, "Error: %s\n", clean(strings.TrimSuffix(msg, "\n")))
		if hint != "" {
			fmt.Fprintf(a.errOut, "Hint: %s\n", clean(hint))
		}
	}
	return code
}

// daemonLogCommand is the command that shows the last lines of the log of the
// daemon.
const daemonLogCommand = "sandpit daemon logs --tail 20"

// joinedErrors returns the errors of errors.Join, for example those of the
// entries of an environment file, so that each hint comes after its error.
// Any other error is one error.
func joinedErrors(err error) []error {
	j, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return []error{err}
	}
	// fmt.Errorf with more than one %w has the same method.
	list := j.Unwrap()
	if len(list) == 0 || errors.Join(list...).Error() != err.Error() {
		return []error{err}
	}
	return list
}

// classify maps an error to the exit code, the message and the hint.
func classify(err error) (code int, msg, hint string) {
	var (
		ex  *exitError
		he  *hintError
		st  *startError
		ua  *unavailableError
		ue  *usageError
		ce  *cmdError
		sp  *stopError
		sl  *envfile.SetupError
		se  *sandpitError
		ae  *client.Error
		un  *client.UnreachableError
		re  *client.RequestError
		ref *client.UnsafeEntryError
		ge  *client.GatewayError
	)
	switch {
	case errors.As(err, &ex):
		code := ex.code
		if code < 0 || code > 255 {
			code = exitFailed
		}
		return code, "", ""
	case errors.As(err, &he):
		code, msg, _ := classify(he.err)
		return code, strings.Replace(err.Error(), he.Error(), msg, 1), he.hint
	case errors.As(err, &st):
		_, msg, hint := classify(st.err)
		return st.code, msg, hint
	case errors.As(err, &ua):
		return exitSandpit, ua.Error(), ""
	case errors.As(err, &ue):
		hint := fmt.Sprintf("Run '%s --help'.", ue.cmd)
		if ue.hint != "" {
			hint = ue.hint + " " + hint
		}
		return exitSandpit, ue.msg, hint
	case errors.As(err, &un):
		var fd *client.ForeignDaemonError
		if errors.As(err, &fd) {
			return exitSandpit, err.Error(), "Another user made the runtime folder or the socket. Remove it, or set XDG_RUNTIME_DIR or SANDPIT_RUNTIME_DIR to a folder that only you can write to."
		}
		if hint, ok := remoteUnreachableHint(un); ok {
			return exitSandpit, err.Error(), hint
		}
		return exitSandpit, err.Error(), "Start the daemon with: sandpit daemon start. If it runs in another session, use the same XDG_RUNTIME_DIR (or SANDPIT_RUNTIME_DIR) here."
	case errors.As(err, &ge):
		return exitSandpit, err.Error(), gatewayHint(ge)
	case errors.As(err, &re) && re.Lost():
		if re.Host != "" {
			return exitSandpit, err.Error(), "The daemon on " + re.Host + " can have stopped. Look at its log on that computer: " + daemonLogCommand
		}
		return exitSandpit, err.Error(), "The daemon can have stopped. Look at its log: " + daemonLogCommand + ". To start it again, run: sandpit daemon start"
	case client.IsOldDaemon(err):
		errors.As(err, &ae)
		return exitSandpit, "the daemon does not support this command or one of its options, because it is older than this CLI: " + ae.Message, oldDaemonHint
	case errors.As(err, &ae):
		if ae.Code == client.CodeNotImplemented {
			return exitSandpit, ae.Message, ae.Hint
		}
		// client.Error.Error adds the hint. Print the hint on its own line.
		return exitSandpit, strings.Replace(err.Error(), ae.Error(), ae.Message, 1), accessHint(ae)
	case errors.As(err, &se):
		return exitSandpit, err.Error(), se.hint
	case errors.As(err, &ce):
		return exitSandpit, err.Error(), ce.hint
	case errors.As(err, &sp):
		return sp.code, err.Error(), sp.hint
	case errors.As(err, &sl):
		return exitFailed, strings.Replace(err.Error(), sl.Error(), sl.Message(), 1), ""
	case errors.As(err, &ref):
		hint := "The tar stream from the sandbox has an unsafe entry. Nothing was written out of the target folder."
		if ref.Kind == client.UnsafeLink {
			hint += " To copy the file that a link at SRC points to, use -L."
		}
		return exitSandpit, err.Error(), hint
	case errors.Is(err, context.Canceled):
		return exitInterrupted, "cancelled", ""
	}
	return exitSandpit, err.Error(), ""
}

// oldDaemonHint is the hint for a daemon that is older than this CLI. The
// new version of the daemon program starts only with a restart.
const oldDaemonHint = "On the computer of the daemon, update Sandpit if necessary. Then restart the daemon: " + restartCommand + ". The sandboxes keep running."

// apiMessage returns the message of an API error without the hint, else
// the error text.
func apiMessage(err error) string {
	var ae *client.Error
	if errors.As(err, &ae) {
		return ae.Message
	}
	return err.Error()
}

// gatewayHint returns the hint for an answer of the server in front of the
// daemon of an https:// or an http:// host.
func gatewayHint(ge *client.GatewayError) string {
	switch {
	case ge.SignIn():
		return "Give the headers that the server needs, for example those of a service token. Save the host with: sandpit host add NAME URL --header HEADER, or set " + client.EnvHeaders + ". If you gave them, check their values and the policy of that server."
	case ge.TimedOut():
		return "The daemon can still do the work. Look at the result before you run the command again, for example with sandpit ls."
	case ge.Status == http.StatusRequestEntityTooLarge:
		return "Copy less data at a time, or raise the limit of the server in front of the daemon."
	}
	return "Check the address, and that the server in front of the daemon sends all paths of this address to remote.http.listen of the daemon."
}

// remoteUnreachableHint returns the hint for a remote daemon that the client
// cannot reach. ok is false for a local daemon.
func remoteUnreachableHint(un *client.UnreachableError) (hint string, ok bool) {
	var se *client.SSHError
	var ge *client.GatewayError
	switch {
	case errors.As(un, &ge):
		return "The server in front of the daemon answers, but it does not reach the daemon. On the computer of the daemon, check that the daemon runs, and that the tunnel or the reverse proxy sends the requests to the address of remote.http.listen.", true
	case strings.HasPrefix(un.Socket, "https://"):
		return "Check the address, and that the tunnel or the reverse proxy in front of the daemon runs.", true
	case strings.HasPrefix(un.Socket, "http://"):
		return "Check that the daemon runs with this address in its setting remote.http.listen. The setting applies after a restart of the daemon. If the daemon is on another computer, check the SSH tunnel to it.", true
	case errors.As(un, &se):
		if h := se.Hint(); h != "" {
			return h, true
		}
		if strings.Contains(se.Stderr, noDaemonMessage) {
			return "Start the daemon on the server with: sandpit daemon start. Check that the setting remote.ssh is on there.", true
		}
		return "Check that you can log in with: ssh -o BatchMode=yes SERVER true, and that sandpit is in the PATH of a non-interactive SSH session on the server.", true
	case strings.Contains(un.Error(), "cannot start the ssh program"):
		return "Install OpenSSH, or set " + client.EnvSSHCommand + " to the path of the ssh program.", true
	case strings.HasPrefix(un.Socket, "ssh://"):
		return "Check the connection to the server with: ssh -o BatchMode=yes SERVER true", true
	case strings.HasPrefix(un.Socket, "tcp://"):
		return "Check the address and the port, and that the setting remote.tls.listen is on in the daemon. If the server has a new CA certificate, make a new client bundle there with: sandpit system tls client create NAME --scope SCOPE", true
	}
	return "", false
}

// accessHint returns the hint of an API error. When the daemon gives no
// hint, it gives one for a token that the daemon does not accept (401) and
// for a token with a scope that is too low (403).
func accessHint(ae *client.Error) string {
	if ae.Hint != "" {
		return ae.Hint
	}
	switch {
	case ae.Code == client.CodeUnauthenticated:
		return "Give a valid token: save the host with sandpit host add NAME URL, or set " + client.EnvToken + ". Make a token on the server with: sandpit token create NAME --scope SCOPE"
	case ae.Code == client.CodeForbidden && ae.Reason == client.ReasonInsufficientScope:
		return "Use a token with a higher scope. Make one on the server with: sandpit token create NAME --scope admin (or run), then save it with: sandpit host add NAME URL --token-stdin"
	}
	return ""
}
