package sniff

import (
	"bufio"
	"time"
)

// This file holds the stubs of the implementation. Replace each stub.

func sniff(*bufio.Reader, func(time.Time) error, time.Duration) Result { panic("unimplemented") }
func parseClientHello([]byte) (string, bool)                           { panic("unimplemented") }
func parseHTTPHead([]byte) (string, string, string, bool)              { panic("unimplemented") }
