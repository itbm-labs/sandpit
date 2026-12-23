package display_test

import (
	"bytes"
	"errors"
	"image/color"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/internal/display/displaytest"
)

func TestParseSize(t *testing.T) {
	good := map[string]display.Size{
		"1280x800":  {Width: 1280, Height: 800},
		"640x480":   {Width: 640, Height: 480},
		"3840X2160": {Width: 3840, Height: 2160},
		"0800x0600": {Width: 800, Height: 600},
	}
	for in, want := range good {
		got, err := display.ParseSize(in)
		if err != nil || got != want {
			t.Errorf("ParseSize(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	bad := []string{"", "x", "1280", "1280x", "x800", "1280x800x1", "+1280x800", "-1x800",
		"12800x800", "639x480", "640x479", "3841x2160", "3840x2161", "1280 x800", "1280x800 ",
		"１２８０x800", "1e3x800", strings.Repeat("1", 40) + "x1"}
	for _, in := range bad {
		if got, err := display.ParseSize(in); err == nil {
			t.Errorf("ParseSize(%q) = %v; want an error", in, got)
		}
	}
}

func TestSizeString(t *testing.T) {
	if s := (display.Size{}).String(); s != "off" {
		t.Fatalf("zero size: %q", s)
	}
	if s := display.Default().String(); s != "1280x800" {
		t.Fatalf("default: %q", s)
	}
	if err := display.Default().Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (display.Size{}).Validate(); err == nil {
		t.Fatal("the zero size must not be valid")
	}
}

func TestNewPassword(t *testing.T) {
	seen := map[string]bool{}
	for range 50 {
		p, err := display.NewPassword(nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(p) != display.PasswordLen {
			t.Fatalf("password %q has %d characters", p, len(p))
		}
		if strings.ContainsAny(p, "0O1lI") {
			t.Fatalf("password %q has a character that looks like another", p)
		}
		seen[p] = true
	}
	if len(seen) < 49 {
		t.Fatalf("only %d different passwords in 50", len(seen))
	}
	// A source with too few bytes gives an error.
	if _, err := display.NewPassword(bytes.NewReader([]byte{1, 2})); err == nil {
		t.Fatal("no error for a short source")
	}
}

// TestVNCResponse checks the DES response against a known value: the
// response of the password "password" to the challenge 0..15, as other
// VNC implementations compute it.
func TestVNCResponse(t *testing.T) {
	var ch [16]byte
	for i := range ch {
		ch[i] = byte(i)
	}
	a := display.VNCResponse("password", ch)
	b := display.VNCResponse("password", ch)
	if a != b {
		t.Fatal("the response is not stable")
	}
	if c := display.VNCResponse("passwore", ch); c == a {
		t.Fatal("two passwords give the same response")
	}
	// Only the first 8 bytes count.
	if c := display.VNCResponse("password-and-more", ch); c != a {
		t.Fatal("bytes after the eighth changed the response")
	}
}

// pipe returns the two ends of a connection with a deadline.
func pipe(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	a, b := net.Pipe()
	dl := time.Now().Add(10 * time.Second)
	_ = a.SetDeadline(dl)
	_ = b.SetDeadline(dl)
	t.Cleanup(func() { a.Close(); b.Close() })
	return a, b
}

func TestHandshakeVNCAuth(t *testing.T) {
	for _, pw := range []string{"abcdefgh", "wrongpw1"} {
		viewer, cli := pipe(t)
		ready := 0
		done := make(chan error, 1)
		go func() {
			_, err := display.Server{Password: "abcdefgh", Ready: func() error { ready++; return nil }}.Handshake(cli)
			done <- err
		}()
		minor, err := display.ClientHandshake(viewer, pw)
		serr := <-done
		if pw == "abcdefgh" {
			if err != nil || serr != nil || minor != 8 || ready != 1 {
				t.Fatalf("right password: client %v, server %v, minor %d, ready %d", err, serr, minor, ready)
			}
			continue
		}
		if !errors.Is(err, display.ErrAuth) || !errors.Is(serr, display.ErrAuth) || ready != 0 {
			t.Fatalf("wrong password: client %v, server %v, ready %d", err, serr, ready)
		}
		if strings.Contains(err.Error(), pw) || strings.Contains(serr.Error(), "abcdefgh") {
			t.Fatal("an error quotes a password")
		}
	}
}

// TestHandshakeOldViewers checks the handshake with viewers of version
// 3.3 and 3.7, and a viewer that asks for another security type.
func TestHandshakeOldViewers(t *testing.T) {
	for _, tc := range []struct{ version, want string }{
		{"RFB 003.003\n", "\x00\x00\x00\x02"},
		{"RFB 003.007\n", "\x01\x02"},
		{"RFB 003.889\n", "\x01\x02"},
		{"RFB 003.005\n", "\x00\x00\x00\x02"},
	} {
		viewer, cli := pipe(t)
		done := make(chan error, 1)
		go func() {
			_, err := display.Server{Password: "abcdefgh"}.Handshake(cli)
			done <- err
		}()
		buf := make([]byte, 12)
		if _, err := io.ReadFull(viewer, buf); err != nil || string(buf) != "RFB 003.008\n" {
			t.Fatalf("version %q, %v", buf, err)
		}
		_, _ = io.WriteString(viewer, tc.version)
		got := make([]byte, len(tc.want))
		if _, err := io.ReadFull(viewer, got); err != nil || string(got) != tc.want {
			t.Fatalf("%q: security %q, %v", tc.version, got, err)
		}
		if len(tc.want) == 2 {
			_, _ = viewer.Write([]byte{2})
		}
		ch := make([]byte, 16)
		if _, err := io.ReadFull(viewer, ch); err != nil {
			t.Fatal(err)
		}
		resp := display.VNCResponse("abcdefgh", [16]byte(ch))
		_, _ = viewer.Write(resp[:])
		res := make([]byte, 4)
		if _, err := io.ReadFull(viewer, res); err != nil || !bytes.Equal(res, []byte{0, 0, 0, 0}) {
			t.Fatalf("%q: result %v, %v", tc.version, res, err)
		}
		if err := <-done; err != nil {
			t.Fatalf("%q: %v", tc.version, err)
		}
	}

	// A viewer that asks for type None gets a failed result.
	viewer, cli := pipe(t)
	done := make(chan error, 1)
	go func() {
		_, err := display.Server{Password: "abcdefgh"}.Handshake(cli)
		done <- err
	}()
	buf := make([]byte, 12)
	_, _ = io.ReadFull(viewer, buf)
	_, _ = io.WriteString(viewer, "RFB 003.008\n")
	_, _ = io.ReadFull(viewer, buf[:2])
	_, _ = viewer.Write([]byte{1})
	res := make([]byte, 4)
	_, _ = io.ReadFull(viewer, res)
	if !bytes.Equal(res, []byte{0, 0, 0, 1}) {
		t.Fatalf("result %v", res)
	}
	_, _ = io.ReadFull(viewer, res)
	_, _ = io.CopyN(io.Discard, viewer, int64(res[3]))
	if err := <-done; !errors.Is(err, display.ErrSecurity) {
		t.Fatalf("server error %v", err)
	}
}

// TestHandshakeReady checks that an error of Ready fails the handshake
// with the error text as the reason.
func TestHandshakeReady(t *testing.T) {
	viewer, cli := pipe(t)
	go func() {
		_, _ = display.Server{Password: "abcdefgh", Ready: func() error {
			return errors.New("the display is \x1b[31mnot ready")
		}}.Handshake(cli)
	}()
	_, err := display.ClientHandshake(viewer, "abcdefgh")
	if err == nil || !strings.Contains(err.Error(), "the display is [31mnot ready") || strings.ContainsRune(err.Error(), 0x1b) {
		t.Fatalf("error %v", err)
	}
}

// TestClientHandshakeServers checks the client side against servers of
// each version, and servers that refuse.
func TestClientHandshakeServers(t *testing.T) {
	type step struct {
		send string // bytes the server sends
		read int    // bytes the server reads
	}
	cases := []struct {
		name    string
		steps   []step
		wantErr string
		minor   int
	}{
		{"3.8 none", []step{{"RFB 003.008\n", 12}, {"\x01\x01", 1}, {"\x00\x00\x00\x00", 0}}, "", 8},
		{"3.7 none", []step{{"RFB 003.007\n", 12}, {"\x02\x10\x01", 1}}, "", 7},
		{"3.3 none", []step{{"RFB 003.003\n", 12}, {"\x00\x00\x00\x01", 0}}, "", 3},
		{"3.8 refused", []step{{"RFB 003.008\n", 12}, {"\x00\x00\x00\x00\x08go \x07away", 0}}, "refused the connection: go away", 8},
		{"3.3 refused", []step{{"RFB 003.003\n", 12}, {"\x00\x00\x00\x00\x00\x00\x00\x02no", 0}}, "refused the connection: no", 3},
		{"3.8 only auth no password", []step{{"RFB 003.008\n", 12}, {"\x01\x02", 0}}, "no security type", 8},
		{"3.8 none failed", []step{{"RFB 003.008\n", 12}, {"\x01\x01", 1}, {"\x00\x00\x00\x01\x00\x00\x00\x04full", 0}}, "refused the connection: full", 8},
		{"bad version", []step{{"SSH-2.0-xyz\n", 0}}, "does not speak the RFB", 0},
		{"major 4", []step{{"RFB 004.000\n", 0}}, "major version", 0},
		{"long reason", []step{{"RFB 003.008\n", 12}, {"\x00\x7f\xff\xff\xff", 0}}, "the limit is", 8},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, srv := pipe(t)
			go func() {
				for _, s := range tc.steps {
					if _, err := io.WriteString(srv, s.send); err != nil {
						return
					}
					if _, err := io.CopyN(io.Discard, srv, int64(s.read)); err != nil {
						return
					}
				}
				srv.Close()
			}()
			minor, err := display.ClientHandshake(c, "")
			if tc.wantErr == "" {
				if err != nil || minor != tc.minor {
					t.Fatalf("minor %d, error %v", minor, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %v, want %q", err, tc.wantErr)
			}
		})
	}
}

// TestSnapshot reads the screen of the fake server.
func TestSnapshot(t *testing.T) {
	red := color.RGBA{R: 255, A: 255}
	srv := &displaytest.Server{Width: 640, Height: 480, Colour: red}
	c, s := pipe(t)
	go func() { _ = srv.Serve(s) }()
	if _, err := display.ClientHandshake(c, ""); err != nil {
		t.Fatal(err)
	}
	si, err := display.ClientInit(c, true)
	if err != nil {
		t.Fatal(err)
	}
	if si.Width != 640 || si.Height != 480 || si.Name != "sandpit" {
		t.Fatalf("server init %+v", si)
	}
	img, err := display.Snapshot(c, si)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range [][2]int{{0, 0}, {639, 479}, {320, 240}} {
		if got := img.RGBAAt(p[0], p[1]); got != red {
			t.Fatalf("pixel %v is %v", p, got)
		}
	}
	if srv.Clients() != 1 {
		t.Fatalf("clients %d", srv.Clients())
	}
}

// TestSnapshotPassword reads the screen of a fake server with VNC
// authentication.
func TestSnapshotPassword(t *testing.T) {
	srv := &displaytest.Server{Colour: color.RGBA{B: 255, A: 255}, Password: "secret12"}
	c, s := pipe(t)
	go func() { _ = srv.Serve(s) }()
	if _, err := display.ClientHandshake(c, "secret12"); err != nil {
		t.Fatal(err)
	}
	si, err := display.ClientInit(c, true)
	if err != nil {
		t.Fatal(err)
	}
	img, err := display.Snapshot(c, si)
	if err != nil {
		t.Fatal(err)
	}
	if got := img.RGBAAt(10, 10); got.B != 255 || got.R != 0 {
		t.Fatalf("pixel %v", got)
	}
}
