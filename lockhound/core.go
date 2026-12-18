package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/DanielTso/shell_tools/internal/locks"
	"github.com/DanielTso/shell_tools/internal/winproc"
)

// How a process is holding the path.
type How string

const (
	WorkingFolder How = "working folder"
	FileOpen      How = "file open"
)

// Target is what the user asked about. Path is absolute and canonical: no links,
// no short names.
type Target struct {
	Path       string
	Folder     bool
	OnlineOnly bool // a file that is not on this PC, so it is never opened
	// Looked is the part of Path that was looked at. It is the same as Path,
	// except below an online-only part: then it is that part, and Path keeps what
	// was typed after it. Nothing is ever asked about a path with an unread part in
	// it. Empty means the same as Path.
	Looked string
	// Walk is the path with no link in it that was walked to reach the target. It
	// is empty when that is the same as Path. It differs when Windows gives the
	// true path of a folder through a mount point: a volume mounted in a folder.
	// That path has a link in it, so everything is looked at through Walk, which
	// can be \\?\Volume{...}\..., and Path is for showing, comparing and asking
	// Restart Manager. Looked is in the form of Walk.
	Walk string
}

// walk is the path to look at: Walk, or Path when it is not set.
func (t Target) walk() string {
	if t.Walk == "" {
		return t.Path
	}
	return t.Walk
}

// show turns a path below the target in the form of Walk into the form of Path.
func (t Target) show(p string) string { return swapRoot(t.Walk, t.Path, p) }

// toWalk turns a path below the target in the form of Path into the form of Walk.
func (t Target) toWalk(p string) string { return swapRoot(t.Path, t.Walk, p) }

// swapRoot puts to in place of from at the start of p. A path that is not below
// from is returned as it is. With no Walk there is nothing to swap.
func swapRoot(from, to, p string) string {
	if t := strings.TrimSpace(from); t == "" || to == "" {
		return p
	}
	rel, ok := Inside(from, p)
	switch {
	case !ok:
		return p
	case rel == ".":
		return to
	}
	return joinPath(to, rel)
}

// shownSource is a Source that gives Restart Manager the form of a path that the
// user typed, while everything else is looked at in the link-free form.
type shownSource struct {
	Source
	t Target
}

func (s shownSource) Holders(files []string) ([]locks.Holder, error) {
	shown := make([]string, len(files))
	for i, f := range files {
		shown[i] = s.t.show(f)
	}
	return s.Source.Holders(shown)
}

// forTarget is src, made to ask Restart Manager in the form of t.Path when t has
// a second form to look through.
func forTarget(src Source, t Target) Source {
	if t.Walk == "" {
		return src
	}
	return shownSource{Source: src, t: t}
}

// looked is Looked, or Path when it is not set.
func (t Target) looked() string {
	if t.Looked == "" {
		return t.Path
	}
	return t.Looked
}

// Entry is one name in a folder.
type Entry struct {
	Name                  string
	Dir, Link, OnlineOnly bool
}

// Processes is what lockhound needs to know about running processes.
// *winproc.Snapshot satisfies it.
type Processes interface {
	Lookup(pid uint32) (winproc.Info, bool)
	All() []winproc.Info
	CanTerminate(pid uint32) error
}

// Folder is an open folder that was reached without following a link. Nothing
// is opened again by its name: its entries are read through its own handle, and
// a subfolder is opened relative to it.
type Folder interface {
	Entries() ([]Entry, error)
	// Child opens a subfolder relative to this one. errBecameLink when it is a
	// link now, errBecameOnlineOnly when it is not on this PC now.
	Child(name string) (Folder, error)
	Close()
}

// errBecameLink says a folder was a plain folder when its parent was listed and
// is a link when it is opened. It is skipped like any link.
var errBecameLink = errors.New("a folder in the path became a link")

// errBecameOnlineOnly says the same of a folder that is now online-only. It is
// not opened.
var errBecameOnlineOnly = errors.New("a folder became online-only")

// FileState is what a look at a file, just before a question, found.
type FileState int

const (
	filePlain      FileState = iota // ask about it
	fileGone                        // not there now: ask, as today
	fileOnlineOnly                  // never asked
	fileLink                        // it, or a folder on the way to it, is a link now
	fileUnreadable                  // it could not be looked at
)

// Source reaches the machine. Tests use fakes.
type Source interface {
	// OpenFolder opens a folder for listing. path has no link in it: it is walked
	// from its drive without following, and a link found now is errBecameLink.
	OpenFolder(path string) (Folder, error)
	// States looks at files, which are all below root, just before a question.
	// Each folder is opened once, from root, without following a link. No file is
	// opened.
	States(root string, files []string) []FileState
	Holders(files []string) ([]locks.Holder, error)
	Processes() (Processes, error)
	Canonical(folder string) string // the folder's true path; "" when it cannot be told
	Exists(path string) bool
}

// Finding is one process holding the path in one way.
type Finding struct {
	Proc    winproc.Info
	How     How
	Path    string // the file held, or the working folder
	System  bool
	Refused error // why it must not be stopped; nil when it may be
}

// Env is what the program knows about itself.
type Env struct {
	Self       uint32 // this program's PID: it never lists itself
	WindowsDir string // such as C:\Windows
}

// errSystem is the refusal for a Windows process that is not on winproc's list
// of critical ones, but is a part of Windows.
var errSystem = errors.New("is a Windows system process")

// Inside reports whether path is root or below it, comparing whole path parts
// without regard to letter case. A leading \\?\ and a trailing backslash are
// ignored. rel is the part below root, with "." for root itself, so C:\dev\foo
// is not inside C:\dev\foobar.
func Inside(root, path string) (rel string, ok bool) {
	rp, pp := pathParts(root), pathParts(path)
	if len(rp) == 0 || len(pp) < len(rp) {
		return "", false
	}
	for i := range rp {
		if !strings.EqualFold(rp[i], pp[i]) {
			return "", false
		}
	}
	if len(pp) == len(rp) {
		return ".", true
	}
	return strings.Join(pp[len(rp):], `\`), true
}

// pathParts splits a Windows path into its parts. A network path keeps a first
// part of two backslashes, so it cannot be mistaken for a drive.
func pathParts(p string) []string {
	p = strings.ReplaceAll(p, "/", `\`)
	p = strings.TrimPrefix(p, `\\?\`)
	var out []string
	if strings.HasPrefix(p, `\\`) {
		out = append(out, `\\`)
	}
	for _, s := range strings.Split(p, `\`) {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// stripExe removes a trailing .exe in any letter case.
func stripExe(n string) string {
	if len(n) > 4 && strings.EqualFold(n[len(n)-4:], ".exe") {
		return n[:len(n)-4]
	}
	return n
}

// Resolve names the process that Restart Manager says holds path. ps must be a
// snapshot taken after the lookup. A process is accepted only if the snapshot
// holds the same process, by PID and start time together.
func Resolve(h locks.Holder, path string, ps Processes, env Env) (Finding, bool) {
	if h.PID == env.Self {
		return Finding{}, false
	}
	in, ok := ps.Lookup(h.PID)
	if !ok {
		return Finding{}, false // it ended
	}
	unknownStart := in.Started.IsZero()
	switch {
	case unknownStart:
		// The snapshot could not read this process, so it cannot be shown to be
		// the one Restart Manager means. Use what Restart Manager says about it,
		// and nothing of the snapshot's except the session.
		in = winproc.Info{
			ID:         h.ID,
			Name:       stripExe(h.App),
			Services:   append([]string{}, h.Services...),
			Session:    in.Session,
			NeedsAdmin: true,
		}
	case !in.Started.Equal(h.Started):
		return Finding{}, false // the PID was reused: that process has ended
	}
	f := Finding{Proc: in, How: FileOpen, Path: path}
	judge(&f, ps, env, unknownStart)
	return f, true
}

// judge decides whether f is a system process and whether it may be stopped.
func judge(f *Finding, ps Processes, env Env, unknownStart bool) {
	in := f.Proc
	cerr := ps.CanTerminate(in.PID)
	who := fmt.Sprintf("PID %d, %s", in.PID, in.Name)
	f.System = len(in.Services) > 0 ||
		errors.Is(cerr, winproc.ErrProtected) ||
		underDir(in.Path, env.WindowsDir) ||
		in.Session == 0 // a process we merely cannot read is not a system process: the session decides
	switch {
	case len(in.Services) > 0:
		f.Refused = fmt.Errorf("%w: %s (%s)", winproc.ErrService, strings.Join(in.Services, ", "), who)
	case errors.Is(cerr, winproc.ErrProtected):
		f.Refused = cerr
	case f.System:
		f.Refused = fmt.Errorf("%w (%s)", errSystem, who)
	case cerr != nil:
		f.Refused = cerr
	case unknownStart:
		f.Refused = fmt.Errorf("%w (%s)", winproc.ErrNeedsAdmin, who)
	}
}

// underDir reports whether path is inside dir, by whole path parts, so that
// C:\WindowsApps is not inside C:\Windows.
func underDir(path, dir string) bool {
	if path == "" || dir == "" {
		return false
	}
	rel, ok := Inside(dir, path)
	return ok && rel != "."
}

// Folders finds the processes whose working folder is inside the target. It
// does nothing for a file. The program itself is left out. skipped counts
// processes whose working folder could not be read, or whose true place could not be told.
func Folders(src Source, t Target, ps Processes, env Env) (found []Finding, skipped int) {
	if !t.Folder {
		return nil, 0
	}
	for _, in := range ps.All() {
		if in.PID == env.Self {
			continue
		}
		if in.NeedsAdmin {
			skipped++
		}
		if in.Folder == "" {
			continue
		}
		// Windows keeps a working folder as it was typed: upper case, a short name
		// or through a junction. Even a folder that is inside by its text may lead
		// elsewhere through a junction, so only the true path decides.
		folder := src.Canonical(in.Folder)
		if folder == "" { // where it really is cannot be told: not listed, but said
			skipped++
			continue
		}
		if _, ok := Inside(t.Path, folder); !ok {
			continue
		}
		f := Finding{Proc: in, How: WorkingFolder, Path: folder}
		judge(&f, ps, env, in.Started.IsZero())
		found = append(found, f)
	}
	return found, skipped
}

// Row is one process holding the path in one way.
type Row struct {
	Process    string   `json:"process"`
	PID        uint32   `json:"pid"`
	How        How      `json:"how"`
	Where      string   `json:"where"` // relative to the target; "." for the target itself
	Paths      []string `json:"paths"` // every path held this way, absolute, sorted
	Folder     string   `json:"folder"`
	Command    string   `json:"command"`
	Services   []string `json:"services"`
	System     bool     `json:"system"`
	NeedsAdmin bool     `json:"needsAdmin"`
	id         winproc.ID
	exe        string // the program's path, for the details
	refused    error
}

type rowKey struct {
	pid     uint32
	started int64
	how     How
}

// BuildRows merges findings into one row per process and way of holding, sorted
// by name (ignoring case), PID, then working folder before file open.
func BuildRows(fs []Finding, t Target) []Row {
	byKey := map[rowKey]*Row{}
	var order []rowKey
	for _, f := range fs {
		k := rowKey{f.Proc.PID, f.Proc.Started.UnixNano(), f.How}
		r := byKey[k]
		if r == nil {
			r = &Row{
				Process: f.Proc.Name, PID: f.Proc.PID, How: f.How,
				Folder: f.Proc.Folder, Command: f.Proc.CommandLine,
				Services: append([]string{}, f.Proc.Services...),
				System:   f.System, NeedsAdmin: f.Proc.NeedsAdmin,
				id: f.Proc.ID, exe: f.Proc.Path, refused: f.Refused, Paths: []string{},
			}
			byKey[k] = r
			order = append(order, k)
		}
		if f.Refused != nil && r.refused == nil {
			r.refused = f.Refused
		}
		if f.Path != "" && !contains(r.Paths, f.Path) {
			r.Paths = append(r.Paths, f.Path)
		}
	}
	rows := make([]Row, 0, len(order))
	for _, k := range order {
		r := byKey[k]
		sort.Strings(r.Paths)
		if len(r.Paths) > 0 {
			r.Where = where(t, r.Paths[0])
		} else {
			r.Where = "."
		}
		rows = append(rows, *r)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if an, bn := strings.ToLower(a.Process), strings.ToLower(b.Process); an != bn {
			return an < bn
		}
		if a.PID != b.PID {
			return a.PID < b.PID
		}
		if a.How != b.How {
			return a.How == WorkingFolder
		}
		return a.id.Started.Before(b.id.Started)
	})
	return rows
}

// where words a held path relative to the target.
func where(t Target, path string) string {
	if !t.Folder {
		return filepath.Base(path)
	}
	if rel, ok := Inside(t.Path, path); ok {
		return rel
	}
	return path
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}
