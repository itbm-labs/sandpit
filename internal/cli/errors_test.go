package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/envfile"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func TestClassifyUnsafeEntry(t *testing.T) {
	link := fmt.Errorf("copy x: %w", &client.UnsafeEntryError{Name: "os-release", Reason: "link target points out of the target folder", Kind: client.UnsafeLink})
	code, msg, hint := classify(link)
	if code != exitSandpit || !strings.Contains(msg, "os-release") || !strings.Contains(hint, "-L") {
		t.Errorf("link: %d %q %q", code, msg, hint)
	}
	dev := &client.UnsafeEntryError{Name: "null", Reason: "device file", Kind: client.UnsafeSpecial}
	if _, _, hint := classify(dev); strings.Contains(hint, "-L") {
		t.Errorf("device file hint %q", hint)
	}
}

// A daemon that ends during a request gives a hint about its log, and no
// internal address.
func TestClassifyLostConnection(t *testing.T) {
	lost := &url.Error{Op: "Delete", URL: "http://sandpitd/v1/tasks/x?force=true", Err: io.EOF}
	for host, want := range map[string]string{
		"":                "To start it again, run: sandpit daemon start",
		"ssh://me@server": "The daemon on ssh://me@server can have stopped.",
	} {
		code, msg, hint := classify(fmt.Errorf("remove: %w", &client.RequestError{Host: host, Err: lost}))
		if code != exitSandpit || strings.Contains(msg, "sandpitd/") || !strings.Contains(msg, "the connection closed") ||
			!strings.Contains(hint, want) || !strings.Contains(hint, "sandpit daemon logs --tail 20") {
			t.Errorf("host %q: %d %q %q", host, code, msg, hint)
		}
	}
	if _, msg, hint := classify(&client.RequestError{Err: errors.New("bad header")}); hint != "" || msg != "request to the Sandpit daemon failed: bad header" {
		t.Errorf("another error: %q %q", msg, hint)
	}
}

// Each error of Sandpit has one exit code, so that the user of run sees that
// it is not the exit code of the agent.
func TestClassifyExitCodes(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code int
		msg  string
	}{
		{"an error of the host", &cmdError{msg: "folder /x does not exist"}, exitSandpit, "folder /x does not exist"},
		{"an error with no type", errors.New("read /x: input/output error"), exitSandpit, "read /x: input/output error"},
		{"a bad command line", &usageError{msg: "unknown flag: --x", cmd: "sandpit run"}, exitSandpit, "unknown flag: --x"},
		{"the daemon", &client.Error{Status: 400, Code: client.CodeInvalid, Message: "no"}, exitSandpit, "no"},
		{"the answer no", errDeclined, exitFailed, "cancelled"},
		{"the answer no with a hint", &hintError{err: errDeclined, hint: "Use a project folder."}, exitFailed, "cancelled"},
		{"a check", &stopError{code: exitFailed, msg: "2 checks failed"}, exitFailed, "2 checks failed"},
		{"a setup line", fmt.Errorf("web: %w", &envfile.SetupError{Line: 2, Code: 3}), exitFailed, "web: setup line 2 exited with code 3"},
		{"Ctrl-C", fmt.Errorf("wait: %w", context.Canceled), exitInterrupted, "cancelled"},
		{"Ctrl-C in a login", errLoginCancelled, exitInterrupted, "the login was cancelled"},
		{"the agent", &exitError{code: 7}, 7, ""},
	} {
		if code, msg, _ := classify(tc.err); code != tc.code || !strings.HasPrefix(msg, tc.msg) || (msg == "") != (tc.msg == "") {
			t.Errorf("%s: %d %q", tc.name, code, msg)
		}
	}
}

// Each error of errors.Join has its own hint. An error of fmt.Errorf with more
// than one cause stays one error.
func TestReportJoined(t *testing.T) {
	h := newHarness(t)
	a := newApp(h.deps())
	one, two := &cmdError{msg: "one", hint: "First."}, &sandpitError{msg: "two", hint: "Second."}
	if code := a.report(errors.Join(one, errDeclined, two)); code != exitSandpit {
		t.Errorf("exit code %d", code)
	}
	if got, want := h.errs(), "Error: one\nHint: First.\nError: cancelled\nError: two\nHint: Second.\n"; got != want {
		t.Errorf("stderr %q, want %q", got, want)
	}
	if list := joinedErrors(fmt.Errorf("a: %w, %w", one, two)); len(list) != 1 {
		t.Errorf("%d errors", len(list))
	}
}

// The exit code of a command that a signal stopped is that of the signal.
func TestReportSignal(t *testing.T) {
	a := newApp(newHarness(t).deps())
	if code := a.report(context.Canceled); code != 130 {
		t.Errorf("no signal: %d", code)
	}
	a.stopSignal.Store(&sigTerm)
	if code := a.report(context.Canceled); code != 143 {
		t.Errorf("SIGTERM: %d", code)
	}
	if code := a.report(errDeclined); code != 1 {
		t.Errorf("the answer no after a signal: %d", code)
	}
}

func TestClassifyStartErrors(t *testing.T) {
	for _, tc := range []struct {
		msg  string
		code int
	}{
		{`sandbox box: exec "nope": executable file not found in $PATH`, exitNotFound},
		{`sandbox box: exec "/no/such": stat /no/such: no such file or directory`, exitNotFound},
		{`sandbox box: exec "/etc/hosts": permission denied`, exitCannotRun},
		{`sandbox box: exec "/tmp": is a folder`, exitCannotRun},
		{`sandbox box: start /bin/tool: exec format error`, exitCannotRun},
		{`sandbox box: start ./run.sh: no such file or directory`, exitNotFound},
		// Other errors stay Sandpit errors.
		{`sandbox box: the working folder /no/such does not exist`, exitSandpit},
		{`sandbox box: unknown user "nobody-here"`, exitSandpit},
		{`sandbox box is not running`, exitSandpit},
		{`exec "x": executable file not found in $PATH`, exitSandpit},
	} {
		apiErr := &client.Error{Status: 400, Code: client.CodeInvalid, Message: tc.msg}
		code, msg, _ := classify(startErr(apiErr))
		if code != tc.code {
			t.Errorf("%q: exit code %d, want %d", tc.msg, code, tc.code)
		}
		if msg != tc.msg {
			t.Errorf("%q: message %q", tc.msg, msg)
		}
	}
	// An exit code of the command stays.
	if code, _, _ := classify(startErr(&exitError{code: 3})); code != 3 {
		t.Errorf("exit code 3 became %d", code)
	}
	if startErr(nil) != nil {
		t.Error("startErr(nil) is not nil")
	}
}
