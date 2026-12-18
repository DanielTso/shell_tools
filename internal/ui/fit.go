package ui

// Fit cleans s and cuts it to at most w cells, ending with an ellipsis when it
// had to cut. It is for text taken from another program that is put next to
// text the tool wrote itself: cutting it to a share of the line first keeps the
// tool's own words from being pushed off the screen.
func Fit(s string, w int) string { return cut(Clean(s), w) }
