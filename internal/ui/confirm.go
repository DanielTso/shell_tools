package ui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
)

// ConfirmResult is the outcome of a key press in a confirmation.
type ConfirmResult int

const (
	Pending ConfirmResult = iota
	Yes
	No
)

// Confirm is a yes/no question that names its target. It defaults to No:
// only "y" confirms, and Enter never does.
type Confirm struct {
	Title string
	Lines []string
	// Compose, when set, builds the title and lines for the width the question
	// is drawn at, and Title and Lines are not used. A tool uses it to cut text
	// that came from other programs to a share of the width, so that the PID and
	// the other words it wrote itself stay on the screen.
	Compose func(width int) (title string, lines []string)
}

// Key turns a key press into a result. Only y or Y is Yes, with or without
// Caps Lock or Num Lock, and not with Ctrl or Alt. Enter, n, Esc, q and
// Ctrl+C are No. Anything else leaves the question open.
func (c Confirm) Key(k tea.KeyPressMsg) ConfirmResult {
	k = Normalize(k) // Caps Lock and Num Lock must not change the answer
	if t := k.Key().Text; k.Key().Mod&^tea.ModShift == 0 && (t == "y" || t == "Y") {
		return Yes
	}
	switch k.String() {
	case "enter", "n", "N", "esc", "q", "ctrl+c":
		return No
	}
	return Pending
}

// View draws the question. Lines are cleaned and cut to width.
func (c Confirm) View(width int, th Theme) string {
	width = max(width, 1)
	title, lines := c.Title, c.Lines
	if c.Compose != nil {
		title, lines = c.Compose(width)
	}
	out := []string{th.Danger.Render(cut(Clean(title), width)), ""}
	for _, l := range lines {
		out = append(out, cut(Clean(l), width))
	}
	out = append(out, "", th.Warn.Render(cut("y = yes     Enter, n or Esc = no (default)", width)))
	return strings.Join(out, "\n")
}

// Normalize removes the Caps Lock and Num Lock modifiers from a key press. With
// Caps Lock on, a letter arrives as its capital with the lock as a modifier,
// which would stop it matching its shortcut. A capital typed with Shift is kept.
func Normalize(k tea.KeyPressMsg) tea.KeyPressMsg {
	key := k.Key()
	if key.Mod&(tea.ModCapsLock|tea.ModNumLock) == 0 {
		return k
	}
	caps := key.Mod&tea.ModCapsLock != 0
	key.Mod &^= tea.ModCapsLock | tea.ModNumLock
	if caps && key.Mod&tea.ModShift == 0 {
		key.Text = strings.ToLower(key.Text)
		key.ShiftedCode = 0
	}
	return tea.KeyPressMsg(key)
}
