package main

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/DanielTso/shell_tools/internal/winproc"
)

func init() { refreshEvery = time.Millisecond }

func press(s string) tea.KeyPressMsg {
	switch s {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	}
	r := []rune(s)[0]
	return tea.KeyPressMsg{Code: r, Text: s}
}

var ctrlC = tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}

// lockPress is what a letter looks like with Caps Lock on.
func lockPress(letter rune, mods tea.KeyMod) tea.KeyPressMsg {
	up := []rune(strings.ToUpper(string(letter)))[0]
	return tea.KeyPressMsg{Code: letter, ShiftedCode: up, Text: string(up), Mod: mods}
}

func send(t *testing.T, m model, msg tea.Msg) (model, tea.Cmd) {
	t.Helper()
	nm, cmd := m.Update(msg)
	return nm.(model), cmd
}

// quits says whether a command is tea.Quit.
func quits(c tea.Cmd) bool {
	if c == nil {
		return false
	}
	_, ok := c().(tea.QuitMsg)
	return ok
}

// pump runs commands and sends what they return back to the model, until none
// are left. Ticks are dropped, and batches are opened. A command that waits
// for something that never comes would hang it, so only use it when the fakes
// let everything finish.
func pump(t *testing.T, m model, cmds ...tea.Cmd) model {
	t.Helper()
	queue := cmds
	for steps := 0; len(queue) > 0; steps++ {
		if steps > 20000 {
			t.Fatal("pump did not settle")
		}
		c := queue[0]
		queue = queue[1:]
		if c == nil {
			continue
		}
		switch msg := c().(type) {
		case tea.BatchMsg:
			queue = append(queue, msg...)
		case tickMsg, nil:
		default:
			var next tea.Cmd
			m, next = send(t, m, msg)
			queue = append(queue, next)
		}
	}
	return m
}

// tick sends a tick and runs what it starts.
func tick(t *testing.T, m model) model {
	t.Helper()
	m, c := send(t, m, tickMsg{})
	return pump(t, m, c)
}

// recorder is a stop function that records what it was asked to stop.
type recorder struct {
	mu      sync.Mutex
	stopped []winproc.ID
	errFor  map[uint32]error
}

func (r *recorder) stop(id winproc.ID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.errFor[id.PID]; err != nil {
		return err
	}
	r.stopped = append(r.stopped, id)
	return nil
}

func (r *recorder) pids() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var p []uint32
	for _, id := range r.stopped {
		p = append(p, id.PID)
	}
	return fmt.Sprint(p)
}

// tuiFixture is a settled screen. Rows, in order: node (working folder),
// node (file open: .next\trace), OneDrive (file open: package-lock.json).
func tuiFixture(t *testing.T) (model, *fakeSource, *recorder) {
	t.Helper()
	t.Setenv("SHELLTOOLS_THEME", "dark")
	ps := procs(proc(10, "node", root), proc(11, "OneDrive", `C:\work`))
	src := newFake(ps)
	src.addFile(root + `\.next\trace`)
	src.addFile(root + `\package-lock.json`)
	src.addFile(root + `\a.txt`)
	src.holdFile(root+`\.next\trace`, holder(10, "node.exe", started))
	src.holdFile(root+`\package-lock.json`, holder(11, "OneDrive.exe", started))
	rec := &recorder{}
	m := newModel(src, rec.stop, Target{Path: root, Folder: true}, env)
	m, _ = send(t, m, tea.WindowSizeMsg{Width: 100, Height: 24})
	m = pump(t, m, m.Init())
	if len(m.rows) != 3 || !m.scanDone || m.scanning {
		t.Fatalf("fixture: rows %d done %v", len(m.rows), m.scanDone)
	}
	return m, src, rec
}

func rowPIDs(m model) string {
	var out []string
	for _, r := range m.rows {
		out = append(out, fmt.Sprintf("%d/%s", r.PID, r.How[:4]))
	}
	return strings.Join(out, " ")
}

func view(m model) string { return m.View().Content }

func TestTUIShowsRowsAfterAScan(t *testing.T) {
	m, _, _ := tuiFixture(t)
	v := view(m)
	for _, want := range []string{"lockhound", root, "PROCESS", "PID", "HOW", "WHERE", "working folder", "file open", `.next\trace`, "package-lock.json", "OneDrive", "checked 3 files", "live", "Enter details", "x stop process"} {
		if !strings.Contains(v, want) {
			t.Errorf("view lacks %q:\n%s", want, v)
		}
	}
	if !strings.Contains(v, ">10 ") {
		t.Errorf("first row not marked:\n%s", v)
	}
	if rowPIDs(m) != "10/work 10/file 11/file" {
		t.Errorf("rows %s", rowPIDs(m))
	}
}

func TestTUIShowsRowsWhileScanning(t *testing.T) {
	t.Setenv("SHELLTOOLS_THEME", "dark")
	ps := procs(proc(10, "node", `C:\work`))
	src := newFake(ps)
	held := root + `\held.txt`
	src.addFile(held)
	for _, p := range fileNames(250) {
		src.addFile(p)
	}
	src.holdFile(held, holder(10, "node.exe", started))
	m := newModel(src, func(winproc.ID) error { return nil }, Target{Path: root, Folder: true}, env)
	m, _ = send(t, m, tea.WindowSizeMsg{Width: 100, Height: 24})
	for steps := 0; len(m.rows) == 0 && steps < 100; steps++ {
		m, _ = send(t, m, m.scanCmd()())
	}
	if len(m.rows) != 1 || !m.scanning || m.scanDone {
		t.Fatalf("rows %d scanning %v done %v", len(m.rows), m.scanning, m.scanDone)
	}
	v := view(m)
	if !strings.Contains(v, "node") || !strings.Contains(v, "held.txt") || !strings.Contains(v, " of 251 files") {
		t.Errorf("rows or progress missing while scanning:\n%s", v)
	}
	m.cancel()
}

func TestTUILateScanEventIsIgnored(t *testing.T) {
	m, _, _ := tuiFixture(t)
	old := m.scanSeq
	m, cmd := send(t, m, press("r"))
	if cmd == nil || m.scanSeq == old || !m.scanning {
		t.Fatalf("r did not start a scan: seq %d -> %d scanning %v", old, m.scanSeq, m.scanning)
	}
	stranger := proc(77, "stranger", "")
	late := scanMsg{seq: old, ev: Event{Found: []Finding{{Proc: stranger, How: FileOpen, Path: root + `\x`}}, Done: true}}
	before := rowPIDs(m)
	m, c := send(t, m, late)
	if rowPIDs(m) != before || c != nil || !m.scanning {
		t.Errorf("a late event changed the screen: %s, cmd %v, scanning %v", rowPIDs(m), c != nil, m.scanning)
	}
	m.run.cancel()
}

func TestTUILateRecheckIsIgnored(t *testing.T) {
	m, _, _ := tuiFixture(t)
	old := m.recheckSeq
	m, _ = send(t, m, tickMsg{}) // a recheck starts: its sequence number is newer
	if m.recheckSeq == old {
		t.Fatal("no new recheck")
	}
	m, _ = send(t, m, recheckMsg{seq: old, r: Recheck{Gone: true}})
	if len(m.rows) != 3 || m.targetGone || !m.rechecking {
		t.Fatalf("a late recheck was applied: rows %d gone %v rechecking %v", len(m.rows), m.targetGone, m.rechecking)
	}
	m, _ = send(t, m, recheckMsg{seq: m.recheckSeq, r: Recheck{Gone: true}})
	if !m.targetGone || m.rechecking {
		t.Error("the current recheck was not applied")
	}
}

func TestTUIRecheckRunsDuringAScan(t *testing.T) {
	t.Setenv("SHELLTOOLS_THEME", "dark")
	src := newFake(scanProcs())
	for _, p := range fileNames(250) {
		src.addFile(p)
	}
	m := newModel(src, func(winproc.ID) error { return nil }, Target{Path: root, Folder: true}, env)
	m, _ = send(t, m, m.scanCmd()()) // the first event: the listing. The scan is not finished.
	m, _ = send(t, m, m.recheckCmd()())
	if !m.scanning || m.rechecking {
		t.Fatalf("setup: scanning %v rechecking %v", m.scanning, m.rechecking)
	}
	seq := m.recheckSeq
	m, cmd := send(t, m, tickMsg{})
	if !m.scanning || !m.rechecking || m.recheckSeq != seq+1 || cmd == nil {
		t.Fatalf("no recheck during a scan: scanning %v rechecking %v seq %d -> %d", m.scanning, m.rechecking, seq, m.recheckSeq)
	}
	m.cancel()
}

func TestTUIDoesNotStartARecheckWhileOneRuns(t *testing.T) {
	m, _, _ := tuiFixture(t)
	m, _ = send(t, m, tickMsg{})
	seq := m.recheckSeq
	if !m.rechecking {
		t.Fatal("no recheck started")
	}
	m, cmd := send(t, m, tickMsg{})
	if m.recheckSeq != seq {
		t.Error("a tick started a second recheck")
	}
	if cmd == nil {
		t.Error("the tick was not scheduled again")
	}
}

func TestTUIRDuringAScanStartsNothing(t *testing.T) {
	t.Setenv("SHELLTOOLS_THEME", "dark")
	m := newModel(newFake(scanProcs()), nil, Target{Path: root, Folder: true}, env)
	seq := m.scanSeq
	m, cmd := send(t, m, press("r"))
	if cmd != nil || m.scanSeq != seq || m.recheckSeq != 1 {
		t.Fatalf("r during a scan started something: cmd %v seq %d", cmd != nil, m.scanSeq)
	}
	if !strings.Contains(m.status, "Still scanning.") {
		t.Errorf("status %q", m.status)
	}
	m.cancel()
}

func TestTUIRAfterAScanScansAgainAndOnlyAdds(t *testing.T) {
	m, src, _ := tuiFixture(t)
	before := len(m.rows)
	src.holdFile(root+`\a.txt`, holder(11, "OneDrive.exe", started)) // newly held
	src.holdFile(root + `\package-lock.json`)                        // and one released
	m, cmd := send(t, m, press("r"))
	if cmd == nil || !m.scanning || m.counts.Checked != 0 {
		t.Fatalf("no new scan: cmd %v scanning %v", cmd != nil, m.scanning)
	}
	if len(m.rows) != before {
		t.Error("starting a scan removed rows")
	}
	m = pump(t, m, cmd)
	if !m.scanDone {
		t.Fatal("scan did not finish")
	}
	// The scan added a.txt. The released lock leaves with the recheck, which also ran.
	if rowPIDs(m) != "10/work 10/file 11/file" || !strings.Contains(view(m), "a.txt") || strings.Contains(view(m), "package-lock.json") {
		t.Errorf("rows %s:\n%s", rowPIDs(m), view(m))
	}
}

func TestTUIEnterOpensDetailsAndStopsNothing(t *testing.T) {
	m, _, rec := tuiFixture(t)
	m, _ = send(t, m, press("down")) // node, file open
	m, c := send(t, m, press("enter"))
	if m.details == nil || m.confirm != nil || c != nil {
		t.Fatal("Enter did not open the details")
	}
	v := view(m)
	for _, want := range []string{" PID 10  node", "Started", "Program", `C:\Program Files\node.exe`, "Command line", "node --serve", "Working folder", "How", "file open", "Holds:", `.next\trace`} {
		if !strings.Contains(v, want) {
			t.Errorf("details lack %q:\n%s", want, v)
		}
	}
	m, c = send(t, m, press("enter"))
	if m.details != nil || m.stopping || c != nil {
		t.Fatal("a second Enter did not close the details")
	}
	m, _ = send(t, m, press("enter"))
	m, _ = send(t, m, press("esc"))
	if m.details != nil {
		t.Error("Esc did not close the details")
	}
	if rec.pids() != "[]" {
		t.Errorf("stopped %s", rec.pids())
	}
}

func TestTUIDetailsListsPathsThenHowManyMore(t *testing.T) {
	m, src, _ := tuiFixture(t)
	for i := 0; i < 30; i++ {
		p := fmt.Sprintf(`%s\many%02d.txt`, root, i)
		src.addFile(p)
		src.holdFile(p, holder(10, "node.exe", started))
	}
	m, c := send(t, m, press("r"))
	m = pump(t, m, c)
	m, _ = send(t, m, press("down"))
	m, _ = send(t, m, press("enter"))
	m, _ = send(t, m, tea.WindowSizeMsg{Width: 80, Height: 20})
	v := view(m)
	if !strings.Contains(v, "... and ") || !strings.Contains(v, " more") {
		t.Errorf("no count of the rest:\n%s", v)
	}
	if n := len(strings.Split(v, "\n")); n > 20 {
		t.Errorf("%d lines", n)
	}
}

func TestTUIXThenEnterStopsNothing(t *testing.T) {
	m, _, rec := tuiFixture(t)
	m, _ = send(t, m, press("x"))
	if m.confirm == nil {
		t.Fatal("x did not open the confirmation")
	}
	v := view(m)
	if !strings.Contains(v, "Stop PID 10: node?") || !strings.Contains(v, "hard stop") || !strings.Contains(v, "default") {
		t.Errorf("confirmation:\n%s", v)
	}
	m, cmd := send(t, m, press("enter"))
	if m.confirm != nil || m.stopping || cmd != nil {
		t.Fatal("Enter did not close the confirmation")
	}
	if rec.pids() != "[]" {
		t.Errorf("stopped %s", rec.pids())
	}
}

func TestTUIYStopsExactlyTheRowShown(t *testing.T) {
	m, src, rec := tuiFixture(t)
	m, _ = send(t, m, press("down"))
	m, _ = send(t, m, press("down")) // OneDrive
	m, _ = send(t, m, press("x"))
	if m.confirm == nil || m.confirm.id.PID != 11 {
		t.Fatalf("confirm %+v", m.confirm)
	}
	want := m.confirm.id
	// The list changes under the open confirmation: a new row appears above it.
	alpha := proc(12, "alpha", "")
	src.ps.(fakeProcs).info[12] = alpha
	m, _ = send(t, m, scanMsg{seq: m.scanSeq, ev: Event{Found: []Finding{{Proc: alpha, How: FileOpen, Path: root + `\a.txt`}}}})
	if rowPIDs(m) != "12/file 10/work 10/file 11/file" {
		t.Fatalf("rows %s", rowPIDs(m))
	}
	if m.confirm == nil {
		t.Fatal("the confirmation closed although its process is still there")
	}
	m, cmd := send(t, m, press("y"))
	if cmd == nil || !m.stopping {
		t.Fatal("y did not start stopping")
	}
	if !strings.Contains(view(m), "Stopping PID 11: OneDrive") {
		t.Errorf("no progress:\n%s", view(m))
	}
	m = pump(t, m, cmd)
	if len(rec.stopped) != 1 || rec.stopped[0].PID != want.PID || !rec.stopped[0].Started.Equal(want.Started) {
		t.Fatalf("stopped %+v, want %+v", rec.stopped, want)
	}
	if m.stopping || !strings.Contains(m.status, "Stopped PID 11 (OneDrive).") || m.statusWarn {
		t.Errorf("status %q warn %v stopping %v", m.status, m.statusWarn, m.stopping)
	}
}

func TestTUIRefusedRowExplainsAndOpensNoConfirmation(t *testing.T) {
	for _, c := range []struct {
		name   string
		mutate func(ps fakeProcs)
		want   string
	}{
		{"service", func(ps fakeProcs) {
			i := ps.info[10]
			i.Services = []string{"Dnscache"}
			ps.info[10] = i
		}, "Dnscache"},
		{"protected", func(ps fakeProcs) { ps.refuse[10] = winproc.ErrProtected }, "system process"},
		{"own parent", func(ps fakeProcs) { ps.refuse[10] = winproc.ErrOwnAncestor }, "one of its parents"},
		{"needs admin", func(ps fakeProcs) { ps.refuse[10] = winproc.ErrNeedsAdmin }, "administrator terminal"},
		{"session 0", func(ps fakeProcs) {
			i := ps.info[10]
			i.Session = 0
			ps.info[10] = i
		}, "system process"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("SHELLTOOLS_THEME", "dark")
			ps := procs(proc(10, "node", `C:\work`))
			c.mutate(ps)
			src := newFake(ps)
			src.addFile(root + `\a.txt`)
			src.holdFile(root+`\a.txt`, holder(10, "node.exe", started))
			rec := &recorder{}
			m := newModel(src, rec.stop, Target{Path: root, Folder: true}, env)
			m = pump(t, m, m.Init())
			if len(m.rows) != 1 {
				t.Fatalf("rows %d", len(m.rows))
			}
			m, cmd := send(t, m, press("x"))
			if m.confirm != nil || cmd != nil {
				t.Fatal("a confirmation opened")
			}
			if v := view(m); !strings.Contains(v, c.want) || !m.statusWarn {
				t.Errorf("no reason (%q) warn %v:\n%s", c.want, m.statusWarn, v)
			}
			m, _ = send(t, m, press("y"))
			if rec.pids() != "[]" || m.stopping {
				t.Error("y stopped a refused process")
			}
		})
	}
}

func TestTUIRowDisappearingClosesTheConfirmation(t *testing.T) {
	m, src, rec := tuiFixture(t)
	m, _ = send(t, m, press("down")) // node, file open
	m, _ = send(t, m, press("x"))
	if m.confirm == nil {
		t.Fatal("no confirmation")
	}
	src.holdFile(root + `\.next\trace`) // released
	m = tick(t, m)
	if m.confirm != nil {
		t.Fatal("the confirmation stayed open for a row that is gone")
	}
	if !strings.Contains(view(m), "PID 10 (node) no longer holds this path.") {
		t.Errorf("no explanation:\n%s", view(m))
	}
	m, _ = send(t, m, press("y"))
	if rec.pids() != "[]" || m.stopping {
		t.Error("y after the close stopped something")
	}
}

func TestTUIRowDisappearingClosesTheDetails(t *testing.T) {
	m, src, _ := tuiFixture(t)
	m, _ = send(t, m, press("down"))
	m, _ = send(t, m, press("down"))
	m, _ = send(t, m, press("enter")) // OneDrive
	if m.details == nil {
		t.Fatal("no details")
	}
	src.holdFile(root + `\package-lock.json`)
	m = tick(t, m)
	if m.details != nil || !strings.Contains(view(m), "PID 11 (OneDrive) no longer holds this path.") {
		t.Errorf("details %v:\n%s", m.details, view(m))
	}
}

func TestTUISelectionFollowsTheProcess(t *testing.T) {
	m, src, _ := tuiFixture(t)
	m, _ = send(t, m, press("down"))
	m, _ = send(t, m, press("down")) // OneDrive
	src.holdFile(root+`\a.txt`, holder(12, "alpha.exe", started))
	src.ps.(fakeProcs).info[12] = proc(12, "alpha", "")
	m, c := send(t, m, press("r"))
	m = pump(t, m, c)
	if rowPIDs(m) != "12/file 10/work 10/file 11/file" || m.rows[m.sel].PID != 11 {
		t.Fatalf("rows %s selected %d", rowPIDs(m), m.rows[m.sel].PID)
	}
	if !strings.Contains(view(m), ">11 ") {
		t.Errorf("marker not on OneDrive:\n%s", view(m))
	}
	// When the selected row goes, the nearest one is selected.
	src.holdFile(root + `\package-lock.json`)
	m = tick(t, m)
	if len(m.rows) != 3 || m.rows[m.sel].PID != 10 {
		t.Errorf("rows %s selected %d/%s", rowPIDs(m), m.rows[m.sel].PID, m.rows[m.sel].How)
	}
}

func TestTUIStoppedProcessIsNotBroughtBackByTheScan(t *testing.T) {
	m, src, rec := tuiFixture(t)
	m, _ = send(t, m, press("down"))
	m, _ = send(t, m, press("x"))
	m, cmd := send(t, m, press("y"))
	m = pump(t, m, cmd)
	if len(rec.stopped) != 1 || strings.Contains(rowPIDs(m), "10/") {
		t.Fatalf("stopped %s rows %s", rec.pids(), rowPIDs(m))
	}
	// A scan that started before the stop reports it again, and so does a recheck.
	n10, _ := src.ps.Lookup(10)
	again := Finding{Proc: n10, How: FileOpen, Path: root + `\.next\trace`}
	m.scanning = true
	m, _ = send(t, m, scanMsg{seq: m.scanSeq, ev: Event{Found: []Finding{again}}})
	m, _ = send(t, m, recheckMsg{seq: m.recheckSeq, r: Recheck{Now: []Finding{again}}})
	if strings.Contains(rowPIDs(m), "10/") {
		t.Fatalf("the stopped process is back: %s", rowPIDs(m))
	}
	m.cancel()
}

func TestTUIAProcessThatEndedIsNotBroughtBack(t *testing.T) {
	m, _, rec := tuiFixture(t)
	rec.errFor = map[uint32]error{10: winproc.ErrGone}
	m, _ = send(t, m, press("x"))
	m, cmd := send(t, m, press("y"))
	m = pump(t, m, cmd)
	if !strings.Contains(m.status, "PID 10 (node) had already ended.") || strings.Contains(m.status, "Stopped") || m.statusWarn {
		t.Errorf("status %q", m.status)
	}
	if strings.Contains(rowPIDs(m), "10/") {
		t.Errorf("rows %s", rowPIDs(m))
	}
}

func TestTUIStopStartsAFreshRecheckAndDropsOlderOnes(t *testing.T) {
	m, _, _ := tuiFixture(t)
	m, _ = send(t, m, tickMsg{}) // a recheck is running
	old := m.recheckSeq
	m, _ = send(t, m, press("x"))
	m, cmd := send(t, m, press("y"))
	m, c2 := send(t, m, cmd())
	if m.recheckSeq == old || c2 == nil || !m.rechecking {
		t.Fatalf("no fresh recheck: seq %d -> %d", old, m.recheckSeq)
	}
	m, _ = send(t, m, recheckMsg{seq: old, r: Recheck{Gone: true}})
	if m.targetGone {
		t.Error("the recheck from before the stop was applied")
	}
}

func TestTUIFailedRecheckKeepsRowsAndShowsError(t *testing.T) {
	m, src, _ := tuiFixture(t)
	src.mu.Lock()
	src.psErr = errors.New("snapshot exploded")
	src.mu.Unlock()
	m = tick(t, m)
	v := view(m)
	if len(m.rows) != 3 || !strings.Contains(v, "package-lock.json") || !strings.Contains(v, "Could not refresh: ") || !strings.Contains(v, "snapshot exploded") {
		t.Errorf("rows %d:\n%s", len(m.rows), v)
	}
	src.mu.Lock()
	src.psErr = nil
	src.mu.Unlock()
	m = tick(t, m)
	if strings.Contains(view(m), "exploded") {
		t.Error("the error stayed after a good recheck")
	}
}

func TestTUIFailedScanKeepsRowsAndShowsError(t *testing.T) {
	m, _, _ := tuiFixture(t)
	m.scanning = true
	m, _ = send(t, m, scanMsg{seq: m.scanSeq, ev: Event{Done: true, Err: errors.New("lookup died")}})
	if len(m.rows) != 3 || !strings.Contains(view(m), "lookup died") || strings.Contains(view(m), "checked 3 files") {
		t.Errorf("rows %d:\n%s", len(m.rows), view(m))
	}
}

func TestTUINotLiveWhenRechecksHang(t *testing.T) {
	m, _, _ := tuiFixture(t)
	clock := time.Now()
	m.now = func() time.Time { return clock }
	m.lastOK = clock
	if v := view(m); !strings.Contains(v, "live") || strings.Contains(v, "not live") {
		t.Fatalf("not live too early:\n%s", v)
	}
	clock = clock.Add(11 * time.Second) // no recheck has finished for 11 seconds
	m, _ = send(t, m, tickMsg{})
	if v := view(m); !strings.Contains(v, "not live") {
		t.Fatalf("a hung recheck is not visible:\n%s", v)
	}
	// A narrow window keeps the part that matters.
	m, _ = send(t, m, tea.WindowSizeMsg{Width: 40, Height: 20})
	if v := strings.Split(view(m), "\n")[0]; !strings.Contains(v, "not live") {
		t.Errorf("header at 40 columns: %q", v)
	}
	m, _ = send(t, m, recheckMsg{seq: m.recheckSeq, r: Recheck{Now: m.all, Old: m.all}})
	if v := view(m); strings.Contains(v, "not live") {
		t.Errorf("still not live after a recheck finished:\n%s", v)
	}
	// A failed recheck does not make it live.
	clock = clock.Add(11 * time.Second)
	m.rechecking = true
	m, _ = send(t, m, recheckMsg{seq: m.recheckSeq, err: errors.New("x")})
	if v := view(m); !strings.Contains(v, "not live") {
		t.Errorf("a failed recheck counts as live:\n%s", v)
	}
}

func TestTUISlowScanGetsANote(t *testing.T) {
	t.Setenv("SHELLTOOLS_THEME", "dark")
	m := newModel(newFake(scanProcs()), nil, Target{Path: root, Folder: true}, env)
	clock := time.Now()
	m.now = func() time.Time { return clock }
	m.scanStarted = clock
	if strings.Contains(view(m), "several minutes") {
		t.Error("the note came at once")
	}
	clock = clock.Add(11 * time.Second)
	if !strings.Contains(view(m), "The first scan of a big folder can take several minutes.") {
		t.Errorf("no note after 11 seconds:\n%s", view(m))
	}
	m.cancel()
}

func TestTUIAStuckScanIsSaidAfter30Seconds(t *testing.T) {
	t.Setenv("SHELLTOOLS_THEME", "dark")
	src := newFake(scanProcs())
	for _, p := range fileNames(250) {
		src.addFile(p)
	}
	m := newModel(src, nil, Target{Path: root, Folder: true}, env)
	clock := time.Now()
	m.now = func() time.Time { return clock }
	m.scanStarted, m.lastBatch = clock, clock
	const msg = "No answer from Windows for 30 seconds. The scan may be stuck."
	m, _ = send(t, m, m.scanCmd()()) // the listing
	clock = clock.Add(29 * time.Second)
	if strings.Contains(view(m), msg) {
		t.Fatal("said stuck after 29 seconds")
	}
	clock = clock.Add(2 * time.Second) // 31 seconds with no batch
	if v := view(m); !strings.Contains(v, msg) || strings.Contains(v, "several minutes") {
		t.Fatalf("not said after 31 seconds:\n%s", v)
	}
	// A batch finishes: it is not stuck.
	m, _ = send(t, m, m.scanCmd()())
	if strings.Contains(view(m), msg) {
		t.Error("still said after a batch finished")
	}
	// And it comes back when no more finish.
	clock = clock.Add(31 * time.Second)
	if !strings.Contains(view(m), msg) {
		t.Error("not said the second time")
	}
	// A scan that is over is not stuck.
	m.scanning, m.scanDone = false, true
	if strings.Contains(view(m), msg) {
		t.Error("said for a scan that is over")
	}
	m.cancel()
}

func emptyFixture(t *testing.T, tgt Target, mutate func(*fakeSource)) model {
	t.Helper()
	t.Setenv("SHELLTOOLS_THEME", "dark")
	src := newFake(scanProcs())
	src.addFile(root + `\a.txt`)
	if mutate != nil {
		mutate(src)
	}
	m := newModel(src, nil, tgt, env)
	m, _ = send(t, m, tea.WindowSizeMsg{Width: 120, Height: 30})
	return pump(t, m, m.Init())
}

func TestTUINothingFoundMentionsSkippedProcesses(t *testing.T) {
	m := emptyFixture(t, Target{Path: root, Folder: true}, func(f *fakeSource) {
		for _, pid := range []uint32{20, 21, 22} {
			in := proc(pid, "svc", "")
			in.NeedsAdmin = true
			f.ps.(fakeProcs).info[pid] = in
		}
	})
	v := view(m)
	if !strings.Contains(v, "Nothing found holding this path.") || !strings.Contains(v, "3 processes could not be checked for their working folder (needs admin).") {
		t.Errorf("view:\n%s", v)
	}
	if strings.Contains(v, "free") {
		t.Errorf("the screen claims the path is free:\n%s", v)
	}
}

func TestTUINothingFoundNotes(t *testing.T) {
	const (
		skipped = "could not be checked for their working folder (needs admin)."
		online  = "not checked, because that could download them."
		unread  = "could not be read."
		capped  = "Stopped at 50,000 files. The rest were not checked."
		watcher = "A program holding only the folder itself, such as a file watcher, is not found."
		nothing = "Nothing found holding this path."
	)
	folder := Target{Path: root, Folder: true}
	cases := []struct {
		name string
		tgt  Target
		set  func(m *model)
		want []string
		not  []string
	}{
		{"none", folder, func(m *model) {}, []string{nothing, watcher}, []string{"needs admin", "online-only", "could not be read", "Stopped at"}},
		{"skipped", folder, func(m *model) { m.skipped = 134 }, []string{"134 processes " + skipped}, []string{"online-only", "could not be read", "Stopped at"}},
		{"one skipped", folder, func(m *model) { m.skipped = 1 }, []string{"1 process " + skipped}, nil},
		{"online-only", folder, func(m *model) { m.counts.OnlineOnly = 12 }, []string{"12 online-only files were " + online}, []string{"needs admin", "could not be read"}},
		{"one online-only", folder, func(m *model) { m.counts.OnlineOnly = 1 }, []string{"1 online-only file was " + online}, nil},
		{"unreadable", folder, func(m *model) { m.counts.Unreadable = 3 }, []string{"3 files or folders " + unread}, []string{"needs admin", "online-only"}},
		{"capped", folder, func(m *model) { m.counts.Capped = true }, []string{capped}, []string{"needs admin", "could not be read"}},
		{"a file has no watcher note", Target{Path: root + `\a.txt`}, func(m *model) {}, []string{nothing}, []string{"file watcher"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := emptyFixture(t, c.tgt, nil)
			m.counts = Counts{}
			m.skipped = 0
			c.set(&m)
			v := view(m)
			for _, w := range c.want {
				if !strings.Contains(v, w) {
					t.Errorf("lacks %q:\n%s", w, v)
				}
			}
			for _, w := range c.not {
				if strings.Contains(v, w) {
					t.Errorf("has %q although it does not apply:\n%s", w, v)
				}
			}
		})
	}
}

func TestTUIAFileThatCouldNotBeCheckedIsNotNothingFound(t *testing.T) {
	file := root + `\locked.txt`
	m := emptyFixture(t, Target{Path: file}, func(f *fakeSource) { f.denied[lc(file)] = true })
	v := view(m)
	if !strings.Contains(v, "This file could not be checked: ") || !strings.Contains(v, "Access is denied") {
		t.Errorf("no reason:\n%s", v)
	}
	for _, bad := range []string{"Nothing found", "checked 1 file", "free"} {
		if strings.Contains(v, bad) {
			t.Errorf("says %q although nothing was checked:\n%s", bad, v)
		}
	}
	if !strings.Contains(strings.Split(v, "\n")[0], "not checked") {
		t.Errorf("header: %q", strings.Split(v, "\n")[0])
	}
}

func TestTUIAFolderWhereNoFileCouldBeCheckedIsNotNothingFound(t *testing.T) {
	m := emptyFixture(t, Target{Path: root, Folder: true}, func(f *fakeSource) { f.denied[lc(root+`\a.txt`)] = true })
	v := view(m)
	if !strings.Contains(v, "No file in this folder could be checked: ") || strings.Contains(v, "Nothing found") || strings.Contains(v, "checked 1 file") {
		t.Errorf("view:\n%s", v)
	}
	// With one file that could be checked, it is the ordinary answer plus the note.
	m = emptyFixture(t, Target{Path: root, Folder: true}, func(f *fakeSource) {
		f.denied[lc(root+`\a.txt`)] = true
		f.addFile(root + `\b.txt`)
	})
	v = view(m)
	if !strings.Contains(v, "Nothing found in the files that could be checked.") || strings.Contains(v, "Nothing found holding this path.") || !strings.Contains(v, "1 file or folder could not be read.") || strings.Contains(v, "No file in this folder") {
		t.Errorf("view:\n%s", v)
	}
}

func TestTUICountsOnlyTheFilesThatWereVerified(t *testing.T) {
	m := emptyFixture(t, Target{Path: root, Folder: true}, func(f *fakeSource) {
		for _, n := range []string{"b", "c", "d"} {
			f.addFile(root + `\` + n + `.txt`)
			f.denied[lc(root+`\`+n+`.txt`)] = true
		}
	})
	v := view(m)
	if !strings.Contains(strings.Split(v, "\n")[0], "checked 1 of 4 files") {
		t.Errorf("header: %q", strings.Split(v, "\n")[0])
	}
	if !strings.Contains(v, "Nothing found in the files that could be checked.") || strings.Contains(v, "Nothing found holding this path.") {
		t.Errorf("headline:\n%s", v)
	}
	if !strings.Contains(v, "3 files or folders could not be read.") {
		t.Errorf("note:\n%s", v)
	}
	// Once something was shown, and is gone, the same care.
	m.hadRows = true
	if v := view(m); !strings.Contains(v, "Nothing found in the files that could be checked any more. Press r to scan again.") {
		t.Errorf("any more:\n%s", v)
	}
	// And a file that went online-only after the listing is not counted as checked either.
	late := emptyFixture(t, Target{Path: root, Folder: true}, func(f *fakeSource) {
		f.addFile(root + `\b.txt`)
		f.online[lc(root+`\b.txt`)] = true
	})
	if h := strings.Split(view(late), "\n")[0]; !strings.Contains(h, "checked 1 of 2 files") {
		t.Errorf("header with a late online-only file: %q", h)
	}
}

func TestTUIRowsAreShownEvenWhenNoFileCouldBeChecked(t *testing.T) {
	// A working folder is found by another method, so there are rows, and the screen still says what was not checked.
	ps := procs(proc(10, "node", root))
	m := emptyFixture(t, Target{Path: root, Folder: true}, func(f *fakeSource) {
		f.ps = ps
		f.denied[lc(root+`\a.txt`)] = true
	})
	v := view(m)
	if len(m.rows) != 1 || !strings.Contains(v, "No file in this folder could be checked") || strings.Contains(v, "checked 1 file") {
		t.Errorf("view:\n%s", v)
	}
}

func TestTUINothingFoundAnyMoreAndWhileScanning(t *testing.T) {
	m, src, _ := tuiFixture(t)
	src.holdFile(root + `\.next\trace`)
	src.holdFile(root + `\package-lock.json`)
	src.ps.(fakeProcs).info[10] = proc(10, "node", `C:\work`) // node's working folder leaves too
	m = tick(t, m)
	if len(m.rows) != 0 || !strings.Contains(view(m), "Nothing found holding this path any more. Press r to scan again.") {
		t.Errorf("rows %d:\n%s", len(m.rows), view(m))
	}
	n := emptyFixture(t, Target{Path: root, Folder: true}, nil)
	n.scanning, n.scanDone = true, false
	if !strings.Contains(view(n), "Nothing found so far. Still scanning.") {
		t.Errorf("while scanning:\n%s", view(n))
	}
}

func TestTUIPathGone(t *testing.T) {
	m, src, _ := tuiFixture(t)
	src.mu.Lock()
	src.gone = true
	src.mu.Unlock()
	m = tick(t, m)
	if len(m.rows) != 0 || !strings.Contains(view(m), "This path no longer exists.") {
		t.Errorf("rows %d:\n%s", len(m.rows), view(m))
	}
}

func TestTUIOnlineOnlyFileIsSaidNotChecked(t *testing.T) {
	m := emptyFixture(t, Target{Path: root + `\cloud.txt`, OnlineOnly: true}, nil)
	if v := view(m); !strings.Contains(v, "This file is online-only, so it was not checked.") || strings.Contains(v, "Nothing found holding") {
		t.Errorf("view:\n%s", v)
	}
	if m.src.(*fakeSource).callCount() != 0 {
		t.Error("asked about an online-only file")
	}
	m = emptyFixture(t, Target{Path: root, Folder: true, OnlineOnly: true}, nil)
	if v := view(m); !strings.Contains(v, "This folder is online-only, so it was not checked.") {
		t.Errorf("view:\n%s", v)
	}
}

// ---- stopping and quitting ----

func stoppingFixture(t *testing.T) (model, tea.Cmd) {
	t.Helper()
	m, _, _ := tuiFixture(t)
	m, _ = send(t, m, press("down"))
	m, _ = send(t, m, press("x"))
	m, cmd := send(t, m, press("y"))
	if !m.stopping || cmd == nil {
		t.Fatal("stop did not start")
	}
	return m, cmd
}

func TestTUIQAndFirstCtrlCDuringAStopOnlyWarn(t *testing.T) {
	m, _ := stoppingFixture(t)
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
		t.Error("not stopping")
	}
	// x does nothing during a stop, and rechecks go on.
	m, c := send(t, m, press("x"))
	if m.confirm != nil || c != nil {
		t.Error("x during a stop did something")
	}
	m, c = send(t, m, tickMsg{})
	if c == nil || !m.rechecking {
		t.Error("rechecks stopped during a stop")
	}
}

func TestTUIQDoesNotCountAsTheSecondCtrlC(t *testing.T) {
	m, _ := stoppingFixture(t)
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

func TestTUISecondCtrlCQuitsWithADialogOpen(t *testing.T) {
	m, _ := stoppingFixture(t)
	// A dialog open while a stop runs is not reachable today; it must not trap Ctrl+C if it ever is.
	r := m.rows[0]
	m.confirm = &confirmState{shown: shown{row: keyOfRow(r), id: r.id, name: r.Process}}
	m, c := send(t, m, ctrlC)
	if quits(c) || m.confirm == nil {
		t.Fatal("first Ctrl+C quit or closed the dialog")
	}
	m, c = send(t, m, ctrlC)
	if !quits(c) || !m.stopping {
		t.Fatal("second Ctrl+C did not quit with a dialog open")
	}
	if m.base.Err() == nil {
		t.Error("quitting left the scans running")
	}
}

func TestTUICtrlCCountStartsAgainForEachStop(t *testing.T) {
	m, cmd := stoppingFixture(t)
	m, _ = send(t, m, ctrlC) // first press of stop 1
	m = pump(t, m, cmd)      // stop 1 ends
	if m.stopping {
		t.Fatal("stop 1 still running")
	}
	m, _ = send(t, m, press("up"))
	m, _ = send(t, m, press("x"))
	m, cmd2 := send(t, m, press("y"))
	if !m.stopping || cmd2 == nil {
		t.Fatalf("stop 2 did not start: %q", m.status)
	}
	var c tea.Cmd
	m, c = send(t, m, ctrlC)
	if quits(c) {
		t.Fatal("the first Ctrl+C of stop 2 quit: the count was not reset")
	}
	if _, c = send(t, m, ctrlC); !quits(c) {
		t.Fatal("the second Ctrl+C of stop 2 did not quit")
	}
}

func TestTUICtrlCQuitsNormallyOnceTheStopIsDone(t *testing.T) {
	m, cmd := stoppingFixture(t)
	m, _ = send(t, m, ctrlC)
	m = pump(t, m, cmd)
	m, c := send(t, m, ctrlC)
	if !quits(c) || m.stopping {
		t.Fatalf("quit %v stopping %v", quits(c), m.stopping)
	}
}

func TestTUIQuitsAtOnceDuringAScan(t *testing.T) {
	t.Setenv("SHELLTOOLS_THEME", "dark")
	for _, k := range []tea.KeyPressMsg{press("q"), ctrlC} {
		m := newModel(newFake(scanProcs()), nil, Target{Path: root, Folder: true}, env)
		if !m.scanning || !m.rechecking {
			t.Fatal("not scanning")
		}
		m, c := send(t, m, k)
		if !quits(c) {
			t.Errorf("%q did not quit during a scan", k.String())
		}
		if m.base.Err() == nil {
			t.Errorf("%q: the scan was not cancelled", k.String())
		}
	}
}

// ---- layout ----

func TestTUIViewFitsEveryWidthAndCleansText(t *testing.T) {
	t.Setenv("SHELLTOOLS_THEME", "dark")
	evilName := "node\x1b]0;pwned\x07"
	evilPath := root + "\\\x1b[2J" + strings.Repeat("日本語", 12) + "\\file.txt"
	ps := procs(proc(10, evilName, "C:\\p\\\x1b[2J"+strings.Repeat("深", 30)))
	i := ps.info[10]
	i.CommandLine = "node \x1b]0;pwned\x07 --very-long-argument-" + strings.Repeat("x", 300)
	i.Path = `C:\x\` + strings.Repeat("long-", 40) + "\x1b[2Jnode.exe"
	ps.info[10] = i
	src := newFake(ps)
	src.addFile(evilPath)
	for n := 0; n < 5; n++ {
		p := fmt.Sprintf(`%s\sub\more%d.txt`, root, n)
		src.addFile(p)
		src.holdFile(p, holder(10, "node.exe", started))
	}
	src.holdFile(evilPath, holder(10, "node.exe", started))
	m := newModel(src, nil, Target{Path: root, Folder: true}, env)
	m = pump(t, m, m.Init())
	if len(m.rows) == 0 {
		t.Fatal("no rows")
	}
	for _, size := range [][2]int{{20, 8}, {40, 10}, {60, 12}, {80, 24}, {140, 40}} {
		m, _ = send(t, m, tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		views := []string{view(m)}
		m2, _ := send(t, m, press("enter"))
		views = append(views, view(m2))
		m3, _ := send(t, m, press("?"))
		views = append(views, view(m3))
		m4, _ := send(t, m, press("x"))
		views = append(views, view(m4))
		m5 := m
		m5.rows, m5.all = nil, nil
		m5.skipped = 99
		views = append(views, view(m5))
		for _, v := range views {
			if strings.Contains(v, "\x07") || strings.Contains(v, "[2J") || strings.Contains(v, "]0;") {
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
	m.cancel()
}

func TestTUIColumnsDropInOrder(t *testing.T) {
	m, _, _ := tuiFixture(t)
	has := func(w int) (pid, how bool) {
		m2, _ := send(t, m, tea.WindowSizeMsg{Width: w, Height: 20})
		head := strings.Split(view(m2), "\n")[1]
		if !strings.Contains(head, "PROCESS") || !strings.Contains(head, "WHERE") {
			t.Errorf("%d: PROCESS or WHERE dropped: %q", w, head)
		}
		return strings.Contains(head, "PID"), strings.Contains(head, "HOW")
	}
	for _, c := range []struct {
		w        int
		pid, how bool
	}{{140, true, true}, {80, true, true}, {60, true, true}, {59, false, true}, {50, false, true}, {49, false, false}, {30, false, false}} {
		if pid, how := has(c.w); pid != c.pid || how != c.how {
			t.Errorf("width %d: PID %v HOW %v, want %v %v", c.w, pid, how, c.pid, c.how)
		}
	}
}

func TestTUIMoreFilesInOneRowAreCounted(t *testing.T) {
	m, src, _ := tuiFixture(t)
	for i := 0; i < 3; i++ {
		p := fmt.Sprintf(`%s\.next\x%d`, root, i)
		src.addFile(p)
		src.holdFile(p, holder(10, "node.exe", started))
	}
	m, c := send(t, m, press("r"))
	m = pump(t, m, c)
	if v := view(m); !strings.Contains(v, `.next\trace  (+3 more)`) {
		t.Errorf("no count:\n%s", v)
	}
}

func TestTUIShortcutsWorkWithCapsLock(t *testing.T) {
	both := tea.ModCapsLock | tea.ModNumLock
	m, _, rec := tuiFixture(t)
	if _, c := send(t, m, lockPress('q', tea.ModCapsLock)); !quits(c) {
		t.Fatal("Caps Lock Q did not quit")
	}
	m, _ = send(t, m, tea.KeyPressMsg{Code: tea.KeyDown, Mod: both})
	if m.sel != 1 {
		t.Errorf("Down with locks: %d", m.sel)
	}
	m, _ = send(t, m, lockPress('k', both))
	if m.sel != 0 {
		t.Errorf("K with locks: %d", m.sel)
	}
	m, _ = send(t, m, lockPress('x', tea.ModCapsLock))
	if m.confirm == nil {
		t.Fatal("Caps Lock X did not open the confirmation")
	}
	m, cmd := send(t, m, lockPress('y', tea.ModCapsLock))
	if cmd == nil || !m.stopping {
		t.Fatal("Caps Lock Y did not confirm")
	}
	m = pump(t, m, cmd)
	if rec.pids() != "[10]" {
		t.Errorf("stopped %s", rec.pids())
	}
	// Enter still never confirms, with the lock on, and Ctrl+Y and Alt+Y do not either.
	m, _ = send(t, m, press("x"))
	m, c := send(t, m, tea.KeyPressMsg{Code: tea.KeyEnter, Mod: both})
	if m.confirm != nil || m.stopping || c != nil {
		t.Error("Enter with Caps Lock confirmed")
	}
	m, _ = send(t, m, press("x"))
	for _, k := range []tea.KeyPressMsg{
		{Code: 'y', Mod: tea.ModCtrl | tea.ModCapsLock},
		{Code: 'y', ShiftedCode: 'Y', Text: "Y", Mod: tea.ModAlt | tea.ModCapsLock},
	} {
		var c tea.Cmd
		m, c = send(t, m, k)
		if c != nil || m.stopping || m.confirm == nil {
			t.Fatalf("%v confirmed or closed", k.String())
		}
	}
	// And r, with the lock on, scans again.
	m.confirm = nil
	if _, c := send(t, m, lockPress('r', both)); c == nil {
		t.Error("Caps Lock R did not scan again")
	}
}

// ---- finishTUI ----

func TestFinishTUI(t *testing.T) {
	newApp := func() (app, *strings.Builder) {
		var errb strings.Builder
		return app{out: io.Discard, err: &errb}, &errb
	}
	stopping := func(msg *stopDoneMsg) model {
		rec := &stopRecord{}
		if msg != nil {
			rec.set(*msg)
		}
		return model{stopping: true, stopName: "node", stopID: winproc.ID{PID: 21840}, t: Target{Path: `C:\path`}, record: rec}
	}
	t.Run("no stop running", func(t *testing.T) {
		for _, err := range []error{nil, tea.ErrProgramKilled, fmt.Errorf("%w: %w", tea.ErrProgramKilled, tea.ErrInterrupted)} {
			a, errb := newApp()
			if code := finishTUI(a, model{}, err); code != 0 || errb.Len() != 0 {
				t.Errorf("err %v: exit %d stderr %q", err, code, errb)
			}
		}
		a, errb := newApp()
		if code := finishTUI(a, nil, nil); code != 0 {
			t.Errorf("no model: exit %d", code)
		}
		if code := finishTUI(a, model{}, errors.New("no terminal")); code != 1 || !strings.Contains(errb.String(), "no terminal") {
			t.Errorf("real error: exit %d stderr %q", code, errb)
		}
	})
	for _, c := range []struct {
		name string
		err  error
		code int
		want string
	}{
		{"result: stopped", nil, 0, "Stopped PID 21840 (node)."},
		{"result: already ended", winproc.ErrGone, 0, "PID 21840 (node) had already ended."},
		{"result: failed", errors.New("boom"), 1, "Could not stop PID 21840 (node): boom"},
		{"result: needs admin", winproc.ErrNeedsAdmin, 1, "administrator terminal"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, errb := newApp()
			m := stopping(&stopDoneMsg{name: "node", id: winproc.ID{PID: 21840}, err: c.err})
			code := finishTUI(a, m, nil)
			e := errb.String()
			if code != c.code || !strings.Contains(e, c.want) || strings.Contains(e, "had not finished") || strings.Count(e, "\n") != 1 {
				t.Errorf("exit %d stderr %q", code, e)
			}
		})
	}
	t.Run("no result", func(t *testing.T) {
		a, errb := newApp()
		code := finishTUI(a, stopping(nil), nil)
		want := `lockhound: you quit, but the stop of PID 21840 (node) had not finished, so it may not have worked. Check with: lockhound 'C:\path'` + "\n"
		if code != 1 || errb.String() != want {
			t.Errorf("exit %d stderr %q", code, errb)
		}
	})
	t.Run("an error and an unfinished stop", func(t *testing.T) {
		a, errb := newApp()
		code := finishTUI(a, stopping(nil), errors.New("write failed"))
		if e := errb.String(); code != 1 || !strings.Contains(e, "write failed") || !strings.Contains(e, "had not finished") {
			t.Errorf("exit %d stderr %q", code, e)
		}
	})
	t.Run("a hung second stop after a finished first", func(t *testing.T) {
		m, _, _ := tuiFixture(t)
		m, _ = send(t, m, press("down"))
		m, _ = send(t, m, press("x"))
		m, cmd := send(t, m, press("y"))
		m = pump(t, m, cmd) // stop 1 finishes and is delivered
		if m.stopping || !strings.Contains(m.status, "Stopped PID 10 (node).") {
			t.Fatalf("stop 1: stopping %v status %q", m.stopping, m.status)
		}
		m, _ = send(t, m, press("down")) // OneDrive
		m, _ = send(t, m, press("x"))
		m, cmd2 := send(t, m, press("y"))
		if !m.stopping || cmd2 == nil {
			t.Fatalf("stop 2 did not start: %q", m.status)
		}
		// Stop 2 hangs: its command never returns. Quit with two Ctrl+C.
		m, _ = send(t, m, ctrlC)
		m, c := send(t, m, ctrlC)
		if !quits(c) {
			t.Fatal("second Ctrl+C did not quit")
		}
		a, errb := newApp()
		code := finishTUI(a, m, nil)
		e := errb.String()
		if code != 1 || !strings.Contains(e, "had not finished") || !strings.Contains(e, "PID 11 (OneDrive)") || strings.Contains(e, "Stopped") || strings.Contains(e, "node") {
			t.Errorf("exit %d stderr %q", code, e)
		}
	})
}

func TestFinishTUIPrintsTheResultWhenItArrivedJustBeforeTheQuit(t *testing.T) {
	m, _, _ := tuiFixture(t)
	m, _ = send(t, m, press("x"))
	m, cmd := send(t, m, press("y"))
	cmd() // the stop finishes; its message is never delivered
	m, _ = send(t, m, ctrlC)
	m, c := send(t, m, ctrlC)
	if !quits(c) || !m.stopping {
		t.Fatalf("quit %v stopping %v", quits(c), m.stopping)
	}
	var errb strings.Builder
	code := finishTUI(app{out: io.Discard, err: &errb}, m, nil)
	if e := errb.String(); code != 0 || !strings.Contains(e, "Stopped PID 10 (node).") || strings.Contains(e, "had not finished") {
		t.Errorf("exit %d stderr %q", code, e)
	}
}

func TestFinishTUIHintSurvivesPastingIntoPowerShell(t *testing.T) {
	for path, want := range map[string]string{
		`C:\it's here`:      `lockhound 'C:\it''s here'`,
		`C:\$HOME\"a" b`:    `lockhound 'C:\$HOME\"a" b'`,
		`C:\x` + "\x1b[2Jy": `lockhound 'C:\xy'`,
		`C:\a;b&c`:          `lockhound 'C:\a;b&c'`,
		// PowerShell ends a single-quoted string at any of its five quote characters.
		"C:\\x\u2019;calc;\u2019":    "lockhound 'C:\\x\u2019\u2019;calc;\u2019\u2019'",
		"C:\\a\u2018b\u201ac\u201bd": "lockhound 'C:\\a\u2018\u2018b\u201a\u201ac\u201b\u201bd'",
	} {
		m := model{stopping: true, stopName: "node", stopID: winproc.ID{PID: 1}, t: Target{Path: path}, record: &stopRecord{}}
		var errb strings.Builder
		finishTUI(app{out: io.Discard, err: &errb}, m, nil)
		if e := errb.String(); !strings.Contains(e, "Check with: "+want+"\n") || strings.Contains(e, "\x1b") {
			t.Errorf("path %q: stderr %q, want %q", path, e, want)
		}
	}
}

func TestRunTUIWithoutATerminalRefuses(t *testing.T) {
	var errb strings.Builder
	a := app{err: &errb, interactive: func() bool { return false }}
	if code := runTUI(a, Target{Path: root}); code != 2 || !strings.Contains(errb.String(), "needs a terminal") {
		t.Errorf("exit %d stderr %q", code, errb.String())
	}
}

// ---- real programs, with fake input and output ----

type probeMsg struct{}

// watch records the newest model the program has, through a filter.
type watch struct {
	mu   sync.Mutex
	last model
	seen bool
}

func (w *watch) filter(m tea.Model, msg tea.Msg) tea.Msg {
	if mm, ok := m.(model); ok {
		w.mu.Lock()
		w.last, w.seen = mm, true
		w.mu.Unlock()
	}
	return msg
}

func (w *watch) get() (model, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.last, w.seen
}

type runResult struct {
	m   tea.Model
	err error
}

// startRealProgram runs a real tea.Program with no terminal. A goroutine sends
// probes, so the filter sees the newest state often. The returned channel
// yields what Run returned.
func startRealProgram(t *testing.T, m model) (*tea.Program, *watch, <-chan runResult) {
	t.Helper()
	w := &watch{}
	pr, pw := io.Pipe()
	p := tea.NewProgram(m, tea.WithInput(pr), tea.WithOutput(io.Discard), tea.WithoutSignalHandler(), tea.WithFilter(w.filter))
	ch := make(chan runResult, 1)
	returned := make(chan struct{})
	go func() {
		fm, err := p.Run()
		ch <- runResult{fm, err}
		close(returned)
	}()
	stopProbes := make(chan struct{})
	go func() {
		for {
			select {
			case <-stopProbes:
				return
			case <-time.After(20 * time.Millisecond):
				p.Send(probeMsg{})
			}
		}
	}()
	t.Cleanup(func() {
		close(stopProbes)
		p.Quit()
		pw.Close()
		select {
		case <-returned:
		case <-time.After(5 * time.Second):
			t.Error("program did not return")
		}
	})
	p.Send(tea.WindowSizeMsg{Width: 100, Height: 24})
	return p, w, ch
}

func waitFor(t *testing.T, what string, within time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func waitRun(t *testing.T, ch <-chan runResult, what string) runResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatalf("Run did not return %s", what)
	}
	return runResult{}
}

// startBlockedStop runs a real program on the fixture and starts a stop that
// blocks until the test ends.
func startBlockedStop(t *testing.T) (*tea.Program, <-chan runResult) {
	t.Helper()
	fx, _, _ := tuiFixture(t) // only for its source and target: the program starts from scratch
	hang, running := make(chan struct{}), make(chan struct{})
	var once sync.Once
	m := newModel(fx.src, func(winproc.ID) error {
		once.Do(func() { close(running) })
		<-hang
		return nil
	}, fx.t, env)
	p, w, ch := startRealProgram(t, m)
	t.Cleanup(func() { close(hang) }) // runs before the cleanup that waits for the program
	waitFor(t, "the rows", 5*time.Second, func() bool { cur, ok := w.get(); return ok && len(cur.rows) == 3 })
	p.Send(press("x"))
	p.Send(press("y"))
	select {
	case <-running:
	case <-time.After(5 * time.Second):
		t.Fatal("the stop did not start")
	}
	return p, ch
}

func TestRealProgramTwoCtrlCQuitsWhileTheStopIsBlocked(t *testing.T) {
	p, ch := startBlockedStop(t)
	p.Send(ctrlC)
	p.Send(ctrlC)
	r := waitRun(t, ch, "after two Ctrl+C while the stop was blocked")
	var errb strings.Builder
	if code := finishTUI(app{out: io.Discard, err: &errb}, r.m, r.err); code != 1 {
		t.Errorf("exit %d", code)
	}
	if e := errb.String(); strings.Count(e, "\n") != 1 || !strings.Contains(e, "had not finished") || !strings.Contains(e, "PID 10 (node)") || !strings.Contains(e, `lockhound '`+root+`'`) {
		t.Errorf("stderr %q", e)
	}
}

func TestRealProgramInterruptWhileTheStopIsBlocked(t *testing.T) {
	// Ctrl+Break is not a key: Bubble Tea ends the program without Update.
	p, ch := startBlockedStop(t)
	p.Send(tea.InterruptMsg{})
	r := waitRun(t, ch, "after an interrupt while the stop was blocked")
	var errb strings.Builder
	if code := finishTUI(app{out: io.Discard, err: &errb}, r.m, r.err); code != 1 {
		t.Errorf("exit %d (Run returned %v)", code, r.err)
	}
	if e := errb.String(); strings.Count(e, "\n") != 1 || !strings.Contains(e, "had not finished") || !strings.Contains(e, `lockhound '`+root+`'`) {
		t.Errorf("stderr %q", e)
	}
}

func TestRealProgramQuitsWhileALookupIsBlocked(t *testing.T) {
	t.Setenv("SHELLTOOLS_THEME", "dark")
	src := newFake(scanProcs())
	for _, p := range fileNames(10) {
		src.addFile(p)
	}
	hang, reached := make(chan struct{}), make(chan struct{})
	var once sync.Once
	src.onHolders = func([]string) { once.Do(func() { close(reached) }); <-hang } // never returns
	t.Cleanup(func() { close(hang) })
	m := newModel(src, nil, Target{Path: root, Folder: true}, env)
	p, _, ch := startRealProgram(t, m)
	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		t.Fatal("the lookup was never asked")
	}
	p.Send(press("q")) // one key
	r := waitRun(t, ch, "after q while a lookup was blocked")
	var errb strings.Builder
	if code := finishTUI(app{out: io.Discard, err: &errb}, r.m, r.err); code != 0 || errb.Len() != 0 {
		t.Errorf("exit %d stderr %q", code, errb.String())
	}
}

func TestRealProgramClearsAReleasedLockWithin3Seconds(t *testing.T) {
	t.Setenv("SHELLTOOLS_THEME", "dark")
	old := refreshEvery
	refreshEvery = 2 * time.Second // the real pace
	t.Cleanup(func() { refreshEvery = old })

	dir := tempRoot(t)
	held := writeFile(t, filepath.Join(dir, "sub", "held.txt"))
	writeFile(t, filepath.Join(dir, "other.txt"))
	h := startHelper(t, "", held)
	tgt, err := ResolveTarget(dir)
	if err != nil {
		t.Fatal(err)
	}
	m := newModel(newWinSource(), winproc.Terminate, tgt, liveEnv())
	_, w, _ := startRealProgram(t, m)

	hasHolder := func() bool {
		cur, ok := w.get()
		if !ok {
			return false
		}
		for _, r := range cur.rows {
			if r.PID == h.pid && r.How == FileOpen {
				return true
			}
		}
		return false
	}
	waitFor(t, "the helper's row", 10*time.Second, hasHolder)
	h.release(t) // the file is closed. Nothing is pressed from here on.
	released := time.Now()
	waitFor(t, "the row to clear", 3*time.Second, func() bool { return !hasHolder() })
	t.Logf("the row cleared %v after the file was released", time.Since(released).Round(10*time.Millisecond))
	if !h.running() {
		t.Error("the helper was stopped: only its file was released")
	}
}

func TestTUIAForcedRecheckCancelsThePreviousOne(t *testing.T) {
	m, _, _ := tuiFixture(t)
	first := m.recheckCtx // that recheck has finished
	if first == nil {
		t.Fatal("no context for the first recheck")
	}
	m, _ = send(t, m, tickMsg{}) // a recheck starts, with a context of its own
	second := m.recheckCtx
	if second == first || second.Err() != nil {
		t.Fatal("the recheck did not get its own context")
	}
	if first.Err() == nil {
		t.Error("the context of the finished recheck was not released")
	}
	m, _ = send(t, m, press("x"))
	m, cmd := send(t, m, press("y")) // a stop: its recheck replaces the running one
	m, _ = send(t, m, cmd())
	if second.Err() == nil {
		t.Error("the recheck that was running was not cancelled")
	}
	if m.recheckCtx == second || m.recheckCtx.Err() != nil {
		t.Error("the new recheck has no live context of its own")
	}
	m.cancel()
	if m.recheckCtx.Err() == nil {
		t.Error("quitting does not end the recheck")
	}
}

// Restart Manager allows 64 sessions for the whole machine, and other programs
// such as installers need some. A lookup that hangs keeps its session, and
// cannot be cancelled, so no amount of rechecks may add up to more than 12.
func TestTUIHungLookupsNeverUseMoreThan12Sessions(t *testing.T) {
	t.Setenv("SHELLTOOLS_THEME", "dark")
	ps := procs(proc(10, "node", `C:\work`))
	src := newFake(ps)
	files := fileNames(900)
	for _, p := range files {
		src.addFile(p)
	}
	hang, begun := make(chan struct{}), make(chan struct{}, 1000)
	src.onHolders = func([]string) {
		begun <- struct{}{}
		<-hang // never answers
	}
	m := newModel(src, nil, Target{Path: root, Folder: true}, env)
	t.Cleanup(func() { close(hang); m.cancel() })
	// Something is known to be held in six files, so that a recheck uses its four workers.
	for i := 0; i < 6; i++ {
		f, _ := Resolve(holder(10, "node.exe", started), files[i], ps, env)
		m.all = append(m.all, f)
	}
	// The scan starts: 8 workers, all stuck.
	ev := m.scanCmd()() // the listing; the scan goes on in its own goroutine
	if _, ok := ev.(scanMsg); !ok {
		t.Fatalf("got %T", ev)
	}
	waitFor(t, "the scan's lookups", 5*time.Second, func() bool { src.mu.Lock(); defer src.mu.Unlock(); return src.inflight == scanWorkers })
	// Five rechecks, one after another, each replacing the one before, which is stuck too.
	for i := 0; i < 5; i++ {
		cmd := m.forceRecheck()
		go cmd()
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	src.mu.Lock()
	most, now := src.maxInflight, src.inflight
	src.mu.Unlock()
	if most > maxSessions || now > maxSessions {
		t.Fatalf("%d lookups at once (most %d), the limit is %d", now, most, maxSessions)
	}
	if now != maxSessions {
		t.Logf("lookups in flight: %d", now)
	}
}
