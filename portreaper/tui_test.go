package main

import (
	"errors"
	"fmt"
	"image/color"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/DanielTso/shell_tools/internal/winproc"
)

func press(s string) tea.KeyPressMsg {
	if s == "enter" {
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	}
	if s == "esc" {
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	}
	if s == "down" {
		return tea.KeyPressMsg{Code: tea.KeyDown}
	}
	if s == "backspace" {
		return tea.KeyPressMsg{Code: tea.KeyBackspace}
	}
	r := []rune(s)[0]
	return tea.KeyPressMsg{Code: r, Text: s}
}

func send(t *testing.T, m model, msg tea.Msg) (model, tea.Cmd) {
	t.Helper()
	nm, cmd := m.Update(msg)
	return nm.(model), cmd
}

// feed runs a command and sends its message back, when the command is quick.
func feed(t *testing.T, m model, cmd tea.Cmd) model {
	t.Helper()
	if cmd == nil {
		t.Fatal("no command to run")
	}
	msg := cmd()
	m, _ = send(t, m, msg)
	return m
}

// tuiFixture: rows on ports 1000 (pid 11), 3000 (pid 10) and 5173 (pid 12).
func tuiFixture(t *testing.T, port uint16) (model, *fakeSource, *recorder) {
	t.Helper()
	t.Setenv("SHELLTOOLS_THEME", "dark")
	ps := fakeProcs{
		info: map[uint32]winproc.Info{
			10: proc(10, "node", `C:\dev\bakery`), 11: proc(11, "python", `C:\dev\api`),
			12: proc(12, "node", `C:\dev\shell_tools`),
		},
		refuse: map[uint32]error{},
	}
	src := &fakeSource{ls: []Listener{{3000, 10, "::"}, {5173, 12, "::"}}, ps: ps}
	rec := &recorder{}
	m := newModel(src, rec.stop, port)
	m, _ = send(t, m, tea.WindowSizeMsg{Width: 100, Height: 24})
	m = feed(t, m, m.loadCmd())
	return m, src, rec
}

func (m model) selected() (Row, bool) {
	if m.sel < 0 || m.sel >= len(m.rows) {
		return Row{}, false
	}
	return m.rows[m.sel], true
}

func TestTUIShowsRows(t *testing.T) {
	m, _, _ := tuiFixture(t, 0)
	v := m.View().Content
	for _, want := range []string{"portreaper", "3000", "bakery", "5173", "shell_tools", "2 listeners"} {
		if !strings.Contains(v, want) {
			t.Errorf("view lacks %q:\n%s", want, v)
		}
	}
	if !strings.Contains(v, ">3000") {
		t.Errorf("selected row not marked:\n%s", v)
	}
}

func TestTUIEnterOpensConfirmSecondEnterClosesNothingStopped(t *testing.T) {
	m, _, rec := tuiFixture(t, 0)
	m, _ = send(t, m, press("enter"))
	if m.confirm == nil {
		t.Fatal("Enter did not open the confirmation")
	}
	v := m.View().Content
	if !strings.Contains(v, "node") || !strings.Contains(v, "10") || !strings.Contains(v, `C:\dev\bakery`) || !strings.Contains(v, "hard stop") {
		t.Errorf("confirmation does not name the target:\n%s", v)
	}
	m, cmd := send(t, m, press("enter"))
	if m.confirm != nil || cmd != nil && m.stopping {
		t.Fatal("second Enter did not close it")
	}
	if len(rec.stopped) != 0 {
		t.Fatalf("stopped %v", rec.stopped)
	}
}

func TestTUIYStopsExactlyTheTargetShown(t *testing.T) {
	m, src, rec := tuiFixture(t, 0)
	m, _ = send(t, m, press("enter")) // targets pid 10 on port 3000
	// The list changes under the open confirmation: a row appears above.
	src.ls = []Listener{{1000, 11, "::"}, {3000, 10, "::"}, {5173, 12, "::"}}
	m = feed(t, m, m.loadCmd())
	if m.confirm == nil {
		t.Fatal("confirmation closed although its process is still there")
	}
	m, cmd := send(t, m, press("y"))
	if cmd == nil || !m.stopping {
		t.Fatal("y did not start stopping")
	}
	src2 := src
	rec.after = func(uint32) { src2.ls = []Listener{{1000, 11, "::"}, {5173, 12, "::"}} }
	m = feed(t, m, cmd)
	if fmt.Sprint(rec.stopped) != "[10]" {
		t.Fatalf("stopped %v, want [10]", rec.stopped)
	}
	if m.stopping || !strings.Contains(m.View().Content, "free") {
		t.Errorf("result not shown:\n%s", m.View().Content)
	}
}

func TestTUITreeOpensConfirmListingChildren(t *testing.T) {
	m, src, rec := tuiFixture(t, 0)
	ps := src.ps.(fakeProcs)
	ps.children = map[uint32][]winproc.Info{10: {proc(20, "esbuild", `C:\dev\bakery`)}}
	src.ps = ps
	m = feed(t, m, m.loadCmd())
	m, _ = send(t, m, press("t"))
	if m.confirm == nil || len(m.confirm.targets) != 2 {
		t.Fatalf("tree confirm: %+v", m.confirm)
	}
	if v := m.View().Content; !strings.Contains(v, "esbuild") {
		t.Errorf("child not listed:\n%s", v)
	}
	m, cmd := send(t, m, press("y"))
	rec.after = func(uint32) { src.ls = nil }
	m = feed(t, m, cmd)
	if fmt.Sprint(rec.stopped) != "[20 10]" {
		t.Errorf("stopped %v", rec.stopped)
	}
	_ = m
}

func TestTUIOtherKeysInConfirmDoNothing(t *testing.T) {
	m, _, rec := tuiFixture(t, 0)
	m, _ = send(t, m, press("enter"))
	for _, k := range []string{"x", "down", " ", "t"} {
		m, _ = send(t, m, press(k))
		if m.confirm == nil {
			t.Fatalf("%q closed the confirmation", k)
		}
	}
	m, _ = send(t, m, press("n"))
	if m.confirm != nil || len(rec.stopped) != 0 {
		t.Error("n did not cancel")
	}
}

func TestTUISelectionFollowsProcessWhenRowAddedAbove(t *testing.T) {
	m, src, _ := tuiFixture(t, 0)
	m, _ = send(t, m, press("down")) // port 5173, pid 12
	if r, _ := m.selected(); r.PID != 12 {
		t.Fatalf("selected %+v", r)
	}
	src.ls = []Listener{{80, 11, "::"}, {1000, 11, "::"}, {3000, 10, "::"}, {5173, 12, "::"}}
	m = feed(t, m, m.loadCmd())
	if r, _ := m.selected(); r.PID != 12 || r.Port != 5173 {
		t.Fatalf("selection moved to %+v", r)
	}
	if !strings.Contains(m.View().Content, ">5173") {
		t.Errorf("marker not on 5173:\n%s", m.View().Content)
	}
}

func TestTUISelectionGoesToNearestWhenRowDisappears(t *testing.T) {
	m, src, _ := tuiFixture(t, 0)
	src.ls = []Listener{{1000, 11, "::"}, {3000, 10, "::"}, {5173, 12, "::"}}
	m = feed(t, m, m.loadCmd())
	m, _ = send(t, m, press("down")) // index 1: port 3000
	src.ls = []Listener{{1000, 11, "::"}, {5173, 12, "::"}}
	m = feed(t, m, m.loadCmd())
	if r, ok := m.selected(); !ok || r.Port != 5173 {
		t.Fatalf("selected %+v", r)
	}
	src.ls = []Listener{{1000, 11, "::"}}
	m = feed(t, m, m.loadCmd())
	if r, ok := m.selected(); !ok || r.Port != 1000 {
		t.Fatalf("selected %+v", r)
	}
}

func TestTUILateResultIsIgnored(t *testing.T) {
	m, src, _ := tuiFixture(t, 0)
	old := m.seq
	// A refresh starts and finishes (seq moves on) ...
	m, cmd := send(t, m, press("r"))
	if cmd == nil || m.seq == old {
		t.Fatalf("refresh did not start a load (seq %d -> %d)", old, m.seq)
	}
	fresh := cmd()
	// ... then a result from before it arrives late, after the new one.
	src.ls = nil
	stale := loadedMsg{seq: old, rows: nil}
	m, _ = send(t, m, fresh)
	n := len(m.all)
	m, _ = send(t, m, stale)
	if len(m.all) != n || n == 0 {
		t.Fatalf("stale result replaced the rows: %d -> %d", n, len(m.all))
	}
}

func TestTUIDoesNotStartLoadWhileOneRuns(t *testing.T) {
	m, _, _ := tuiFixture(t, 0)
	m, cmd := send(t, m, press("r"))
	if cmd == nil || !m.loading {
		t.Fatal("no load started")
	}
	seq := m.seq
	m, cmd = send(t, m, tickMsg{})
	if m.seq != seq {
		t.Error("tick started a second load")
	}
	if cmd == nil {
		t.Error("tick did not reschedule")
	}
	m, _ = send(t, m, press("r"))
	if m.seq != seq {
		t.Error("r started a second load")
	}
}

func TestTUIProcessDisappearingClosesConfirmation(t *testing.T) {
	m, src, rec := tuiFixture(t, 0)
	m, _ = send(t, m, press("enter"))
	src.ls = []Listener{{5173, 12, "::"}}
	m = feed(t, m, m.loadCmd())
	if m.confirm != nil {
		t.Fatal("confirmation still open for a process that has ended")
	}
	if v := m.View().Content; !strings.Contains(v, "already ended") {
		t.Errorf("no explanation:\n%s", v)
	}
	m, _ = send(t, m, press("y"))
	if len(rec.stopped) != 0 {
		t.Errorf("y after close stopped %v", rec.stopped)
	}
}

func TestTUIServiceRowExplainsAndOpensNoConfirmation(t *testing.T) {
	m, src, _ := tuiFixture(t, 0)
	ps := src.ps.(fakeProcs)
	svc := proc(30, "svchost", "")
	svc.Services = []string{"Dnscache"}
	svc.Session = 0
	ps.info[30] = svc
	src.ps = ps
	src.ls = append(src.ls, Listener{135, 30, "::"})
	m = feed(t, m, m.loadCmd())
	m, _ = send(t, m, press("a")) // show system rows
	for i := 0; i < 5; i++ {
		if r, _ := m.selected(); r.PID == 30 {
			break
		}
		m, _ = send(t, m, press("k"))
	}
	if r, _ := m.selected(); r.PID != 30 {
		t.Fatalf("service row not selectable: %+v", m.rows)
	}
	for _, k := range []string{"enter", "t"} {
		m, _ = send(t, m, press(k))
		if m.confirm != nil {
			t.Fatalf("%q opened a confirmation for a service", k)
		}
		v := m.View().Content
		if !strings.Contains(v, "Dnscache") && !strings.Contains(v, "system") {
			t.Errorf("no reason shown:\n%s", v)
		}
		m, _ = send(t, m, press("down")) // any key clears the status
		m, _ = send(t, m, press("k"))
	}
}

func TestTUIRefusedRowShowsWhy(t *testing.T) {
	m, src, _ := tuiFixture(t, 0)
	ps := src.ps.(fakeProcs)
	ps.refuse[10] = fmt.Errorf("%w (node, PID 10)", winproc.ErrNeedsAdmin)
	m = feed(t, m, m.loadCmd())
	m, _ = send(t, m, press("enter"))
	if m.confirm != nil {
		t.Fatal("confirmation opened for a refused process")
	}
	if v := m.View().Content; !strings.Contains(v, "administrator") {
		t.Errorf("no reason:\n%s", v)
	}
}

func TestTUIQWhileFilteringTypesQ(t *testing.T) {
	m, _, _ := tuiFixture(t, 0)
	m, _ = send(t, m, press("/"))
	m, cmd := send(t, m, press("q"))
	if m.filter != "q" {
		t.Fatalf("filter %q", m.filter)
	}
	if cmd != nil {
		if _, quit := cmd().(tea.QuitMsg); quit {
			t.Fatal("q quit while filtering")
		}
	}
	m, _ = send(t, m, press("backspace"))
	for _, k := range "node" {
		m, _ = send(t, m, press(string(k)))
	}
	if len(m.rows) != 2 {
		t.Errorf("rows %d", len(m.rows))
	}
	m, _ = send(t, m, press("enter")) // leave typing; filter stays
	if m.filtering || m.filter != "node" {
		t.Errorf("filtering=%v filter=%q", m.filtering, m.filter)
	}
	_, cmd = send(t, m, press("q"))
	if cmd == nil {
		t.Fatal("q outside the filter did not quit")
	}
	if _, quit := cmd().(tea.QuitMsg); !quit {
		t.Fatal("q outside the filter did not quit")
	}
	m, _ = send(t, m, press("esc"))
	if m.filter != "" {
		t.Errorf("esc did not clear the filter")
	}
}

func TestTUIFilterNarrowsAndKeepsSelection(t *testing.T) {
	m, _, _ := tuiFixture(t, 0)
	m, _ = send(t, m, press("down")) // 5173
	m, _ = send(t, m, press("/"))
	for _, k := range "shell" {
		m, _ = send(t, m, press(string(k)))
	}
	if len(m.rows) != 1 {
		t.Fatalf("rows %d", len(m.rows))
	}
	if r, _ := m.selected(); r.Port != 5173 {
		t.Errorf("selected %+v", r)
	}
}

func TestTUIIgnoresStopKeysWhileStopping(t *testing.T) {
	m, _, rec := tuiFixture(t, 0)
	m, _ = send(t, m, press("enter"))
	m, cmd := send(t, m, press("y"))
	if !m.stopping || cmd == nil {
		t.Fatal("not stopping")
	}
	m, c2 := send(t, m, press("enter"))
	if m.confirm != nil || c2 != nil {
		t.Error("Enter during stop did something")
	}
	m, c2 = send(t, m, press("t"))
	if m.confirm != nil || c2 != nil {
		t.Error("t during stop did something")
	}
	if !strings.Contains(m.View().Content, "Stopping") {
		t.Errorf("no progress shown:\n%s", m.View().Content)
	}
	m = feed(t, m, cmd)
	if len(rec.stopped) != 1 {
		t.Errorf("stopped %v", rec.stopped)
	}
}

func TestTUIStopErrorIsShownUntilNextKey(t *testing.T) {
	m, _, rec := tuiFixture(t, 0)
	rec.errFor = map[uint32]error{10: winproc.ErrNeedsAdmin}
	m, _ = send(t, m, press("enter"))
	m, cmd := send(t, m, press("y"))
	m = feed(t, m, cmd)
	if v := m.View().Content; !strings.Contains(v, "administrator") {
		t.Errorf("error not shown:\n%s", v)
	}
	m, _ = send(t, m, press("down"))
	if v := m.View().Content; strings.Contains(v, "administrator") {
		t.Errorf("status survived a key:\n%s", v)
	}
}

func TestTUIPortRetakenIsShown(t *testing.T) {
	m, src, rec := tuiFixture(t, 0)
	ps := src.ps.(fakeProcs)
	ps.info[5] = proc(5, "nodemon", `C:\dev\bakery`)
	n := proc(99, "node", `C:\dev\bakery`)
	n.ParentPID = 5
	ps.info[99] = n
	m = feed(t, m, m.loadCmd())
	m, _ = send(t, m, press("enter"))
	rec.after = func(uint32) { src.ls = []Listener{{3000, 99, "::"}, {5173, 12, "::"}} }
	m, cmd := send(t, m, press("y"))
	m = feed(t, m, cmd)
	if v := m.View().Content; !strings.Contains(v, "taken again") || !strings.Contains(v, "nodemon") {
		t.Errorf("retake not shown:\n%s", v)
	}
}

func TestTUIFailedLoadKeepsRowsAndShowsError(t *testing.T) {
	m, src, _ := tuiFixture(t, 0)
	src.err = errors.New("iphlpapi exploded")
	m = feed(t, m, m.loadCmd())
	v := m.View().Content
	if !strings.Contains(v, "3000") || !strings.Contains(v, "iphlpapi exploded") {
		t.Errorf("rows or error missing:\n%s", v)
	}
	src.err = nil
	m = feed(t, m, m.loadCmd())
	if strings.Contains(m.View().Content, "exploded") {
		t.Error("error stuck after a good load")
	}
}

func TestTUIEmptyMessages(t *testing.T) {
	m, src, _ := tuiFixture(t, 0)
	src.ls = nil
	m = feed(t, m, m.loadCmd())
	if v := m.View().Content; !strings.Contains(v, "Nothing is listening.") {
		t.Errorf("empty message:\n%s", v)
	}
	m2, src2, _ := tuiFixture(t, 0)
	svc := proc(30, "svchost", "")
	svc.Services, svc.Session = []string{"X"}, 0
	ps := src2.ps.(fakeProcs)
	ps.info[30] = svc
	src2.ls = []Listener{{135, 30, "::"}, {136, 30, "::"}}
	m2 = feed(t, m2, m2.loadCmd())
	if v := m2.View().Content; !strings.Contains(v, "Nothing is listening.") || !strings.Contains(v, "2 system") {
		t.Errorf("hidden system count missing:\n%s", v)
	}
	m3, src3, _ := tuiFixture(t, 3000)
	src3.ls = nil
	m3 = feed(t, m3, m3.loadCmd())
	if v := m3.View().Content; !strings.Contains(v, "Port 3000 is free.") {
		t.Errorf("port free message:\n%s", v)
	}
}

func TestTUIPortArgumentShowsOnlyThatPort(t *testing.T) {
	m, _, _ := tuiFixture(t, 3000)
	if len(m.rows) != 1 || m.rows[0].Port != 3000 {
		t.Fatalf("rows %+v", m.rows)
	}
}

func TestTUIUnreadableRowShowsNeedsAdmin(t *testing.T) {
	m, src, _ := tuiFixture(t, 0)
	adm := proc(40, "node", "")
	adm.NeedsAdmin = true
	ps := src.ps.(fakeProcs)
	ps.info[40] = adm
	src.ls = append(src.ls, Listener{4000, 40, "::"})
	m = feed(t, m, m.loadCmd())
	if v := m.View().Content; !strings.Contains(v, "(needs admin)") || !strings.Contains(v, "4000") {
		t.Errorf("row hidden or unlabelled:\n%s", v)
	}
}

func TestTUIViewFitsEveryWidthAndCleansText(t *testing.T) {
	m, src, _ := tuiFixture(t, 0)
	ps := src.ps.(fakeProcs)
	evil := proc(10, "node", "C:\\dev\\\x1b[2J日本語日本語日本語日本語日本語日本語日本語")
	evil.CommandLine = "node \x1b]0;pwned\x07 --very-long-argument-" + strings.Repeat("x", 200)
	ps.info[10] = evil
	m = feed(t, m, m.loadCmd())
	for _, size := range [][2]int{{20, 8}, {40, 10}, {60, 12}, {80, 24}, {140, 40}} {
		m, _ = send(t, m, tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		views := []string{m.View().Content}
		m2, _ := send(t, m, press("enter"))
		views = append(views, m2.View().Content)
		m3, _ := send(t, m, press("?"))
		views = append(views, m3.View().Content)
		for _, v := range views {
			if strings.Contains(v, "\x07") || strings.Contains(v, "[2J") {
				t.Errorf("%v: escape leaked: %q", size, v)
			}
			lines := strings.Split(v, "\n")
			if len(lines) > size[1] {
				t.Errorf("%v: %d lines", size, len(lines))
			}
			for _, l := range lines {
				if w := lipgloss.Width(l); w > size[0] {
					t.Errorf("%v: line %d wide: %q", size, w, l)
				}
			}
		}
	}
}

func TestTUIColumnsDropInOrder(t *testing.T) {
	m, _, _ := tuiFixture(t, 0)
	has := func(w int) (cmd, pid, folder bool) {
		m2, _ := send(t, m, tea.WindowSizeMsg{Width: w, Height: 20})
		head := strings.Split(m2.View().Content, "\n")[1]
		return strings.Contains(head, "COMMAND"), strings.Contains(head, "PID"), strings.Contains(head, "FOLDER")
	}
	c, p, f := has(140)
	if !c || !p || !f {
		t.Errorf("wide: %v %v %v", c, p, f)
	}
	c, p, f = has(80)
	if c || !p || !f {
		t.Errorf("80: command should drop first: %v %v %v", c, p, f)
	}
	c, p, f = has(60)
	if c || p || !f {
		t.Errorf("60: PID should drop next: %v %v %v", c, p, f)
	}
	c, p, f = has(36)
	if c || p || f {
		t.Errorf("36: folder should drop last: %v %v %v", c, p, f)
	}
}

func TestTUIThemeOverrideSkipsBackgroundQuery(t *testing.T) {
	t.Setenv("SHELLTOOLS_THEME", "light")
	m := newModel(&fakeSource{ps: fakeProcs{}}, func(winproc.ID) error { return nil }, 0)
	if m.askBackground {
		t.Error("asked the terminal although SHELLTOOLS_THEME is set")
	}
	t.Setenv("SHELLTOOLS_THEME", "")
	m = newModel(&fakeSource{ps: fakeProcs{}}, func(winproc.ID) error { return nil }, 0)
	if !m.askBackground {
		t.Error("did not ask the terminal for its background")
	}
	m, _ = send(t, m, tea.BackgroundColorMsg{Color: color.White})
}

func TestTUILeavesOutProcessStartedAfterListenersWereRead(t *testing.T) {
	m, _, _ := tuiFixture(t, 0)
	setClock(t, started.Add(-time.Hour))
	m = feed(t, m, m.loadCmd())
	if len(m.all) != 0 || strings.Contains(m.View().Content, "3000") {
		t.Fatalf("rows survived: %+v", m.all)
	}
}

// ---- what the status says after a stop ----

func TestTUIOtherHolderOnSamePortIsStillListeningNotTakenAgain(t *testing.T) {
	longWait(t)
	m, src, rec := tuiFixture(t, 0)
	src.ls = []Listener{{3000, 10, "127.0.0.1"}, {3000, 12, "::1"}}
	m = feed(t, m, m.loadCmd())
	m, _ = send(t, m, press("enter")) // the first row: PID 10
	m, cmd := send(t, m, press("y"))
	rec.after = func(uint32) { src.ls = []Listener{{3000, 12, "::1"}} }
	start := time.Now()
	m = feed(t, m, cmd)
	if time.Since(start) > time.Second {
		t.Errorf("waited %v", time.Since(start))
	}
	s := m.status
	if strings.Contains(s, "taken again") || !strings.Contains(s, "still in use") || !strings.Contains(s, "PID 12") || !strings.Contains(s, "already listening") {
		t.Errorf("status %q", s)
	}
	if fmt.Sprint(rec.stopped) != "[10]" {
		t.Errorf("stopped %v", rec.stopped)
	}
}

func treeFixture(t *testing.T) (model, *fakeSource, *recorder) {
	t.Helper()
	m, src, rec := tuiFixture(t, 0)
	ps := src.ps.(fakeProcs)
	ps.children = map[uint32][]winproc.Info{10: {proc(20, "esbuild", `C:\dev\bakery`)}}
	ps.info[20] = proc(20, "esbuild", `C:\dev\bakery`)
	src.ps = ps
	m = feed(t, m, m.loadCmd())
	m, _ = send(t, m, press("t"))
	if m.confirm == nil {
		t.Fatal("no confirmation")
	}
	return m, src, rec
}

func TestTUIPartialTreeStopNamesWhatWasStoppedThenTheError(t *testing.T) {
	m, _, rec := treeFixture(t)
	rec.errFor = map[uint32]error{10: fmt.Errorf("%w (PID 10)", winproc.ErrNeedsAdmin)}
	m, cmd := send(t, m, press("y"))
	m = feed(t, m, cmd)
	s := m.status
	i, j := strings.Index(s, "esbuild"), strings.Index(s, "administrator")
	if i < 0 || j < 0 || i > j || !strings.Contains(s, "PID 20") {
		t.Errorf("status %q", s)
	}
	if strings.Contains(s, "again") || strings.Contains(s, "command") {
		t.Errorf("status tells a TUI user to run a command again: %q", s)
	}
	if !m.statusWarn {
		t.Error("not shown as a warning")
	}
}

func TestTUIDoesNotClaimToHaveStoppedWhatHadAlreadyEnded(t *testing.T) {
	m, src, rec := tuiFixture(t, 0)
	rec.errFor = map[uint32]error{10: winproc.ErrGone}
	src.ls = nil
	m, _ = send(t, m, press("enter"))
	m, cmd := send(t, m, press("y"))
	m = feed(t, m, cmd)
	s := m.status
	if strings.Contains(s, "Stopped") || !strings.Contains(s, "already ended") {
		t.Errorf("status %q", s)
	}
}

func TestTUITreeWithOneChildAlreadyEndedNamesOnlyTheRest(t *testing.T) {
	m, src, rec := treeFixture(t)
	rec.errFor = map[uint32]error{20: winproc.ErrGone}
	rec.after = func(uint32) { src.ls = nil }
	m, cmd := send(t, m, press("y"))
	m = feed(t, m, cmd)
	if s := m.status; strings.Contains(s, "esbuild") || !strings.Contains(s, "node (PID 10)") || !strings.Contains(s, "free") {
		t.Errorf("status %q", s)
	}
}

// ---- quitting ----

func TestTUIQuitKeysWaitWhileAStopRuns(t *testing.T) {
	m, src, rec := tuiFixture(t, 0)
	m, _ = send(t, m, press("enter"))
	m, cmd := send(t, m, press("y"))
	for _, k := range []tea.KeyPressMsg{press("q")} {
		var c tea.Cmd
		m, c = send(t, m, k)
		if c != nil {
			if _, quit := c().(tea.QuitMsg); quit {
				t.Fatalf("%q quit during a stop", k.String())
			}
		}
		if !m.stopping || !strings.Contains(m.status, "inishing") {
			t.Errorf("%q: stopping=%v status %q", k.String(), m.stopping, m.status)
		}
	}
	// Also while typing a filter, where q is text and the first Ctrl+C only warns.
	m, _ = send(t, m, press("/"))
	m, c := send(t, m, tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if c != nil {
		if _, quit := c().(tea.QuitMsg); quit {
			t.Fatal("Ctrl+C quit during a stop while filtering")
		}
	}
	rec.after = func(uint32) { src.ls = []Listener{{5173, 12, "::"}} }
	m = feed(t, m, cmd)
	if m.stopping || strings.Contains(m.status, "inishing") {
		t.Fatalf("result not shown: %q", m.status)
	}
	m.filtering = false
	_, c = send(t, m, press("q"))
	if c == nil {
		t.Fatal("q does not quit after the result is shown")
	}
	if _, quit := c().(tea.QuitMsg); !quit {
		t.Fatal("q does not quit after the result is shown")
	}
	_, c = send(t, m, tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if c == nil {
		t.Fatal("Ctrl+C does not quit after the result is shown")
	}
	if _, quit := c().(tea.QuitMsg); !quit {
		t.Fatal("Ctrl+C does not quit after the result is shown")
	}
}

// ---- Caps Lock and Num Lock ----

// lockPress is what a letter looks like with Caps Lock on.
func lockPress(letter rune, mods tea.KeyMod) tea.KeyPressMsg {
	up := []rune(strings.ToUpper(string(letter)))[0]
	return tea.KeyPressMsg{Code: letter, ShiftedCode: up, Text: string(up), Mod: mods}
}

func TestTUIShortcutsWorkWithCapsLock(t *testing.T) {
	caps := tea.ModCapsLock
	m, _, rec := tuiFixture(t, 0)

	// Q quits.
	_, cmd := send(t, m, lockPress('q', caps))
	if cmd == nil {
		t.Fatal("Caps Lock Q did not quit")
	}
	if _, quit := cmd().(tea.QuitMsg); !quit {
		t.Fatal("Caps Lock Q did not quit")
	}

	// T opens the tree confirmation, Y confirms it.
	m, _ = send(t, m, lockPress('t', caps))
	if m.confirm == nil {
		t.Fatal("Caps Lock T did not open the confirmation")
	}
	m, cmd = send(t, m, lockPress('y', caps))
	if cmd == nil || !m.stopping {
		t.Fatal("Caps Lock Y did not confirm")
	}
	m = feed(t, m, cmd)
	if fmt.Sprint(rec.stopped) != "[10]" {
		t.Errorf("stopped %v", rec.stopped)
	}

	// Enter still never confirms, with the lock on.
	m, _ = send(t, m, press("enter"))
	m, cmd = send(t, m, tea.KeyPressMsg{Code: tea.KeyEnter, Mod: caps | tea.ModNumLock})
	if m.confirm != nil || m.stopping || cmd != nil && m.stopping {
		t.Error("Enter with Caps Lock confirmed or reopened")
	}

	// Ctrl+Y and Alt+Y do not confirm.
	m, _ = send(t, m, press("enter"))
	for _, k := range []tea.KeyPressMsg{
		{Code: 'y', Mod: tea.ModCtrl | caps},
		{Code: 'y', ShiftedCode: 'Y', Text: "Y", Mod: tea.ModAlt | caps},
	} {
		var c tea.Cmd
		m, c = send(t, m, k)
		if c != nil || m.stopping || m.confirm == nil {
			t.Fatalf("%v confirmed or closed", k.String())
		}
	}
}

func TestTUIFilterTypingWorksWithCapsLockAndNumLock(t *testing.T) {
	m, _, _ := tuiFixture(t, 0)
	m, _ = send(t, m, press("/"))
	m, _ = send(t, m, lockPress('s', tea.ModCapsLock))
	m, _ = send(t, m, tea.KeyPressMsg{Code: 'h', Text: "h", Mod: tea.ModNumLock})
	m, _ = send(t, m, lockPress('e', tea.ModCapsLock|tea.ModNumLock))
	if !strings.EqualFold(m.filter, "she") {
		t.Fatalf("filter %q", m.filter)
	}
	if len(m.rows) != 1 || m.rows[0].PID != 12 {
		t.Errorf("rows %+v", m.rows)
	}
}

func TestTUIMovementAndTogglesWorkWithLocks(t *testing.T) {
	both := tea.ModCapsLock | tea.ModNumLock
	m, _, _ := tuiFixture(t, 0)
	m, _ = send(t, m, tea.KeyPressMsg{Code: tea.KeyDown, Mod: both})
	if r, _ := m.selected(); r.PID != 12 {
		t.Errorf("Down with locks: %+v", r)
	}
	m, _ = send(t, m, lockPress('k', both))
	if r, _ := m.selected(); r.PID != 10 {
		t.Errorf("K with locks: %+v", r)
	}
	m, _ = send(t, m, lockPress('a', both))
	if !m.showSystem {
		t.Error("Caps Lock A did not toggle system rows")
	}
	m, cmd := send(t, m, lockPress('r', both))
	if cmd == nil || !m.loading {
		t.Error("Caps Lock R did not refresh")
	}
}

func TestTUIUnknownListenerAfterAStopSaysStillInUse(t *testing.T) {
	m, src, rec := tuiFixture(t, 0)
	rec.after = func(uint32) { src.ls = []Listener{{3000, 77, "::"}, {5173, 12, "::"}} } // 77 is not in the snapshot
	m, _ = send(t, m, press("enter"))
	m, cmd := send(t, m, press("y"))
	m = feed(t, m, cmd)
	s := m.status
	if !strings.Contains(s, "But port 3000 is still in use.") || strings.Contains(s, "free") || strings.Contains(s, "again") || strings.Contains(s, "77") || !m.statusWarn {
		t.Errorf("status %q warn %v", s, m.statusWarn)
	}
}

// ---- quitting anyway ----

var ctrlC = tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}

// quits says whether a command is tea.Quit.
func quits(c tea.Cmd) bool {
	if c == nil {
		return false
	}
	_, ok := c().(tea.QuitMsg)
	return ok
}

// stoppingFixture is a TUI with a stop running on port 3000.
func stoppingFixture(t *testing.T) (model, tea.Cmd, *fakeSource, *recorder) {
	t.Helper()
	m, src, rec := tuiFixture(t, 0)
	m, _ = send(t, m, press("enter"))
	m, cmd := send(t, m, press("y"))
	if !m.stopping || cmd == nil {
		t.Fatal("stop did not start")
	}
	return m, cmd, src, rec
}

func TestTUIFirstCtrlCDuringAStopSaysHowToQuitAnyway(t *testing.T) {
	m, _, _, _ := stoppingFixture(t)
	// q does not count, so it says twice; once Ctrl+C has been pressed, it says again.
	for _, k := range []struct {
		key  tea.KeyPressMsg
		hint string
	}{{press("q"), "Ctrl+C twice"}, {press("q"), "Ctrl+C twice"}, {ctrlC, "Ctrl+C again"}, {press("q"), "Ctrl+C again"}} {
		var c tea.Cmd
		m, c = send(t, m, k.key)
		if quits(c) {
			t.Fatalf("%q quit on its first press", k.key.String())
		}
		if !strings.Contains(m.status, "Finishing the stop first") || !strings.Contains(m.status, k.hint) || !m.statusWarn {
			t.Errorf("%q: want %q, status %q", k.key.String(), k.hint, m.status)
		}
	}
	if !m.stopping {
		t.Errorf("stopping %v", m.stopping)
	}
}

func TestTUIQDoesNotCountAsTheSecondCtrlC(t *testing.T) {
	m, _, _, _ := stoppingFixture(t)
	for i := 0; i < 3; i++ {
		var c tea.Cmd
		if m, c = send(t, m, press("q")); quits(c) {
			t.Fatal("q quit during a stop")
		}
	}
	if _, c := send(t, m, ctrlC); quits(c) {
		t.Fatal("Ctrl+C quit after only q presses")
	}
}

func TestTUISecondCtrlCDuringTheSameStopQuitsAndRemembersIt(t *testing.T) {
	m, _, _, _ := stoppingFixture(t)
	m, _ = send(t, m, ctrlC)
	m, c := send(t, m, press("q")) // does not matter in between
	if quits(c) {
		t.Fatal("q quit")
	}
	m, c = send(t, m, ctrlC)
	if !quits(c) {
		t.Fatal("second Ctrl+C did not quit")
	}
	if !m.stopping || m.stopPort != 3000 {
		t.Errorf("stopping %v stopPort %d", m.stopping, m.stopPort)
	}
}

func TestTUISecondCtrlCQuitsWhileFiltering(t *testing.T) {
	m, _, _, _ := stoppingFixture(t)
	m, _ = send(t, m, press("/"))
	m, c := send(t, m, ctrlC)
	if quits(c) || !m.filtering || !strings.Contains(m.status, "Ctrl+C again") {
		t.Fatalf("first Ctrl+C: quit %v filtering %v status %q", quits(c), m.filtering, m.status)
	}
	m, _ = send(t, m, press("q")) // typed into the filter, not a quit
	if m.filter != "q" {
		t.Errorf("filter %q", m.filter)
	}
	m, c = send(t, m, ctrlC)
	if !quits(c) || !m.stopping {
		t.Fatalf("second Ctrl+C while filtering: quit %v stopping %v", quits(c), m.stopping)
	}
}

func TestTUISecondCtrlCQuitsWithADialogOpen(t *testing.T) {
	m, _, _, _ := stoppingFixture(t)
	// A dialog open while a stop runs is not reachable today; it must not trap Ctrl+C if it ever is.
	m.confirm = &confirmState{targets: []winproc.Info{proc(12, "node", `C:\dev`)}, port: 5173}
	m, c := send(t, m, ctrlC)
	if quits(c) || m.confirm == nil {
		t.Fatal("first Ctrl+C quit or closed the dialog")
	}
	m, c = send(t, m, ctrlC)
	if !quits(c) || !m.stopping {
		t.Fatal("second Ctrl+C did not quit with a dialog open")
	}
}

func TestTUICtrlCCountStartsAgainForEachStop(t *testing.T) {
	m, cmd, src, rec := stoppingFixture(t)
	m, _ = send(t, m, ctrlC) // first press of stop 1
	rec.after = func(uint32) { src.ls = []Listener{{5173, 12, "::"}} }
	m = feed(t, m, cmd) // stop 1 ends
	m = feed(t, m, m.loadCmd())
	if m.stopping {
		t.Fatal("stop 1 still running")
	}
	// Stop 2, on the remaining row.
	m, _ = send(t, m, press("enter"))
	rec.after = nil
	m, cmd2 := send(t, m, press("y"))
	if !m.stopping || cmd2 == nil {
		t.Fatal("stop 2 did not start")
	}
	var c tea.Cmd
	m, c = send(t, m, ctrlC)
	if quits(c) {
		t.Fatal("the first Ctrl+C of stop 2 quit: the count was not reset")
	}
	if m, c = send(t, m, ctrlC); !quits(c) || m.stopPort != 5173 {
		t.Fatalf("second Ctrl+C of stop 2: quit %v port %d", quits(c), m.stopPort)
	}
}

func TestTUICtrlCQuitsNormallyOnceTheStopIsDone(t *testing.T) {
	m, cmd, src, rec := stoppingFixture(t)
	m, _ = send(t, m, ctrlC)
	rec.after = func(uint32) { src.ls = []Listener{{5173, 12, "::"}} }
	m = feed(t, m, cmd)
	m, c := send(t, m, ctrlC)
	if !quits(c) || m.stopping {
		t.Fatalf("quit %v stopping %v", quits(c), m.stopping)
	}
}

// ---- leaving mid-stop, with a real program ----

type runResult struct {
	m   tea.Model
	err error
}

// startBlockedStop runs a real tea.Program (fake input and output, no terminal)
// and starts a stop on port 3000 that blocks until the test ends. The returned
// channel yields what Run returned.
func startBlockedStop(t *testing.T) (*tea.Program, <-chan runResult) {
	t.Helper()
	m, _, _ := tuiFixture(t, 0)
	hang, running, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	m.stop = func(winproc.ID) error {
		once.Do(func() { close(running) })
		<-hang
		return nil
	}
	pr, pw := io.Pipe()
	p := tea.NewProgram(m, tea.WithInput(pr), tea.WithOutput(io.Discard), tea.WithoutSignalHandler())
	ch := make(chan runResult, 1)
	go func() {
		fm, err := p.Run()
		ch <- runResult{fm, err}
		close(returned)
	}()
	t.Cleanup(func() {
		close(hang) // release the blocked stop
		pw.Close()
		select {
		case <-returned:
		case <-time.After(5 * time.Second):
			t.Error("program did not return")
		}
	})
	p.Send(press("enter"))
	p.Send(press("y"))
	select {
	case <-running:
	case <-time.After(5 * time.Second):
		t.Fatal("the stop did not start")
	}
	return p, ch
}

func waitRun(t *testing.T, ch <-chan runResult) runResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return while the stop was blocked")
	}
	return runResult{}
}

func TestRealProgramTwoCtrlCQuitsWhileTheStopIsBlocked(t *testing.T) {
	p, ch := startBlockedStop(t)
	p.Send(ctrlC)
	p.Send(ctrlC)
	r := waitRun(t, ch)
	var out, errb strings.Builder
	if code := finishTUI(app{out: &out, err: &errb}, r.m, r.err); code != 1 {
		t.Errorf("exit %d", code)
	}
	if e := errb.String(); strings.Count(e, "\n") != 1 || !strings.Contains(e, "had not finished") || !strings.Contains(e, "portreaper 3000") {
		t.Errorf("stderr %q", e)
	}
	if out.Len() != 0 {
		t.Errorf("stdout %q", out.String())
	}
}

func TestRealProgramInterruptWhileTheStopIsBlocked(t *testing.T) {
	// Ctrl+Break is not a key: Bubble Tea ends the program without Update.
	p, ch := startBlockedStop(t)
	p.Send(tea.InterruptMsg{})
	r := waitRun(t, ch)
	var out, errb strings.Builder
	if code := finishTUI(app{out: &out, err: &errb}, r.m, r.err); code != 1 {
		t.Errorf("exit %d (Run returned %v)", code, r.err)
	}
	if e := errb.String(); strings.Count(e, "\n") != 1 || !strings.Contains(e, "had not finished") || !strings.Contains(e, "portreaper 3000") {
		t.Errorf("stderr %q", e)
	}
}

func TestFinishTUIWithNoStopRunning(t *testing.T) {
	var out, errb strings.Builder
	a := app{out: &out, err: &errb}
	for _, err := range []error{nil, tea.ErrProgramKilled, fmt.Errorf("%w: %w", tea.ErrProgramKilled, tea.ErrInterrupted)} {
		if code := finishTUI(a, model{}, err); code != 0 || errb.Len() != 0 {
			t.Errorf("err %v: exit %d stderr %q", err, code, errb.String())
		}
	}
	if code := finishTUI(a, nil, nil); code != 0 {
		t.Errorf("no model: exit %d", code)
	}
	if code := finishTUI(a, model{}, errors.New("no terminal")); code != 1 || !strings.Contains(errb.String(), "no terminal") {
		t.Errorf("real error: exit %d stderr %q", code, errb.String())
	}
}

func TestFinishTUIAfterAnErrorStillReportsTheUnfinishedStop(t *testing.T) {
	var out, errb strings.Builder
	m := model{stopping: true, stopPort: 3000}
	if code := finishTUI(app{out: &out, err: &errb}, m, errors.New("write failed")); code != 1 {
		t.Errorf("exit %d", code)
	}
	if e := errb.String(); !strings.Contains(e, "write failed") || !strings.Contains(e, "had not finished") {
		t.Errorf("stderr %q", e)
	}
}

func TestFinishTUIPrintsTheResultWhenItArrivedJustBeforeTheQuit(t *testing.T) {
	// The stop ended, but the program quit before Update saw the result.
	for _, c := range []struct {
		name string
		left []Listener // what listens after the stop
		code int
		want string
	}{
		{"freed", nil, 0, "Port 3000 is free"},
		{"still in use", []Listener{{3000, 77, "::"}}, 1, "still in use"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, src, rec := tuiFixture(t, 0)
			rec.after = func(uint32) { src.ls = append([]Listener{{5173, 12, "::"}}, c.left...) }
			m, _ = send(t, m, press("enter"))
			m, cmd := send(t, m, press("y"))
			cmd() // the stop finishes; its message is never delivered
			m, qc := send(t, m, ctrlC)
			m, qc = send(t, m, ctrlC)
			if !quits(qc) || !m.stopping {
				t.Fatalf("quit %v stopping %v", quits(qc), m.stopping)
			}
			var out, errb strings.Builder
			code := finishTUI(app{out: &out, err: &errb}, m, nil)
			e := errb.String()
			if code != c.code || !strings.Contains(e, c.want) || strings.Contains(e, "had not finished") || strings.Count(e, "\n") != 1 {
				t.Errorf("exit %d stderr %q", code, e)
			}
			if !strings.Contains(e, "Stopped node (PID 10)") {
				t.Errorf("stderr does not say what was stopped: %q", e)
			}
		})
	}
}

func TestFinishTUIUnfinishedStopHasNoResultYet(t *testing.T) {
	var out, errb strings.Builder
	code := finishTUI(app{out: &out, err: &errb}, model{stopping: true, stopPort: 3000}, nil)
	e := errb.String()
	if code != 1 || strings.Count(e, "\n") != 1 || !strings.Contains(e, "had not finished") || !strings.Contains(e, "portreaper 3000") || out.Len() != 0 {
		t.Errorf("exit %d stderr %q stdout %q", code, e, out.String())
	}
}

func TestFinishTUIDoesNotReportAnEarlierStopForAHungOne(t *testing.T) {
	m, src, rec := tuiFixture(t, 0)
	rec.after = func(uint32) { src.ls = []Listener{{5173, 12, "::"}} }
	m, _ = send(t, m, press("enter")) // port 3000
	m, cmd := send(t, m, press("y"))
	m = feed(t, m, cmd) // stop 1 finishes and is delivered
	m = feed(t, m, m.loadCmd())
	if m.stopping || !strings.Contains(m.status, "Port 3000 is free") {
		t.Fatalf("stop 1: stopping %v status %q", m.stopping, m.status)
	}
	m, _ = send(t, m, press("enter")) // port 5173
	m, cmd2 := send(t, m, press("y"))
	if !m.stopping || cmd2 == nil || m.stopPort != 5173 {
		t.Fatalf("stop 2 did not start: stopping %v port %d", m.stopping, m.stopPort)
	}
	// Stop 2 hangs: its command never returns. Quit with two Ctrl+C.
	m, _ = send(t, m, ctrlC)
	m, c := send(t, m, ctrlC)
	if !quits(c) {
		t.Fatal("second Ctrl+C did not quit")
	}
	var out, errb strings.Builder
	code := finishTUI(app{out: &out, err: &errb}, m, nil)
	e := errb.String()
	if code != 1 || !strings.Contains(e, "had not finished") || !strings.Contains(e, "portreaper 5173") ||
		strings.Contains(e, "3000") || strings.Contains(e, "free") {
		t.Errorf("exit %d stderr %q", code, e)
	}
}
