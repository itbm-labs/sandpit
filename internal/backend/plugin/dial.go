package plugin

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/pkg/driverplugin"
)

// helloTimeout is the time that a helper gets to send its hello.
const helloTimeout = 10 * time.Second

// checkEndpoint checks a path from the plug-in that must be in the folder
// dir: an endpoint socket in the runtime folder of the sandbox, or the
// disk file in its data folder. The path must be absolute and clean, must
// have no control character, and must be below dir (not dir itself). dir
// must be absolute and clean. The error holds no text of the plug-in.
func checkEndpoint(p, dir string) error {
	switch {
	case dir == "" || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir:
		return errors.New("the folder of the sandbox is not an absolute, clean path")
	case p == "" || len(p) > driverplugin.MaxPath:
		return fmt.Errorf("the path is empty or longer than %d bytes", driverplugin.MaxPath)
	case strings.IndexFunc(p, unsafeRune) >= 0:
		return errors.New("the path has a control character")
	case !filepath.IsAbs(p) || filepath.Clean(p) != p:
		return errors.New("the path is not an absolute, clean path")
	}
	rel, err := filepath.Rel(dir, p)
	if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("the path is not in the folder of the sandbox")
	}
	return nil
}

// checkAddr checks the address of the go-plugin handshake of a plug-in
// before the driver connects to it. The address must be a Unix socket in
// the socket folder dir of this start. With allowTCP (Windows, where
// go-plugin has no Unix sockets), it can also be a TCP address on the
// loopback interface. The error holds no text of the plug-in.
func checkAddr(network, address, dir string, allowTCP bool) error {
	switch network {
	case "unix":
		switch {
		case address == "" || len(address) > driverplugin.MaxPath:
			return errors.New("the driver plug-in gave an empty or long socket path")
		case strings.IndexFunc(address, unsafeRune) >= 0:
			return errors.New("the driver plug-in gave a socket path with a control character")
		case !filepath.IsAbs(address) || filepath.Clean(address) != address:
			return errors.New("the driver plug-in gave a socket path that is not an absolute, clean path")
		case dir == "" || filepath.Dir(address) != filepath.Clean(dir):
			return errors.New("the driver plug-in gave a socket that is not in its socket folder")
		}
		return nil
	case "tcp":
		if !allowTCP {
			return errors.New("the driver plug-in gave a TCP address; it must serve on a Unix socket in its socket folder")
		}
		ap, err := netip.ParseAddrPort(address)
		if err != nil || ap.Port() == 0 || ap.Addr().Zone() != "" || !ap.Addr().Unmap().IsLoopback() {
			return errors.New("the driver plug-in gave a TCP address that is not on the loopback interface")
		}
		return nil
	}
	return errors.New("the driver plug-in gave an address of a network type that is not known")
}

// checkHello reads the hello of the helper on conn, and checks the
// sandbox ID and the backend. It returns a connection that gives the
// hello frame again to its reader, so that helperproto.Client reads it.
// It closes conn on an error.
func (d *Driver) checkHello(ctx context.Context, conn net.Conn, id string) (net.Conn, error) {
	deadline := time.Now().Add(helloTimeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = conn.SetReadDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = conn.SetReadDeadline(time.Unix(1, 0)) })
	frame, err := helperproto.ReadFrame(conn)
	if !stop() {
		// The context ended during the read.
		conn.Close()
		return nil, ctx.Err()
	}
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		conn.Close()
		return nil, d.errorf(driverplugin.ErrInvalid, "read the hello of the helper: %v", err)
	}
	var h helperproto.Hello
	if err := json.Unmarshal(frame, &h); err != nil {
		conn.Close()
		return nil, d.errorf(driverplugin.ErrInvalid, "the hello of the helper is not valid JSON")
	}
	if h.SandboxID != id {
		conn.Close()
		return nil, d.errorf(driverplugin.ErrInvalid, "the helper is for sandbox %q, not for sandbox %s", cleanText(h.SandboxID, 64), id)
	}
	if h.Backend != d.p.Name {
		conn.Close()
		return nil, d.errorf(driverplugin.ErrInvalid, "the helper has the backend %q; it must be %q", cleanText(h.Backend, 64), d.p.Name)
	}
	pre := make([]byte, 4+len(frame))
	binary.BigEndian.PutUint32(pre, uint32(len(frame)))
	copy(pre[4:], frame)
	return &helloConn{Conn: conn, pre: bytes.NewReader(pre)}, nil
}

// helloConn is a connection whose first bytes are the hello frame that
// checkHello read.
type helloConn struct {
	net.Conn
	pre *bytes.Reader
}

func (c *helloConn) Read(b []byte) (int, error) {
	if c.pre.Len() > 0 {
		return c.pre.Read(b)
	}
	return c.Conn.Read(b)
}

// CloseWrite closes the write side of the connection, when the
// connection supports it.
func (c *helloConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return errors.New("the connection cannot close its write side")
}

// relParts returns the folders and the file name of the path p below dir.
// checkEndpoint must accept p first.
func relParts(dir, p string) ([]string, error) {
	rel, err := filepath.Rel(dir, p)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(rel, string(filepath.Separator))
	for _, s := range parts {
		if s == "" || s == "." || s == ".." {
			return nil, errors.New("the path is not in the folder of the sandbox")
		}
	}
	return parts, nil
}
