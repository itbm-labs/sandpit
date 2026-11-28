package templates

import "context"

// This file holds the stubs of the implementation. Replace each stub.

type store struct{}

func open(string, Unpacker) (*Store, error) { panic("unimplemented") }
func (s *store) pull(context.Context, string, func(string)) (*Template, error) {
	panic("unimplemented")
}
func (s *store) get(string) (*Template, error)          { panic("unimplemented") }
func (s *store) list() []*Template                      { panic("unimplemented") }
func (s *store) remove(string, func(string) bool) error { panic("unimplemented") }
func (s *store) gc(func(string) bool) (int64, error)    { panic("unimplemented") }
func (s *store) usage() int64                           { panic("unimplemented") }
