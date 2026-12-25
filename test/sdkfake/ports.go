package main

import (
	"errors"
	"io"
	"net"

	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// echoPort is the port of each running sandbox of the fake with a server: it
// sends back each byte, also after the end of the data of the client. Each
// other port is closed.
const echoPort = 7

// startEcho starts the server of echoPort on a loopback address of the host.
func startEcho(fake *clienttest.Server) (io.Closer, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	fake.Lock()
	defer fake.Unlock()
	fake.PortDial = func(_ string, port int) (clienttest.PortStream, error) {
		if port != echoPort {
			return nil, errors.New("no server listens on the port")
		}
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			return nil, err
		}
		return c.(*net.TCPConn), nil
	}
	return ln, nil
}
