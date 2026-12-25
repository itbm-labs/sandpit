package termlog

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// recorder returns a Recorder and the lines that it gave to the log.
func recorder(cols, rows int) (*Recorder, *[]string) {
	var log []string
	return New(cols, rows, func(l string) { log = append(log, l) }), &log
}

func write(r *Recorder, s string) { _, _ = r.Write([]byte(s)) }

func wantLines(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: lines\n%q\nwant\n%q", what, got, want)
	}
}

func TestLines(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		want     []string
	}{
		{"lines", "one\r\ntwo\r\n", []string{"one", "two"}},
		{"no end", "one\r\ntwo", []string{"one", "two"}},
		{"colours", "\x1b[1;31mred\x1b[0m \x1b[38;2;1;2;3mx\x1b[38:2::1:2:3my\x1b[m\r\n", []string{"red xy"}},
		{"title", "\x1b]0;title\x07a\x1b]8;;http://x\x1b\\b\x1bP+q\x1b\\c\r\n", []string{"abc"}},
		{"progress with CR", "10%\r20%\r100%\r\n", []string{"100%"}},
		{"erase to the end", "long text\rshort\x1b[K\r\n", []string{"short"}},
		{"backspace", "abd\bc\r\n", []string{"abc"}},
		{"tab", "a\tb\r\n", []string{"a       b"}},
		{"empty lines", "\r\n\r\na\r\n\r\n\r\n\r\nb\r\n\r\n", []string{"a", "", "b"}},
		{"trailing spaces", "a   \r\n", []string{"a"}},
		{"wrap", "0123456789abcdefghijXYZ\r\nn\r\n", []string{"0123456789abcdefghijXYZ", "n"}},
		{"full row", "0123456789\r\nn\r\n", []string{"0123456789", "n"}},
		{"wide", "日本語日本語\r\n", []string{"日本語日本語"}},
		{"emoji", "a\U0001F468\u200d\U0001F4BBb e\u0301\r\n", []string{"a\U0001F468\u200d\U0001F4BBb e\u0301"}},
		{"wide overwritten", "日本\rab\r\n", []string{"ab本"}},
		{"bad UTF-8", "a\xffb\xe6\x97c\r\n", []string{"abc"}},
		{"bidi and separators", "a\u202eb\u2028c\ufeffd\u009be\r\n", []string{"abcde"}},
		{"cancel", "\x1b[3\x18a\x1b]t\x1ab\r\n", []string{"ab"}},
		{"insert and delete", "abcf\b\x1b[2@de\x1b[1G\x1b[1P\x1b[1X\r\n", []string{" cdef"}},
		{"charset", "\x1b(B\x1b)0ok\x1b=\x1b>\r\n", []string{"ok"}},
		{"far column", "\x1b[999999999Cx\r\n", []string{"         x"}},
		{"many arguments", "\x1b[" + strings.Repeat("1;", 100) + "mx\r\n", []string{"x"}},
		{"vertical tab", "a\vb\r\n", []string{"a", " b"}},
	} {
		r, log := recorder(10, 4)
		write(r, tc.in)
		r.Close()
		wantLines(t, tc.name, *log, tc.want...)

		// One byte at a time gives the same.
		r, log = recorder(10, 4)
		for i := range len(tc.in) {
			write(r, tc.in[i:i+1])
		}
		r.Close()
		wantLines(t, tc.name+" in parts", *log, tc.want...)
	}
}

// TestAtOnce checks that the lines of a program that only writes lines go to
// the log at once.
func TestAtOnce(t *testing.T) {
	r, log := recorder(80, 24)
	write(r, "one\r\ntwo\r\n$ ")
	wantLines(t, "log", *log, "one", "two")
	wantLines(t, "screen", r.Screen(), "$")
	wantLines(t, "screen again", r.Screen(), "$")
	write(r, "ls\r\nfile\r\n$ ")
	wantLines(t, "log", *log, "one", "two", "$ ls", "file")
	r.Close()
	wantLines(t, "closed", *log, "one", "two", "$ ls", "file", "$")
}

// TestRedraw checks a program that writes its last lines again and again, as
// the agents do: the log has each line one time, in its last form.
func TestRedraw(t *testing.T) {
	r, log := recorder(40, 6)
	// eraseLines and a new frame, as Ink does it.
	frame := func(old int, static []string, dynamic ...string) {
		var b strings.Builder
		for i := range old {
			b.WriteString("\x1b[2K")
			if i < old-1 {
				b.WriteString("\x1b[1A")
			}
		}
		b.WriteString("\x1b[G")
		b.WriteString(strings.Join(append(static, dynamic...), "\r\n"))
		write(r, b.String())
	}
	write(r, "\x1b[?25l")
	frame(0, nil, "* Thinking 0", "> ")
	for i := range 50 {
		frame(2, nil, fmt.Sprintf("* Thinking %d", i), "> ")
	}
	var want []string
	for i := range 20 {
		l := fmt.Sprintf("answer %d", i)
		want = append(want, l)
		frame(2, []string{l}, fmt.Sprintf("* Writing %d", i), "> ")
	}
	if len(*log) < 10 || len(*log) > 20 {
		t.Errorf("%d lines before the end", len(*log))
	}
	wantLines(t, "log and screen", append(slices.Clone(*log), r.Screen()...), append(slices.Clone(want), "* Writing 19", ">")...)
	frame(2, nil, "Bye")
	r.Close()
	wantLines(t, "log", *log, append(want, "Bye")...)
}

// TestRedrawAll checks a program that clears the screen and the scrollback,
// and writes all its output again for each change.
func TestRedrawAll(t *testing.T) {
	r, log := recorder(40, 5)
	var text []string
	draw := func(status string) {
		write(r, "\x1b[2J\x1b[3J\x1b[H"+strings.Join(append(slices.Clone(text), status), "\r\n"))
	}
	var want []string
	for i := range 30 {
		text = append(text, fmt.Sprintf("line %d", i))
		for j := range 10 {
			draw(fmt.Sprintf("status %d %d", i, j))
		}
		if i%7 == 6 {
			r.Settle()
		}
	}
	want = append(want, text...)
	want = append(want, "status 29 9")
	r.Close()
	wantLines(t, "log", *log, want...)
}

// TestRedrawAllChange checks that a change in the middle of the text gives
// the lines from the change on, and only one time.
func TestRedrawAllChange(t *testing.T) {
	r, log := recorder(40, 3)
	write(r, "a\r\nb\r\nc\r\nd\r\ne\r\n")
	for range 5 {
		write(r, "\x1b[2J\x1b[3J\x1b[Ha\r\nb\r\nC\r\nd\r\ne\r\nf\r\n")
	}
	if r.Waiting().IsZero() {
		t.Error("no line waits")
	}
	wantLines(t, "before", *log, "a", "b", "c", "d", "e")
	wantLines(t, "screen", r.Screen(), "C", "d", "e", "f")
	r.Settle()
	if !r.Waiting().IsZero() {
		t.Error("a line waits")
	}
	r.Close()
	wantLines(t, "after", *log, "a", "b", "c", "d", "e", "C", "d", "e", "f")
}

// TestClear checks the commands clear and Ctrl-L: the log keeps the lines.
func TestClear(t *testing.T) {
	for _, seq := range []string{"\x1b[H\x1b[2J\x1b[3J", "\x1b[H\x1b[2J", "\x1b[H\x1b[J", "\x1bc"} {
		r, log := recorder(40, 5)
		write(r, "one\r\ntwo\r\n$ clear\r\n"+seq+"$ echo x\r\nx\r\n$ ")
		r.Close()
		wantLines(t, fmt.Sprintf("%q", seq), *log, "one", "two", "$ clear", "$ echo x", "x", "$")
	}
}

// TestPictures checks a program that clears the screen for each picture: the
// log gets the first, and the last one before each pause.
func TestPictures(t *testing.T) {
	r, log := recorder(40, 5)
	draw := func(i int) { write(r, fmt.Sprintf("\x1b[H\x1b[2Jload %d\r\nmemory %d", i, i)) }
	write(r, "$ top\r\n")
	for i := range 100 {
		draw(i)
	}
	r.Settle()
	for i := range 100 {
		draw(100 + i)
	}
	r.Close()
	wantLines(t, "log", *log, "$ top", "load 99", "memory 99", "load 199", "memory 199")
}

func TestAlternateScreen(t *testing.T) {
	r, log := recorder(20, 4)
	write(r, "$ vi\r\n\x1b[?1049h\x1b[Hold\x1b[2J\x1b[Hfile text\x1b[4;1H:q")
	wantLines(t, "screen", r.Screen(), "file text", "", ":q")
	wantLines(t, "log", *log, "$ vi")
	write(r, "\x1b[?1049l$ ls\r\n")
	r.Close()
	wantLines(t, "log", *log, "$ vi", "file text", "", ":q", "$ ls")
}

func TestScrollRegion(t *testing.T) {
	r, log := recorder(20, 4)
	write(r, "head\r\n\x1b[2;3r\x1b[2;1Ha\nb\nc\nd")
	write(r, "\x1b[r\x1b[4;1Hfoot")
	r.Close()
	// a and b scrolled out of a region that is not at the top: a terminal
	// also loses them.
	wantLines(t, "log", *log, "head", "  c", "   d", "foot")
	r, log = recorder(20, 3)
	write(r, "a\r\nb\r\nc\x1b[1;1H\x1b[Lnew\x1bMx\x1b[M\x1b[T\x1b[2S\x1b[u\x1b8")
	r.Close()
	if len(*log) == 0 {
		t.Error("no lines")
	}
}

func TestResize(t *testing.T) {
	r, log := recorder(20, 6)
	write(r, "\r\n\x1b[Aa\r\nb\r\nc\r\nd\r\ne\x1b[3;1H")
	if len(*log) != 0 {
		t.Fatalf("log = %q", *log)
	}
	r.Resize(10, 2)
	if c, w := r.Size(); c != 10 || w != 2 {
		t.Errorf("size %d %d", c, w)
	}
	r.Resize(30, 5)
	r.Resize(0, 0)
	r.Resize(1<<30, 1<<30)
	if c, w := r.Size(); c != MaxCols || w != MaxRows {
		t.Errorf("size %d %d", c, w)
	}
	r.Close()
	wantLines(t, "log", *log, "a", "d", "e", "b", "c")
}

func TestLongLine(t *testing.T) {
	r, log := recorder(80, 24)
	write(r, strings.Repeat("日", MaxLine)+"\r\n")
	r.Close()
	n := 0
	for _, l := range *log {
		if len(l) > MaxLine || !utf8.ValidString(l) {
			t.Errorf("a line of %d bytes", len(l))
		}
		n += len(l)
	}
	if n != 3*MaxLine {
		t.Errorf("%d bytes", n)
	}
}

func FuzzRecorder(f *testing.F) {
	for _, s := range []string{
		"a\r\nb", "\x1b[2J\x1b[3J\x1b[Ha\r\nb\r\n", "\x1b[?1049hx\x1b[?1049l", "\x1b[2;3r\x1b[H\x1b[L\x1b[M\x1b[2P\x1b[3@\x1b[X",
		"日本\x1b[1D\x1b[K\u0301", "\x1b]0;t\x07\x1bP\x1b\\\x1b[1;2;3:4m", "\x1b7\x1b8\x1bM\x1bD\x1bE\x1bc\t\b\v", "\x1b[S\x1b[T\x1b[5;5H\x1b[1J",
	} {
		f.Add([]byte(s), 10, 4, 3)
	}
	f.Fuzz(func(t *testing.T, data []byte, cols, rows, split int) {
		lines := 0
		r := New(cols%200, rows%100, func(l string) {
			lines++
			checkLine(t, l)
		})
		n := 0
		if len(data) > 0 {
			n = min(len(data), max(0, split)%(len(data)+1))
		}
		_, _ = r.Write(data[:n])
		for _, l := range r.Screen() {
			checkLine(t, l)
		}
		r.Resize(rows%100, cols%200)
		_, _ = r.Write(data[n:])
		r.Settle()
		_, _ = r.Write(data)
		before := lines
		screen := len(r.Screen())
		if lines != before {
			t.Error("Screen wrote to the log")
		}
		r.Close()
		if lines-before != screen {
			t.Errorf("Close gave %d lines, and Screen %d", lines-before, screen)
		}
	})
}

func checkLine(t *testing.T, l string) {
	t.Helper()
	if len(l) > MaxLine || !utf8.ValidString(l) {
		t.Errorf("bad line of %d bytes", len(l))
	}
	for _, c := range l {
		if !printable(c) {
			t.Errorf("the line %q has the character %U", l, c)
		}
	}
}
