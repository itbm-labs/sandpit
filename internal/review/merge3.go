package review

import (
	"bytes"
	"slices"
	"strings"
)

// This file merges the changes of the host and of the sandbox in a text
// file, with the semantics of "git merge-file": a change of only one side
// goes into the result, the same change on both sides goes in one time, and
// two changes that overlap or touch are in conflict. The content of the
// sandbox is guest data, so the diff has a limit of work: past it, the merge
// can only find more conflicts, and never drops a line of a side.

const (
	// MaxMergeBytes is the largest size of the host file and of the sandbox
	// file that Apply merges.
	MaxMergeBytes int64 = 4 << 20
	// maxMergeLines is the largest number of lines of a file that Apply
	// merges.
	maxMergeLines = 500_000
	// maxDiffEdits is the largest number of added and deleted lines that
	// lineDiff finds with the algorithm of Myers. Past it, lineDiff cuts the
	// texts at the lines that each text has one time.
	maxDiffEdits = 1000
	// maxDiffWork limits the steps of one lineDiff, and maxMyersWork those of
	// one part of the texts. maxAnchorWork limits the lines that lineDiff
	// compares to cut the texts. The diffs of all regions that both sides
	// changed have these limits together.
	maxDiffWork   = 100_000_000
	maxMyersWork  = 20_000_000
	maxAnchorWork = 20_000_000
	// smallDiff is the number of lines of a part of the texts that lineDiff
	// gives to the algorithm of Myers at once. For a larger part, it first
	// looks for the lines that each text has one time.
	smallDiff = 64
	// conflictJoin is the largest number of equal lines between two conflicts
	// that become one conflict, as in Git.
	conflictJoin = 3

	markHost    = "<<<<<<< host"
	markMiddle  = "======="
	markSandbox = ">>>>>>> sandbox"
)

// lineChange is a change of a text: the lines a0 to a1 of the old text are
// the lines b0 to b1 of the new text.
type lineChange struct{ a0, a1, b0, b1 int }

// mergeText merges the changes from base to host and from base to guest. When
// known is false, nobody knows the base, and each difference of host and
// guest is a conflict. With markers, each conflict is in the result, between
// the marker lines of Git. Without markers, a conflict gives no result.
//
// It gives the merged text and the number of conflicts.
func mergeText(base, host, guest []byte, known, markers bool) ([]byte, int) {
	if !known {
		base = nil
	}
	in := interner{}
	b, h, g := in.split(base), in.split(host), in.split(guest)
	m := merger{in: &in, host: h, guest: g, last: -1}
	d := differ{places: make([]place, len(in.text))}
	d.reset()
	hs := d.lineDiff(b, h)
	d.reset()
	gs := d.lineDiff(b, g)
	d.reset()
	m.differ = &d
	pos := 0 // the next line of base
	offH, offG := 0, 0
	for len(hs) > 0 || len(gs) > 0 {
		switch {
		case len(gs) == 0 || len(hs) > 0 && hs[0].a1 < gs[0].a0:
			c := hs[0]
			hs = hs[1:]
			m.change(h[pos+offH : c.b1])
			pos, offH = c.a1, c.b1-c.a1
			continue
		case len(hs) == 0 || gs[0].a1 < hs[0].a0:
			c := gs[0]
			gs = gs[1:]
			m.change(g[pos+offG : c.b1])
			pos, offG = c.a1, c.b1-c.a1
			continue
		}
		// The changes overlap or touch. Take all changes that touch the
		// region from start to end.
		start := min(hs[0].a0, gs[0].a0)
		m.common(b[pos:start])
		h0, g0, end := start+offH, start+offG, start
		for {
			if len(hs) > 0 && hs[0].a0 <= end {
				end, offH = max(end, hs[0].a1), hs[0].b1-hs[0].a1
				hs = hs[1:]
				continue
			}
			if len(gs) > 0 && gs[0].a0 <= end {
				end, offG = max(end, gs[0].a1), gs[0].b1-gs[0].a1
				gs = gs[1:]
				continue
			}
			break
		}
		m.both(h0, end+offH, g0, end+offG)
		pos = end
	}
	m.common(b[pos:])
	return m.result(markers)
}

// interner gives a number to each different line, so that the diff compares
// numbers.
type interner struct {
	ids  map[string]int
	text []string
}

// split gives the numbers of the lines of data. A line has its new line, so a
// last line with none is another line.
func (in *interner) split(data []byte) []int {
	if in.ids == nil {
		in.ids = map[string]int{}
	}
	out := make([]int, 0, bytes.Count(data, []byte("\n"))+1)
	for line := range bytes.Lines(data) {
		id, ok := in.ids[string(line)]
		if !ok {
			id = len(in.text)
			s := string(line)
			in.ids[s] = id
			in.text = append(in.text, s)
		}
		out = append(out, id)
	}
	return out
}

// merger collects the parts of the result of mergeText.
type merger struct {
	in          *interner
	differ      *differ
	host, guest []int
	parts       []mergePart
	// last is the index of the last conflict in parts, when only equal lines
	// come after it, else -1.
	last int
}

// mergePart is a part of the result: lines, or a conflict of the lines h0 to
// h1 of the host file with the lines g0 to g1 of the sandbox file.
type mergePart struct {
	lines          []int
	conflict       bool
	h0, h1, g0, g1 int
}

// common adds lines that no side changed, or that both sides have.
func (m *merger) common(lines []int) {
	if len(lines) > 0 {
		m.parts = append(m.parts, mergePart{lines: lines})
	}
}

// change adds lines with a change of one side.
func (m *merger) change(lines []int) {
	m.common(lines)
	m.last = -1
}

// both adds a region that both sides changed. When both sides have the same
// lines, there is no conflict. Else the equal lines of both sides stay out of
// the conflicts, but not a few lines between two conflicts.
func (m *merger) both(h0, h1, g0, g1 int) {
	pos := h0
	for _, c := range m.differ.lineDiff(m.host[h0:h1], m.guest[g0:g1]) {
		m.common(m.host[pos : h0+c.a0])
		pos = h0 + c.a1
		n := mergePart{conflict: true, h0: h0 + c.a0, h1: h0 + c.a1, g0: g0 + c.b0, g1: g0 + c.b1}
		if m.last >= 0 && n.h0-m.parts[m.last].h1 <= conflictJoin {
			n.h0, n.g0 = m.parts[m.last].h0, m.parts[m.last].g0
			m.parts = m.parts[:m.last]
		}
		m.last = len(m.parts)
		m.parts = append(m.parts, n)
	}
	m.common(m.host[pos:h1])
}

// result gives the text and the number of conflicts.
func (m *merger) result(markers bool) ([]byte, int) {
	conflicts := 0
	for _, p := range m.parts {
		if p.conflict {
			conflicts++
		}
	}
	if conflicts > 0 && !markers {
		return nil, conflicts
	}
	eol := m.eol()
	var out bytes.Buffer
	for _, p := range m.parts {
		if !p.conflict {
			m.write(&out, p.lines)
			continue
		}
		out.WriteString(markHost + eol)
		m.side(&out, m.host[p.h0:p.h1], eol)
		out.WriteString(markMiddle + eol)
		m.side(&out, m.guest[p.g0:p.g1], eol)
		out.WriteString(markSandbox + eol)
	}
	return out.Bytes(), conflicts
}

// write writes the text of the lines.
func (m *merger) write(out *bytes.Buffer, lines []int) {
	for _, l := range lines {
		out.WriteString(m.in.text[l])
	}
}

// side writes the lines of one side of a conflict. The next marker must start
// a line.
func (m *merger) side(out *bytes.Buffer, lines []int, eol string) {
	m.write(out, lines)
	if n := len(lines); n > 0 && !strings.HasSuffix(m.in.text[lines[n-1]], "\n") {
		out.WriteString(eol)
	}
}

// eol gives the line end of the marker lines: that of the first line of the
// host file, or of the sandbox file.
func (m *merger) eol() string {
	for _, lines := range [][]int{m.host, m.guest} {
		if len(lines) > 0 && strings.HasSuffix(m.in.text[lines[0]], "\r\n") {
			return "\r\n"
		}
	}
	return "\n"
}

// differ compares texts as lists of line numbers of an interner. It marks the
// deleted lines of a and the added lines of b.
type differ struct {
	a, b       []int
	dels, adds []bool
	// work and anchorWork are the rest of maxDiffWork and maxAnchorWork.
	work, anchorWork int
	// places has an entry for each number of the interner. All entries are
	// empty between two calls of cut.
	places []place
	// trace is the memory of myers.
	trace []int32
}

// place tells how many times a and b have a line, and where they have it last.
type place struct{ na, nb, ia, ib int32 }

// reset gives the next diffs the complete limits of work.
func (d *differ) reset() { d.work, d.anchorWork = maxDiffWork, maxAnchorWork }

// lineDiff gives the changes from the lines a to the lines b, in order. There
// is at least one equal line between two changes.
func (d *differ) lineDiff(a, b []int) []lineChange {
	d.a, d.b, d.dels, d.adds = a, b, make([]bool, len(a)), make([]bool, len(b))
	d.run(0, len(a), 0, len(b))
	var out []lineChange
	for i, j := 0, 0; i < len(a) || j < len(b); {
		c := lineChange{a0: i, b0: j}
		for i < len(a) && d.dels[i] {
			i++
		}
		for j < len(b) && d.adds[j] {
			j++
		}
		if i > c.a0 || j > c.b0 {
			c.a1, c.b1 = i, j
			out = append(out, c)
			continue
		}
		i++
		j++
	}
	return out
}

// run compares the lines a0 to a1 of a with the lines b0 to b1 of b.
func (d *differ) run(a0, a1, b0, b1 int) {
	for a0 < a1 && b0 < b1 && d.a[a0] == d.b[b0] {
		a0, b0 = a0+1, b0+1
	}
	for a0 < a1 && b0 < b1 && d.a[a1-1] == d.b[b1-1] {
		a1, b1 = a1-1, b1-1
	}
	if a0 < a1 && b0 < b1 {
		lines := a1 - a0 + b1 - b0
		c, known := lineCut{}, false
		cut := func() {
			if d.anchorWork -= lines; d.anchorWork >= 0 {
				c, known = d.cut(a0, a1, b0, b1), true
			}
		}
		if lines > smallDiff {
			// This costs much less than myers for texts with few equal
			// lines, or with many lines in another order.
			cut()
		}
		if known && c.exact {
			i, j := a0, b0
			for _, p := range append(c.pairs, pair{a1 - a0, b1 - b0}) {
				d.mark(i, a0+p.x, j, b0+p.y)
				i, j = a0+p.x+1, b0+p.y+1
			}
			return
		}
		if c.edits <= maxDiffEdits && d.myers(a0, a1, b0, b1) {
			return
		}
		if !known {
			cut()
		}
		if len(c.pairs) > 0 {
			i, j := a0, b0
			for _, p := range c.pairs {
				d.run(i, a0+p.x, j, b0+p.y)
				i, j = a0+p.x+1, b0+p.y+1
			}
			d.run(i, a1, j, b1)
			return
		}
	}
	d.mark(a0, a1, b0, b1)
}

// mark marks the lines a0 to a1 as deleted, and b0 to b1 as added.
func (d *differ) mark(a0, a1, b0, b1 int) {
	for i := a0; i < a1; i++ {
		d.dels[i] = true
	}
	for j := b0; j < b1; j++ {
		d.adds[j] = true
	}
}

// myers finds the smallest number of added and deleted lines with the greedy
// algorithm of Myers ("An O(ND) Difference Algorithm and Its Variations").
// It marks them, or gives false when they are more than maxDiffEdits or when
// the work is too much.
func (d *differ) myers(a0, a1, b0, b1 int) bool {
	a, b := d.a[a0:a1], d.b[b0:b1]
	budget := min(d.work, maxMyersWork)
	d.work -= budget
	defer func() { d.work += max(budget, 0) }()
	limit := min(len(a)+len(b), maxDiffEdits)
	// The row e of the trace has e+1 numbers: the largest x that e edits
	// reach on the diagonals k = x - y from -e to e, in steps of 2. So the
	// diagonals k-1 and k+1 of the number i are i-1 and i in the row before.
	d.trace = d.trace[:0]
	var last []int32
	for e := 0; e <= limit; e++ {
		if budget -= 2*e + 1; budget < 0 {
			return false
		}
		start := len(d.trace)
		d.trace = slices.Grow(d.trace, e+1)[:start+e+1]
		row := d.trace[start:]
		for i := range row {
			x := 0
			switch {
			case e == 0:
			case i == 0 || i < e && last[i-1] < last[i]:
				x = int(last[i])
			default:
				x = int(last[i-1]) + 1
			}
			y := x + e - 2*i
			from := x
			for x < len(a) && y < len(b) && a[x] == b[y] {
				x, y = x+1, y+1
			}
			budget -= x - from
			row[i] = int32(x)
			if x >= len(a) && y >= len(b) {
				d.back(e, i, a0, b0)
				return true
			}
		}
		last = row
	}
	return false
}

// back follows the steps of myers from the number i of the row e, the end, and
// marks the lines.
func (d *differ) back(e, i, a0, b0 int) {
	for ; e > 0; e-- {
		row := d.trace[(e-1)*e/2:]
		if i == 0 || i < e && row[i-1] < row[i] {
			// An added line: the diagonal k+1, so the number i.
			d.adds[b0+int(row[i])+e-1-2*i] = true
		} else {
			i--
			d.dels[a0+int(row[i])] = true
		}
	}
}

// lineCut is a result of cut.
type lineCut struct {
	// pairs is the longest list of pairs of equal lines that both texts have
	// one time each, in the order of both.
	pairs []pair
	// edits is a number of added and deleted lines: each diff has this
	// number or more.
	edits int
	// exact tells that the texts have no other equal lines. So the smallest
	// diff keeps the lines of pairs, and no other line.
	exact bool
}

// cut looks for the lines that the lines a0 to a1 of a and b0 to b1 of b have
// one time each.
func (d *differ) cut(a0, a1, b0, b1 int) lineCut {
	a, b := d.a[a0:a1], d.b[b0:b1]
	for i, l := range a {
		p := &d.places[l]
		p.na, p.ia = p.na+1, int32(i)
	}
	for j, l := range b {
		p := &d.places[l]
		p.nb, p.ib = p.nb+1, int32(j)
	}
	// The longest increasing subsequence of the places in b, in the order
	// of a.
	var all []pair
	var ends []int // ends[n] is the index in all of the best end of a list with n+1 pairs
	var prev []int
	for i, l := range a {
		p := d.places[l]
		if p.na != 1 || p.nb != 1 {
			continue
		}
		y := int(p.ib)
		n, _ := slices.BinarySearchFunc(ends, y, func(e, y int) int { return all[e].y - y })
		all = append(all, pair{i, y})
		if n > 0 {
			prev = append(prev, ends[n-1])
		} else {
			prev = append(prev, -1)
		}
		if n == len(ends) {
			ends = append(ends, len(all)-1)
		} else {
			ends[n] = len(all) - 1
		}
	}
	// No diff keeps more lines than the longest list and all other lines
	// that both have.
	other := 0
	for _, l := range a {
		p := &d.places[l]
		if p.na != 1 || p.nb != 1 {
			other += int(min(p.na, p.nb))
		}
		*p = place{}
	}
	for _, l := range b {
		d.places[l] = place{}
	}
	out := make([]pair, len(ends), len(ends)+1)
	if len(ends) > 0 {
		for i, e := len(ends)-1, ends[len(ends)-1]; i >= 0; i, e = i-1, prev[e] {
			out[i] = all[e]
		}
	}
	return lineCut{pairs: out, edits: len(a) + len(b) - 2*(len(ends)+other), exact: other == 0}
}
