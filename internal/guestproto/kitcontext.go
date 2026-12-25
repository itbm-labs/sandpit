package guestproto

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode/utf8"
)

// The agent context and the skills of the kits (agent-context@1,
// agent-context@2, agent-skills@1 and agent-skill@1).
//
// The daemon composes the context of the kits, and sends it in these
// fields of Config.Kit:
//
//   - Profiles: the profile files of the agent, for example
//     /home/agent/AGENTS.md. Each has the text of one section that Sandpit
//     manages. At OpKitStart, after the kit files, the guest agent puts the
//     section in the file between the lines KitProfileBegin and
//     KitProfileEnd. It replaces the section of an earlier start, and keeps
//     all the other text of the file. A file that does not exist gets only
//     the section. The per-kit files that a section links to are kit files
//     (Config.Kit.Files).
//   - SkillStores: the skill folders where the backend mounts the skill
//     store of the host, read-only, before the guest boots.
//   - Skills: the skill folders of the kit images. At OpKitStart, the
//     guest agent shows each one at its Target with a symbolic link to its
//     Source, so the files keep the owner and the mode that the image gives
//     them. It never runs a file of a skill. When something other than
//     its own link is at the Target, the skill cannot show: the start
//     fails for a required skill, and the guest agent skips an optional
//     one. When the Target is in a skill folder of SkillStores, the guest
//     agent puts a read-only view over that folder: the entries of the
//     store and the links of the skills.
//
// The hello answer lists FeatureKitContext when the guest agent applies
// these fields.

// FeatureKitContext tells that the guest agent applies
// Config.Kit.Profiles, Config.Kit.SkillStores and Config.Kit.Skills.
const FeatureKitContext = "kit-context"

// KitSkillTaken is the end of the error text of the OpKitStart answer when
// something other than the link of a required skill is at its Target. The
// daemon compares the text, to tell the user about the conflict. Do not
// change it: a daemon and a guest agent of different versions must have the
// same text.
const KitSkillTaken = "something else has the name of the skill in its skills folder"

// The lines around the section of a profile file that Sandpit manages.
// The daemon removes KitContextMarker from the text of the kits, so that
// the text of a kit cannot make one of these lines.
const (
	// KitContextMarker is the part of the two lines that the text of a
	// kit must not have.
	KitContextMarker = "sandpit:kit-context"
	// KitProfileBegin is the line before the section.
	KitProfileBegin = "<!-- " + KitContextMarker + " begin -->"
	// KitProfileEnd is the line after the section.
	KitProfileEnd = "<!-- " + KitContextMarker + " end -->"
)

// MaxKitProfileBytes is the largest profile file in bytes, with its
// section. The guest agent refuses to change a larger file.
const MaxKitProfileBytes = 4 << 20

// maxSkillName is the longest name of a skill in bytes.
const maxSkillName = 255

// KitProfile is one profile file of the agent.
type KitProfile struct {
	// Path is the absolute, clean guest path of the file.
	Path string `json:"path"`
	// Section is the text that Sandpit manages in the file, without the
	// lines KitProfileBegin and KitProfileEnd. It has at most
	// MaxKitFileBytes bytes of valid UTF-8 with no NUL byte, and it does
	// not have KitContextMarker.
	Section string `json:"section"`
}

// validate checks one profile. The error quotes the path only when it is
// short, valid text, and never the section.
func (p KitProfile) validate() error {
	if err := checkKitPath("the path", p.Path); err != nil {
		return err
	}
	if sp := kitSystemPath(p.Path, true); sp != "" {
		return fmt.Errorf("%q covers or is in the Sandpit system path %s", clip(p.Path), sp)
	}
	switch {
	case len(p.Section) > MaxKitFileBytes:
		return fmt.Errorf("%q: the section has %d bytes; the limit is %d", clip(p.Path), len(p.Section), MaxKitFileBytes)
	case !utf8.ValidString(p.Section) || strings.IndexByte(p.Section, 0) >= 0:
		return fmt.Errorf("%q: the section is not valid UTF-8 text", clip(p.Path))
	case strings.Contains(p.Section, KitContextMarker):
		return fmt.Errorf("%q: the section has the marker of the section", clip(p.Path))
	}
	return nil
}

// validateContext checks the fields of the agent context and the skills:
// at most MaxKitFiles profiles with different paths, at most MaxKitFiles
// skill store folders with different paths, and skill folders whose
// target ends with the name of the skill. Each skill name is a valid
// name of agent-skill@1 (at most 255 letters, digits, '.', '_' and '-',
// starting with a letter or a digit). A profile is not at the path of a
// kit file or of a skill, and a skill target is not a skill store folder.
func (k *KitConfig) validateContext() error {
	if len(k.Profiles) > MaxKitFiles {
		return fmt.Errorf("kit: %d profiles; the limit is %d", len(k.Profiles), MaxKitFiles)
	}
	used := make(map[string]string, len(k.Profiles)+len(k.Files)+len(k.Skills)+len(k.SkillStores))
	for _, f := range k.Files {
		used[f.Path] = "a kit file"
	}
	for i, p := range k.Profiles {
		if err := p.validate(); err != nil {
			return fmt.Errorf("kit: profile %d: %w", i, err)
		}
		if what, ok := used[p.Path]; ok {
			return fmt.Errorf("kit: profile %d has the path of %s", i, what)
		}
		used[p.Path] = "a profile"
	}
	if len(k.SkillStores) > MaxKitFiles {
		return fmt.Errorf("kit: %d skill store folders; the limit is %d", len(k.SkillStores), MaxKitFiles)
	}
	stores := make(map[string]bool, len(k.SkillStores))
	for i, s := range k.SkillStores {
		if err := checkKitPath(fmt.Sprintf("kit: skill store folder %d", i), s); err != nil {
			return err
		}
		if sp := kitSystemPath(s, true); sp != "" {
			return fmt.Errorf("kit: skill store folder %d covers or is in the Sandpit system path %s", i, sp)
		}
		if stores[s] {
			return fmt.Errorf("kit: skill store folder %d is in the list two times", i)
		}
		stores[s] = true
	}
	for i, s := range k.Skills {
		if !validSkillName(s.Name) {
			return fmt.Errorf("kit: skill %d: the name is not a valid skill name", i)
		}
		if path.Base(s.Target) != s.Name {
			return fmt.Errorf("kit: skill %d: the target does not end with the name of the skill", i)
		}
		if stores[s.Target] {
			return fmt.Errorf("kit: skill %d: the target is a skill store folder", i)
		}
		if what, ok := used[s.Target]; ok {
			return fmt.Errorf("kit: skill %d has the path of %s", i, what)
		}
	}
	return nil
}

// validSkillName tells if s is a valid skill name of agent-skill@1: 1 to
// 255 bytes of letters, digits, '.', '_' and '-', with a letter or a
// digit first.
func validSkillName(s string) bool {
	if s == "" || len(s) > maxSkillName {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case i > 0 && (c == '.' || c == '_' || c == '-'):
		default:
			return false
		}
	}
	return true
}

// ErrKitProfileTooLarge is the error of SpliceKitProfile for a result of
// more than MaxKitProfileBytes bytes.
var ErrKitProfileTooLarge = errors.New("the profile file would be larger than the limit")

// SpliceKitProfile returns the text old of a profile file with the
// section in place of the section of an earlier start. The section of an
// earlier start is the text from the first line KitProfileBegin to the
// next line KitProfileEnd, with the two lines. A line KitProfileBegin with
// no line KitProfileEnd after it starts a section that goes to the end
// of the text. When old has no section, the section goes at the end,
// after an empty line. All the other text stays as it is. A line can end
// with "\n" or "\r\n".
//
// section must not have KitContextMarker (KitProfile.Section).
func SpliceKitProfile(old []byte, section string) ([]byte, error) {
	return spliceSection(old, KitProfileBegin, KitProfileEnd, section)
}

// spliceSection is SpliceKitProfile for a section between the lines
// beginLine and endLine.
func spliceSection(old []byte, beginLine, endLine, section string) ([]byte, error) {
	block := beginLine + "\n" + section
	if section != "" && !strings.HasSuffix(section, "\n") {
		block += "\n"
	}
	block += endLine + "\n"
	begin, end, found := findSection(old, beginLine, endLine)
	var out []byte
	if found {
		out = make([]byte, 0, len(old)-(end-begin)+len(block))
		out = append(out, old[:begin]...)
		out = append(out, block...)
		out = append(out, old[end:]...)
	} else {
		out = make([]byte, 0, len(old)+len(block)+2)
		out = append(out, old...)
		switch {
		case len(old) == 0:
		case old[len(old)-1] != '\n':
			out = append(out, "\n\n"...)
		case len(old) >= 2 && old[len(old)-2] != '\n':
			out = append(out, '\n')
		}
		out = append(out, block...)
	}
	if len(out) > MaxKitProfileBytes {
		return nil, ErrKitProfileTooLarge
	}
	return out, nil
}

// findKitProfileSection returns the byte range of the section of an
// earlier start in text, with its lines KitProfileBegin and KitProfileEnd
// and the line end after the second line, or found false.
func findKitProfileSection(text []byte) (begin, end int, found bool) {
	return findSection(text, KitProfileBegin, KitProfileEnd)
}

// findSection is findKitProfileSection for a section between the lines
// beginLine and endLine.
func findSection(text []byte, beginLine, endLine string) (begin, end int, found bool) {
	begin = -1
	for i := 0; i < len(text); {
		j := i
		for j < len(text) && text[j] != '\n' {
			j++
		}
		next := j
		if j < len(text) {
			next = j + 1
		}
		line := strings.TrimSuffix(string(text[i:j]), "\r")
		switch {
		case begin < 0 && line == beginLine:
			begin = i
		case begin >= 0 && line == endLine:
			return begin, next, true
		}
		i = next
	}
	if begin >= 0 {
		return begin, len(text), true
	}
	return 0, 0, false
}
