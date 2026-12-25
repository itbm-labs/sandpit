package guestproto

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Limits of the seed files.
const (
	// MaxSeedFiles is the largest number of seed files of a config.
	MaxSeedFiles = 32
	// MaxSeedBytes is the largest size of all seed files of a config
	// together, in bytes.
	MaxSeedBytes = 256 << 10
)

// SeedFile is one text file that the guest agent writes into the home
// folder of the agent user before the agent starts. The agent file of the
// user gives it (package agentdef). A file is written as it is: for a
// change of some keys in a file of the agent, use AgentFile.
type SeedFile struct {
	// Path is the path of the file, relative to the home folder, for
	// example ".qwen/settings.json".
	Path string `json:"path"`
	// Content is the complete content of the file: UTF-8 text with no NUL
	// byte.
	Content string `json:"content"`
	// Mode holds the permission bits of the file. Zero means 0o600.
	Mode uint32 `json:"mode,omitempty"`
	// Overwrite replaces a file that exists, at each start. Without it,
	// the guest agent keeps a file that exists.
	Overwrite bool `json:"overwrite,omitempty"`
}

// Validate checks one seed file. The path has the form of AgentFile.Path.
// The error tells the path, but never the content.
func (f SeedFile) Validate() error {
	if err := checkAgentFilePath(f.Path); err != nil {
		return err
	}
	switch {
	case !utf8.ValidString(f.Content) || strings.IndexByte(f.Content, 0) >= 0:
		return fmt.Errorf("%q: the content is not UTF-8 text", f.Path)
	case f.Mode&^0o777 != 0:
		return fmt.Errorf("%q: the mode has more than the permission bits", f.Path)
	}
	return nil
}

// ValidateSeeds checks Config.Seeds: at most MaxSeedFiles files with at most
// MaxSeedBytes bytes together, each valid (see SeedFile.Validate), and no
// path two times.
func ValidateSeeds(files []SeedFile) error {
	if len(files) > MaxSeedFiles {
		return fmt.Errorf("seed files: %d files; the limit is %d", len(files), MaxSeedFiles)
	}
	seen := make(map[string]bool, len(files))
	size := 0
	for i, f := range files {
		if err := f.Validate(); err != nil {
			return fmt.Errorf("seed files: file %d: %w", i, err)
		}
		if seen[f.Path] {
			return fmt.Errorf("seed files: file %d: %q: another file has the same path", i, f.Path)
		}
		seen[f.Path] = true
		size += len(f.Content)
	}
	if size > MaxSeedBytes {
		return errors.New("seed files: the files are larger than 256 KiB together")
	}
	return nil
}
