package guestproto

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

// OpAgentConversation asks if the agent has an earlier conversation. The
// request has Find: the files that such a conversation leaves in the home
// folder of the agent user. The guest answers with one Response frame, and
// Response.Found tells if one item of Find matches a file. Feature:
// FeatureAgentConversation.
const OpAgentConversation = "agent.conversation"

// FeatureAgentConversation tells that the guest agent supports
// OpAgentConversation.
const FeatureAgentConversation = "agent-conversation-1"

// Limits of an OpAgentConversation request.
const (
	MaxConversationFinds = 8
	maxConversationGlob  = 1024
	maxConversationParts = 12
	// MaxConversationText is the longest text of an item. The path of a
	// folder is in the texts.
	MaxConversationText = 8192
)

// ConversationFind is one form of the files of a conversation. A regular
// file matches when its path matches Glob and when each other field that is
// set matches too.
type ConversationFind struct {
	// Glob is the path of the file, relative to the home folder. "*" in a
	// name matches each text, also none.
	Glob string `json:"glob"`
	// Equal is the text of the file, with no white space around it.
	Equal string `json:"equal,omitempty"`
	// Contains is a text in the file.
	Contains string `json:"contains,omitempty"`
	// After is a text in the 256 bytes before Contains.
	After string `json:"after,omitempty"`
	// Head limits the search for Contains to the first bytes of the file.
	// Zero means the complete file.
	Head int `json:"head,omitempty"`
	// With is the path of a second regular file, relative to the folder of
	// the first one, in the form of Glob.
	With string `json:"with,omitempty"`
}

// CheckConversationFinds checks the items of an OpAgentConversation request.
func CheckConversationFinds(finds []ConversationFind) error {
	if len(finds) == 0 {
		return errors.New("no conversation files to find")
	}
	if len(finds) > MaxConversationFinds {
		return fmt.Errorf("too many conversation files to find: %d (the limit is %d)", len(finds), MaxConversationFinds)
	}
	for i, f := range finds {
		if err := checkConversationGlob(f.Glob); err != nil {
			return fmt.Errorf("conversation file %d: %w", i+1, err)
		}
		if f.With != "" {
			if err := checkConversationGlob(f.With); err != nil {
				return fmt.Errorf("conversation file %d: the second file: %w", i+1, err)
			}
		}
		if len(f.Equal) > MaxConversationText || len(f.Contains) > MaxConversationText || len(f.After) > MaxConversationText {
			return fmt.Errorf("conversation file %d: a text is too long", i+1)
		}
		if f.After != "" && f.Contains == "" {
			return fmt.Errorf("conversation file %d: after needs contains", i+1)
		}
		if f.Head < 0 {
			return fmt.Errorf("conversation file %d: a bad head size", i+1)
		}
	}
	return nil
}

func checkConversationGlob(g string) error {
	switch {
	case g == "":
		return errors.New("no path")
	case len(g) > maxConversationGlob:
		return errors.New("the path is too long")
	case path.IsAbs(g), path.Clean(g) != g, g == ".", g == "..", strings.HasPrefix(g, "../"):
		return errors.New("the path is not a clean path in the home folder")
	case strings.ContainsAny(g, "\x00\\[?"):
		return errors.New("the path has a character that is not allowed")
	case strings.Count(g, "/") >= maxConversationParts:
		return errors.New("the path has too many folders")
	}
	return nil
}
