package guestproto

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode/utf8"
)

// The configuration of the user for the agent.
//
// With the setting agent_config, the daemon copies the instructions, the
// skills and the commands of the user for the agent (packages agents and
// agentconfig) to a folder of the sandbox on the host. The backend shows this
// folder at AgentConfigDir, read-only. Config.AgentConfig tells the guest
// agent what to do with it before the agent starts:
//
//   - Files: the instruction files, for example .claude/CLAUDE.md. The
//     sandbox can have such a file already, so the text of the user is a
//     section between the lines AgentConfigBegin and AgentConfigEnd, and
//     all the other text of the file stays. An empty text removes the
//     section of an earlier start.
//   - Links: the skills and the files of the folders, for example
//     .claude/skills/review. Each one becomes a link to the same path in
//     AgentConfigDir. An item that the sandbox has already wins.
//   - Dirs: the folders where the guest agent removes the links of an
//     earlier start that are not in Links, also one folder deeper.
//
// All paths are relative to the home folder of the agent user. A guest agent
// of an earlier version ignores Config.AgentConfig. The hello answer lists
// FeatureAgentConfig when the guest agent applies it.

const (
	// AgentConfigDir is the guest path of the copy of the configuration.
	AgentConfigDir = "/run/sandpit-config"

	// FeatureAgentConfig tells that the guest agent applies
	// Config.AgentConfig.
	FeatureAgentConfig = "agent-config-1"

	// AgentConfigMarker is the part of the two lines of a section that the
	// text of the user must not have.
	AgentConfigMarker = "sandpit:user-config"
	// AgentConfigBegin is the line before the section.
	AgentConfigBegin = "<!-- " + AgentConfigMarker + " begin -->"
	// AgentConfigEnd is the line after the section.
	AgentConfigEnd = "<!-- " + AgentConfigMarker + " end -->"
)

// Limits of an AgentConfig. The complete Config is much smaller than
// MaxFrame.
const (
	// MaxAgentConfigText is the longest text of an instruction file in
	// bytes. The agent sends it with each request to its model.
	MaxAgentConfigText = 256 << 10
	// MaxAgentConfigLinks is the largest number of links.
	MaxAgentConfigLinks = 1000
	// maxAgentConfigFiles is the largest number of files, and of folders.
	maxAgentConfigFiles = 32
	// maxAgentConfigPath is the longest path in bytes.
	maxAgentConfigPath = 512
	// MaxAgentConfigPaths limits the bytes of all paths.
	MaxAgentConfigPaths = 128 << 10
)

// AgentConfig is the configuration of the user for the agent.
type AgentConfig struct {
	Files []AgentConfigFile `json:"files,omitempty"`
	Links []string          `json:"links,omitempty"`
	Dirs  []string          `json:"dirs,omitempty"`
}

// AgentConfigFile is one instruction file.
type AgentConfigFile struct {
	Path string `json:"path"`
	// Text is the text of the section, without the two lines. Empty removes
	// the section.
	Text string `json:"text,omitempty"`
}

// CheckAgentConfigPath checks a path of an AgentConfig: a short, clean path
// in the home folder, with no control character.
func CheckAgentConfigPath(p string) error {
	switch {
	case p == "" || len(p) > maxAgentConfigPath || !utf8.ValidString(p) || strings.ContainsFunc(p, func(r rune) bool { return r < ' ' || r == 0x7f }):
		return errors.New("the path is not valid")
	case path.IsAbs(p) || path.Clean(p) != p || p == "." || p == ".." || strings.HasPrefix(p, "../"):
		return errors.New("the path is not a clean path in the home folder")
	}
	return nil
}

// CheckAgentConfigText checks the text of an instruction file.
func CheckAgentConfigText(text string) error {
	switch {
	case len(text) > MaxAgentConfigText:
		return fmt.Errorf("it has more than %d bytes", MaxAgentConfigText)
	case !utf8.ValidString(text) || strings.IndexByte(text, 0) >= 0:
		return errors.New("it is not UTF-8 text")
	case strings.Contains(text, AgentConfigMarker), strings.Contains(text, KitContextMarker):
		return errors.New("it has a line that marks a section of Sandpit")
	}
	return nil
}

// Validate checks c. Nil is valid. An error never has the text of a file.
func (c *AgentConfig) Validate() error {
	if c == nil {
		return nil
	}
	switch {
	case len(c.Files) > maxAgentConfigFiles:
		return fmt.Errorf("agent config: %d files; the limit is %d", len(c.Files), maxAgentConfigFiles)
	case len(c.Dirs) > maxAgentConfigFiles:
		return fmt.Errorf("agent config: %d folders; the limit is %d", len(c.Dirs), maxAgentConfigFiles)
	case len(c.Links) > MaxAgentConfigLinks:
		return fmt.Errorf("agent config: %d links; the limit is %d", len(c.Links), MaxAgentConfigLinks)
	}
	used := map[string]bool{}
	total := 0
	check := func(what string, i int, p string) error {
		if err := CheckAgentConfigPath(p); err != nil {
			return fmt.Errorf("agent config: %s %d: %w", what, i, err)
		}
		if used[p] {
			return fmt.Errorf("agent config: %s %d: an earlier item has the same path", what, i)
		}
		used[p] = true
		if total += len(p); total > MaxAgentConfigPaths {
			return fmt.Errorf("agent config: the paths have more than %d bytes", MaxAgentConfigPaths)
		}
		return nil
	}
	for i, d := range c.Dirs {
		if err := check("folder", i, d); err != nil {
			return err
		}
	}
	for i, f := range c.Files {
		if err := check("file", i, f.Path); err != nil {
			return err
		}
		if err := CheckAgentConfigText(f.Text); err != nil {
			return fmt.Errorf("agent config: file %d: %w", i, err)
		}
	}
	for i, l := range c.Links {
		if err := check("link", i, l); err != nil {
			return err
		}
	}
	return nil
}

// SpliceAgentConfig returns the text old of an instruction file with text as
// the section of the configuration of the user. The rules are those of
// SpliceKitProfile.
func SpliceAgentConfig(old []byte, text string) ([]byte, error) {
	return spliceSection(old, AgentConfigBegin, AgentConfigEnd, text)
}

// RemoveAgentConfig returns the text old of an instruction file without the
// section that SpliceAgentConfig put in it, and tells if there was one. It
// also removes the empty line that SpliceAgentConfig put before a section at
// the end of the text.
func RemoveAgentConfig(old []byte) ([]byte, bool) {
	begin, end, found := findSection(old, AgentConfigBegin, AgentConfigEnd)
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
