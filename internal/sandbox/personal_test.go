package sandbox

import (
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// personalTestEnv is an officialEnv that can save a sandbox, with the commands of
// the setup sandboxes.
type personalTestEnv struct {
	*officialEnv
	xd *exportDriver

	mu   sync.Mutex
	code int
	out  string
	cmds [][]string
	put  []string
}

func newPersonalEnv(t *testing.T) *personalTestEnv {
	pe := &personalTestEnv{out: "done"}
	pe.officialEnv = newOfficialEnv(t, withExporter(&pe.xd))
	pe.mi.diskFree = func(string) (int64, error) { return 1 << 40, nil }
	pe.xd.setLayer(reg("home/agent/.zshrc", "mine"))
	pe.drv.onStart = func(id string) {
		pe.drv.mu.Lock()
		g := pe.drv.box(id).guest
		pe.drv.mu.Unlock()
		g.mu.Lock()
		defer g.mu.Unlock()
		g.attach = func(req guestproto.Request, st net.Conn) {
			g.mu.Lock()
			argv := g.execs[req.ExecID].Argv
			put := slices.Clone(g.put)
			g.mu.Unlock()
			pe.mu.Lock()
			pe.cmds, pe.put = append(pe.cmds, argv), put
			code, out := pe.code, pe.out
			pe.mu.Unlock()
			_ = guestproto.WriteTyped(st, guestproto.FrameStderr, []byte(out))
			_ = guestproto.WriteTyped(st, guestproto.FrameExit, []byte(`{"exit_code":`+string(rune('0'+code))+`}`))
		}
	}
	return pe
}

func (pe *personalTestEnv) set(p config.Personal) {
	pe.setSettings(func(s *config.Settings) { s.Personal = p })
}

func (pe *personalTestEnv) commands() [][]string {
	pe.mu.Lock()
	defer pe.mu.Unlock()
	return slices.Clone(pe.cmds)
}

func dotfiles(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".vimrc"), []byte("set nu"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestPersonalImage checks that the first create makes one image with the
// personal setup, and that the other ones use it, also for another agent.
func TestPersonalImage(t *testing.T) {
	pe := newPersonalEnv(t)
	dir := dotfiles(t)
	pe.set(config.Personal{Dotfiles: dir, Packages: []string{"fzf"}, Shell: "zsh"})
	sb := pe.create(CreateRequest{Agent: "kiro", Mode: ModeMountless})
	if len(sb.Warnings) != 0 {
		t.Fatalf("warnings %q", sb.Warnings)
	}
	cmds := pe.commands()
	if len(cmds) != 2 || !slices.Contains(cmds[0], "fzf") || !slices.Contains(pe.put, ".dotfiles/.vimrc") {
		t.Fatalf("commands %q, files %q", cmds, pe.put)
	}
	images := pe.mi.personalImages()
	if len(images) != 1 {
		t.Fatalf("%d personal images", len(images))
	}
	want, err := officialtemplates.RefFor("kiro", images[0].Ref)
	if err != nil || sb.Template.Ref != want {
		t.Errorf("template %s, want %s (%v)", sb.Template.Ref, want, err)
	}
	if list := pe.m.List(bg, ListFilter{}); len(list) != 1 {
		t.Errorf("%d sandboxes after the setup", len(list))
	}
	for i, req := range []CreateRequest{{Agent: "kiro"}, {Agent: "codex"}} {
		req.Mode, req.Name = ModeMountless, "next"+string(rune('a'+i))
		pe.setAgent("codex", config.Agent{})
		if next := pe.create(req); !strings.HasPrefix(next.Template.Ref, officialtemplates.Registry+"/"+req.Agent) {
			t.Errorf("template %s", next.Template.Ref)
		}
	}
	if n := len(pe.commands()); n != 2 {
		t.Errorf("%d commands after three creates", n)
	}
	// A sandbox with no personal setup.
	if plain := pe.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "plain", NoPersonal: true}); plain.Template.Ref != pe.cur {
		t.Errorf("template %s, want %s", plain.Template.Ref, pe.cur)
	}
	// A change of a dotfile makes a new image. The old one stays while a
	// sandbox uses the template on it.
	if err := os.WriteFile(filepath.Join(dir, ".vimrc"), []byte("set nonu"), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed := pe.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "changed"}); changed.Template.Ref == want {
		t.Error("the sandbox has the old personal image")
	}
	if n := len(pe.commands()); n != 4 {
		t.Errorf("%d commands after a change", n)
	}
}

// TestPersonalTemplate checks the personal setup on a template of the user.
func TestPersonalTemplate(t *testing.T) {
	pe := newPersonalEnv(t)
	pe.set(config.Personal{Install: "make"})
	sb := pe.create(CreateRequest{Agent: "claude", Mode: ModeMountless})
	if !strings.HasPrefix(sb.Template.Ref, personalRepo) || len(sb.Warnings) != 0 {
		t.Fatalf("template %s, warnings %q", sb.Template.Ref, sb.Warnings)
	}
}

// TestPersonalFails checks that a setup that fails gives a sandbox with a
// warning, and that a program in the setup sandbox cannot write control
// characters to it.
func TestPersonalFails(t *testing.T) {
	pe := newPersonalEnv(t)
	pe.set(config.Personal{Packages: []string{"nosuch"}})
	pe.mu.Lock()
	pe.code, pe.out = 2, "first\nE: no package \x1b[2Jnosuch"
	pe.mu.Unlock()
	sb := pe.create(CreateRequest{Agent: "kiro", Mode: ModeMountless})
	w := strings.Join(sb.Warnings, "\n")
	if sb.Template.Ref != pe.cur || !strings.Contains(w, "exit code 2") || !strings.Contains(w, "no package") || strings.Contains(w, "\x1b") {
		t.Errorf("template %s, warnings %q", sb.Template.Ref, w)
	}
	if list := pe.m.List(bg, ListFilter{}); len(list) != 1 || len(pe.mi.personalImages()) != 0 {
		t.Errorf("%d sandboxes, %d images", len(list), len(pe.mi.personalImages()))
	}
	// The registry is down, and the store does not have the base image.
	pe.set(config.Personal{Shell: "fish"})
	pe.down.Store(http.StatusServiceUnavailable)
	if sb = pe.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "two"}); sb.Template.Ref != pe.cur || len(sb.Warnings) == 0 {
		t.Errorf("template %s, warnings %q", sb.Template.Ref, sb.Warnings)
	}
	// Nobody can make a sandbox that looks like a setup sandbox.
	_, err := pe.m.Create(bg, CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "bad", Labels: map[string]string{LabelPersonal: "setup"}})
	wantCode(t, err, CodeInvalid)
}

// TestPersonalStart checks the parts of the personal setup that apply at a
// start: the Git identity, the signing and the variables.
func TestPersonalStart(t *testing.T) {
	te := newTestEnv(t)
	te.setSettings(func(s *config.Settings) {
		s.Personal = config.Personal{Git: config.PersonalGit{Email: "mia@example.com", Sign: true}, Env: map[string]string{"EDITOR": "vim", "PAGER": "less"}}
	})
	name, _ := te.mi.gitIdentityFor(bg, &Sandbox{NoPersonal: true})
	spec := func(sb *Sandbox) guestproto.Config {
		sb.ID, sb.Name, sb.Mode = "0123456789ab", "x", ModeMountless
		tpl := te.create(CreateRequest{Agent: "claude", Mode: ModeMountless, Name: "tpl" + randHex(2)}).Template
		m, err := te.tpl.Get(tpl.Digest)
		if err != nil {
			t.Fatal(err)
		}
		return te.mi.buildSpec(bg, sb, agentState{Env: map[string]string{"A": "1"}}, m).Guest
	}
	g := spec(&Sandbox{Env: map[string]string{"PAGER": "cat"}, SSHAgent: &SSHAgentConfig{Enabled: true}})
	if g.GitEmail != "mia@example.com" || g.GitName != name {
		t.Errorf("identity %q %q", g.GitName, g.GitEmail)
	}
	if g.Env["EDITOR"] != "vim" || g.Env["PAGER"] != "cat" || g.Env["A"] != "1" || g.Env["GIT_CONFIG_COUNT"] != "4" || g.Env["GIT_CONFIG_VALUE_0"] != "ssh" {
		t.Errorf("env %v", g.Env)
	}
	// No SSH agent: no signing, which would make each commit fail.
	if g = spec(&Sandbox{}); g.Env["GIT_CONFIG_COUNT"] != "" || g.Env["EDITOR"] != "vim" {
		t.Errorf("env %v", g.Env)
	}
	for _, sb := range []*Sandbox{{NoPersonal: true}, {Kit: &KitSummary{}}, {Builder: &BuilderInfo{}}, {Setup: &SetupInfo{User: "agent", Home: "/home/agent"}}} {
		if g = spec(sb); g.Env["EDITOR"] != "" || g.GitEmail == "mia@example.com" {
			t.Errorf("%+v has the personal setup: %v", sb, g.Env)
		}
	}
}
