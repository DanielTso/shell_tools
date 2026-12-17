package main

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/DanielTso/shell_tools/internal/winproc"
)

// Listener is one listening TCP socket.
type Listener struct {
	Port    uint16
	PID     uint32
	Address string
}

// Row is one process listening on one port, with every address it uses.
type Row struct {
	Port       uint16   `json:"port"`
	PID        uint32   `json:"pid"`
	Process    string   `json:"process"`
	Folder     string   `json:"folder"`
	Command    string   `json:"command"`
	Addresses  []string `json:"addresses"`
	Services   []string `json:"services"`
	System     bool     `json:"system"`
	NeedsAdmin bool     `json:"needsAdmin"`
	id         winproc.ID
}

// Processes is what portreaper needs to know about running processes.
// *winproc.Snapshot satisfies it.
type Processes interface {
	Lookup(pid uint32) (winproc.Info, bool)
	Descendants(pid uint32) []winproc.Info
	CanTerminate(pid uint32) error
}

// Source supplies listeners and processes. Tests use fakes.
type Source interface {
	Listeners() ([]Listener, error)
	Processes() (Processes, error)
}

type rowKey struct {
	port uint16
	pid  uint32
}

// BuildRows merges listeners into one row per process and port, looks up each
// process and sorts by port, then PID. windowsDir is the Windows folder, used
// to spot Windows' own programs.
func BuildRows(ls []Listener, ps Processes, windowsDir string) []Row {
	byKey := map[rowKey]*Row{}
	var keys []rowKey
	for _, l := range ls {
		k := rowKey{l.Port, l.PID}
		r := byKey[k]
		if r == nil {
			r = &Row{Port: l.Port, PID: l.PID, Addresses: []string{}, Services: []string{}}
			byKey[k] = r
			keys = append(keys, k)
		}
		if l.Address != "" && !contains(r.Addresses, l.Address) {
			r.Addresses = append(r.Addresses, l.Address)
		}
	}
	rows := make([]Row, 0, len(keys))
	for _, k := range keys {
		r := byKey[k]
		sort.Strings(r.Addresses)
		fill(r, ps, windowsDir)
		rows = append(rows, *r)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Port != rows[j].Port {
			return rows[i].Port < rows[j].Port
		}
		return rows[i].PID < rows[j].PID
	})
	return rows
}

func fill(r *Row, ps Processes, windowsDir string) {
	in, ok := ps.Lookup(r.PID)
	if !ok {
		r.Process = "(exited)" // listed, then gone before it could be read
		return
	}
	r.id = in.ID
	r.Process = in.Name
	r.Folder = in.Folder
	r.Command = in.CommandLine
	r.NeedsAdmin = in.NeedsAdmin
	if len(in.Services) > 0 {
		r.Services = in.Services
	}
	// A process we merely cannot read is not a system process: the session decides.
	r.System = len(in.Services) > 0 ||
		errors.Is(ps.CanTerminate(r.PID), winproc.ErrProtected) ||
		underDir(in.Path, windowsDir) ||
		in.Session == 0
}

// underDir reports whether path is inside dir, comparing whole path parts so
// that C:\WindowsApps is not inside C:\Windows.
func underDir(path, dir string) bool {
	if path == "" || dir == "" {
		return false
	}
	dir = strings.TrimRight(strings.ToLower(dir), `\`) + `\`
	return strings.HasPrefix(strings.ToLower(path), dir)
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// Filter selects rows. A port other than 0 matches that port exactly and also
// shows system rows, because the user asked for that port. Otherwise system
// rows are hidden unless showSystem is set. text matches port, process, folder
// and command, ignoring case.
func Filter(rows []Row, showSystem bool, port uint16, text string) []Row {
	text = strings.ToLower(strings.TrimSpace(text))
	out := make([]Row, 0, len(rows))
	for _, r := range rows {
		if port != 0 {
			if r.Port != port {
				continue
			}
		} else if r.System && !showSystem {
			continue
		}
		if text != "" && !r.matches(text) {
			continue
		}
		out = append(out, r)
	}
	return out
}

func (r Row) matches(lower string) bool {
	for _, s := range []string{strconv.Itoa(int(r.Port)), r.Process, r.Folder, r.Command} {
		if strings.Contains(strings.ToLower(s), lower) {
			return true
		}
	}
	return false
}

// ParsePort reads a port argument. It must be a whole number from 1 to 65535.
func ParsePort(s string) (uint16, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 65535 {
		return 0, errors.New("port must be a number from 1 to 65535, got " + strconv.Quote(s))
	}
	return uint16(n), nil
}

// clock is the time source for the "before the listener table was read"
// stamp. A variable so that tests can set it.
var clock = time.Now

// loadRows reads the machine once and builds the rows. The time is stamped
// before the listener table is read, and a process that started after it is
// left out: its PID was reused, so it is not the process that was listening.
// A failed stamp errs the safe way, hiding a new process for one refresh.
func loadRows(src Source, windowsDir string) ([]Row, Processes, error) {
	before := clock()
	ls, err := src.Listeners()
	if err != nil {
		return nil, nil, err
	}
	ps, err := src.Processes()
	if err != nil {
		return nil, nil, fmt.Errorf("read processes: %w", err)
	}
	rows := BuildRows(ls, ps, windowsDir)
	kept := rows[:0]
	for _, r := range rows {
		if !r.id.Started.IsZero() && r.id.Started.After(before) {
			continue
		}
		kept = append(kept, r)
	}
	return kept, ps, nil
}
