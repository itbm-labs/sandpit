package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// style is how a cell looks. The zero value is the usual text.
type style struct {
	color   uint8 // 0 is the default colour, 1 to 16 are the 16 colours
	bold    bool
	comment bool // a comment of the scenario
	prompt  bool
}

// cell is one character of the screen.
type cell struct {
	r  rune // 0 is an empty cell
	st style
	at duration // when the character came
}

// line is one row of the screen.
type line struct {
	cells []cell
	// wrapped tells that the next row continues this line.
	wrapped bool
}

// move is a change of the position of the cursor.
type move struct {
	at       duration
	row, col int
}

// screen is a terminal that keeps all its lines. It knows the few control
// sequences that the commands of the demo use, and refuses the others: a
// sequence that it does not know would make a wrong picture. When a program
// writes over a character, only the last one stays.
type screen struct {
	cols     int
	lines    []line
	row, col int
	st       style
	now      duration
	moves    []move
}

func newScreen(cols int) *screen {
	return &screen{cols: cols, lines: make([]line, 1)}
}

// put writes one character at the cursor.
func (s *screen) put(r rune) {
	if s.col == s.cols {
		s.lines[s.row].wrapped = true
		s.col = 0
		s.down()
	}
	l := &s.lines[s.row]
	for len(l.cells) <= s.col {
		l.cells = append(l.cells, cell{})
	}
	l.cells[s.col] = cell{r: r, st: s.st, at: s.now}
	s.col++
	s.mark()
}

// down moves the cursor to the next row, and makes the row when it is new.
func (s *screen) down() {
	s.row++
	if s.row == len(s.lines) {
		s.lines = append(s.lines, line{})
	}
	s.mark()
}

// mark records the position of the cursor.
func (s *screen) mark() {
	m := move{s.now, s.row, s.col}
	if n := len(s.moves); n > 0 && s.moves[n-1].at == s.now {
		s.moves[n-1] = m
		return
	}
	s.moves = append(s.moves, m)
}

// write shows the output of a command. Each new line of the output takes the
// time perLine.
func (s *screen) write(b []byte, perLine duration) error {
	for len(b) > 0 {
		if b[0] == 0x1b {
			n, err := s.escape(b)
			if err != nil {
				return err
			}
			b = b[n:]
			continue
		}
		r, n := utf8.DecodeRune(b)
		b = b[n:]
		switch {
		case r == '\n':
			s.lines[s.row].wrapped = false
			s.down()
			s.now += perLine
		case r == '\r':
			s.col = 0
		case r == '\b':
			s.col = max(s.col-1, 0)
		case r == '\t':
			for s.col++; s.col%8 != 0; s.col++ {
			}
			s.col = min(s.col, s.cols-1)
		case r == utf8.RuneError, unicode.IsControl(r), unicode.Is(unicode.Mn, r), r >= 0x1100 && r < 0x2000, r >= 0x2e80:
			// A character that is not one cell wide, or no character.
			return fmt.Errorf("the output has the character %q, which the picture cannot show", r)
		default:
			s.put(r)
		}
	}
	s.mark()
	return nil
}

// escape does the control sequence at the start of b, and returns its length.
func (s *screen) escape(b []byte) (int, error) {
	if len(b) < 2 {
		return 0, errors.New("the output ends in a control sequence")
	}
	switch b[1] {
	case ']', 'P', '_': // OSC, DCS and APC: a title, a link or a question
		for i := 2; i < len(b); i++ {
			if b[i] == 0x07 {
				return i + 1, nil
			}
			if b[i] == 0x1b && i+1 < len(b) && b[i+1] == '\\' {
				return i + 2, nil
			}
		}
		return 0, errors.New("the output ends in a control sequence")
	case '[':
	case '=', '>', '7', '8': // the keypad, and the position of the cursor
		return 2, nil
	case '(', ')': // a character set
		return min(3, len(b)), nil
	default:
		return 0, fmt.Errorf("the output has the control sequence %q, which the picture cannot show", b[:2])
	}
	end := 2
	for end < len(b) && b[end] < 0x40 {
		end++
	}
	if end == len(b) {
		return 0, errors.New("the output ends in a control sequence")
	}
	args, final := string(b[2:end]), b[end]
	seq := b[:end+1]
	if strings.ContainsAny(args, "?<>=! ") {
		// A mode of the terminal, for example the shape of the cursor.
		return len(seq), nil
	}
	n := 1
	if v, err := strconv.Atoi(args); err == nil {
		n = max(v, 1)
	}
	switch final {
	case 'A':
		s.row = max(s.row-n, 0)
	case 'B':
		for range n {
			s.down()
		}
	case 'C':
		s.col = min(s.col+n, s.cols-1)
	case 'D':
		s.col = max(s.col-n, 0)
	case 'G':
		s.col = min(n, s.cols) - 1
	case 'J', 'K':
		if args != "" && args != "0" && (args != "2" || final != 'K') {
			return 0, fmt.Errorf("the output has the control sequence %q, which the picture cannot show", seq)
		}
		l := &s.lines[s.row]
		if args == "2" {
			l.cells = nil
		}
		l.cells = l.cells[:min(s.col, len(l.cells))]
		if final == 'J' {
			s.lines = s.lines[:s.row+1]
		}
	case 'm':
		return len(seq), s.sgr(args)
	case 'h', 'l', 'r', 't': // modes, margins and the window
	default:
		return 0, fmt.Errorf("the output has the control sequence %q, which the picture cannot show", seq)
	}
	return len(seq), nil
}

// sgr changes the style of the next characters.
func (s *screen) sgr(args string) error {
	for a := range strings.SplitSeq(args, ";") {
		n := 0
		if a != "" {
			var err error
			if n, err = strconv.Atoi(a); err != nil {
				return fmt.Errorf("the output has the style %q, which the picture cannot show", args)
			}
		}
		switch {
		case n == 0:
			s.st = style{}
		case n == 1:
			s.st.bold = true
		case n == 22:
			s.st.bold = false
		case n >= 30 && n <= 37:
			s.st.color = uint8(n - 29)
		case n == 39:
			s.st.color = 0
		case n >= 90 && n <= 97:
			s.st.color = uint8(n - 81)
		default:
			return fmt.Errorf("the output has the style %q, which the picture cannot show", args)
		}
	}
	return nil
}

// text returns the session with no colours. A line that the terminal wraps
// is one line here.
func (s *screen) text() string {
	var b strings.Builder
	var row strings.Builder
	for _, l := range s.lines {
		for _, c := range l.cells {
			if c.r == 0 {
				c.r = ' '
			}
			row.WriteRune(c.r)
		}
		if l.wrapped {
			continue
		}
		b.WriteString(strings.TrimRight(row.String(), " "))
		b.WriteByte('\n')
		row.Reset()
	}
	return strings.TrimRight(b.String()+row.String(), " \n") + "\n"
}

// play shows a recording on a screen, with the times of the scenario. It
// returns the screen and the length of the session.
func play(sc *scenario, rec recording) (*screen, duration, error) {
	if len(rec) != len(sc.Steps) {
		return nil, 0, fmt.Errorf("the recording has %d steps, and the scenario has %d", len(rec), len(sc.Steps))
	}
	s := newScreen(sc.Columns)
	typed := func(text string, st style) {
		s.st = st
		for _, r := range text {
			s.now += sc.Key
			s.put(r)
		}
		s.st = style{}
	}
	enter := func() { _ = s.write([]byte("\r\n"), 0) }
	s.now = sc.Wait
	for i, st := range sc.Steps {
		if st.Say != "" {
			if i > 0 {
				enter()
			}
			typed("# "+st.Say, style{comment: true})
			enter()
		}
		s.st = style{prompt: true}
		s.put('$')
		s.put(' ')
		s.now += sc.Wait
		typed(st.Run, style{bold: true})
		s.now += sc.Wait
		enter()
		s.now += sc.Wait
		if err := s.write(rec[i].before, sc.Line); err != nil {
			return nil, 0, fmt.Errorf("%s: %w", st.Run, err)
		}
		if st.Type != "" {
			// The terminal shows the answer at the start of the next output.
			s.now += 2 * sc.Wait
		}
		if err := s.write(rec[i].after, sc.Line); err != nil {
			return nil, 0, fmt.Errorf("%s: %w", st.Run, err)
		}
		s.st = style{}
		if s.col != 0 {
			enter()
		}
		pause := st.Pause
		if pause == 0 {
			pause = sc.Pause
		}
		s.now += pause
	}
	s.st = style{prompt: true}
	s.put('$')
	s.put(' ')
	return s, s.now + sc.Hold, nil
}
