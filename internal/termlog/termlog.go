// Package termlog turns the output of a terminal session into lines of plain
// text for a log.
//
// The output of a coding agent is not a sequence of lines: the agent moves
// the cursor and writes parts of the screen again, some of them many times in
// a second. A log with the escape sequences removed would have each of these
// frames. So a Recorder is a small terminal: it keeps the text of the screen,
// and gives a line to the log when the line cannot change any more. That is
// the case when the line scrolls off the screen. A program that only writes
// lines, and never moves the cursor up, gets its lines into the log at once.
//
// Some programs clear the screen and the scrollback, and write all their
// output again, for each change. The Recorder compares this output with the
// lines that it gave to the log before, and gives only the lines from the
// first difference. It gives them only when the output settles (Settle),
// because the next change can replace them.
//
// The input is untrusted data of a sandbox. The memory of a Recorder has a
// limit, and a line has only printable characters.
package termlog

import (
	"hash/maphash"
	"slices"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/width"
)

const (
	// MaxCols and MaxRows are the largest screen. A larger size counts as
	// this size.
	MaxCols = 1000
	MaxRows = 500
	// MaxLine is the largest line in bytes. A longer line gives more lines.
	MaxLine = 8 << 10

	defaultCols = 80
	defaultRows = 24
	// maxCell is the largest text of one cell in bytes: a character and its
	// combining marks.
	maxCell = 32
	// maxDoc is the number of lines that the Recorder compares with output
	// that a program writes again.
	maxDoc = 1 << 15
	// maxHeld is the number of lines that wait for Settle.
	maxHeld = 1 << 12
	tabStop = 8
)

// row is one row of the screen. An empty cell is "". A character of two
// columns has the text in its first cell, and wide in the second.
type row struct {
	cells []string
	// logged tells that the log has the row, and that it did not change.
	logged bool
	// wraps tells that the text goes on in the next row, because the
	// terminal is not wide enough.
	wraps bool
}

// wide is the second cell of a character of two columns.
const wide = "\x00"

func (r *row) blank() bool {
	return !slices.ContainsFunc(r.cells, func(c string) bool { return c != "" && c != " " })
}

// screen is the main or the alternate screen.
type screen struct {
	rows []row
	// x and y are the cursor. x can be the number of columns: the next
	// character then goes to the next row.
	x, y int
	// top and bottom are the scroll region, with bottom in it.
	top, bottom    int
	savedX, savedY int
}

// Recorder is the terminal of one session. It is not safe for concurrent
// use.
type Recorder struct {
	emit       func(line string)
	cols, rows int
	main, alt  screen
	cur        *screen
	p          parser

	// moves is above 0 after the program moved the cursor up, hid the cursor
	// or cleared a part of the screen. Then a line goes to the log only when it scrolls
	// off the screen. Each new line counts it down.
	moves int
	// lineBuf is the text of the rows that wrap, before the end of the line.
	lineBuf strings.Builder
	// blanks is the number of empty lines before the next line. The log
	// gets at most one of them.
	blanks  int
	started bool

	// cleared are the lines of a screen that the program cleared. They go
	// to the log, but not when the program also clears the scrollback.
	cleared []string
	seed    maphash.Seed
	// doc are the hashes of the lines in the log since the program last
	// cleared the scrollback. pos is the next line to compare when again is
	// true, and then held are the lines from the first difference.
	doc    []uint64
	pos    int
	again  bool
	held   []string
	heldAt time.Time
	// drawn is true after the program cleared the screen, until Settle. A
	// program that clears the screen again before that draws pictures, and
	// the log gets only the last one.
	drawn bool
}

// New returns a Recorder for a terminal of cols and rows. It gives each line
// to emit. A size of 0 is 80 by 24.
func New(cols, rows int, emit func(line string)) *Recorder {
	r := &Recorder{emit: emit, seed: maphash.MakeSeed()}
	r.cols, r.rows = size(cols, rows)
	r.main, r.alt = newScreen(r.rows), newScreen(r.rows)
	r.cur = &r.main
	return r
}

func size(cols, rows int) (int, int) {
	if cols <= 0 {
		cols = defaultCols
	}
	if rows <= 0 {
		rows = defaultRows
	}
	return max(2, min(cols, MaxCols)), max(2, min(rows, MaxRows))
}

func newScreen(rows int) screen {
	return screen{rows: make([]row, rows), bottom: rows - 1}
}

// Plain returns the text of one line of output with no control characters and
// no escape sequences. A text of more than MaxLine bytes is cut.
func Plain(line string) string {
	out := ""
	r := New(MaxCols, 2, func(l string) {
		if out == "" {
			out = l
		}
	})
	_, _ = r.Write([]byte(line[:min(len(line), 4*MaxLine)]))
	r.Close()
	return out
}

// Size returns the size of the terminal.
func (r *Recorder) Size() (cols, rows int) { return r.cols, r.rows }

// Resize sets the size of the terminal. The text stays where it is. When the
// terminal gets fewer rows, the first rows scroll off the screen.
func (r *Recorder) Resize(cols, rows int) {
	cols, rows = size(cols, rows)
	for _, s := range []*screen{&r.main, &r.alt} {
		for len(s.rows) > rows && s.y >= rows {
			if s == &r.main {
				r.logRow(&s.rows[0])
			}
			s.rows = slices.Delete(s.rows, 0, 1)
			s.y--
		}
		if len(s.rows) > rows {
			// The rows below the cursor.
			for i := rows; i < len(s.rows) && s == &r.main; i++ {
				if !s.rows[i].blank() {
					r.logRow(&s.rows[i])
					r.endLine()
				}
			}
			s.rows = s.rows[:rows]
		}
		for len(s.rows) < rows {
			s.rows = append(s.rows, row{})
		}
		s.top, s.bottom = 0, rows-1
		s.x = min(s.x, cols)
		s.savedX, s.savedY = min(s.savedX, cols), min(s.savedY, rows-1)
	}
	r.cols, r.rows = cols, rows
}

// Write reads output of the session.
func (r *Recorder) Write(p []byte) (int, error) {
	r.p.feed(p, r)
	return len(p), nil
}

// Settle gives the lines to the log that the program did not replace. Call
// it when the session wrote nothing for some seconds, and when lines wait for
// a long time (Waiting).
func (r *Recorder) Settle() {
	r.flushCleared()
	r.drawn = false
	if len(r.held) == 0 {
		return
	}
	// The lines from the first difference are new.
	r.doc = r.doc[:min(r.pos, len(r.doc))]
	for _, l := range r.held {
		r.addDoc(l)
		r.emit(l)
	}
	r.held, r.again = nil, false
}

// Waiting returns the time since which lines wait for Settle, or the zero
// time.
func (r *Recorder) Waiting() time.Time {
	if len(r.held) == 0 {
		return time.Time{}
	}
	return r.heldAt
}

// Screen returns the lines that the log does not have: the lines on the
// screen, and the lines that wait for Settle. The log gets them later, or a
// newer form of them.
func (r *Recorder) Screen() []string {
	// The copy has its own rows, and gives its lines to out.
	var out []string
	c := *r
	c.emit = func(l string) { out = append(out, l) }
	c.lineBuf = strings.Builder{}
	c.lineBuf.WriteString(r.lineBuf.String())
	c.main.rows, c.alt.rows = slices.Clone(r.main.rows), slices.Clone(r.alt.rows)
	c.cleared, c.held, c.doc = slices.Clone(r.cleared), slices.Clone(r.held), slices.Clone(r.doc)
	c.cur = &c.main
	if r.cur == &r.alt {
		c.cur = &c.alt
	}
	c.finish()
	return out
}

// Close gives the lines of the screen to the log. Do not use the Recorder
// after it.
func (r *Recorder) Close() { r.finish() }

func (r *Recorder) finish() {
	if r.cur == &r.alt {
		r.leaveAlt()
	}
	r.flushCleared()
	r.logScreen(&r.main)
	r.Settle()
}

// logScreen gives the rows of s to the log. The empty rows at the end are not
// lines of the program.
func (r *Recorder) logScreen(s *screen) {
	n := len(s.rows)
	for n > 0 && s.rows[n-1].blank() {
		n--
	}
	for i := range s.rows[:n] {
		r.logRow(&s.rows[i])
	}
	r.endLine()
}

// logRow gives a row to the log. When the row wraps, the line goes on with
// the next row.
func (r *Recorder) logRow(w *row) {
	if w.logged {
		return
	}
	w.logged = true
	n := len(w.cells)
	if !w.wraps {
		for n > 0 && (w.cells[n-1] == "" || w.cells[n-1] == " ") {
			n--
		}
	}
	for _, c := range w.cells[:n] {
		switch c {
		case wide:
			continue
		case "":
			c = " "
		}
		if r.lineBuf.Len()+len(c) > MaxLine {
			r.endLine()
		}
		r.lineBuf.WriteString(c)
	}
	if !w.wraps {
		r.endLineEmpty()
	}
}

// endLine ends a line that wraps when the next row does not go on with it.
func (r *Recorder) endLine() {
	if r.lineBuf.Len() > 0 {
		r.endLineEmpty()
	}
}

// endLineEmpty ends the line. An empty line counts too.
func (r *Recorder) endLineEmpty() {
	l := strings.TrimRight(r.lineBuf.String(), " ")
	r.lineBuf.Reset()
	if l == "" {
		r.blanks++
		return
	}
	if r.blanks > 0 && r.started {
		r.line("")
	}
	r.blanks, r.started = 0, true
	r.line(l)
}

// line gives a line to the log, or compares it with the lines that the log
// has when the program writes its output again.
func (r *Recorder) line(l string) {
	switch {
	case !r.again:
		r.addDoc(l)
		r.emit(l)
	case len(r.held) == 0 && r.pos < len(r.doc) && r.doc[r.pos] == r.hash(l):
		r.pos++
	default:
		if len(r.held) == 0 {
			r.heldAt = time.Now()
		}
		r.held = append(r.held, l)
		if len(r.held) >= maxHeld {
			r.Settle()
		}
	}
}

func (r *Recorder) hash(l string) uint64 { return maphash.String(r.seed, l) }

func (r *Recorder) addDoc(l string) {
	if len(r.doc) < maxDoc {
		r.doc = append(r.doc, r.hash(l))
	}
}

// flushCleared gives the lines of a screen to the log that the program
// cleared.
func (r *Recorder) flushCleared() {
	lines := r.cleared
	r.cleared = nil
	for _, l := range lines {
		r.line(l)
	}
}

// The methods below are the actions of the parser.

// print writes a character at the cursor.
func (r *Recorder) print(c rune) {
	r.flushCleared()
	s := r.cur
	w := runeWidth(c)
	if w == 0 {
		// A combining mark goes to the character before the cursor.
		x := s.x - 1
		cells := s.rows[s.y].cells
		if x > 0 && x < len(cells) && cells[x] == wide {
			x--
		}
		if x >= 0 && x < len(cells) && cells[x] != "" && len(cells[x])+4 <= maxCell {
			r.combine(&s.rows[s.y], x, cells[x]+string(c))
		}
		return
	}
	if s.x+w > r.cols {
		s.rows[s.y].wraps = true
		s.x = 0
		r.lineFeed(true)
	}
	line := &s.rows[s.y]
	r.set(line, s.x, cellText(c))
	if w == 2 {
		r.set(line, s.x+1, wide)
	}
	s.x += w
}

// combine changes the character of a cell, and not its width.
func (r *Recorder) combine(w *row, x int, v string) { w.cells[x], w.logged = v, false }

// ascii are the texts of the ASCII characters, so that most cells need no
// memory of their own.
var ascii = func() (t [128]string) {
	for i := range t {
		t[i] = string(rune(i))
	}
	return t
}()

func cellText(c rune) string {
	if c < 128 {
		return ascii[c]
	}
	return string(c)
}

// set writes a cell. A row that changes goes to the log again.
func (r *Recorder) set(w *row, x int, v string) {
	if x < len(w.cells) && w.cells[x] == v {
		return
	}
	if x >= len(w.cells) {
		if v == "" {
			return
		}
		w.cells = append(w.cells, make([]string, x+1-len(w.cells))...)
	} else {
		// The rows of a copy (Screen) share the cells, and a copy never
		// writes a cell.
		if w.cells[x] == wide && x > 0 && v != wide {
			w.cells[x-1] = ""
		}
		if x+1 < len(w.cells) && w.cells[x+1] == wide {
			w.cells[x+1] = ""
		}
	}
	w.cells[x] = v
	w.logged = false
}

// clear removes the cells from column from to column to.
func (r *Recorder) clear(w *row, from, to int) {
	if from <= 0 && to >= len(w.cells) {
		if !w.blank() {
			w.logged = false
		}
		w.cells, w.wraps = w.cells[:0], false
		return
	}
	for x := max(0, from); x < min(to, len(w.cells)); x++ {
		r.set(w, x, "")
	}
	if to >= len(w.cells) {
		w.wraps = false
		w.cells = w.cells[:min(from, len(w.cells))]
	}
}

// moved tells that the program does not only write lines.
func (r *Recorder) moved() { r.moves = r.rows }

// lineFeed moves the cursor down. wrap tells that the line goes on.
func (r *Recorder) lineFeed(wrap bool) {
	r.flushCleared()
	s := r.cur
	if s == &r.main {
		if !wrap && r.moves > 0 {
			r.moves--
		}
		if r.moves == 0 && s.top == 0 {
			// The rows above the cursor, and its row, do not change.
			for i := 0; i <= s.y; i++ {
				r.logRow(&s.rows[i])
			}
		}
	}
	switch {
	case s.y == s.bottom:
		r.scrollUp(1)
	case s.y < r.rows-1:
		s.y++
	}
}

// scrollUp moves the rows of the scroll region up. The first rows leave the
// screen.
func (r *Recorder) scrollUp(n int) {
	s := r.cur
	for range min(n, s.bottom-s.top+1) {
		if s == &r.main && s.top == 0 {
			r.logRow(&s.rows[0])
		}
		first := s.rows[s.top]
		copy(s.rows[s.top:s.bottom], s.rows[s.top+1:s.bottom+1])
		// The new row reuses the memory of the row that left.
		s.rows[s.bottom] = row{cells: first.cells[:0]}
	}
}

func (r *Recorder) scrollDown(n int) {
	r.moved()
	s := r.cur
	for range min(n, s.bottom-s.top+1) {
		last := s.rows[s.bottom]
		copy(s.rows[s.top+1:s.bottom+1], s.rows[s.top:s.bottom])
		s.rows[s.top] = row{cells: last.cells[:0]}
	}
}

// control does the work of a C0 control character.
func (r *Recorder) control(c byte) {
	s := r.cur
	switch c {
	case '\b':
		if s.x > 0 {
			s.x = min(s.x, r.cols-1)
			s.x = max(0, s.x-1)
		}
	case '\t':
		s.x = min(r.cols-1, (s.x/tabStop+1)*tabStop)
	case '\n', '\v', '\f':
		r.lineFeed(false)
	case '\r':
		s.x = 0
	}
}

// escape does the work of an escape sequence with one character.
func (r *Recorder) escape(c byte) {
	s := r.cur
	switch c {
	case '7':
		s.savedX, s.savedY = s.x, s.y
	case '8':
		r.moveTo(s.savedX, s.savedY)
	case 'D':
		r.lineFeed(false)
	case 'E':
		s.x = 0
		r.lineFeed(false)
	case 'M':
		if s.y == s.top {
			r.scrollDown(1)
		} else {
			r.moveTo(s.x, s.y-1)
		}
	case 'c':
		// A reset.
		r.leaveAlt()
		r.clearScreen()
		r.moveTo(0, 0)
		r.main.top, r.main.bottom = 0, r.rows-1
	}
}

// moveTo moves the cursor.
func (r *Recorder) moveTo(x, y int) {
	s := r.cur
	y = max(0, min(y, r.rows-1))
	if y < s.y {
		r.moved()
	}
	s.x, s.y = max(0, min(x, r.cols-1)), y
}

// csi does the work of a control sequence. private is its first character
// when that is one of "<=>?", or 0. args has at least one value, and a value
// that is not given is -1.
func (r *Recorder) csi(private, intermediate, final byte, args []int) {
	if intermediate != 0 {
		return
	}
	arg := func(i, def int) int {
		if i >= len(args) || args[i] < 0 || (args[i] == 0 && def == 1) {
			return def
		}
		return args[i]
	}
	s := r.cur
	if private != 0 {
		if private == '?' && (final == 'h' || final == 'l') {
			for _, v := range args {
				switch {
				case v == 47, v == 1047, v == 1049:
					if final == 'h' {
						r.enterAlt()
					} else {
						r.leaveAlt()
					}
				case v == 25 && final == 'l', v == 2026:
					// A program that hides the cursor, or that writes a
					// picture as one update, writes its lines again.
					r.moved()
				}
			}
		}
		return
	}
	n := arg(0, 1)
	switch final {
	case 'A':
		r.moveTo(s.x, s.y-n)
	case 'B', 'e':
		r.moveTo(s.x, s.y+n)
	case 'C', 'a':
		r.moveTo(s.x+n, s.y)
	case 'D':
		r.moveTo(min(s.x, r.cols-1)-n, s.y)
	case 'E':
		r.moveTo(0, s.y+n)
	case 'F':
		r.moveTo(0, s.y-n)
	case 'G', '`':
		r.moveTo(n-1, s.y)
	case 'H', 'f':
		r.moveTo(arg(1, 1)-1, n-1)
	case 'd':
		r.moveTo(s.x, n-1)
	case 'J':
		r.eraseDisplay(arg(0, 0))
	case 'K':
		x := min(s.x, r.cols-1)
		switch arg(0, 0) {
		case 0:
			r.clear(&s.rows[s.y], x, r.cols)
		case 1:
			r.clear(&s.rows[s.y], 0, x+1)
		case 2:
			r.clear(&s.rows[s.y], 0, r.cols)
		}
	case 'L', 'M':
		if s.y < s.top || s.y > s.bottom {
			return
		}
		r.moved()
		n = min(n, s.bottom-s.y+1)
		for range n {
			if final == 'L' {
				copy(s.rows[s.y+1:s.bottom+1], s.rows[s.y:s.bottom])
				s.rows[s.y] = row{}
			} else {
				copy(s.rows[s.y:s.bottom], s.rows[s.y+1:s.bottom+1])
				s.rows[s.bottom] = row{}
			}
		}
	case 'P', '@', 'X':
		r.editRow(final, n)
	case 'S':
		r.scrollUp(n)
	case 'T':
		r.scrollDown(n)
	case 'r':
		top, bottom := arg(0, 1)-1, min(arg(1, r.rows), r.rows)-1
		if top < bottom {
			s.top, s.bottom = top, bottom
			r.moveTo(0, 0)
		}
	case 's':
		s.savedX, s.savedY = s.x, s.y
	case 'u':
		r.moveTo(s.savedX, s.savedY)
	}
}

// editRow deletes (P), inserts (@) or erases (X) n characters at the cursor.
func (r *Recorder) editRow(op byte, n int) {
	s := r.cur
	x := min(s.x, r.cols-1)
	w := &s.rows[s.y]
	n = min(n, r.cols-x)
	if op == 'X' {
		r.clear(w, x, x+n)
		return
	}
	if x >= len(w.cells) {
		return
	}
	w.logged = false
	if op == 'P' {
		w.cells = slices.Delete(w.cells, x, min(x+n, len(w.cells)))
		return
	}
	w.cells = slices.Insert(w.cells, x, make([]string, n)...)
	w.cells = w.cells[:min(len(w.cells), r.cols)]
}

func (r *Recorder) eraseDisplay(mode int) {
	s := r.cur
	switch mode {
	case 0:
		if s.x == 0 && s.y == 0 {
			r.clearScreen()
			return
		}
		r.clear(&s.rows[s.y], s.x, r.cols)
		for i := s.y + 1; i < len(s.rows); i++ {
			r.clear(&s.rows[i], 0, r.cols)
		}
	case 1:
		r.moved()
		for i := range s.y {
			r.clear(&s.rows[i], 0, r.cols)
		}
		r.clear(&s.rows[s.y], 0, s.x+1)
	case 2:
		r.clearScreen()
	case 3:
		// The program clears the scrollback: it writes its output again,
		// and the log has the output already.
		r.cleared, r.held = nil, nil
		r.lineBuf.Reset()
		r.blanks, r.started = 0, false
		r.pos, r.again = 0, true
	}
}

// clearScreen clears the screen. The lines of the main screen go to the log,
// but not at once: see cleared. The lines of a picture (drawn) do not.
func (r *Recorder) clearScreen() {
	s := r.cur
	if s == &r.main && !r.drawn {
		r.flushCleared()
		if r.again {
			r.logScreen(s)
		} else {
			// line gives the lines to cleared, and not to the log.
			emit, doc := r.emit, len(r.doc)
			var lines []string
			r.emit = func(l string) { lines = append(lines, l) }
			r.logScreen(s)
			r.emit, r.cleared, r.doc = emit, lines, r.doc[:doc]
		}
		r.drawn = true
	}
	for i := range s.rows {
		s.rows[i] = row{cells: s.rows[i].cells[:0]}
	}
	r.moved()
}

func (r *Recorder) enterAlt() {
	if r.cur == &r.alt {
		return
	}
	r.flushCleared()
	r.main.savedX, r.main.savedY = r.main.x, r.main.y
	r.alt = newScreen(r.rows)
	r.alt.x, r.alt.y = r.main.x, r.main.y
	r.cur = &r.alt
	r.moved()
}

// leaveAlt goes back to the main screen. The log gets the last picture of
// the alternate screen: it is all that a full-screen program leaves.
func (r *Recorder) leaveAlt() {
	if r.cur != &r.alt {
		return
	}
	r.logScreen(&r.alt)
	r.cur = &r.main
	r.moveTo(r.main.savedX, r.main.savedY)
}

// runeWidth returns the columns of a character: 0 for a combining mark, 2
// for a wide character.
func runeWidth(c rune) int {
	if c < 0x300 {
		return 1
	}
	if unicode.In(c, unicode.Mn, unicode.Me, unicode.Cf) || c == 0x200d {
		return 0
	}
	switch width.LookupRune(c).Kind() {
	case width.EastAsianWide, width.EastAsianFullwidth:
		return 2
	}
	return 1
}
