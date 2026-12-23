package credentials

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

// scrubValue is a test secret with characters that JSON encoders escape.
const scrubValue = `sv-1234 "q" \b <a&b> c/d`

func TestScrubberForms(t *testing.T) {
	sc := NewScrubber([]byte(scrubValue))
	if sc == nil {
		t.Fatal("NewScrubber returned nil")
	}
	plainJSON, err := json.Marshal(scrubValue)
	if err != nil {
		t.Fatal(err)
	}
	htmlSafe := string(plainJSON[1 : len(plainJSON)-1])
	escaped := string(escapeValue([]byte(scrubValue), escapeJSON))
	forms := []string{
		scrubValue,
		htmlSafe,
		escaped,
		strings.ReplaceAll(htmlSafe, "/", `\/`),
		strings.ReplaceAll(escaped, "/", `\/`),
	}
	for _, f := range forms {
		text := "before " + f + " after"
		if !sc.Contains(text) {
			t.Errorf("Contains(%q) = false", f)
		}
		if got := sc.String(text); got != "before "+Redacted+" after" {
			t.Errorf("String(%q) = %q", f, got)
		}
	}
	if sc.Contains("before sv-1234 after") {
		t.Error("Contains finds a part of the value")
	}
	// A JSON document that holds the value as a string loses it.
	doc := `{"text":` + string(plainJSON) + `}`
	if got := sc.String(doc); strings.Contains(got, "sv-1234") {
		t.Errorf("String(doc) = %q", got)
	}
}

func TestScrubberShortAndNil(t *testing.T) {
	if sc := NewScrubber([]byte("short"), nil, []byte("")); sc != nil {
		t.Error("NewScrubber with short values is not nil")
	}
	var sc *Scrubber
	if sc.String("text") != "text" || sc.Contains("text") || sc.ContainsBytes([]byte("text")) {
		t.Error("a nil Scrubber changed or found text")
	}
	resp := &http.Response{Header: http.Header{"X": {"v"}}, Body: io.NopCloser(strings.NewReader("body"))}
	if err := sc.Response(resp, nil); err != nil {
		t.Fatal(err)
	}
	if err := NewScrubber([]byte(scrubValue)).Response(nil, nil); err != nil {
		t.Fatal(err)
	}
	if MinScrubLen != minRealLen {
		t.Error("MinScrubLen differs from the proxy limit")
	}
}

func TestScrubberNotUTF8(t *testing.T) {
	v := []byte("bin\xff\xfe-secret-value")
	sc := NewScrubber(v)
	if got := sc.String("a " + string(v) + " b"); got != "a "+Redacted+" b" {
		t.Errorf("String = %q", got)
	}
}

func TestScrubberStringFallback(t *testing.T) {
	// Each replacement makes a new match, so String stops after its
	// passes and returns Redacted.
	sc := NewScrubber([]byte("x" + Redacted + "y"))
	text := strings.Repeat("x", 6) + Redacted + strings.Repeat("y", 6)
	if got := sc.String(text); got != Redacted {
		t.Errorf("String = %q, want %q", got, Redacted)
	}
	// Two passes are enough here.
	if got := sc.String("xx" + Redacted + "yy"); got != Redacted {
		t.Errorf("String = %q", got)
	}
	// A value that Redacted holds: the replacement keeps the value, so
	// String returns "".
	sc = NewScrubber([]byte("redacted"))
	if got := sc.String("a redacted b"); got != "" {
		t.Errorf("String = %q, want empty", got)
	}
	if got := sc.String("clean text"); got != "clean text" {
		t.Errorf("String = %q", got)
	}
}

func TestValuesScrubber(t *testing.T) {
	inj := NewInjector(newTestStore(t, allSecrets()))
	sb := newTestSandbox(t)
	vals, err := inj.Load(sb)
	if err != nil {
		t.Fatal(err)
	}
	extra := []byte("extra-auth-value-123")
	sc := vals.Scrubber(extra)
	text := "a " + realAnthropic + " b " + string(extra) + " c " + realGitHub
	want := "a " + placeholder(sb, "anthropic") + " b " + Redacted + " c " + placeholder(sb, "github")
	if got := sc.String(text); got != want {
		t.Errorf("String = %q, want %q", got, want)
	}
	// An extra value wins over a binding with the same value.
	sc = vals.Scrubber([]byte(realOpenAI))
	if got := sc.String(realOpenAI); got != Redacted {
		t.Errorf("String = %q, want %q", got, Redacted)
	}
	// A nil Values knows only the extra values.
	var none *Values
	sc = none.Scrubber(extra)
	if got := sc.String(realAnthropic + string(extra)); got != realAnthropic+Redacted {
		t.Errorf("String = %q", got)
	}
	if none.Scrubber() != nil {
		t.Error("a nil Values with no extra values gave a Scrubber")
	}
}

func TestValuesScrubberCustom(t *testing.T) {
	sb, _, _, inj := customSetup(t)
	vals, err := inj.Load(sb)
	if err != nil {
		t.Fatal(err)
	}
	ph := customPlaceholder(t, sb, "tok")
	enc, err := json.Marshal(map[string]string{"v": realCustom})
	if err != nil {
		t.Fatal(err)
	}
	got := vals.Scrubber().String(string(enc))
	if strings.Contains(got, "cs-REAL") || !strings.Contains(got, ph) {
		t.Errorf("String = %q", got)
	}
}

func TestScrubberResponse(t *testing.T) {
	v1 := []byte("first-secret-value")
	v2 := []byte("second/secret/value")
	sc := NewScrubber(v1, v2)
	body := "start " + string(v1) + ` mid "` + strings.ReplaceAll(string(v2), "/", `\/`) + `" end ` + string(v1)
	resp := &http.Response{
		StatusCode:    200,
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        http.Header{"X-Echo": {"key=" + string(v1)}, "Content-Length": {"999"}},
		Body:          io.NopCloser(iotest.OneByteReader(strings.NewReader(body))),
		ContentLength: int64(len(body)),
		Trailer:       http.Header{"X-Trailer": nil},
	}
	calls := 0
	if err := sc.Response(resp, func() { calls++ }); err != nil {
		t.Fatal(err)
	}
	if got := resp.Header.Get("X-Echo"); got != "key="+Redacted {
		t.Errorf("header = %q", got)
	}
	if resp.ContentLength != -1 || resp.Header.Get("Content-Length") != "" {
		t.Errorf("Content-Length stays: %d %q", resp.ContentLength, resp.Header.Get("Content-Length"))
	}
	if !slices.Equal(resp.TransferEncoding, []string{"chunked"}) {
		t.Errorf("TransferEncoding = %v", resp.TransferEncoding)
	}
	resp.Trailer.Set("X-Trailer", string(v2))
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	want := "start " + Redacted + ` mid "` + Redacted + `" end ` + Redacted
	if string(got) != want {
		t.Errorf("body = %q, want %q", got, want)
	}
	if got := resp.Trailer.Get("X-Trailer"); got != Redacted {
		t.Errorf("trailer = %q", got)
	}
	if calls != 1 {
		t.Errorf("found ran %d times, want 1", calls)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestScrubberResponseSameLength(t *testing.T) {
	// A value with the length of Redacted and no JSON escapes keeps the
	// length of the body.
	v := []byte("abcdefghij")
	sc := NewScrubber(v)
	body := "x abcdefghij y"
	resp := &http.Response{
		StatusCode:    200,
		Header:        http.Header{"Content-Length": {"14"}},
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
	}
	found := false
	if err := sc.Response(resp, func() { found = true }); err != nil {
		t.Fatal(err)
	}
	if resp.ContentLength != 14 || resp.Header.Get("Content-Length") != "14" {
		t.Errorf("Content-Length changed: %d", resp.ContentLength)
	}
	got, _ := io.ReadAll(resp.Body)
	if string(got) != "x "+Redacted+" y" || !found {
		t.Errorf("body = %q, found %v", got, found)
	}
}

func TestScrubberResponseClean(t *testing.T) {
	sc := NewScrubber([]byte("first-secret-value"))
	resp := &http.Response{
		StatusCode:    200,
		Header:        http.Header{"X": {"clean"}},
		Body:          io.NopCloser(strings.NewReader("clean body")),
		ContentLength: 10,
	}
	if err := sc.Response(resp, func() { t.Error("found ran for a clean answer") }); err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	if string(got) != "clean body" {
		t.Errorf("body = %q", got)
	}
	// An answer with no body gets its header and trailer scrubbed.
	resp = &http.Response{Header: http.Header{"X": {"first-secret-value"}}, Body: http.NoBody,
		Trailer: http.Header{"T": {"first-secret-value"}}}
	if err := sc.Response(resp, nil); err != nil {
		t.Fatal(err)
	}
	if resp.Header.Get("X") != Redacted || resp.Trailer.Get("T") != Redacted {
		t.Errorf("header %v, trailer %v", resp.Header, resp.Trailer)
	}
}

type closeTracker struct {
	io.Reader
	closed bool
}

func (c *closeTracker) Close() error {
	c.closed = true
	return nil
}

func TestScrubberResponseRefused(t *testing.T) {
	v := []byte("first-secret-value")
	sc := NewScrubber(v)
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write([]byte("compressed " + string(v)))
	_ = zw.Close()
	body := &closeTracker{Reader: bytes.NewReader(buf.Bytes())}
	resp := &http.Response{
		StatusCode: 200,
		Header:     http.Header{"Content-Encoding": {"gzip"}, "X-Echo": {string(v)}},
		Body:       body,
	}
	if err := sc.Response(resp, nil); !errors.Is(err, ErrUnscrubbable) {
		t.Fatalf("err = %v, want ErrUnscrubbable", err)
	}
	if !body.closed {
		t.Error("the compressed body is not closed")
	}
	if resp.Header.Get("X-Echo") != Redacted {
		t.Error("the header of a refused answer keeps the value")
	}

	up := &closeTracker{Reader: strings.NewReader("frames")}
	resp = &http.Response{StatusCode: http.StatusSwitchingProtocols, Header: http.Header{}, Body: up}
	if err := sc.Response(resp, nil); !errors.Is(err, ErrUnscrubbable) {
		t.Fatalf("err = %v, want ErrUnscrubbable", err)
	}
	if !up.closed {
		t.Error("the upgraded connection is not closed")
	}

	// "identity" is no content coding.
	resp = &http.Response{StatusCode: 200, Header: http.Header{"Content-Encoding": {"identity"}},
		Body: io.NopCloser(strings.NewReader(string(v)))}
	if err := sc.Response(resp, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := io.ReadAll(resp.Body); string(got) != Redacted {
		t.Errorf("body = %q", got)
	}
}

func TestScrubValues(t *testing.T) {
	v := []byte("a-secret-to-remove")
	resp := &http.Response{
		StatusCode: 200,
		Header:     http.Header{"X": {string(v)}},
		Body:       io.NopCloser(strings.NewReader("<" + string(v) + ">")),
	}
	if err := ScrubValues(resp, [][]byte{v, []byte("short")}); err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	if string(got) != "<"+Redacted+">" || resp.Header.Get("X") != Redacted {
		t.Errorf("body %q, header %v", got, resp.Header)
	}
	resp = &http.Response{StatusCode: 200, Header: http.Header{"X": {"short"}}, Body: io.NopCloser(strings.NewReader("short"))}
	if err := ScrubValues(resp, [][]byte{[]byte("short")}); err != nil {
		t.Fatal(err)
	}
	if got, _ := io.ReadAll(resp.Body); string(got) != "short" {
		t.Error("a short value was scrubbed")
	}
}
