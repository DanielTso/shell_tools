// Package winproc reads what Windows knows about processes and is the only
// place in the repo that stops one. A process is identified by PID and start
// time together, because PIDs are reused.
package winproc

import (
	"sort"
	"strings"
	"sync"
	"time"
)

// ID names one process for as long as it lives. Started is zero when it could
// not be read.
type ID struct {
	PID     uint32
	Started time.Time
}

// Info is what is known about one process. Details that could not be read are
// left empty; each is read separately, so one denied read loses only itself.
type Info struct {
	ID
	ParentPID   uint32
	Name        string // without .exe
	Path        string
	CommandLine string
	Folder      string // working folder, no trailing backslash except for a drive root
	Session     uint32
	Services    []string
	NeedsAdmin  bool // folder could not be read because access was denied
}

// entry is one line of the process list.
type entry struct {
	PID, ParentPID uint32
	Name           string // as listed, usually with .exe
}

// Snapshot is the process list at one moment. Details are read on demand and
// cached, so taking a snapshot stays cheap.
type Snapshot struct {
	order    []uint32
	entries  map[uint32]entry
	children map[uint32][]uint32
	services map[uint32][]string
	load     func(entry) Info
	taken    time.Time // a process that started after this is not in the snapshot; zero means no limit

	mu    sync.Mutex
	cache map[uint32]Info
	gone  map[uint32]bool // listed, but started after the snapshot time
}

func newSnapshot(entries []entry, services map[uint32][]string, load func(entry) Info) *Snapshot {
	s := &Snapshot{
		entries:  make(map[uint32]entry, len(entries)),
		children: make(map[uint32][]uint32),
		services: services,
		load:     load,
		cache:    make(map[uint32]Info),
		gone:     make(map[uint32]bool),
	}
	for _, e := range entries {
		if _, dup := s.entries[e.PID]; dup {
			continue
		}
		s.entries[e.PID] = e
		s.order = append(s.order, e.PID)
	}
	for _, pid := range s.order {
		e := s.entries[pid]
		if e.ParentPID != pid { // a process that is its own parent has no children path
			s.children[e.ParentPID] = append(s.children[e.ParentPID], pid)
		}
	}
	return s
}

// baseName removes a trailing .exe in any letter case.
func baseName(n string) string {
	if len(n) > 4 && strings.EqualFold(n[len(n)-4:], ".exe") {
		return n[:len(n)-4]
	}
	return n
}

// info returns the cached details for pid, reading them on first use.
func (s *Snapshot) info(pid uint32) (Info, bool) {
	e, ok := s.entries[pid]
	if !ok {
		return Info{}, false
	}
	s.mu.Lock()
	if s.gone[pid] {
		s.mu.Unlock()
		return Info{}, false
	}
	if in, ok := s.cache[pid]; ok {
		s.mu.Unlock()
		return in, true
	}
	s.mu.Unlock()

	in := s.load(e) // read outside the lock: it can be slow
	if !s.taken.IsZero() && !in.Started.IsZero() && in.Started.After(s.taken) {
		// Started after the list was taken, so this PID was reused: the process
		// that was listed is gone, and this one is a stranger.
		s.mu.Lock()
		s.gone[pid] = true
		s.mu.Unlock()
		return Info{}, false
	}
	in.PID = e.PID
	in.ParentPID = e.ParentPID
	if in.Name == "" {
		in.Name = baseName(e.Name)
	}
	if sv := s.services[pid]; len(sv) > 0 {
		in.Services = append([]string(nil), sv...)
		sort.Strings(in.Services)
	}
	s.mu.Lock()
	s.cache[pid] = in
	s.mu.Unlock()
	return in, true
}

// Lookup returns the details of pid.
func (s *Snapshot) Lookup(pid uint32) (Info, bool) { return s.info(pid) }

// All returns the details of every process in the snapshot, sorted by PID. It
// is Lookup for each listed PID, through the same cache. A process that started
// after the snapshot is left out; one that cannot be read is kept, with
// NeedsAdmin set where that was the reason. It is never nil.
func (s *Snapshot) All() []Info {
	pids := append([]uint32(nil), s.order...)
	sort.Slice(pids, func(i, j int) bool { return pids[i] < pids[j] })
	out := make([]Info, 0, len(pids))
	for _, pid := range pids {
		if in, ok := s.info(pid); ok {
			out = append(out, in)
		}
	}
	return out
}

// Descendants returns every process below pid, deepest first, not including
// pid itself. A process counts as a child only if both start times are known
// and it started at or after its parent: otherwise the parent PID may have
// been reused and the "child" is a stranger. PID loops end.
func (s *Snapshot) Descendants(pid uint32) []Info {
	root, ok := s.info(pid)
	if !ok {
		return nil
	}
	type node struct {
		in    Info
		depth int
	}
	var found []node
	seen := map[uint32]bool{pid: true}
	var walk func(parent Info, depth int)
	walk = func(parent Info, depth int) {
		for _, cpid := range s.children[parent.PID] {
			if seen[cpid] {
				continue
			}
			c, ok := s.info(cpid)
			if !ok || c.Started.IsZero() || parent.Started.IsZero() || c.Started.Before(parent.Started) {
				continue
			}
			seen[cpid] = true
			found = append(found, node{c, depth})
			walk(c, depth+1)
		}
	}
	walk(root, 1)
	sort.SliceStable(found, func(i, j int) bool {
		if found[i].depth != found[j].depth {
			return found[i].depth > found[j].depth
		}
		return found[i].in.PID < found[j].in.PID
	})
	out := make([]Info, len(found))
	for i, n := range found {
		out[i] = n.in
	}
	return out
}

// folderClean drops a trailing backslash unless the path is a drive root.
func folderClean(p string) string {
	if len(p) > 3 && strings.HasSuffix(p, `\`) {
		return strings.TrimRight(p, `\`)
	}
	return p
}
