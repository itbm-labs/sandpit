package agentstate

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// feed gives s to a new filter in parts of n bytes, or at one time when n
// is 0.
func feed(s string, n int) (string, []Note, *Filter) {
	f := &Filter{}
	var out []byte
	var notes []Note
	for len(s) > 0 {
		m := len(s)
		if n > 0 && n < m {
			m = n
		}
		o, ns := f.Feed([]byte(s[:m]))
		out, notes = append(out, o...), append(notes, ns...)
		s = s[m:]
	}
	return string(out), notes, f
}

func TestFilter(t *testing.T) {
	tests := []struct {
		name  string
		in    string
		out   string // "=" is the same as in
		notes []Note
	}{
		{"text", "hello\r\nwörld \x1b[31mred\x1b[0m", "=", nil},
		{"bell", "a\x07b", "=", []Note{{Bell: true}}},
		{"bell in a control sequence", "\x1b[3\x071m", "=", []Note{{Bell: true}}},
		{"title", "\x1b]0;a title\x07x\x1b]2;b\x1b\\y", "=", nil},
		{"title that starts as a notification", "\x1b]99999;a\x07\x1b]7;file://h/p\x07\x1b]77;a\x07", "=", nil},
		{"clipboard and colour", "\x1b]52;c;aGk=\x07\x1b]11;?\x1b\\", "=", nil},
		{"OSC 9", "a\x1b]9;Task done\x07b", "ab", []Note{{Body: "Task done"}}},
		{"OSC 9 with ST", "a\x1b]9;Task done\x1b\\b", "ab", []Note{{Body: "Task done"}}},
		{"progress", "\x1b]9;4;1;50\x07\x1b]9;4;0\x1b\\\x1b]9;12\x07", "=", nil},
		{"a number is not a code", "\x1b]9;42 tests\x07\x1b]9;13;x\x07", "", []Note{{Body: "42 tests"}, {Body: "13;x"}}},
		{"OSC 777", "\x1b]777;notify;Claude Code;Needs; input\x07", "", []Note{{Title: "Claude Code", Body: "Needs; input"}}},
		{"another OSC 777", "\x1b]777;precmd\x07\x1b]777;container;push\x07", "=", nil},
		{"OSC 99", "\x1b]99;;Hello\x1b\\", "", []Note{{Title: "Hello"}}},
		{"OSC 99 in parts", "\x1b]99;i=1:d=0;Claude\x1b\\\x1b]99;i=1:d=0:p=icon:e=1;AAAA\x1b\\x\x1b]99;i=1:p=body;Waits\x1b\\", "x", []Note{{Title: "Claude", Body: "Waits"}}},
		{"OSC 99 with base64", "\x1b]99;i=2:e=1;SGVsbG8=\x1b\\\x1b]99;e=1;SGVsbG8\x1b\\\x1b]99;e=1;*\x1b\\", "", []Note{{Title: "Hello"}, {Title: "Hello"}}},
		{"OSC 99 query and close", "\x1b]99;i=1:p=?;\x1b\\\x1b]99;i=1:p=close;\x1b\\", "=", nil},
		{"OSC 7501", "a\x1b]7501;state=working:app=codex\x1b\\b\x1b]7501;state=done:msg=QWxsIGdvb2Q\x07", "=", []Note{{State: Working}, {State: Finished, Body: "All good"}}},
		{"OSC 7501 query and answer", "\x1b]7501;?\x1b\\\x1b]7501;?:states=idle\x1b\\", "=", nil},
		{"an empty notification", "\x1b]9;\x07", "", nil},
		{"a sequence for the terminal of tmux", "\x1bPtmux;\x1b\x1b]9;x\x07\x1b\\z", "=", nil},
		{"a DCS string that another sequence ends", "\x1bPtmuq;\x1b\x1b]9;x\x07z", "\x1bPtmuq;\x1bz", []Note{{Body: "x"}}},
		{"a notification that another sequence ends", "\x1b]9;half\x1b[0mz", "\x1b[0mz", nil},
		{"a title that another sequence ends", "\x1b]0;half\x1b[0mz", "=", nil},
		{"a notification that CAN ends", "\x1b]9;half\x18z", "z", nil},
		{"a notification after a cut sequence", "\x1b[3\x1b]9;x\x07z", "\x1b[3z", []Note{{Body: "x"}}},
		{"two ESC", "\x1b\x1b[A", "=", nil},
		{"charset", "\x1b(B\x1b)0\x1b=\x1b>", "=", nil},
	}
	for _, tt := range tests {
		want := tt.out
		if want == "=" {
			want = tt.in
		}
		for _, n := range []int{0, 1, 2, 3, 7} {
			out, notes, f := feed(tt.in, n)
			if out != want || !slices.Equal(notes, tt.notes) {
				t.Errorf("%s (parts of %d): the output is %q with %+v, want %q with %+v", tt.name, n, out, notes, want, tt.notes)
			}
			if !f.Ground() {
				t.Errorf("%s (parts of %d): the output does not end between two characters", tt.name, n)
			}
		}
	}
}

func TestParseProgram(t *testing.T) {
	for in, want := range map[string]Note{
		"state=idle":  {State: Idle},
		"state=clear": {State: Idle},
		"state=blocked:kind=permission:app=terraform:msg=QXBwbHkgMyB0byBhZGQsIDEgdG8gY2hhbmdlLCAwIHRvIGRlc3Ryb3k/": {State: WaitingPermission, Body: "Apply 3 to add, 1 to change, 0 to destroy?"},
		"state=blocked:kind=question":                    {State: WaitingInput},
		"state=blocked:kind=auth:msg=TG9nIGlu":           {State: WaitingInput, Body: "Log in"},
		"state=blocked:kind=later":                       {State: WaitingInput},
		"state=error:msg=ZmFpbGVk":                       {State: Failed, Body: "failed"},
		" state = working :x:=:progress=40:msg=SGVsbG8=": {State: Working, Body: "Hello"},
		"state=idle:state=done":                          {State: Finished},
	} {
		if got, ok := parseProgram(in); !ok || got != want {
			t.Errorf("%q gives %+v, %v, want %+v", in, got, ok, want)
		}
	}
	for _, in := range []string{
		"", "?", "app=codex", "state=", "state=paused", "state=done:id=worker", "state=clear:id=worker", "state=done:id=",
		"state=done:msg=*", "state=done:msg=YQpi", "state=done:msg=/w==",
		"state=done:msg=" + strings.Repeat("YWFh", 700), "state=done:x=" + strings.Repeat("a", 4096),
	} {
		if got, ok := parseProgram(in); ok {
			t.Errorf("%.40q gives %+v", in, got)
		}
	}
}

func TestFilterLimits(t *testing.T) {
	long := "\x1b]9;" + strings.Repeat("x", maxOSC+10) + "\x07after"
	if out, notes, _ := feed(long, 1000); out != "after" || notes != nil {
		t.Errorf("a long notification gives the output %.40q with %d notifications", out, len(notes))
	}
	// A long title is not a notification, so it passes.
	title := "\x1b]0;" + strings.Repeat("x", maxOSC+10) + "\x07after"
	if out, _, _ := feed(title, 1000); out != title {
		t.Errorf("a long title changed: %d bytes, want %d", len(out), len(title))
	}
	if _, notes, _ := feed(strings.Repeat("\x07", 1000), 0); len(notes) != maxNotes {
		t.Errorf("1000 BEL give %d notifications, want %d", len(notes), maxNotes)
	}
	many := strings.Repeat("\x07", 100) + "\x1b]7501;state=working\x07\x1b]7501;state=done\x07" + strings.Repeat("\x07", 100)
	if _, notes, _ := feed(many, 0); len(notes) != maxNotes || notes[maxNotes-1].State != Finished {
		t.Errorf("the last state is lost in %+v", notes)
	}
	var parts strings.Builder
	for range 100 {
		parts.WriteString("\x1b]99;i=1:d=0:p=body;" + strings.Repeat("y", 1000) + "\x07")
	}
	parts.WriteString("\x1b]99;i=1;t\x07")
	if _, notes, _ := feed(parts.String(), 0); len(notes) != 1 || len(notes[0].Body) != maxNoteText {
		t.Errorf("a notification with many parts gives %d notifications", len(notes))
	}
}

func TestFilterGround(t *testing.T) {
	for in, want := range map[string]bool{
		"":                 true,
		"abc":              true,
		"\x1b":             true, // the ESC is not in the output yet
		"\x1b[3":           false,
		"\x1b[31m":         true,
		"\x1b]0;tit":       false,
		"\x1b]9;tex":       true, // the notification is not in the output
		"\x1b]9;4;1":       true,
		"\xe2\x82":         false,
		"\xe2\x82\xac":     true,
		"ab\xf0\x9f\x98":   false,
		"\xf0\x9f\x98\x80": true,
		"\x1bPq":           false,
		"\x1bPq\x1b":       false,
		"\x1bPq\x1b\\":     true,
		"\x1b(":            false,
	} {
		for _, n := range []int{0, 1} {
			if _, _, f := feed(in, n); f.Ground() != want {
				t.Errorf("%q in parts of %d: Ground is %v, want %v", in, n, !want, want)
			}
		}
	}
}

func FuzzFilter(f *testing.F) {
	for _, s := range []string{"a\x1b]9;x\x07b", "\x1b]99;i=1:d=0;a\x1b\\", "\x1b]777;notify;a;b\x07", "\x1b[?1049h\x07", "\x1bP\x1b\x1b]9", "\x1b]9;4;1;5\x1b\\é", "\x1b]7501;state=blocked:kind=permission:msg=QQ==\x1b\\"} {
		f.Add([]byte(s), uint8(1))
	}
	f.Fuzz(func(t *testing.T, p []byte, part uint8) {
		whole, notes, _ := feed(string(p), 0)
		cut, cutNotes, _ := feed(string(p), int(part))
		if whole != cut {
			t.Fatalf("the output is %q at one time and %q in parts", whole, cut)
		}
		if len(notes) < maxNotes && !slices.Equal(notes, cutNotes) {
			t.Fatalf("the notifications are %+v at one time and %+v in parts", notes, cutNotes)
		}
		if len(whole) > len(p) {
			t.Fatalf("the output is longer than the input")
		}
		if !bytes.Contains(p, []byte("\x1b]")) && !strings.HasPrefix(string(p), whole) {
			t.Fatalf("the output changed with no OSC: %q, want %q", whole, p)
		}
		for _, n := range notes {
			if n.State != "" && !n.State.Valid() {
				t.Fatalf("the state is %q", n.State)
			}
			checkClean(t, n.Text())
		}
	})
}

// checkClean checks that a message is safe in one line.
func checkClean(t *testing.T, s string) {
	t.Helper()
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > MaxMessage {
		t.Fatalf("the message is not valid or too long: %q", s)
	}
	for _, r := range s {
		if !unicode.IsPrint(r) || unicode.Is(unicode.Bidi_Control, r) {
			t.Fatalf("the message has the character %U: %q", r, s)
		}
	}
	if again := CleanMessage(s); again != s {
		t.Fatalf("a clean message changes from %q to %q", s, again)
	}
}

func TestInputScanner(t *testing.T) {
	tests := []struct {
		in   string
		want Input
	}{
		{"", Input{}},
		{"a", Input{Typed: true, Choice: true}},
		{"1", Input{Typed: true, Choice: true}},
		{"yes", Input{Typed: true}},
		{"é", Input{Typed: true}},
		{"\r", Input{Typed: true, Submit: true}},
		{"go\r", Input{Typed: true, Submit: true}},
		{"\x1b", Input{Typed: true, Interrupt: true}},
		{"\x1b\x1b", Input{Typed: true, Interrupt: true}},
		{"\x03", Input{Typed: true, Interrupt: true}},
		{"\x1bb", Input{Typed: true}},
		{"\x1b[A", Input{Typed: true}},
		{"\x1b[1;5C", Input{Typed: true}},
		{"\x1bOP", Input{Typed: true}},
		{"\x1bOM", Input{Typed: true, Submit: true}},
		{"\x1b[I", Input{FocusIn: true}},
		{"\x1b[O", Input{FocusOut: true}},
		{"\x1b[?1;2c", Input{}},
		{"\x1b[24;80R", Input{}},
		{"\x1b[?0u", Input{}},
		{"\x1b]11;rgb:0000/0000/0000\x1b\\", Input{}},
		{"\x1b]11;rgb:0000/0000/0000\x07", Input{}},
		{"\x1bP>|kitty(0.42)\x1b\\", Input{}},
		{"\x1b[<0;10;5M\x1b[<0;10;5m", Input{}},
		{"\x1b[M abx", Input{Typed: true, Choice: true}},
		{"\x1b[200~rm -rf\r1\x03\x1b[201~", Input{Typed: true}},
		{"\x1b[13u", Input{Typed: true, Submit: true}},
		{"\x1b[13;1:1u", Input{Typed: true, Submit: true}},
		{"\x1b[13;1:3u", Input{}},
		{"\x1b[13;2u", Input{Typed: true}},
		{"\x1b[27u", Input{Typed: true, Interrupt: true}},
		{"\x1b[99;5u", Input{Typed: true, Interrupt: true}},
		{"\x1b[121;1u", Input{Typed: true, Choice: true}},
		{"\x1b[27;5;99~", Input{Typed: true, Interrupt: true}},
		{"\x1b[57441;2u", Input{}},
	}
	for _, tt := range tests {
		var s InputScanner
		if got := s.Scan([]byte(tt.in)); got != tt.want {
			t.Errorf("%q gives %+v, want %+v", tt.in, got, tt.want)
		}
		if got := s.Scan([]byte("\r")); got != (Input{Typed: true, Submit: true}) {
			t.Errorf("Enter after %q gives %+v", tt.in, got)
		}
	}
	// A pasted text that comes in two parts.
	var s InputScanner
	s.Scan([]byte("\x1b[200~one\r"))
	if got := s.Scan([]byte("two\r\x1b[201~")); got != (Input{Typed: true}) {
		t.Errorf("the second part of a pasted text gives %+v", got)
	}
}

func FuzzInputScanner(f *testing.F) {
	f.Add([]byte("\x1b[13;1:1u"), []byte("\x1b[I"))
	f.Add([]byte("\x1b[M ab"), []byte("\x1b]11;?\x1b\\"))
	f.Fuzz(func(t *testing.T, a, b []byte) {
		var s InputScanner
		s.Scan(a)
		in := s.Scan(b)
		if (in.Submit || in.Interrupt || in.Choice) && !in.Typed {
			t.Fatalf("a key that nobody typed: %+v", in)
		}
		if len(s.seq) > maxCSI {
			t.Fatalf("the scanner keeps %d bytes", len(s.seq))
		}
	})
}
