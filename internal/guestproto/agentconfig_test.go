package guestproto

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func TestAgentConfigValidate(t *testing.T) {
	good := &AgentConfig{
		Files: []AgentConfigFile{{Path: ".claude/CLAUDE.md", Text: "x"}, {Path: "AGENTS.md"}},
		Links: []string{".claude/skills/review", ".claude/commands/a b.md"},
		Dirs:  []string{".claude/skills", ".claude/commands"},
	}
	if err := good.Validate(); err != nil {
		t.Error(err)
	}
	if err := (*AgentConfig)(nil).Validate(); err != nil {
		t.Error(err)
	}
	many := make([]string, MaxAgentConfigLinks+1)
	long := make([]string, MaxAgentConfigLinks)
	for i := range many {
		many[i] = strconv.Itoa(i)
	}
	for i := range long {
		long[i] = strconv.Itoa(i) + strings.Repeat("x", 300)
	}
	for _, tt := range []struct {
		name string
		c    AgentConfig
		want string
	}{
		{"absolute", AgentConfig{Links: []string{"/etc/passwd"}}, "clean path"},
		{"leaves", AgentConfig{Dirs: []string{"../x"}}, "clean path"},
		{"dots", AgentConfig{Links: []string{"a/../../x"}}, "clean path"},
		{"home", AgentConfig{Dirs: []string{"."}}, "clean path"},
		{"empty", AgentConfig{Files: []AgentConfigFile{{}}}, "not valid"},
		{"control character", AgentConfig{Links: []string{"a\nb"}}, "not valid"},
		{"not UTF-8", AgentConfig{Links: []string{"a\xff"}}, "not valid"},
		{"two times", AgentConfig{Links: []string{"a", "a"}}, "same path"},
		{"many links", AgentConfig{Links: many}, "the limit is"},
		{"long links", AgentConfig{Links: long}, "the paths have more"},
		{"marker", AgentConfig{Files: []AgentConfigFile{{Path: "a", Text: AgentConfigEnd}}}, "marks a section"},
		{"kit marker", AgentConfig{Files: []AgentConfigFile{{Path: "a", Text: KitProfileBegin}}}, "marks a section"},
		{"binary", AgentConfig{Files: []AgentConfigFile{{Path: "a", Text: "a\x00"}}}, "not UTF-8 text"},
		{"long text", AgentConfig{Files: []AgentConfigFile{{Path: "a", Text: strings.Repeat("a", MaxAgentConfigText+1)}}}, "more than"},
	} {
		if err := tt.c.Validate(); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v, want %q", tt.name, err, tt.want)
		}
	}
}

func TestSpliceAgentConfig(t *testing.T) {
	section := func(s string) string { return AgentConfigBegin + "\n" + s + "\n" + AgentConfigEnd + "\n" }
	kit := KitProfileBegin + "\nkit\n" + KitProfileEnd + "\n"
	for _, tt := range []struct{ name, old, text, want, removed string }{
		{"no file", "", "a", section("a"), ""},
		{"text", "mine", "a\n", "mine\n\n" + section("a"), "mine\n"},
		{"section of a kit", kit, "a", kit + "\n" + section("a"), kit},
		{"earlier section", "x\n\n" + section("old") + "y\n", "a", "x\n\n" + section("a") + "y\n", "x\n\ny\n"},
	} {
		out, err := SpliceAgentConfig([]byte(tt.old), tt.text)
		if err != nil || string(out) != tt.want {
			t.Errorf("%s: %q, %v, want %q", tt.name, out, err, tt.want)
		}
		if got, ok := RemoveAgentConfig(out); !ok || string(got) != tt.removed {
			t.Errorf("%s: after the removal: %q, %v, want %q", tt.name, got, ok, tt.removed)
		}
	}
	if out, ok := RemoveAgentConfig([]byte(kit)); ok || string(out) != kit {
		t.Errorf("the removal changed the section of a kit: %q", out)
	}
}

// FuzzAgentConfig checks the text of the user in an instruction file that the
// agent can change: the text of the file outside the section stays, a second
// splice changes nothing, and Validate does not panic.
func FuzzAgentConfig(f *testing.F) {
	f.Add([]byte(""), "a", []byte(`{"files":[{"path":"a","text":"b"}],"links":["c"],"dirs":["d"]}`))
	f.Add([]byte("mine\n"+AgentConfigBegin+"\nold\n"), "a\n", []byte(`{"links":["../x"]}`))
	f.Add([]byte(AgentConfigEnd+"\r\n"+AgentConfigBegin+"\r\nold\r\n"+AgentConfigEnd+"\r\nmine"), "", []byte(`null`))
	f.Fuzz(func(t *testing.T, old []byte, text string, raw []byte) {
		var c *AgentConfig
		if json.Unmarshal(raw, &c) == nil && c.Validate() == nil && c != nil {
			for _, l := range c.Links {
				if strings.HasPrefix(l, "/") || strings.HasPrefix(l, "..") && (l == ".." || l[2] == '/') {
					t.Fatalf("Validate took the link %q", l)
				}
			}
		}
		if CheckAgentConfigText(text) != nil {
			return
		}
		out, err := SpliceAgentConfig(old, text)
		if err != nil {
			return
		}
		if !strings.Contains(string(out), text) {
			t.Fatalf("the result has no text: %q", out)
		}
		again, err := SpliceAgentConfig(out, text)
		if err != nil || !bytes.Equal(out, again) {
			t.Fatalf("a second splice gives %q, not %q (%v)", again, out, err)
		}
		begin, end, found := findSection(old, AgentConfigBegin, AgentConfigEnd)
		if !found {
			begin, end = len(old), len(old)
		}
		if !bytes.HasPrefix(out, old[:begin]) || !bytes.HasSuffix(out, old[end:]) {
			t.Fatalf("the text around the section changed: %q to %q", old, out)
		}
		if _, ok := RemoveAgentConfig(out); !ok {
			t.Fatalf("the section is not in %q", out)
		}
	})
}
