package cli

import (
	"io"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// TestDetachKeys checks the keys that detach: the default, the setting
// detach_keys and the flag --detach-keys, for attach, run and exec.
func TestDetachKeys(t *testing.T) {
	for _, tt := range []struct {
		name, settings, input string
		args                  []string
		// detached tells if the keys detach.
		detached bool
		hint     string
	}{
		{name: "default", args: []string{"attach", "box"}, input: "ls\x10\x11", detached: true, hint: "Attached to box. Press Ctrl-P Ctrl-Q to detach.\n"},
		{name: "setting", settings: "detach_keys: ctrl-a,d\n", args: []string{"attach", "box"}, input: "ls\x01d", detached: true, hint: "Attached to box. Press Ctrl-A d to detach.\n"},
		{name: "setting and the default keys", settings: "detach_keys: ctrl-a,d\n", args: []string{"attach", "box"}, input: "ls\x10\x11"},
		{name: "flag before setting", settings: "detach_keys: ctrl-a,d\n", args: []string{"attach", "--detach-keys", "ctrl-]", "box"}, input: "ls\x1d", detached: true, hint: "Press Ctrl-] to detach.\n"},
		{name: "setting off", settings: "detach_keys: \"\"\n", args: []string{"attach", "box"}, input: "ls\x10\x11", hint: "Attached to box.\n"},
		{name: "flag off", args: []string{"attach", "--detach-keys=", "box"}, input: "ls\x10\x11", hint: "Attached to box.\n"},
		{name: "exec", args: []string{"exec", "-it", "--detach-keys", "ctrl-a,d", "box", "--", "bash"}, input: "ls\x01d", detached: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
			if tt.settings != "" {
				h.writeSettingsFile(tt.settings)
			}
			h.term.isTerm = true
			h.stdin = strings.NewReader(tt.input)
			// The session ends when it gets all of the input.
			h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
				_, _ = io.ReadFull(x.Stdin, make([]byte, len(tt.input)))
				return 0
			}
			h.run(tt.args...)
			if got := strings.Contains(h.errs(), "Detached from "); got != tt.detached {
				t.Errorf("detached = %v, want %v; stderr %q", got, tt.detached, h.errs())
			}
			if !strings.Contains(h.errs(), tt.hint) {
				t.Errorf("stderr = %q, want %q", h.errs(), tt.hint)
			}
		})
	}
}

// TestDetachKeysBad checks a bad flag, which stops the command, and a bad
// settings file, with which the default keys still detach.
func TestDetachKeysBad(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.term.isTerm = true
	for _, cmd := range [][]string{{"attach", "--detach-keys", "ctrl-1", "box"}, {"run", "--detach-keys", "ctrl-1", "claude"}, {"exec", "-it", "--detach-keys", "ctrl-1", "box", "--", "sh"}} {
		if code := h.run(cmd...); code == 0 || !strings.Contains(h.errs(), "ctrl-1") || !strings.Contains(h.errs(), "detach-keys") {
			t.Errorf("%q: exit %d, stderr %q", cmd, code, h.errs())
		}
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes/box/exec")); n != 0 {
		t.Errorf("%d sessions started with a bad flag", n)
	}
	h.writeSettingsFile("detach_keys: ctrl-1\n")
	h.stdin = strings.NewReader("ls\x10\x11")
	h.mustRun(0, "attach", "box")
	if !strings.Contains(h.errs(), "the CLI uses the detach keys ctrl-p,ctrl-q, because it cannot read the settings") || !strings.Contains(h.errs(), "Detached from box") {
		t.Errorf("stderr = %q", h.errs())
	}
}
