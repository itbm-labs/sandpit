package tui

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The limits of a patch on the screen. sandpit diff shows a longer patch.
const (
	maxPatchBytes = 2 << 20
	maxPatchLines = 20000
	// maxPatchLine is the largest number of characters of a line.
	maxPatchLine = 2000
	// patchTab is the text of a tab in a patch.
	patchTab = "    "
	// patchSide is the number of cells of one step to the side.
	patchSide = 16
)

// patchKind is the kind of a line of a patch, for its colour.
type patchKind int

const (
	patchText patchKind = iota
	patchMeta
	patchHunk
	patchNew
	patchOld
)

// patchLine is one line of a patch. The text is clean.
type patchLine struct {
	kind patchKind
	text string
}

// patchMsg is the result of a read of a patch.
type patchMsg struct {
	v     *patchView
	lines []patchLine
	// cut tells that the patch has more lines than the view keeps.
	cut bool
	err error
}

// patchKeys are the keys of the view of a patch.
type patchKeys struct {
	nav         navKeys
	left, right key.Binding
}

// patchView shows the patch of one change of a sandbox in review mode. The
// patch comes from the guest, so it is untrusted.
type patchView struct {
	e       *env
	sandbox string
	path    string
	// seen has the digests of the change that the list shows. The daemon
	// gives no patch when the change is not the same any more.
	seen   []api.ReviewExpect
	lines  []patchLine
	cut    bool
	loaded bool
	err    error
	offset int
	side   int
	keyMap patchKeys
}

func newPatchView(e *env, sandbox, path string, seen []api.ReviewExpect) *patchView {
	return &patchView{e: e, sandbox: sandbox, path: path, seen: seen, keyMap: patchKeys{
		nav:   newNavKeys(),
		left:  key.NewBinding(key.WithKeys("left", "h"), key.WithHelp("←/h", "left")),
		right: key.NewBinding(key.WithKeys("right", "l"), key.WithHelp("→/l", "right")),
	}}
}

func (v *patchView) title() string { return "patch" }

func (v *patchView) init() tea.Cmd {
	c, ctx := v.e.c, v.e.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, changesTimeout)
		defer cancel()
		body, err := c.SandboxPatch(ctx, v.sandbox, &client.PatchOptions{Paths: []string{v.path}, Expect: v.seen})
		if err != nil {
			return patchMsg{v: v, err: err}
		}
		defer body.Close()
		lines, cut, err := readPatch(body)
		return patchMsg{v: v, lines: lines, cut: cut, err: err}
	}
}

// readPatch reads the lines of a patch, and makes them safe for the screen.
// It stops at the limits. cut then tells that the patch goes on.
func readPatch(r io.Reader) (lines []patchLine, cut bool, err error) {
	lr := &io.LimitedReader{R: r, N: maxPatchBytes}
	br := bufio.NewReader(lr)
	header := false
	for {
		s, err := br.ReadString('\n')
		if s != "" {
			if len(lines) == maxPatchLines {
				return lines, true, nil
			}
			s = strings.TrimSuffix(s, "\n")
			var kind patchKind
			kind, header = patchLineKind(s, header)
			s = strings.ReplaceAll(s, "\t", patchTab)
			lines = append(lines, patchLine{kind: kind, text: termtext.OneLine(s, maxPatchLine)})
		}
		switch {
		case errors.Is(err, io.EOF):
			return lines, lr.N <= 0, nil
		case err != nil:
			return lines, false, err
		}
	}
}

// patchLineKind returns the kind of a line. header tells that the line is
// in the header of a file, from "diff --git" to the first "@@" line. A line
// of a file always starts with " ", "+", "-" or "\", so it cannot look like
// a header.
func patchLineKind(s string, header bool) (patchKind, bool) {
	switch {
	case strings.HasPrefix(s, "diff --git "):
		return patchMeta, true
	case strings.HasPrefix(s, "@@"):
		return patchHunk, false
	case header:
		return patchMeta, true
	case strings.HasPrefix(s, "+"):
		return patchNew, false
	case strings.HasPrefix(s, "-"):
		return patchOld, false
	}
	return patchText, false
}

func (v *patchView) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case patchMsg:
		if msg.v == v {
			v.lines, v.cut, v.err, v.loaded = msg.lines, msg.cut, msg.err, true
		}
	case tea.WindowSizeMsg:
		v.scroll(0)
	case tea.KeyPressMsg:
		return v.key(msg)
	}
	return nil
}

func (v *patchView) key(k tea.KeyPressMsg) tea.Cmd {
	km := v.keyMap
	switch {
	case key.Matches(k, km.nav.up):
		v.scroll(-1)
	case key.Matches(k, km.nav.down):
		v.scroll(1)
	case key.Matches(k, km.nav.pageUp):
		v.scroll(-v.height())
	case key.Matches(k, km.nav.pageDown):
		v.scroll(v.height())
	case key.Matches(k, km.nav.home):
		v.scroll(-len(v.lines))
	case key.Matches(k, km.nav.end):
		v.scroll(len(v.lines))
	case key.Matches(k, km.left):
		v.side = max(v.side-patchSide, 0)
	case key.Matches(k, km.right):
		v.side = min(v.side+patchSide, maxPatchLine)
	}
	return nil
}

// height is the number of lines of the patch on the screen: the body less
// the path.
func (v *patchView) height() int { return max(v.e.bodyHeight-1, 1) }

func (v *patchView) scroll(n int) {
	v.offset = max(min(v.offset+n, len(v.lines)-v.height()), 0)
}

func (v *patchView) keys() []key.Binding {
	k := v.keyMap
	return []key.Binding{k.nav.up, k.nav.down, k.nav.pageUp, k.nav.pageDown, k.left, k.right}
}

func (v *patchView) fullKeys() []key.Binding {
	return append(v.keyMap.nav.all(), v.keyMap.left, v.keyMap.right)
}

func (v *patchView) view(w, h int) string {
	st := v.e.st
	out := []string{st.header.Render(truncateLeft(pathText(v.path), w))}
	switch {
	case !v.loaded:
		return strings.Join(append(out, "  Loading the patch…"), "\n")
	case v.err != nil && len(v.lines) == 0:
		return strings.Join(append(out, paragraphs(w, "Cannot show the patch: "+termtext.OneLine(v.err.Error(), maxErrorText),
			"Press Esc to go back, then press r to read the changes again.")), "\n")
	case len(v.lines) == 0:
		return strings.Join(append(out, "  The change has no text to show."), "\n")
	}
	styles := map[patchKind]lipgloss.Style{patchMeta: st.header, patchHunk: st.faint, patchNew: st.good, patchOld: st.bad}
	for _, l := range v.lines[v.offset:min(v.offset+h-1, len(v.lines))] {
		text := truncate(cutLeft(l.text, v.side), w)
		if s, ok := styles[l.kind]; ok {
			text = s.Render(text)
		}
		out = append(out, text)
	}
	return strings.Join(out, "\n")
}

// cutLeft removes the first n cells of plain text.
func cutLeft(s string, n int) string {
	if n <= 0 {
		return s
	}
	for i, r := range s {
		if n <= 0 {
			return s[i:]
		}
		n -= width(string(r))
	}
	return ""
}

func (v *patchView) info() string {
	if !v.loaded || len(v.lines) == 0 {
		return ""
	}
	s := fmt.Sprintf("Lines %d to %d of %d.", v.offset+1, min(v.offset+v.height(), len(v.lines)), len(v.lines))
	switch {
	case v.err != nil:
		s += " The patch is not complete: " + termtext.OneLine(v.err.Error(), maxErrorText)
	case v.cut:
		s += " The patch is longer. To see all of it, run: sandpit diff " + termtext.OneLine(v.sandbox, maxText) + " PATH"
	}
	return s
}

var _ fullKeyer = (*patchView)(nil)
