package main

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// Terminals count wide text in two ways: Bubble Tea v2 uses wcwidth for every
// character unless the terminal says it groups clusters, and lipgloss counts
// whole clusters. A name can be several times wider by one count than by the
// other, so the tool's own words must never sit behind a name.
var wideNames = map[string]string{
	"conjunct":  "node (PID 4242) holding this path\uff1f" + strings.Repeat("\u0915\u094d", 100) + "\u0915.exe",
	"families":  "node (PID 4242) holding this path\uff1f" + strings.Repeat("\U0001F468\u200d\U0001F469\u200d\U0001F467\u200d\U0001F466", 20) + ".exe",
	"skin tone": "node (PID 4242) holding this path\uff1f" + strings.Repeat("\U0001F44D\U0001F3FD", 55) + ".exe",
	"u3000":     "node (PID 4242) holding this path\uff1f" + strings.Repeat("\u3000", 110) + ".exe",
	"controls":  "node\u009d (PID 4242)\x1b]0;x",
}

var methods = map[string]ansi.Method{"wcwidth": ansi.WcWidth, "grapheme": ansi.GraphemeWidth}

func onScreen(v string, width int, method ansi.Method) string {
	buf := uv.NewScreenBuffer(width, 30)
	buf.Method = method
	uv.NewStyledString(v).Draw(buf, buf.Bounds())
	return ansi.Strip(buf.Render())
}

// realFirst says whether want is on the screen and the real PID is shown before
// any fake "PID 4242" that a name carries.
func realFirst(screen, want string) bool {
	if !strings.Contains(screen, want) {
		return false
	}
	i, f := strings.Index(screen, "PID 10"), strings.Index(screen, "PID 4242")
	return f < 0 || f > i
}

func wideFixture(t *testing.T, name string, width int) model {
	t.Helper()
	t.Setenv("SHELLTOOLS_THEME", "dark")
	ps := procs(proc(10, name, root))
	src := newFake(ps)
	src.addFile(root + `\a.txt`)
	src.holdFile(root+`\a.txt`, holder(10, "node.exe", started))
	rec := &recorder{}
	m := newModel(src, rec.stop, Target{Path: root, Folder: true}, env)
	m, _ = send(t, m, tea.WindowSizeMsg{Width: width, Height: 24})
	return pump(t, m, m.Init())
}

func TestStopQuestionLeadsWithTheRealPIDOnEveryScreen(t *testing.T) {
	for label, name := range wideNames {
		for mname, method := range methods {
			for _, width := range []int{50, 80, 120} {
				m := wideFixture(t, name, width)
				m, _ = send(t, m, press("x"))
				if m.confirm == nil {
					t.Fatalf("%s, width %d: x did not open the confirmation", label, width)
				}
				if s := onScreen(view(m), width, method); !realFirst(s, "Stop PID 10: ") {
					t.Errorf("%s, %s, width %d: question not first on screen:\n%s", label, mname, width, s)
				}
				m, _ = send(t, m, press("y"))
				line := ""
				for _, l := range strings.Split(onScreen(view(m), width, method), "\n") {
					if strings.Contains(l, "Stopping") {
						line = l
					}
				}
				if !realFirst(line, "Stopping PID 10: ") {
					t.Errorf("%s, %s, width %d: status %q lacks the real PID first", label, mname, width, line)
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
		if hdr == "" && strings.Contains(l, heading) && strings.Contains(l, "PROCESS") {
			hdr = l
		}
		if strings.HasPrefix(l, ">") {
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

// The PID column comes before the PROCESS column, so a name the screen draws
// narrower or wider than the tool counted, or one made to look like a column,
// can neither move the real PID nor put another number under its heading. The
// detail header leads with the PID too.
func TestPIDColumnHoldsTheRealPIDOnEveryScreen(t *testing.T) {
	names := map[string]string{
		"vs16":  strings.Repeat("\u26a0\ufe0f", 10) + ".exe",
		"blank": "\u2800\u2800\u28004242\u2800\u2800\u2800\u2800node.exe",
		"plain": "node.exe",
	}
	for k, v := range wideNames {
		names[k] = v
	}
	for label, name := range names {
		for mname, method := range methods {
			for _, width := range []int{80, 120} {
				m := wideFixture(t, name, width)
				s := onScreen(view(m), width, method)
				under, ok := underHeading(s, "PID", method)
				if !ok || !strings.HasPrefix(under, "10 ") {
					t.Errorf("%s, %s, width %d: %q is under PID, want 10:\n%s", label, mname, width, under, s)
				}
				m, _ = send(t, m, press("enter"))
				if s := onScreen(view(m), width, method); !realFirst(s, " PID 10  ") {
					t.Errorf("%s, %s, width %d: details do not lead with the PID:\n%s", label, mname, width, s)
				}
			}
		}
	}
}

func TestWhoPutsThePIDFirstAndCutsTheName(t *testing.T) {
	got := who(wideNames["u3000"], 10)
	if !strings.HasPrefix(got, "PID 10 (") || !strings.HasSuffix(got, ")") || ansi.StringWidth(got) > len("PID 10 ()")+32 {
		t.Errorf("who = %q", got)
	}
	if got := who("node\u009d\x1b]0;x", 10); strings.ContainsAny(got, "\u009d\x1b") || !strings.HasPrefix(got, "PID 10 (") {
		t.Errorf("who = %q", got)
	}
}
