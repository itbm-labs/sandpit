package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestFakeDisplay(t *testing.T) {
	c := startFake(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	sb, err := c.GetSandbox(ctx, "claude-my-app")
	if err != nil {
		t.Fatal(err)
	}
	if sb.Display == nil || sb.Display.Width != demoDisplayWidth || sb.Display.Height != demoDisplayHeight {
		t.Fatalf("display = %+v", sb.Display)
	}
	st, err := c.SandboxDisplay(ctx, "claude-my-app")
	if err != nil || st.State != api.SandboxDisplayStateReady {
		t.Fatalf("status = %+v, %v", st, err)
	}
	conn, err := c.DialDisplay(ctx, "claude-my-app")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := display.ClientHandshake(conn, ""); err != nil {
		t.Fatal(err)
	}
	si, err := display.ClientInit(conn, true)
	if err != nil {
		t.Fatal(err)
	}
	if si.Width != demoDisplayWidth || si.Height != demoDisplayHeight || si.Name != "claude-my-app:99 (demo)" {
		t.Fatalf("server init = %+v", si)
	}
	img, err := display.Snapshot(conn, si)
	if err != nil {
		t.Fatal(err)
	}
	if p := img.RGBAAt(2, 2); [3]byte{p.R, p.G, p.B} != demoBackground {
		t.Errorf("pixel (2,2) = %v, want the background %v", p, demoBackground)
	}
	s := newDemoScreen(demoDisplayWidth, demoDisplayHeight, "")
	tx, ty := s.win.x+4, s.win.y+4
	if p := img.RGBAAt(tx, ty); [3]byte{p.R, p.G, p.B} != demoTitleBar {
		t.Errorf("pixel of the title bar = %v", p)
	}

	// An incremental request waits until a key changes the screen.
	full := rect{0, 0, demoDisplayWidth, demoDisplayHeight}
	if _, err := conn.Write(updateRequest(true, full)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(keyEvent('a', true)); err != nil {
		t.Fatal(err)
	}
	r, data := readUpdate(t, conn)
	cell := s.cell()
	if r.intersect(rect{cell.x, cell.y, cell.w, cell.h}).empty() {
		t.Errorf("update %+v does not cover the first cell %+v", r, cell)
	}
	if len(data) != r.w*r.h*4 {
		t.Errorf("update has %d bytes for %+v", len(data), r)
	}
}

func updateRequest(incremental bool, r rect) []byte {
	b := []byte{3, 0}
	if incremental {
		b[1] = 1
	}
	for _, v := range []int{r.x, r.y, r.w, r.h} {
		b = binary.BigEndian.AppendUint16(b, uint16(v))
	}
	return b
}

func keyEvent(keysym uint32, down bool) []byte {
	b := []byte{4, 0, 0, 0}
	if down {
		b[1] = 1
	}
	return binary.BigEndian.AppendUint32(b, keysym)
}

// readUpdate reads a FramebufferUpdate with one Raw rectangle of 32-bit
// pixels.
func readUpdate(t *testing.T, r io.Reader) (rect, []byte) {
	t.Helper()
	var h [16]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		t.Fatal(err)
	}
	if h[0] != 0 || binary.BigEndian.Uint16(h[2:]) != 1 || binary.BigEndian.Uint32(h[12:]) != 0 {
		t.Fatalf("update header % x", h)
	}
	rc := rect{int(binary.BigEndian.Uint16(h[4:])), int(binary.BigEndian.Uint16(h[6:])), int(binary.BigEndian.Uint16(h[8:])), int(binary.BigEndian.Uint16(h[10:]))}
	data := make([]byte, rc.w*rc.h*4)
	if _, err := io.ReadFull(r, data); err != nil {
		t.Fatal(err)
	}
	return rc, data
}

// pipeScreen runs serveDemoDisplay on one end of a pipe and returns the
// other end after the handshake.
func pipeScreen(t *testing.T, width, height int) net.Conn {
	t.Helper()
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- serveDemoDisplay(width, height, "demo", b); b.Close() }()
	t.Cleanup(func() {
		a.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("the demo display did not stop")
		}
	})
	_ = a.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := display.ClientHandshake(a, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := display.ClientInit(a, true); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestDemoDisplayIncremental(t *testing.T) {
	c := pipeScreen(t, 200, 160)
	full := rect{0, 0, 200, 160}
	// A full request gets an answer at once.
	if _, err := c.Write(updateRequest(false, full)); err != nil {
		t.Fatal(err)
	}
	if r, _ := readUpdate(t, c); r != full {
		t.Errorf("full update = %+v", r)
	}
	// An incremental request gets no answer while the screen stays the
	// same. A key release changes nothing.
	if _, err := c.Write(updateRequest(true, full)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write(keyEvent('a', false)); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	var one [1]byte
	if n, err := c.Read(one[:]); n != 0 || err == nil {
		t.Fatalf("the server sent an update for a screen that did not change: %d, %v", n, err)
	}
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	// A click changes the screen: the update covers the dot.
	if _, err := c.Write([]byte{5, 1, 0, 150, 0, 120}); err != nil {
		t.Fatal(err)
	}
	r, data := readUpdate(t, c)
	if r != (rect{147, 117, 7, 7}) {
		t.Fatalf("click update = %+v", r)
	}
	// Little endian BGRX.
	if !bytes.Equal(data[:3], []byte{demoClick[2], demoClick[1], demoClick[0]}) {
		t.Errorf("click pixel = % x", data[:4])
	}
}

func TestDemoDisplayPixelFormats(t *testing.T) {
	c := pipeScreen(t, 64, 48)
	// 16 bits, big endian, RGB565.
	pf := []byte{0, 0, 0, 0, 16, 16, 1, 1, 0, 31, 0, 63, 0, 31, 11, 5, 0, 0, 0, 0}
	if _, err := c.Write(pf); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write(updateRequest(false, rect{0, 0, 1, 1})); err != nil {
		t.Fatal(err)
	}
	var h [16]byte
	if _, err := io.ReadFull(c, h[:]); err != nil {
		t.Fatal(err)
	}
	var p [2]byte
	if _, err := io.ReadFull(c, p[:]); err != nil {
		t.Fatal(err)
	}
	s := newDemoScreen(64, 48, "")
	px := s.pixel(0, 0)
	want := uint16((int(px[0])*31+127)/255)<<11 | uint16((int(px[1])*63+127)/255)<<5 | uint16((int(px[2])*31+127)/255)
	if got := binary.BigEndian.Uint16(p[:]); got != want {
		t.Errorf("pixel = %#x, want %#x", got, want)
	}
}

func TestDemoDisplayRefusesBadMessages(t *testing.T) {
	for name, msg := range map[string][]byte{
		"unknown type":       {99},
		"bad pixel format":   {0, 0, 0, 0, 24, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0},
		"long clipboard":     {6, 0, 0, 0, 0x7f, 0xff, 0xff, 0xff},
		"no true colour bit": {0, 0, 0, 0, 32, 24, 0, 0, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			s := newDemoScreen(64, 48, "")
			if _, err := s.message(bytes.NewReader(msg)); err == nil {
				t.Error("the message gave no error")
			}
		})
	}
	// A client that is not an RFB client.
	a, b := net.Pipe()
	defer a.Close()
	done := make(chan error, 1)
	go func() { done <- serveDemoDisplay(64, 48, "demo", b) }()
	_ = a.SetDeadline(time.Now().Add(5 * time.Second))
	var v [12]byte
	if _, err := io.ReadFull(a, v[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Write([]byte("HTTP/1.1 200")); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Error("a bad version gave no error")
	}
}

func TestDemoScreenKeys(t *testing.T) {
	s := newDemoScreen(400, 300, "")
	first := s.cell()
	s.key('h', true)
	if s.col != 1 || s.pixel(first.x+2, first.y+3) != demoText {
		t.Errorf("after h: col %d, pixel %v", s.col, s.pixel(first.x+2, first.y+3))
	}
	s.key(0xffe3, true) // Control_L types nothing.
	s.key(' ', true)
	if s.col != 2 {
		t.Errorf("col = %d", s.col)
	}
	s.key(keyBackSpace, true)
	s.key(keyBackSpace, true)
	if s.col != 0 || s.pixel(first.x+2, first.y+3) != demoWindow {
		t.Errorf("after two BackSpace: col %d, pixel %v", s.col, s.pixel(first.x+2, first.y+3))
	}
	s.key(keyReturn, true)
	if s.col != 0 || s.row != 1 {
		t.Errorf("after Return: col %d, row %d", s.col, s.row)
	}
}
