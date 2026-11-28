package helperproto

import (
	"io"
	"net"
)

// This file holds the stubs of the implementation. Replace each stub.

type session struct{}

func writeFrame(io.Writer, []byte) error                   { panic("unimplemented") }
func readFrame(io.Reader) ([]byte, error)                  { panic("unimplemented") }
func writeJSON(io.Writer, any) error                       { panic("unimplemented") }
func readJSON(io.Reader, any) error                        { panic("unimplemented") }
func client(net.Conn) (*Session, Hello, error)             { panic("unimplemented") }
func server(net.Conn, Hello) (*Session, error)             { panic("unimplemented") }
func (s *session) accept() (StreamHeader, net.Conn, error) { panic("unimplemented") }
func (s *session) open(StreamHeader) (net.Conn, error)     { panic("unimplemented") }
func (s *session) control(ControlRequest) (ControlResponse, error) {
	panic("unimplemented")
}
func (s *session) close() error          { panic("unimplemented") }
func (s *session) done() <-chan struct{} { panic("unimplemented") }
