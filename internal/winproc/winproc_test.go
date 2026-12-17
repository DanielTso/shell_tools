package winproc

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

// TestMain lets the test binary act as a helper process: a long-lived program
// that the tests start, inspect and stop. Tests only ever stop helpers they
// started themselves.
func TestMain(m *testing.M) {
	if os.Getenv("WINPROC_TEST_HELPER") == "1" {
		fmt.Println("ready")
		time.Sleep(2 * time.Minute) // killed by the test long before this
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// helper is a running copy of the test binary.
type helper struct {
	cmd     *exec.Cmd
	dir     string
	before  time.Time
	done    chan struct{}
	pid     uint32
	started time.Time
}

func startHelper(t *testing.T) *helper {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^$", "--", "marker-arg")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "WINPROC_TEST_HELPER=1")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	before := time.Now().Add(-2 * time.Second)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	h := &helper{cmd: cmd, dir: dir, before: before, pid: uint32(cmd.Process.Pid), done: make(chan struct{})}
	t.Cleanup(func() { // only ever our own child
		cmd.Process.Kill()
		<-h.done
	})
	line, _ := bufio.NewReader(out).ReadString('\n')
	if strings.TrimSpace(line) != "ready" {
		t.Fatalf("helper did not start: %q", line)
	}
	go func() { cmd.Wait(); close(h.done) }()
	return h
}

// id reads the helper's real identity through the package under test.
func (h *helper) id(t *testing.T) ID {
	t.Helper()
	s, err := Take()
	if err != nil {
		t.Fatal(err)
	}
	in, ok := s.Lookup(h.pid)
	if !ok || in.Started.IsZero() {
		t.Fatalf("helper %d not readable", h.pid)
	}
	return in.ID
}

func (h *helper) mustBeRunning(t *testing.T) {
	t.Helper()
	select {
	case <-h.done:
		t.Fatal("helper was stopped")
	case <-time.After(300 * time.Millisecond):
	}
}

func ids(in []Info) []uint32 {
	var out []uint32
	for _, i := range in {
		out = append(out, i.PID)
	}
	return out
}

var t0 = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

// fake builds a snapshot from "pid:parent:start-second" triples.
func fake(procs ...[3]int) *Snapshot {
	var es []entry
	starts := map[uint32]time.Time{}
	for _, p := range procs {
		es = append(es, entry{PID: uint32(p[0]), ParentPID: uint32(p[1]), Name: "p.exe"})
		if p[2] >= 0 {
			starts[uint32(p[0])] = t0.Add(time.Duration(p[2]) * time.Second)
		}
	}
	return newSnapshot(es, nil, func(e entry) Info {
		return Info{ID: ID{PID: e.PID, Started: starts[e.PID]}}
	})
}

func TestDescendantsDeepestFirst(t *testing.T) {
	s := fake(
		[3]int{1, 0, 1},
		[3]int{10, 1, 2}, [3]int{11, 1, 3},
		[3]int{100, 10, 4}, [3]int{101, 11, 5},
		[3]int{1000, 100, 6},
		[3]int{999, 5, 9}, // unrelated
	)
	got := ids(s.Descendants(1))
	want := []uint32{1000, 100, 101, 10, 11}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for _, p := range s.Descendants(1) {
		if p.PID == 1 {
			t.Fatal("target included")
		}
	}
	if got := s.Descendants(1000); len(got) != 0 {
		t.Fatalf("leaf has descendants: %v", got)
	}
	if got := s.Descendants(424242); got != nil {
		t.Fatalf("unknown pid: %v", got)
	}
}

func TestDescendantsIgnoresChildOlderThanParent(t *testing.T) {
	// 20 claims parent 2, but started before it: parent PID was reused.
	s := fake([3]int{2, 1, 10}, [3]int{20, 2, 5}, [3]int{21, 2, 11}, [3]int{210, 20, 20})
	got := ids(s.Descendants(2))
	if !reflect.DeepEqual(got, []uint32{21}) {
		t.Fatalf("got %v want [21]", got)
	}
}

func TestDescendantsIgnoresUnknownStartTimes(t *testing.T) {
	s := fake([3]int{2, 1, 10}, [3]int{20, 2, -1}, [3]int{21, 2, 11})
	if got := ids(s.Descendants(2)); !reflect.DeepEqual(got, []uint32{21}) {
		t.Fatalf("child with unknown start: %v", got)
	}
	s = fake([3]int{2, 1, -1}, [3]int{21, 2, 11})
	if got := s.Descendants(2); len(got) != 0 {
		t.Fatalf("parent with unknown start: %v", ids(got))
	}
}

func TestDescendantsPIDLoopFinishes(t *testing.T) {
	// 5 -> 6 -> 7 -> 5, and a process that is its own parent.
	s := fake([3]int{5, 7, 1}, [3]int{6, 5, 2}, [3]int{7, 6, 3}, [3]int{8, 8, 1})
	done := make(chan []Info)
	go func() { done <- s.Descendants(5) }()
	select {
	case got := <-done:
		if !reflect.DeepEqual(ids(got), []uint32{7, 6}) {
			t.Fatalf("got %v", ids(got))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Descendants did not finish on a PID loop")
	}
	if got := s.Descendants(8); len(got) != 0 {
		t.Fatalf("self-parent: %v", ids(got))
	}
}

func TestBaseNameAndFolderClean(t *testing.T) {
	for in, want := range map[string]string{"node.exe": "node", "NODE.EXE": "NODE", "svchost": "svchost", ".exe": ".exe"} {
		if got := baseName(in); got != want {
			t.Errorf("baseName(%q)=%q", in, got)
		}
	}
	for in, want := range map[string]string{`C:\dev\x\`: `C:\dev\x`, `C:\`: `C:\`, `C:\dev`: `C:\dev`} {
		if got := folderClean(in); got != want {
			t.Errorf("folderClean(%q)=%q", in, got)
		}
	}
}

func TestLiveHelperDetails(t *testing.T) {
	h := startHelper(t)
	s, err := Take()
	if err != nil {
		t.Fatal(err)
	}
	in, ok := s.Lookup(h.pid)
	if !ok {
		t.Fatal("helper not in snapshot")
	}
	exe, _ := os.Executable()
	wantName := strings.TrimSuffix(strings.ToLower(filepath.Base(exe)), ".exe")
	if strings.ToLower(in.Name) != wantName {
		t.Errorf("name %q want %q", in.Name, wantName)
	}
	if !strings.EqualFold(in.Path, exe) {
		t.Errorf("path %q want %q", in.Path, exe)
	}
	if !strings.EqualFold(in.Folder, h.dir) {
		t.Errorf("folder %q want %q", in.Folder, h.dir)
	}
	if in.NeedsAdmin {
		t.Error("NeedsAdmin set for our own child")
	}
	if !strings.Contains(in.CommandLine, "marker-arg") || !strings.Contains(in.CommandLine, "-test.run") {
		t.Errorf("command line %q", in.CommandLine)
	}
	if in.ParentPID != uint32(os.Getpid()) {
		t.Errorf("parent %d want %d", in.ParentPID, os.Getpid())
	}
	if in.Started.IsZero() || in.Started.Before(h.before) || in.Started.After(time.Now().Add(time.Second)) {
		t.Errorf("started %v, not between %v and now", in.Started, h.before)
	}
	self, _ := s.Lookup(uint32(os.Getpid()))
	if in.Started.Before(self.Started) {
		t.Errorf("child started before parent")
	}
	if in.Session != self.Session {
		t.Errorf("session %d want %d", in.Session, self.Session)
	}
	// And it is found as our descendant.
	found := false
	for _, d := range s.Descendants(uint32(os.Getpid())) {
		if d.PID == h.pid {
			found = true
		}
	}
	if !found {
		t.Error("helper not among our descendants")
	}
}

func TestLiveSystemProcess(t *testing.T) {
	s, err := Take()
	if err != nil {
		t.Fatal(err)
	}
	in, ok := s.Lookup(4)
	if !ok {
		t.Fatal("PID 4 not found")
	}
	if in.Folder != "" {
		t.Errorf("PID 4 folder %q", in.Folder)
	}
	if in.NeedsAdmin {
		t.Error("PID 4 should not ask for admin")
	}
	if in.Name == "" {
		t.Error("PID 4 has no name")
	}
}

func TestLiveServicesAreFound(t *testing.T) {
	s, err := Take()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for pid := range s.entries {
		if in, _ := s.Lookup(pid); len(in.Services) > 0 {
			n++
		}
	}
	if n == 0 {
		t.Fatal("no process hosts a service: the list is broken")
	}
	t.Logf("%d processes host a service", n)
}

// fakeCut is fake with a snapshot time: processes that started after it are
// not part of the snapshot.
func fakeCut(taken time.Time, procs ...[3]int) *Snapshot {
	s := fake(procs...)
	s.taken = taken
	return s
}

func TestLookupIgnoresProcessStartedAfterSnapshot(t *testing.T) {
	// 20 was a child of 2 when the list was taken. It exited and its PID was
	// reused by a stranger that started after the list: the stranger is not in it.
	s := fakeCut(t0.Add(15*time.Second), [3]int{2, 1, 10}, [3]int{20, 2, 20}, [3]int{21, 2, 12})
	if in, ok := s.Lookup(20); ok {
		t.Fatalf("newcomer was found as %+v", in)
	}
	if _, ok := s.Lookup(21); !ok {
		t.Fatal("process started before the snapshot was lost")
	}
	if err := s.check(20, 99); !errors.Is(err, ErrGone) {
		t.Fatalf("newcomer passes the check: %v", err)
	}
}

func TestDescendantsLeavesOutProcessStartedAfterSnapshot(t *testing.T) {
	s := fakeCut(t0.Add(15*time.Second), [3]int{2, 1, 10}, [3]int{20, 2, 20}, [3]int{21, 2, 12}, [3]int{210, 20, 25})
	if got := ids(s.Descendants(2)); !reflect.DeepEqual(got, []uint32{21}) {
		t.Fatalf("got %v want [21]", got)
	}
}

func TestProcessStartedExactlyAtSnapshotTimeStays(t *testing.T) {
	s := fakeCut(t0.Add(10*time.Second), [3]int{2, 1, 10})
	if _, ok := s.Lookup(2); !ok {
		t.Fatal("a process that started at the snapshot time was dropped")
	}
}

func TestUnknownStartTimeIsNotTreatedAsNew(t *testing.T) {
	// A process that cannot be read has no start time; it must stay visible.
	s := fakeCut(t0, [3]int{2, 1, -1})
	if _, ok := s.Lookup(2); !ok {
		t.Fatal("unreadable process dropped")
	}
}

func TestTakeRecordsTimeBeforeListing(t *testing.T) {
	h := startHelper(t)
	// A clock set to before the helper started: the helper counts as new.
	s, err := takeWith(func() time.Time { return h.before.Add(-time.Hour) })
	if err != nil {
		t.Fatal(err)
	}
	if in, ok := s.Lookup(h.pid); ok {
		t.Fatalf("process that started after the recorded time was found: %+v", in)
	}
	// A clock set to the future changes nothing.
	s, err = takeWith(func() time.Time { return time.Now().Add(time.Hour) })
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Lookup(h.pid); !ok {
		t.Fatal("helper lost")
	}
	// The clock is read before the process list, not after.
	var at time.Time
	s, err = takeWith(func() time.Time { at = time.Now(); return at })
	if err != nil {
		t.Fatal(err)
	}
	if !s.taken.Equal(at) {
		t.Fatalf("snapshot time %v, clock said %v", s.taken, at)
	}
}

func TestAllSortedByPID(t *testing.T) {
	s := fake([3]int{30, 1, 1}, [3]int{5, 1, 2}, [3]int{4000, 5, 3}, [3]int{12, 5, 4})
	got := ids(s.All())
	want := []uint32{5, 12, 30, 4000}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if empty := fake().All(); empty == nil || len(empty) != 0 {
		t.Fatalf("empty snapshot gave %#v, want an empty non-nil slice", empty)
	}
}

func TestAllLeavesOutProcessStartedAfterSnapshot(t *testing.T) {
	s := fakeCut(t0.Add(15*time.Second), [3]int{2, 1, 10}, [3]int{20, 2, 20}, [3]int{21, 2, 12})
	if got := ids(s.All()); !reflect.DeepEqual(got, []uint32{2, 21}) {
		t.Fatalf("got %v want [2 21]", got)
	}
}

func TestAllKeepsUnreadableProcesses(t *testing.T) {
	es := []entry{{PID: 7, ParentPID: 1, Name: "locked.exe"}, {PID: 8, ParentPID: 1, Name: "plain.exe"}}
	s := newSnapshot(es, nil, func(e entry) Info {
		if e.PID == 7 {
			return Info{ID: ID{PID: 7}, NeedsAdmin: true} // no start time, no folder
		}
		return Info{ID: ID{PID: 8, Started: t0}}
	})
	s.taken = t0.Add(time.Hour)
	all := s.All()
	if len(all) != 2 || all[0].PID != 7 || !all[0].NeedsAdmin || all[0].Name != "locked" || !all[0].Started.IsZero() {
		t.Fatalf("got %+v", all)
	}
}

func TestAllUsesTheCache(t *testing.T) {
	var mu sync.Mutex
	calls := map[uint32]int{}
	es := []entry{{PID: 1, Name: "a.exe"}, {PID: 2, ParentPID: 1, Name: "b.exe"}, {PID: 3, ParentPID: 1, Name: "c.exe"}}
	s := newSnapshot(es, map[uint32][]string{2: {"Zeta", "Alpha"}}, func(e entry) Info {
		mu.Lock()
		calls[e.PID]++
		mu.Unlock()
		return Info{ID: ID{PID: e.PID, Started: t0}}
	})
	s.Lookup(2)
	first := s.All()
	second := s.All()
	s.Lookup(1)
	s.Lookup(3)
	for pid, n := range calls {
		if n != 1 {
			t.Errorf("PID %d was read %d times", pid, n)
		}
	}
	if len(calls) != 3 || len(first) != 3 || !reflect.DeepEqual(first, second) {
		t.Fatalf("calls %v first %v second %v", calls, ids(first), ids(second))
	}
	if !reflect.DeepEqual(first[1].Services, []string{"Alpha", "Zeta"}) {
		t.Errorf("services %v", first[1].Services)
	}
}

func TestLiveAllIncludesHelper(t *testing.T) {
	h := startHelper(t)
	want := h.id(t)
	s, err := Take()
	if err != nil {
		t.Fatal(err)
	}
	all := s.All()
	if !sort.SliceIsSorted(all, func(i, j int) bool { return all[i].PID < all[j].PID }) {
		t.Error("not sorted by PID")
	}
	for _, in := range all {
		if in.PID != h.pid {
			continue
		}
		if !strings.EqualFold(in.Folder, h.dir) {
			t.Errorf("folder %q want %q", in.Folder, h.dir)
		}
		if !in.Started.Equal(want.Started) {
			t.Errorf("started %v want %v", in.Started, want.Started)
		}
		return
	}
	t.Fatalf("helper %d not among %d processes", h.pid, len(all))
}

// wow64Cmd starts the 32-bit command prompt in dir a, with a marker in its
// command line, and moves it to dir b. The prompt is our own child and is
// stopped when the test ends. It skips when this Windows has no 32-bit prompt.
func wow64Cmd(t *testing.T, a, b string) *exec.Cmd {
	t.Helper()
	const exe = `C:\Windows\SysWOW64\cmd.exe`
	if _, err := os.Stat(exe); err != nil {
		t.Skipf("no 32-bit command prompt: %v", err)
	}
	cmd := exec.Command(exe, "/q", "/k", "rem", "wow64-marker")
	cmd.Dir = a
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		in.Close()
		cmd.Process.Kill() // our own child
		<-done
	})
	time.Sleep(300 * time.Millisecond)
	io.WriteString(in, "cd /d "+b+"\r\n")
	return cmd
}

func TestLiveWow64FolderIsThe32BitOne(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	cmd := wow64Cmd(t, a, b)
	pid := uint32(cmd.Process.Pid)
	var got Info
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		s, err := Take()
		if err != nil {
			t.Fatal(err)
		}
		got, _ = s.Lookup(pid)
		if strings.EqualFold(got.Folder, b) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.EqualFold(got.Folder, b) {
		t.Fatalf("folder %q (needsAdmin %v), want %q: the 64-bit block of a 32-bit process was read", got.Folder, got.NeedsAdmin, b)
	}
	if strings.EqualFold(got.Folder, a) {
		t.Error("folder is the one it was started in")
	}
	if !strings.Contains(got.CommandLine, "wow64-marker") {
		t.Errorf("command line %q", got.CommandLine)
	}
}

// fakeMem32 is the memory of a pretend 32-bit process with its working folder
// at the usual offsets.
func fakeMem32(folder string) (peb uintptr, read func(uintptr, []byte) error, calls *int) {
	const pebAddr, params, text = 0x1000, 0x2000, 0x3000
	mem := map[uintptr][]byte{}
	w32 := func(v uint32) []byte { b := make([]byte, 4); binary.LittleEndian.PutUint32(b, v); return b }
	mem[pebAddr+0x10] = w32(params)
	block := make([]byte, 0x30)
	u := utf16.Encode([]rune(folder))
	binary.LittleEndian.PutUint16(block[0x24:], uint16(len(u)*2))
	binary.LittleEndian.PutUint16(block[0x26:], uint16(len(u)*2+2))
	binary.LittleEndian.PutUint32(block[0x28:], text)
	mem[params] = block
	raw := make([]byte, len(u)*2)
	for i, c := range u {
		binary.LittleEndian.PutUint16(raw[2*i:], c)
	}
	mem[text] = raw
	n := 0
	return pebAddr, func(addr uintptr, buf []byte) error {
		n++
		b, ok := mem[addr]
		if !ok || len(buf) > len(b) {
			return errors.New("unreadable memory")
		}
		copy(buf, b)
		return nil
	}, &n
}

func TestFolder32ReadsTheStructuresByOffset(t *testing.T) {
	peb, read, _ := fakeMem32(`C:\Users\x\日本`)
	got, err := folder32(peb, read)
	if err != nil || got != `C:\Users\x\日本` {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestFolder32FailsWithoutGuessing(t *testing.T) {
	peb, read, _ := fakeMem32(`C:\a`)
	for name, r := range map[string]func(uintptr, []byte) error{
		"nothing readable": func(uintptr, []byte) error { return errors.New("denied") },
		"no parameters":    func(a uintptr, b []byte) error { clear(b); return nil },
		"folder text gone": func(a uintptr, b []byte) error {
			if a == 0x3000 {
				return errors.New("gone")
			}
			return read(a, b)
		},
		"wrong address": func(a uintptr, b []byte) error { return read(a+1, b) },
	} {
		if got, err := folder32(peb, r); err == nil || got != "" {
			t.Errorf("%s: got %q, %v", name, got, err)
		}
	}
}

func TestApplyFolderNeverTrustsAFailedRead(t *testing.T) {
	for _, c := range []struct {
		name   string
		folder string
		err    error
		want   string
		admin  bool
	}{
		{"read", `C:\a\`, nil, `C:\a`, false},
		{"denied", "", windows.ERROR_ACCESS_DENIED, "", true},
		{"32-bit read failed", "", fmt.Errorf("%w: %w", errWow64, errors.New("x")), "", true},
		{"other failure", "", errors.New("no PEB"), "", false},
		{"folder given with an error is dropped", `C:\WINDOWS`, errWow64, "", true},
	} {
		var in Info
		applyFolder(&in, c.folder, c.err)
		if in.Folder != c.want || in.NeedsAdmin != c.admin {
			t.Errorf("%s: folder %q needsAdmin %v, want %q %v", c.name, in.Folder, in.NeedsAdmin, c.want, c.admin)
		}
	}
}
