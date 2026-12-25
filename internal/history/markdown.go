package history

import (
	"bufio"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// cleanBlock makes a text of a conversation safe for a terminal and for a
// file: it keeps new lines and tabs, and removes the other control
// characters, the bidi controls and bad UTF-8.
func cleanBlock(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n', r == '\t':
			return r
		case r == utf8.RuneError, unicode.IsControl(r), unicode.Is(unicode.Bidi_Control, r), r == '\u2028', r == '\u2029':
			return -1
		}
		return r
	}, s)
}

// Markdown writes the conversation e as Markdown. r is its main file.
func Markdown(w io.Writer, e Entry, r io.Reader) error {
	if !e.HasTranscript() {
		return ErrNoTranscript
	}
	bw := bufio.NewWriterSize(w, 32<<10)
	title := e.Info.Title
	if title == "" {
		title = "Conversation " + e.ID
	}
	fmt.Fprintf(bw, "# %s\n\n", title)
	row := func(name, value string) {
		if value != "" {
			fmt.Fprintf(bw, "- %s: %s\n", name, strings.ReplaceAll(cleanBlock(value), "\n", " "))
		}
	}
	row("Agent", e.Agent)
	row("Folder", e.Workspace)
	row("Sandbox", e.Sandbox)
	row("Started", minute(e.Info.Started))
	row("Last change", minute(e.Updated))

	last, at := Kind(0), time.Time{}
	_, err := Parse(e.Agent, r, func(it Item) error {
		switch it.Kind {
		case UserText:
			// The parts of one message have the same time.
			if last != UserText || !it.Time.Equal(at) {
				fmt.Fprintf(bw, "\n## User%s\n", clock(it.Time))
			}
			fmt.Fprintf(bw, "\n%s\n", it.Text)
		case AgentText:
			// The text after a tool call belongs to the same answer.
			if last == UserText || last == 0 || last == Note {
				fmt.Fprintf(bw, "\n## Agent%s\n", clock(it.Time))
			}
			fmt.Fprintf(bw, "\n%s\n", it.Text)
		case ToolCall:
			if last == UserText || last == 0 || last == Note {
				fmt.Fprintf(bw, "\n## Agent%s\n", clock(it.Time))
			}
			fmt.Fprintf(bw, "\n**Tool: %s**\n", it.Tool)
			block(bw, it.Text)
		case ToolResult:
			name := "Result"
			if it.Failed {
				name = "Error"
			}
			fmt.Fprintf(bw, "\n%s:\n", name)
			block(bw, it.Text)
		case Note:
			fmt.Fprintf(bw, "\n_%s_\n", it.Text)
		}
		if it.Cut > 0 {
			fmt.Fprintf(bw, "\n_%d more bytes are not shown._\n", it.Cut)
		}
		last, at = it.Kind, it.Time
		// bufio.Writer keeps its first error.
		_, err := bw.Write(nil)
		return err
	})
	if err != nil {
		return err
	}
	return bw.Flush()
}

func minute(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02 15:04 UTC")
}

func clock(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return " (" + t.UTC().Format("15:04") + ")"
}

// block writes s as a code block. The fence is longer than each fence in s,
// so that s cannot end the block.
func block(w io.Writer, s string) {
	if s == "" {
		return
	}
	longest, n := 0, 0
	for _, r := range s {
		if r == '`' {
			n++
			longest = max(longest, n)
		} else {
			n = 0
		}
	}
	fence := strings.Repeat("`", max(3, longest+1))
	fmt.Fprintf(w, "\n%s\n%s\n%s\n", fence, strings.TrimRight(s, "\n"), fence)
}
