package approvals

import (
	"context"

	"github.com/itbm/sandpit/internal/policy"
)

// This file holds the stubs of the implementation. Replace each stub.

type manager struct{}

func newManager(Options) *Manager                                       { panic("unimplemented") }
func (m *manager) ask(context.Context, Request) (policy.Action, string) { panic("unimplemented") }
func (m *manager) list() []Pending                                      { panic("unimplemented") }
func (m *manager) answer(string, Answer) (Pending, error)               { panic("unimplemented") }
