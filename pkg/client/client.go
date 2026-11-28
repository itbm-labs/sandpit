// Package client is the Go SDK of the sandpitd API.
//
// It wraps the generated client in package api with the Unix socket
// transport, and adds helpers for long operations, the attach WebSocket, the
// event stream and file copy.
//
//	c, err := client.New("")              // the default local daemon
//	op, err := c.CreateSandbox(ctx, api.SandboxCreate{Agent: "claude", Workspace: &dir})
//	op, err = c.Wait(ctx, op.Id)
package client

import (
	"errors"
	"fmt"
)

// ErrRemoteHost is returned for an ssh:// or tcp:// host. Remote daemons come
// in phase 4.
var ErrRemoteHost = errors.New("remote daemons (ssh:// and tcp://) come in phase 4")

// Error is an API error.
type Error struct {
	Status  int
	Code    string
	Message string
	Hint    string
}

func (e *Error) Error() string {
	if e.Hint != "" {
		return fmt.Sprintf("%s (%s)", e.Message, e.Hint)
	}
	return e.Message
}
