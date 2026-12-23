package bridge

import (
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/desktop/internal/services"
	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

type displayEnv struct {
	fake *clienttest.Server
	set  *services.Set
	h    *DisplayHandler
}

func newDisplayEnv(t *testing.T, mod ...func(*services.Deps)) *displayEnv {
	t.Helper()
	fake := clienttest.New(t)
	fake.AddSandbox(api.Sandbox{Name: "screen", Agent: "claude", Display: &api.DisplaySize{Width: 640, Height: 480}})
	c, err := client.New(fake.Host())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	d := services.Deps{Client: c, Paths: paths.Paths{ConfigDir: dir, DataDir: dir, StateDir: dir, RuntimeDir: dir}}
	for _, m := range mod {
		m(&d)
	}
	set, err := services.New(d)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(set.Displays.CloseAll)
	h := NewDisplayHandler(set.Displays, nil)
	h.OpenTimeout = 5 * time.Second
	return &displayEnv{fake: fake, set: set, h: h}
}

func (e *displayEnv) open(t *testing.T) string {
	t.Helper()
	info, err := e.set.Display.Open(t.Context(), "screen")
	if err != nil {
		t.Fatal(err)
	}
	if info.Stream != services.StreamDisplay {
		t.Errorf("stream = %q", info.Stream)
	}
	return info.SessionID
}

func (e *displayEnv) serve(conn Conn) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.h.Serve(conn)
	}()
	return done
}

// connect opens a display stream for a new session and reads the ready
// frame.
func (e *displayEnv) connect(t *testing.T) (*fakeConn, string, <-chan struct{}) {
	t.Helper()
	id := e.open(t)
	conn := newConn()
	done := e.serve(conn)
	conn.sendJSON(t, DisplayOpenRequest{SessionID: id})
	if b := conn.next(t); !bytes.Equal(b, []byte{DisplayFrameReady}) {
		t.Fatalf("first frame = %q, want the ready frame", b)
	}
	return conn, id, done
}

// pageRFB is the RFB client side of a display stream, as the page has it:
// Write sends input frames, and Read reads the payload of output frames.
type pageRFB struct {
	t    *testing.T
	conn *fakeConn
	buf  []byte
}

func (p *pageRFB) Write(b []byte) (int, error) {
	p.conn.send(encodeFrame(DisplayFrameInput, b))
	return len(b), nil
}

func (p *pageRFB) Read(b []byte) (int, error) {
	for len(p.buf) == 0 {
		select {
		case f := <-p.conn.out:
			if len(f) == 0 {
				p.t.Error("empty frame from the app")
				return 0, io.ErrUnexpectedEOF
			}
			if f[0] != DisplayFrameOutput {
				p.t.Errorf("frame %d during RFB: %q", f[0], f[1:])
				return 0, io.ErrUnexpectedEOF
			}
			if len(f)-1 > MaxDisplayOutputChunk {
				p.t.Errorf("output frame of %d bytes", len(f)-1)
			}
			p.buf = f[1:]
		case <-time.After(10 * time.Second):
			return 0, io.ErrNoProgress
		}
	}
	n := copy(b, p.buf)
	p.buf = p.buf[n:]
	return n, nil
}

// untilDisplay reads frames until one of type typ, and returns the output
// before it and the payload of the last frame.
func (c *fakeConn) untilDisplay(t *testing.T, typ byte) ([]byte, []byte) {
	t.Helper()
	var out []byte
	for {
		b := c.next(t)
		if len(b) == 0 {
			t.Fatal("empty frame from the app")
		}
		if b[0] == typ {
			return out, b[1:]
		}
		if b[0] != DisplayFrameOutput {
			t.Fatalf("unexpected frame %d: %q", b[0], b[1:])
		}
		out = append(out, b[1:]...)
	}
}

func TestDisplayStreamRFB(t *testing.T) {
	e := newDisplayEnv(t)
	conn, id, done := e.connect(t)
	rfb := &pageRFB{t: t, conn: conn}
	if _, err := display.ClientHandshake(rfb, ""); err != nil {
		t.Fatal(err)
	}
	si, err := display.ClientInit(rfb, true)
	if err != nil {
		t.Fatal(err)
	}
	if si.Width != 640 || si.Height != 480 {
		t.Errorf("screen size = %dx%d", si.Width, si.Height)
	}
	img, err := display.Snapshot(rfb, si)
	if err != nil {
		t.Fatal(err)
	}
	// A screen of 640x480 at 4 bytes for each pixel needs more than one
	// output frame.
	if p := img.RGBAAt(639, 479); p.R != clienttest.DisplayColour.R || p.G != clienttest.DisplayColour.G || p.B != clienttest.DisplayColour.B {
		t.Errorf("pixel = %v", p)
	}
	if e.h.Open() != 1 {
		t.Errorf("open streams = %d", e.h.Open())
	}
	// The page closes the stream: the app closes the connection and
	// removes the session.
	conn.Close()
	waitDone(t, done)
	if e.set.Displays.Has(id) || e.h.Open() != 0 {
		t.Error("the session or the stream is still open")
	}
	waitForDisplay(t, func() bool {
		st, err := e.set.Display.Status(t.Context(), "screen")
		return err == nil && st.Viewers == 0
	})
}

// waitForDisplay waits until cond is true, for at most 10 seconds.
func waitForDisplay(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestDisplayStreamInputAndChunks(t *testing.T) {
	e := newDisplayEnv(t)
	big := bytes.Repeat([]byte("0123456789abcdef"), 200<<10/16)
	got := make(chan []byte, 1)
	e.fake.SetDisplayHandler(func(_ string, c net.Conn) {
		buf := make([]byte, 5)
		if _, err := io.ReadFull(c, buf); err != nil {
			got <- nil
			return
		}
		got <- buf
		_, _ = c.Write(big)
	})
	conn, id, done := e.connect(t)
	conn.send(encodeFrame(DisplayFrameInput, []byte("he")))
	conn.send(encodeFrame(DisplayFrameInput, []byte("llo")))
	select {
	case b := <-got:
		if string(b) != "hello" {
			t.Errorf("the VNC server got %q", b)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the VNC server got no input")
	}
	var out []byte
	for len(out) < len(big) {
		b := conn.next(t)
		if b[0] != DisplayFrameOutput || len(b)-1 > MaxDisplayOutputChunk {
			t.Fatalf("frame %d of %d bytes", b[0], len(b)-1)
		}
		out = append(out, b[1:]...)
	}
	if !bytes.Equal(out, big) {
		t.Errorf("got %d bytes, want %d", len(out), len(big))
	}
	// The VNC server ends the connection: the app closes the stream with
	// no error frame.
	waitDone(t, done)
	select {
	case b := <-conn.out:
		t.Errorf("frame after the end: %q", b)
	default:
	}
	if conn.ctx.Err() == nil || e.set.Displays.Has(id) {
		t.Error("the stream or the session is still open")
	}
}

func TestDisplayStreamRefusesUnknownSession(t *testing.T) {
	e := newDisplayEnv(t)
	conn := newConn()
	done := e.serve(conn)
	conn.sendJSON(t, DisplayOpenRequest{SessionID: "display-0123456789abcdef0123456789abcdef"})
	b := conn.next(t)
	if b[0] != FrameError || !strings.Contains(string(b[1:]), "not known") {
		t.Errorf("frame = %q", b)
	}
	waitDone(t, done)
}

func TestDisplayStreamClaimsOnce(t *testing.T) {
	e := newDisplayEnv(t)
	conn, id, done := e.connect(t)
	second := newConn()
	done2 := e.serve(second)
	second.sendJSON(t, DisplayOpenRequest{SessionID: id})
	b := second.next(t)
	if b[0] != FrameError || !strings.Contains(string(b[1:]), "not known") {
		t.Errorf("second stream frame = %q", b)
	}
	waitDone(t, done2)
	if !e.set.Displays.Has(id) {
		t.Error("the refused stream removed the session")
	}
	conn.Close()
	waitDone(t, done)
}

func TestDisplayStreamRefusesBadOpen(t *testing.T) {
	cases := [][]byte{
		[]byte(`{}`),
		[]byte(`{"session_id":""}`),
		[]byte(`{"session_id":"a b"}`),
		[]byte(`{"session_id":"x","extra":1}`),
		[]byte(`{"exec_id":"x"}`),
		[]byte(`not json`),
		[]byte(`{"session_id":"` + strings.Repeat("a", maxSessionID+1) + `"}`),
		append([]byte(`{"session_id":"x"}`), bytes.Repeat([]byte(" "), MaxDisplayOpenFrame)...),
	}
	e := newDisplayEnv(t)
	id := e.open(t)
	for _, frame := range cases {
		conn := newConn()
		done := e.serve(conn)
		conn.send(frame)
		b := conn.next(t)
		if b[0] != FrameError {
			t.Errorf("open frame %.40q: reply %q", frame, b)
		}
		waitDone(t, done)
	}
	if !e.set.Displays.Has(id) {
		t.Error("a bad open frame removed a session")
	}
}

func TestDisplayStreamOpenTimeout(t *testing.T) {
	e := newDisplayEnv(t)
	e.h.OpenTimeout = 50 * time.Millisecond
	conn := newConn()
	start := time.Now()
	done := e.serve(conn)
	waitDone(t, done)
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("Serve waited %v", d)
	}
	if conn.ctx.Err() == nil || e.h.Open() != 0 {
		t.Error("the stream is still open")
	}
}

func TestDisplayStreamBadFrame(t *testing.T) {
	cases := [][]byte{
		{},
		{DisplayFrameInput},
		{DisplayFrameOutput, 'x'},
		{DisplayFrameReady},
		{FrameError, 'x'},
		append([]byte{DisplayFrameInput}, bytes.Repeat([]byte("a"), MaxDisplayInput+1)...),
	}
	for _, frame := range cases {
		e := newDisplayEnv(t)
		conn, id, done := e.connect(t)
		conn.send(frame)
		_, msg := conn.untilDisplay(t, FrameError)
		waitDone(t, done)
		if len(msg) == 0 || e.set.Displays.Has(id) {
			t.Errorf("frame %.20q: error %q, session open %v", frame, msg, e.set.Displays.Has(id))
		}
	}
}

func TestDisplayStreamCloseEndsStream(t *testing.T) {
	e := newDisplayEnv(t)
	conn, id, done := e.connect(t)
	if err := e.set.Display.Close(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	waitDone(t, done)
	if conn.ctx.Err() == nil {
		t.Error("the stream is still open")
	}
	for {
		select {
		case b := <-conn.out:
			if b[0] == FrameError {
				t.Errorf("error frame after Close: %q", b[1:])
			}
			continue
		default:
		}
		break
	}
}

// brokenDisplayDaemon is a daemon that accepts each display connection
// and then sends a WebSocket frame that is not valid.
func brokenDisplayDaemon(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijack", http.StatusInternalServerError)
			return
		}
		c, rw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
			"Sec-WebSocket-Accept: " + base64.StdEncoding.EncodeToString(sum[:]) + "\r\n\r\n")
		_ = rw.Flush()
		time.Sleep(200 * time.Millisecond)
		// Opcode 3 is reserved: the client must fail the connection.
		_, _ = c.Write([]byte{0x83, 0x00})
		time.Sleep(time.Second)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return "unix://" + sock
}

func TestDisplayStreamDaemonError(t *testing.T) {
	host := brokenDisplayDaemon(t)
	c, err := client.New(host)
	if err != nil {
		t.Fatal(err)
	}
	e := newDisplayEnv(t, func(d *services.Deps) { d.Client = c })
	conn, id, done := e.connect(t)
	_, msg := conn.untilDisplay(t, FrameError)
	if !strings.Contains(string(msg), "The display connection failed") {
		t.Errorf("error frame = %q", msg)
	}
	waitDone(t, done)
	if e.set.Displays.Has(id) {
		t.Error("the session is still open")
	}
}

func TestDisplayStreamLimit(t *testing.T) {
	e := newDisplayEnv(t)
	var conns []*fakeConn
	var dones []<-chan struct{}
	for range MaxDisplayStreams {
		c := newConn()
		conns = append(conns, c)
		dones = append(dones, e.serve(c))
	}
	waitForDisplay(t, func() bool { return e.h.Open() == MaxDisplayStreams })
	extra := newConn()
	done := e.serve(extra)
	b := extra.next(t)
	if b[0] != FrameError || !strings.Contains(string(b[1:]), "8 open display streams") {
		t.Errorf("frame = %q", b)
	}
	waitDone(t, done)
	for i, c := range conns {
		c.Close()
		waitDone(t, dones[i])
	}
	if e.h.Open() != 0 {
		t.Errorf("%d streams are open", e.h.Open())
	}
}

func TestDisplayStreamBackPressure(t *testing.T) {
	e := newDisplayEnv(t)
	const total = 16 << 20
	written := make(chan int, 1)
	e.fake.SetDisplayHandler(func(_ string, c net.Conn) {
		chunk := bytes.Repeat([]byte("x"), 64<<10)
		n := 0
		_ = c.SetWriteDeadline(time.Now().Add(500 * time.Millisecond))
		for n < total {
			m, err := c.Write(chunk)
			n += m
			if err != nil {
				break
			}
		}
		written <- n
	})
	id := e.open(t)
	conn := newConn()
	conn.release = make(chan struct{})
	done := e.serve(conn)
	conn.sendJSON(t, DisplayOpenRequest{SessionID: id})
	var n int
	select {
	case n = <-written:
	case <-time.After(10 * time.Second):
		t.Fatal("the VNC server did not stop")
	}
	if n >= total/2 {
		t.Errorf("the VNC server wrote %d bytes while the page took nothing", n)
	}
	conn.Close()
	waitDone(t, done)
}

func TestParseDisplayOpen(t *testing.T) {
	req, err := ParseDisplayOpen([]byte(`{"session_id":"display-0123abcd"}`))
	if err != nil || req.SessionID != "display-0123abcd" {
		t.Errorf("ParseDisplayOpen = %+v, %v", req, err)
	}
	b, _ := json.Marshal(DisplayOpenRequest{SessionID: "display-1"})
	if _, err := ParseDisplayOpen(b); err != nil {
		t.Errorf("marshalled request: %v", err)
	}
	for _, bad := range []string{``, `null`, `[]`, `{"session_id":1}`, `{"session_id":"a\u0000"}`, `{"session_id":"a"} {}`} {
		if _, err := ParseDisplayOpen([]byte(bad)); err == nil {
			t.Errorf("ParseDisplayOpen(%q) worked", bad)
		}
	}
}

func TestDecodeDisplayFrame(t *testing.T) {
	p, err := DecodeDisplayFrame([]byte{DisplayFrameInput, 1, 2, 3})
	if err != nil || !bytes.Equal(p, []byte{1, 2, 3}) {
		t.Errorf("DecodeDisplayFrame = %v, %v", p, err)
	}
	max := append([]byte{DisplayFrameInput}, make([]byte, MaxDisplayInput)...)
	if p, err := DecodeDisplayFrame(max); err != nil || len(p) != MaxDisplayInput {
		t.Errorf("frame of the largest size: %d, %v", len(p), err)
	}
}

func FuzzParseDisplayOpen(f *testing.F) {
	f.Add([]byte(`{"session_id":"display-0123456789abcdef0123456789abcdef"}`))
	f.Add([]byte(`{"session_id":"a","x":1}`))
	f.Add([]byte(`{"session_id":"a"} 1`))
	f.Add([]byte(`{"session_id":"a\u202e"}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		req, err := ParseDisplayOpen(b)
		if err != nil {
			return
		}
		if len(b) > MaxDisplayOpenFrame || len(req.SessionID) > maxSessionID || !validExecID(req.SessionID) {
			t.Fatalf("accepted %q", b)
		}
	})
}

func FuzzDecodeDisplayFrame(f *testing.F) {
	f.Add([]byte{DisplayFrameInput, 3, 0, 0, 0})
	f.Add([]byte{DisplayFrameInput})
	f.Add([]byte{DisplayFrameOutput, 1})
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		p, err := DecodeDisplayFrame(b)
		if err != nil {
			return
		}
		if b[0] != DisplayFrameInput || len(p) == 0 || len(p) > MaxDisplayInput || !bytes.Equal(p, b[1:]) {
			t.Fatalf("accepted a frame of %d bytes with type %d", len(b), b[0])
		}
	})
}
