package sandbox

import (
	"context"
	"io"
	"net"
	"time"
)

// This file holds the stubs of the implementation. Replace each stub.

type manager struct{}

func newManager(context.Context, Options) (*Manager, error) { panic("unimplemented") }
func (m *manager) create(context.Context, CreateRequest) (*Operation, error) {
	panic("unimplemented")
}
func (m *manager) start(context.Context, string) (*Operation, error) { panic("unimplemented") }
func (m *manager) stop(context.Context, string, time.Duration) (*Operation, error) {
	panic("unimplemented")
}
func (m *manager) remove(context.Context, string, bool) (*Operation, error) {
	panic("unimplemented")
}
func (m *manager) get(context.Context, string) (*Sandbox, error) { panic("unimplemented") }
func (m *manager) list(context.Context, ListFilter) []*Sandbox   { panic("unimplemented") }
func (m *manager) operation(string) (*Operation, error)          { panic("unimplemented") }
func (m *manager) exec(context.Context, string, ExecRequest) (*Exec, error) {
	panic("unimplemented")
}
func (m *manager) getExec(context.Context, string) (*Exec, error)   { panic("unimplemented") }
func (m *manager) attach(context.Context, string) (net.Conn, error) { panic("unimplemented") }
func (m *manager) copyFrom(context.Context, string, string, bool) (io.ReadCloser, error) {
	panic("unimplemented")
}
func (m *manager) copyTo(context.Context, string, string, io.Reader) error {
	panic("unimplemented")
}
func (m *manager) pullTemplate(context.Context, string) (*Operation, error) {
	panic("unimplemented")
}
func (m *manager) templates() []TemplateInfo                  { panic("unimplemented") }
func (m *manager) removeTemplate(string) error                { panic("unimplemented") }
func (m *manager) diskUsage(context.Context) (int64, []Usage) { panic("unimplemented") }
func (m *manager) counts() (int, int)                         { panic("unimplemented") }
func (m *manager) close() error                               { panic("unimplemented") }
