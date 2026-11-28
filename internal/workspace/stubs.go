package workspace

import "context"

// This file holds the stubs of the implementation. Replace each stub.

type guard struct{}

func inspect(string) (Info, error)                                   { panic("unimplemented") }
func check(context.Context, string, []string, int) []Warning         { panic("unimplemented") }
func createWorktree(context.Context, string, string) (string, error) { panic("unimplemented") }
func gitIdentity(context.Context) (string, string)                   { panic("unimplemented") }
func newGitGuard([]string, func(Alert)) (*GitGuard, error)           { panic("unimplemented") }
func (g *guard) run(context.Context) error                           { panic("unimplemented") }
func dangerousKeys([]byte) []string                                  { panic("unimplemented") }
