//go:build e2e

package e2e

import (
	"path/filepath"
	"strconv"
	"testing"
)

func lockhoundLab(t *testing.T) (s *session, shop, neighbour *server) {
	t.Helper()
	lab := newLab(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	noOneDrive(t, root)
	shopDir := project(t, root, "dummy shop é")
	nbDir := project(t, root, "neighbour")
	shop = startServer(t, shopDir, filepath.Join(shopDir, "server.log"))
	neighbour = startServer(t, nbDir, filepath.Join(nbDir, "server.log"))
	s = startTool(t, 120, 30, tool(t, "lockhound"), []string{shopDir}, "", lab.env())
	return s, shop, neighbour
}

// lockhoundOpenAndCancel shows the holder, opens the stop question with x and
// cancels it with Esc. It never types y.
func lockhoundOpenAndCancel(t *testing.T, s *session, shop, nb *server) {
	t.Helper()
	pid := strconv.Itoa(shop.pid)
	s.waitFor("the dummy server as a holder", exeName(), pid)
	s.press("x")
	s.waitFor("the stop question", "Stop "+exeName()+" (PID "+pid+")?", "hard stop", "y = yes")
	s.press(keyEsc)
	s.waitGone("the question to close", "y = yes")
	s.settle()
	if !shop.running() {
		s.fail("Esc on the question stopped the holder")
	}
	if !nb.running() {
		s.fail("the neighbour was stopped")
	}
}

// TestLockhoundStopQuestionCancels only looks: x opens the question, Esc
// cancels, q leaves. It never types y.
func TestLockhoundStopQuestionCancels(t *testing.T) {
	s, shop, nb := lockhoundLab(t)
	s.neverPress("y", "Y")
	lockhoundOpenAndCancel(t, s, shop, nb)
	s.press("q")
	if code := s.waitExit(); code != 0 {
		s.fail("q exited with %d, want 0", code)
	}
	s.leftClean()
	if !shop.running() || !nb.running() {
		t.Fatal("a server ended")
	}
}

// TestLockhoundStopsOnlyTheConfirmedHolder: x then Esc stops nothing; x then y
// stops only that holder. It stops a program, so it runs only on a
// GitHub-hosted machine.
func TestLockhoundStopsOnlyTheConfirmedHolder(t *testing.T) {
	requireHostedRunner(t)
	s, shop, nb := lockhoundLab(t)
	lockhoundOpenAndCancel(t, s, shop, nb)

	pid := strconv.Itoa(shop.pid)
	s.press("x")
	s.waitFor("the stop question again", "Stop "+exeName()+" (PID "+pid+")?", "y = yes")
	s.press("y")
	shop.waitEnded(t)
	if !nb.running() || !nb.answers() {
		s.fail("the neighbour did not survive")
	}
	s.press("q")
	if code := s.waitExit(); code != 0 {
		s.fail("q exited with %d, want 0", code)
	}
	s.leftClean()
	if !nb.running() || !nb.answers() {
		t.Fatal("the neighbour did not survive")
	}
}
