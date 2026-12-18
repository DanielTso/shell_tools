package ui

import (
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestCutKeepsOutputForOrdinaryText(t *testing.T) {
	cases := []struct {
		in   string
		w    int
		want string
	}{
		{"hello", 5, "hello"},
		{"hello", 10, "hello"},
		{"hello world", 8, "hello w…"},
		{"hello world", 2, "h…"},
		{"hello world", 1, "…"},
		{"hello world", 0, ""},
		{`C:\dev\bakery\src`, 10, `C:\dev\ba…`},
		{"日本語のテキスト", 7, "日本語…"}, // wide runes: 3*2 + 1
		{"日本語のテキスト", 8, "日本語…"}, // the next wide rune would reach 9
		{"日本語のテキスト", 2, "…"},
		{"éa\u0301bcdef", 4, "éa\u0301b…"}, // a combining mark stays with its letter
	}
	for _, c := range cases {
		got := cut(c.in, c.w)
		if got != c.want {
			t.Errorf("cut(%q, %d) = %q, want %q", c.in, c.w, got, c.want)
		}
		if lipgloss.Width(got) > max(c.w, 0) {
			t.Errorf("cut(%q, %d) = %q is %d wide", c.in, c.w, got, lipgloss.Width(got))
		}
	}
}

// hostile is one letter, a very long run of zero-width marks, then plain text.
func hostile() string {
	return "a" + strings.Repeat("\u0301", 50000) + strings.Repeat("b", 300)
}

// within fails the test when f takes longer than limit. The old code took tens
// of seconds on this input.
func within(t *testing.T, limit time.Duration, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
	case <-time.After(limit):
		t.Fatalf("took longer than %v", limit)
	}
}

func TestCutIsLinearOnLongZeroWidthRuns(t *testing.T) {
	var got string
	within(t, 3*time.Second, func() { got = cut(hostile(), 20) })
	if w := lipgloss.Width(got); w > 20 || !strings.HasSuffix(got, "…") {
		t.Errorf("width %d, ends with ellipsis: %v", w, strings.HasSuffix(got, "…"))
	}
}

func TestTableIsLinearOnLongZeroWidthRuns(t *testing.T) {
	within(t, 3*time.Second, func() {
		out := Table(40, 5, cols(), [][]string{{"1", hostile(), "2", hostile(), hostile()}}, 0, NewTheme(true))
		for _, l := range strings.Split(out, "\n") {
			if w := lipgloss.Width(l); w > 40 {
				t.Errorf("line is %d wide: %q", w, l)
			}
		}
	})
}

func TestSplit(t *testing.T) {
	cases := []struct {
		in         string
		w          int
		head, rest string
		width      int
	}{
		{"abcdef", 3, "abc", "def", 3},
		{"abc", 10, "abc", "", 3},
		{"", 3, "", "", 0},
		{"日本語", 4, "日本", "語", 4},
		{"日本語", 3, "日", "本語", 2},
		{"日本語", 1, "日", "本語", 2}, // always makes progress, even past w
		{"e\u0301x", 1, "e\u0301", "x", 1},
		{"a\u0301\u0301\u0301b", 1, "a\u0301\u0301\u0301", "b", 1},
	}
	for _, c := range cases {
		head, rest, width := Split(c.in, c.w)
		if head != c.head || rest != c.rest || width != c.width {
			t.Errorf("Split(%q, %d) = %q, %q, %d; want %q, %q, %d", c.in, c.w, head, rest, width, c.head, c.rest, c.width)
		}
	}
}

func TestSplitIsLinearOnLongZeroWidthRuns(t *testing.T) {
	within(t, 3*time.Second, func() {
		s := hostile()
		for s != "" {
			_, rest, _ := Split(s, 10)
			s = rest
		}
	})
}

// Each unterminated introducer used to look for a terminator to the end of the
// text, so many of them were quadratic.
func TestCleanIsLinearOnManyUnterminatedIntroducers(t *testing.T) {
	for name, in := range map[string]string{
		"only introducers":      strings.Repeat("\u009d", 32767),
		"introducer and letter": strings.Repeat("\u009da", 16383),
		"mixed introducers":     strings.Repeat("\u0090\u0098\u009e\u009f\u009d", 6000),
		"escape strings":        strings.Repeat("\x1b]a", 10000),
	} {
		var got string
		within(t, 200*time.Millisecond, func() { got = Clean(in) })
		if strings.ContainsAny(got, "\u009d\u0090\u0098\u009e\u009f") {
			t.Errorf("%s: introducers left in %q", name, got[:20])
		}
	}
	if got, want := Clean(strings.Repeat("\u009da", 16383)), strings.Repeat("a", 16383); got != want {
		t.Errorf("letters after the introducers were lost: %d runes, want %d", len([]rune(got)), len([]rune(want)))
	}
}

// Whichever way a terminal counts wide text, cut text must fit.
func TestFitFitsUnderBothWidthMethods(t *testing.T) {
	names := map[string]string{
		"conjunct":  strings.Repeat("\u0915\u094d", 100) + "\u0915 end",
		"families":  strings.Repeat("\U0001F468\u200d\U0001F469\u200d\U0001F467\u200d\U0001F466", 20) + " end",
		"skin tone": strings.Repeat("\U0001F44D\U0001F3FD", 55) + " end",
		"u3000":     strings.Repeat("\u3000", 110) + " end",
		"mixed":     strings.Repeat("ab\U0001F468\u200d\U0001F469 \u0915\u094d\u0915", 30),
	}
	for label, s := range names {
		for _, w := range []int{1, 2, 5, 20, 79} {
			got := Fit(s, w)
			if g, wc := ansi.StringWidth(got), ansi.StringWidthWc(got); g > w || wc > w {
				t.Errorf("%s, w=%d: %q is %d wide by clusters and %d by wcwidth", label, w, got, g, wc)
			}
		}
	}
}

func TestWidthIsTheLargerCount(t *testing.T) {
	fam := "\U0001F468\u200d\U0001F469\u200d\U0001F467\u200d\U0001F466"
	if got, want := Width(fam), ansi.StringWidthWc(fam); got != want || got <= ansi.StringWidth(fam) {
		t.Errorf("Width(family) = %d, want the wcwidth count %d", got, want)
	}
	if got := Width("plain 日本"); got != 10 {
		t.Errorf("Width = %d, want 10", got)
	}
}
