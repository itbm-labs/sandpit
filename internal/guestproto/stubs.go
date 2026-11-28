package guestproto

import (
	"io"
	"net"
)

// This file holds the stubs of the implementation. Replace each stub.

type client struct{}

func writeFrame(io.Writer, []byte) error            { panic("unimplemented") }
func readFrame(io.Reader) ([]byte, error)           { panic("unimplemented") }
func writeJSON(io.Writer, any) error                { panic("unimplemented") }
func readJSON(io.Reader, any) error                 { panic("unimplemented") }
func writeTyped(io.Writer, byte, []byte) error      { panic("unimplemented") }
func readTyped(io.Reader) (byte, []byte, error)     { panic("unimplemented") }
func newClient(net.Conn) (*Client, Response, error) { panic("unimplemented") }
func (c *client) call(Request) (Response, error)    { panic("unimplemented") }
func (c *client) stream(Request) (net.Conn, Response, error) {
	panic("unimplemented")
}
func (c *client) close() error          { panic("unimplemented") }
func (c *client) done() <-chan struct{} { panic("unimplemented") }
func serve(net.Conn, Handler) error     { panic("unimplemented") }
