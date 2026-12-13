package logs

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestParseLine(t *testing.T) {
	l := ParseLine([]byte(`{"time":"2026-12-13T08:00:00.123Z","level":"INFO","msg":"sandpitd starts","version":"1.0.0","pid":42,"ok":true,"sub":{"a":[1, 2]}}` + "\n"))
	if l.Time != "2026-12-13T08:00:00.123Z" || l.Level != "INFO" || l.Message != "sandpitd starts" {
		t.Fatalf("ParseLine = %+v", l)
	}
	want := []Field{{"version", "1.0.0"}, {"pid", "42"}, {"ok", "true"}, {"sub", `{"a":[1,2]}`}}
	if fmt.Sprint(l.Fields) != fmt.Sprint(want) {
		t.Fatalf("Fields = %v, want %v", l.Fields, want)
	}
}

func TestParseLineNotJSON(t *testing.T) {
	for in, want := range map[string]string{
		"panic: runtime error\r\n":          "panic: runtime error",
		`{"msg": "cut`:                      `{"msg": "cut`,
		`{"msg":"a"} trailing`:              `{"msg":"a"} trailing`,
		"[1,2]":                             "[1,2]",
		"bell\a and \x1b[31mred\u202e text": "bell  and  [31mred  text",
		"":                                  "",
	} {
		l := ParseLine([]byte(in))
		if l.Message != want || l.Level != "" || len(l.Fields) != 0 {
			t.Errorf("ParseLine(%q) = %+v, want message %q", in, l, want)
		}
	}
}

func TestParseLineCleans(t *testing.T) {
	l := ParseLine([]byte(`{"level":"warn","msg":"guest said \u001b[2J\u202ehi","host":"evil\nhost","k\u0007ey":"v"}`))
	if l.Level != "WARN" {
		t.Errorf("Level = %q", l.Level)
	}
	if strings.ContainsFunc(l.Message+l.Fields[0].Value+l.Fields[1].Key, unicode.IsControl) {
		t.Errorf("control characters stay: %+v", l)
	}
	if l.Message != "guest said  [2J hi" {
		t.Errorf("Message = %q", l.Message)
	}
	long := `{"msg":"x","v":"` + strings.Repeat("a", 3*maxValue) + `"}`
	l = ParseLine([]byte(long))
	if n := len(l.Fields[0].Value); n > maxValue+3 {
		t.Errorf("value has %d bytes, want at most %d", n, maxValue+3)
	}
	var many strings.Builder
	many.WriteString(`{"msg":"m"`)
	for i := range 200 {
		fmt.Fprintf(&many, `,"k%d":%d`, i, i)
	}
	many.WriteString("}")
	if l := ParseLine([]byte(many.String())); len(l.Fields) != MaxFields {
		t.Errorf("Fields = %d, want %d", len(l.Fields), MaxFields)
	}
}

func writeLog(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "sandpitd.log")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "")), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func msgs(p Page) []string {
	var out []string
	for _, l := range p.Lines {
		out = append(out, l.Message)
	}
	return out
}

func TestTail(t *testing.T) {
	var lines []string
	for i := range 10 {
		lines = append(lines, fmt.Sprintf(`{"level":"INFO","msg":"m%d"}`+"\n", i))
	}
	full := strings.Join(lines, "")
	p := writeLog(t, full, `{"msg":"partial`)
	page, err := Tail(p, 3)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(msgs(page), ","); got != "m7,m8,m9" {
		t.Fatalf("Tail = %s", got)
	}
	if page.Offset != int64(len(full)) {
		t.Fatalf("Offset = %d, want %d (the partial line is not read)", page.Offset, len(full))
	}
	page, err = Tail(p, 0)
	if err != nil || len(page.Lines) != 10 {
		t.Fatalf("Tail(0) = %d lines, %v", len(page.Lines), err)
	}
	if _, err := Tail(filepath.Join(t.TempDir(), "missing.log"), 1); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("Tail of a missing file = %v", err)
	}
	if _, err := Tail(t.TempDir(), 1); err == nil {
		t.Fatal("Tail of a folder = nil, want an error")
	}
}

func TestTailLargeFile(t *testing.T) {
	line := `{"msg":"` + strings.Repeat("x", 1000) + `"}` + "\n"
	var b strings.Builder
	for b.Len() < 3*MaxRead {
		b.WriteString(line)
	}
	b.WriteString(`{"msg":"last"}` + "\n")
	p := writeLog(t, b.String())
	page, err := Tail(p, MaxLines+500)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Lines) == 0 || len(page.Lines) > MaxLines {
		t.Fatalf("Tail = %d lines, want 1..%d", len(page.Lines), MaxLines)
	}
	if page.Lines[len(page.Lines)-1].Message != "last" {
		t.Fatalf("last line = %q", page.Lines[len(page.Lines)-1].Message)
	}
	for _, l := range page.Lines {
		if l.Message != "last" && len(l.Message) != 1000 {
			t.Fatalf("a part of a line was read: %d bytes", len(l.Message))
		}
	}
	if page.Offset != int64(b.Len()) {
		t.Fatalf("Offset = %d, want %d", page.Offset, b.Len())
	}
}

func TestAfter(t *testing.T) {
	p := writeLog(t, `{"msg":"a"}`+"\n", `{"msg":"b"}`+"\n")
	first, err := Tail(p, 10)
	if err != nil {
		t.Fatal(err)
	}
	page, err := After(p, first.Offset, 10)
	if err != nil || len(page.Lines) != 0 || page.Offset != first.Offset || page.Reset {
		t.Fatalf("After with no new lines = %+v, %v", page, err)
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"msg":"c"}` + "\n" + `{"msg":"d"}` + "\n" + `{"msg":"e`); err != nil {
		t.Fatal(err)
	}
	f.Close()
	page, err = After(p, first.Offset, 1)
	if err != nil || strings.Join(msgs(page), ",") != "c" {
		t.Fatalf("After(1) = %v, %v", msgs(page), err)
	}
	page, err = After(p, page.Offset, 10)
	if err != nil || strings.Join(msgs(page), ",") != "d" {
		t.Fatalf("After = %v, %v", msgs(page), err)
	}
	// Rotation: the file is new and shorter than the offset.
	if err := os.WriteFile(p, []byte(`{"msg":"new"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	page, err = After(p, page.Offset, 10)
	if err != nil || !page.Reset || strings.Join(msgs(page), ",") != "new" {
		t.Fatalf("After a rotation = %+v, %v", page, err)
	}
}

func TestAfterLongLine(t *testing.T) {
	p := writeLog(t, strings.Repeat("y", MaxRead+100))
	page, err := After(p, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Lines) != 1 || page.Offset != MaxRead {
		t.Fatalf("After of a long line = %d lines, offset %d", len(page.Lines), page.Offset)
	}
	if n := len(page.Lines[0].Message); n > maxMessage+3 {
		t.Fatalf("message has %d bytes", n)
	}
}

func FuzzParseLogLine(f *testing.F) {
	f.Add([]byte(`{"time":"2026-12-13T08:00:00Z","level":"INFO","msg":"sandpitd starts","pid":1}`))
	f.Add([]byte(`{"msg":"x","msg":"y","time":1,"level":null,"a":{"b":[1,"\u202e"]}}`))
	f.Add([]byte("plain text \x1b[31m\xff\xfe"))
	f.Add([]byte(`{"`))
	f.Add([]byte(`{"a":1}{"b":2}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		l := ParseLine(b)
		check := func(what, s string, limit int) {
			if !utf8.ValidString(s) {
				t.Fatalf("%s is not valid UTF-8: %q", what, s)
			}
			if strings.ContainsFunc(s, func(r rune) bool {
				return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029'
			}) {
				t.Fatalf("%s has a control character: %q", what, s)
			}
			if len(s) > limit+3 {
				t.Fatalf("%s has %d bytes, limit %d", what, len(s), limit)
			}
		}
		check("time", l.Time, 64)
		check("level", l.Level, 16)
		check("message", l.Message, maxMessage)
		if len(l.Fields) > MaxFields {
			t.Fatalf("%d fields", len(l.Fields))
		}
		for _, fl := range l.Fields {
			check("key", fl.Key, maxKey)
			check("value", fl.Value, maxValue)
		}
	})
}
