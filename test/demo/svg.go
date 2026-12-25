package main

import (
	"fmt"
	"html"
	"slices"
	"strconv"
	"strings"
)

// The size of the picture, in pixels.
const (
	fontSize  = 14
	cellWidth = 8.4
	rowHeight = 19
	margin    = 16
)

// theme has the colours of a picture. Each colour of a text has a contrast
// of at least 4.5 to 1 with the background.
type theme struct {
	background, border, text, comment, prompt, cursor string
	// colors has the 16 colours of a terminal, from colour 0.
	colors [16]string
}

var (
	light = theme{
		background: "#ffffff", border: "#d1d9e0", text: "#1f2328", comment: "#59636e", prompt: "#0969da", cursor: "#818b98",
		colors: [16]string{
			"#24292f", "#cf222e", "#116329", "#7d4e00", "#0969da", "#8250df", "#1b7c83", "#59636e",
			"#57606a", "#a40e26", "#1a7f37", "#633c01", "#0550ae", "#6639ba", "#3192aa", "#59636e",
		},
	}
	dark = theme{
		background: "#0d1117", border: "#3d444d", text: "#f0f6fc", comment: "#9198a1", prompt: "#4493f8", cursor: "#656c76",
		colors: [16]string{
			"#9198a1", "#ff7b72", "#3fb950", "#d29922", "#58a6ff", "#bc8cff", "#39c5cf", "#b1bac4",
			"#9198a1", "#ffa198", "#56d364", "#e3b341", "#79c0ff", "#d2a8ff", "#56d4dd", "#ffffff",
		},
	}
)

// svg draws the session. With motion, the picture plays the session again and
// again. Without it, and for a reader who turns motion off, it is the last
// screen.
func svg(sc *scenario, s *screen, end duration, th theme, motion bool) string {
	width := num(float64(sc.Columns)*cellWidth + 2*margin)
	height := sc.Rows*rowHeight + 2*margin
	last := max(0, len(s.lines)-sc.Rows)

	var css, body strings.Builder
	fmt.Fprintf(&css, "text{font:%dpx ui-monospace,SFMono-Regular,Menlo,Consolas,'Liberation Mono',monospace;fill:%s;white-space:pre}\n", fontSize, th.text)
	fmt.Fprintf(&css, ".b{font-weight:600}.n{fill:%s}.p{fill:%s}\n", th.comment, th.prompt)
	for i, c := range th.colors {
		if slices.ContainsFunc(s.lines, func(l line) bool {
			return slices.ContainsFunc(l.cells, func(c cell) bool { return int(c.st.color) == i+1 })
		}) {
			fmt.Fprintf(&css, ".f%d{fill:%s}\n", i, c)
		}
	}

	// The rules of the last screen. The animations replace them.
	final := s.moves[len(s.moves)-1]
	place := func(row, col int) string {
		return fmt.Sprintf("{transform:translate(%spx,%dpx)}", num(float64(col)*cellWidth), row*rowHeight)
	}
	fmt.Fprintf(&css, ".s%s.c%s\n", place(-last, 0), place(final.row, final.col))

	at := func(t duration) string { return num(100*t.Seconds()/end.Seconds()) + "%" }
	play := func(name string) string {
		return fmt.Sprintf("animation:%s %ss step-end infinite", name, num(end.Seconds()))
	}
	if motion {
		scroll, cursor := "", ""
		top := 0
		for _, m := range s.moves {
			if t := max(0, m.row-sc.Rows+1); t > top {
				top = t
				scroll += at(m.at) + place(-top, 0)
			}
			cursor += at(m.at) + place(m.row, m.col)
		}
		fmt.Fprintf(&css, "@keyframes s{0%%{transform:none}%s}.s{%s}\n", scroll, play("s"))
		fmt.Fprintf(&css, "@keyframes c{0%%{transform:none}%s}.c{%s}\n", cursor, play("c"))
	}

	// One text element for each group of characters that come at the same
	// time and look the same. Each time has a class.
	times := map[duration]string{}
	for row, l := range s.lines {
		if !motion && row < last {
			continue
		}
		for from := 0; from < len(l.cells); {
			c := l.cells[from]
			to := from + 1
			for to < len(l.cells) && same(l.cells[to], c, motion) {
				to++
			}
			text := make([]rune, 0, to-from)
			for _, c := range l.cells[from:to] {
				text = append(text, c.r)
			}
			x := from
			from = to
			if c.r == 0 || strings.TrimSpace(string(text)) == "" {
				continue
			}
			class := classes(c.st)
			if motion {
				name, ok := times[c.at]
				if !ok {
					name = "t" + strconv.Itoa(len(times))
					times[c.at] = name
					fmt.Fprintf(&css, "@keyframes %s{0%%{visibility:hidden}%s{visibility:visible}}.%s{%s}\n", name, at(c.at), name, play(name))
				}
				class = append(class, name)
			}
			fmt.Fprintf(&body, `<text x="%s" y="%d"`, num(float64(x)*cellWidth), row*rowHeight+fontSize)
			if len(text) > 1 {
				// The columns stay straight with each font of the reader.
				fmt.Fprintf(&body, ` textLength="%s"`, num(float64(len(text))*cellWidth))
			}
			if len(class) > 0 {
				fmt.Fprintf(&body, ` class="%s"`, strings.Join(class, " "))
			}
			fmt.Fprintf(&body, ">%s</text>\n", html.EscapeString(string(text)))
		}
	}
	css.WriteString("@media (prefers-reduced-motion:reduce){*{animation:none!important}}\n")

	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %s %d" width="%s" height="%d" role="img" aria-labelledby="title">`+"\n", width, height, width, height)
	fmt.Fprintf(&b, "<!-- Made by make demo from test/demo/scenario.yaml. Do not edit. -->\n")
	fmt.Fprintf(&b, "<title id=\"title\">%s</title>\n<style>\n%s</style>\n", html.EscapeString(sc.Title), css.String())
	fmt.Fprintf(&b, `<rect x=".5" y=".5" width="%s" height="%d" rx="8" fill="%s" stroke="%s"/>`+"\n", num(float64(sc.Columns)*cellWidth+2*margin-1), height-1, th.background, th.border)
	fmt.Fprintf(&b, `<svg x="%d" y="%d" width="%s" height="%d">`+"\n", margin, margin, num(float64(sc.Columns)*cellWidth), sc.Rows*rowHeight)
	fmt.Fprintf(&b, `<g class="s"><rect class="c" width="%s" height="%d" y="1" fill="%s"/>`+"\n", num(cellWidth), rowHeight-2, th.cursor)
	b.WriteString(body.String())
	b.WriteString("</g>\n</svg>\n</svg>\n")
	return b.String()
}

// same tells if two cells belong in one text element. The times matter only
// for a picture with motion.
func same(a, b cell, motion bool) bool {
	return a.st == b.st && (a.at == b.at || !motion) && (a.r == 0) == (b.r == 0)
}

// classes returns the classes of a style.
func classes(st style) []string {
	var out []string
	if st.bold {
		out = append(out, "b")
	}
	if st.comment {
		out = append(out, "n")
	}
	if st.prompt {
		out = append(out, "p")
	}
	if st.color > 0 {
		out = append(out, "f"+strconv.Itoa(int(st.color)-1))
	}
	return out
}

// num writes a number with at most three decimals.
func num(f float64) string {
	return strings.TrimRight(strings.TrimRight(strconv.FormatFloat(f, 'f', 3, 64), "0"), ".")
}
