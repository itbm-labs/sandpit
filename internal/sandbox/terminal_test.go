package sandbox

import (
	"maps"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// TestTerminal checks the terminal of the client in the boot config and in
// the exec requests.
func TestTerminal(t *testing.T) {
	te := newTestEnv(t)
	term := map[string]string{"COLORTERM": "truecolor"}
	sb := te.mustOp(te.m.Create(WithTerminal(bg, term), CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "x"), Start: true})).Sandbox
	bootTerminal := func(when string, want map[string]string) {
		t.Helper()
		if got := te.drv.spec(sb.ID).Guest.Terminal; !maps.Equal(got, want) {
			t.Fatalf("%s: terminal %v, want %v", when, got, want)
		}
	}
	bootTerminal("create", term)

	lastStart := func() guestproto.Request {
		t.Helper()
		st := te.drv.guest(sb.ID).ops(guestproto.OpExecStart)
		if len(st) == 0 {
			t.Fatal("no exec start")
		}
		return st[len(st)-1]
	}
	other := map[string]string{"COLORTERM": "24bit", "TERM_PROGRAM": "WezTerm"}
	for _, tc := range []struct {
		name     string
		req      ExecRequest
		terminal map[string]string
		want     map[string]string
	}{
		{"agent with no terminal", ExecRequest{Agent: true}, nil, term},
		{"agent", ExecRequest{Agent: true}, other, other},
		{"agent in a terminal with no variables", ExecRequest{Agent: true}, map[string]string{}, map[string]string{}},
		{"agent with no terminal after it", ExecRequest{Agent: true}, nil, map[string]string{}},
		{"agent again", ExecRequest{Agent: true}, other, other},
		{"command with a tty", ExecRequest{Cmd: []string{"bash"}, TTY: true, Detach: true}, term, term},
		{"command with no terminal", ExecRequest{Cmd: []string{"bash"}, TTY: true, Detach: true}, nil, nil},
		{"command with no tty", ExecRequest{Cmd: []string{"make"}, Detach: true}, term, nil},
	} {
		if _, err := te.m.Exec(WithTerminal(bg, tc.terminal), sb.ID, tc.req); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := lastStart(); !maps.Equal(got.Terminal, tc.want) || (got.Terminal == nil) != (tc.want == nil) || len(got.Env) != 0 {
			t.Errorf("%s: terminal %v and env %v, want %v", tc.name, got.Terminal, got.Env, tc.want)
		}
	}

	// A start that says nothing keeps the terminal of the last client.
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	te.mustOp(te.m.Start(bg, sb.ID))
	bootTerminal("start with no terminal", other)
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	te.mustOp(te.m.Start(WithTerminal(bg, term), sb.ID))
	bootTerminal("start", term)
	// A terminal with no variables removes them.
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	te.mustOp(te.m.Start(WithTerminal(bg, map[string]string{}), sb.ID))
	bootTerminal("start in a terminal with no variables", nil)
}
