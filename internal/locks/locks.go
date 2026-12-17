// Package locks asks the Windows Restart Manager which processes hold a group
// of files open. It uses the lookup calls only: it never asks any program to
// close, and never restarts anything.
//
// One call names the holders of the whole group, not of each file. A folder, a
// file that cannot be opened, or a path of 260 characters makes the whole call
// fail without results, so callers that need to know which file is held split
// the group themselves.
package locks

import (
	"errors"
	"fmt"
	"sort"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"github.com/DanielTso/shell_tools/internal/winproc"
)

// Holder is one process that holds at least one of the files.
type Holder struct {
	winproc.ID          // PID and start time, as Restart Manager reports them
	App        string   // Restart Manager's name, such as "Windows Explorer" or "node.exe"
	Services   []string // services it hosts, sorted; never nil
}

var (
	// ErrUnavailable means Windows could not answer at all. It is not about one
	// file, so splitting the group does not help: try again later.
	ErrUnavailable = errors.New("the Windows lock lookup is not available right now")
	// ErrPathTooLong means a path has 260 characters or more and has no short
	// (8.3) name to use instead.
	ErrPathTooLong = errors.New("path is too long for the lock lookup and has no short name")
)

// RM_PROCESS_INFO and RM_UNIQUE_PROCESS, byte for byte. Their sizes are checked
// by a test, because a wrong size would corrupt memory without any error.
type uniqueProcess struct {
	pid   uint32
	start windows.Filetime
}

type processInfo struct {
	process     uniqueProcess
	appName     [256]uint16
	svcName     [64]uint16
	appType     uint32
	appStatus   uint32
	tsSession   uint32
	restartable int32
}

const (
	rmService = 3 // RM_APP_TYPE: RmService

	errOutOfMemory = 14  // ERROR_OUTOFMEMORY
	errSemTimeout  = 121 // ERROR_SEM_TIMEOUT
	errMaxSessions = 353 // ERROR_MAX_SESSIONS_REACHED
)

// rmError turns a result code from Restart Manager into an error. Codes that
// say Windows cannot answer at all wrap ErrUnavailable. Every other code is
// wrapped as the plain system error, so errors.Is(err,
// windows.ERROR_ACCESS_DENIED) works.
func rmError(call string, code uint32) error {
	if code == 0 {
		return nil
	}
	errno := syscall.Errno(code)
	switch code {
	case errOutOfMemory, errSemTimeout, errMaxSessions:
		return fmt.Errorf("%w: %s: %w", ErrUnavailable, call, errno)
	}
	return fmt.Errorf("%s: %w", call, errno)
}

// merge joins entries of one process into one Holder. Restart Manager lists a
// process once per service it hosts, so one svchost can appear many times. The
// process is told apart by PID and start time together, because PIDs are reused.
func merge(infos []processInfo) []Holder {
	type key struct {
		pid   uint32
		start int64
	}
	type acc struct {
		h    Holder
		rank int // how good the name is: 2 a program, 1 a service, 0 none
	}
	byKey := map[key]*acc{}
	var order []*acc
	for _, in := range infos {
		ft := in.process.start
		k := key{in.process.pid, ft.Nanoseconds()}
		a := byKey[k]
		if a == nil {
			a = &acc{h: Holder{
				ID:       winproc.ID{PID: k.pid, Started: time.Unix(0, k.start)},
				Services: []string{},
			}}
			byKey[k] = a
			order = append(order, a)
		}
		name := windows.UTF16ToString(in.appName[:])
		rank := 0
		switch {
		case name == "":
		case in.appType == rmService:
			rank = 1
		default:
			rank = 2
		}
		if rank > a.rank {
			a.h.App, a.rank = name, rank
		}
		if svc := windows.UTF16ToString(in.svcName[:]); svc != "" && !hasString(a.h.Services, svc) {
			a.h.Services = append(a.h.Services, svc)
		}
	}
	out := make([]Holder, 0, len(order))
	for _, a := range order {
		sort.Strings(a.h.Services)
		out = append(out, a.h)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].PID != out[j].PID {
			return out[i].PID < out[j].PID
		}
		return out[i].Started.Before(out[j].Started)
	})
	return out
}

func hasString(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}
