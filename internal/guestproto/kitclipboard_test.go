package guestproto

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestKitClipboardRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	data := []byte("hello\x00world")
	req := KitClipboardRequest{Op: KitClipboardWrite, Type: "text/plain;charset=utf-8", Size: int64(len(data))}
	if err := WriteKitClipboardRequest(&buf, req, data); err != nil {
		t.Fatal(err)
	}
	got, gotData, err := ReadKitClipboardRequest(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if got != req || !bytes.Equal(gotData, data) {
		t.Fatalf("got %+v %q, want %+v %q", got, gotData, req, data)
	}

	buf.Reset()
	ans := KitClipboardAnswer{OK: true, Type: "image/png", Size: 3}
	if err := WriteKitClipboardAnswer(&buf, ans, []byte{1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	gotAns, gotData, err := ReadKitClipboardAnswer(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if gotAns.Type != "image/png" || !gotAns.OK || !bytes.Equal(gotData, []byte{1, 2, 3}) {
		t.Fatalf("got %+v %v", gotAns, gotData)
	}

	buf.Reset()
	if err := WriteKitClipboardAnswer(&buf, KitClipboardAnswer{OK: true, Types: []string{"text/plain", "TARGETS"}}, nil); err != nil {
		t.Fatal(err)
	}
	gotAns, _, err = ReadKitClipboardAnswer(&buf)
	if err != nil || len(gotAns.Types) != 2 {
		t.Fatalf("types answer: %+v %v", gotAns, err)
	}
}

func TestKitClipboardRequestCheck(t *testing.T) {
	bad := []KitClipboardRequest{
		{Op: "paste"},
		{Op: KitClipboardRead, Size: 1},
		{Op: KitClipboardWrite, Size: -1},
		{Op: KitClipboardWrite, Size: MaxKitClipboardBytes + 1},
		{Op: KitClipboardTypes, Type: "text/plain"},
		{Op: KitClipboardClear, Type: "text/plain"},
		{Op: KitClipboardRead, Type: "text/plain\n"},
		{Op: KitClipboardRead, Type: "a/b/c"},
		{Op: KitClipboardRead, Type: "/plain"},
		{Op: KitClipboardRead, Type: "-o"},
		{Op: KitClipboardRead, Type: "text/"},
		{Op: KitClipboardRead, Type: `text/"x"`},
		{Op: KitClipboardRead, Type: strings.Repeat("a", MaxKitClipboardType+1)},
	}
	for _, r := range bad {
		if r.Check() == nil {
			t.Errorf("Check(%+v) = nil, want an error", r)
		}
	}
	good := []KitClipboardRequest{
		{Op: KitClipboardRead},
		{Op: KitClipboardRead, Type: "UTF8_STRING"},
		{Op: KitClipboardWrite, Type: "image/png", Size: MaxKitClipboardBytes},
		{Op: KitClipboardTypes},
		{Op: KitClipboardClear},
	}
	for _, r := range good {
		if err := r.Check(); err != nil {
			t.Errorf("Check(%+v) = %v", r, err)
		}
	}
}

func TestReadKitClipboardRequestLimits(t *testing.T) {
	// A frame larger than the limit fails before it is read.
	var big bytes.Buffer
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], MaxKitClipboardHeader+1)
	big.Write(n[:])
	if _, _, err := ReadKitClipboardRequest(&big); err == nil {
		t.Fatal("a large frame was read")
	}
	// A size over the limit fails before the data is read.
	frame, _ := json.Marshal(map[string]any{"op": "write", "size": MaxKitClipboardBytes + 1})
	var b bytes.Buffer
	binary.BigEndian.PutUint32(n[:], uint32(len(frame)))
	b.Write(n[:])
	b.Write(frame)
	if _, _, err := ReadKitClipboardRequest(&b); err == nil {
		t.Fatal("a large write was taken")
	}
	// Short data is an error.
	b.Reset()
	frame, _ = json.Marshal(KitClipboardRequest{Op: KitClipboardWrite, Size: 10})
	binary.BigEndian.PutUint32(n[:], uint32(len(frame)))
	b.Write(n[:])
	b.Write(frame)
	b.WriteString("abc")
	if _, _, err := ReadKitClipboardRequest(&b); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("short data: %v", err)
	}
	// The writer refuses a size that is not the data length.
	if err := WriteKitClipboardRequest(io.Discard, KitClipboardRequest{Op: KitClipboardWrite, Size: 2}, []byte("a")); err == nil {
		t.Fatal("a wrong size was written")
	}
}

func TestKitClipboardAnswerCheck(t *testing.T) {
	if (KitClipboardAnswer{Error: "bad\ntext"}).Check() == nil {
		t.Error("an error text with a control character passed")
	}
	if (KitClipboardAnswer{Size: 1}).Check() == nil {
		t.Error("a failed answer with data passed")
	}
	if (KitClipboardAnswer{OK: true, Types: make([]string, MaxKitClipboardTypes+1)}).Check() == nil {
		t.Error("too many types passed")
	}
	a := KitClipboardError("line one\nline two " + strings.Repeat("é", 400))
	if err := a.Check(); err != nil {
		t.Fatalf("KitClipboardError gave an answer that is not valid: %v", err)
	}
	if strings.ContainsRune(a.Error, '\n') || len(a.Error) > maxKitClipboardError {
		t.Fatalf("KitClipboardError = %q", a.Error)
	}
}

func TestIsKitClipboardHelper(t *testing.T) {
	for _, n := range KitClipboardHelpers {
		if !IsKitClipboardHelper(n) {
			t.Errorf("%s is not a helper", n)
		}
	}
	for _, n := range []string{"sandpit-init", "xdg-open", "", "wl-copy2"} {
		if IsKitClipboardHelper(n) {
			t.Errorf("%q is a helper", n)
		}
	}
}

// FuzzKitClipboardRequest reads a request from untrusted bytes, as the
// daemon reads one from the guest. It must not panic. A request that it
// takes must pass Check, have at most MaxKitClipboardBytes of data, and
// give the same request after a write and a read.
func FuzzKitClipboardRequest(f *testing.F) {
	seed := func(r KitClipboardRequest, data []byte) {
		var b bytes.Buffer
		if err := WriteKitClipboardRequest(&b, r, data); err != nil {
			f.Fatal(err)
		}
		f.Add(b.Bytes())
	}
	seed(KitClipboardRequest{Op: KitClipboardRead}, nil)
	seed(KitClipboardRequest{Op: KitClipboardRead, Type: "image/png"}, nil)
	seed(KitClipboardRequest{Op: KitClipboardWrite, Type: "text/plain", Size: 5}, []byte("hello"))
	seed(KitClipboardRequest{Op: KitClipboardTypes}, nil)
	seed(KitClipboardRequest{Op: KitClipboardClear}, nil)
	f.Add([]byte{0, 0, 0, 2, '{', '}'})
	f.Add([]byte{0, 0, 0, 0})
	f.Add([]byte{0xff, 0xff, 0xff, 0xff})
	f.Add([]byte("\x00\x00\x00\x1f{\"op\":\"write\",\"size\":9999999999}"))
	f.Fuzz(func(t *testing.T, in []byte) {
		r, data, err := ReadKitClipboardRequest(bytes.NewReader(in))
		if err != nil {
			return
		}
		if err := r.Check(); err != nil {
			t.Fatalf("a request that does not pass Check was taken: %v", err)
		}
		if int64(len(data)) != r.Size || len(data) > MaxKitClipboardBytes {
			t.Fatalf("data %d bytes, size %d", len(data), r.Size)
		}
		var b bytes.Buffer
		if err := WriteKitClipboardRequest(&b, r, data); err != nil {
			t.Fatalf("write again: %v", err)
		}
		r2, data2, err := ReadKitClipboardRequest(&b)
		if err != nil || r2 != r || !bytes.Equal(data, data2) {
			t.Fatalf("round trip: %+v %v", r2, err)
		}
	})
}

func TestKitConfigDockerAuth(t *testing.T) {
	for _, c := range []struct {
		data string
		ok   bool
	}{
		{"", true},
		{`{"auths":{}}`, true},
		{`null`, false},
		{`[]`, false},
		{`{"auths":`, false},
		{`{"x":"` + strings.Repeat("a", MaxKitDockerAuth) + `"}`, false},
	} {
		kc := &KitConfig{DockerAuth: []byte(c.data)}
		if err := kc.Validate(); (err == nil) != c.ok {
			t.Errorf("Validate(%.20q) = %v, want ok %v", c.data, err, c.ok)
		}
	}
}
