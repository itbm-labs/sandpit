package tui

import (
	"io"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/exp/teatest/v2"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// systemTabOf returns the System tab.
func systemTabOf(m *model) *systemTab {
	for _, t := range m.tabs {
		if s, ok := t.(*systemTab); ok {
			return s
		}
	}
	return nil
}

// TestSystem checks the System tab: the information, the health, the use
// of disk space and the settings, the scroll, and a new read with r.
func TestSystem(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.srv.Lock()
	h.srv.Info.Commit = ptr("abc1234")
	h.srv.Info.Pid = ptr(4242)
	h.srv.Info.Backends = append(h.srv.Info.Backends, api.BackendInfo{Name: "libkrun", Reason: ptr("/dev/kvm is not available")})
	h.srv.Info.Approvals = api.ApprovalSettings{Enabled: true, TimeoutSeconds: 30}
	h.srv.MirrorBytes = 5 << 20
	h.srv.Settings.Agents = &map[string]string{"claude": "ghcr.io/itbm-labs/sandpit-claude:2026.12"}
	h.srv.Unlock()
	h.start()
	h.waitReady()
	h.press("6")
	h.waitText("0.1.0-fake (abc1234)")
	h.goldenSub("top")
	h.press("G")
	h.waitText("ghcr.io/itbm-labs/sandpit-claude:2026.12")
	h.goldenSub("end")

	reads := len(h.srv.RequestsTo("GET", "/v1/system/info"))
	h.press("r")
	h.waitFor("a new read", func(m *model) bool {
		return len(h.srv.RequestsTo("GET", "/v1/system/info")) > reads && !systemTabOf(m).reading
	})
	for _, p := range []string{"/v1/system/health", "/v1/system/df", "/v1/system/settings"} {
		if len(h.srv.RequestsTo("GET", p)) < 2 {
			t.Errorf("no new read of %s", p)
		}
	}
}

// TestSystemAgents checks the agents in the System tab: the source and the
// template of each agent, an agent file that is not valid, and an older
// daemon.
func TestSystemAgents(t *testing.T) {
	h := newHarness(t)
	h.srv.AddAgentFile("version: 1\nname: mine\nimage: alpine:3.22\ncommand: [mine]\n")
	h.srv.AddAgentFile("version: 1\nname: claude\nenv: {A: b}\n")
	h.srv.SetAgentInfo(api.AgentInfo{Name: "broken", Source: api.AgentSourceUser, Error: ptr("broken.yaml:3:1:\x1b[2J unknown key")})
	h.start()
	h.waitReady()
	h.press("6")
	h.waitText("Agents")
	h.inspect(func(m *model) {
		tb := systemTabOf(m)
		got := map[string]sysLine{}
		in := false
		for _, l := range tb.lines() {
			if l.head != "" {
				in = l.head == "Agents"
			}
			if in && l.label != "" {
				got[l.label] = l
			}
		}
		for name, want := range map[string]sysLine{
			"mine":   {label: "mine", value: "agent file pull at first use"},
			"claude": {label: "claude", value: "changed    build at first use"},
			"codex":  {label: "codex", value: "built-in   build at first use"},
			"broken": {label: "broken", value: `the agent file is not valid: broken.yaml:3:1:\x1b[2J unknown key`, style: "bad"},
		} {
			if got[name] != want {
				t.Errorf("%s: got %+v, want %+v", name, got[name], want)
			}
		}
	})

	h.srv.SetNoAgents()
	h.press("r")
	h.waitFor("a read of an older daemon", func(m *model) bool {
		tb := systemTabOf(m)
		return !tb.reading && noAgents(tb.last.agentsErr)
	})
	h.inspect(func(m *model) {
		for _, l := range systemTabOf(m).lines() {
			if l.head == "Agents" || strings.HasPrefix(l.value, "cannot read") {
				t.Errorf("an older daemon gives the line %+v", l)
			}
		}
	})
}

// TestNewTabsHostileText checks that the Secrets, Templates and System tabs
// show text from the daemon only after termtext cleans it.
func TestNewTabsHostileText(t *testing.T) {
	h := newHarness(t)
	h.srv.Lock()
	h.srv.Secrets["global/evil"] = api.Secret{Scope: "global", Name: "evil\x1b]52;c;AAAA\x07", Kind: api.SecretKindCustom,
		Hosts: &[]string{"a.example\u202e"}, Store: ptr("file\x1b[31m")}
	h.srv.Templates = []api.Template{{Id: "id\x07", Ref: "evil\x1b[2J:1", Digest: "sha256:\u2066", Agent: ptr("claude\x9b"),
		Labels: &map[string]string{"k\x1b": "v\u202e"}}}
	h.srv.Info.Version = "1.0\x1b[31m"
	h.srv.Unlock()
	h.srv.SetAgentInfo(api.AgentInfo{Name: "evil\x1b[2J", Source: api.AgentSourceUser})
	h.srv.Lock()
	h.srv.Info.Backends = []api.BackendInfo{{Name: "gvisor\x07", Reason: ptr("no\u202e")}}
	h.srv.Info.Paths = map[string]string{"socket\x1b": "/run/\u2066x"}
	h.srv.Unlock()
	h.start()
	h.waitReady()
	for _, k := range []string{"4", "5", "6"} {
		h.press(k)
		h.waitFor("the tab "+k, func(m *model) bool {
			switch tb := m.top().(type) {
			case *secretsTab:
				return tb.loaded
			case *templatesTab:
				return tb.loaded
			case *systemTab:
				return tb.last != nil
			}
			return false
		})
		frame := h.frame()
		for _, bad := range []string{"\x1b", "\x07", "\x9b", "\u202e", "\u2066"} {
			if strings.Contains(frame, bad) {
				t.Errorf("tab %s: the screen has the raw character %q:\n%s", k, bad, frame)
			}
		}
	}
	h.press("6")
	h.waitText(`1.0\x1b[31m`)
}

// TestNewTabsNoColor checks that NO_COLOR and TERM=dumb give no SGR
// sequence in the Secrets, Templates and System tabs and in a form, and
// that TERM=dumb gives an ASCII mask.
func TestNewTabsNoColor(t *testing.T) {
	tests := []struct {
		name   string
		env    map[string]string
		colour bool
	}{
		{"no-color", map[string]string{"NO_COLOR": "1", "TERM": "xterm-256color"}, false},
		{"dumb", map[string]string{"TERM": "dumb"}, false},
		{"colour", map[string]string{"TERM": "xterm-256color"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.env = tt.env
			h.addSecrets()
			h.addTemplates()
			c, err := client.New(h.srv.Host())
			if err != nil {
				t.Fatal(err)
			}
			m := NewModel(Options{Client: c, Getenv: func(k string) string { return h.env[k] }, Refresh: time.Hour, Now: h.clock.now})
			h.startModel(m, teatest.WithProgramOptions(tea.WithColorProfile(colorprofile.TrueColor)))
			h.waitReady()
			h.press("4")
			h.waitText("corp-api")
			h.press("n")
			h.waitText("Set a secret")
			h.press("tab", "tab")
			h.typeText("abc")
			mask := "•••_"
			if tt.env["TERM"] == "dumb" {
				mask = "***_"
			}
			h.waitText(mask)
			h.press("esc", "5")
			h.waitText("registry.example.com/team/tools:1")
			h.press("6")
			h.waitText("0.1.0-fake")
			h.press("q")
			out, err := io.ReadAll(h.tm.FinalOutput(t, teatest.WithFinalTimeout(5*time.Second)))
			if err != nil {
				t.Fatal(err)
			}
			if got := sgr.Match(out); got != tt.colour {
				t.Errorf("the output has SGR sequences: %v, want %v", got, tt.colour)
			}
		})
	}
}

// TestTabBar checks that the tab bar fits the screen: it leaves out the
// time of the last list, then the spaces, then the name, then the state.
func TestTabBar(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.waitReady()
	for _, w := range []int{140, 100, 90, 80, 60} {
		h.inspect(func(m *model) {
			bar := m.tabBar(w)
			if width(bar) > w {
				t.Errorf("width %d: the bar has %d cells: %q", w, width(bar), bar)
			}
			if !strings.Contains(bar, "Sandboxes") {
				t.Errorf("width %d: no tab in %q", w, bar)
			}
			switch {
			case w >= 140 && !strings.Contains(bar, "· updated 12:00:00"):
				t.Errorf("width %d: no time in %q", w, bar)
			case w == 100 && (strings.Contains(bar, "updated") || !strings.Contains(bar, "Sandpit") || !strings.Contains(bar, "live")):
				t.Errorf("width %d: %q", w, bar)
			case w == 90 && (strings.Contains(bar, "Sandpit") || !strings.Contains(bar, "live")):
				t.Errorf("width %d: %q", w, bar)
			}
		})
	}
}
