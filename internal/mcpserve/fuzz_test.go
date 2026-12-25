package mcpserve

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

// checkClean fails when text from cleanOutput or cleanFileText has bad
// UTF-8 or a character that a client must not get. keep holds the control
// characters that the text can have.
func checkClean(t *testing.T, text, keep string) {
	t.Helper()
	if !utf8.ValidString(text) {
		t.Fatalf("text %q is not valid UTF-8", text)
	}
	for _, r := range text {
		bad := unicode.IsControl(r) && !containsRune(keep, r) ||
			unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029' ||
			r >= 0xE0000 && r <= 0xE007F
		if bad {
			t.Fatalf("text %q has the character %U", text, r)
		}
	}
}

func containsRune(s string, r rune) bool {
	for _, c := range s {
		if c == r {
			return true
		}
	}
	return false
}

// FuzzReadOneFileTar reads a tar stream from the guest as file_read does.
// readOneFile must not panic, must keep its limit and must report the
// size and the cut of the file correctly.
func FuzzReadOneFileTar(f *testing.F) {
	file := func(entries ...tarEntry) []byte { return tarOf(f, entries...) }
	f.Add(file(regFile("f", 0o644, "hello\n")), uint16(100))
	f.Add(file(regFile("f", 0o644, "hello\n")), uint16(2))
	f.Add(file(regFile("f", 0o644, "ab€")), uint16(3))
	f.Add(file(tarEntry{hdr: tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "g", PAXRecords: map[string]string{"comment": "x"}}}, regFile("f", 0o600, "x")), uint16(10))
	f.Add(file(tarEntry{hdr: tar.Header{Typeflag: tar.TypeDir, Name: "d", Mode: 0o755}}), uint16(10))
	f.Add(file(tarEntry{hdr: tar.Header{Typeflag: tar.TypeSymlink, Name: "l", Linkname: "/x"}}), uint16(10))
	f.Add(file(tarEntry{hdr: tar.Header{Typeflag: tar.TypeReg, Name: "p", Format: tar.FormatPAX, PAXRecords: map[string]string{"path": "long/name"}, ModTime: time.Unix(1, 0)}, data: []byte("pax")}), uint16(10))
	short := file(regFile("f", 0o644, string(bytes.Repeat([]byte("x"), 1000))))
	f.Add(short[:600], uint16(2000))
	f.Add([]byte{}, uint16(10))
	f.Add(bytes.Repeat([]byte{0}, 1024), uint16(10))
	f.Fuzz(func(t *testing.T, data []byte, lim uint16) {
		limit := int64(lim%8192) + 1
		got, err := readOneFile(bytes.NewReader(data), limit)
		if err != nil {
			return
		}
		if got.size < 0 {
			t.Fatalf("size %d", got.size)
		}
		if int64(len(got.data)) != min(got.size, limit) {
			t.Fatalf("read %d bytes of a file of %d bytes with the limit %d", len(got.data), got.size, limit)
		}
		if got.truncated != (got.size > limit) {
			t.Fatalf("truncated %v for a file of %d bytes with the limit %d", got.truncated, got.size, limit)
		}
		if text, _, ok := cleanFileText(got.data, got.truncated); ok {
			checkClean(t, text, "\n\t\r")
		}
	})
}

// FuzzExecOutputRing writes the output of a command into a ring in
// chunks, and checks the ring and the reads from it against the whole
// stream. The text for a client must be clean.
func FuzzExecOutputRing(f *testing.F) {
	f.Add([]byte("hello world\n"), uint8(4), uint8(4), []byte{3, 1, 7})
	f.Add([]byte("\x1b[31mred\x1b[0m\r\nline\x07 €€€ \xff\xfe"), uint8(5), uint8(7), []byte{1})
	f.Add(bytes.Repeat([]byte("€"), 100), uint8(10), uint8(11), []byte{2, 5})
	f.Add([]byte("\x1b]0;title"), uint8(0), uint8(3), []byte{})
	f.Add([]byte("abc"), uint8(0), uint8(0), []byte{0})
	f.Add([]byte("hidden \U000E0049\U000E0047\U000E007F text"), uint8(8), uint8(8), []byte{9, 2})
	f.Fuzz(func(t *testing.T, data []byte, headCap, tailCap uint8, chunks []byte) {
		rg := newRing(int(headCap), int(tailCap))
		// Write data in chunks of the sizes in chunks, then the rest.
		rest := data
		for _, c := range chunks {
			if len(rest) == 0 {
				break
			}
			k := min(int(c), len(rest))
			if n, err := rg.Write(rest[:k]); n != k || err != nil {
				t.Fatalf("Write = %d, %v", n, err)
			}
			rest = rest[k:]
		}
		_, _ = rg.Write(rest)
		checkRing(t, rg, data)

		// Since gives the kept bytes at their offsets, and the skips
		// cover the lost bytes.
		total := rg.Total()
		head, tail, _ := rg.Parts()
		for _, limit := range []int{1, 3, 64, 1 << 20} {
			off := int64(0)
			for off < total {
				got, next, skipped := rg.Since(off, limit)
				if next <= off {
					t.Fatalf("Since(%d, %d) made no progress", off, limit)
				}
				start := off + skipped
				if skipped > 0 && start != total-int64(len(tail)) {
					t.Fatalf("Since(%d, %d) skipped to %d, want the tail at %d", off, limit, start, total-int64(len(tail)))
				}
				if start+int64(len(got)) != next || len(got) > limit {
					t.Fatalf("Since(%d, %d) = %d bytes, next %d, skipped %d", off, limit, len(got), next, skipped)
				}
				if !bytes.Equal(got, data[start:next]) {
					t.Fatalf("Since(%d, %d) = %q, want %q", off, limit, got, data[start:next])
				}
				off = next
			}
		}

		// readStream always makes progress, also with a cut character.
		for _, done := range []bool{false, true} {
			off := int64(0)
			for off < total {
				text, next, _ := readStream(rg, off, 1024, done)
				if next <= off {
					t.Fatalf("readStream(%d, done %v) made no progress", off, done)
				}
				checkClean(t, text, "\n\t")
				off = next
			}
		}
		text, omitted := joinParts(rg)
		if omitted != int64(len(data)-len(head)-len(tail)) {
			t.Fatalf("joinParts omitted %d", omitted)
		}
		checkClean(t, text, "\n\t")
		checkClean(t, cleanOutput(data), "\n\t")
	})
}

// FuzzMessageLines gives the lines of a client to messageLines, and checks
// that each line that it passes is one JSON-RPC message or batch of the
// input, and that each other line gets one answer.
func FuzzMessageLines(f *testing.F) {
	f.Add([]byte(`{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\nnot json\n\n{}\n[]\n"))
	f.Add([]byte(`[{"jsonrpc":"2.0","id":1,"method":"ping"}]` + "\r\n" + `{"jsonrpc":"2.0","method":"x"}`))
	f.Add([]byte(strings.Repeat("x\n", maxBadLines+1)))
	f.Add([]byte("12\n\"text\"\nnull\n" + strings.Repeat("y", 300) + "\n{\"jsonrpc\":\"2.0\",\"id\":null,\"method\":\"m\"}"))
	f.Fuzz(func(t *testing.T, data []byte) {
		const limit = 256
		var out bytes.Buffer
		m := newMessageLines(bytes.NewReader(data), &out, limit, slog.New(slog.DiscardHandler))
		got, err := io.ReadAll(m)
		if err != nil && !errors.Is(err, errBadLines) {
			t.Fatal(err)
		}
		passed := bytes.SplitAfter(got, []byte("\n"))
		passed = passed[:len(passed)-1]
		var want [][]byte
		bad, row := 0, 0
		for _, line := range bytes.SplitAfter(data, []byte("\n")) {
			if len(line) > limit {
				bad, row = bad+1, row+1
			} else if line = bytes.TrimSpace(line); len(line) == 0 {
				continue
			} else if json.Valid(line) && isMessage(line) {
				want, row = append(want, append(slices.Clone(line), '\n')), 0
			} else {
				bad, row = bad+1, row+1
			}
			if row == maxBadLines {
				break
			}
		}
		if !slices.EqualFunc(passed, want, bytes.Equal) {
			t.Fatalf("passed %q, want %q", passed, want)
		}
		if row == maxBadLines {
			// The last line ends the session with no answer.
			bad--
		}
		if (row == maxBadLines) != (err != nil) || bytes.Count(out.Bytes(), []byte("\n")) != bad {
			t.Fatalf("%d bad lines, error %v, answers %q", bad, err, out.String())
		}
	})
}
