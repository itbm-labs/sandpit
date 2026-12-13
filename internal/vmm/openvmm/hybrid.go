package openvmm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"strconv"
	"time"
)

// Limits of the hybrid vsock protocol. Variables, so that tests can
// change them.
var (
	// hybridTimeout limits the connect, the CONNECT line and the answer
	// of DialHybrid together.
	hybridTimeout = 5 * time.Second
)

// maxHybridReply is the longest answer of OpenVMM to CONNECT that
// DialHybrid reads, with the newline.
const maxHybridReply = 64

// errHybridRefused tells that OpenVMM did not answer CONNECT with
// "OK <port>". The guest then has no listener on the port, or OpenVMM
// closed the connection.
var errHybridRefused = errors.New("OpenVMM did not accept the vsock connection")

// DialHybrid connects to the vsock port of the guest through the hybrid
// vsock socket base of openvmm.exe (--virtio-vsock-path). It connects to
// the Unix socket base, writes "CONNECT <port>" and a newline, and reads
// the answer of OpenVMM. The answer is "OK", a space, the host side port
// (not the guest port) in decimal digits, and a newline. DialHybrid reads
// at most maxHybridReply bytes, one at a time, so that it does not read
// the first bytes of the guest stream. It accepts no other answer. The
// connect and the answer together must take less than five seconds, and
// ctx can stop them earlier.
//
// The answer is untrusted, so an error does not quote it. On success, the
// connection carries the bytes of the vsock stream, and it has no
// deadline.
func DialHybrid(ctx context.Context, base string, port uint32) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, hybridTimeout)
	defer cancel()
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", base)
	if err != nil {
		return nil, fmt.Errorf("connect to the vsock socket of OpenVMM: %w", err)
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(deadline)
	}
	// A cancel of ctx stops a blocked write or read at once.
	stop := context.AfterFunc(ctx, func() { _ = c.SetDeadline(time.Unix(1, 0)) })
	if _, err := io.WriteString(c, "CONNECT "+strconv.FormatUint(uint64(port), 10)+"\n"); err != nil {
		stop()
		c.Close()
		return nil, fmt.Errorf("send CONNECT %d to OpenVMM: %w", port, err)
	}
	reply, err := readHybridReply(c)
	if err == nil {
		_, err = parseHybridOK(reply)
	}
	if !stop() {
		// ctx ended. The deadline of the connection is in the past, or
		// it will be soon.
		c.Close()
		if err == nil {
			err = context.Cause(ctx)
		}
		return nil, fmt.Errorf("connect to vsock port %d: %w", port, err)
	}
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("connect to vsock port %d: %w", port, err)
	}
	if err := c.SetDeadline(time.Time{}); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// readHybridReply reads the answer of OpenVMM to CONNECT from r, one byte
// at a time, up to and with the first newline. It reads at most
// maxHybridReply bytes. The data after the newline stays in r.
func readHybridReply(r io.Reader) ([]byte, error) {
	buf := make([]byte, 0, maxHybridReply)
	var b [1]byte
	for len(buf) < maxHybridReply {
		n, err := r.Read(b[:])
		if n == 1 {
			buf = append(buf, b[0])
			if b[0] == '\n' {
				return buf, nil
			}
			continue
		}
		if errors.Is(err, io.EOF) {
			return nil, errHybridRefused
		}
		if err != nil {
			return nil, err
		}
	}
	return nil, fmt.Errorf("the answer of OpenVMM to CONNECT has more than %d bytes", maxHybridReply)
}

// parseHybridOK checks the answer of OpenVMM to CONNECT: "OK", one space,
// 1 to 10 decimal digits with a value of at most 2^32-1, and a newline.
// It returns the number, which is the host side port of the connection.
// An answer of another form is errHybridRefused.
func parseHybridOK(b []byte) (uint32, error) {
	if len(b) > maxHybridReply || len(b) < len("OK 0\n") || string(b[:3]) != "OK " || b[len(b)-1] != '\n' {
		return 0, errHybridRefused
	}
	digits := b[3 : len(b)-1]
	if len(digits) > 10 {
		return 0, errHybridRefused
	}
	var v uint64
	for _, c := range digits {
		if c < '0' || c > '9' {
			return 0, errHybridRefused
		}
		v = v*10 + uint64(c-'0')
	}
	if v > math.MaxUint32 {
		return 0, errHybridRefused
	}
	return uint32(v), nil
}
