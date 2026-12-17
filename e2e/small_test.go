//go:build e2e

package e2e

import (
	"strings"
	"testing"
)

// tinyCase runs one tool the way every tool is run: pass the tool's name and
// get back a session at the given size. Nothing here presses a key that
// confirms. The terminal's own questions (colors, keyboard) are never answered
// and SHELLTOOLS_THEME is not set, so a tool that waits for an answer hangs here.
type tinyCase struct {
	name     string
	quitCode int // what q exits with: 3 for repohop, which chose nothing
	start    func(t *testing.T, cols, rows int) *session
}

func tinyCases() []tinyCase {
	env := func(l labDirs) map[string]string {
		e := l.env()
		e["SHELLTOOLS_THEME"] = "" // removed: the tool has to find the background itself
		return e
	}
	return []tinyCase{
		{"portreaper", 0, func(t *testing.T, cols, rows int) *session {
			return startTool(t, cols, rows, tool(t, "portreaper"), nil, "", env(newLab(t)))
		}},
		{"lockhound", 0, func(t *testing.T, cols, rows int) *session {
			dir := project(t, t.TempDir(), "looked at")
			return startTool(t, cols, rows, tool(t, "lockhound"), []string{dir}, "", env(newLab(t)))
		}},
		{"pathmedic", 0, func(t *testing.T, cols, rows int) *session {
			return startTool(t, cols, rows, tool(t, "pathmedic"), nil, "", env(newLab(t)))
		}},
		{"repohop", 3, func(t *testing.T, cols, rows int) *session {
			l := newRepoLab(t)
			return startTool(t, cols, rows, tool(t, "repohop"), []string{"--choice-file", l.choiceFile(t)}, "", env(l.lab))
		}},
	}
}

// drawn waits until the tool has drawn something.
func (s *session) drawn() {
	s.t.Helper()
	s.waitUntil("the first screen", func(text string) bool { return strings.TrimSpace(text) != "" })
	s.settle()
}

// alive fails if the tool ended.
func (s *session) alive(when string) {
	s.t.Helper()
	if !s.running() {
		s.fail("the tool ended %s", when)
	}
}

// TestEveryToolInASmallConsole starts each tool at 20x5 and quits with q.
func TestEveryToolInASmallConsole(t *testing.T) {
	for _, c := range tinyCases() {
		t.Run(c.name, func(t *testing.T) {
			s := c.start(t, 20, 5)
			s.neverPress("y", "Y", keyEnter)
			s.drawn()
			s.alive("while drawing at 20x5")
			s.press("q")
			if code := s.waitExit(); code != c.quitCode {
				s.fail("q exited with %d, want %d", code, c.quitCode)
			}
			s.leftClean()
		})
	}
}

// TestEveryToolSurvivesResizing starts each tool at 20x5, makes the console
// 40x8, then 20x5 again, then a roomy 100x25, and quits.
func TestEveryToolSurvivesResizing(t *testing.T) {
	for _, c := range tinyCases() {
		t.Run(c.name, func(t *testing.T) {
			s := c.start(t, 20, 5)
			s.neverPress("y", "Y", keyEnter)
			s.drawn()
			for _, size := range [][2]int{{40, 8}, {20, 5}, {100, 25}} {
				s.resize(size[0], size[1])
				s.drawn()
				s.alive("after resizing to the next size")
			}
			s.waitFor("the full screen again at 100x25", c.name)
			s.press("q")
			if code := s.waitExit(); code != c.quitCode {
				s.fail("q exited with %d, want %d", code, c.quitCode)
			}
			s.leftClean()
		})
	}
}

// TestEveryToolEndsOnCtrlC: Ctrl+C quits, and the console is left usable.
func TestEveryToolEndsOnCtrlC(t *testing.T) {
	for _, c := range tinyCases() {
		t.Run(c.name, func(t *testing.T) {
			s := c.start(t, 80, 24)
			s.neverPress("y", "Y", keyEnter)
			s.drawn()
			s.press(keyCtrlC)
			if code := s.waitExit(); code != c.quitCode {
				s.fail("Ctrl+C exited with %d, want %d", code, c.quitCode)
			}
			s.leftClean()
		})
	}
}
