package agents

import (
	"slices"
	"strings"
	"testing"
)

// The permission flags of the table are in the start command and in the
// prompt command, so that an agent file can replace them.
func TestPermissionFlags(t *testing.T) {
	// These agents have no permission flag in their commands: Goose has the
	// variable GOOSE_MODE, and OpenCode asks nothing by default.
	none := []string{"goose", "opencode", "shell"}
	for _, a := range Builtin() {
		if got := len(a.PermissionFlags) == 0; got != slices.Contains(none, a.Name) {
			t.Errorf("%s: PermissionFlags = %q", a.Name, a.PermissionFlags)
		}
		if len(a.PermissionFlags) == 0 {
			continue
		}
		const mark = "{mark}"
		cmd := ReplaceFlags(a.Command, a.PermissionFlags, []string{mark})
		if len(cmd) != len(a.Command)-len(a.PermissionFlags)+1 || !slices.Contains(cmd, mark) {
			t.Errorf("%s: the flags %q are not in the command %q", a.Name, a.PermissionFlags, a.Command)
		}
		old := a.PermissionFlags
		if len(a.PromptPermissionFlags) > 0 {
			old = a.PromptPermissionFlags
		}
		p := ReplaceFlags(a.Prompt, old, []string{mark})
		if len(p) != len(a.Prompt)-len(old)+1 {
			t.Errorf("%s: the flags %q are not in the prompt command %q", a.Name, old, a.Prompt)
		}
	}
}

func TestReplaceFlags(t *testing.T) {
	for _, c := range []struct{ argv, old, with, want string }{
		{"a --x b", "--x", "", "a b"},
		{"a --x y b", "--x y", "--z", "a --z b"},
		{"a b", "--x", "--z", "a b --z"},
		{"a b", "", "--z", "a b --z"},
		{"a b", "", "", "a b"},
		{"a --x", "--x --y", "--z", "a --x --z"},
	} {
		argv := strings.Fields(c.argv)
		got := ReplaceFlags(argv, strings.Fields(c.old), strings.Fields(c.with))
		if strings.Join(got, " ") != c.want {
			t.Errorf("ReplaceFlags(%q, %q, %q) = %q, want %q", c.argv, c.old, c.with, got, c.want)
		}
		if strings.Join(argv, " ") != c.argv {
			t.Errorf("ReplaceFlags changed its argument to %q", argv)
		}
	}
}

func TestNew(t *testing.T) {
	in := Agent{Name: "mine", Command: []string{"mine"}}
	a := New(in)
	if !a.Available() || in.Available() {
		t.Errorf("Available = %v and %v, want true and false", a.Available(), in.Available())
	}
	a.Command[0] = "other"
	if in.Command[0] != "mine" {
		t.Error("New shares the command with its argument")
	}
}

func TestMCPFileAdapter(t *testing.T) {
	const url = "http://mcp.sandpit.internal:8811/mcp"
	a := Agent{MCP: MCPFile{Path: ".mine/settings.json", Under: "mcpServers", URLKey: "httpUrl", Type: "http"}.Adapter()}
	f := a.MCPFiles(url, "secret-token")
	if len(f) != 1 || f[0].Path != ".mine/settings.json" || f[0].Format != "json" || f[0].Under != "mcpServers" || f[0].Mode != 0o600 ||
		f[0].OwnedPrefix != "http://mcp.sandpit.internal:" {
		t.Fatalf("MCPFiles = %+v", f)
	}
	if got := string(f[0].Merge[MCPEntryName]); got != `{"headers":{"Authorization":"Bearer secret-token"},"httpUrl":"`+url+`","type":"http"}` {
		t.Errorf("the entry is %s", got)
	}
	a = Agent{MCP: MCPFile{Path: ".mine/config.toml", TOML: true, Under: "mcp_servers", URLKey: "url"}.Adapter()}
	f = a.MCPFiles(url, "secret-token")
	if len(f) != 1 || f[0].Format != "toml-table" || f[0].OwnedPrefix != "" {
		t.Fatalf("MCPFiles = %+v", f)
	}
	if got := string(f[0].Merge[MCPEntryName]); strings.Contains(got, "type") {
		t.Errorf("the entry has a type: %s", got)
	}
}
