package cli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/tui"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestTUIPrepare checks that the create form of the dashboard makes the
// request of sandpit run, with its checks.
func TestTUIPrepare(t *testing.T) {
	h := newHarness(t)
	app, other := h.workspace("app"), h.workspace("other")
	h.srv.AddSandbox(api.Sandbox{Name: "claude-app", Agent: "claude", Workspace: &app})
	a := newApp(h.deps())
	c, err := a.client()
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(h.wd, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := a.tuiCmd()
	cmd.SetContext(context.Background())
	o := a.tuiCreate(cmd, c)
	if o.Defaults.Agent == "" || o.Defaults.Folder != h.wd || o.Defaults.Mode != "direct" || !slices.Contains(o.Agents, "claude") {
		t.Errorf("the defaults = %+v, the agents = %q", o.Defaults, o.Agents)
	}
	prepare := func(s tui.CreateSpec) (*tui.CreatePlan, error) {
		return o.Prepare(context.Background(), s, func(string) {})
	}
	p, err := prepare(tui.CreateSpec{Agent: "codex", Folder: other, Mode: "review", Name: "mine", Template: "example.com/t:1"})
	if err != nil {
		t.Fatal(err)
	}
	r := p.Request
	if p.Existing != "" || r.Agent != "codex" || str(r.Workspace) != other || r.Mode == nil || *r.Mode != api.Review || str(r.Name) != "mine" || str(r.Template) != "example.com/t:1" {
		t.Errorf("the plan = %+v", p)
	}
	p, err = prepare(tui.CreateSpec{Agent: "codex", Folder: other, Mode: "mountless"})
	if err != nil || p.Request.Workspace != nil {
		t.Errorf("mountless: %+v, %v", p, err)
	}
	p, err = prepare(tui.CreateSpec{Agent: "claude", Folder: app, Mode: "direct"})
	if err != nil || p.Existing != "claude-app" {
		t.Errorf("a folder with a sandbox: %+v, %v", p, err)
	}
	for name, s := range map[string]struct {
		spec tui.CreateSpec
		want string
	}{
		"name of another folder": {tui.CreateSpec{Agent: "claude", Folder: other, Mode: "direct", Name: "claude-app"}, "claude-app exists for another folder"},
		"no folder":              {tui.CreateSpec{Agent: "claude", Folder: filepath.Join(h.wd, "missing"), Mode: "direct"}, "missing"},
		"file":                   {tui.CreateSpec{Agent: "claude", Folder: file, Mode: "direct"}, "file"},
	} {
		if _, err := prepare(s.spec); err == nil || !strings.Contains(err.Error(), s.want) {
			t.Errorf("%s: error %v, want %q", name, err, s.want)
		}
	}
	// The dashboard has the terminal: nothing goes to it.
	if h.out() != "" || h.errs() != "" {
		t.Errorf("stdout %q, stderr %q", h.out(), h.errs())
	}
}

// TestLineWriter checks the lines of the progress.
func TestLineWriter(t *testing.T) {
	var got []string
	w := &lineWriter{line: func(s string) { got = append(got, s) }}
	for _, s := range []string{"one\ntw", "o\r\n", "\rthree\r", strings.Repeat("x", maxProgressLine+1), "\nfour\n", "five"} {
		if n, err := w.Write([]byte(s)); n != len(s) || err != nil {
			t.Errorf("Write(%q) = %d, %v", s, n, err)
		}
	}
	if want := []string{"one", "two", "three", "four"}; !slices.Equal(got, want) {
		t.Errorf("the lines = %q, want %q", got, want)
	}
}
