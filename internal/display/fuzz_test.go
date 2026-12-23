package display_test

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/display"
)

// FuzzDisplaySize reads a size text. ParseSize must not panic. A size that
// it takes is in the limits, and its String form reads back to the same
// size.
func FuzzDisplaySize(f *testing.F) {
	for _, s := range []string{"1280x800", "640x480", "3840X2160", "", "x", "0x0", "99999x1",
		"1280x800x1", "-640x480", "640x-480", "１２８０x800", "1280\x00x800"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		sz, err := display.ParseSize(s)
		if err != nil {
			if !sz.IsZero() {
				t.Fatalf("ParseSize(%q) = %v with an error", s, sz)
			}
			return
		}
		if sz.Validate() != nil {
			t.Fatalf("ParseSize(%q) = %v out of the limits", s, sz)
		}
		back, err := display.ParseSize(sz.String())
		if err != nil || back != sz {
			t.Fatalf("round trip of %v: %v, %v", sz, back, err)
		}
	})
}

// rw is a peer for the fuzz target: reads come from the fuzz input, and
// writes go to a buffer.
type rw struct {
	r io.Reader
	w bytes.Buffer
}

func (p *rw) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p *rw) Write(b []byte) (int, error) { return p.w.Write(b) }

// FuzzRFBHandshake runs both sides of the security handshake against
// bytes of a peer, and the ClientInit and Snapshot steps after the client
// side. No step may panic or read without a limit. The server side must
// never accept a peer that does not know the password, and no error may
// quote the password.
func FuzzRFBHandshake(f *testing.F) {
	const password = "pw2Secrt"
	var ch [16]byte
	resp := display.VNCResponse(password, ch)
	f.Add([]byte("RFB 003.008\n\x02" + string(resp[:])))
	f.Add([]byte("RFB 003.003\n" + string(resp[:])))
	f.Add([]byte("RFB 003.008\n\x01\x01\x00\x00\x00\x00"))
	f.Add([]byte("RFB 003.007\n\x01\x01"))
	f.Add([]byte("RFB 003.003\n\x00\x00\x00\x01"))
	f.Add([]byte("RFB 003.008\n\x00\x00\x00\x00\x04nope"))
	f.Add([]byte("RFB 003.008\n\x01\x02" + string(ch[:]) + "\x00\x00\x00\x01\x00\x00\x00\x03bad"))
	f.Add([]byte("RFB 003.008\n\x01\x01\x00\x00\x00\x00" +
		"\x02\x80\x01\xe0\x20\x18\x00\x01\x00\xff\x00\xff\x00\xff\x10\x08\x00\x00\x00\x00\x00\x00\x00\x01x" +
		"\x00\x00\x00\x01\x00\x00\x00\x00\x00\x01\x00\x01\x00\x00\x00\x00\x00\x00\xff\x00"))
	f.Add([]byte("RFB 003.008\n\x01\x01\x00\x00\x00\x00\x00\x01\x00\x01\x20\x18\x00\x01\x00\xff\x00\xff\x00\xff\x10\x08\x00\x00\x00\x00\x00\x00\xff\xff\xff\xff"))
	f.Fuzz(func(t *testing.T, in []byte) {
		// The server side, with a zero challenge.
		srv := &rw{r: bytes.NewReader(in)}
		_, err := display.Server{Password: password, Rand: bytes.NewReader(make([]byte, 16))}.Handshake(srv)
		if err == nil {
			// The peer must have sent the right response.
			if !bytes.Contains(in, resp[:]) {
				t.Fatal("the server side took a peer with no right response")
			}
		} else if strings.Contains(err.Error(), password) {
			t.Fatal("a server error quotes the password")
		}
		// The client side, and the steps after it.
		cli := &rw{r: bytes.NewReader(in)}
		if _, err := display.ClientHandshake(cli, password); err != nil {
			if strings.Contains(err.Error(), password) {
				t.Fatal("a client error quotes the password")
			}
			return
		}
		si, err := display.ClientInit(cli, true)
		if err != nil {
			return
		}
		if si.Width > display.MaxWidth || si.Height > display.MaxHeight {
			// Snapshot refuses a screen out of the limits.
			if _, err := display.Snapshot(cli, si); err == nil {
				t.Fatal("Snapshot took a screen out of the limits")
			}
			return
		}
		if _, err := display.Snapshot(cli, si); err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, display.ErrProtocol) && err.Error() == "" {
			t.Fatal("an empty error")
		}
	})
}
