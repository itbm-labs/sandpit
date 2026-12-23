package guestproto

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// block returns the managed section of a profile with its two lines.
func block(section string) string {
	return KitProfileBegin + "\n" + section + KitProfileEnd + "\n"
}

// TestSpliceKitProfile checks where the section goes, and that the other
// text of the file stays.
func TestSpliceKitProfile(t *testing.T) {
	const s = "## Sandpit\n\nText.\n"
	for _, tt := range []struct {
		name, old, section, want string
	}{
		{"new file", "", s, block(s)},
		{"empty section", "", "", block("")},
		{"section with no line end", "", "Text.", block("Text.\n")},
		{"text with no line end", "# Mine", s, "# Mine\n\n" + block(s)},
		{"text with a line end", "# Mine\n", s, "# Mine\n\n" + block(s)},
		{"text with an empty line", "# Mine\n\n", s, "# Mine\n\n" + block(s)},
		{"one empty line", "\n", s, "\n" + block(s)},
		{"section between texts", "a\n" + block("old\n") + "b\n", s, "a\n" + block(s) + "b\n"},
		{"section at the start", block("old\n") + "b\n", s, block(s) + "b\n"},
		{"section at the end", "a\n" + block("old\n"), s, "a\n" + block(s)},
		{"end line with no line end", "a\n" + KitProfileBegin + "\nold\n" + KitProfileEnd, s, "a\n" + block(s)},
		{"begin line with no end line", "a\n" + KitProfileBegin + "\nold\nmore\n", s, "a\n" + block(s)},
		{"CRLF lines", "a\r\n" + KitProfileBegin + "\r\nold\r\n" + KitProfileEnd + "\r\nb\r\n", s, "a\r\n" + block(s) + "b\r\n"},
		{"end line first", KitProfileEnd + "\na\n", s, KitProfileEnd + "\na\n\n" + block(s)},
		{"marker in a line", "x " + KitProfileBegin + " y\n", s, "x " + KitProfileBegin + " y\n\n" + block(s)},
		{"two sections", block("one\n") + "a\n" + block("two\n"), s, block(s) + "a\n" + block("two\n")},
		{"same section", "a\n\n" + block(s), s, "a\n\n" + block(s)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := SpliceKitProfile([]byte(tt.old), tt.section)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Errorf("got\n%q\nwant\n%q", got, tt.want)
			}
		})
	}
}

// TestSpliceKitProfileLimit checks that the result stays in
// MaxKitProfileBytes.
func TestSpliceKitProfileLimit(t *testing.T) {
	old := bytes.Repeat([]byte("x"), MaxKitProfileBytes-10)
	if _, err := SpliceKitProfile(old, "a long section"); !errors.Is(err, ErrKitProfileTooLarge) {
		t.Errorf("error %v, want ErrKitProfileTooLarge", err)
	}
	// A large earlier section goes away, so the result fits.
	old = []byte(block(strings.Repeat("y", MaxKitProfileBytes-100) + "\n"))
	got, err := SpliceKitProfile(old, "short")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != block("short\n") {
		t.Errorf("got %q", got)
	}
}

// validContextConfig returns a KitConfig with profiles, skill store
// folders and skills.
func validContextConfig() *KitConfig {
	return &KitConfig{
		Files: []KitFile{{Path: "/home/agent/.sandpit-kits/01-tool.md", Content: []byte("Body"), Mode: 0o644, Overwrite: true}},
		Profiles: []KitProfile{
			{Path: "/home/agent/AGENTS.md", Section: "## Sandpit\n\n- [tool](/home/agent/.sandpit-kits/01-tool.md)\n"},
			{Path: "/home/agent/.claude/CLAUDE.md", Section: ""},
		},
		SkillStores: []string{"/home/agent/.skills"},
		Skills: []KitSkillMount{
			{Name: "review", Source: "/usr/share/tool/skills/review", Target: "/home/agent/.skills/review", ReadOnly: true},
			{Name: "v1.2_x-y", Source: "/opt/s", Target: "/home/agent/.other/v1.2_x-y", ReadOnly: true, Optional: true},
		},
	}
}

// TestKitConfigValidateContext checks the rules of the profiles, the
// skill store folders and the skills, and that no error quotes a section.
func TestKitConfigValidateContext(t *testing.T) {
	if err := validContextConfig().Validate(); err != nil {
		t.Fatalf("a good config: %v", err)
	}
	many := func(n int, f func(i int) string) []string {
		var out []string
		for i := range n {
			out = append(out, f(i))
		}
		return out
	}
	for _, tt := range []struct {
		name string
		edit func(k *KitConfig)
	}{
		{"relative profile", func(k *KitConfig) { k.Profiles[0].Path = "AGENTS.md" }},
		{"profile path not clean", func(k *KitConfig) { k.Profiles[0].Path = "/home/agent/../AGENTS.md" }},
		{"profile in the kit folder", func(k *KitConfig) { k.Profiles[0].Path = KitDir + "/AGENTS.md" }},
		{"profile in the guest folder", func(k *KitConfig) { k.Profiles[0].Path = GuestDir + "/AGENTS.md" }},
		{"section too large", func(k *KitConfig) { k.Profiles[0].Section = strings.Repeat("s", MaxKitFileBytes+1) }},
		{"section with NUL", func(k *KitConfig) { k.Profiles[0].Section = "secret\x00" }},
		{"section not UTF-8", func(k *KitConfig) { k.Profiles[0].Section = "secret\xff" }},
		{"section with the marker", func(k *KitConfig) { k.Profiles[0].Section = "secret " + KitContextMarker }},
		{"two profiles at one path", func(k *KitConfig) { k.Profiles[1].Path = k.Profiles[0].Path }},
		{"profile at a kit file", func(k *KitConfig) { k.Profiles[0].Path = k.Files[0].Path }},
		{"too many profiles", func(k *KitConfig) {
			k.Profiles = nil
			for _, p := range many(MaxKitFiles+1, func(i int) string { return fmt.Sprintf("/p/%d.md", i) }) {
				k.Profiles = append(k.Profiles, KitProfile{Path: p})
			}
		}},
		{"relative store", func(k *KitConfig) { k.SkillStores[0] = "skills" }},
		{"store in the kit folder", func(k *KitConfig) { k.SkillStores[0] = KitDir + "/skills" }},
		{"store over the kit folder", func(k *KitConfig) { k.SkillStores[0] = "/run" }},
		{"store two times", func(k *KitConfig) { k.SkillStores = append(k.SkillStores, k.SkillStores[0]) }},
		{"too many stores", func(k *KitConfig) {
			k.SkillStores = many(MaxKitFiles+1, func(i int) string { return fmt.Sprintf("/s/%d", i) })
			k.Skills = nil
		}},
		{"skill name empty", func(k *KitConfig) { k.Skills[0].Name = "" }},
		{"skill name dot dot", func(k *KitConfig) { k.Skills[0].Name, k.Skills[0].Target = "..", "/home/agent/.skills/.." }},
		{"skill name with a dash first", func(k *KitConfig) { k.Skills[0].Name, k.Skills[0].Target = "-x", "/home/agent/.skills/-x" }},
		{"skill name too long", func(k *KitConfig) {
			n := strings.Repeat("a", 256)
			k.Skills[0].Name, k.Skills[0].Target = n, "/home/agent/.skills/"+n
		}},
		{"skill target with another name", func(k *KitConfig) { k.Skills[0].Target = "/home/agent/.skills/other" }},
		{"skill target is a store", func(k *KitConfig) {
			k.SkillStores = append(k.SkillStores, "/home/agent/.skills/review")
		}},
		{"skill target is a profile", func(k *KitConfig) {
			k.Profiles[0].Path = "/home/agent/.skills/review"
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			k := validContextConfig()
			tt.edit(k)
			err := k.Validate()
			if err == nil {
				t.Fatal("Validate took the config")
			}
			if strings.Contains(err.Error(), "secret") {
				t.Errorf("error %q quotes the section", err)
			}
		})
	}
}

// FuzzSpliceKitProfile splices a section in the text of a profile file,
// as the guest agent does at each start. It must not panic. The result
// stays in the limit, keeps the text before the section, has the section
// between its two lines, and does not change when the guest agent splices
// the same section again. A splice of another section gives the same
// result as a splice of that section in the first text.
func FuzzSpliceKitProfile(f *testing.F) {
	f.Add([]byte(""), "## Sandpit\n", "other")
	f.Add([]byte("# Mine\n"), "text", "")
	f.Add([]byte("a\n"+block("old\n")+"b\n"), "new\n", "x\n")
	f.Add([]byte("a\r\n"+KitProfileBegin+"\r\nold\r\n"+KitProfileEnd+"\r\nb"), "new", "y")
	f.Add([]byte(KitProfileBegin), "", "z")
	f.Add([]byte(KitProfileEnd+"\n"+KitProfileBegin+"\n"), "s", "t")
	f.Fuzz(func(t *testing.T, old []byte, s1, s2 string) {
		if strings.Contains(s1, KitContextMarker) || strings.Contains(s2, KitContextMarker) {
			return
		}
		out, err := SpliceKitProfile(old, s1)
		if err != nil {
			if !errors.Is(err, ErrKitProfileTooLarge) {
				t.Fatalf("error %v", err)
			}
			return
		}
		if len(out) > MaxKitProfileBytes {
			t.Fatalf("the result has %d bytes", len(out))
		}
		begin, end, found := findKitProfileSection(out)
		if !found {
			t.Fatal("the result has no section")
		}
		want := KitProfileBegin + "\n" + s1
		if s1 != "" && !strings.HasSuffix(s1, "\n") {
			want += "\n"
		}
		want += KitProfileEnd + "\n"
		if string(out[begin:end]) != want {
			t.Fatalf("the section of the result is %q, want %q", out[begin:end], want)
		}
		if ob, _, ofound := findKitProfileSection(old); ofound {
			if !bytes.Equal(out[:begin], old[:ob]) {
				t.Fatal("the text before the section changed")
			}
		} else if !bytes.HasPrefix(out, old) {
			t.Fatal("the text of the file changed")
		}
		again, err := SpliceKitProfile(out, s1)
		if err != nil || !bytes.Equal(again, out) {
			t.Fatalf("a second splice changed the result (error %v)", err)
		}
		other, err1 := SpliceKitProfile(out, s2)
		direct, err2 := SpliceKitProfile(old, s2)
		if (err1 == nil) != (err2 == nil) || err1 == nil && !bytes.Equal(other, direct) {
			t.Fatalf("a splice of another section: %q (%v), want %q (%v)", other, err1, direct, err2)
		}
	})
}
