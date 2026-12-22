package guestproto

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"
)

// netFrame returns a test frame of n bytes.
func netFrame(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i)
	}
	return b
}

// encodeNetFrame returns the length and the frame as they are on the wire.
func encodeNetFrame(f []byte) []byte {
	return append(binary.BigEndian.AppendUint16(nil, uint16(len(f))), f...)
}

// A frame goes through WriteNetFrame and ReadNetFrame unchanged, with the
// shortest and the longest length.
func TestNetFrameRoundTrip(t *testing.T) {
	var wire bytes.Buffer
	sizes := []int{minNetFrame, 60, 1000, MaxNetFrame}
	for _, n := range sizes {
		if err := WriteNetFrame(&wire, netFrame(n)); err != nil {
			t.Fatal(err)
		}
	}
	want := 0
	for _, n := range sizes {
		want += netFrameHeader + n
	}
	if wire.Len() != want {
		t.Fatalf("wrote %d bytes, want %d", wire.Len(), want)
	}
	if !bytes.Equal(wire.Bytes()[:netFrameHeader+minNetFrame], encodeNetFrame(netFrame(minNetFrame))) {
		t.Fatalf("the wire form is %x", wire.Bytes()[:netFrameHeader+minNetFrame])
	}
	buf := make([]byte, MaxNetFrame)
	for _, n := range sizes {
		got, err := ReadNetFrame(&wire, buf)
		if err != nil {
			t.Fatal(err)
		}
		if got != n || !bytes.Equal(buf[:got], netFrame(n)) {
			t.Fatalf("read %d bytes, want %d", got, n)
		}
	}
	if _, err := ReadNetFrame(&wire, buf); err != io.EOF {
		t.Fatalf("at the end: %v, want io.EOF", err)
	}
}

// WriteNetFrame writes the length and the frame with one call of Write.
func TestWriteNetFrameOneWrite(t *testing.T) {
	var w countWriter
	if err := WriteNetFrame(&w, netFrame(100)); err != nil {
		t.Fatal(err)
	}
	if w.calls != 1 || w.n != netFrameHeader+100 {
		t.Fatalf("%d calls with %d bytes", w.calls, w.n)
	}
	w = countWriter{err: errors.New("broken")}
	if err := WriteNetFrame(&w, netFrame(100)); err == nil || err.Error() != "broken" {
		t.Fatalf("got %v", err)
	}
}

type countWriter struct {
	calls, n int
	err      error
}

func (w *countWriter) Write(b []byte) (int, error) {
	w.calls++
	if w.err != nil {
		return 0, w.err
	}
	w.n += len(b)
	return len(b), nil
}

// WriteNetFrame refuses a frame of a bad length, and writes nothing.
func TestWriteNetFrameBadLength(t *testing.T) {
	for _, n := range []int{0, 1, minNetFrame - 1, MaxNetFrame + 1, 70000} {
		var w countWriter
		err := WriteNetFrame(&w, netFrame(n))
		if !errors.Is(err, ErrNetFrameLength) {
			t.Errorf("%d bytes: %v", n, err)
		}
		if w.calls != 0 {
			t.Errorf("%d bytes: wrote %d times", n, w.calls)
		}
	}
}

// ReadNetFrame refuses a bad length before it reads the frame, and tells a
// clean end from a cut frame.
func TestReadNetFrameErrors(t *testing.T) {
	buf := make([]byte, MaxNetFrame)
	for _, tc := range []struct {
		name string
		wire []byte
		want error
	}{
		{"empty", nil, io.EOF},
		{"half a length", []byte{0}, io.ErrUnexpectedEOF},
		{"zero length", []byte{0, 0}, ErrNetFrameLength},
		{"short frame", []byte{0, minNetFrame - 1}, ErrNetFrameLength},
		{"long frame", binary.BigEndian.AppendUint16(nil, MaxNetFrame+1), ErrNetFrameLength},
		{"largest length", []byte{0xff, 0xff}, ErrNetFrameLength},
		{"no frame", []byte{0, minNetFrame}, io.ErrUnexpectedEOF},
		{"cut frame", encodeNetFrame(netFrame(100))[:50], io.ErrUnexpectedEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := bytes.NewReader(tc.wire)
			n, err := ReadNetFrame(r, buf)
			if !errors.Is(err, tc.want) || n != 0 {
				t.Fatalf("got %d, %v; want %v", n, err, tc.want)
			}
			if errors.Is(tc.want, ErrNetFrameLength) && r.Len() != 0 {
				t.Fatalf("%d bytes left", r.Len())
			}
		})
	}
	// After a bad length, ReadNetFrame reads no more data.
	r := bytes.NewReader(append([]byte{0, 1}, netFrame(100)...))
	if _, err := ReadNetFrame(r, buf); !errors.Is(err, ErrNetFrameLength) || r.Len() != 100 {
		t.Fatalf("got %v with %d bytes left", err, r.Len())
	}
	// A frame longer than the buffer is an error. A buffer shorter than
	// the shortest frame is an error before any read.
	r = bytes.NewReader(encodeNetFrame(netFrame(100)))
	if _, err := ReadNetFrame(r, make([]byte, 99)); err == nil || errors.Is(err, ErrNetFrameLength) {
		t.Fatalf("small buffer: %v", err)
	}
	r = bytes.NewReader(encodeNetFrame(netFrame(100)))
	if _, err := ReadNetFrame(r, make([]byte, minNetFrame-1)); err == nil || r.Len() != netFrameHeader+100 {
		t.Fatalf("tiny buffer: %v with %d bytes left", err, r.Len())
	}
	// Other read errors come back as they are.
	if _, err := ReadNetFrame(errReader{}, buf); err == nil || err.Error() != "read failed" {
		t.Fatalf("got %v", err)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

// A frame can come in many small reads, as on a stream connection.
func TestReadNetFrameSmallReads(t *testing.T) {
	wire := append(encodeNetFrame(netFrame(60)), encodeNetFrame(netFrame(MaxNetFrame))...)
	r := &oneByteReader{b: wire}
	buf := make([]byte, MaxNetFrame)
	for _, want := range []int{60, MaxNetFrame} {
		n, err := ReadNetFrame(r, buf)
		if err != nil || n != want || !bytes.Equal(buf[:n], netFrame(want)) {
			t.Fatalf("got %d, %v; want %d", n, err, want)
		}
	}
}

type oneByteReader struct{ b []byte }

func (r *oneByteReader) Read(p []byte) (int, error) {
	if len(r.b) == 0 {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	p[0] = r.b[0]
	r.b = r.b[1:]
	return 1, nil
}

// FuzzReadNetFrame reads frames from untrusted data until the first error.
// Each frame must have a good length and the bytes of the data, and the
// error must match a simple model of the wire form.
func FuzzReadNetFrame(f *testing.F) {
	f.Add(encodeNetFrame(netFrame(minNetFrame)))
	f.Add(append(encodeNetFrame(netFrame(60)), encodeNetFrame(netFrame(MaxNetFrame))...))
	f.Add([]byte{0, 0})
	f.Add([]byte{0xff, 0xff, 1, 2})
	f.Add([]byte{0, minNetFrame, 1})
	f.Add([]byte{0})
	f.Fuzz(func(t *testing.T, data []byte) {
		r := bytes.NewReader(data)
		buf := make([]byte, MaxNetFrame)
		rest := data
		for {
			n, err := ReadNetFrame(r, buf)
			// The model of the wire form.
			var want error
			wantLen := 0
			switch {
			case len(rest) == 0:
				want = io.EOF
			case len(rest) < netFrameHeader:
				want = io.ErrUnexpectedEOF
			default:
				l := int(binary.BigEndian.Uint16(rest))
				switch {
				case l < minNetFrame || l > MaxNetFrame:
					want = ErrNetFrameLength
				case len(rest) < netFrameHeader+l:
					want = io.ErrUnexpectedEOF
				default:
					wantLen = l
				}
			}
			if want != nil {
				if !errors.Is(err, want) || n != 0 {
					t.Fatalf("got %d, %v; want %v", n, err, want)
				}
				return
			}
			if err != nil || n != wantLen {
				t.Fatalf("got %d, %v; want a frame of %d bytes", n, err, wantLen)
			}
			if !bytes.Equal(buf[:n], rest[netFrameHeader:netFrameHeader+n]) {
				t.Fatal("the frame does not have the bytes of the data")
			}
			// The frame goes back to the same wire form.
			var out bytes.Buffer
			if err := WriteNetFrame(&out, buf[:n]); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(out.Bytes(), rest[:netFrameHeader+n]) {
				t.Fatal("WriteNetFrame gives another wire form")
			}
			rest = rest[netFrameHeader+n:]
		}
	})
}
