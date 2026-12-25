package tui

import (
	"bytes"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/itbm-labs/sandpit/internal/termtext"
)

// textField is one line of text in a form.
//
// A masked field is for a secret value. It never shows its text: the
// screen shows one mask character for each character. The field keeps the
// text in a byte slice, and clear overwrites the bytes. The text of a key
// press or a paste is a Go string, which the program cannot overwrite;
// the field keeps no other copy.
type textField struct {
	// label is the name of the field, for example "Value". It must be
	// clean.
	label string
	// hint is a short help text under the field, or "". It must be
	// clean.
	hint string
	// masked hides the text.
	masked bool
	// max is the largest number of bytes of the text.
	max int
	// check, when it is not nil, checks the text when the user submits
	// the form. It returns the reason why the text is not correct, or "".
	// The reason must be clean, and it must not contain the text of a
	// masked field.
	check func(text []byte) string
	// choices are values that the keys Left and Right select. The user can
	// also type a value.
	choices []string
	buf     []byte
}

// choose selects the next (by 1) or the previous (by -1) choice.
func (f *textField) choose(by int) {
	if len(f.choices) == 0 {
		return
	}
	i := slices.Index(f.choices, string(f.text()))
	switch {
	case i < 0 && by < 0:
		i = len(f.choices) - 1
	case i < 0:
		i = 0
	default:
		i = (i + by + len(f.choices)) % len(f.choices)
	}
	f.clear()
	f.insert(f.choices[i])
}

// insert adds text at the end of the field. A field that is not masked
// takes no control characters and no format characters, for example a
// change of the text direction: it drops them. A masked field takes all
// characters, so that a pasted value, for example a JSON object on more
// than one line, does not change. insert tells if the text fits: a text
// that does not fit changes nothing.
func (f *textField) insert(text string) bool {
	if !f.masked {
		text = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
				return -1
			}
			return r
		}, text)
	}
	if len(f.buf)+len(text) > f.max {
		return false
	}
	if f.masked && f.buf == nil {
		// The buffer never grows, so that no old copy of the text
		// stays in memory: clear overwrites all of it.
		f.buf = make([]byte, 0, f.max)
	}
	f.buf = append(f.buf, text...)
	return true
}

// backspace removes the last character.
func (f *textField) backspace() {
	if len(f.buf) == 0 {
		return
	}
	_, n := utf8.DecodeLastRune(f.buf)
	clear(f.buf[len(f.buf)-n:])
	f.buf = f.buf[:len(f.buf)-n]
}

// clear overwrites the text and empties the field.
func (f *textField) clear() {
	clear(f.buf[:cap(f.buf)])
	f.buf = f.buf[:0]
}

// text returns a copy of the text. Leading and trailing white space is
// removed from the text of a masked field, as the CLI does for a value
// from its prompt. The caller overwrites the copy of a masked field after
// use.
func (f *textField) text() []byte {
	b := f.buf
	if f.masked {
		b = bytes.TrimSpace(b)
	} else {
		b = []byte(strings.TrimSpace(string(b)))
	}
	return append([]byte(nil), b...)
}

// display renders the text of the field in at most w cells. A masked
// field shows one mask character for each character of its text, and at
// most w of them. Other text is cleaned, and the end of a long text
// shows.
func (f *textField) display(w int, mask string) string {
	if w <= 0 {
		return ""
	}
	if f.masked {
		return strings.Repeat(mask, min(utf8.RuneCount(f.buf), w))
	}
	return truncateLeft(termtext.OneLine(string(f.buf), 0), w)
}

// form asks for one or more lines of text, for example the name, the
// scope and the value of a secret. A tab shows a form in its body, and
// gives it all keys while it is open (see inputter). Enter goes to the
// next field, and sends the form from the last field. Esc closes the form
// and sends nothing. When the form closes, it overwrites the text of all
// its fields.
type form struct {
	// title is the question of the form, for example "Set a secret". It
	// must be clean.
	title string
	// lines tell what the form does. They must be clean.
	lines []string
	// submitLabel is the help text of Enter on the last field, for
	// example "set".
	submitLabel string
	fields      []*textField
	cur         int
	// problem is the reason why the last submit did not work, or "".
	problem string
	// submit returns the command of the form. values has a copy of the
	// text of each field, in the order of the fields. The command must
	// overwrite the copy of a masked field after use.
	submit func(values [][]byte) tea.Cmd
}

// Keys of a form. The app gives all keys but Ctrl-C to an open form.
var (
	formNext   = key.NewBinding(key.WithKeys("tab", "down"), key.WithHelp("tab", "next field"))
	formPrev   = key.NewBinding(key.WithKeys("shift+tab", "up"), key.WithHelp("shift+tab", "previous field"))
	formEnter  = key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "next"))
	formCancel = key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "cancel"))
	formClear  = key.NewBinding(key.WithKeys("ctrl+u"), key.WithHelp("ctrl+u", "clear the field"))
	formLeft   = key.NewBinding(key.WithKeys("left"), key.WithHelp("←", "previous value"))
	formRight  = key.NewBinding(key.WithKeys("right"), key.WithHelp("→", "next value"))
	formErase  = key.NewBinding(key.WithKeys("backspace"), key.WithHelp("backspace", "erase"))
)

// key handles a key. It tells if the form closed, and returns the command
// of a submit.
func (f *form) key(k tea.KeyPressMsg) (closed bool, cmd tea.Cmd) {
	field := f.fields[f.cur]
	switch {
	case key.Matches(k, formCancel):
		f.close()
		return true, nil
	case key.Matches(k, formEnter):
		if f.cur < len(f.fields)-1 {
			f.cur++
			f.problem = ""
			return false, nil
		}
		return f.send()
	case key.Matches(k, formNext):
		f.cur = (f.cur + 1) % len(f.fields)
		return false, nil
	case key.Matches(k, formPrev):
		f.cur = (f.cur + len(f.fields) - 1) % len(f.fields)
		return false, nil
	case key.Matches(k, formClear):
		field.clear()
		return false, nil
	case key.Matches(k, formLeft):
		field.choose(-1)
		return false, nil
	case key.Matches(k, formRight):
		field.choose(1)
		return false, nil
	case key.Matches(k, formErase):
		field.backspace()
		return false, nil
	}
	if k.Text != "" {
		f.add(k.Text)
	}
	return false, nil
}

// paste adds pasted text to the field with the cursor. A line end at the
// end of the text is removed, as the CLI does for a value on stdin.
func (f *form) paste(text string) {
	text = strings.TrimSuffix(strings.TrimSuffix(text, "\n"), "\r")
	f.add(text)
}

// add adds text to the field with the cursor, or tells that it does not
// fit.
func (f *form) add(text string) {
	field := f.fields[f.cur]
	if field.insert(text) {
		f.problem = ""
		return
	}
	f.problem = "The " + strings.ToLower(field.label) + " is too long. Sandpit takes at most " + count(field.max, "byte", "bytes") + "."
}

// send checks the fields and returns the command of the form. A field that
// is not correct gets the cursor, and the form stays open.
func (f *form) send() (closed bool, cmd tea.Cmd) {
	for i, field := range f.fields {
		if field.check == nil {
			continue
		}
		text := field.text()
		problem := field.check(text)
		clear(text)
		if problem != "" {
			f.cur, f.problem = i, problem
			return false, nil
		}
	}
	values := make([][]byte, len(f.fields))
	for i, field := range f.fields {
		values[i] = field.text()
	}
	f.close()
	return true, f.submit(values)
}

// close overwrites the text of all fields.
func (f *form) close() {
	for _, field := range f.fields {
		field.clear()
	}
	f.problem = ""
}

// keys returns the keys of the form for the help line.
func (f *form) keys() []key.Binding {
	enter := formEnter
	if f.cur == len(f.fields)-1 {
		label := f.submitLabel
		if label == "" {
			label = "send"
		}
		enter.SetHelp("enter", label)
	}
	out := []key.Binding{enter}
	if len(f.fields) > 1 {
		out = append(out, formNext)
	}
	return append(out, formClear, formCancel)
}

// formLabelWidth is the smallest width of the labels of the fields.
const formLabelWidth = 7

// view renders the form in a box in the centre of w × h cells.
func (f *form) view(st *styles, w, h int) string {
	// The border and the padding take 4 cells.
	inner := max(min(w-4, 72), 20)
	lines := []string{st.header.Render(truncate(f.title, inner))}
	if len(f.lines) > 0 {
		lines = append(lines, "")
	}
	for _, l := range f.lines {
		lines = append(lines, wrap(l, inner)...)
	}
	lines = append(lines, "")
	mask := "•"
	if st.ascii {
		mask = "*"
	}
	labelW := formLabelWidth
	for _, field := range f.fields {
		labelW = max(labelW, width(field.label))
	}
	for i, field := range f.fields {
		marker := "  "
		cursor := ""
		if i == f.cur {
			marker, cursor = "> ", "_"
		}
		head := marker + pad(field.label+":", labelW+1) + " "
		text := field.display(max(inner-width(head)-1, 1), mask) + cursor
		lines = append(lines, truncate(head+text, inner))
		if field.hint != "" && i == f.cur {
			// The hint starts under the text of the field.
			indent := width(head)
			for _, l := range wrap(field.hint, inner-indent) {
				lines = append(lines, st.faint.Render(strings.Repeat(" ", indent)+l))
			}
		}
	}
	if f.problem != "" {
		lines = append(lines, "")
		for _, l := range wrap(f.problem, inner) {
			lines = append(lines, st.errorText.Render(l))
		}
	}
	box := st.box.Width(inner + 4).Render(strings.Join(lines, "\n"))
	return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, box)
}
