package sandbox

import (
	"encoding/json"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

func TestValidID(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"0123456789ab", true},
		{"abcdefabcdef", true},
		{"0123456789AB", false},
		{"0123456789a", false},
		{"0123456789abc", false},
		{"0123456789ag", false},
		{"", false},
	} {
		if got := validID(tc.in); got != tc.want {
			t.Errorf("validID(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
	for range 100 {
		if id := newID(); !validID(id) {
			t.Fatalf("newID gave %q", id)
		}
	}
}

func TestValidateName(t *testing.T) {
	for _, tc := range []struct {
		name string
		ok   bool
	}{
		{"ab", true},
		{"claude-myproject", true},
		{"Claude-MyProject", true},
		{"a.b", true},
		{"my-app.v2", true},
		{"a1-b2.c3", true},
		{strings.Repeat("a", 63), true},
		{"0123456789abcdefg", true},
		{"a", false},
		{"", false},
		{strings.Repeat("a", 64), false},
		{"-ab", false},
		{"ab-", false},
		{"a..b", false},
		{".ab", false},
		{"ab.", false},
		{"a.-b", false},
		{"a_b", false},
		{"a b", false},
		{"a/b", false},
		{"ab\x00", false},
		{"émile", false},
		{"default", false},
		{"Global", false},
		{"SYSTEM", false},
		{"0123456789ab", false},
		{"0123456789AB", true},
	} {
		err := validateName(tc.name)
		if (err == nil) != tc.ok {
			t.Errorf("validateName(%q) = %v, want ok %v", tc.name, err, tc.ok)
		}
		if err != nil && strings.ContainsAny(err.Error(), "\x00\n") {
			t.Errorf("validateName(%q): the error has a control character: %q", tc.name, err)
		}
	}
}

func TestSanitizeName(t *testing.T) {
	for _, tc := range []struct {
		in   string
		max  int
		want string
	}{
		{"claude-MyProject", 58, "claude-myproject"},
		{"claude-my project", 58, "claude-my-project"},
		{"claude-my__project!!", 58, "claude-my-project"},
		{"--a--b--", 58, "a-b"},
		{"a..b", 58, "a.b"},
		{".a.", 58, "a"},
		{"a.-b-.c", 58, "a.b.c"},
		{"日本語", 58, ""},
		{"x-日本語", 58, "x"},
		{"", 58, ""},
		{"abcdef-ghij", 7, "abcdef"},
		{"abc.def", 4, "abc"},
	} {
		if got := sanitizeName(tc.in, tc.max); got != tc.want {
			t.Errorf("sanitizeName(%q, %d) = %q, want %q", tc.in, tc.max, got, tc.want)
		}
	}
}

func TestDefaultName(t *testing.T) {
	for _, tc := range []struct {
		agent, ws, want string
	}{
		{"claude", "/home/me/My Project", "claude-my-project"},
		{"claude", "/home/me/proj/", "claude-proj"},
		{"shell", "", "shell-mountless"},
		{"shell", "/src/app.worktrees/feat/y", "shell-feat-y"},
		{"shell", "/src/app.worktrees/fix/y", "shell-fix-y"},
		{"codex", "/", "codex"},
		{"codex", "/home/me/日本", "codex"},
		{"claude", "/home/me/" + strings.Repeat("x", 100), "claude-" + strings.Repeat("x", 51)},
		{"", "/default", "workspace"},
		{"", "/", "workspace"},
	} {
		got := defaultName(tc.agent, tc.ws)
		if got != tc.want {
			t.Errorf("defaultName(%q, %q) = %q, want %q", tc.agent, tc.ws, got, tc.want)
		}
		if err := validateName(got); err != nil {
			t.Errorf("defaultName(%q, %q) = %q: %v", tc.agent, tc.ws, got, err)
		}
		if err := validateName(withSuffix(got)); err != nil {
			t.Errorf("withSuffix(%q): %v", got, err)
		}
	}
}

func TestParseExecID(t *testing.T) {
	for _, tc := range []struct {
		in       string
		sid, gid string
		ok       bool
	}{
		{"0123456789ab.abcdefabcdef", "0123456789ab", "abcdefabcdef", true},
		{"0123456789ab.agent", "0123456789ab", guestproto.AgentExecID, true},
		{"0123456789ab", "", "", false},
		{"0123456789ab.", "", "", false},
		{".abcdefabcdef", "", "", false},
		{"0123456789ab.abcdefabcdef.x", "", "", false},
		{"0123456789ab.AGENT", "", "", false},
		{"0123456789ab.../../x", "", "", false},
		{"myname.agent", "", "", false},
	} {
		sid, gid, ok := parseExecID(tc.in)
		if sid != tc.sid || gid != tc.gid || ok != tc.ok {
			t.Errorf("parseExecID(%q) = %q, %q, %v; want %q, %q, %v", tc.in, sid, gid, ok, tc.sid, tc.gid, tc.ok)
		}
	}
}

func TestCleanText(t *testing.T) {
	for _, tc := range []struct {
		in   string
		max  int
		want string
	}{
		{"plain text", 100, "plain text"},
		{"a\x1b[31mred", 100, "a [31mred"},
		{"line\nbreak\r", 100, "line break"},
		{"bidi\u202eevil", 100, "bidi evil"},
		{"sep x", 100, "sep x"},
		{"bad\xffutf8", 100, "bad utf8"},
		{"abcdefghij", 5, "abcde..."},
		{"ééé", 3, "é..."},
	} {
		if got := cleanText(tc.in, tc.max); got != tc.want {
			t.Errorf("cleanText(%q, %d) = %q, want %q", tc.in, tc.max, got, tc.want)
		}
	}
}

func TestCheckGuestPath(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		ok       bool
	}{
		{"/home/agent/x", "/home/agent/x", true},
		{"/home/agent/../x/", "/home/x", true},
		{"//a//b", "/a/b", true},
		{"relative", "", false},
		{"", "", false},
		{"/a\x00b", "", false},
		{"/" + strings.Repeat("a", maxGuestPath), "", false},
	} {
		got, err := checkGuestPath(tc.in)
		if (err == nil) != tc.ok || got != tc.want {
			t.Errorf("checkGuestPath(%q) = %q, %v; want %q, ok %v", tc.in, got, err, tc.want, tc.ok)
		}
		if err != nil && err.Code != CodeInvalid {
			t.Errorf("checkGuestPath(%q): code %s", tc.in, err.Code)
		}
	}
}

// absPath makes the slash path p a clean absolute path of this host:
// C:\w for /w on Windows.
func absPath(p string) string {
	if goruntime.GOOS == "windows" {
		return "C:" + filepath.FromSlash(p)
	}
	return p
}

// validStateSandbox returns a sandbox that parseState accepts.
func validStateSandbox() *Sandbox {
	ws := absPath("/home/me/proj")
	return &Sandbox{
		ID: "0123456789ab", Name: "claude-proj", Agent: "claude", Workspace: ws,
		Mode: ModeDirect, Backend: "gvisor", State: StateStopped,
		Resources: backend.Resources{CPUs: 1, MemoryBytes: 1 << 30, DiskBytes: 1 << 30},
		Mounts:    []backend.Mount{{Source: ws, Destination: guestPath(ws)}},
		Shadows:   []string{guestPath(ws) + "/node_modules"},
		Workdir:   guestPath(ws),
		CreatedAt: time.Unix(1700000000, 0).UTC(),
	}
}

// A sandbox of an earlier version has the command of the shell agent that gave
// no argument to the shell.
func TestParseStateOldShell(t *testing.T) {
	for _, tt := range []struct {
		name    string
		command []string
		args    []string
		want    []string
		warn    bool
	}{
		{"no arguments", oldShellCommand, nil, agents.ShellCommand(), false},
		{"arguments", oldShellCommand, []string{"-c", "echo private"}, agents.ShellCommand(), true},
		{"no login shell", agents.BashCommand(), []string{"-c", "x"}, agents.ShellCommand(), false},
		{"new", agents.ShellCommand(), []string{"-c", "x"}, agents.ShellCommand(), false},
		{"own command", []string{"/bin/sh", "-c", "exec sh -l"}, []string{"x"}, []string{"/bin/sh", "-c", "exec sh -l"}, false},
	} {
		sb := validStateSandbox()
		sb.AgentArgs = tt.args
		data, err := encodeState(sb, agentState{Command: tt.command})
		if err != nil {
			t.Fatal(err)
		}
		// The second read is after a save of the first one.
		for range 2 {
			got, ag, err := parseState(data, sb.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(ag.Command, tt.want) || !slices.Equal(got.AgentArgs, tt.args) {
				t.Errorf("%s: command %q, arguments %q", tt.name, ag.Command, got.AgentArgs)
			}
			if w := strings.Join(got.Warnings, "\n"); strings.Count(w, "The shell now gets the agent arguments") != map[bool]int{true: 1}[tt.warn] || strings.Contains(w, "private") {
				t.Errorf("%s: warnings %q", tt.name, w)
			}
			if data, err = encodeState(got, ag); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestParseState(t *testing.T) {
	ag := agentState{Command: []string{"claude"}, Env: map[string]string{"A": "1"}}
	data, err := encodeState(validStateSandbox(), ag)
	if err != nil {
		t.Fatal(err)
	}
	sb, gotAg, err := parseState(data, "0123456789ab")
	if err != nil {
		t.Fatal(err)
	}
	if sb.Name != "claude-proj" || gotAg.Env["A"] != "1" {
		t.Fatalf("parseState: %+v %+v", sb, gotAg)
	}
	for name, change := range map[string]func(*Sandbox){
		"other ID":        func(s *Sandbox) { s.ID = "ffffffffffff" },
		"bad ID":          func(s *Sandbox) { s.ID = "../../etc" },
		"bad name":        func(s *Sandbox) { s.Name = "-x" },
		"unknown state":   func(s *Sandbox) { s.State = "dancing" },
		"unknown mode":    func(s *Sandbox) { s.Mode = "clone" },
		"relative ws":     func(s *Sandbox) { s.Workspace = "proj" },
		"relative mount":  func(s *Sandbox) { s.Mounts[0].Source = "proj" },
		"unclean dest":    func(s *Sandbox) { s.Mounts[0].Destination = "/a/../b" },
		"relative shadow": func(s *Sandbox) { s.Shadows = []string{"node_modules"} },
		"relative wd":     func(s *Sandbox) { s.Workdir = "x" },
		"relative git":    func(s *Sandbox) { s.GitDirs = []string{".git"} },
		"negative cpu":    func(s *Sandbox) { s.Resources.CPUs = -1 },
	} {
		s := validStateSandbox()
		change(s)
		data, err := encodeState(s, ag)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := parseState(data, "0123456789ab"); err == nil {
			t.Errorf("%s: parseState accepted the file", name)
		}
	}
	for name, data := range map[string]string{
		"not JSON":    "{",
		"no sandbox":  `{"version":1}`,
		"bad version": `{"version":2,"sandbox":{"id":"0123456789ab"}}`,
	} {
		if _, _, err := parseState([]byte(data), "0123456789ab"); err == nil {
			t.Errorf("%s: parseState accepted the file", name)
		}
	}
}

func FuzzValidateName(f *testing.F) {
	for _, s := range []string{"ab", "claude-proj", "a.b", "-a", "default", "0123456789ab", "a\x00", "é"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		err := validateName(name)
		if err == nil {
			if len(name) < minNameLen || len(name) > maxNameLen || validID(name) {
				t.Fatalf("validateName accepted %q", name)
			}
			for i := 0; i < len(name); i++ {
				if c := name[i]; !isAlnum(c) && c != '-' && c != '.' {
					t.Fatalf("validateName accepted %q", name)
				}
			}
			return
		}
		msg := err.Error()
		if !utf8.ValidString(msg) {
			t.Fatalf("the error is not valid UTF-8: %q", msg)
		}
		for _, r := range msg {
			if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
				t.Fatalf("the error has a control character: %q", msg)
			}
		}
	})
}

func FuzzSanitizeName(f *testing.F) {
	for _, s := range []string{"claude", "/home/me/My Project", "a..b", "--", "日本", "", "x.y.z"} {
		f.Add("claude", s, 58)
	}
	f.Fuzz(func(t *testing.T, agent, ws string, max int) {
		if max < 0 || max > 200 {
			return
		}
		out := sanitizeName(agent+"-"+ws, max)
		if len(out) > max {
			t.Fatalf("sanitizeName gave %q, longer than %d", out, max)
		}
		if out != "" && len(out) >= minNameLen && !reservedNames[out] && !validID(out) {
			if err := validateName(out); err != nil && len(out) <= maxNameLen {
				t.Fatalf("sanitizeName gave %q: %v", out, err)
			}
		}
		name := defaultName(agent, ws)
		if err := validateName(name); err != nil {
			t.Fatalf("defaultName(%q, %q) = %q: %v", agent, ws, name, err)
		}
		if len(name) > maxNameLen-suffixLen {
			t.Fatalf("defaultName(%q, %q) = %q: too long for a suffix", agent, ws, name)
		}
		if err := validateName(withSuffix(name)); err != nil {
			t.Fatalf("withSuffix(%q): %v", name, err)
		}
	})
}

func FuzzParseExecID(f *testing.F) {
	for _, s := range []string{"0123456789ab.agent", "0123456789ab.abcdefabcdef", "x.y", "", "0123456789ab."} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, id string) {
		sid, gid, ok := parseExecID(id)
		if !ok {
			if sid != "" || gid != "" {
				t.Fatalf("parseExecID(%q) failed but gave %q, %q", id, sid, gid)
			}
			return
		}
		if !validID(sid) || (gid != guestproto.AgentExecID && !validID(gid)) || sid+"."+gid != id {
			t.Fatalf("parseExecID(%q) = %q, %q", id, sid, gid)
		}
	})
}

func FuzzCleanText(f *testing.F) {
	for _, s := range []string{"plain", "a\x1b[2Jb", "\u202e", "\xff\xfe", "ééé", "line\nbreak"} {
		f.Add(s, 10)
	}
	f.Fuzz(func(t *testing.T, s string, max int) {
		if max < 0 || max > 1<<16 {
			return
		}
		out := cleanText(s, max)
		if len(out) > max+len("...") {
			t.Fatalf("cleanText(%q, %d) = %q: too long", s, max, out)
		}
		if !utf8.ValidString(out) {
			t.Fatalf("cleanText(%q, %d) = %q: bad UTF-8", s, max, out)
		}
		for _, r := range out {
			if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == ' ' || r == ' ' {
				t.Fatalf("cleanText(%q, %d) = %q: control character %U", s, max, out, r)
			}
		}
	})
}

func FuzzCheckGuestPath(f *testing.F) {
	for _, s := range []string{"/a/b", "a", "/a/../../b", "/a\x00", "//"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, p string) {
		out, err := checkGuestPath(p)
		if err != nil {
			return
		}
		if !isAbsClean(out) || strings.IndexByte(out, 0) >= 0 {
			t.Fatalf("checkGuestPath(%q) = %q", p, out)
		}
	})
}

func FuzzParseState(f *testing.F) {
	data, err := encodeState(validStateSandbox(), agentState{Command: []string{"claude"}})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(data)
	f.Add([]byte(`{"version":1,"sandbox":null}`))
	f.Add([]byte(`{"version":1,"sandbox":{"id":"0123456789ab","name":"ab","state":"running","mode":"mountless"}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		sb, ag, err := parseState(data, "0123456789ab")
		if err != nil {
			if sb != nil {
				t.Fatal("parseState gave a sandbox and an error")
			}
			return
		}
		if sb.ID != "0123456789ab" || validateName(sb.Name) != nil || !knownStates[sb.State] {
			t.Fatalf("parseState accepted %+v", sb)
		}
		if sb.Mode != ModeDirect && sb.Mode != ModeMountless {
			t.Fatalf("parseState accepted the mode %q", sb.Mode)
		}
		for _, m := range sb.Mounts {
			if !isAbsClean(m.Destination) {
				t.Fatalf("parseState accepted the mount %+v", m)
			}
		}
		// A file that parses must encode and parse again.
		again, err := encodeState(sb, ag)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := parseState(again, "0123456789ab"); err != nil {
			t.Fatalf("the state does not parse after a round trip: %v", err)
		}
		var raw map[string]any
		if err := json.Unmarshal(again, &raw); err != nil {
			t.Fatal(err)
		}
	})
}
