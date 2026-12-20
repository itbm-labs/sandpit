package tui

import (
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// prompt is a question with two answers: yes and no. The app shows it on
// top of the body until the user answers. Only y gives yes; n and Esc give
// no, so a key that the user pushes by mistake does nothing.
type prompt struct {
	// question is the question, for example "Remove the sandbox
	// claude-app?". It must be clean.
	question string
	// lines tell what the yes answer does. They must be clean.
	lines []string
	// yesLabel is the help text of the key y, for example "remove".
	yesLabel string
	// yes is the command of the yes answer.
	yes tea.Cmd
	// no, when it is not nil, is the command of the no answer.
	no tea.Cmd
}

// askMsg opens a prompt.
type askMsg struct{ p *prompt }

// ask returns a command that asks a question. Use it when the question
// comes from a command. To ask a question when the user pushes a key, use
// env.ask: then the next key goes to the question.
func ask(p prompt) tea.Cmd { return func() tea.Msg { return askMsg{p: &p} } }

// ask shows a question now. Keys go to the question until the user
// answers it.
func (e *env) ask(p prompt) { e.prompt = &p }

// Keys of a prompt.
var (
	promptYes = key.NewBinding(key.WithKeys("y", "Y"), key.WithHelp("y", "yes"))
	promptNo  = key.NewBinding(key.WithKeys("n", "N", "esc"), key.WithHelp("n", "no"))
)

// key handles a key. It tells if the prompt has its answer.
func (p *prompt) key(k tea.KeyPressMsg) (done bool, cmd tea.Cmd) {
	switch {
	case key.Matches(k, promptYes):
		return true, p.yes
	case key.Matches(k, promptNo):
		return true, p.no
	}
	return false, nil
}

// keys returns the keys of the prompt for the help line.
func (p *prompt) keys() []key.Binding {
	yes := promptYes
	if p.yesLabel != "" {
		yes.SetHelp("y", p.yesLabel)
	}
	no := promptNo
	no.SetHelp("n", "cancel")
	return []key.Binding{yes, no}
}

// view renders the prompt in a box in the centre of w × h cells.
func (p *prompt) view(st *styles, w, h int) string {
	// The border and the padding take 4 cells.
	inner := max(min(w-4, 72), 10)
	lines := []string{st.header.Render(truncate(p.question, inner))}
	if len(p.lines) > 0 {
		lines = append(lines, "")
	}
	for _, l := range p.lines {
		for _, wrapped := range wrap(l, inner) {
			lines = append(lines, wrapped)
		}
	}
	yes := "yes"
	if p.yesLabel != "" {
		yes = p.yesLabel
	}
	lines = append(lines, "", "y: "+yes+"   n: cancel")
	box := st.box.Width(inner + 4).Render(strings.Join(lines, "\n"))
	return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, box)
}

// wrap breaks plain text into lines of at most w cells at spaces. A word
// that is longer than w is broken into parts of w cells, so that the full
// text shows, for example a long host name in a rule.
func wrap(s string, w int) []string {
	var out []string
	line := ""
	for _, word := range strings.Fields(s) {
		switch {
		case line == "":
			line = word
		case width(line)+1+width(word) <= w:
			line += " " + word
		default:
			out = append(out, truncate(line, w))
			line = word
		}
		for w > 0 && width(line) > w {
			head, rest := breakAt(line, w)
			out = append(out, head)
			line = rest
		}
	}
	if line != "" || len(out) == 0 {
		out = append(out, truncate(line, w))
	}
	return out
}

// breakAt splits plain text after at most w cells. The first part has at
// least one character.
func breakAt(s string, w int) (head, rest string) {
	used := 0
	for i, r := range s {
		rw := width(string(r))
		if used+rw > w && i > 0 {
			return s[:i], s[i:]
		}
		used += rw
	}
	return s, ""
}
