package ui

import (
	"fmt"
	"strings"
	"testing"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

func TestClean(t *testing.T) {
	cases := map[string]string{
		"a\x1b[31mb\x07\nc":                  "abc",
		"日本 é":                               "日本 é",
		"x\x1b]0;evil title\x07y":            "xy",
		"x\x1b]0;evil title\x1b\\y":          "xy",
		"x\x1b[2J\x1b[Hy":                    "xy",
		"x\u009b31my":                        "xy",
		"x\u202eerif\u202cy":                 "xerify",
		"a\u061cb":                           "ab", // Arabic letter mark
		"tab\there\r\n":                      "tabhere",
		"trailing\x1b":                       "trailing",
		"\x1b(Bq":                            "q",
		"ok \U0001F468\u200d\U0001F469 fine": "ok \U0001F468\u200d\U0001F469 fine",
	}
	for in, want := range cases {
		if got := Clean(in); got != want {
			t.Errorf("Clean(%q)=%q want %q", in, got, want)
		}
	}
}

func cols() []Column {
	return []Column{
		{Title: "PORT", Min: 5},
		{Title: "PROCESS", Min: 7},
		{Title: "PID", Min: 5, DropBelow: 60},
		{Title: "FOLDER", Min: 8, Flex: true, DropBelow: 40},
		{Title: "COMMAND", Min: 10, Flex: true, DropBelow: 90},
	}
}

func TestTableFitsWidth(t *testing.T) {
	th := NewTheme(true)
	rows := [][]string{
		{"3000", "node", "21840", `C:\dev\日本語のフォルダ\とても長い名前`, "next dev --turbo \x1b[31m日本語日本語日本語日本語日本語日本語"},
		{"5173", "node", "9312", `C:\dev\shell_tools`, "vite"},
		{"42050", "OneDrive", "18048", "-", "OneDrive.Sync.Service.exe"},
		{"1", "short"},
	}
	for _, w := range []int{20, 40, 60, 120} {
		for sel := -1; sel < len(rows); sel++ {
			out := Table(w, 10, cols(), rows, sel, th)
			for i, line := range strings.Split(out, "\n") {
				if lw := lipgloss.Width(line); lw > w {
					t.Errorf("width %d sel %d line %d is %d wide: %q", w, sel, i, lw, line)
				}
				if strings.ContainsRune(line, '\x07') {
					t.Errorf("control char in output")
				}
			}
		}
	}
}

func TestTableDropsColumns(t *testing.T) {
	th := NewTheme(true)
	rows := [][]string{{"1", "p", "99999", "folder", "cmd"}}
	wide := Table(120, 5, cols(), rows, 0, th)
	if !strings.Contains(wide, "COMMAND") || !strings.Contains(wide, "PID") {
		t.Errorf("wide lost columns:\n%s", wide)
	}
	narrow := Table(50, 5, cols(), rows, 0, th)
	if strings.Contains(narrow, "COMMAND") || strings.Contains(narrow, "PID") || !strings.Contains(narrow, "FOLDER") {
		t.Errorf("narrow kept command:\n%s", narrow)
	}
	tiny := Table(30, 5, cols(), rows, 0, th)
	if strings.Contains(tiny, "PID") || strings.Contains(tiny, "FOLDER") {
		t.Errorf("tiny kept columns:\n%s", tiny)
	}
}

func TestTableSelectedMarkerAndScroll(t *testing.T) {
	th := NewTheme(false)
	var rows [][]string
	for i := 0; i < 100; i++ {
		rows = append(rows, []string{fmt.Sprintf("%d", 1000+i), "p", "1", "f", "c"})
	}
	for _, sel := range []int{0, 50, 99} {
		out := Table(100, 10, cols(), rows, sel, th)
		lines := strings.Split(out, "\n")
		if len(lines) > 10 {
			t.Errorf("sel %d: %d lines, want <= 10", sel, len(lines))
		}
		want := fmt.Sprintf("%d", 1000+sel)
		found := false
		for _, l := range lines {
			if strings.HasPrefix(stripANSI(l), ">") && strings.Contains(l, want) {
				found = true
			}
		}
		if !found {
			t.Errorf("sel %d not shown with marker:\n%s", sel, out)
		}
	}
}

func TestTableNoColorStillMarksSelection(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	th := NewTheme(true)
	out := Table(80, 5, cols(), [][]string{{"1", "a", "1", "f", "c"}, {"2", "b", "2", "f", "c"}}, 1, th)
	lines := strings.Split(out, "\n")
	if !strings.HasPrefix(stripANSI(lines[2]), ">") || strings.HasPrefix(stripANSI(lines[1]), ">") {
		t.Errorf("marker wrong:\n%s", out)
	}
}

func stripANSI(s string) string { return Clean(s) }

func press(text string, code rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: code, Text: text}
}

func TestConfirmKey(t *testing.T) {
	c := Confirm{Title: "Stop?"}
	cases := []struct {
		name string
		k    tea.KeyPressMsg
		want ConfirmResult
	}{
		{"y", press("y", 'y'), Yes},
		{"Y", tea.KeyPressMsg{Code: 'y', ShiftedCode: 'Y', Text: "Y", Mod: tea.ModShift}, Yes},
		{"enter", tea.KeyPressMsg{Code: tea.KeyEnter}, No},
		{"n", press("n", 'n'), No},
		{"esc", tea.KeyPressMsg{Code: tea.KeyEscape}, No},
		{"q", press("q", 'q'), No},
		{"x", press("x", 'x'), Pending},
		{"space", tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}, Pending},
		{"ctrl+y", tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl}, Pending},
	}
	for _, tc := range cases {
		if got := c.Key(tc.k); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

func TestConfirmViewFitsAndCleans(t *testing.T) {
	c := Confirm{Title: "Stop node?", Lines: []string{"PID 1 \x1b[2Jfolder " + strings.Repeat("日本", 40)}}
	for _, w := range []int{20, 50, 100} {
		out := c.View(w, NewTheme(true))
		for _, l := range strings.Split(out, "\n") {
			if lipgloss.Width(l) > w {
				t.Errorf("width %d: line %d wide", w, lipgloss.Width(l))
			}
		}
		if strings.Contains(out, "\x1b[2J") {
			t.Errorf("escape code survived")
		}
	}
	if out := c.View(100, NewTheme(true)); !strings.Contains(out, "y") || !strings.Contains(out, "Esc") {
		t.Errorf("no key hint: %s", out)
	}
}

func TestThemeOverride(t *testing.T) {
	cases := []struct {
		in       string
		dark, ok bool
	}{
		{"dark", true, true}, {"LIGHT", false, true}, {" Dark ", true, true}, {"", false, false}, {"blue", false, false},
	}
	for _, c := range cases {
		d, ok := ThemeOverride(c.in)
		if d != c.dark || ok != c.ok {
			t.Errorf("%q: got %v,%v", c.in, d, ok)
		}
	}
}

func TestDefaultKeys(t *testing.T) {
	k := DefaultKeys()
	check := func(name string, b key.Binding, m tea.KeyPressMsg) {
		if !key.Matches(m, b) {
			t.Errorf("%s does not match %q", name, m.String())
		}
	}
	check("up", k.Up, tea.KeyPressMsg{Code: tea.KeyUp})
	check("k", k.Up, press("k", 'k'))
	check("down", k.Down, tea.KeyPressMsg{Code: tea.KeyDown})
	check("j", k.Down, press("j", 'j'))
	check("filter", k.Filter, press("/", '/'))
	check("toggle", k.Toggle, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	check("enter", k.Enter, tea.KeyPressMsg{Code: tea.KeyEnter})
	check("refresh", k.Refresh, press("r", 'r'))
	check("help", k.Help, press("?", '?'))
	check("quit", k.Quit, press("q", 'q'))
	check("ctrl+c", k.Quit, tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
}

func TestConfirmIgnoresCapsLockAndNumLock(t *testing.T) {
	caps := tea.ModCapsLock
	num := tea.ModNumLock
	cases := []struct {
		name string
		k    tea.KeyPressMsg
		want ConfirmResult
	}{
		{"plain y", tea.KeyPressMsg{Code: 'y', Text: "y"}, Yes},
		{"caps y", tea.KeyPressMsg{Code: 'y', ShiftedCode: 'Y', Text: "Y", Mod: caps}, Yes},
		{"num y", tea.KeyPressMsg{Code: 'y', Text: "y", Mod: num}, Yes},
		{"caps and num y", tea.KeyPressMsg{Code: 'y', ShiftedCode: 'Y', Text: "Y", Mod: caps | num}, Yes},
		{"shift y", tea.KeyPressMsg{Code: 'y', ShiftedCode: 'Y', Text: "Y", Mod: tea.ModShift}, Yes},
		{"caps n", tea.KeyPressMsg{Code: 'n', ShiftedCode: 'N', Text: "N", Mod: caps}, No},
		{"caps q", tea.KeyPressMsg{Code: 'q', ShiftedCode: 'Q', Text: "Q", Mod: caps}, No},
		{"enter", tea.KeyPressMsg{Code: tea.KeyEnter}, No},
		{"num enter", tea.KeyPressMsg{Code: tea.KeyEnter, Mod: num}, No},
		{"caps enter", tea.KeyPressMsg{Code: tea.KeyEnter, Mod: caps}, No},
		{"caps esc", tea.KeyPressMsg{Code: tea.KeyEscape, Mod: caps}, No},
		{"ctrl y", tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl}, Pending},
		{"ctrl y with caps", tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl | caps}, Pending},
		{"ctrl y with text", tea.KeyPressMsg{Code: 'y', Text: "y", Mod: tea.ModCtrl}, Pending},
		{"alt y", tea.KeyPressMsg{Code: 'y', Text: "y", Mod: tea.ModAlt}, Pending},
		{"alt y with caps", tea.KeyPressMsg{Code: 'y', ShiftedCode: 'Y', Text: "Y", Mod: tea.ModAlt | caps}, Pending},
		{"ctrl c with num", tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl | num}, No},
		{"other letter", tea.KeyPressMsg{Code: 'x', Text: "x", Mod: caps}, Pending},
	}
	for _, c := range cases {
		if got := (Confirm{}).Key(c.k); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestNormalizeDropsLockModifiers(t *testing.T) {
	cases := []struct {
		in   tea.KeyPressMsg
		want string
	}{
		{tea.KeyPressMsg{Code: 'q', ShiftedCode: 'Q', Text: "Q", Mod: tea.ModCapsLock}, "q"},
		{tea.KeyPressMsg{Code: tea.KeyUp, Mod: tea.ModNumLock}, "up"},
		{tea.KeyPressMsg{Code: 'j', Text: "j", Mod: tea.ModNumLock | tea.ModCapsLock}, "j"},
		{tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl | tea.ModCapsLock}, "ctrl+c"},
		{tea.KeyPressMsg{Code: 'q', Text: "Q", Mod: tea.ModShift | tea.ModCapsLock}, "Q"}, // a real shift stays
		{tea.KeyPressMsg{Code: '/', Text: "/", Mod: tea.ModCapsLock}, "/"},
	}
	for _, c := range cases {
		got := Normalize(c.in)
		if got.String() != c.want || got.Key().Mod&(tea.ModCapsLock|tea.ModNumLock) != 0 {
			t.Errorf("Normalize(%+v) = %q (mod %v), want %q", c.in.Key(), got.String(), got.Key().Mod, c.want)
		}
	}
}

// A C1 string introducer with no terminator after it must drop only itself:
// the text after it can be text the program wrote, such as a PID.
func TestCleanUnterminatedC1IntroducerKeepsTheRest(t *testing.T) {
	for _, intro := range []string{"\u009d", "\u0090", "\u0098", "\u009e", "\u009f"} {
		in := "node (PID 4242) holding port 3000" + intro + ".exe (PID 77)"
		want := "node (PID 4242) holding port 3000.exe (PID 77)"
		if got := Clean(in); got != want {
			t.Errorf("Clean(%q) = %q, want %q", in, got, want)
		}
	}
	// A terminated string is still removed whole.
	if got, want := Clean("x\u009dtitle\u009cy"), "xy"; got != want {
		t.Errorf("terminated: %q, want %q", got, want)
	}
	if got, want := Clean("x\u009dtitle\x07y"), "xy"; got != want {
		t.Errorf("BEL terminated: %q, want %q", got, want)
	}
}

func TestFitCleansAndCutsToWidth(t *testing.T) {
	cases := []struct {
		in   string
		w    int
		want string
	}{
		{"node", 10, "node"},
		{"a\x1b[31mb\u009dc", 10, "abc"},
		{"abcdefghij", 5, "abcd…"},
		{"abc", 0, ""},
		{strings.Repeat("\u3000", 100), 9, "\u3000\u3000\u3000\u3000…"},
	}
	for _, c := range cases {
		if got := Fit(c.in, c.w); got != c.want {
			t.Errorf("Fit(%q, %d) = %q, want %q", c.in, c.w, got, c.want)
		}
	}
}

// Compose lets a tool build the question for the width it is drawn at, so that
// it can shorten text that came from other programs and keep its own words.
func TestConfirmComposeIsGivenTheWidth(t *testing.T) {
	var seen []int
	c := Confirm{Compose: func(width int) (string, []string) {
		seen = append(seen, width)
		return "Stop " + Fit(strings.Repeat("x", 200), width-15) + " (PID 7)?", []string{"line " + strings.Repeat("y", 200)}
	}}
	for _, w := range []int{80, 30} {
		out := c.View(w, NewTheme(true))
		if !strings.Contains(out, "(PID 7)?") {
			t.Errorf("width %d: %q", w, out)
		}
		for _, l := range strings.Split(out, "\n") {
			if lipgloss.Width(l) > w {
				t.Errorf("width %d: line %q is %d wide", w, l, lipgloss.Width(l))
			}
		}
	}
	if len(seen) != 2 || seen[0] != 80 || seen[1] != 30 {
		t.Errorf("Compose was given %v", seen)
	}
}
