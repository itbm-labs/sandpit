//go:build linux

package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

func testTOMLSet() map[string]json.RawMessage {
	return map[string]json.RawMessage{
		"model":                json.RawMessage(`"coder:30b"`),
		"model_provider":       json.RawMessage(`"sandpit"`),
		"model_context_window": json.RawMessage(`65536`),
	}
}

// The boot writes the keys in front of the tables that the agent files
// write into the same file, and a value of the file changes at its place.
func TestTOMLKeysBoot(t *testing.T) {
	g := startGuest(t, guestproto.Config{
		Seeds:    []guestproto.SeedFile{{Path: ".codex/config.toml", Content: "# mine\nmodel = \"old\"\napproval_policy = \"never\"\n"}},
		TOMLKeys: []guestproto.TOMLKeys{{Path: ".codex/config.toml", Set: testTOMLSet()}},
		Files: []guestproto.AgentFile{{
			Path: ".codex/config.toml", Format: guestproto.AgentFileFormatTOMLTable, Under: "model_providers",
			Merge: map[string]json.RawMessage{"sandpit": json.RawMessage(`{"base_url":"http://host.sandpit.internal:11434/v1"}`)},
		}},
	}, nil)
	waitBoot(t, g)
	p := filepath.Join(g.root, "home/agent/.codex/config.toml")
	want := `model_context_window = 65536
model_provider = "sandpit"
# mine
model = "coder:30b"
approval_policy = "never"

` + tomlBlockBegin + `
[model_providers.sandpit]
base_url = "http://host.sandpit.internal:11434/v1"
` + tomlBlockEnd + "\n"
	if got := readTestFile(t, p); got != want {
		t.Errorf("the file has\n%s\nwant\n%s", got, want)
	}
	_, uid, gid := agentUserForTest()
	if u, gr, mode := statOwner(t, p); u != uid || gr != gid || mode.Perm() != 0o600 {
		t.Errorf("the file has the owner %d:%d and the mode %v", u, gr, mode)
	}
	if log := g.log.String(); !strings.Contains(log, "wrote the keys model, model_context_window, model_provider of ~/.codex/config.toml") || strings.Contains(log, "coder") {
		t.Errorf("the log is not right:\n%s", log)
	}
}

func TestTOMLKeysBootInvalid(t *testing.T) {
	g := startGuest(t, guestproto.Config{TOMLKeys: []guestproto.TOMLKeys{{Path: "../escape", Set: testTOMLSet()}}}, nil)
	waitBoot(t, g)
	if !strings.Contains(g.log.String(), "write the TOML keys: TOML keys: item 0") {
		t.Errorf("the log does not tell the error:\n%s", g.log.String())
	}
	if _, err := os.Lstat(filepath.Join(g.root, "home/escape")); err == nil {
		t.Error("the file escaped the home folder")
	}
}

func TestSetTOMLKeys(t *testing.T) {
	set := map[string]json.RawMessage{"model": json.RawMessage(`"a\"b"`), "n": json.RawMessage(`5`), "on": json.RawMessage(`true`)}
	for _, tc := range []struct{ name, old, want string }{
		{"no file", "", "model = \"a\\\"b\"\nn = 5\non = true\n"},
		{"tables", "[a]\nmodel = 1\n", "model = \"a\\\"b\"\nn = 5\non = true\n[a]\nmodel = 1\n"},
		{"no line feed", "x = 1", "model = \"a\\\"b\"\nn = 5\non = true\nx = 1"},
		{"all", "on = false\nn = 1 # note\nmodel = \"x\"\n", "on = true\nn = 5\nmodel = \"a\\\"b\"\n"},
		{"quoted key", "\"model\" = \"x\"\n'n' = 1\non = false\n", "model = \"a\\\"b\"\nn = 5\non = true\n"},
		{"long values", "model = \"\"\"\n[x]\nn = 9\n\"\"\"\nn = [\n 1,\n]\non = 1\ny = [\n2,\n]\n", "model = \"a\\\"b\"\nn = 5\non = true\ny = [\n2,\n]\n"},
		{"two times", "n = 1\nn = 2\nmodel = 1\non = 1\n", "n = 5\nmodel = \"a\\\"b\"\non = true\n"},
	} {
		got, err := setTOMLKeys([]byte(tc.old), set)
		if err != nil || string(got) != tc.want {
			t.Errorf("%s: %q, %v; want %q", tc.name, got, err, tc.want)
			continue
		}
		if again, err := setTOMLKeys(got, set); err != nil || string(again) != string(got) {
			t.Errorf("%s: the second write changes the file: %q, %v", tc.name, again, err)
		}
	}
	for _, old := range []string{"[model]\nx = 1\n", "[model.x]\n", "[[n]]\n", "model.x = 1\n", "x = \"\"\"\n", "= 1\n", "\xff"} {
		if got, err := setTOMLKeys([]byte(old), set); err == nil {
			t.Errorf("setTOMLKeys(%q) = %q, want an error", old, got)
		}
	}
}

// The keys go only into the root table, each one time, and the other lines
// of the file stay.
func FuzzSetTOMLKeys(f *testing.F) {
	f.Add("model = \"x\"\n[a]\nn = 1\n", "acme")
	f.Add("n = [\n1,\n]\r\n[[a.b]]\n", "a\"b\\")
	f.Fuzz(func(t *testing.T, old, value string) {
		v, err := json.Marshal(value)
		if err != nil {
			t.Skip()
		}
		set := map[string]json.RawMessage{"model": v, "n": json.RawMessage("1")}
		out, err := setTOMLKeys([]byte(old), set)
		if err != nil {
			return
		}
		lines, _, err := scanTOML(string(out))
		if err != nil {
			t.Fatalf("the result is not TOML: %v\n%q", err, out)
		}
		found := map[string]int{}
		for _, l := range lines {
			if l.kind == tomlTable || l.kind == tomlArray {
				break
			}
			if l.kind == tomlKey && len(l.path) == 1 {
				found[l.path[0]]++
			}
		}
		if found["model"] != 1 || found["n"] != 1 {
			t.Errorf("the root table has the keys %v times:\n%q", found, out)
		}
		if again, err := setTOMLKeys(out, set); err != nil || string(again) != string(out) {
			t.Errorf("the second write changes the file: %v\n%q\n%q", err, out, again)
		}
	})
}
