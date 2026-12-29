package credentials

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/klauspost/compress/flate"
	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zlib"
	"github.com/klauspost/compress/zstd"
)

// encode returns b in a content coding.
func encode(t testing.TB, coding string, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	var w io.WriteCloser
	var err error
	switch coding {
	case "gzip", "x-gzip":
		w = gzip.NewWriter(&buf)
	case "deflate":
		w = zlib.NewWriter(&buf)
	case "raw":
		w, err = flate.NewWriter(&buf, flate.DefaultCompression)
	case "zstd":
		w, err = zstd.NewWriter(&buf)
	default:
		t.Fatalf("coding %q", coding)
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// decode is the reverse of encode.
func decode(t testing.TB, coding string, b []byte) string {
	t.Helper()
	var r io.Reader
	var err error
	switch coding {
	case "gzip", "x-gzip":
		r, err = gzip.NewReader(bytes.NewReader(b))
	case "deflate":
		r, err = zlib.NewReader(bytes.NewReader(b))
	case "raw":
		r = flate.NewReader(bytes.NewReader(b))
	case "zstd":
		var d *zstd.Decoder
		if d, err = zstd.NewReader(bytes.NewReader(b)); err == nil {
			defer d.Close()
			r = d
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("decode %s: %v", coding, err)
	}
	return string(out)
}

// codedResponse is an HTTP/1.1 answer with the body b in a coding. The
// length is known when length is true.
func codedResponse(coding string, b []byte, length bool) *http.Response {
	if coding == "raw" {
		coding = "deflate"
	}
	resp := &http.Response{
		StatusCode: 200, ProtoMajor: 1, ProtoMinor: 1,
		Header:        http.Header{"Etag": {`"v1"`}, "Accept-Ranges": {"bytes"}},
		Body:          io.NopCloser(bytes.NewReader(b)),
		ContentLength: -1,
	}
	if coding != "" {
		resp.Header.Set("Content-Encoding", coding)
	}
	if length {
		resp.ContentLength = int64(len(b))
		resp.Header.Set("Content-Length", strconv.Itoa(len(b)))
	}
	return resp
}

func loadValues(t testing.TB) (*Values, *Sandbox) {
	t.Helper()
	sb, err := NewSandbox("box", []string{"anthropic", "github", "openai"})
	if err != nil {
		t.Fatal(err)
	}
	v, err := NewInjector(newTestStore(t, allSecrets())).Load(sb)
	if err != nil {
		t.Fatal(err)
	}
	return v, sb
}

// noise returns n bytes that do not compress.
func noise(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

// TestScrubHostUnchanged checks that an answer with no value keeps its bytes
// and its headers, for a bound host and for another host, with each coding,
// with a short and a long body.
func TestScrubHostUnchanged(t *testing.T) {
	v, _ := loadValues(t)
	for _, coding := range []string{"", "gzip", "x-gzip", "deflate", "raw", "zstd"} {
		for _, size := range []int{0, 100, 3 * maxReplaceBuffer} {
			for _, bound := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/%d/%v", coding, size, bound), func(t *testing.T) {
					raw := noise(size)
					if coding != "" {
						raw = encode(t, coding, raw)
					}
					resp := codedResponse(coding, raw, true)
					if err := v.ScrubHost(resp, bound); err != nil {
						t.Fatal(err)
					}
					got, err := io.ReadAll(resp.Body)
					if err != nil {
						t.Fatal(err)
					}
					if !bytes.Equal(got, raw) {
						t.Fatalf("the body changed: %d bytes, want %d", len(got), len(raw))
					}
					if err := resp.Body.Close(); err != nil {
						t.Fatal(err)
					}
					if resp.Header.Get("Etag") != `"v1"` || resp.Header.Get("Accept-Ranges") != "bytes" {
						t.Errorf("headers %v", resp.Header)
					}
					if coding == "" && size > maxReplaceBuffer && bound {
						// A placeholder can come later in the stream.
						return
					}
					if resp.ContentLength != int64(len(raw)) || resp.Header.Get("Content-Length") != strconv.Itoa(len(raw)) {
						t.Errorf("length %d, header %q, want %d", resp.ContentLength, resp.Header.Get("Content-Length"), len(raw))
					}
				})
			}
		}
	}
	if n := v.replace.inUse(v.sandbox); n != 0 {
		t.Errorf("%d bytes of the body limit stay in use", n)
	}
}

// TestScrubHostCoded checks that a value in a compressed answer of a bound
// host becomes its placeholder.
func TestScrubHostCoded(t *testing.T) {
	v, sb := loadValues(t)
	text := strings.Repeat("a ", 5000) + realAnthropic + " mid " + realGitHub + strings.Repeat(" b", 5000)
	want := strings.NewReplacer(realAnthropic, placeholder(sb, "anthropic"), realGitHub, placeholder(sb, "github")).Replace(text)
	for _, coding := range []string{"gzip", "deflate", "raw", "zstd"} {
		for _, length := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/%v", coding, length), func(t *testing.T) {
				resp := codedResponse(coding, encode(t, coding, []byte(text)), length)
				if err := v.ScrubHost(resp, true); err != nil {
					t.Fatal(err)
				}
				got, err := io.ReadAll(iotest.OneByteReader(resp.Body))
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
				if s := decode(t, coding, got); s != want {
					t.Fatalf("decoded body has %d bytes, want %d", len(s), len(want))
				}
				if resp.ContentLength != -1 || resp.Header.Get("Content-Length") != "" || !slices.Equal(resp.TransferEncoding, []string{"chunked"}) {
					t.Errorf("length %d %v", resp.ContentLength, resp.Header)
				}
				if resp.Header.Get("Etag") != `W/"v1"` || resp.Header.Get("Accept-Ranges") != "" {
					t.Errorf("a changed body keeps its validators: %v", resp.Header)
				}
			})
		}
	}
	if n := v.replace.inUse(v.sandbox); n != 0 {
		t.Errorf("%d bytes of the body limit stay in use", n)
	}
}

// skippable returns a zstd frame that a decoder skips, with the data b.
func skippable(b []byte) []byte {
	h := binary.LittleEndian.AppendUint32(nil, 0x184d2a5f)
	return append(binary.LittleEndian.AppendUint32(h, uint32(len(b))), b...)
}

// decodeAll decodes b and the data after its end, and also gives b itself. A
// client can read all of it.
func decodeAll(coding string, b []byte) []byte {
	out := slices.Clone(b)
	for src := bytes.NewReader(b); src.Len() > 0; {
		before := src.Len()
		var r io.Reader
		var err error
		switch coding {
		case "gzip", "x-gzip":
			r, err = gzip.NewReader(src)
		case "deflate":
			r, err = zlib.NewReader(src)
		case "raw":
			r = flate.NewReader(src)
		case "zstd":
			var d *zstd.Decoder
			if d, err = zstd.NewReader(src, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(1<<27)); err == nil {
				defer d.Close()
				r = d
			}
		default:
			return out
		}
		if err != nil {
			return out
		}
		text, err := io.ReadAll(io.LimitReader(r, 1<<22))
		out = append(out, text...)
		if err != nil || src.Len() == before {
			return out
		}
	}
	return out
}

// TestScrubHostCodedHidden checks the parts of a compressed body that a
// decoder does not give as text: the data after the end of the stream, the
// comment of gzip and the frames that zstd skips. A client can read a value
// in them.
func TestScrubHostCodedHidden(t *testing.T) {
	v, sb := loadValues(t)
	value := []byte(realAnthropic)
	comment := func(text []byte) []byte {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		w.Comment = realAnthropic
		_, _ = w.Write(text)
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	for _, size := range []struct {
		name string
		text []byte
	}{{"short", []byte("text")}, {"long", noise(2 * maxReplaceBuffer)}} {
		of := func(coding string, b []byte) []byte { return encode(t, coding, b) }
		withValue := slices.Concat(size.text, value)
		for _, c := range []struct {
			name, coding string
			body         []byte
		}{
			{"zstd, a skipped frame, then a value", "zstd", slices.Concat(skippable([]byte("x")), of("zstd", withValue))},
			{"zstd, a value in a skipped frame at the start", "zstd", slices.Concat(skippable(value), of("zstd", size.text))},
			{"zstd, a value in a skipped frame at the end", "zstd", slices.Concat(of("zstd", size.text), skippable(value))},
			{"zstd, a second frame", "zstd", slices.Concat(of("zstd", size.text), of("zstd", value))},
			{"gzip, a comment", "gzip", comment(size.text)},
			{"gzip, a second member", "gzip", slices.Concat(of("gzip", size.text), of("gzip", value))},
			{"zlib, a second stream", "deflate", slices.Concat(of("deflate", size.text), of("deflate", value))},
			{"zlib, text after the end", "deflate", slices.Concat(of("deflate", size.text), value)},
			{"deflate, a second stream", "raw", slices.Concat(of("raw", size.text), of("raw", value))},
			{"deflate, text after the end", "raw", slices.Concat(of("raw", size.text), value)},
		} {
			for _, length := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/%s/%v", c.name, size.name, length), func(t *testing.T) {
					if !bytes.Contains(decodeAll(c.coding, c.body), value) {
						t.Fatal("the test body has no value")
					}
					resp := codedResponse(c.coding, c.body, length)
					if err := v.ScrubHost(resp, true); err != nil {
						t.Fatal(err)
					}
					got, err := io.ReadAll(resp.Body)
					if bytes.Contains(decodeAll(c.coding, got), value) {
						t.Fatal("the guest can read the value")
					}
					if size.name == "long" && length {
						// The guest has a part of the body and its length, so
						// the body ends with an error.
						if err == nil {
							t.Fatal("the body ends with no error")
						}
						return
					}
					// Only the text that the coding gives stays.
					if err != nil {
						t.Fatal(err)
					}
					text := strings.TrimSuffix(decode(t, c.coding, got), placeholder(sb, "anthropic"))
					if text != string(size.text) {
						t.Fatalf("the text has %d bytes, want %d", len(text), len(size.text))
					}
				})
			}
		}
	}

	// A frame that zstd skips does not change the body when it has no value.
	body := slices.Concat(skippable([]byte("x")), encode(t, "zstd", []byte("text")))
	resp := codedResponse("zstd", body, true)
	if err := v.ScrubHost(resp, true); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(resp.Body); err != nil || !bytes.Equal(got, body) {
		t.Errorf("a body with no value changed: %q %v", got, err)
	}
	resp = codedResponse("zstd", body, true)
	DecodeResponse(resp)
	if got, err := io.ReadAll(resp.Body); err != nil || string(got) != "text" {
		t.Errorf("DecodeResponse gives %q %v", got, err)
	}
}

// TestScrubHostCodedLong checks that a value in a long compressed body never
// goes to the guest: the body ends before it.
func TestScrubHostCodedLong(t *testing.T) {
	v, _ := loadValues(t)
	for _, coding := range []string{"gzip", "deflate", "raw", "zstd"} {
		t.Run(coding, func(t *testing.T) {
			plain := slices.Concat(noise(2*maxReplaceBuffer), []byte(realAnthropic), noise(maxReplaceBuffer))
			raw := encode(t, coding, plain)
			resp := codedResponse(coding, raw, true)
			if err := v.ScrubHost(resp, true); err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(resp.Body)
			if !errors.Is(err, errScrubFound) {
				t.Fatalf("read %d bytes, error %v", len(got), err)
			}
			if len(got) == 0 || !bytes.HasPrefix(raw, got) {
				t.Fatalf("%d bytes that are not the start of the body", len(got))
			}
			// All that a client can decode has no part of the value.
			var r io.Reader = flate.NewReader(bytes.NewReader(got))
			switch coding {
			case "gzip":
				r, err = gzip.NewReader(bytes.NewReader(got))
			case "deflate":
				r, err = zlib.NewReader(bytes.NewReader(got))
			case "zstd":
				var d *zstd.Decoder
				d, err = zstd.NewReader(bytes.NewReader(got))
				r = d
			default:
				err = nil
			}
			if err != nil {
				t.Fatal(err)
			}
			seen, _ := io.ReadAll(r)
			if !bytes.HasPrefix(plain, seen) || len(seen) > 2*maxReplaceBuffer {
				t.Fatalf("the guest decodes %d bytes, the value starts at %d", len(seen), 2*maxReplaceBuffer)
			}
		})
	}
}

// TestScrubHostNotCoded checks a server that names a coding for a body that
// has none.
func TestScrubHostNotCoded(t *testing.T) {
	v, sb := loadValues(t)
	for _, coding := range []string{"gzip", "zstd"} {
		for _, length := range []bool{true, false} {
			resp := codedResponse(coding, []byte("key "+realOpenAI), length)
			if err := v.ScrubHost(resp, true); err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(resp.Body)
			if want := "key " + placeholder(sb, "openai"); err != nil || string(got) != want {
				t.Fatalf("%s %v: %q %v", coding, length, got, err)
			}
			if length && resp.ContentLength != int64(len(got)) {
				t.Errorf("length %d, want %d", resp.ContentLength, len(got))
			}
		}
	}
}

// TestScrubHostRefused checks the answers that the gateway cannot check.
func TestScrubHostRefused(t *testing.T) {
	v, _ := loadValues(t)
	gz := encode(t, "gzip", []byte("text"))
	cases := []struct {
		name string
		resp func() *http.Response
		want string
	}{
		{"unknown coding", func() *http.Response { return codedResponse("br", []byte("xx"), true) }, `coding "br"`},
		{"two codings", func() *http.Response { return codedResponse("gzip, gzip", gz, true) }, `coding "gzip, gzip"`},
		{"a part", func() *http.Response {
			r := codedResponse("gzip", gz, true)
			r.StatusCode = http.StatusPartialContent
			r.Header.Set("Content-Range", "bytes 0-9/100")
			return r
		}, "no Range header"},
		{"bad data", func() *http.Response {
			return codedResponse("gzip", append(slices.Clone(gz[:12]), 0xff, 0xff, 0xff), true)
		}, "cannot decode"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := tc.resp()
			cl := &closeCounter{Reader: resp.Body}
			resp.Body = cl
			err := v.ScrubHost(resp, true)
			var se *ScrubError
			if !errors.As(err, &se) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v", err)
			}
			if cl.n == 0 {
				t.Error("the body stays open")
			}
			// The answer of a host with no value does not change.
			resp = tc.resp()
			if err := v.ScrubHost(resp, false); err != nil {
				t.Fatalf("a host that is not bound: %v", err)
			}
		})
	}
	if n := v.replace.inUse(v.sandbox); n != 0 {
		t.Errorf("%d bytes of the body limit stay in use", n)
	}
}

type closeCounter struct {
	io.Reader
	n int
}

func (c *closeCounter) Close() error { c.n++; return nil }

// TestScrubHostBomb checks the limit of the decoded size.
func TestScrubHostBomb(t *testing.T) {
	oldBase, oldRatio := decodeBase, decodeRatio
	decodeBase, decodeRatio = 1<<20, 10
	t.Cleanup(func() { decodeBase, decodeRatio = oldBase, oldRatio })
	v, _ := loadValues(t)
	for _, coding := range []string{"gzip", "deflate", "zstd"} {
		raw := encode(t, coding, make([]byte, 64<<20))
		resp := codedResponse(coding, raw, true)
		if err := v.ScrubHost(resp, true); !errors.Is(err, errScrubBomb) {
			t.Errorf("%s with a known length: %v", coding, err)
		}
		resp = codedResponse(coding, raw, false)
		if err := v.ScrubHost(resp, true); err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, resp.Body); !errors.Is(err, errScrubBomb) {
			t.Errorf("%s as a stream: %v", coding, err)
		}
	}
}

// TestScrubHostStream checks that a compressed event stream goes to the
// guest event by event.
func TestScrubHostStream(t *testing.T) {
	v, sb := loadValues(t)
	pr, pw := io.Pipe()
	resp := codedResponse("gzip", nil, false)
	resp.Body = pr
	if err := v.ScrubHost(resp, true); err != nil {
		t.Fatal(err)
	}
	zw := gzip.NewWriter(pw)
	events := make(chan string)
	go func() {
		defer close(events)
		zr, err := gzip.NewReader(resp.Body)
		if err != nil {
			t.Error(err)
			return
		}
		buf := make([]byte, 4096)
		for {
			n, err := zr.Read(buf)
			if n > 0 {
				events <- string(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	for i := range 3 {
		fmt.Fprintf(zw, "data: %d %s\n\n", i, realOpenAI)
		if err := zw.Flush(); err != nil {
			t.Fatal(err)
		}
		select {
		case e := <-events:
			if want := fmt.Sprintf("data: %d %s\n\n", i, placeholder(sb, "openai")); e != want {
				t.Fatalf("event %q, want %q", e, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the event waits for more data")
		}
	}
	_ = zw.Close()
	_ = pw.Close()
	for e := range events {
		t.Fatalf("more data: %q", e)
	}
}

// TestScrubHostLength checks the length of a plain answer with a value.
func TestScrubHostLength(t *testing.T) {
	v, sb := loadValues(t)
	body := "a " + realAnthropic + " z"
	resp := codedResponse("", []byte(body), true)
	if err := v.ScrubHost(resp, true); err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	if string(got) != "a "+placeholder(sb, "anthropic")+" z" || resp.ContentLength != int64(len(got)) || resp.Header.Get("Content-Length") != strconv.Itoa(len(got)) {
		t.Errorf("bound host: %q, length %d %q", got, resp.ContentLength, resp.Header.Get("Content-Length"))
	}
	resp = codedResponse("", []byte(body), true)
	if err := v.ScrubHost(resp, false); err != nil {
		t.Fatal(err)
	}
	got, _ = io.ReadAll(resp.Body)
	if strings.Contains(string(got), realAnthropic) || len(got) != len(body) || resp.ContentLength != int64(len(body)) {
		t.Errorf("other host: %q, length %d", got, resp.ContentLength)
	}
}

func TestDecodeResponse(t *testing.T) {
	for _, coding := range []string{"gzip", "deflate", "raw", "zstd"} {
		resp := codedResponse(coding, encode(t, coding, []byte("a token answer")), true)
		DecodeResponse(resp)
		got, err := io.ReadAll(resp.Body)
		if err != nil || string(got) != "a token answer" || resp.Header.Get("Content-Encoding") != "" || resp.ContentLength != -1 {
			t.Errorf("%s: %q %v %v", coding, got, err, resp.Header)
		}
	}
	resp := codedResponse("br", []byte("xx"), true)
	DecodeResponse(resp)
	if resp.Header.Get("Content-Encoding") != "br" || resp.ContentLength != 2 {
		t.Errorf("an unknown coding changed: %v", resp.Header)
	}
}

// FuzzScrubHost checks that no answer of a server makes the scrub fail in
// another way than with an error, and that no value goes through in a body
// that a client can decode.
func FuzzScrubHost(f *testing.F) {
	for _, c := range []string{"gzip", "deflate", "raw", "zstd"} {
		f.Add(c, encode(f, c, []byte("x "+realGitHub+" y")), true)
		f.Add(c, encode(f, c, []byte("text")), false)
	}
	for _, length := range []bool{true, false} {
		value := []byte(realGitHub)
		f.Add("zstd", slices.Concat(skippable([]byte("x")), encode(f, "zstd", value)), length)
		f.Add("zstd", slices.Concat(skippable(value), encode(f, "zstd", []byte("text"))), length)
		f.Add("zstd", slices.Concat(encode(f, "zstd", []byte("text")), skippable(value)), length)
		f.Add("deflate", slices.Concat(encode(f, "deflate", []byte("text")), encode(f, "deflate", value)), length)
		f.Add("raw", slices.Concat(encode(f, "raw", []byte("text")), encode(f, "raw", value)), length)
	}
	f.Add("br", []byte("x"), true)
	f.Add("gzip", []byte{0x1f, 0x8b, 8, 0, 0, 0, 0, 0, 0, 0}, false)
	v, _ := loadValues(f)
	f.Fuzz(func(t *testing.T, coding string, body []byte, length bool) {
		if len(body) > 1<<16 {
			t.Skip()
		}
		resp := codedResponse(coding, body, length)
		if err := v.ScrubHost(resp, true); err != nil {
			var se *ScrubError
			if !errors.As(err, &se) {
				t.Fatalf("error %v", err)
			}
			return
		}
		got, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		if err != nil {
			return
		}
		out := codedResponse(coding, got, false)
		DecodeResponse(out)
		text, _ := io.ReadAll(io.LimitReader(out.Body, 1<<20))
		if bytes.Contains(text, []byte(realGitHub)) {
			t.Fatalf("a value is in the answer")
		}
		if bytes.Contains(decodeAll(coding, got), []byte(realGitHub)) {
			t.Fatalf("a value is in the answer, in a part that is not text")
		}
		if length && resp.ContentLength >= 0 && resp.ContentLength != int64(len(got)) {
			t.Fatalf("length %d, body %d", resp.ContentLength, len(got))
		}
	})
}

// repeated reads head, then n bytes that repeat unit.
type repeated struct {
	head, unit []byte
	n, off     int
}

func (r *repeated) Read(p []byte) (int, error) {
	if len(r.head) > 0 {
		n := copy(p, r.head)
		r.head = r.head[n:]
		return n, nil
	}
	if r.n <= 0 {
		return 0, io.EOF
	}
	p = p[:min(len(p), r.n)]
	for i := range p {
		p[i] = r.unit[r.off%len(r.unit)]
		r.off++
	}
	r.n -= len(p)
	return len(p), nil
}

// A body can have much data that gives no text. The gateway holds the
// compressed data until it has checked the text, so a server could fill the
// memory with it. A decoder skips all of this data in one read.
func TestScrubHostCodedNoText(t *testing.T) {
	v, _ := loadValues(t)
	const size = 64 << 20
	frame := binary.LittleEndian.AppendUint32(nil, 0x184d2a5f)
	frame = binary.LittleEndian.AppendUint32(frame, size)
	for _, c := range []struct {
		name, coding string
		head, unit   []byte
	}{
		{"zstd, a skipped frame at the start", "zstd", frame, []byte{0}},
		{"zstd, a skipped frame after the text", "zstd", slices.Concat(encode(t, "zstd", []byte("text")), frame), []byte{0}},
		{"gzip, members with no text", "gzip", encode(t, "gzip", []byte("text")), encode(t, "gzip", nil)},
		{"deflate, blocks with no text", "raw", nil, []byte{0, 0, 0, 0xff, 0xff}},
	} {
		t.Run(c.name, func(t *testing.T) {
			resp := codedResponse(c.coding, nil, true)
			resp.Body = io.NopCloser(&repeated{head: c.head, unit: c.unit, n: size})
			resp.ContentLength = int64(len(c.head)) + size
			resp.Header.Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
			if err := v.ScrubHost(resp, true); err != nil {
				t.Fatal(err)
			}
			if _, err := io.Copy(io.Discard, resp.Body); !errors.Is(err, errScrubBomb) {
				t.Errorf("the body ends with %v, want %v", err, errScrubBomb)
			}
			b := resp.Body.(readCloser).Reader.(*scanBody)
			if n := b.held.Cap() + b.ready.Cap(); n > 6*maxHeldBody {
				t.Errorf("the gateway held %d MiB, the limit is %d MiB", n>>20, maxHeldBody>>20)
			}
		})
	}
}
