package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
)

// The demo display: a small RFB (VNC) server for the display of the demo
// sandbox. The Display tab of the app connects to it through the fake
// daemon. It is a test tool, so it is simple:
//
//   - RFB 3.8 with the security type None. It sends only Raw rectangles,
//     in the pixel format that the client asks for (8, 16 or 32 bits for
//     each pixel, true colour).
//   - The screen is a desktop with one window. Each typed character adds a
//     block to the window, Return starts a new line, and each click adds a
//     dot.
//   - An incremental update request waits until the screen changes, as in
//     a real server. The server does not send the same screen again and
//     again, so the client does not poll in a busy loop.
//
// The server reads only the client messages of RFB 3.8, and ends the
// connection on any other message.

// Colours of the demo desktop. The desktop e2e tests read them on the
// canvas of the app.
var (
	demoBackground = [3]byte{0x1f, 0x4e, 0x79}
	demoWindow     = [3]byte{0xf3, 0xf4, 0xf6}
	demoTitleBar   = [3]byte{0x33, 0x40, 0x4d}
	demoText       = [3]byte{0x1d, 0x23, 0x2b}
	demoClick      = [3]byte{0xf0, 0x8a, 0x24}
	demoShadow     = [3]byte{0x14, 0x30, 0x4a}
	demoClose      = [3]byte{0xe0, 0x5a, 0x4f}
)

// maxDemoScreen is the largest side of the demo screen, in pixels.
const maxDemoScreen = 4096

// maxDemoCutText is the longest ClientCutText message that the demo
// server reads. It drops the text.
const maxDemoCutText = 1 << 20

// Keysyms that the demo server reads (X11 keysymdef.h).
const (
	keyReturn    = 0xff0d
	keyBackSpace = 0xff08
)

type rect struct{ x, y, w, h int }

func (r rect) empty() bool { return r.w <= 0 || r.h <= 0 }

func (r rect) clip(width, height int) rect {
	x0, y0 := max(0, min(width, r.x)), max(0, min(height, r.y))
	x1, y1 := max(x0, min(width, r.x+r.w)), max(y0, min(height, r.y+r.h))
	return rect{x0, y0, x1 - x0, y1 - y0}
}

func (r rect) union(o rect) rect {
	x0, y0 := min(r.x, o.x), min(r.y, o.y)
	return rect{x0, y0, max(r.x+r.w, o.x+o.w) - x0, max(r.y+r.h, o.y+o.h) - y0}
}

func (r rect) intersect(o rect) rect {
	x0, y0 := max(r.x, o.x), max(r.y, o.y)
	x1, y1 := min(r.x+r.w, o.x+o.w), min(r.y+r.h, o.y+o.h)
	if x1 <= x0 || y1 <= y0 {
		return rect{}
	}
	return rect{x0, y0, x1 - x0, y1 - y0}
}

// pixelFormat is the pixel format of the client: true colour only.
type pixelFormat struct {
	bpp                       int
	bigEndian                 bool
	redMax, greenMax, blueMax int
	redShift, greenShift      uint
	blueShift                 uint
}

var demoFormat = pixelFormat{bpp: 32, redMax: 255, greenMax: 255, blueMax: 255, redShift: 16, greenShift: 8}

// demoScreen is the screen of one connection.
type demoScreen struct {
	width, height int
	name          string
	fb            []byte // 3 bytes for each pixel
	win           rect
	col, row      int
	buttons       byte
	pf            pixelFormat
	pending       *rect // a waiting incremental request
	dirty         *rect // the part of the screen that changed since the last update
}

func newDemoScreen(width, height int, name string) *demoScreen {
	width = max(1, min(maxDemoScreen, width))
	height = max(1, min(maxDemoScreen, height))
	s := &demoScreen{width: width, height: height, name: name, fb: make([]byte, width*height*3), pf: demoFormat}
	s.win = rect{width * 8 / 100, height * 10 / 100, width * 60 / 100, height * 55 / 100}
	// The desktop is a vertical gradient from the background colour to a
	// darker colour.
	for y := range height {
		k := 1 - 0.35*float64(y)/float64(height)
		shade := func(v byte) byte { return byte(math.Round(float64(v) * k)) }
		c := [3]byte{shade(demoBackground[0]), shade(demoBackground[1]), shade(demoBackground[2])}
		for x := range width {
			s.set(x, y, c)
		}
	}
	w := s.win
	s.fill(rect{w.x + 6, w.y + 6, w.w, w.h}, demoShadow)
	s.fill(w, demoWindow)
	s.fill(rect{w.x, w.y, w.w, 24}, demoTitleBar)
	s.fill(rect{w.x + w.w - 20, w.y + 7, 10, 10}, demoClose)
	s.dirty = nil
	return s
}

func (s *demoScreen) set(x, y int, c [3]byte) {
	i := (y*s.width + x) * 3
	copy(s.fb[i:i+3], c[:])
}

// pixel returns the colour of a pixel.
func (s *demoScreen) pixel(x, y int) [3]byte {
	i := (y*s.width + x) * 3
	return [3]byte{s.fb[i], s.fb[i+1], s.fb[i+2]}
}

func (s *demoScreen) fill(r rect, c [3]byte) {
	r = r.clip(s.width, s.height)
	if r.empty() {
		return
	}
	for y := r.y; y < r.y+r.h; y++ {
		for x := r.x; x < r.x+r.w; x++ {
			s.set(x, y, c)
		}
	}
	if s.dirty == nil {
		s.dirty = &r
	} else {
		u := s.dirty.union(r)
		s.dirty = &u
	}
}

func (s *demoScreen) cell() rect {
	return rect{s.win.x + 12 + s.col*10, s.win.y + 34 + s.row*16, 10, 16}
}

func (s *demoScreen) key(keysym uint32, down bool) {
	if !down {
		return
	}
	cols := max(1, (s.win.w-24)/10)
	rows := max(1, (s.win.h-44)/16)
	switch {
	case keysym == keyReturn:
		s.col, s.row = 0, (s.row+1)%rows
		return
	case keysym == keyBackSpace:
		if s.col > 0 {
			s.col--
			s.fill(s.cell(), demoWindow)
		}
		return
	case !(keysym >= 0x20 && keysym <= 0xff) && !(keysym >= 0x01000100 && keysym <= 0x0110ffff):
		// Only keys that type a character: Latin-1 and Unicode keysyms.
		return
	}
	if keysym != 0x20 {
		c := s.cell()
		s.fill(rect{c.x + 1, c.y + 2, 7, 11}, demoText)
	}
	s.col++
	if s.col >= cols {
		s.col, s.row = 0, (s.row+1)%rows
	}
}

func (s *demoScreen) pointer(mask byte, x, y int) {
	pressed := mask&1 != 0 && s.buttons&1 == 0
	s.buttons = mask
	if pressed {
		s.fill(rect{x - 3, y - 3, 7, 7}, demoClick)
	}
}

func (s *demoScreen) encode(c [3]byte) uint32 {
	scale := func(v byte, m int) uint32 { return uint32((int(v)*m + 127) / 255) }
	f := s.pf
	return scale(c[0], f.redMax)<<f.redShift | scale(c[1], f.greenMax)<<f.greenShift | scale(c[2], f.blueMax)<<f.blueShift
}

// update returns a FramebufferUpdate message with one Raw rectangle.
func (s *demoScreen) update(r rect) []byte {
	n := s.pf.bpp / 8
	out := make([]byte, 16, 16+r.w*r.h*n)
	binary.BigEndian.PutUint16(out[2:], 1)
	binary.BigEndian.PutUint16(out[4:], uint16(r.x))
	binary.BigEndian.PutUint16(out[6:], uint16(r.y))
	binary.BigEndian.PutUint16(out[8:], uint16(r.w))
	binary.BigEndian.PutUint16(out[10:], uint16(r.h))
	var order binary.AppendByteOrder = binary.LittleEndian
	if s.pf.bigEndian {
		order = binary.BigEndian
	}
	for y := r.y; y < r.y+r.h; y++ {
		for x := r.x; x < r.x+r.w; x++ {
			p := s.encode(s.pixel(x, y))
			switch n {
			case 4:
				out = order.AppendUint32(out, p)
			case 2:
				out = order.AppendUint16(out, uint16(p))
			default:
				out = append(out, byte(p))
			}
		}
	}
	return out
}

// flush answers a waiting incremental request when the screen changed. It
// returns nil when there is nothing to send.
func (s *demoScreen) flush() []byte {
	if s.pending == nil || s.dirty == nil {
		return nil
	}
	r := s.pending.intersect(*s.dirty)
	if r.empty() {
		return nil
	}
	s.pending, s.dirty = nil, nil
	return s.update(r)
}

func (s *demoScreen) serverInit() []byte {
	out := make([]byte, 0, 24+len(s.name))
	out = binary.BigEndian.AppendUint16(out, uint16(s.width))
	out = binary.BigEndian.AppendUint16(out, uint16(s.height))
	out = append(out, 32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0)
	out = binary.BigEndian.AppendUint32(out, uint32(len(s.name)))
	return append(out, s.name...)
}

// setFormat reads the pixel format of a SetPixelFormat message (16 bytes).
func (s *demoScreen) setFormat(b []byte) error {
	bpp := int(b[0])
	if (bpp != 8 && bpp != 16 && bpp != 32) || b[3] == 0 {
		return errors.New("the pixel format is not supported")
	}
	f := pixelFormat{
		bpp:       bpp,
		bigEndian: b[2] != 0,
		redMax:    int(binary.BigEndian.Uint16(b[4:])),
		greenMax:  int(binary.BigEndian.Uint16(b[6:])),
		blueMax:   int(binary.BigEndian.Uint16(b[8:])),
		redShift:  uint(b[10] & 31), greenShift: uint(b[11] & 31), blueShift: uint(b[12] & 31),
	}
	s.pf = f
	return nil
}

// serveDemoDisplay serves one display connection of the fake daemon. It
// returns when the client closes the connection or sends a message that
// is not valid. The fake closes the connection.
func serveDemoDisplay(width, height int, name string, c net.Conn) error {
	s := newDemoScreen(width, height, name)
	if _, err := io.WriteString(c, "RFB 003.008\n"); err != nil {
		return err
	}
	var version [12]byte
	if _, err := io.ReadFull(c, version[:]); err != nil {
		return err
	}
	if string(version[:4]) != "RFB " {
		return errors.New("the client did not send an RFB version")
	}
	// One security type: None.
	if _, err := c.Write([]byte{1, 1}); err != nil {
		return err
	}
	var b [1]byte
	if _, err := io.ReadFull(c, b[:]); err != nil {
		return err
	}
	if b[0] != 1 {
		return fmt.Errorf("the client chose the security type %d", b[0])
	}
	if _, err := c.Write([]byte{0, 0, 0, 0}); err != nil {
		return err
	}
	// ClientInit: the shared flag.
	if _, err := io.ReadFull(c, b[:]); err != nil {
		return err
	}
	if _, err := c.Write(s.serverInit()); err != nil {
		return err
	}
	for {
		out, err := s.message(c)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if out != nil {
			if _, err := c.Write(out); err != nil {
				return err
			}
		}
	}
}

// message reads one client message and returns the update to send, or nil.
func (s *demoScreen) message(r io.Reader) ([]byte, error) {
	var t [1]byte
	if _, err := io.ReadFull(r, t[:]); err != nil {
		return nil, err
	}
	switch t[0] {
	case 0: // SetPixelFormat
		var b [19]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return nil, err
		}
		return nil, s.setFormat(b[3:])
	case 2: // SetEncodings: the server sends Raw rectangles only.
		var b [3]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return nil, err
		}
		_, err := io.CopyN(io.Discard, r, 4*int64(binary.BigEndian.Uint16(b[1:])))
		return nil, err
	case 3: // FramebufferUpdateRequest
		var b [9]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return nil, err
		}
		req := rect{
			int(binary.BigEndian.Uint16(b[1:])), int(binary.BigEndian.Uint16(b[3:])),
			int(binary.BigEndian.Uint16(b[5:])), int(binary.BigEndian.Uint16(b[7:])),
		}.clip(s.width, s.height)
		if b[0] == 0 {
			return s.update(req), nil
		}
		s.pending = &req
		return s.flush(), nil
	case 4: // KeyEvent
		var b [7]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return nil, err
		}
		s.key(binary.BigEndian.Uint32(b[3:]), b[0] != 0)
		return s.flush(), nil
	case 5: // PointerEvent
		var b [5]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return nil, err
		}
		s.pointer(b[0], int(binary.BigEndian.Uint16(b[1:])), int(binary.BigEndian.Uint16(b[3:])))
		return s.flush(), nil
	case 6: // ClientCutText: the server drops the text.
		var b [7]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return nil, err
		}
		n := binary.BigEndian.Uint32(b[3:])
		if n > maxDemoCutText {
			return nil, errors.New("the clipboard text is too long")
		}
		_, err := io.CopyN(io.Discard, r, int64(n))
		return nil, err
	default:
		return nil, fmt.Errorf("unknown client message %d", t[0])
	}
}
