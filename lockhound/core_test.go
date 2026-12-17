package main

import (
	"errors"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DanielTso/shell_tools/internal/locks"
	"github.com/DanielTso/shell_tools/internal/winproc"
)

// fakeProcs is a Processes backed by a map.
type fakeProcs struct {
	info   map[uint32]winproc.Info
	refuse map[uint32]error
}

func (f fakeProcs) Lookup(pid uint32) (winproc.Info, bool) { i, ok := f.info[pid]; return i, ok }
func (f fakeProcs) CanTerminate(pid uint32) error          { return f.refuse[pid] }
func (f fakeProcs) All() []winproc.Info {
	out := make([]winproc.Info, 0, len(f.info))
	for _, in := range f.info {
		out = append(out, in)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	return out
}

var started = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func proc(pid uint32, name, folder string) winproc.Info {
	return winproc.Info{ID: winproc.ID{PID: pid, Started: started}, Name: name, Folder: folder, Session: 1,
		Path: `C:\Program Files\` + name + `.exe`, CommandLine: name + " --serve"}
}

func procs(infos ...winproc.Info) fakeProcs {
	f := fakeProcs{info: map[uint32]winproc.Info{}, refuse: map[uint32]error{}}
	for _, in := range infos {
		f.info[in.PID] = in
	}
	return f
}

func holder(pid uint32, app string, at time.Time, services ...string) locks.Holder {
	if services == nil {
		services = []string{}
	}
	return locks.Holder{ID: winproc.ID{PID: pid, Started: at}, App: app, Services: services}
}

// canonSource is a Source that only knows true paths. Anything else it is
// asked panics, which would show a test reaching further than it should.
type canonSource struct {
	Source
	canon map[string]string
	asked []string
}

func (c *canonSource) Canonical(folder string) string {
	c.asked = append(c.asked, folder)
	if v, ok := c.canon[strings.ToLower(folder)]; ok {
		return v
	}
	return folder
}

var env = Env{Self: 999, WindowsDir: `C:\Windows`}

func TestInside(t *testing.T) {
	for _, c := range []struct {
		root, path, rel string
		ok              bool
	}{
		{`C:\dev\foo`, `C:\dev\foo\a\b.txt`, `a\b.txt`, true},
		{`C:\dev\foo`, `c:\DEV\Foo\A`, `A`, true},
		{`C:\dev\foo`, `C:\dev\foo`, `.`, true},
		{`C:\dev\foo\`, `C:\dev\foo`, `.`, true},
		{`C:\dev\foo`, `C:\dev\foo\`, `.`, true},
		{`C:\dev\foo`, `C:\dev\foobar`, ``, false},
		{`C:\dev\foo`, `C:\dev\foobar\x`, ``, false},
		{`C:\dev\foo`, `C:\dev`, ``, false}, // the parent of the root
		{`C:\dev\foo`, `C:\`, ``, false},
		{`C:\`, `C:\dev\x`, `dev\x`, true},
		{`C:\`, `C:\`, `.`, true},
		{`C:\`, `D:\dev`, ``, false},
		{`C:\dev\foo`, `\\?\C:\dev\foo\x`, `x`, true},
		{`\\?\C:\dev\foo`, `C:\dev\foo\x`, `x`, true},
		{`C:\dev\foo`, `C:/dev/foo/x`, `x`, true},
		{`C:\dev\foo`, `C:\dev\\foo\x`, `x`, true},
		{``, `C:\dev`, ``, false},
		{`C:\dev`, ``, ``, false},
		{`\\server\share`, `C:\server\share`, ``, false},
	} {
		rel, ok := Inside(c.root, c.path)
		if rel != c.rel || ok != c.ok {
			t.Errorf("Inside(%q, %q) = %q, %v; want %q, %v", c.root, c.path, rel, ok, c.rel, c.ok)
		}
	}
}

func TestResolveMatchesByPIDAndStart(t *testing.T) {
	ps := procs(proc(10, "node", `C:\dev\a`))
	f, ok := Resolve(holder(10, "node.exe", started), `C:\dev\a\x.txt`, ps, env)
	if !ok {
		t.Fatal("not found")
	}
	if f.Proc.Name != "node" || f.Proc.Folder != `C:\dev\a` || f.How != FileOpen || f.Path != `C:\dev\a\x.txt` {
		t.Errorf("finding %+v", f)
	}
	if f.Refused != nil || f.System || f.Proc.NeedsAdmin {
		t.Errorf("an ordinary program was judged: %+v", f)
	}
}

func TestResolveDropsReusedPID(t *testing.T) {
	// Restart Manager saw the process that started at `started`. The snapshot has
	// another one under the same PID, and one that is gone altogether.
	ps := procs(proc(10, "stranger", `C:\dev\a`))
	if f, ok := Resolve(holder(10, "node.exe", started.Add(-time.Hour)), "x", ps, env); ok {
		t.Fatalf("a reused PID was accepted: %+v", f)
	}
	if f, ok := Resolve(holder(11, "node.exe", started), "x", ps, env); ok {
		t.Fatalf("a missing PID was accepted: %+v", f)
	}
}

func TestResolveUnreadableProcessUsesRestartManagerName(t *testing.T) {
	snapshotSays := proc(10, "SNAPSHOT-NAME", `C:\secret`)
	snapshotSays.Started = time.Time{} // could not be read
	snapshotSays.NeedsAdmin = true
	snapshotSays.Session = 3
	snapshotSays.Path = `C:\snapshot\path.exe`
	snapshotSays.CommandLine = "snapshot command"
	ps := procs(snapshotSays)
	f, ok := Resolve(holder(10, "Real Name.EXE", started, "SvcA"), "x", ps, env)
	if !ok {
		t.Fatal("not found")
	}
	if f.Proc.Name != "Real Name" || f.Proc.PID != 10 || !f.Proc.Started.Equal(started) || !f.Proc.NeedsAdmin {
		t.Errorf("proc %+v", f.Proc)
	}
	if f.Proc.Session != 3 {
		t.Errorf("session %d, want the snapshot's 3", f.Proc.Session)
	}
	whole := strings.Join([]string{f.Proc.Name, f.Proc.Path, f.Proc.CommandLine, f.Proc.Folder}, "|")
	for _, leak := range []string{"SNAPSHOT", "snapshot", "secret"} {
		if strings.Contains(whole, leak) {
			t.Errorf("snapshot detail %q leaked into %q", leak, whole)
		}
	}
	if !reflect.DeepEqual(f.Proc.Services, []string{"SvcA"}) {
		t.Errorf("services %v", f.Proc.Services)
	}
}

func TestResolveLeavesOutSelf(t *testing.T) {
	ps := procs(proc(999, "lockhound", `C:\dev\a`))
	if _, ok := Resolve(holder(999, "lockhound.exe", started), "x", ps, env); ok {
		t.Fatal("the program listed itself")
	}
}

func TestResolveRefusals(t *testing.T) {
	svc := proc(20, "svchost", "")
	svc.Services = []string{"Dnscache"}
	winApp := proc(21, "winthing", "")
	winApp.Path = `C:\Windows\System32\winthing.exe`
	appsApp := proc(22, "app", "")
	appsApp.Path = `C:\WindowsApps\app.exe`
	sess0 := proc(23, "hidden", "")
	sess0.Session = 0
	lsass := proc(24, "lsass", "")
	parent := proc(25, "pwsh", "")
	unreadable := proc(26, "x", "")
	unreadable.Started, unreadable.NeedsAdmin = time.Time{}, true
	plain := proc(27, "node", "")
	ps := procs(svc, winApp, appsApp, sess0, lsass, parent, unreadable, plain)
	ps.refuse[24] = winproc.ErrProtected
	ps.refuse[25] = winproc.ErrOwnAncestor

	for _, c := range []struct {
		name    string
		pid     uint32
		system  bool
		refused error // nil: may be stopped
	}{
		{"service", 20, true, winproc.ErrService},
		{"protected by winproc", 24, true, winproc.ErrProtected},
		{"under the Windows folder", 21, true, errSystem},
		{"WindowsApps is not Windows", 22, false, nil},
		{"session 0", 23, true, errSystem},
		{"own parent", 25, false, winproc.ErrOwnAncestor},
		{"start time unknown", 26, false, winproc.ErrNeedsAdmin},
		{"ordinary", 27, false, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := holder(c.pid, "x.exe", started)
			if c.pid == 20 {
				h = holder(c.pid, "svchost.exe", started, "Dnscache")
			}
			f, ok := Resolve(h, "x", ps, env)
			if !ok {
				t.Fatal("not found")
			}
			if f.System != c.system {
				t.Errorf("System=%v want %v", f.System, c.system)
			}
			if c.refused == nil && f.Refused != nil || c.refused != nil && !errors.Is(f.Refused, c.refused) {
				t.Errorf("Refused=%v want %v", f.Refused, c.refused)
			}
		})
	}
}

func TestResolveRefusalOrder(t *testing.T) {
	// A service host in session 0 that winproc also calls protected: the service says so first.
	svc := proc(20, "svchost", "")
	svc.Services, svc.Session = []string{"Dnscache"}, 0
	ps := procs(svc)
	ps.refuse[20] = winproc.ErrProtected
	f, _ := Resolve(holder(20, "svchost.exe", started, "Dnscache"), "x", ps, env)
	if !errors.Is(f.Refused, winproc.ErrService) {
		t.Errorf("Refused=%v, want the service first", f.Refused)
	}
	// A system process that cannot be stopped without admin: system wins over the admin hint.
	sys := proc(21, "x", "")
	sys.Session = 0
	ps = procs(sys)
	ps.refuse[21] = winproc.ErrNeedsAdmin
	f, _ = Resolve(holder(21, "x.exe", started), "x", ps, env)
	if !errors.Is(f.Refused, errSystem) {
		t.Errorf("Refused=%v, want system", f.Refused)
	}
}

func TestFoldersFindsWorkingFolderInsideThePath(t *testing.T) {
	ps := procs(
		proc(10, "node", `C:\dev\foo`),
		proc(11, "esbuild", `C:\dev\foo\sub\deep`),
		proc(12, "other", `C:\dev\foobar`),
		proc(13, "elsewhere", `D:\x`),
		proc(14, "nofolder", ``),
	)
	src := &canonSource{}
	got, skipped := Folders(src, Target{Path: `C:\dev\foo`, Folder: true}, ps, env)
	var names []string
	for _, f := range got {
		names = append(names, f.Proc.Name)
		if f.How != WorkingFolder {
			t.Errorf("%s: how %q", f.Proc.Name, f.How)
		}
	}
	if !reflect.DeepEqual(names, []string{"node", "esbuild"}) || skipped != 0 {
		t.Fatalf("got %v skipped %d", names, skipped)
	}
	if got[1].Path != `C:\dev\foo\sub\deep` {
		t.Errorf("path %q", got[1].Path)
	}
	// Every folder is made canonical, also those that are inside by their text.
	if len(src.asked) != 4 {
		t.Errorf("asked for %d true paths: %q", len(src.asked), src.asked)
	}
}

func TestFoldersDropsAFolderThatLeavesThroughAJunction(t *testing.T) {
	ps := procs(
		proc(10, "inside", `C:\dev\foo\real`),
		proc(11, "leaves", `C:\dev\foo\j`), // inside by its text, but a junction to another drive
		proc(12, "unreadable", `C:\dev\foo\x`),
	)
	src := &canonSource{canon: map[string]string{`c:\dev\foo\j`: `D:\outside`}}
	got, _ := Folders(src, Target{Path: `C:\dev\foo`, Folder: true}, ps, env)
	var pids []uint32
	for _, f := range got {
		pids = append(pids, f.Proc.PID)
	}
	if !reflect.DeepEqual(pids, []uint32{10, 12}) {
		t.Fatalf("got %v, want [10 12]", pids)
	}
	if got[0].Path != `C:\dev\foo\real` {
		t.Errorf("path %q", got[0].Path)
	}
}

func TestFoldersUsesTheCanonicalPath(t *testing.T) {
	ps := procs(
		proc(10, "node", `C:\DEV\FOO~1\sub`), // short name
		proc(11, "viaLink", `C:\links\foo`),  // through a junction
		proc(12, "unreadable", `C:\gone\x`),  // Canonical gives the text back
	)
	src := &canonSource{canon: map[string]string{
		`c:\dev\foo~1\sub`: `C:\dev\foo-project\sub`,
		`c:\links\foo`:     `C:\dev\foo-project`,
	}}
	got, _ := Folders(src, Target{Path: `C:\dev\foo-project`, Folder: true}, ps, env)
	if len(got) != 2 || got[0].Proc.PID != 10 || got[1].Proc.PID != 11 {
		t.Fatalf("got %+v", got)
	}
	if got[0].Path != `C:\dev\foo-project\sub` || got[1].Path != `C:\dev\foo-project` {
		t.Errorf("paths %q and %q are not the canonical ones", got[0].Path, got[1].Path)
	}
}

func TestFoldersLeavesOutAndCountsAFolderThatCannotBeTold(t *testing.T) {
	adm := proc(20, "svc", "")
	adm.NeedsAdmin = true
	ps := procs(
		proc(10, "fine", `C:\dev\foo\real`),
		proc(11, "behindALink", `C:\dev\foo\j`), // inside by its text, but its true place cannot be told
		proc(12, "other", `C:\dev\foo\k`),
		adm, // counted once, for its folder, not twice
	)
	src := &canonSource{canon: map[string]string{`c:\dev\foo\j`: "", `c:\dev\foo\k`: ""}}
	got, skipped := Folders(src, Target{Path: `C:\dev\foo`, Folder: true}, ps, env)
	if len(got) != 1 || got[0].Proc.PID != 10 {
		t.Fatalf("got %+v", got)
	}
	if skipped != 3 {
		t.Errorf("skipped %d, want 3 (two that cannot be told, one that needs admin)", skipped)
	}
}

func TestFoldersCountsUnreadable(t *testing.T) {
	a := proc(10, "svc", "")
	a.NeedsAdmin = true
	b := proc(11, "other", "")
	b.NeedsAdmin = true
	self := proc(999, "lockhound", "")
	self.NeedsAdmin = true
	ps := procs(a, b, self, proc(12, "fine", `C:\dev\foo`))
	got, skipped := Folders(&canonSource{}, Target{Path: `C:\dev\foo`, Folder: true}, ps, env)
	if skipped != 2 {
		t.Errorf("skipped %d, want 2 (not counting this program)", skipped)
	}
	if len(got) != 1 || got[0].Proc.PID != 12 {
		t.Errorf("got %+v", got)
	}
}

func TestFoldersLeavesOutSelf(t *testing.T) {
	ps := procs(proc(999, "lockhound", `C:\dev\foo`), proc(10, "node", `C:\dev\foo`))
	got, _ := Folders(&canonSource{}, Target{Path: `C:\dev\foo`, Folder: true}, ps, env)
	if len(got) != 1 || got[0].Proc.PID != 10 {
		t.Fatalf("got %+v", got)
	}
}

func TestFoldersIgnoredForAFile(t *testing.T) {
	ps := procs(proc(10, "node", `C:\dev\foo`))
	ps.info[11] = func() winproc.Info { i := proc(11, "x", ""); i.NeedsAdmin = true; return i }()
	got, skipped := Folders(&canonSource{}, Target{Path: `C:\dev\foo\a.txt`}, ps, env)
	if got != nil || skipped != 0 {
		t.Fatalf("got %+v skipped %d", got, skipped)
	}
}

func TestBuildRowsMergesFilesOfOneProcess(t *testing.T) {
	node := proc(10, "node", `C:\dev\foo`)
	tgt := Target{Path: `C:\dev\foo`, Folder: true}
	rows := BuildRows([]Finding{
		{Proc: node, How: FileOpen, Path: `C:\dev\foo\.next\trace`},
		{Proc: node, How: FileOpen, Path: `C:\dev\foo\a.txt`},
		{Proc: node, How: FileOpen, Path: `C:\dev\foo\a.txt`}, // twice
		{Proc: node, How: WorkingFolder, Path: `C:\dev\foo`},
	}, tgt)
	if len(rows) != 2 {
		t.Fatalf("got %d rows: %+v", len(rows), rows)
	}
	wf, fo := rows[0], rows[1]
	if wf.How != WorkingFolder || wf.Where != "." || !reflect.DeepEqual(wf.Paths, []string{`C:\dev\foo`}) {
		t.Errorf("working folder row %+v", wf)
	}
	if fo.How != FileOpen || fo.Where != `.next\trace` || !reflect.DeepEqual(fo.Paths, []string{`C:\dev\foo\.next\trace`, `C:\dev\foo\a.txt`}) {
		t.Errorf("file row %+v", fo)
	}
	if fo.PID != 10 || fo.Process != "node" || fo.Folder != `C:\dev\foo` || fo.Command != "node --serve" || fo.id != node.ID {
		t.Errorf("file row details %+v", fo)
	}
	if fo.Services == nil || fo.Paths == nil {
		t.Error("a slice is nil")
	}
}

func TestBuildRowsForAFileNamesTheFile(t *testing.T) {
	rows := BuildRows([]Finding{{Proc: proc(10, "node", ""), How: FileOpen, Path: `C:\dev\x\lock.db`}},
		Target{Path: `C:\dev\x\lock.db`})
	if len(rows) != 1 || rows[0].Where != "lock.db" {
		t.Fatalf("%+v", rows)
	}
}

func TestBuildRowsKeepsReusedPIDApart(t *testing.T) {
	a, b := proc(10, "node", ""), proc(10, "node", "")
	b.Started = started.Add(time.Hour)
	rows := BuildRows([]Finding{{Proc: a, How: FileOpen, Path: "x"}, {Proc: b, How: FileOpen, Path: "y"}}, Target{Path: "x"})
	if len(rows) != 2 {
		t.Fatalf("got %d rows", len(rows))
	}
}

func TestBuildRowsKeepsRefusal(t *testing.T) {
	n := proc(10, "node", "")
	rows := BuildRows([]Finding{
		{Proc: n, How: FileOpen, Path: "x"},
		{Proc: n, How: FileOpen, Path: "y", Refused: winproc.ErrNeedsAdmin, System: true},
	}, Target{Path: "x"})
	if len(rows) != 1 || !errors.Is(rows[0].refused, winproc.ErrNeedsAdmin) {
		t.Fatalf("%+v", rows)
	}
}

func TestBuildRowsOrder(t *testing.T) {
	tgt := Target{Path: `C:\p`, Folder: true}
	fs := []Finding{
		{Proc: proc(30, "node", ""), How: FileOpen, Path: `C:\p\a`},
		{Proc: proc(5, "OneDrive", ""), How: FileOpen, Path: `C:\p\b`},
		{Proc: proc(20, "node", ""), How: FileOpen, Path: `C:\p\c`},
		{Proc: proc(20, "node", ""), How: WorkingFolder, Path: `C:\p`},
		{Proc: proc(40, "Zip", ""), How: FileOpen, Path: `C:\p\d`},
		{Proc: proc(41, "alpha", ""), How: FileOpen, Path: `C:\p\e`},
	}
	var got []string
	for _, r := range BuildRows(fs, tgt) {
		got = append(got, strings.Join([]string{r.Process, string(r.How[:4])}, ":")+"#"+strconv.Itoa(int(r.PID)))
	}
	want := []string{"alpha:file#41", "node:work#20", "node:file#20", "node:file#30", "OneDrive:file#5", "Zip:file#40"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %v\nwant %v", got, want)
	}
}
