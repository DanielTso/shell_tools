package main

import (
	"strings"
	"testing"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// Terminals measure text in two ways: Bubble Tea v2 counts each character with
// wcwidth unless the terminal says it groups clusters (mode 2027), and the
// width functions in lipgloss count whole clusters. Names exist that are
// several times wider by one count than by the other, so the tool's own words
// must never sit behind a name.
var wideNames = map[string]string{
	"conjunct":  "node (PID 4242) holding port 3000\uff1f" + strings.Repeat("\u0915\u094d", 100) + "\u0915.exe",
	"families":  "node (PID 4242) holding port 3000\uff1f" + strings.Repeat("\U0001F468\u200d\U0001F469\u200d\U0001F467\u200d\U0001F466", 20) + ".exe",
	"skin tone": "node (PID 4242) holding port 3000\uff1f" + strings.Repeat("\U0001F44D\U0001F3FD", 55) + ".exe",
	"u3000":     "node (PID 4242) holding port 3000\uff1f" + strings.Repeat("\u3000", 110) + ".exe",
}

var methods = map[string]ansi.Method{"wcwidth": ansi.WcWidth, "grapheme": ansi.GraphemeWidth}

// onScreen draws what the program printed into a screen that measures text
// with method, and returns the text that is left on it.
func onScreen(v string, width int, method ansi.Method) string {
	buf := uv.NewScreenBuffer(width, 30)
	buf.Method = method
	uv.NewStyledString(v).Draw(buf, buf.Bounds())
	return ansi.Strip(buf.Render())
}

// realFirst says whether want is on the screen and the real PID is shown
// before any fake "PID 4242" that a name carries.
func realFirst(screen, want string) bool {
	if !strings.Contains(screen, want) {
		return false
	}
	i := strings.Index(screen, "PID 10")
	f := strings.Index(screen, "PID 4242")
	return f < 0 || f > i
}

func TestConfirmLeadsWithTheRealPIDOnEveryScreen(t *testing.T) {
	for label, name := range wideNames {
		for mname, method := range methods {
			for _, width := range []int{50, 80, 120} {
				m, _ := hostileFixture(t, name, width)
				m, _ = send(t, m, press("enter"))
				s := onScreen(m.View().Content, width, method)
				for _, want := range []string{"Stop PID 10 on port 3000: ", "PID 10  "} {
					if !realFirst(s, want) {
						t.Errorf("%s, %s, width %d: %q not first on screen:\n%s", label, mname, width, want, s)
					}
				}
				m2, _ := hostileFixture(t, name, width)
				m2, _ = send(t, m2, press("t"))
				s = onScreen(m2.View().Content, width, method)
				for _, want := range []string{"Stop PID 10 and 1 child process(es): ", "PID 20 (child)  ", "PID 10  "} {
					if !realFirst(s, want) {
						t.Errorf("%s, %s, width %d, tree: %q not first on screen:\n%s", label, mname, width, want, s)
					}
				}
				m, _ = send(t, m, press("y"))
				s = onScreen(m.View().Content, width, method)
				// The table above the status lists the name too, so only the status line counts.
				line := ""
				for _, l := range strings.Split(s, "\n") {
					if strings.Contains(l, "Stopping") {
						line = l
					}
				}
				if !realFirst(line, "Stopping PID 10: ") {
					t.Errorf("%s, %s, width %d: status not first on screen:\n%s", label, mname, width, s)
				}
			}
		}
	}
}

// underHeading returns what the screen shows from the column where heading
// starts, on the selected row, when cells are counted by method.
func underHeading(screen, heading string, method ansi.Method) (string, bool) {
	var hdr, row string
	for _, l := range strings.Split(screen, "\n") {
		if hdr == "" && strings.Contains(l, heading) && strings.Contains(l, "PORT") {
			hdr = l
		}
		if strings.HasPrefix(l, ">3000") {
			row = l
		}
	}
	i := strings.Index(hdr, heading)
	if hdr == "" || row == "" || i < 0 {
		return "", false
	}
	cells := func(s string) int {
		if method == ansi.WcWidth {
			return ansi.StringWidthWc(s)
		}
		return ansi.StringWidth(s)
	}
	want, acc := cells(hdr[:i]), 0
	for j := 0; j < len(row); {
		c, _ := ansi.FirstGraphemeCluster(row[j:], method)
		if acc >= want {
			return row[j:], true
		}
		acc += cells(c)
		j += len(c)
	}
	return "", true
}

// The PID column sits before the PROCESS column, so a name the screen draws
// narrower or wider than the tool counted, and a folder made to look like a
// column, can neither move the real PID nor put another number under its heading.
func TestPIDColumnHoldsTheRealPIDOnEveryScreen(t *testing.T) {
	names := map[string]string{"vs16": strings.Repeat("\u26a0\ufe0f", 10) + ".exe", "plain": "node.exe"}
	for k, v := range wideNames {
		names[k] = v
	}
	folder := "\u2800\u2800\u28004242\u2800\u2800\u2800\u2800C:\\dev\\shop"
	for label, name := range names {
		for mname, method := range methods {
			for _, width := range []int{80, 120} {
				m, _ := hostileFixtureIn(t, name, folder, width)
				s := onScreen(m.View().Content, width, method)
				under, ok := underHeading(s, "PID", method)
				if !ok || !strings.HasPrefix(under, "10 ") {
					t.Errorf("%s, %s, width %d: %q is under PID, want 10:\n%s", label, mname, width, under, s)
				}
			}
		}
	}
}
