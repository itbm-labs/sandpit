package netstack

import "context"

// This file holds the stubs of the implementation. Replace each stub.

type stack struct{}

func newStack(Options) (*Stack, error)     { panic("unimplemented") }
func (s *stack) run(context.Context) error { panic("unimplemented") }
func (s *stack) stats() Stats              { panic("unimplemented") }
