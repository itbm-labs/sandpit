// Package displaytest is a fake VNC server for tests. It speaks RFB 3.8
// with security type None (or VNC authentication when a password is set),
// and answers each FramebufferUpdateRequest with the full screen in one
// colour, in the Raw encoding and the pixel format of the client.
package displaytest

import (
	"encoding/binary"
	"errors"
	"image/color"
	"io"
	"net"
	"sync"

	"github.com/itbm-labs/sandpit/internal/display"
)

// Server is a fake VNC server.
type Server struct {
	// Width and Height are the screen size. Zero means 800x600.
	Width, Height int
	// Colour is the colour of the screen.
	Colour color.RGBA
	// Password turns on VNC authentication. Empty means security type
	// None.
	Password string
	// Name is the desktop name. Empty means "sandpit".
	Name string

	mu      sync.Mutex
	clients int
}

// Clients returns the number of connections that finished the handshake.
func (s *Server) Clients() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clients
}

// Serve serves one connection until the client closes it or an error
// comes. It closes the connection.
func (s *Server) Serve(conn net.Conn) error {
	defer conn.Close()
	if err := s.handshake(conn); err != nil {
		return err
	}
	s.mu.Lock()
	s.clients++
	s.mu.Unlock()
	w, h := s.size()
	format := []byte{32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0}
	name := s.Name
	if name == "" {
		name = "sandpit"
	}
	var shared [1]byte
	if _, err := io.ReadFull(conn, shared[:]); err != nil {
		return err
	}
	init := make([]byte, 0, 24+len(name))
	init = binary.BigEndian.AppendUint16(init, uint16(w))
	init = binary.BigEndian.AppendUint16(init, uint16(h))
	init = append(init, format...)
	init = binary.BigEndian.AppendUint32(init, uint32(len(name)))
	init = append(init, name...)
	if _, err := conn.Write(init); err != nil {
		return err
	}
	bpp, bigEndian, shifts := 32, false, [3]uint8{16, 8, 0}
	for {
		var t [1]byte
		if _, err := io.ReadFull(conn, t[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		switch t[0] {
		case 0: // SetPixelFormat
			var b [19]byte
			if _, err := io.ReadFull(conn, b[:]); err != nil {
				return err
			}
			pf := b[3:]
			bpp, bigEndian = int(pf[0]), pf[2] != 0
			shifts = [3]uint8{pf[10], pf[11], pf[12]}
			if bpp != 32 && bpp != 16 && bpp != 8 {
				return errors.New("displaytest: unsupported pixel format")
			}
		case 2: // SetEncodings
			var b [3]byte
			if _, err := io.ReadFull(conn, b[:]); err != nil {
				return err
			}
			n := int64(binary.BigEndian.Uint16(b[1:3]))
			if _, err := io.CopyN(io.Discard, conn, n*4); err != nil {
				return err
			}
		case 3: // FramebufferUpdateRequest
			var b [9]byte
			if _, err := io.ReadFull(conn, b[:]); err != nil {
				return err
			}
			if err := s.writeUpdate(conn, w, h, bpp, bigEndian, shifts); err != nil {
				return err
			}
		case 4: // KeyEvent
			if _, err := io.CopyN(io.Discard, conn, 7); err != nil {
				return err
			}
		case 5: // PointerEvent
			if _, err := io.CopyN(io.Discard, conn, 5); err != nil {
				return err
			}
		case 6: // ClientCutText
			var b [7]byte
			if _, err := io.ReadFull(conn, b[:]); err != nil {
				return err
			}
			n := binary.BigEndian.Uint32(b[3:7])
			if n > 1<<20 {
				return errors.New("displaytest: clipboard text too long")
			}
			if _, err := io.CopyN(io.Discard, conn, int64(n)); err != nil {
				return err
			}
		default:
			return errors.New("displaytest: unknown client message")
		}
	}
}

func (s *Server) size() (int, int) {
	if s.Width == 0 || s.Height == 0 {
		return 800, 600
	}
	return s.Width, s.Height
}

// handshake runs the server side of the RFB 3.8 handshake.
func (s *Server) handshake(conn net.Conn) error {
	if _, err := io.WriteString(conn, "RFB 003.008\n"); err != nil {
		return err
	}
	var v [12]byte
	if _, err := io.ReadFull(conn, v[:]); err != nil {
		return err
	}
	if s.Password != "" {
		if _, err := conn.Write([]byte{1, display.SecurityVNCAuth}); err != nil {
			return err
		}
		var t [1]byte
		if _, err := io.ReadFull(conn, t[:]); err != nil {
			return err
		}
		var challenge [16]byte
		for i := range challenge {
			challenge[i] = byte(i * 7)
		}
		if _, err := conn.Write(challenge[:]); err != nil {
			return err
		}
		var resp [16]byte
		if _, err := io.ReadFull(conn, resp[:]); err != nil {
			return err
		}
		if resp != display.VNCResponse(s.Password, challenge) {
			_, _ = conn.Write([]byte{0, 0, 0, 1, 0, 0, 0, 0})
			return display.ErrAuth
		}
		_, err := conn.Write([]byte{0, 0, 0, 0})
		return err
	}
	if _, err := conn.Write([]byte{1, display.SecurityNone}); err != nil {
		return err
	}
	var t [1]byte
	if _, err := io.ReadFull(conn, t[:]); err != nil {
		return err
	}
	if t[0] != display.SecurityNone {
		return display.ErrSecurity
	}
	_, err := conn.Write([]byte{0, 0, 0, 0})
	return err
}

// writeUpdate writes one FramebufferUpdate with the full screen in the
// Raw encoding.
func (s *Server) writeUpdate(w io.Writer, width, height, bpp int, bigEndian bool, shifts [3]uint8) error {
	hdr := []byte{0, 0, 0, 1}
	hdr = binary.BigEndian.AppendUint16(hdr, 0)
	hdr = binary.BigEndian.AppendUint16(hdr, 0)
	hdr = binary.BigEndian.AppendUint16(hdr, uint16(width))
	hdr = binary.BigEndian.AppendUint16(hdr, uint16(height))
	hdr = binary.BigEndian.AppendUint32(hdr, 0)
	if _, err := w.Write(hdr); err != nil {
		return err
	}
	pixel := uint32(s.Colour.R)<<shifts[0] | uint32(s.Colour.G)<<shifts[1] | uint32(s.Colour.B)<<shifts[2]
	size := bpp / 8
	px := make([]byte, size)
	switch size {
	case 4:
		if bigEndian {
			binary.BigEndian.PutUint32(px, pixel)
		} else {
			binary.LittleEndian.PutUint32(px, pixel)
		}
	case 2:
		if bigEndian {
			binary.BigEndian.PutUint16(px, uint16(pixel))
		} else {
			binary.LittleEndian.PutUint16(px, uint16(pixel))
		}
	default:
		px[0] = byte(pixel)
	}
	row := make([]byte, 0, width*size)
	for range width {
		row = append(row, px...)
	}
	for range height {
		if _, err := w.Write(row); err != nil {
			return err
		}
	}
	return nil
}

// Listen serves each connection of l in its own goroutine until l is
// closed.
func (s *Server) Listen(l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go func() { _ = s.Serve(c) }()
	}
}
