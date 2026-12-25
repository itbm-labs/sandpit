package guestproto

import (
	"bytes"
	"strings"
	"testing"
)

func TestValidateContext(t *testing.T) {
	ok := []ContextFile{{Path: ".claude/CLAUDE.md", Section: "## Sandpit\n"}, {Path: "AGENTS.md"}}
	if err := ValidateContext(ok); err != nil {
		t.Errorf("valid context: %v", err)
	}
	many := make([]ContextFile, MaxContextFiles+1)
	for i := range many {
		many[i].Path = strings.Repeat("a", i+1)
	}
	for _, tt := range []struct {
		name  string
		files []ContextFile
		want  string
	}{
		{"too many", many, "the limit is"},
		{"two of one path", []ContextFile{{Path: "A.md"}, {Path: "A.md"}}, "the same path"},
		{"empty path", []ContextFile{{}}, "the path is not valid"},
		{"control character", []ContextFile{{Path: "a\nb"}}, "the path is not valid"},
		{"absolute path", []ContextFile{{Path: "/etc/passwd"}}, "clean path"},
		{"path out of the home folder", []ContextFile{{Path: "../x"}}, "clean path"},
		{"parent folder", []ContextFile{{Path: ".."}}, "clean path"},
		{"path that is not clean", []ContextFile{{Path: "a/../../x"}}, "clean path"},
		{"home folder", []ContextFile{{Path: "."}}, "clean path"},
		{"long section", []ContextFile{{Path: "a", Section: strings.Repeat("x", MaxContextBytes+1)}}, "the limit is"},
		{"NUL byte", []ContextFile{{Path: "a", Section: "a\x00b"}}, "UTF-8"},
		{"marker", []ContextFile{{Path: "a", Section: KitProfileEnd}}, "marker"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := ValidateContext(tt.files); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %v, want %q", err, tt.want)
			}
		})
	}
}

func TestRemoveKitProfile(t *testing.T) {
	block := KitProfileBegin + "\n## Sandpit\n" + KitProfileEnd + "\n"
	for _, tt := range []struct {
		name, old, want string
		found           bool
	}{
		{"empty", "", "", false},
		{"no section", "# Mine\n", "# Mine\n", false},
		{"only the section", block, "", true},
		{"section at the end", "# Mine\n\n" + block, "# Mine\n", true},
		{"section in the middle", "# Mine\n\n" + block + "\nMore.\n", "# Mine\n\n\nMore.\n", true},
		{"section with no end", "# Mine\n" + KitProfileBegin + "\nrest", "# Mine\n", true},
		{"CRLF", "# Mine\r\n" + strings.ReplaceAll(block, "\n", "\r\n"), "# Mine\r\n", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, found := RemoveKitProfile([]byte(tt.old))
			if string(got) != tt.want || found != tt.found {
				t.Errorf("got %q, %v; want %q, %v", got, found, tt.want, tt.found)
			}
		})
	}
}

// FuzzRemoveKitProfile checks that RemoveKitProfile gives back the text of
// before SpliceKitProfile, and never keeps a section that Splice made.
func FuzzRemoveKitProfile(f *testing.F) {
	f.Add([]byte("# Mine\n"), "## Sandpit\n")
	f.Add([]byte(""), "")
	f.Add([]byte("no line end"), "x")
	f.Add([]byte("a\n\n\n"), "x\n")
	f.Add([]byte(KitProfileBegin+"\nold"), "x\n")
	f.Fuzz(func(t *testing.T, old []byte, section string) {
		if strings.Contains(section, KitContextMarker) {
			t.Skip()
		}
		with, err := SpliceKitProfile(old, section)
		if err != nil {
			t.Skip()
		}
		got, found := RemoveKitProfile(with)
		if !found {
			t.Fatalf("no section in %q", with)
		}
		if _, _, had := findKitProfileSection(old); had {
			return
		}
		want := old
		if len(want) > 0 && want[len(want)-1] != '\n' {
			want = append(bytes.Clone(want), '\n')
		}
		if len(old) >= 2 && old[len(old)-1] == '\n' && old[len(old)-2] == '\n' {
			// Splice adds no empty line after an empty line, so Remove
			// cannot know that the last one is of the user.
			want = old[:len(old)-1]
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
}
