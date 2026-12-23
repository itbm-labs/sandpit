// Command hostport is a client for the host port tests of the e2e suite
// (the host-port@1 capability of a kit). The tests put it into a kit
// image. It runs in the sandbox and connects to a host port of the
// sandbox.
//
// Usage:
//
//	hostport tcp ADDR MESSAGE
//	hostport udp ADDR MESSAGE...
//
// The tcp mode connects to ADDR, sends MESSAGE and closes the write side.
// Then it writes all data that comes back to the standard output.
//
// The udp mode sends each MESSAGE as one datagram from one socket. An
// empty MESSAGE sends an empty datagram. After each datagram, it waits
// for one datagram that comes back, and writes it on one line in the form
// "LENGTH TEXT".
//
// The exit code is 0 when all data goes and comes back. It is 1 on an
// error. The error goes to the standard error.
package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"time"
)

// timeout limits the time of one connection, and the time to wait for
// one datagram.
const timeout = 20 * time.Second

func main() {
	if len(os.Args) < 4 {
		fail(errors.New("usage: hostport tcp ADDR MESSAGE, or hostport udp ADDR MESSAGE..."))
	}
	mode, addr, msgs := os.Args[1], os.Args[2], os.Args[3:]
	var err error
	switch mode {
	case "tcp":
		if len(msgs) != 1 {
			fail(errors.New("the tcp mode takes one MESSAGE"))
		}
		err = sendTCP(addr, msgs[0])
	case "udp":
		err = sendUDP(addr, msgs)
	default:
		err = fmt.Errorf("the mode %q is not tcp or udp", mode)
	}
	if err != nil {
		fail(err)
	}
}

// sendTCP sends msg to addr, closes the write side, and copies the answer
// to the standard output.
func sendTCP(addr, msg string) error {
	c, err := net.DialTimeout("tcp4", addr, timeout)
	if err != nil {
		return err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(timeout))
	if _, err := io.WriteString(c, msg); err != nil {
		return fmt.Errorf("write: %w", err)
	}
	if err := c.(*net.TCPConn).CloseWrite(); err != nil {
		return fmt.Errorf("close the write side: %w", err)
	}
	if _, err := io.Copy(os.Stdout, c); err != nil {
		return fmt.Errorf("read: %w", err)
	}
	return nil
}

// sendUDP sends each message as one datagram to addr from one socket, and
// writes each datagram that comes back.
func sendUDP(addr string, msgs []string) error {
	c, err := net.Dial("udp4", addr)
	if err != nil {
		return err
	}
	defer c.Close()
	buf := make([]byte, 64<<10)
	for i, m := range msgs {
		if _, err := c.Write([]byte(m)); err != nil {
			return fmt.Errorf("send datagram %d: %w", i+1, err)
		}
		_ = c.SetReadDeadline(time.Now().Add(timeout))
		n, err := c.Read(buf)
		if err != nil {
			return fmt.Errorf("receive the answer to datagram %d: %w", i+1, err)
		}
		fmt.Printf("%d %s\n", n, buf[:n])
	}
	return nil
}

func fail(err error) {
	fmt.Fprintf(os.Stderr, "hostport: %v\n", err)
	os.Exit(1)
}
