//go:build linux

package agent

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// hookGuest returns an agent for a guest root with the programs in
// /usr/bin.
func hookGuest(t *testing.T, programs ...string) (*agent, *execSpec) {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	a := &agent{sys: sysRoot(root), log: newLogger(io.Discard)}
	a.cfg.AgentHooks = true
	a.cfg.AgentUser = "agent"
	uid, gid := os.Getuid(), os.Getgid()
	writeTestFile(t, a.sys.path("/etc/passwd"), "root:x:0:0:root:/root:/bin/sh\nagent:x:"+itoa(uid)+":"+itoa(gid)+"::/home/agent:/bin/sh\n", 0o644)
	if err := os.MkdirAll(a.sys.path("/home/agent"), 0o755); err != nil {
		t.Fatal(err)
	}
	bin := a.sys.path("/usr/bin")
	for _, p := range programs {
		writeTestFile(t, filepath.Join(bin, p), "#!/bin/sh\n", 0o755)
	}
	return a, &execSpec{argv: []string{"/bin/bash", "-l"}, env: []string{"PATH=" + bin}, dir: root}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestWriteAgentHooks(t *testing.T) {
	a, spec := hookGuest(t, "claude", "codex", "gemini", "copilot", "opencode", "kiro-cli", "docker-agent")
	a.writeAgentHooks(spec)
	if got := envValue(spec.env, "OPENCODE_TUI_CONFIG"); got != openCodeConfigPath {
		t.Errorf("OPENCODE_TUI_CONFIG is %q", got)
	}
	n := 0
	for _, h := range hookAgents() {
		for _, f := range h.files {
			n++
			p := a.sys.path(f.path)
			if !filepath.IsAbs(f.path) {
				p = a.sys.path("/home/agent/" + f.path)
			}
			got := readTestFile(t, p)
			if st, err := os.Stat(p); err != nil || st.Mode().Perm() != 0o644 {
				t.Errorf("%s: %v, %v", f.path, st.Mode(), err)
			}
			if strings.HasSuffix(p, ".js") {
				continue
			}
			var v map[string]any
			if err := json.Unmarshal([]byte(got), &v); err != nil {
				t.Errorf("%s is not JSON: %v\n%s", f.path, err, got)
			}
			if !strings.Contains(got, hookFileName) {
				t.Errorf("%s has no hook:\n%s", f.path, got)
			}
		}
	}
	if n != 8 {
		t.Errorf("%d files", n)
	}

	// The second run writes nothing.
	for _, h := range hookAgents() {
		for _, f := range h.files {
			if changed, err := a.writeHookFile(f, true); changed || err != nil {
				t.Errorf("%s: changed %v, %v", f.path, changed, err)
			}
		}
	}

	// With the setting off, each file goes away.
	a.cfg.AgentHooks = false
	a.writeAgentHooks(spec)
	for _, h := range hookAgents() {
		for _, f := range h.files {
			p := a.sys.path(f.path)
			if !filepath.IsAbs(f.path) {
				p = a.sys.path("/home/agent/" + f.path)
			}
			if _, err := os.Lstat(p); !os.IsNotExist(err) {
				t.Errorf("%s is still there: %v", f.path, err)
			}
		}
	}
}

func TestWriteAgentHooksOnlyForPrograms(t *testing.T) {
	a, spec := hookGuest(t, "codex")
	a.writeAgentHooks(spec)
	if _, err := os.Lstat(a.sys.path("/etc/codex/hooks.json")); err != nil {
		t.Error(err)
	}
	for _, p := range []string{"/etc/claude-code", "/etc/opencode", "/etc/gemini-cli", "/etc/github-copilot", "/home/agent/.kiro", "/home/agent/.config"} {
		if _, err := os.Lstat(a.sys.path(p)); !os.IsNotExist(err) {
			t.Errorf("%s exists: %v", p, err)
		}
	}
	if got := envValue(spec.env, "OPENCODE_TUI_CONFIG"); got != "" {
		t.Errorf("OPENCODE_TUI_CONFIG is %q with no OpenCode", got)
	}
	// The variable of the user stays.
	a, spec = hookGuest(t, "opencode")
	spec.env = append(spec.env, "OPENCODE_TUI_CONFIG=/mine.json")
	a.writeAgentHooks(spec)
	if got := envValue(spec.env, "OPENCODE_TUI_CONFIG"); got != "/mine.json" {
		t.Errorf("OPENCODE_TUI_CONFIG of the user is now %q", got)
	}
	// With the setting off, a sandbox with no hook file gets no folder.
	b, spec := hookGuest(t, "claude", "opencode")
	b.cfg.AgentHooks = false
	b.writeAgentHooks(spec)
	if _, err := os.Lstat(b.sys.path("/etc/claude-code")); !os.IsNotExist(err) {
		t.Error("the folder of the hooks exists")
	}
	if got := envValue(spec.env, "OPENCODE_TUI_CONFIG"); got != "" {
		t.Errorf("OPENCODE_TUI_CONFIG is %q with the hooks off", got)
	}
}

// The hooks and the settings of the image stay.
func TestMergeHookFiles(t *testing.T) {
	a, spec := hookGuest(t, "codex", "gemini")
	codex := `{"description":"mine","hooks":{"Stop":[{"hooks":[{"type":"command","command":"my-notify"}]}],"PreToolUse":[{"matcher":"Bash","hooks":[]}]}}`
	gemini := `{"security":{"auth":{"selectedType":"x"}},"hooks":{"enabled":true,"disabled":["a"],"AfterAgent":[{"hooks":[{"type":"command","command":"mine"}]}]}}`
	files := map[string]string{"/etc/codex/hooks.json": codex, "/etc/gemini-cli/settings.json": gemini}
	for p, v := range files {
		writeTestFile(t, a.sys.path(p), v, 0o600)
	}
	a.writeAgentHooks(spec)
	for p, want := range map[string][]string{
		"/etc/codex/hooks.json":         {`"description": "mine"`, "my-notify", `"PreToolUse"`, "hook Stop"},
		"/etc/gemini-cli/settings.json": {"selectedType", `"enabled": true`, `"mine"`, "hook AfterAgent"},
	} {
		got := readTestFile(t, a.sys.path(p))
		if !json.Valid([]byte(got)) {
			t.Errorf("%s is not JSON:\n%s", p, got)
		}
		for _, w := range want {
			if !strings.Contains(got, w) && !strings.Contains(strings.ReplaceAll(got, ": ", ":"), strings.ReplaceAll(w, ": ", ":")) {
				t.Errorf("%s has no %s:\n%s", p, w, got)
			}
		}
		if st, err := os.Stat(a.sys.path(p)); err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s: the mode changed: %v %v", p, st.Mode(), err)
		}
	}
	// A second start adds nothing, and an old entry goes away.
	before := readTestFile(t, a.sys.path("/etc/codex/hooks.json"))
	old := strings.Replace(before, "hook Stop", "hook OldStop", 1)
	writeTestFile(t, a.sys.path("/etc/codex/hooks.json"), old, 0o600)
	a.writeAgentHooks(spec)
	if got := readTestFile(t, a.sys.path("/etc/codex/hooks.json")); compactJSON(t, got) != compactJSON(t, before) {
		t.Errorf("after an old version:\n%s\nwant\n%s", got, before)
	}
	// Off gives the files of the image back.
	a.cfg.AgentHooks = false
	a.writeAgentHooks(spec)
	for p, v := range files {
		if got := readTestFile(t, a.sys.path(p)); compactJSON(t, got) != compactJSON(t, v) {
			t.Errorf("%s after off:\n%s\nwant\n%s", p, got, v)
		}
	}
}

func TestHookFilesNotReadable(t *testing.T) {
	a, spec := hookGuest(t, "codex", "claude")
	const bad = "{ // a comment\n}"
	writeTestFile(t, a.sys.path("/etc/codex/hooks.json"), bad, 0o644)
	a.writeAgentHooks(spec)
	if got := readTestFile(t, a.sys.path("/etc/codex/hooks.json")); got != bad {
		t.Errorf("a file that is not JSON changed: %q", got)
	}
	// The other agents still have their hooks.
	if _, err := os.Stat(a.sys.path("/etc/claude-code/managed-settings.d/" + hookFileName + ".json")); err != nil {
		t.Error(err)
	}
}

// A link must not send the write of root to another file.
func TestHookFilesRefuseLinks(t *testing.T) {
	a, spec := hookGuest(t, "claude", "codex", "kiro-cli")
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.Mkdir(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/etc/claude-code", "/home/agent/.kiro"} {
		if err := os.Symlink(victim, a.sys.path(p)); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(victim, "file")
	writeTestFile(t, target, "{}", 0o644)
	if err := os.MkdirAll(a.sys.path("/etc/codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, a.sys.path("/etc/codex/hooks.json")); err != nil {
		t.Fatal(err)
	}
	a.writeAgentHooks(spec)
	entries, err := os.ReadDir(victim)
	if err != nil || len(entries) != 1 || readTestFile(t, target) != "{}" {
		t.Errorf("a write went through a link: %v, %v", entries, err)
	}
}

// Each hook command must do nothing in an image with no Sandpit, and must
// be a valid shell command.
func TestHookCommand(t *testing.T) {
	for _, cmd := range []string{hookCommand("Stop"), waitingHookCommand("PostToolUse")} {
		out, err := exec.Command("/bin/sh", "-c", cmd).CombinedOutput()
		if err != nil || len(out) != 0 {
			t.Errorf("%s: %v, %q", cmd, err, out)
		}
		if !strings.Contains(cmd, guestproto.AgentStateDir) {
			t.Errorf("%s", cmd)
		}
	}
	if !strings.Contains(string(openCodePlugin), `"`+guestproto.AgentStateCommand+`"`) {
		t.Error("the plug-in of OpenCode has another path of the command")
	}
}
