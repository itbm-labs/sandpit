package guestproto

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

// fsFrameOf returns payload as a frame.
func fsFrameOf(payload []byte) []byte {
	b := binary.BigEndian.AppendUint32(nil, uint32(len(payload)))
	return append(b, payload...)
}

// writeAllFSBatches writes events with WriteFSBatch until all are written. It
// returns the frames.
func writeAllFSBatches(t *testing.T, events []FSEvent) [][]byte {
	t.Helper()
	var frames [][]byte
	for rest := events; ; {
		var buf bytes.Buffer
		n, err := WriteFSBatch(&buf, rest)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 && len(rest) > 0 {
			t.Fatal("WriteFSBatch wrote no events")
		}
		frames = append(frames, buf.Bytes())
		rest = rest[n:]
		if len(rest) == 0 {
			return frames
		}
	}
}

// A batch fits in one frame of MaxFrame bytes and has at most MaxFSBatch
// events. WriteFSBatch splits the events by both limits.
func TestWriteFSBatchSplits(t *testing.T) {
	long := strings.Repeat("a", MaxFSPath)
	ctrl := strings.Repeat("\x01", MaxFSPath) // 6 bytes each in JSON
	for _, tc := range []struct {
		name      string
		path      string
		count     int
		minFrames int
	}{
		{"short paths", "src/main.go", 3*MaxFSBatch - 100, 3},
		{"paths of MaxFSPath bytes", long, MaxFSBatch, 4},
		{"paths with control characters", ctrl, 100, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var events []FSEvent
			for i := range tc.count {
				events = append(events, FSEvent{Root: uint16(i % 3), Path: tc.path, Kind: FSWrite, Dir: i%2 == 0})
			}
			frames := writeAllFSBatches(t, events)
			if len(frames) < tc.minFrames {
				t.Errorf("%d frames, want at least %d", len(frames), tc.minFrames)
			}
			var got []FSEvent
			for i, f := range frames {
				if len(f)-4 > MaxFrame {
					t.Errorf("frame %d has %d bytes", i, len(f)-4)
				}
				// The frame is the same as the JSON of the FSBatch.
				var b FSBatch
				if err := json.Unmarshal(f[4:], &b); err != nil {
					t.Fatal(err)
				}
				if want, _ := json.Marshal(b); !bytes.Equal(f[4:], want) {
					t.Errorf("frame %d is not the JSON of its batch", i)
				}
				batch, err := ReadFSBatch(bytes.NewReader(f))
				if err != nil {
					t.Fatalf("frame %d: %v", i, err)
				}
				if len(batch.Events) > MaxFSBatch {
					t.Errorf("frame %d has %d events", i, len(batch.Events))
				}
				got = append(got, batch.Events...)
			}
			if !reflect.DeepEqual(got, events) {
				t.Errorf("the events changed in the frames")
			}
		})
	}
}

func TestWriteFSBatchEmpty(t *testing.T) {
	var buf bytes.Buffer
	n, err := WriteFSBatch(&buf, nil)
	if err != nil || n != 0 {
		t.Fatalf("WriteFSBatch(nil) = %d, %v", n, err)
	}
	if got := buf.String()[4:]; got != `{"events":[]}` {
		t.Fatalf("empty batch %q", got)
	}
	b, err := ReadFSBatch(&buf)
	if err != nil || len(b.Events) != 0 {
		t.Fatalf("ReadFSBatch of an empty batch: %+v, %v", b, err)
	}
}

// WriteFSBatch refuses an event that JSON or the guest cannot carry, and
// then writes nothing.
func TestWriteFSBatchRefuses(t *testing.T) {
	for _, ev := range []FSEvent{
		{Path: "a", Kind: "chmod"},
		{Path: "a"},
		{Path: strings.Repeat("a", MaxFSPath+1), Kind: FSWrite},
		{Path: "bad\xffname", Kind: FSCreate},
	} {
		var buf bytes.Buffer
		events := []FSEvent{{Path: "ok", Kind: FSWrite}, ev}
		if n, err := WriteFSBatch(&buf, events); err == nil || n != 0 || buf.Len() != 0 {
			t.Errorf("WriteFSBatch with %.20q %q: %d, %v, %d bytes; want an error and no data", ev.Path, ev.Kind, n, err, buf.Len())
		}
	}
	// A path of MaxFSPath bytes and an overflow event with no path are
	// correct.
	var buf bytes.Buffer
	if n, err := WriteFSBatch(&buf, []FSEvent{{Path: strings.Repeat("é", MaxFSPath/2), Kind: FSRename}, {Kind: FSOverflow}}); err != nil || n != 2 {
		t.Fatalf("WriteFSBatch: %d, %v", n, err)
	}
}

func TestReadFSBatch(t *testing.T) {
	good := []struct {
		json string
		want []FSEvent
	}{
		{`{"events":[{"root":1,"path":"a/b","kind":"write","dir":false}]}`, []FSEvent{{Root: 1, Path: "a/b", Kind: FSWrite}}},
		{`{"events":null}`, nil},
		{`{}`, nil},
		{` { "other" : {"x":[1,2]}, "events" : [ {"kind":"overflow"} ] , "more":"x"} `, []FSEvent{{Kind: FSOverflow}}},
		// Unknown kinds and fields pass: the guest skips such an event.
		{`{"events":[{"kind":"chmod","path":"..","new":1},null]}`, []FSEvent{{Kind: "chmod", Path: ".."}, {}}},
	}
	for _, tc := range good {
		b, err := ReadFSBatch(bytes.NewReader(fsFrameOf([]byte(tc.json))))
		if err != nil {
			t.Errorf("%s: %v", tc.json, err)
			continue
		}
		if !reflect.DeepEqual(b.Events, tc.want) {
			t.Errorf("%s: %+v, want %+v", tc.json, b.Events, tc.want)
		}
	}

	manyEvents := `{"events":[` + strings.Repeat(`{},`, MaxFSBatch) + `{}]}`
	longPath := `{"events":[{"path":"` + strings.Repeat("a", MaxFSPath+1) + `","kind":"write"}]}`
	longEscaped := `{"events":[{"path":"` + strings.Repeat(`a`, MaxFSPath+1) + `","kind":"write"}]}`
	bad := []string{
		``, `null`, `[]`, `"x"`, `{`, `{"events":7}`, `{"events":{}}`, `{"events":[1]}`,
		`{"events":[{"root":70000}]}`, `{"events":[{"root":-1}]}`, `{"events":[{"path":3}]}`,
		`{"events":[],"events":[]}`, `{"events":[]} {}`, `{"events":[]}x`, `{"events":[}`,
		manyEvents, longPath, longEscaped,
	}
	for _, s := range bad {
		if b, err := ReadFSBatch(bytes.NewReader(fsFrameOf([]byte(s)))); err == nil {
			t.Errorf("ReadFSBatch(%.60q) = %+v, want an error", s, b)
		}
	}
	// A batch with MaxFSBatch events and a path of MaxFSPath bytes is
	// correct.
	if b, err := ReadFSBatch(bytes.NewReader(fsFrameOf([]byte(`{"events":[` + strings.Repeat(`{},`, MaxFSBatch-1) + `{}]}`)))); err != nil ||
		len(b.Events) != MaxFSBatch {
		t.Errorf("a batch of MaxFSBatch events: %d, %v", len(b.Events), err)
	}
	if _, err := ReadFSBatch(bytes.NewReader(fsFrameOf([]byte(`{"events":[{"path":"` + strings.Repeat("a", MaxFSPath) + `"}]}`)))); err != nil {
		t.Errorf("a path of MaxFSPath bytes: %v", err)
	}
}

// ReadFSBatch refuses a frame of more than MaxFrame bytes before it reads
// the frame.
func TestReadFSBatchOversize(t *testing.T) {
	hdr := binary.BigEndian.AppendUint32(nil, MaxFrame+1)
	r := io.MultiReader(bytes.NewReader(hdr), fsFailReader{t})
	if _, err := ReadFSBatch(r); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("ReadFSBatch of an oversize frame: %v", err)
	}
	if _, err := ReadFSBatch(bytes.NewReader(nil)); !errors.Is(err, io.EOF) {
		t.Fatalf("ReadFSBatch at the end of the stream: %v, want io.EOF", err)
	}
}

// fsFailReader fails the test when it is read.
type fsFailReader struct{ t *testing.T }

func (f fsFailReader) Read([]byte) (int, error) {
	f.t.Error("the reader read past the frame header")
	return 0, io.EOF
}

func TestReadFSAck(t *testing.T) {
	ack, err := ReadFSAck(bytes.NewReader(fsFrameOf([]byte(` {"n":3,"skipped":1,"new":true}`))), 3)
	if err != nil || ack != (FSAck{N: 3, Skipped: 1}) {
		t.Fatalf("ReadFSAck = %+v, %v", ack, err)
	}
	if ack, err := ReadFSAck(bytes.NewReader(fsFrameOf([]byte(`{"n":2}`))), 3); err != nil || ack != (FSAck{N: 2}) {
		t.Fatalf("ReadFSAck with N < n = %+v, %v", ack, err)
	}
	// The error does not quote the data of the guest.
	const secret = "guest-text-1234"
	for _, s := range []string{
		``, `null`, `[]`, `1`, `"` + secret + `"`, `{"n":` + secret + `}`, `{"n":"` + secret + `"}`,
		`{"n":4,"skipped":0}`, `{"n":3,"skipped":4}`, `{"n":-1}`, `{"n":1,"skipped":-1}`,
		`{"n":1.5}`, `{"n":1e400}`, `{"n":3} {}`, `{"n":99999999999999999999}`,
		`{"n":3,"x":"` + strings.Repeat("y", maxFSAckFrame) + `"}`,
	} {
		ack, err := ReadFSAck(bytes.NewReader(fsFrameOf([]byte(s))), 3)
		if err == nil {
			t.Errorf("ReadFSAck(%.40q) = %+v, want an error", s, ack)
			continue
		}
		if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "yyyy") {
			t.Errorf("the error quotes the data: %v", err)
		}
	}
	if _, err := ReadFSAck(bytes.NewReader(nil), 1); !errors.Is(err, io.EOF) {
		t.Errorf("ReadFSAck at the end of the stream: %v, want io.EOF", err)
	}
	if _, err := ReadFSAck(bytes.NewReader(fsFrameOf([]byte(`{"n":1}`))[:6]), 1); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("ReadFSAck of a short frame: %v, want io.ErrUnexpectedEOF", err)
	}
	// An oversize ack is refused before it is read.
	hdr := binary.BigEndian.AppendUint32(nil, maxFSAckFrame+1)
	if _, err := ReadFSAck(io.MultiReader(bytes.NewReader(hdr), fsFailReader{t}), 1); err == nil {
		t.Error("ReadFSAck read an oversize ack")
	}
	// The guest writes an FSAck with WriteJSON.
	var buf bytes.Buffer
	if err := WriteJSON(&buf, FSAck{N: MaxFSBatch, Skipped: MaxFSBatch}); err != nil {
		t.Fatal(err)
	}
	if ack, err := ReadFSAck(&buf, MaxFSBatch); err != nil || ack.N != MaxFSBatch {
		t.Fatalf("ReadFSAck of WriteJSON: %+v, %v", ack, err)
	}
}

func FuzzFSBatch(f *testing.F) {
	f.Add([]byte(`{"events":[{"root":1,"path":"a/b","kind":"write","dir":false},{"root":0,"path":"","kind":"overflow","dir":true}]}`))
	f.Add([]byte(`{"events":null,"x":[{}]}`))
	f.Add([]byte(`{"events":[{"path":"é\ud800","kind":"create"}]}`))
	f.Add([]byte(`{"events":[{},{},{}]}`))
	f.Add([]byte(`{"events":[],"events":[]}`))
	f.Fuzz(func(t *testing.T, payload []byte) {
		// The payload in a frame, and the bytes as a stream.
		_, _ = ReadFSBatch(bytes.NewReader(payload))
		b, err := ReadFSBatch(bytes.NewReader(fsFrameOf(payload)))
		if err != nil {
			return
		}
		if len(b.Events) > MaxFSBatch {
			t.Fatalf("%d events", len(b.Events))
		}
		var events []FSEvent
		for _, ev := range b.Events {
			if len(ev.Path) > MaxFSPath {
				t.Fatalf("a path of %d bytes", len(ev.Path))
			}
			if checkFSEvent(ev) == nil {
				events = append(events, ev)
			}
		}
		// The events that WriteFSBatch takes come back with no change.
		var buf bytes.Buffer
		n, err := WriteFSBatch(&buf, events)
		if err != nil {
			t.Fatal(err)
		}
		if buf.Len()-4 > MaxFrame {
			t.Fatalf("a frame of %d bytes", buf.Len()-4)
		}
		back, err := ReadFSBatch(&buf)
		if err != nil {
			t.Fatal(err)
		}
		if len(back.Events) != n || n > 0 && !reflect.DeepEqual(back.Events, events[:n]) {
			t.Fatalf("round trip: %+v, want %+v", back.Events, events[:n])
		}
	})
}

func FuzzFSAck(f *testing.F) {
	f.Add([]byte(`{"n":3,"skipped":1}`), 3)
	f.Add([]byte(`{"n":0}`), 0)
	f.Add([]byte(`{"n":5,"skipped":6}`), 1024)
	f.Add([]byte(` {"skipped":-1,"n":1e2}`), 100)
	f.Fuzz(func(t *testing.T, payload []byte, n int) {
		_, _ = ReadFSAck(bytes.NewReader(payload), n)
		ack, err := ReadFSAck(bytes.NewReader(fsFrameOf(payload)), n)
		if err != nil {
			return
		}
		if len(payload) > maxFSAckFrame {
			t.Fatalf("an ack of %d bytes", len(payload))
		}
		if ack.N < 0 || ack.Skipped < 0 || ack.Skipped > ack.N || ack.N > n {
			t.Fatalf("ack %+v for a batch of %d events", ack, n)
		}
	})
}
