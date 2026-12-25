package guestproto

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestReviewSyncRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	items := []struct {
		s    ReviewSync
		data string
	}{
		{ReviewSync{Path: "src/a.txt", Have: testDigest, SHA256: testDigest, Size: 5, Mode: 0o644, Time: 7}, "hello"},
		{ReviewSync{Path: "new", SHA256: testDigest}, ""},
		{ReviewSync{Path: "gone", Have: testDigest, Remove: true}, ""},
	}
	for _, it := range items {
		if err := WriteReviewSync(&buf, it.s, []byte(it.data)); err != nil {
			t.Fatal(err)
		}
	}
	whole := bytes.Clone(buf.Bytes())
	for _, it := range items {
		s, data, err := ReadReviewSync(&buf)
		if err != nil || s != it.s || string(data) != it.data {
			t.Errorf("got %+v %q, %v; want %+v %q", s, data, err, it.s, it.data)
		}
	}
	if _, _, err := ReadReviewSync(&buf); !errors.Is(err, io.EOF) {
		t.Errorf("at the end: %v", err)
	}
	first := 4 + int(whole[3]) + int(whole[2])<<8
	for _, n := range []int{2, 10, first + 3} {
		if _, _, err := ReadReviewSync(bytes.NewReader(whole[:n])); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("with %d bytes: %v", n, err)
		}
	}
}

func TestCheckReviewSync(t *testing.T) {
	for name, s := range map[string]ReviewSync{
		"no path":         {SHA256: testDigest},
		"parent":          {Path: "../a", SHA256: testDigest},
		"absolute":        {Path: "/a", SHA256: testDigest},
		"no digest":       {Path: "a"},
		"bad digest":      {Path: "a", SHA256: "x"},
		"bad have":        {Path: "a", SHA256: testDigest, Have: "x"},
		"negative size":   {Path: "a", SHA256: testDigest, Size: -1},
		"large":           {Path: "a", SHA256: testDigest, Size: MaxReviewSyncBytes + 1},
		"setuid":          {Path: "a", SHA256: testDigest, Mode: 0o4755},
		"remove nothing":  {Path: "a", Remove: true},
		"remove and size": {Path: "a", Remove: true, Have: testDigest, Size: 1},
	} {
		if CheckReviewSync(s) == nil {
			t.Errorf("%s: no error", name)
		}
		if err := WriteReviewSync(io.Discard, s, nil); err == nil {
			t.Errorf("%s: WriteReviewSync wrote it", name)
		}
	}
	if err := WriteReviewSync(io.Discard, ReviewSync{Path: "a", SHA256: testDigest, Size: 2}, []byte("abc")); err == nil {
		t.Error("WriteReviewSync wrote content of another size")
	}
}

func TestReadReviewSynced(t *testing.T) {
	read := func(payload string) (ReviewSynced, error) {
		return ReadReviewSynced(bytes.NewReader(fsFrameOf([]byte(payload))))
	}
	for _, r := range []string{SyncDone, SyncChanged, SyncBusy, SyncFailed} {
		if got, err := read(`{"result":"` + r + `"}`); err != nil || got.Result != r {
			t.Errorf("%s: %+v, %v", r, got, err)
		}
	}
	if got, err := read(`{"result":"\u001b[2J"}`); err != nil || got.Result != SyncFailed {
		t.Errorf("an unknown result: %+v, %v", got, err)
	}
	if _, err := read(`{"result":"secret`); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("bad JSON: %v", err)
	}
	if _, err := ReadReviewSynced(strings.NewReader("")); !errors.Is(err, io.EOF) {
		t.Errorf("no frame: %v", err)
	}
}

func FuzzReviewSync(f *testing.F) {
	f.Add([]byte(`{"path":"a/b","have":"`+testDigest+`","sha256":"`+testDigest+`","size":3,"mode":420,"time":5}`), []byte("abc"))
	f.Add([]byte(`{"path":"a","have":"`+testDigest+`","remove":true}`), []byte{})
	f.Add([]byte(`{"path":"a","sha256":"`+testDigest+`","size":9999999999}`), []byte{})
	f.Add([]byte(`{"result":"done"}`), []byte{})
	f.Fuzz(func(t *testing.T, payload, data []byte) {
		if r, err := ReadReviewSynced(bytes.NewReader(fsFrameOf(payload))); err == nil {
			switch r.Result {
			case SyncDone, SyncChanged, SyncBusy, SyncFailed:
			default:
				t.Fatalf("the result %q", r.Result)
			}
		}
		s, got, err := ReadReviewSync(bytes.NewReader(append(fsFrameOf(payload), data...)))
		if err != nil {
			return
		}
		if err := CheckReviewSync(s); err != nil || int64(len(got)) != s.Size {
			t.Fatalf("took %+v with %d bytes: %v", s, len(got), err)
		}
	})
}
