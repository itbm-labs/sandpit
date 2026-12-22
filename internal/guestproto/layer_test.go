package guestproto

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

// layerData returns n bytes of test data.
func layerData(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i * 7)
	}
	return b
}

// typedFrame returns a typed frame as it is on the wire.
func typedFrame(typ byte, data []byte) []byte {
	b := binary.BigEndian.AppendUint32(nil, uint32(len(data)+1))
	b = append(b, typ)
	return append(b, data...)
}

// endFrame returns an end frame with the JSON of e.
func endFrame(t testing.TB, e LayerEnd) []byte {
	t.Helper()
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return typedFrame(FrameLayerEnd, b)
}

// writeLayer writes data with a LayerWriter in writes of chunk bytes, and
// then the end frame with e. It returns the wire bytes.
func writeLayer(t testing.TB, data []byte, chunk int, e LayerEnd) []byte {
	t.Helper()
	var wire bytes.Buffer
	lw := NewLayerWriter(&wire)
	for rest := data; len(rest) > 0; {
		n := min(chunk, len(rest))
		if w, err := lw.Write(rest[:n]); err != nil || w != n {
			t.Fatalf("Write = %d, %v", w, err)
		}
		rest = rest[n:]
	}
	if err := lw.End(e); err != nil {
		t.Fatal(err)
	}
	return wire.Bytes()
}

// A tar stream goes through LayerWriter and CopyLayerStream unchanged, with
// small and large writes. Each data frame has at most MaxLayerData bytes,
// and small writes go into full frames.
func TestLayerRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name  string
		size  int
		chunk int
	}{
		{"empty", 0, 1},
		{"one small write", 100, 100},
		{"small writes", 3*MaxLayerData + 17, 512},
		{"large writes", 2*MaxLayerData + 5, 5 * MaxLayerData},
		{"full frames", 2 * MaxLayerData, MaxLayerData},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := layerData(tc.size)
			wire := writeLayer(t, data, tc.chunk, LayerEnd{OK: true, Entries: 3, Bytes: 999, Skipped: []string{"run/x.sock"}})
			// Check the frames.
			frames, dataFrames := 0, 0
			for r := bytes.NewReader(wire); r.Len() > 0; {
				typ, b, err := ReadTyped(r)
				if err != nil {
					t.Fatal(err)
				}
				frames++
				if typ == FrameLayerData {
					dataFrames++
					if len(b) == 0 || len(b) > MaxLayerData {
						t.Errorf("a data frame has %d bytes", len(b))
					}
				}
			}
			if want := (tc.size + MaxLayerData - 1) / MaxLayerData; dataFrames != want || frames != want+1 {
				t.Errorf("%d frames with %d data frames, want %d data frames and an end frame", frames, dataFrames, want)
			}
			var out bytes.Buffer
			end, err := CopyLayerStream(bytes.NewReader(wire), &out, 0)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(out.Bytes(), data) {
				t.Errorf("CopyLayerStream wrote %d bytes, want %d", out.Len(), len(data))
			}
			want := LayerEnd{OK: true, Entries: 3, Bytes: int64(tc.size), Skipped: []string{"run/x.sock"}}
			if end.OK != want.OK || end.Entries != want.Entries || end.Bytes != want.Bytes || len(end.Skipped) != 1 || end.Skipped[0] != want.Skipped[0] {
				t.Errorf("end %+v, want %+v", end, want)
			}
		})
	}
}

// A failed export ends with a LayerEnd that has the reason. CopyLayerStream
// returns it with ErrLayerExport.
func TestLayerFailure(t *testing.T) {
	wire := writeLayer(t, layerData(1000), 300, LayerEnd{Error: "this kernel renamed a template folder", Code: LayerCodeRedirect, Entries: 2})
	var out bytes.Buffer
	end, err := CopyLayerStream(bytes.NewReader(wire), &out, 0)
	if !errors.Is(err, ErrLayerExport) {
		t.Fatalf("CopyLayerStream = %+v, %v", end, err)
	}
	if end.OK || end.Code != LayerCodeRedirect || end.Error != "this kernel renamed a template folder" || end.Entries != 2 || end.Bytes != 1000 {
		t.Errorf("end %+v", end)
	}
}

// End cuts a long error text, leaves out skipped paths that do not fit the
// limits, removes the error of a success, and writes a frame that fits in
// MaxFrame bytes. CopyLayerStream accepts the result.
func TestLayerWriterEndLimits(t *testing.T) {
	long := strings.Repeat("é", MaxLayerError) // two bytes each
	skipped := []string{"", strings.Repeat("a", MaxLayerPath+1), "bad\xffutf8"}
	for range 2 * MaxLayerSkipped {
		skipped = append(skipped, strings.Repeat("\x01", MaxLayerPath))
	}
	var wire bytes.Buffer
	lw := NewLayerWriter(&wire)
	if err := lw.End(LayerEnd{Error: long + "\xff", Code: strings.Repeat("c", 100), Skipped: skipped}); err != nil {
		t.Fatal(err)
	}
	if wire.Len()-4 > MaxFrame {
		t.Fatalf("the end frame has %d bytes", wire.Len()-4)
	}
	end, err := CopyLayerStream(bytes.NewReader(wire.Bytes()), io.Discard, 0)
	if !errors.Is(err, ErrLayerExport) {
		t.Fatalf("CopyLayerStream = %v", err)
	}
	if len(end.Error) > MaxLayerError || !strings.HasPrefix(long, end.Error) || len(end.Error) < MaxLayerError-1 {
		t.Errorf("the error has %d bytes", len(end.Error))
	}
	if len(end.Code) != maxLayerCode {
		t.Errorf("the code has %d bytes", len(end.Code))
	}
	if len(end.Skipped) == 0 || len(end.Skipped) > MaxLayerSkipped || end.Skipped[0] != "bad�utf8" {
		t.Errorf("%d skipped paths: %.200q", len(end.Skipped), end.Skipped)
	}
	size := 0
	for _, p := range end.Skipped {
		size += len(p)
	}
	if size > maxLayerSkippedBytes {
		t.Errorf("the skipped paths have %d bytes", size)
	}

	// A success has no error and no code.
	wire.Reset()
	lw = NewLayerWriter(&wire)
	if err := lw.End(LayerEnd{OK: true, Error: "x", Code: LayerCodeLimit}); err != nil {
		t.Fatal(err)
	}
	if end, err := CopyLayerStream(bytes.NewReader(wire.Bytes()), io.Discard, 0); err != nil || end.Error != "" || end.Code != "" {
		t.Errorf("CopyLayerStream = %+v, %v", end, err)
	}

	// A path that End leaves out does not count for the size limit, so
	// the short path after it stays.
	skipped = nil
	for range maxLayerSkippedBytes/MaxLayerPath - 1 {
		skipped = append(skipped, strings.Repeat("a", MaxLayerPath))
	}
	skipped = append(skipped, strings.Repeat("b", MaxLayerPath+1), "short")
	wire.Reset()
	lw = NewLayerWriter(&wire)
	if err := lw.End(LayerEnd{OK: true, Skipped: skipped}); err != nil {
		t.Fatal(err)
	}
	end, err = CopyLayerStream(bytes.NewReader(wire.Bytes()), io.Discard, 0)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(end.Skipped); n != len(skipped)-1 || end.Skipped[n-1] != "short" {
		t.Errorf("%d skipped paths, the last is %.20q", n, end.Skipped[n-1])
	}
}

// After End, and after a write error, the writer refuses more data.
func TestLayerWriterErrors(t *testing.T) {
	var wire bytes.Buffer
	lw := NewLayerWriter(&wire)
	if err := lw.End(LayerEnd{OK: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := lw.Write([]byte("x")); err == nil {
		t.Error("Write after End works")
	}
	if err := lw.End(LayerEnd{OK: true}); err == nil {
		t.Error("a second End works")
	}

	boom := errors.New("boom")
	lw = NewLayerWriter(errWriter{boom})
	if _, err := lw.Write(layerData(10)); err != nil {
		t.Fatalf("a small write goes to the stream: %v", err)
	}
	if n, err := lw.Write(layerData(MaxLayerData)); !errors.Is(err, boom) || n != MaxLayerData-10 {
		t.Errorf("Write = %d, %v", n, err)
	}
	if _, err := lw.Write([]byte("x")); !errors.Is(err, boom) {
		t.Errorf("Write after an error = %v", err)
	}
	if err := lw.End(LayerEnd{OK: true}); !errors.Is(err, boom) {
		t.Errorf("End after an error = %v", err)
	}
	// The writer took the bytes up to the frame that it could not write.
	if lw.Bytes() != MaxLayerData {
		t.Errorf("Bytes = %d", lw.Bytes())
	}
}

type errWriter struct{ err error }

func (w errWriter) Write([]byte) (int, error) { return 0, w.err }

// CopyLayerStream stops at the size limit before it writes the data frame
// that goes over it.
func TestCopyLayerStreamLimit(t *testing.T) {
	data := layerData(MaxLayerData + 10)
	wire := writeLayer(t, data, len(data), LayerEnd{OK: true})
	var out bytes.Buffer
	end, err := CopyLayerStream(bytes.NewReader(wire), &out, MaxLayerData+9)
	if !errors.Is(err, ErrLayerLimit) {
		t.Fatalf("CopyLayerStream = %v", err)
	}
	if out.Len() != MaxLayerData || end.Bytes != MaxLayerData {
		t.Errorf("CopyLayerStream wrote %d bytes, end %+v", out.Len(), end)
	}
	// The limit is the size of the stream: exactly the limit works.
	out.Reset()
	if _, err := CopyLayerStream(bytes.NewReader(wire), &out, int64(len(data))); err != nil || out.Len() != len(data) {
		t.Errorf("CopyLayerStream at the limit = %v, %d bytes", err, out.Len())
	}
}

// The error of the writer goes back to the caller.
func TestCopyLayerStreamWriteError(t *testing.T) {
	boom := errors.New("boom")
	wire := writeLayer(t, layerData(100), 100, LayerEnd{OK: true})
	if _, err := CopyLayerStream(bytes.NewReader(wire), errWriter{boom}, 0); !errors.Is(err, boom) {
		t.Errorf("CopyLayerStream = %v", err)
	}
}

// CopyLayerStream refuses bad streams and bad end frames. The errors do not
// quote the data of the guest.
func TestCopyLayerStreamBad(t *testing.T) {
	data := typedFrame(FrameLayerData, []byte("tar data"))
	huge := binary.BigEndian.AppendUint32(nil, MaxFrame+1)
	big := binary.BigEndian.AppendUint32(nil, MaxLayerData+2)
	big = append(big, FrameLayerData)
	for _, tc := range []struct {
		name, want string
		wire       []byte
	}{
		{"empty stream", "ended before its end frame", nil},
		{"no end frame", "ended before its end frame", data},
		{"cut header", "ended before its end frame", data[:2]},
		{"cut data", "ended before its end frame", data[:len(data)-1]},
		{"no type", "ended before its end frame", binary.BigEndian.AppendUint32(nil, 1)},
		{"empty frame", "empty frame", binary.BigEndian.AppendUint32(nil, 0)},
		{"huge frame", "the limit is", huge},
		{"large data frame", "data frame of", big},
		{"empty data frame", "empty data frame", typedFrame(FrameLayerData, nil)},
		{"unknown type", "unknown type 1", typedFrame(FrameStdout, []byte("SECRET"))},
		{"cut end frame", "ended before its end frame", endFrame(t, LayerEnd{OK: true})[:8]},
		{"end not JSON", "not valid", typedFrame(FrameLayerEnd, []byte("SECRET{"))},
		{"end with data after it", "not valid", typedFrame(FrameLayerEnd, []byte(`{"ok":true} SECRET`))},
		{"end of wrong JSON type", "not valid", typedFrame(FrameLayerEnd, []byte(`{"ok":"SECRET"}`))},
		{"negative entries", "negative", endFrame(t, LayerEnd{OK: true, Entries: -1})},
		{"negative bytes", "negative", endFrame(t, LayerEnd{Bytes: -1})},
		{"wrong byte count", "it tells 7 bytes, but the stream had 8", append(slicesClone(data), endFrame(t, LayerEnd{OK: true, Bytes: 7})...)},
		{"success with an error", "success and an error", endFrame(t, LayerEnd{OK: true, Error: "SECRET"})},
		{"success with a code", "success and an error", endFrame(t, LayerEnd{OK: true, Code: LayerCodeLimit})},
		{"long error", "error text", endFrame(t, LayerEnd{Error: strings.Repeat("S", MaxLayerError+1)})},
		{"long code", "code", endFrame(t, LayerEnd{Code: strings.Repeat("S", maxLayerCode+1)})},
		{"many skipped", "skipped paths", endFrame(t, LayerEnd{OK: true, Skipped: make([]string, MaxLayerSkipped+1)})},
		{"empty skipped", "skipped path 0", endFrame(t, LayerEnd{OK: true, Skipped: []string{""}})},
		{"long skipped", "skipped path 1", endFrame(t, LayerEnd{OK: true, Skipped: []string{"a", strings.Repeat("S", MaxLayerPath+1)}})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			end, err := CopyLayerStream(bytes.NewReader(tc.wire), io.Discard, 0)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("CopyLayerStream = %+v, %v; want an error with %q", end, err, tc.want)
			}
			if errors.Is(err, ErrLayerExport) || end.OK {
				t.Errorf("a bad stream gives %+v, %v", end, err)
			}
			if strings.Contains(err.Error(), "SECRET") {
				t.Errorf("the error quotes the guest: %v", err)
			}
		})
	}
}

func slicesClone(b []byte) []byte { return append([]byte(nil), b...) }

// CopyLayerStream reads nothing after the end frame.
func TestCopyLayerStreamStopsAtEnd(t *testing.T) {
	wire := append(writeLayer(t, layerData(10), 10, LayerEnd{OK: true}), "more data"...)
	r := bytes.NewReader(wire)
	if _, err := CopyLayerStream(r, io.Discard, 0); err != nil {
		t.Fatal(err)
	}
	if r.Len() != len("more data") {
		t.Errorf("%d bytes are left, want %d", r.Len(), len("more data"))
	}
}

func TestCheckLayerExclude(t *testing.T) {
	good := []string{"/home/agent/.cache", "/a", "/work space/ü"}
	if err := CheckLayerExclude(good); err != nil {
		t.Errorf("CheckLayerExclude(%q) = %v", good, err)
	}
	if err := CheckLayerExclude(nil); err != nil {
		t.Errorf("CheckLayerExclude(nil) = %v", err)
	}
	for _, bad := range [][]string{
		{"relative"},
		{"/"},
		{"/a/"},
		{"/a/../b"},
		{"//a"},
		{"/a/./b"},
		{"/a\x00b"},
		{"/a\xff"},
		{"/" + strings.Repeat("a", MaxLayerPath)},
		make([]string, MaxLayerExclude+1),
	} {
		err := CheckLayerExclude(bad)
		if err == nil {
			t.Errorf("CheckLayerExclude(%q) works", bad)
			continue
		}
		if len(bad) == 1 && len(bad[0]) > 1 && strings.Contains(err.Error(), bad[0]) {
			t.Errorf("the error quotes the path: %v", err)
		}
	}
	list := make([]string, MaxLayerExclude)
	for i := range list {
		list[i] = "/x"
	}
	if err := CheckLayerExclude(list); err != nil {
		t.Errorf("%d exclusions: %v", len(list), err)
	}

	// The paths can have at most maxLayerExcludeBytes in all.
	long := "/" + strings.Repeat("a", MaxLayerPath-1)
	list = make([]string, maxLayerExcludeBytes/MaxLayerPath)
	for i := range list {
		list[i] = long
	}
	if err := CheckLayerExclude(list); err != nil {
		t.Errorf("exclusions of %d bytes: %v", maxLayerExcludeBytes, err)
	}
	if err := CheckLayerExclude(append(list, "/b")); err == nil || !strings.Contains(err.Error(), "in all") {
		t.Errorf("exclusions of more than %d bytes: %v", maxLayerExcludeBytes, err)
	}

	// A request with the largest valid list fits in one frame, also when
	// JSON writes each byte of the paths as 6 bytes.
	list = make([]string, MaxLayerExclude)
	for i := range list {
		list[i] = "/" + strings.Repeat("\x01", maxLayerExcludeBytes/MaxLayerExclude-1)
	}
	if err := CheckLayerExclude(list); err != nil {
		t.Fatalf("the largest list: %v", err)
	}
	if err := WriteJSON(io.Discard, Request{Op: OpLayerExport, Exclude: list}); err != nil {
		t.Errorf("the request with the largest list: %v", err)
	}
}

// CleanLayerExclude cleans the paths as the walker of the overlay package
// does, and refuses the root folder.
func TestCleanLayerExclude(t *testing.T) {
	got, err := CleanLayerExclude([]string{"home/agent/.cache/", "/a/../b", "//c/./d"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"/home/agent/.cache", "/b", "/c/d"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("CleanLayerExclude = %q, want %q", got, want)
	}
	if got, err := CleanLayerExclude(nil); err != nil || got != nil {
		t.Errorf("CleanLayerExclude(nil) = %q, %v", got, err)
	}
	for _, bad := range []string{"", "/", "/..", "a/.."} {
		if _, err := CleanLayerExclude([]string{bad}); err == nil {
			t.Errorf("CleanLayerExclude(%q) works", bad)
		}
	}
}

// FuzzCopyLayerStream reads random streams. CopyLayerStream must not panic,
// must not write more than the limit, and must accept only a stream with a
// complete layer and a valid end frame.
func FuzzCopyLayerStream(f *testing.F) {
	f.Add(writeLayer(f, layerData(100), 100, LayerEnd{OK: true, Entries: 1}), int64(0))
	// Small seeds keep the fuzzer fast. TestLayerRoundTrip tests frames of
	// MaxLayerData bytes.
	f.Add(slices.Concat(typedFrame(FrameLayerData, []byte("ab")), typedFrame(FrameLayerData, []byte("c")),
		typedFrame(FrameLayerEnd, []byte(`{"ok":true,"entries":2,"bytes":3,"skipped":["a/b"]}`))), int64(3))
	f.Add(writeLayer(f, layerData(10), 10, LayerEnd{Error: "boom", Code: LayerCodeLimit}), int64(5))
	f.Add(append(typedFrame(FrameLayerData, []byte("x")), typedFrame(FrameLayerEnd, []byte(`{"ok":true,"bytes":1}`))...), int64(1))
	f.Add(typedFrame(FrameLayerEnd, []byte(`{"ok":true,"bytes":0,"skipped":[""]}`)), int64(0))
	f.Add(binary.BigEndian.AppendUint32(nil, MaxFrame), int64(0))
	f.Add([]byte{0, 0, 0, 2, FrameLayerData, 'x', 0, 0, 0, 1, FrameLayerEnd}, int64(0))
	f.Fuzz(func(t *testing.T, wire []byte, max int64) {
		var out bytes.Buffer
		end, err := CopyLayerStream(bytes.NewReader(wire), &out, max)
		if max > 0 && int64(out.Len()) > max {
			t.Fatalf("wrote %d bytes over the limit %d", out.Len(), max)
		}
		if end.Bytes < 0 || end.Entries < 0 {
			t.Fatalf("negative counts: %+v", end)
		}
		switch {
		case err == nil:
			if !end.OK || end.Bytes != int64(out.Len()) || end.Error != "" || end.Code != "" {
				t.Fatalf("accepted %+v with %d bytes", end, out.Len())
			}
		case errors.Is(err, ErrLayerExport):
			if end.OK {
				t.Fatalf("ErrLayerExport with OK: %+v", end)
			}
		default:
			if end.OK || end.Bytes != int64(out.Len()) {
				t.Fatalf("error %v with %+v and %d bytes", err, end, out.Len())
			}
		}
		if len(end.Skipped) > MaxLayerSkipped || len(end.Error) > MaxLayerError {
			t.Fatalf("an end over the limits: %d skipped, %d error bytes", len(end.Skipped), len(end.Error))
		}
		for _, p := range end.Skipped {
			if p == "" || len(p) > MaxLayerPath {
				t.Fatalf("a bad skipped path of %d bytes", len(p))
			}
		}
	})
}
