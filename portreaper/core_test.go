package main

import (
	"errors"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/DanielTso/shell_tools/internal/winproc"
)

// fakeProcs is a Processes backed by a map.
type fakeProcs struct {
	info     map[uint32]winproc.Info
	children map[uint32][]winproc.Info
	refuse   map[uint32]error
}

func (f fakeProcs) Lookup(pid uint32) (winproc.Info, bool) { i, ok := f.info[pid]; return i, ok }
func (f fakeProcs) Descendants(pid uint32) []winproc.Info  { return f.children[pid] }
func (f fakeProcs) CanTerminate(pid uint32) error          { return f.refuse[pid] }

// fakeSource is a Source with fixed listeners and processes.
type fakeSource struct {
	ls  []Listener
	ps  Processes
	err error
}

func (f *fakeSource) Listeners() ([]Listener, error) { return f.ls, f.err }
func (f *fakeSource) Processes() (Processes, error)  { return f.ps, nil }

var started = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func proc(pid uint32, name, folder string) winproc.Info {
	return winproc.Info{ID: winproc.ID{PID: pid, Started: started}, Name: name, Folder: folder, Session: 1,
		Path: `C:\Program Files\` + name + `.exe`, CommandLine: name + " --serve"}
}

func TestBuildRowsMergesV4AndV6(t *testing.T) {
	ps := fakeProcs{info: map[uint32]winproc.Info{10: proc(10, "node", `C:\dev\a`)}}
	rows := BuildRows([]Listener{
		{3000, 10, "0.0.0.0"}, {3000, 10, "::"}, {3000, 10, "::"},
	}, ps, `C:\Windows`)
	if len(rows) != 1 {
		t.Fatalf("got %d rows: %+v", len(rows), rows)
	}
	if !reflect.DeepEqual(rows[0].Addresses, []string{"0.0.0.0", "::"}) {
		t.Errorf("addresses %v", rows[0].Addresses)
	}
	if rows[0].Folder != `C:\dev\a` || rows[0].Process != "node" || rows[0].id.PID != 10 {
		t.Errorf("row %+v", rows[0])
	}
}

func TestBuildRowsKeepsDifferentProcessesOnOnePort(t *testing.T) {
	ps := fakeProcs{info: map[uint32]winproc.Info{
		10: proc(10, "node", `C:\dev\a`), 20: proc(20, "python", `C:\dev\b`)}}
	rows := BuildRows([]Listener{
		{3000, 20, "::1"}, {3000, 10, "127.0.0.1"}, {80, 20, "::"},
	}, ps, `C:\Windows`)
	var got [][3]any
	for _, r := range rows {
		got = append(got, [3]any{r.Port, r.PID, strings.Join(r.Addresses, ",")})
	}
	want := [][3]any{{uint16(80), uint32(20), "::"}, {uint16(3000), uint32(10), "127.0.0.1"}, {uint16(3000), uint32(20), "::1"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestSystemClassification(t *testing.T) {
	unreadable := proc(1, "admin-server", "")
	unreadable.NeedsAdmin, unreadable.Session, unreadable.Path = true, 1, ""
	svc0 := proc(2, "hidden", "")
	svc0.NeedsAdmin, svc0.Session, svc0.Path = true, 0, ""
	svchost := proc(3, "svchost", "")
	svchost.Services = []string{"Dnscache"}
	win := proc(4, "winthing", "")
	win.Path = `C:\Windows\System32\winthing.exe`
	apps := proc(5, "app", "")
	apps.Path = `C:\WindowsApps\app.exe`
	lsass := proc(6, "lsass", "")
	ps := fakeProcs{
		info:   map[uint32]winproc.Info{1: unreadable, 2: svc0, 3: svchost, 4: win, 5: apps, 6: lsass},
		refuse: map[uint32]error{6: winproc.ErrProtected},
	}
	var ls []Listener
	for pid := uint32(1); pid <= 7; pid++ {
		ls = append(ls, Listener{Port: uint16(1000 + pid), PID: pid, Address: "::"})
	}
	rows := BuildRows(ls, ps, `C:\Windows`)
	want := map[uint32]bool{1: false, 2: true, 3: true, 4: true, 5: false, 6: true, 7: false}
	for _, r := range rows {
		if r.System != want[r.PID] {
			t.Errorf("PID %d (%s): System=%v want %v", r.PID, r.Process, r.System, want[r.PID])
		}
	}
	if r := rows[0]; !r.NeedsAdmin || r.Process != "admin-server" {
		t.Errorf("unreadable row lost its flag: %+v", r)
	}
}

func TestFilter(t *testing.T) {
	rows := []Row{
		{Port: 300, PID: 1, Process: "node", Folder: `C:\dev\Alpha`, Command: "next dev"},
		{Port: 3000, PID: 2, Process: "node", Folder: `C:\dev\beta`, Command: "vite"},
		{Port: 445, PID: 4, Process: "System", System: true},
	}
	ports := func(rs []Row) []uint16 {
		var p []uint16
		for _, r := range rs {
			p = append(p, r.Port)
		}
		return p
	}
	cases := []struct {
		name       string
		showSystem bool
		port       uint16
		text       string
		want       []uint16
	}{
		{"default hides system", false, 0, "", []uint16{300, 3000}},
		{"show all", true, 0, "", []uint16{300, 3000, 445}},
		{"port is exact: 300 is not 3000", false, 300, "", []uint16{300}},
		{"port 3000 is not 300", false, 3000, "", []uint16{3000}},
		{"port shows system", false, 445, "", []uint16{445}},
		{"text on folder, any case", false, 0, "ALPHA", []uint16{300}},
		{"text on command", false, 0, "vite", []uint16{3000}},
		{"text on port", false, 0, "300", []uint16{300, 3000}},
		{"text on process", false, 0, "NODE", []uint16{300, 3000}},
		{"text hides system when not shown", false, 0, "system", []uint16{}},
		{"no match", false, 0, "zzz", []uint16{}},
	}
	for _, c := range cases {
		got := ports(Filter(rows, c.showSystem, c.port, c.text))
		if len(got) == 0 && len(c.want) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestParsePort(t *testing.T) {
	for _, s := range []string{"0", "65536", "-1", "abc", "", "30 00", "99999999999999999999"} {
		if _, err := ParsePort(s); err == nil {
			t.Errorf("ParsePort(%q) accepted", s)
		}
	}
	for s, want := range map[string]uint16{"1": 1, "3000": 3000, "65535": 65535} {
		if got, err := ParsePort(s); err != nil || got != want {
			t.Errorf("ParsePort(%q)=%d,%v", s, got, err)
		}
	}
}

func TestUnderDir(t *testing.T) {
	if !underDir(`c:\WINDOWS\system32\x.exe`, `C:\Windows`) || !underDir(`C:\Windows\x.exe`, `C:\Windows\`) {
		t.Error("should be under")
	}
	if underDir(`C:\WindowsApps\x.exe`, `C:\Windows`) || underDir(``, `C:\Windows`) || underDir(`C:\Windows`, `C:\Windows`) {
		t.Error("should not be under")
	}
}

// ---- live: a helper process that listens on a random port ----

type liveHelper struct {
	cmd  *exec.Cmd
	pid  uint32
	port uint16
	dir  string
	done chan struct{}
}

func TestMain(m *testing.M) {
	if os.Getenv("PORTREAPER_TEST_HELPER") == "1" {
		helperMain()
		return
	}
	os.Exit(m.Run())
}

var _ = errors.Is

// setClock fixes the "before the listener table was read" time for a test.
func setClock(t *testing.T, at time.Time) {
	t.Helper()
	old := clock
	clock = func() time.Time { return at }
	t.Cleanup(func() { clock = old })
}

func TestLoadRowsLeavesOutProcessStartedAfterListenersWereRead(t *testing.T) {
	// PID 10 (started `started`) listens; PID 11 started a day later: it is a
	// stranger that reused a PID after the listener table was read.
	newer := proc(11, "node", `C:\dev\b`)
	newer.Started = started.Add(24 * time.Hour)
	src := &fakeSource{
		ls: []Listener{{3000, 10, "::"}, {3001, 11, "::"}},
		ps: fakeProcs{info: map[uint32]winproc.Info{10: proc(10, "node", `C:\dev\a`), 11: newer}},
	}
	setClock(t, started.Add(time.Hour))
	rows, _, err := loadRows(src, `C:\Windows`)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].PID != 10 {
		t.Fatalf("rows %+v", rows)
	}
	// With the stamp after both, both stay. A process whose start time is unknown stays too.
	setClock(t, started.Add(48*time.Hour))
	if rows, _, _ = loadRows(src, `C:\Windows`); len(rows) != 2 {
		t.Fatalf("rows %+v", rows)
	}
	unknown := proc(12, "admin", "")
	unknown.Started = time.Time{}
	src.ls = []Listener{{3002, 12, "::"}}
	src.ps = fakeProcs{info: map[uint32]winproc.Info{12: unknown}}
	setClock(t, started.Add(-time.Hour))
	if rows, _, _ = loadRows(src, `C:\Windows`); len(rows) != 1 {
		t.Fatalf("unreadable row dropped: %+v", rows)
	}
}

func TestStampIsTakenBeforeListenersAreRead(t *testing.T) {
	var order []string
	old := clock
	clock = func() time.Time { order = append(order, "clock"); return old() }
	t.Cleanup(func() { clock = old })
	src := &orderSource{fakeSource: &fakeSource{ps: fakeProcs{}}, order: &order}
	loadRows(src, `C:\Windows`)
	if len(order) < 2 || order[0] != "clock" || order[1] != "listeners" {
		t.Fatalf("order %v", order)
	}
}

type orderSource struct {
	*fakeSource
	order *[]string
}

func (o *orderSource) Listeners() ([]Listener, error) {
	*o.order = append(*o.order, "listeners")
	return o.fakeSource.Listeners()
}
