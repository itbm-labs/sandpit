package cli

import (
	"fmt"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/client"
)

func TestClassifyUnsafeEntry(t *testing.T) {
	link := fmt.Errorf("copy x: %w", &client.UnsafeEntryError{Name: "os-release", Reason: "link target points out of the target folder", Kind: client.UnsafeLink})
	code, msg, hint := classify(link)
	if code != exitFailed || !strings.Contains(msg, "os-release") || !strings.Contains(hint, "-L") {
		t.Errorf("link: %d %q %q", code, msg, hint)
	}
	dev := &client.UnsafeEntryError{Name: "null", Reason: "device file", Kind: client.UnsafeSpecial}
	if _, _, hint := classify(dev); strings.Contains(hint, "-L") {
		t.Errorf("device file hint %q", hint)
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
