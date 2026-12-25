package agents_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// goldenMCPToken is the MCP gateway token of the golden files: a fake
// value in the form of a sandbox token.
const goldenMCPToken = "sandpit-mcp-0123456789abcdef0123456789abcdef"

// mcpGoldenFile is the form of an MCP agent file in a golden file.
type mcpGoldenFile struct {
	Path        string                     `json:"path"`
	Mode        string                     `json:"mode,omitempty"`
	Format      string                     `json:"format"`
	Under       string                     `json:"under"`
	OwnedPrefix string                     `json:"owned_prefix,omitempty"`
	Merge       map[string]json.RawMessage `json:"merge"`
}

// renderMCPGolden returns the text of the golden file of a list of MCP
// agent files: indented JSON with sorted keys.
func renderMCPGolden(t *testing.T, files []agents.GuestFile) []byte {
	t.Helper()
	out := make([]mcpGoldenFile, len(files))
	for i, f := range files {
		out[i] = mcpGoldenFile{Path: f.Path, Format: f.Format, Under: f.Under, OwnedPrefix: f.OwnedPrefix, Merge: f.Merge}
		if f.Mode != 0 {
			out[i].Mode = fmt.Sprintf("%04o", f.Mode)
		}
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

// mcpAgents are the built-in agents with an MCP adapter.
var mcpAgents = []string{
	"antigravity", "claude", "codex", "copilot", "cursor", "droid", "gemini", "goose", "grok", "kiro", "opencode", "pi",
}

// TestMCPGolden checks the MCP files of each adapter against the golden
// files in testdata/mcp. Run the test with -update after a deliberate
// change.
func TestMCPGolden(t *testing.T) {
	for _, name := range mcpAgents {
		t.Run(name, func(t *testing.T) {
			a, ok := agents.Lookup(name)
			if !ok || a.MCP == nil {
				t.Fatalf("%s has no MCP adapter", name)
			}
			got := renderMCPGolden(t, a.MCPFiles(netconf.MCPURL, goldenMCPToken))
			path := filepath.Join("testdata", "mcp", name+".json")
			if *update {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, got, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("%v (run the test with -update to write it)", err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("the MCP files of %s differ from %s (run the test with -update after a deliberate change):\n%s", name, path, got)
			}
		})
	}
}

// Each MCP file is valid for the guest, needs FeatureAgentFiles2, has one
// entry MCPEntryName with the URL and the token, and a JSON file owns the
// entries with the URL of the gateway. The OAuth files of the agent and
// its MCP files are valid together, also when they have the same path.
func TestMCPFiles(t *testing.T) {
	prefix := agents.MCPOwnedPrefix(netconf.MCPURL)
	if want := "http://" + netconf.MCPName + ":"; prefix != want {
		t.Fatalf("MCPOwnedPrefix(%q) = %q, want %q", netconf.MCPURL, prefix, want)
	}
	for _, a := range agents.Builtin() {
		files := a.MCPFiles(netconf.MCPURL, goldenMCPToken)
		if a.MCP == nil {
			if files != nil || a.MCPRemovalFiles(netconf.MCPURL) != nil {
				t.Errorf("%s: files with no adapter", a.Name)
			}
			continue
		}
		if len(files) != 1 {
			t.Fatalf("%s: %d files, want 1", a.Name, len(files))
		}
		f := files[0]
		gf := mcpGuestFile(f)
		if err := gf.Validate(); err != nil {
			t.Errorf("%s: %v", a.Name, err)
		}
		if !gf.NeedsFiles2() {
			t.Errorf("%s: the file does not need FeatureAgentFiles2", a.Name)
		}
		if len(f.Merge) != 1 || f.Merge[agents.MCPEntryName] == nil {
			t.Fatalf("%s: merge keys %v, want only %q", a.Name, f.Merge, agents.MCPEntryName)
		}
		entry := string(f.Merge[agents.MCPEntryName])
		if !strings.Contains(entry, `"`+netconf.MCPURL+`"`) || !strings.Contains(entry, `"Bearer `+goldenMCPToken+`"`) {
			t.Errorf("%s: the entry %s has not the URL and the token", a.Name, entry)
		}
		if f.Mode != 0o600 {
			t.Errorf("%s: mode %#o, want 0600: the file holds the token", a.Name, f.Mode)
		}
		switch f.Format {
		case guestproto.AgentFileFormatJSON:
			if f.OwnedPrefix != prefix {
				t.Errorf("%s: owned prefix %q, want %q", a.Name, f.OwnedPrefix, prefix)
			}
		case guestproto.AgentFileFormatTOMLTable:
			if f.OwnedPrefix != "" {
				t.Errorf("%s: a TOML file with an owned prefix", a.Name)
			}
		default:
			t.Errorf("%s: format %q", a.Name, f.Format)
		}
		// The removal files: the same files with null values and no mode.
		rm := a.MCPRemovalFiles(netconf.MCPURL)
		if len(rm) != 1 || rm[0].Path != f.Path || rm[0].Under != f.Under || rm[0].Mode != 0 ||
			string(rm[0].Merge[agents.MCPEntryName]) != "null" {
			t.Errorf("%s: removal files %+v", a.Name, rm)
		}
		if err := mcpGuestFile(rm[0]).Validate(); err != nil {
			t.Errorf("%s: removal file: %v", a.Name, err)
		}
		// The files are copies.
		files[0].Merge[agents.MCPEntryName] = json.RawMessage(`1`)
		if again := a.MCPFiles(netconf.MCPURL, goldenMCPToken); string(again[0].Merge[agents.MCPEntryName]) == "1" {
			t.Errorf("%s: MCPFiles returns shared maps", a.Name)
		}
		if a.OAuth != nil {
			oauthFiles, err := a.AgentFiles(fullTokens(a.Name))
			if err != nil {
				t.Fatal(err)
			}
			all := guestFiles(oauthFiles)
			all = append(all, mcpGuestFile(a.MCPFiles(netconf.MCPURL, goldenMCPToken)[0]))
			if err := guestproto.ValidateAgentFiles(all); err != nil {
				t.Errorf("%s: the OAuth and MCP files together: %v", a.Name, err)
			}
		}
	}
	// The shell agent has no adapter.
	if sh, _ := agents.Lookup("shell"); sh.MCP != nil {
		t.Error("the shell agent has an MCP adapter")
	}
}

// fullTokens returns the full golden tokens of an OAuth adapter.
func fullTokens(name string) agents.GuestTokens {
	switch name {
	case "claude":
		return claudeFull
	case "codex":
		return codexFull
	default:
		return geminiFull
	}
}

// mcpGuestFile converts an MCP file as the sandbox manager does.
func mcpGuestFile(f agents.GuestFile) guestproto.AgentFile {
	return guestproto.AgentFile{Path: f.Path, Merge: f.Merge, Mode: f.Mode, Format: f.Format, Under: f.Under, OwnedPrefix: f.OwnedPrefix}
}

func TestMCPOwnedPrefix(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"http://mcp.sandpit.internal:8811/mcp", "http://mcp.sandpit.internal:"},
		{"http://mcp.example.test/mcp", "http://mcp.example.test/"},
		{"https://[::1]:9/x", "https://[::1]:"},
		{"/mcp", ""},
		{"::", ""},
	} {
		if got := agents.MCPOwnedPrefix(tc.in); got != tc.want {
			t.Errorf("MCPOwnedPrefix(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// A clone of an adapter does not share the MCP adapter.
func TestMCPClone(t *testing.T) {
	a, _ := agents.Lookup("claude")
	a.MCP.Files = nil
	b, _ := agents.Lookup("claude")
	if b.MCP == nil || b.MCP.Files == nil {
		t.Fatal("a change of a looked-up adapter changed the table")
	}
	if a.MCPFiles(netconf.MCPURL, goldenMCPToken) != nil {
		t.Error("an adapter with no Files function gives files")
	}
}
