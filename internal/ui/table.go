package ui

import (
	"strings"
	"unicode"
)

// Column describes one table column.
type Column struct {
	Title     string
	Min       int  // narrowest width before the column is cut further
	Flex      bool // gives up width first when the table is too narrow
	DropBelow int  // hidden when the table width is below this; 0 means never
}

const (
	ellipsis = "…"
	gap      = 2 // spaces between columns
	marker   = 1 // width of the selection marker
)

// Clean removes control characters and terminal escape codes, so that text
// taken from another program (a command line, a folder name) cannot move the
// cursor, change the title or fake other output. Bidirectional override
// characters are removed too, because they can reorder what is shown.
func Clean(s string) string {
	var b strings.Builder
	rs := []rune(s)
	noTerminator := false
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == 0x1b:
			i = skipEscape(rs, i)
		case r == 0x9b: // C1 CSI
			i = skipCSI(rs, i+1)
		case r == 0x9d || r == 0x90 || r == 0x98 || r == 0x9e || r == 0x9f: // C1 string introducers
			// With no terminator the introducer alone is dropped, not the rest of
			// the text: what follows may be text the program wrote itself.
			// Once a search has found no terminator, none is left after that point
			// either, so later introducers are dropped without searching again.
			if noTerminator {
				break
			}
			if end, ok := skipString(rs, i+1); ok {
				i = end
			} else {
				noTerminator = true
			}
		case unicode.IsControl(r):
		case isBidi(r):
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isBidi(r rune) bool {
	return r == 0x061c || r == 0x200e || r == 0x200f || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069)
}

// skipEscape returns the index of the last rune of the escape sequence that
// starts at rs[i] (an ESC).
func skipEscape(rs []rune, i int) int {
	if i+1 >= len(rs) {
		return i
	}
	switch rs[i+1] {
	case '[':
		return skipCSI(rs, i+2)
	case ']', 'P', 'X', '^', '_':
		end, _ := skipString(rs, i+2) // an unterminated string swallows the rest
		return end
	}
	// ESC, optional intermediates (0x20-0x2f), then one final byte.
	j := i + 1
	for j < len(rs) && rs[j] >= 0x20 && rs[j] <= 0x2f {
		j++
	}
	if j < len(rs) && rs[j] >= 0x30 && rs[j] <= 0x7e {
		return j
	}
	return j - 1
}

// skipCSI skips parameters, intermediates and the final byte, starting at the
// first rune after "ESC [". It returns the index of the last rune consumed.
func skipCSI(rs []rune, j int) int {
	for j < len(rs) && rs[j] >= 0x30 && rs[j] <= 0x3f {
		j++
	}
	for j < len(rs) && rs[j] >= 0x20 && rs[j] <= 0x2f {
		j++
	}
	if j < len(rs) && rs[j] >= 0x40 && rs[j] <= 0x7e {
		return j
	}
	return j - 1
}

// skipString skips an OSC/DCS-style string up to BEL or ST (ESC \). An
// unterminated string swallows the rest of the text, which is the safe choice
// for ESC sequences. terminated says whether a terminator was found.
func skipString(rs []rune, j int) (end int, terminated bool) {
	for ; j < len(rs); j++ {
		if rs[j] == 0x07 || rs[j] == 0x9c {
			return j, true
		}
		if rs[j] == 0x1b && j+1 < len(rs) && rs[j+1] == '\\' {
			return j + 1, true
		}
	}
	return len(rs) - 1, false
}

// cut shortens s to at most w display cells, ending with an ellipsis when it
// had to cut. It works on plain text (no escape codes).
func cut(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if Width(s) <= w {
		return s
	}
	if w == 1 {
		return ellipsis
	}
	head, _, hw := Split(s, w-Width(ellipsis))
	if hw > w-Width(ellipsis) { // the first cluster alone is too wide
		return ellipsis
	}
	out := head + ellipsis
	if Width(out) > w { // a cluster that was measured differently alone
		return ellipsis
	}
	return out
}

func pad(s string, w int) string {
	if d := w - Width(s); d > 0 {
		return s + strings.Repeat(" ", d)
	}
	return s
}

// Table draws a header and as many rows as fit in height lines, scrolled so
// the selected row (an index into rows, or -1) is visible. No line is wider
// than width. Every cell is passed through Clean.
func Table(width, height int, cols []Column, rows [][]string, selected int, th Theme) string {
	if width < marker+1 {
		width = marker + 1
	}
	var vis []int
	for i, c := range cols {
		if c.DropBelow == 0 || width >= c.DropBelow {
			vis = append(vis, i)
		}
	}
	cells := make([][]string, len(rows))
	for r, row := range rows {
		cells[r] = make([]string, len(cols))
		for c := range cols {
			if c < len(row) {
				cells[r][c] = Clean(row[c])
			}
		}
	}

	// Natural widths, then shrink flexible columns, then the rest, to fit.
	w := make([]int, len(cols))
	for _, c := range vis {
		w[c] = max(cols[c].Min, Width(cols[c].Title))
		for r := range cells {
			w[c] = max(w[c], Width(cells[r][c]))
		}
	}
	total := func() int {
		t := marker
		for i, c := range vis {
			if i > 0 {
				t += gap
			}
			t += w[c]
		}
		return t
	}
	for _, flex := range []bool{true, false} {
		for _, c := range vis {
			if over := total() - width; over > 0 && cols[c].Flex == flex {
				floor := max(cols[c].Min, 1)
				w[c] = max(floor, w[c]-over)
			}
		}
	}
	for over := total() - width; over > 0 && len(vis) > 0; over = total() - width { // below every Min: take from the widest
		widest := vis[0]
		for _, c := range vis {
			if w[c] > w[widest] {
				widest = c
			}
		}
		if w[widest] <= 1 {
			break
		}
		w[widest] -= min(over, w[widest]-1)
	}

	line := func(m string, vals []string) string {
		var b strings.Builder
		b.WriteString(m)
		for i, c := range vis {
			if i > 0 {
				b.WriteString(strings.Repeat(" ", gap))
			}
			b.WriteString(pad(cut(vals[c], w[c]), w[c]))
		}
		return cut(strings.TrimRight(b.String(), " "), width)
	}

	titles := make([]string, len(cols))
	for i, c := range cols {
		titles[i] = c.Title
	}
	out := []string{th.Header.Render(line(" ", titles))}

	visible := max(height-1, 1)
	start := 0
	if len(rows) > visible {
		start = min(max(selected-visible/2, 0), len(rows)-visible)
	}
	end := min(start+visible, len(rows))
	for r := start; r < end; r++ {
		if r == selected {
			s := line(">", cells[r])
			out = append(out, th.Selected.Render(pad(s, width)))
		} else {
			out = append(out, line(" ", cells[r]))
		}
	}
	return strings.Join(out, "\n")
}
