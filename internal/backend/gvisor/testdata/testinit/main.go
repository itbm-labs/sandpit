// Command testinit is a small guest init for the integration test of the
// gVisor backend. It serves the guest protocol on the agent socket and has
// test operations that use the guest network and the file systems.
//
// Operations (OpExecStart, Argv[0] is the test operation):
//
//	run <argv>...          run a program; User "uid:gid" sets the IDs
//	dial-tcp <addr> <msg>  send msg on TCP and return the reply
//	dns-udp <payload>      send payload to the gateway on UDP port 53
//	dns-tcp <payload>      send payload to the gateway on TCP port 53
//	udp-send <addr>        send one datagram and wait 1 s for a reply
package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/itbm-labs/sandpit/internal/connpass"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

var started = time.Now()

func main() {
	logf("start, pid %d", os.Getpid())
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		s := <-sigs
		logf("signal %v, exit", s)
		os.Exit(0)
	}()
	go reap()
	connsFD := flag.Int(guestproto.ConnsFDFlag, -1, "the file descriptor that gives the connections of the daemon")
	flag.Parse()
	ln, err := connpass.NewListener(*connsFD)
	if err != nil {
		logf("listen: %v", err)
		os.Exit(1)
	}
	for {
		conn, err := ln.Accept()
		if err != nil {
			logf("accept: %v", err)
			os.Exit(1)
		}
		go func() {
			if err := guestproto.Serve(conn, handler{}); err != nil {
				logf("serve: %v", err)
			}
			conn.Close()
		}()
	}
}

func logf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "testinit: "+format+"\n", args...)
}

// reap collects the orphans that PID 1 gets.
func reap() {
	for range time.Tick(time.Second) {
		for {
			var ws syscall.WaitStatus
			pid, err := syscall.Wait4(-1, &ws, syscall.WNOHANG, nil)
			if pid <= 0 || err != nil {
				break
			}
		}
	}
}

type handler struct{}

func (handler) Serve(req guestproto.Request, st net.Conn) {
	defer st.Close()
	resp := answer(req)
	_ = guestproto.WriteJSON(st, resp)
	if req.Op == guestproto.OpShutdown && resp.OK {
		go func() {
			time.Sleep(100 * time.Millisecond)
			logf("shutdown, exit")
			os.Exit(0)
		}()
	}
}

func answer(req guestproto.Request) guestproto.Response {
	switch req.Op {
	case guestproto.OpHello:
		return guestproto.Response{OK: true, Version: guestproto.Version, Agent: "testinit"}
	case guestproto.OpHealth:
		return guestproto.Response{OK: true, Uptime: time.Since(started).Milliseconds()}
	case guestproto.OpShutdown:
		return guestproto.Response{OK: true}
	case guestproto.OpExecStart:
		out, code, err := testOp(req)
		if err != nil {
			return guestproto.Response{OK: false, Error: err.Error()}
		}
		return guestproto.Response{OK: true, Command: out, ExitCode: &code}
	}
	return guestproto.Response{OK: false, Error: "unknown operation " + req.Op}
}

func testOp(req guestproto.Request) (string, int, error) {
	if len(req.Argv) == 0 {
		return "", 0, errors.New("no argv")
	}
	args := req.Argv[1:]
	need := func(n int) error {
		if len(args) != n {
			return fmt.Errorf("%s needs %d arguments", req.Argv[0], n)
		}
		return nil
	}
	gateway := netconf.GatewayIP.String()
	switch req.Argv[0] {
	case "run":
		return run(args, req.User)
	case "dial-tcp":
		if err := need(2); err != nil {
			return "", 0, err
		}
		s, err := dialTCP(args[0], []byte(args[1]), false)
		return s, 0, err
	case "dns-tcp":
		if err := need(1); err != nil {
			return "", 0, err
		}
		s, err := dialTCP(net.JoinHostPort(gateway, "53"), []byte(args[0]), true)
		return s, 0, err
	case "dns-udp":
		if err := need(1); err != nil {
			return "", 0, err
		}
		s, err := sendUDP(net.JoinHostPort(gateway, "53"), []byte(args[0]), 5*time.Second)
		return s, 0, err
	case "udp-send":
		if err := need(1); err != nil {
			return "", 0, err
		}
		s, err := sendUDP(args[0], []byte("x"), time.Second)
		return s, 0, err
	}
	return "", 0, fmt.Errorf("unknown test operation %q", req.Argv[0])
}

func run(argv []string, user string) (string, int, error) {
	if len(argv) == 0 {
		return "", 0, errors.New("run needs a program")
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = os.Environ() // The environment of the OCI spec.
	cmd.Dir = "/"
	if user != "" {
		u, g, ok := strings.Cut(user, ":")
		uid, err1 := strconv.ParseUint(u, 10, 32)
		gid, err2 := strconv.ParseUint(g, 10, 32)
		if !ok || err1 != nil || err2 != nil {
			return "", 0, fmt.Errorf("bad user %q", user)
		}
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}}
	}
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return string(out), ee.ExitCode(), nil
	}
	if err != nil {
		return "", 0, err
	}
	return string(out), 0, nil
}

// dialTCP sends msg and returns the reply. With dns, the message and the
// reply have the 2-byte length of DNS over TCP.
func dialTCP(addr string, msg []byte, dns bool) (string, error) {
	c, err := net.DialTimeout("tcp", addr, 10*time.Second)
	if err != nil {
		return "", err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if dns {
		var l [2]byte
		binary.BigEndian.PutUint16(l[:], uint16(len(msg)))
		msg = append(l[:], msg...)
	}
	if _, err := c.Write(msg); err != nil {
		return "", err
	}
	if dns {
		var l [2]byte
		if _, err := io.ReadFull(c, l[:]); err != nil {
			return "", err
		}
		buf := make([]byte, binary.BigEndian.Uint16(l[:]))
		if _, err := io.ReadFull(c, buf); err != nil {
			return "", err
		}
		return string(buf), nil
	}
	if err := c.(*net.TCPConn).CloseWrite(); err != nil {
		return "", err
	}
	var out bytes.Buffer
	if _, err := io.Copy(&out, io.LimitReader(c, 1<<20)); err != nil {
		return "", err
	}
	return out.String(), nil
}

func sendUDP(addr string, msg []byte, wait time.Duration) (string, error) {
	c, err := net.Dial("udp", addr)
	if err != nil {
		return "", err
	}
	defer c.Close()
	if _, err := c.Write(msg); err != nil {
		return "", err
	}
	_ = c.SetReadDeadline(time.Now().Add(wait))
	buf := make([]byte, 2048)
	n, err := c.Read(buf)
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "timeout", nil
	}
	if err != nil {
		return "", err
	}
	return string(buf[:n]), nil
}
