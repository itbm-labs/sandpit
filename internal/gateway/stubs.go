package gateway

import (
	"context"
	"net"
	"net/http"

	"github.com/itbm/sandpit/internal/helperproto"
)

// This file holds the stubs of the implementation. Replace each stub.

type gw struct{}

func newGateway(Options) (*Gateway, error) { panic("unimplemented") }
func (g *gw) serve(context.Context, *Sandbox, *helperproto.Session) error {
	panic("unimplemented")
}
func (g *gw) handleStream(context.Context, *Sandbox, helperproto.StreamHeader, net.Conn) {
	panic("unimplemented")
}
func (g *gw) forget(string) { panic("unimplemented") }
func blockedPage(string, string, string) (int, http.Header, []byte) {
	panic("unimplemented")
}
