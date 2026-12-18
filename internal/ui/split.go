package ui

import "github.com/charmbracelet/x/ansi"

// Width is the number of cells s takes on the screen, counted the cautious way.
// Terminals disagree about wide text: Bubble Tea v2 counts every character
// with wcwidth unless the terminal says it groups clusters, and lipgloss counts
// whole grapheme clusters. A name made of Devanagari conjuncts or emoji families
// is several times wider by one count than by the other. Width returns the
// larger of the two, so that text cut to it fits either way.
func Width(s string) int {
	return max(ansi.StringWidth(s), ansi.StringWidthWc(s))
}

// clusterWidth is Width for one grapheme cluster.
func clusterWidth(g string) int {
	return max(ansi.StringWidth(g), ansi.StringWidthWc(g))
}

// Split cuts the plain text s after the most grapheme clusters whose widths add
// up to at most w cells (counted as Width does). head is that part, rest is the
// remainder, and width is the width of head. It makes progress: when s is not
// empty, head holds at least one cluster, even if that cluster alone is wider
// than w.
//
// Each cluster is measured once, so the cost is linear in len(s) however many
// zero-width marks the text holds. Measuring the growing prefix again for every
// rune is quadratic, and text taken from other programs can be built to make it
// slow.
func Split(s string, w int) (head, rest string, width int) {
	i := 0
	for i < len(s) {
		c, _ := ansi.FirstGraphemeCluster(s[i:], ansi.GraphemeWidth)
		if c == "" { // cannot happen, but never loop without moving
			c = s[i : i+1]
		}
		cw := clusterWidth(c)
		if i > 0 && width+cw > w {
			break
		}
		i += len(c)
		width += cw
	}
	return s[:i], s[i:], width
}
