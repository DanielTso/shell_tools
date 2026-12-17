package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielTso/shell_tools/internal/winproc"
)

func TestStopStatus(t *testing.T) {
	id := winproc.ID{PID: 21840, Started: started}
	for _, c := range []struct {
		name string
		err  error
		want []string // pieces the text must contain, in order
		warn bool
	}{
		{"stopped", nil, []string{"Stopped node (PID 21840)."}, false},
		{"already ended", fmt.Errorf("%w", winproc.ErrGone), []string{"node (PID 21840) had already ended."}, false},
		{"changed", fmt.Errorf("%w (PID 21840)", winproc.ErrChanged), []string{"PID 21840 now belongs to another program. Nothing was stopped."}, true},
		{"needs admin", fmt.Errorf("%w (PID 21840)", winproc.ErrNeedsAdmin), []string{"Cannot stop node (PID 21840): ", "administrator terminal", "start lockhound there"}, true},
		{"other", errors.New("PID 21840 did not end within 3s"), []string{"Could not stop node (PID 21840): ", "did not end within 3s"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			text, warn := stopStatus(stopDoneMsg{name: "node", id: id, err: c.err})
			rest := text
			for _, w := range c.want {
				i := strings.Index(rest, w)
				if i < 0 {
					t.Fatalf("text %q lacks %q (after the part before it)", text, w)
				}
				rest = rest[i+len(w):]
			}
			if warn != c.warn {
				t.Errorf("warn %v want %v", warn, c.warn)
			}
			if strings.Contains(strings.ToLower(text), "free") || strings.Contains(strings.ToLower(text), "released") {
				t.Errorf("says the path is free: %q", text)
			}
		})
	}
}

func TestStopStatusCleansTheName(t *testing.T) {
	text, _ := stopStatus(stopDoneMsg{name: "no\x1b]0;pwned\x07de", id: winproc.ID{PID: 1}, err: errors.New("bad \x1b[2J thing")})
	if strings.ContainsAny(text, "\x1b\x07") {
		t.Errorf("escape leaked: %q", text)
	}
}

func TestRefusalText(t *testing.T) {
	row := func(err error, services ...string) Row {
		return Row{Process: "node", PID: 21840, Services: append([]string{}, services...), refused: err}
	}
	if got := refusalText(row(nil)); got != "" {
		t.Errorf("a row that may be stopped: %q", got)
	}
	for _, c := range []struct {
		name string
		row  Row
		want []string
	}{
		{"service", row(fmt.Errorf("%w: x", winproc.ErrService), "Dnscache", "Other"), []string{"node (PID 21840)", "Windows service", "Dnscache, Other", "cannot be stopped"}},
		{"protected", row(winproc.ErrProtected), []string{"node (PID 21840)", "Windows system process", "cannot be stopped"}},
		{"system", row(fmt.Errorf("%w (node, PID 21840)", errSystem)), []string{"Windows system process", "cannot be stopped"}},
		{"own parent", row(winproc.ErrOwnAncestor), []string{"this program or one of its parents", "cannot be stopped"}},
		{"needs admin", row(winproc.ErrNeedsAdmin), []string{"Cannot stop node (PID 21840)", "administrator terminal", "start lockhound there"}},
		{"gone", row(winproc.ErrGone), []string{"already ended"}},
		{"other", row(errors.New("odd")), []string{"Cannot stop node (PID 21840)", "odd"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := refusalText(c.row)
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Errorf("text %q lacks %q", got, w)
				}
			}
		})
	}
}

func TestStopRecordIsSafeAndKeepsTheNewest(t *testing.T) {
	var nilRec *stopRecord
	nilRec.set(stopDoneMsg{})
	if nilRec.get() != nil {
		t.Error("a nil record has a result")
	}
	r := &stopRecord{}
	if r.get() != nil {
		t.Error("a new record has a result")
	}
	r.set(stopDoneMsg{name: "a"})
	r.set(stopDoneMsg{name: "b"})
	if got := r.get(); got == nil || got.name != "b" {
		t.Errorf("got %+v", got)
	}
}

// liveRow scans a folder in which a helper holds one file, and returns the row.
func liveRow(t *testing.T) (Row, *liveHelper, Target, []Finding) {
	t.Helper()
	root := tempRoot(t)
	held := writeFile(t, filepath.Join(root, "held.txt"))
	h := startHelper(t, "", held)
	tgt, err := ResolveTarget(root)
	if err != nil {
		t.Fatal(err)
	}
	evs := runScanWith(t, ctxBG, newWinSource(), tgt, liveEnv())
	found := allFound(evs)
	rows := BuildRows(found, tgt)
	if len(rows) != 1 || rows[0].PID != h.pid {
		t.Fatalf("rows %+v, want only the helper %d", rows, h.pid)
	}
	if refusalText(rows[0]) != "" {
		t.Fatalf("our own helper is refused: %s", refusalText(rows[0]))
	}
	return rows[0], h, tgt, found
}

func TestLiveStopHolderClearsThePath(t *testing.T) {
	row, h, tgt, found := liveRow(t)
	if err := winproc.Terminate(row.id); err != nil {
		t.Fatalf("Terminate: %v", err)
	}
	select {
	case <-h.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the helper is still running")
	}
	text, warn := stopStatus(stopDoneMsg{name: row.Process, id: row.id, err: nil})
	if warn || !strings.HasPrefix(text, "Stopped ") {
		t.Errorf("status %q warn %v", text, warn)
	}
	rc, err := DoRecheck(ctxBG, newWinSource(), tgt, liveEnv(), found)
	if err != nil {
		t.Fatal(err)
	}
	if rows := BuildRows(Apply(found, rc), tgt); len(rows) != 0 {
		t.Fatalf("rows after the stop: %+v", rows)
	}
}

func TestLiveStopWithChangedStartTimeRefuses(t *testing.T) {
	row, h, _, _ := liveRow(t)
	wrong := winproc.ID{PID: row.id.PID, Started: row.id.Started.Add(time.Second)}
	err := winproc.Terminate(wrong)
	if !errors.Is(err, winproc.ErrChanged) {
		t.Fatalf("Terminate with a start time one second off gave %v", err)
	}
	text, warn := stopStatus(stopDoneMsg{name: row.Process, id: wrong, err: err})
	if !warn || !strings.Contains(text, "now belongs to another program") || !strings.Contains(text, "Nothing was stopped") {
		t.Errorf("status %q warn %v", text, warn)
	}
	time.Sleep(300 * time.Millisecond)
	if !h.running() {
		t.Fatal("the helper was stopped")
	}
}
