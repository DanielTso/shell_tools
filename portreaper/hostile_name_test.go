package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/DanielTso/shell_tools/internal/winproc"
)

// A program name can hold U+009D, which a terminal that reads 8-bit controls
// takes as the start of a string to hide. It must not hide the PID and port
// that portreaper wrote itself.
const hostileName = "node (PID 4242) holding port 3000\u009d.exe\x1b]0;title"

// A name can also be long enough to push the PID and port off the screen, and
// it can look like a confirmation text itself.
var longName = "node (PID 4242) holding port 3000？" + strings.Repeat("\u3000", 110) + ".exe"

func hostileFixture(t *testing.T, name string, width int) (model, *recorder) {
	t.Helper()
	return hostileFixtureIn(t, name, `C:\dev\bakery\`+"\u009d"+"x", width)
}

func hostileFixtureIn(t *testing.T, name, folder string, width int) (model, *recorder) {
	t.Helper()
	m, src, rec := tuiFixture(t, 0)
	ps := src.ps.(fakeProcs)
	in := ps.info[10]
	in.Name = name
	in.Folder = folder
	ps.info[10] = in
	ps.children = map[uint32][]winproc.Info{10: {proc(20, name, `C:\dev\c`)}}
	src.ps = ps
	m, _ = send(t, m, tea.WindowSizeMsg{Width: width, Height: 24})
	m = feed(t, m, m.loadCmd())
	for r, k := range m.rows {
		if k.PID == 10 {
			m.sel = r
		}
	}
	return m, rec
}

func TestConfirmShowsRealPIDAndPortForHostileNames(t *testing.T) {
	for name, text := range map[string]string{"control characters": hostileName, "long": longName} {
		for _, width := range []int{220, 160, 100, 70, 60, 50} {
			m, _ := hostileFixture(t, text, width)
			m, _ = send(t, m, press("enter"))
			if m.confirm == nil {
				t.Fatal("no confirmation")
			}
			v := m.View().Content
			for _, want := range []string{"Stop PID 10 on port 3000: ", "PID 10  "} {
				if !strings.Contains(v, want) {
					t.Errorf("%s, width %d: %q missing:\n%s", name, width, want, v)
				}
			}
		}
	}
}

func TestTreeConfirmShowsRealPIDsForHostileNames(t *testing.T) {
	for name, text := range map[string]string{"control characters": hostileName, "long": longName} {
		for _, width := range []int{220, 100, 60, 50} {
			m, _ := hostileFixture(t, text, width)
			m, _ = send(t, m, press("t"))
			if m.confirm == nil {
				t.Fatal("no confirmation")
			}
			v := m.View().Content
			for _, want := range []string{"Stop PID 10 and 1 child", "PID 20 (child)  ", "PID 10  "} {
				if !strings.Contains(v, want) {
					t.Errorf("%s, width %d: %q missing:\n%s", name, width, want, v)
				}
			}
		}
	}
}

func TestStopStatusShowsRealPIDForHostileNames(t *testing.T) {
	for name, text := range map[string]string{"control characters": hostileName, "long": longName} {
		for _, width := range []int{220, 100, 60, 50} {
			m, _ := hostileFixture(t, text, width)
			m, _ = send(t, m, press("enter"))
			m, _ = send(t, m, press("y"))
			if v := m.View().Content; !strings.Contains(v, "Stopping PID 10: ") {
				t.Errorf("%s, width %d: status does not show the real PID:\n%s", name, width, v)
			}
		}
	}
}

func TestSystemRefusalKeepsPIDAfterAHostileName(t *testing.T) {
	_, err := Targets(fakeProcs{}, Row{Port: 135, PID: 30, Process: hostileName, System: true,
		Services: []string{"Dns\u009dcache"}}, false)
	if err == nil || !strings.HasPrefix(strings.TrimPrefix(err.Error(), "port 135 is held by "), "PID 30 (") || strings.ContainsRune(err.Error(), '\u009d') {
		t.Errorf("error %v", err)
	}
}

// Refusals from winproc carry the program's name inside their text. It is
// cleaned, and the error still matches the error it wraps.
func TestRefusalFromWinprocIsCleanedAndStillMatches(t *testing.T) {
	in := proc(10, "node\u009d(PID 1)\x1b]0;x", `C:\dev`)
	ps := fakeProcs{info: map[uint32]winproc.Info{10: in}, refuse: map[uint32]error{
		10: fmtErr(winproc.ErrProtected, "node\u009d\x1b]0;x, PID 10"),
	}}
	_, err := Targets(ps, Row{Port: 3000, PID: 10, Process: "node"}, false)
	if err == nil || !errors.Is(err, winproc.ErrProtected) {
		t.Fatalf("error %v does not wrap ErrProtected", err)
	}
	if strings.ContainsAny(err.Error(), "\u009d\x1b") || !strings.Contains(err.Error(), "PID 10 (") {
		t.Errorf("error %q", err)
	}
}

func fmtErr(base error, who string) error { return fmt.Errorf("%w (%s)", base, who) }

// The parent of a new listener is named PID first, with its name cut, so that
// a long name cannot cut the PID off.
func TestTakenByParentLeadsWithThePID(t *testing.T) {
	child := proc(10, "node", `C:\dev`)
	child.ParentPID = 5
	ps := fakeProcs{info: map[uint32]winproc.Info{10: child, 5: proc(5, longName, `C:\dev`)}}
	_, parent := describeTaker(ps, Listener{3000, 10, "::"})
	if !strings.HasPrefix(parent, "PID 5 (") || strings.Contains(parent, "PID 4242") && strings.Index(parent, "PID 4242") < strings.Index(parent, "PID 5") {
		t.Errorf("parent %q", parent)
	}
	if n := len([]rune(parent)); n > 60 {
		t.Errorf("parent is %d characters: %q", n, parent)
	}
}

// A name long enough to wrap, with a fake entry inside it, must not look like
// another line of the list. Each entry starts with its own PID and the name is
// cut.
var fakeEntryName = "node.exe" + strings.Repeat("\u2800", 40) + "  PID 4242  C:\\fake\\folder"

func TestKillPromptListsPIDFirstAndCutsTheName(t *testing.T) {
	ps := treeProcs()
	ps.info[10] = proc(10, fakeEntryName, `C:\dev\a`)
	ps.children = map[uint32][]winproc.Info{10: {proc(12, fakeEntryName, `C:\dev\a`)}}
	src := &fakeSource{ls: []Listener{{3000, 10, "::"}}, ps: ps}
	a, out, _ := killApp(src, "n\n", true, &recorder{})
	run(a, []string{"kill", "3000", "--tree"})
	entries := 0
	for _, l := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(l, "  PID ") {
			entries++
		}
	}
	if entries != 2 || strings.Contains(out.String(), "PID 4242") {
		t.Errorf("prompt:\n%s", out)
	}
}

func TestKillListOfSeveralHoldersListsPIDFirstAndCutsTheName(t *testing.T) {
	ps := treeProcs()
	ps.info[10] = proc(10, fakeEntryName, `C:\dev\a`)
	ps.info[11] = proc(11, fakeEntryName, `C:\dev\a`)
	src := &fakeSource{ls: []Listener{{3000, 10, "::"}, {3000, 11, "0.0.0.0"}}, ps: ps}
	a, _, errb := killApp(src, "", true, &recorder{})
	run(a, []string{"kill", "3000"})
	entries := 0
	for _, l := range strings.Split(errb.String(), "\n") {
		if strings.HasPrefix(l, "  PID ") {
			entries++
		}
	}
	if entries != 2 || strings.Contains(errb.String(), "PID 4242") {
		t.Errorf("list:\n%s", errb)
	}
}
