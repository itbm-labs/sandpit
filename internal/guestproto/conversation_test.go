package guestproto

import (
	"strings"
	"testing"
)

func TestCheckConversationFinds(t *testing.T) {
	good := ConversationFind{Glob: ".codex/sessions/*/*/*/rollout-*.jsonl", Contains: "x", After: "y", Head: 10, With: "chats/session-*"}
	if err := CheckConversationFinds([]ConversationFind{good}); err != nil {
		t.Errorf("a good item: %v", err)
	}
	edit := func(f func(*ConversationFind)) []ConversationFind {
		c := good
		f(&c)
		return []ConversationFind{c}
	}
	for name, finds := range map[string][]ConversationFind{
		"none":           nil,
		"too many":       make([]ConversationFind, MaxConversationFinds+1),
		"no path":        edit(func(f *ConversationFind) { f.Glob = "" }),
		"absolute":       edit(func(f *ConversationFind) { f.Glob = "/etc/passwd" }),
		"parent":         edit(func(f *ConversationFind) { f.Glob = "../x" }),
		"parent inside":  edit(func(f *ConversationFind) { f.Glob = "a/../../x" }),
		"only a parent":  edit(func(f *ConversationFind) { f.Glob = ".." }),
		"home":           edit(func(f *ConversationFind) { f.Glob = "." }),
		"class":          edit(func(f *ConversationFind) { f.Glob = "[a" }),
		"NUL":            edit(func(f *ConversationFind) { f.Glob = "a\x00" }),
		"deep":           edit(func(f *ConversationFind) { f.Glob = strings.Repeat("a/", 20) + "a" }),
		"long":           edit(func(f *ConversationFind) { f.Glob = strings.Repeat("a", 2000) }),
		"second parent":  edit(func(f *ConversationFind) { f.With = "../x" }),
		"long text":      edit(func(f *ConversationFind) { f.Contains = strings.Repeat("a", MaxConversationText+1) }),
		"after alone":    edit(func(f *ConversationFind) { f.Contains = "" }),
		"negative bytes": edit(func(f *ConversationFind) { f.Head = -1 }),
	} {
		if err := CheckConversationFinds(finds); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
