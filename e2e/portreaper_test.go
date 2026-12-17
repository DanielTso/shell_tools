//go:build e2e

package e2e

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// exeName is how the tools name the dummy servers: they are the test binary, without .exe.
func exeName() string { return strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") }

// portreaperLab starts two dummy dev servers, each in its own project folder,
// and portreaper on the port of the first. It stops at nothing: the caller
// types the keys.
func portreaperLab(t *testing.T) (s *session, shop, neighbour *server) {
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
	s = startTool(t, 120, 30, tool(t, "portreaper"), []string{strconv.Itoa(shop.port)}, "", lab.env())
	return s, shop, neighbour
}

// openAndCancel shows the row, opens the confirmation with Enter and cancels
// it with Enter, and checks that nothing was stopped. It never types y.
func openAndCancel(t *testing.T, s *session, shop, neighbour *server) {
	t.Helper()
	port := strconv.Itoa(shop.port)
	s.waitFor("the row of the dummy server", port, exeName(), strconv.Itoa(shop.pid))
	s.press(keyEnter)
	s.waitFor("the stop confirmation", "Stop "+exeName()+" (PID "+strconv.Itoa(shop.pid)+") holding port "+port+"?", "hard stop", "y = yes")
	s.press(keyEnter) // Enter must cancel
	s.waitGone("the confirmation to close", "y = yes")
	s.settle()
	if !shop.running() || !shop.answers() {
		s.fail("Enter on the confirmation stopped the server")
	}
	if !neighbour.running() {
		s.fail("the neighbour server was stopped")
	}
}

// TestPortreaperConfirmationCancels only looks: it opens the confirmation,
// cancels it, and quits. It never types y, so it cannot stop anything and
// runs everywhere.
func TestPortreaperConfirmationCancels(t *testing.T) {
	s, shop, nb := portreaperLab(t)
	s.neverPress("y", "Y", "t")
	openAndCancel(t, s, shop, nb)
	s.press("q")
	if code := s.waitExit(); code != 0 {
		s.fail("q exited with %d, want 0", code)
	}
	s.leftClean()
	if !shop.running() || !nb.running() {
		t.Fatal("a server ended")
	}
}

// TestPortreaperStopsOnlyWhatWasConfirmed is the whole story: Enter opens the
// confirmation, Enter cancels, then Enter and y stop exactly that server. It
// stops a program, so it runs only on a GitHub-hosted machine.
func TestPortreaperStopsOnlyWhatWasConfirmed(t *testing.T) {
	requireHostedRunner(t)
	s, shop, nb := portreaperLab(t)
	openAndCancel(t, s, shop, nb)

	port := strconv.Itoa(shop.port)
	s.press(keyEnter)
	s.waitFor("the stop confirmation again", "Stop "+exeName()+" (PID "+strconv.Itoa(shop.pid)+") holding port "+port+"?", "y = yes")
	s.press("y")
	shop.waitEnded(t)
	if !nb.running() || !nb.answers() {
		s.fail("the neighbour server did not survive")
	}
	if shop.answers() {
		s.fail("something still answers on port %s", port)
	}
	s.press("q")
	if code := s.waitExit(); code != 0 {
		s.fail("q exited with %d, want 0", code)
	}
	s.leftClean()
	if !nb.running() || !nb.answers() {
		t.Fatal("the neighbour server did not survive")
	}
}
