package guestproto

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode/utf8"
)

// The context of Sandpit for the agent.
//
// Config.Context names the instruction files of the agents in the home
// folder of the agent user, for example .claude/CLAUDE.md. The guest agent
// keeps a short section in such a file, which tells the agent about the
// sandbox. The section is between the lines KitProfileBegin and
// KitProfileEnd, as for the profiles of the kits, so a file never has two
// sections of Sandpit. An item with no section removes the section of an
// earlier start. All the other text of the file stays.
//
// A guest agent of an earlier version ignores Config.Context.

const (
	// MaxContextFiles is the largest number of items of Config.Context.
	MaxContextFiles = 32
	// MaxContextBytes is the largest section of one item in bytes. The
	// agent sends the section with each request to its model, so the
	// daemon keeps it much shorter.
	MaxContextBytes = 8 << 10
)

// ContextFile is one item of Config.Context.
type ContextFile struct {
	// Path is the path of the file, relative to the home folder of the
	// agent user. It is clean, and it does not leave the home folder.
	Path string `json:"path"`
	// Section is the text of the section, without the lines
	// KitProfileBegin and KitProfileEnd. Empty removes the section.
	Section string `json:"section,omitempty"`
}

// ValidateContext checks the items of Config.Context.
func ValidateContext(files []ContextFile) error {
	if len(files) > MaxContextFiles {
		return fmt.Errorf("the context has %d files; the limit is %d", len(files), MaxContextFiles)
	}
	seen := make(map[string]bool, len(files))
	for i, f := range files {
		if err := f.validate(); err != nil {
			return fmt.Errorf("context file %d: %w", i, err)
		}
		if seen[f.Path] {
			return fmt.Errorf("context file %d: an earlier item has the same path", i)
		}
		seen[f.Path] = true
	}
	return nil
}

func (f ContextFile) validate() error {
	switch {
	case f.Path == "" || len(f.Path) > 1024 || !utf8.ValidString(f.Path) || strings.ContainsFunc(f.Path, func(r rune) bool { return r < ' ' || r == 0x7f }):
		return errors.New("the path is not valid")
	case path.IsAbs(f.Path) || path.Clean(f.Path) != f.Path || f.Path == "." || f.Path == ".." || strings.HasPrefix(f.Path, "../"):
		return errors.New("the path is not a clean path in the home folder")
	case len(f.Section) > MaxContextBytes:
		return fmt.Errorf("the section has %d bytes; the limit is %d", len(f.Section), MaxContextBytes)
	case !utf8.ValidString(f.Section) || strings.IndexByte(f.Section, 0) >= 0:
		return errors.New("the section is not valid UTF-8 text")
	case strings.Contains(f.Section, KitContextMarker):
		return errors.New("the section has the marker of the section")
	}
	return nil
}

// RemoveKitProfile returns the text old of a profile file without the
// section that SpliceKitProfile put in it, and tells if there was one. It
// also removes the empty line that SpliceKitProfile put before a section
// at the end of the text. All the other text stays as it is.
func RemoveKitProfile(old []byte) ([]byte, bool) {
	begin, end, found := findKitProfileSection(old)
	if !found {
		return old, false
	}
	if end == len(old) && begin >= 2 && old[begin-1] == '\n' && old[begin-2] == '\n' {
		begin--
	}
	out := make([]byte, 0, len(old)-(end-begin))
	out = append(out, old[:begin]...)
	return append(out, old[end:]...), true
}
