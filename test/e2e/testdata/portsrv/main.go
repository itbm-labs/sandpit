// Command portsrv is a TCP server for the port publishing tests of the e2e
// suite. The tests copy it into a sandbox and start it with sandpit exec.
//
// Usage:
//
//	portsrv [-ready FILE] [-log FILE] MODE=ADDR...
//	portsrv -probe-ipv6
//
// Each MODE=ADDR argument opens one listener, for example
// echo=127.0.0.1:3000 or echo=[::1]:3001. The modes are:
//
//   - echo: send back all data. At the end of the input, close the write
//     side.
//   - sink: read all data. At the end of the input, write one line with
//     the number of bytes and the SHA-256 of the data, then close. The
//     line comes after the half-close of the client.
//   - greet: write the line "hello" and close the write side first. Then
//     read all data, and add a line with the number of bytes and the
//     SHA-256 of the data to the -log file. This checks the half-close in
//     the other direction.
//
// When all listeners are open, portsrv makes the -ready file. The tests
// wait for this file.
//
// -probe-ipv6 tells if the guest has an IPv6 loopback address. The exit
// code is 0 when portsrv can listen on [::1], and 3 when it cannot.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
)

// exitNoIPv6 is the exit code of -probe-ipv6 when the guest has no IPv6
// loopback address.
const exitNoIPv6 = 3

func main() {
	ready := flag.String("ready", "", "make this file when all listeners are open")
	logFile := flag.String("log", "", "the file for the lines of the greet mode")
	probe := flag.Bool("probe-ipv6", false, "exit with code 0 when the guest can listen on [::1], else 3")
	flag.Parse()

	if *probe {
		ln, err := net.Listen("tcp6", "[::1]:0")
		if err != nil {
			fmt.Fprintf(os.Stderr, "portsrv: no IPv6 loopback address: %v\n", err)
			os.Exit(exitNoIPv6)
		}
		ln.Close()
		return
	}
	if flag.NArg() == 0 {
		fail(errors.New("give one or more MODE=ADDR arguments, for example echo=127.0.0.1:3000"))
	}
	s := &server{logFile: *logFile}
	for _, arg := range flag.Args() {
		mode, addr, ok := strings.Cut(arg, "=")
		if !ok {
			fail(fmt.Errorf("%q is not MODE=ADDR", arg))
		}
		handle, err := s.handler(mode)
		if err != nil {
			fail(err)
		}
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			fail(err)
		}
		go serve(ln, handle)
	}
	if *ready != "" {
		if err := os.WriteFile(*ready, nil, 0o644); err != nil {
			fail(err)
		}
	}
	select {}
}

func fail(err error) {
	fmt.Fprintf(os.Stderr, "portsrv: %v\n", err)
	os.Exit(2)
}

// server has the state that the connections share.
type server struct {
	logFile string
	mu      sync.Mutex
}

// handler returns the function that serves a connection of mode.
func (s *server) handler(mode string) (func(*net.TCPConn), error) {
	switch mode {
	case "echo":
		return echo, nil
	case "sink":
		return sink, nil
	case "greet":
		if s.logFile == "" {
			return nil, errors.New("the greet mode needs -log")
		}
		return s.greet, nil
	}
	return nil, fmt.Errorf("unknown mode %q: use echo, sink or greet", mode)
}

// serve accepts the connections of ln until it fails.
func serve(ln net.Listener, handle func(*net.TCPConn)) {
	for {
		c, err := ln.Accept()
		if err != nil {
			fail(err)
		}
		go func() {
			defer c.Close()
			handle(c.(*net.TCPConn))
		}()
	}
}

func echo(c *net.TCPConn) {
	if _, err := io.Copy(c, c); err != nil {
		return
	}
	_ = c.CloseWrite()
}

// digest reads r to the end and returns the line "N HEX".
func digest(r io.Reader) (string, error) {
	h := sha256.New()
	n, err := io.Copy(h, r)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d %s\n", n, hex.EncodeToString(h.Sum(nil))), nil
}

func sink(c *net.TCPConn) {
	line, err := digest(c)
	if err != nil {
		return
	}
	_, _ = io.WriteString(c, line)
}

func (s *server) greet(c *net.TCPConn) {
	if _, err := io.WriteString(c, "hello\n"); err != nil {
		return
	}
	if err := c.CloseWrite(); err != nil {
		return
	}
	line, err := digest(c)
	if err != nil {
		line = "error " + err.Error() + "\n"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.OpenFile(s.logFile, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = io.WriteString(f, line)
}
