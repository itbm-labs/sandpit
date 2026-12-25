package tui

import (
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The dashboard tells why a sandbox does not run.
func TestProblem(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state api.SandboxState
		err   *string
		want  string
	}{
		{"an error", api.SandboxStateError, ptr("no answer"), "no answer"},
		{"stopped at a limit", api.SandboxStateStopped, ptr("the sandbox needed more memory\x1b[2J"), `the sandbox needed more memory\x1b[2J`},
		{"stopped by a user", api.SandboxStateStopped, nil, ""},
		{"runs", api.SandboxStateRunning, ptr("old"), ""},
	} {
		sb := sandbox("box", "shell", tc.state, "/w")
		sb.Error = tc.err
		if got := problem(&sb); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
		tab := &sandboxesTab{e: &env{loaded: true, rows: []row{{sb: sb}}}}
		if got := tab.info(); (got == "box: "+tc.want) != (tc.want != "") {
			t.Errorf("%s: the line of the list is %q", tc.name, got)
		}
	}
}
