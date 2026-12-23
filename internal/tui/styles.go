package tui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/lipgloss/v2"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// styles are the text styles of the dashboard.
//
// With no colour (NO_COLOR is set to any value that is not empty, or TERM
// is dumb), each style is plain: the dashboard then writes no SGR
// sequence at all, so also no bold or reverse text. The marker ">" shows
// the selected row in both modes.
type styles struct {
	// plain tells that the styles have no colour and no text attributes.
	plain bool
	// ascii tells that the terminal is dumb: rules and borders use ASCII
	// characters.
	ascii bool

	title     lipgloss.Style
	tabActive lipgloss.Style
	tabIdle   lipgloss.Style
	header    lipgloss.Style
	selected  lipgloss.Style
	faint     lipgloss.Style
	errorText lipgloss.Style
	good      lipgloss.Style
	warn      lipgloss.Style
	bad       lipgloss.Style
	box       lipgloss.Style
	help      help.Styles
}

// noColor tells if the environment turns off colours: NO_COLOR with a
// value that is not empty (https://no-color.org), or TERM=dumb.
func noColor(getenv func(string) string) bool {
	return getenv("NO_COLOR") != "" || getenv("TERM") == "dumb"
}

// newStyles returns the styles for the environment of getenv.
func newStyles(getenv func(string) string) *styles {
	s := &styles{plain: noColor(getenv), ascii: getenv("TERM") == "dumb"}
	plain := lipgloss.NewStyle()
	box := plain.Border(lipgloss.RoundedBorder()).Padding(0, 1)
	if s.ascii {
		box = plain.Border(lipgloss.ASCIIBorder()).Padding(0, 1)
	}
	if s.plain {
		s.title, s.tabActive, s.tabIdle, s.header, s.selected = plain, plain, plain, plain, plain
		s.faint, s.errorText, s.good, s.warn, s.bad = plain, plain, plain, plain, plain
		s.box = box
		s.help = help.Styles{
			Ellipsis: plain, ShortKey: plain, ShortDesc: plain, ShortSeparator: plain,
			FullKey: plain, FullDesc: plain, FullSeparator: plain,
		}
		return s
	}
	s.title = plain.Bold(true)
	s.tabActive = plain.Bold(true).Reverse(true)
	s.tabIdle = plain
	s.header = plain.Bold(true)
	s.selected = plain.Reverse(true)
	s.faint = plain.Faint(true)
	s.errorText = plain.Bold(true).Foreground(lipgloss.Color("1"))
	s.good = plain.Foreground(lipgloss.Color("2"))
	s.warn = plain.Foreground(lipgloss.Color("3"))
	s.bad = plain.Foreground(lipgloss.Color("1"))
	s.box = box.BorderForeground(lipgloss.Color("6"))
	s.help = help.Styles{
		Ellipsis:       plain.Faint(true),
		ShortKey:       plain.Bold(true),
		ShortDesc:      plain.Faint(true),
		ShortSeparator: plain.Faint(true),
		FullKey:        plain.Bold(true),
		FullDesc:       plain,
		FullSeparator:  plain.Faint(true),
	}
	return s
}

// state returns the style of a sandbox state.
func (s *styles) state(st api.SandboxState) lipgloss.Style {
	switch st {
	case api.SandboxStateRunning:
		return s.good
	case api.SandboxStateError:
		return s.bad
	case api.SandboxStateStopped:
		return s.faint
	}
	return s.warn
}

// rule returns a horizontal line of w cells.
func (s *styles) rule(w int) string {
	if w <= 0 {
		return ""
	}
	if s.ascii {
		return strings.Repeat("-", w)
	}
	return strings.Repeat("─", w)
}

// ellipsis ends a text that truncate cuts.
const ellipsis = "…"

// width returns the number of cells of plain text.
func width(s string) int { return lipgloss.Width(s) }

// truncate cuts plain text to at most w cells. A cut text ends with an
// ellipsis. The text must have no escape sequences (clean it first).
func truncate(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if width(s) <= w {
		return s
	}
	var b strings.Builder
	used := 0
	for _, r := range s {
		rw := width(string(r))
		if used+rw > w-1 {
			break
		}
		b.WriteRune(r)
		used += rw
	}
	return b.String() + ellipsis
}

// truncateLeft cuts plain text to at most w cells, and keeps the end of
// the text. A cut text starts with an ellipsis. Use it for paths.
func truncateLeft(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if width(s) <= w {
		return s
	}
	runes := []rune(s)
	used := 0
	i := len(runes)
	for i > 0 {
		rw := width(string(runes[i-1]))
		if used+rw > w-1 {
			break
		}
		used += rw
		i--
	}
	return ellipsis + string(runes[i:])
}

// pad cuts plain text to w cells and fills it with spaces to w cells.
func pad(s string, w int) string {
	s = truncate(s, w)
	if n := w - width(s); n > 0 {
		s += strings.Repeat(" ", n)
	}
	return s
}

// padLeft is pad, but it puts the spaces before the text.
func padLeft(s string, w int) string {
	s = truncate(s, w)
	if n := w - width(s); n > 0 {
		s = strings.Repeat(" ", n) + s
	}
	return s
}

// humanSize formats a number of bytes, for example "1.5 GiB".
func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit && exp < 5; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
