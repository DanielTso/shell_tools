package winproc

import (
	"errors"
	"os"
	"testing"
	"time"
)

// polSnap builds a snapshot where each process has a name, parent, and optionally services.
type pp struct {
	pid, parent uint32
	name        string
	services    []string
	started     bool
}

func polSnap(ps ...pp) *Snapshot {
	var es []entry
	sv := map[uint32][]string{}
	st := map[uint32]bool{}
	for _, p := range ps {
		es = append(es, entry{PID: p.pid, ParentPID: p.parent, Name: p.name})
		if p.services != nil {
			sv[p.pid] = p.services
		}
		st[p.pid] = p.started
	}
	return newSnapshot(es, sv, func(e entry) Info {
		in := Info{}
		if st[e.PID] {
			in.Started = t0
		}
		return in
	})
}

func TestCheckRules(t *testing.T) {
	s := polSnap(
		pp{pid: 4, name: "System", started: false},
		pp{pid: 0, name: "System Process"},
		pp{pid: 300, parent: 4, name: "csrss.exe", started: true},
		pp{pid: 301, parent: 4, name: "WININIT.EXE", started: true},
		pp{pid: 302, parent: 4, name: "winlogon.exe", started: true},
		pp{pid: 303, parent: 4, name: "services.exe", started: true},
		pp{pid: 304, parent: 4, name: "LSASS.exe", started: true},
		pp{pid: 305, parent: 4, name: "smss.exe", started: true},
		pp{pid: 306, parent: 4, name: "Lsass", started: true}, // no extension
		pp{pid: 400, parent: 303, name: "svchost.exe", services: []string{"Dnscache"}, started: true},
		pp{pid: 500, parent: 1, name: "grandparent.exe", started: true},
		pp{pid: 501, parent: 500, name: "parent.exe", started: true},
		pp{pid: 502, parent: 501, name: "self.exe", started: true},
		pp{pid: 503, parent: 501, name: "sibling.exe", started: true},
		pp{pid: 504, parent: 502, name: "child.exe", started: true},
		pp{pid: 600, parent: 1, name: "node.exe", started: true},
		pp{pid: 601, parent: 1, name: "admin-thing.exe", started: false},
	)
	const self = 502
	cases := []struct {
		pid  uint32
		want error
	}{
		{0, ErrProtected}, {4, ErrProtected},
		{300, ErrProtected}, {301, ErrProtected}, {302, ErrProtected}, {303, ErrProtected},
		{304, ErrProtected}, {305, ErrProtected}, {306, ErrProtected},
		{400, ErrService},
		{500, ErrOwnAncestor}, {501, ErrOwnAncestor}, {502, ErrOwnAncestor},
		{503, nil}, {504, nil}, {600, nil},
		{601, ErrNeedsAdmin},
		{9999, ErrGone},
	}
	for _, c := range cases {
		err := s.check(c.pid, self)
		if c.want == nil && err != nil || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("check(%d)=%v want %v", c.pid, err, c.want)
		}
	}
}

func TestAncestorsSurvivesLoop(t *testing.T) {
	s := polSnap(pp{pid: 1, parent: 2, name: "a", started: true}, pp{pid: 2, parent: 1, name: "b", started: true})
	done := make(chan error)
	go func() { done <- s.check(2, 1) }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrOwnAncestor) {
			t.Fatalf("got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("loop in parent chain hangs")
	}
}

func TestCanTerminateRefusesOwnParentAndSelf(t *testing.T) {
	s, err := Take()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CanTerminate(uint32(os.Getpid())); !errors.Is(err, ErrOwnAncestor) {
		t.Errorf("self: %v", err)
	}
	self, _ := s.Lookup(uint32(os.Getpid()))
	if _, ok := s.Lookup(self.ParentPID); !ok {
		t.Skip("parent already gone")
	}
	if err := s.CanTerminate(self.ParentPID); err == nil {
		t.Errorf("our own parent %d may be terminated", self.ParentPID)
	} else if !errors.Is(err, ErrOwnAncestor) && !errors.Is(err, ErrService) && !errors.Is(err, ErrProtected) {
		t.Errorf("parent: unexpected error %v", err)
	}
}

func TestCanTerminateAllowsOurHelper(t *testing.T) {
	h := startHelper(t)
	s, _ := Take()
	if err := s.CanTerminate(h.pid); err != nil {
		t.Errorf("helper refused: %v", err)
	}
	if err := s.CanTerminate(4); !errors.Is(err, ErrProtected) {
		t.Errorf("PID 4: %v", err)
	}
}

func TestTerminateStopsHelper(t *testing.T) {
	h := startHelper(t)
	if err := Terminate(h.id(t)); err != nil {
		t.Fatalf("Terminate: %v", err)
	}
	select {
	case <-h.done:
	case <-time.After(3 * time.Second):
		t.Fatal("helper still running")
	}
}

func TestTerminateWrongStartTimeRefuses(t *testing.T) {
	h := startHelper(t)
	id := h.id(t)
	id.Started = id.Started.Add(time.Second)
	if err := Terminate(id); !errors.Is(err, ErrChanged) {
		t.Fatalf("got %v want ErrChanged", err)
	}
	h.mustBeRunning(t)
}

// The handle check must hold even when the earlier snapshot check is fooled:
// here the snapshot claims the (wrong) start time, as it would if the PID had
// been reused between the snapshot and the open.
func TestTerminateHandleCheckCatchesReuse(t *testing.T) {
	h := startHelper(t)
	id := h.id(t)
	id.Started = id.Started.Add(time.Second)
	fooled := func() (*Snapshot, error) {
		return newSnapshot([]entry{{PID: id.PID, ParentPID: 1, Name: "x.exe"}}, nil,
			func(entry) Info { return Info{ID: id} }), nil
	}
	if err := terminate(id, fooled, uint32(os.Getpid())); !errors.Is(err, ErrChanged) {
		t.Fatalf("got %v want ErrChanged", err)
	}
	h.mustBeRunning(t)
}

func TestTerminateZeroStartRefuses(t *testing.T) {
	h := startHelper(t)
	if err := Terminate(ID{PID: h.pid}); !errors.Is(err, ErrNeedsAdmin) {
		t.Fatalf("got %v want ErrNeedsAdmin", err)
	}
	h.mustBeRunning(t)
}

func TestTerminateGone(t *testing.T) {
	h := startHelper(t)
	id := h.id(t)
	h.cmd.Process.Kill() // our own helper
	<-h.done
	if err := Terminate(id); !errors.Is(err, ErrGone) {
		t.Fatalf("got %v want ErrGone", err)
	}
}

func TestTerminateRefusesProtectedAndOwn(t *testing.T) {
	if err := Terminate(ID{PID: 4, Started: t0}); err == nil {
		t.Fatal("terminated PID 4")
	}
	if err := Terminate(ID{PID: uint32(os.Getpid()), Started: t0}); err == nil {
		t.Fatal("terminated ourselves")
	}
}

// terminateWith runs the internal terminate against a fake snapshot that has
// the live helper listed as e, with the helper's correct ID. The helper's
// real start time passes every later check, so only the rules can refuse.
func terminateWith(t *testing.T, h *helper, e entry, services []string, extra ...entry) error {
	t.Helper()
	id := h.id(t)
	e.PID = id.PID
	take := func() (*Snapshot, error) {
		sv := map[uint32][]string{}
		if services != nil {
			sv[id.PID] = services
		}
		return newSnapshot(append([]entry{e}, extra...), sv, func(en entry) Info {
			return Info{ID: ID{PID: en.PID, Started: id.Started}}
		}), nil
	}
	return terminate(id, take, 900)
}

func TestTerminateEnforcesTheRules(t *testing.T) {
	cases := []struct {
		name     string
		e        entry
		services []string
		extra    func(h *helper) []entry
		want     error
	}{
		{"hosts a service", entry{ParentPID: 1, Name: "svchost.exe"}, []string{"Dnscache"}, nil, ErrService},
		{"critical name", entry{ParentPID: 1, Name: "LSASS.exe"}, nil, nil, ErrProtected},
		{"ancestor of this program", entry{ParentPID: 1, Name: "parent.exe"}, nil,
			func(h *helper) []entry { return []entry{{PID: 900, ParentPID: h.pid, Name: "self.exe"}} }, ErrOwnAncestor},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := startHelper(t)
			var extra []entry
			if c.extra != nil {
				extra = c.extra(h)
			}
			err := terminateWith(t, h, c.e, c.services, extra...)
			if !errors.Is(err, c.want) {
				t.Fatalf("got %v want %v", err, c.want)
			}
			h.mustBeRunning(t)
		})
	}
}
