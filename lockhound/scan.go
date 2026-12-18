package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/DanielTso/shell_tools/internal/locks"
	"github.com/DanielTso/shell_tools/internal/ui"
)

// Numbers measured on this machine (see the plan): batches of 100 are as fast as
// bigger ones and give results five times sooner; splitting a batch with a hit
// into 8 parts took about half the time of halving it; more than 8 workers were
// no faster, and installers share the 64 Restart Manager sessions.
const (
	maxFiles       = 50000
	batchSize      = 100
	splitInto      = 8
	scanWorkers    = 8
	recheckWorkers = 4
)

// unavailableWait is how long to wait before asking again when Windows cannot
// answer. A variable so that tests can shorten it.
var unavailableWait = 200 * time.Millisecond

const unavailableRetries = 3

// maxSessions is how many Restart Manager sessions this program may have open at
// once: its scan workers and its recheck workers. Windows allows 64 for the
// whole machine and installers need some. A lookup that hangs keeps its session
// and cannot be cancelled, so the limit is on the lookups themselves.
const maxSessions = scanWorkers + recheckWorkers

type sessionSlots struct{}

// withSessionLimit makes lookups under ctx share n sessions.
func withSessionLimit(ctx context.Context, n int) context.Context {
	return context.WithValue(ctx, sessionSlots{}, make(chan struct{}, n))
}

// errStateChanged says a file turned online-only, or into a link, or could no
// longer be looked at, while a lookup waited to be retried. The caller leaves it
// out and asks again.
var errStateChanged = errors.New("a file changed while a lookup waited")

// errNotLookedAt is the reason of a file that could not be looked at.
var errNotLookedAt = errors.New("the file could not be looked at")

// rootOf is the folder that the files of a target are below: the folder itself,
// or the folder a file is in.
func rootOf(t Target) string {
	if t.Folder {
		return t.walk()
	}
	return filepath.Dir(t.walk())
}

// Counts is what a scan has seen so far.
type Counts struct {
	Total      int   // files that will be checked
	Checked    int   // files checked, including those that could not be read
	OnlineOnly int   // files and folders skipped because checking could download them
	Unreadable int   // files and folders that could not be read
	Verified   int   // files that were asked about and answered, held or not
	FirstErr   error // why the first file or folder could not be read
	Capped     bool
}

// notChecked says when nothing could be checked at all: something could not be
// read and not one file was answered. Then "nothing found" would be a claim
// that was never tested. msg is a sentence for the screen, and reason is the
// error alone. Both are empty when something was checked, or nothing needed to be.
func notChecked(t Target, c Counts) (msg, reason string) {
	if c.Unreadable == 0 || c.Verified > 0 {
		return "", ""
	}
	reason = "the reason is unknown"
	if c.FirstErr != nil {
		reason = c.FirstErr.Error()
	}
	if t.Folder {
		return "No file in this folder could be checked: " + ui.Clean(reason), reason
	}
	return "This file could not be checked: " + ui.Clean(reason), reason
}

// Event is one step of a scan. Counts are the totals so far, and Found holds
// only what is new in this step.
type Event struct {
	Counts
	Found []Finding
	Done  bool
	Err   error
}

// afterLevel is for tests: List calls it after the folders of each level are
// listed and before their subfolders are opened, with the level's number from 0.
var afterLevel func(level int)

// openFolder is a folder that List holds open, with the names of the subfolders
// its listing gave.
type openFolder struct {
	f    Folder
	path string
	subs []string
}

// List names the files below root, level by level so that shallow files come
// first. It skips links, so a loop of junctions ends. It skips online-only files
// and folders and counts them, and counts folders it cannot read. Every file
// seen counts towards limit, online-only ones too; at the limit it stops and
// sets Capped. It returns an error only when root itself cannot be read.
//
// Every folder is opened relative to the folder it was listed in, and listed
// through its own handle, so a folder that is swapped for a link after its
// parent was listed is found out when it is opened and is skipped. The folders
// of one level are held open until their subfolders are opened, and every folder
// is closed again before List returns.
func List(ctx context.Context, src Source, root string, limit int) (files []string, c Counts, err error) {
	rootFolder, err := src.OpenFolder(root)
	if err != nil {
		return nil, c, err
	}
	level := []*openFolder{{f: rootFolder, path: root}}
	var next []*openFolder
	defer func() { // every path out of here lets go of what is still open
		for _, group := range [][]*openFolder{level, next} {
			for _, d := range group {
				if d.f != nil {
					d.f.Close()
				}
			}
		}
	}()
	seen := 0
	for lvl := 0; len(level) > 0; lvl++ {
		for _, d := range level {
			if err := ctx.Err(); err != nil {
				c.Total = len(files)
				return files, c, err
			}
			entries, rerr := d.f.Entries()
			if rerr != nil {
				if lvl == 0 {
					return nil, c, rerr
				}
				c.Unreadable++
				if c.FirstErr == nil {
					c.FirstErr = rerr
				}
				continue
			}
			for _, e := range entries {
				if e.Link {
					continue
				}
				if e.Dir {
					if e.OnlineOnly {
						c.OnlineOnly++
					} else {
						d.subs = append(d.subs, e.Name)
					}
					continue
				}
				if seen >= limit {
					c.Capped = true
					c.Total = len(files)
					return files, c, nil
				}
				seen++
				if e.OnlineOnly {
					c.OnlineOnly++
					continue
				}
				files = append(files, filepath.Join(d.path, e.Name))
			}
		}
		if afterLevel != nil {
			afterLevel(lvl)
		}
		next = next[:0:0]
		for _, d := range level {
			for _, name := range d.subs {
				if err := ctx.Err(); err != nil {
					c.Total = len(files)
					return files, c, err
				}
				child, cerr := d.f.Child(name)
				switch {
				case errors.Is(cerr, errBecameLink):
					// Skipped like a link seen in the listing: nothing is counted.
				case errors.Is(cerr, errBecameOnlineOnly):
					c.OnlineOnly++
				case cerr != nil:
					c.Unreadable++
					if c.FirstErr == nil {
						c.FirstErr = cerr
					}
				default:
					next = append(next, &openFolder{f: child, path: filepath.Join(d.path, name)})
				}
			}
			d.f.Close()
			d.f = nil
		}
		level, next = next, nil
	}
	c.Total = len(files)
	return files, c, nil
}

// stateChanged is the error of a question that was not asked because, at the
// look made just before it, a file was not plain or gone. It says which files,
// and is errStateChanged.
type stateChanged struct{ states []FileState }

func (e *stateChanged) Error() string { return errStateChanged.Error() }

func (e *stateChanged) Is(target error) bool { return target == errStateChanged }

// askHolders asks Restart Manager about files, which are all below root. Every
// question is preceded by a look at the files, made after the question has its
// session slot, so that no waiting lies between the look and the question. A
// file that is online-only, a link, or could not be looked at is not asked
// about: the answer is a *stateChanged, which is errStateChanged. When Windows
// cannot answer at all, splitting the group would not help, so it waits and asks
// again, three times, each time after a new look, and then gives up with the error.
func askHolders(ctx context.Context, src Source, root string, files []string) ([]locks.Holder, error) {
	for try := 0; ; try++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		hs, err := lookAndAsk(ctx, src, root, files)
		if errors.Is(err, errSessionWait) {
			return nil, ctx.Err()
		}
		if !errors.Is(err, locks.ErrUnavailable) || try == unavailableRetries {
			return hs, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(unavailableWait):
		}
	}
}

// stateAt is states[i], or fileUnreadable when the source gave fewer answers than files.
func stateAt(states []FileState, i int) FileState {
	if i < len(states) {
		return states[i]
	}
	return fileUnreadable
}

var errSessionWait = errors.New("waiting for a session ended")

// lookAndAsk waits for one of the session slots in ctx, looks at the files, and
// asks Restart Manager if every file is plain or gone. A call that never returns
// keeps its slot, and so cannot be added to without end.
func lookAndAsk(ctx context.Context, src Source, root string, files []string) ([]locks.Holder, error) {
	if slots, _ := ctx.Value(sessionSlots{}).(chan struct{}); slots != nil {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return nil, errSessionWait
		}
		defer func() { <-slots }()
	}
	got := src.States(root, files)
	states := make([]FileState, len(files))
	bad := false
	for i := range files {
		states[i] = stateAt(got, i)
		if states[i] != filePlain && states[i] != fileGone {
			bad = true
		}
	}
	if bad {
		return nil, &stateChanged{states: states}
	}
	return src.Holders(files)
}

// Search finds who holds which of files, which should be one batch, all below
// root. Just before each question it looks at each file again, and leaves out
// those that are online-only, because asking about a file opens it, and those
// that are, or are below, a link now, or could not be looked at: those are
// counted as unreadable, with the reason. A group with a hit, or with an error
// such as one denied file, is split into 8 parts and each part asked again,
// until single files are named. A single file that gives an error counts as
// unreadable. An error means Windows could not answer, or ctx ended.
func Search(ctx context.Context, src Source, root string, files []string) (held map[string][]locks.Holder, c Counts, err error) {
	held = map[string][]locks.Holder{}
	err = search(ctx, src, root, files, held, &c)
	return held, c, err
}

func search(ctx context.Context, src Source, root string, files []string, held map[string][]locks.Holder, c *Counts) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(files) == 0 {
		return nil
	}
	hs, err := askHolders(ctx, src, root, files)
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	var changed *stateChanged
	if errors.As(err, &changed) {
		// The look found files that must not be asked about. They are counted and
		// left out, and the others are asked again after a new look. Each repeat
		// leaves out at least one file, so this ends.
		keep := make([]string, 0, len(files))
		for i, f := range files {
			switch changed.states[i] {
			case fileOnlineOnly:
				c.OnlineOnly++
			case fileLink:
				c.unreadable(errBecameLink)
			case fileUnreadable:
				c.unreadable(errNotLookedAt)
			default:
				keep = append(keep, f)
			}
		}
		return search(ctx, src, root, keep, held, c)
	}
	if errors.Is(err, locks.ErrUnavailable) {
		return err
	}
	if err == nil && len(hs) == 0 {
		c.Checked += len(files)
		c.Verified += len(files)
		return nil
	}
	if len(files) == 1 {
		c.Checked++
		if err != nil {
			c.Unreadable++
			if c.FirstErr == nil {
				c.FirstErr = err
			}
		} else {
			c.Verified++
			held[files[0]] = hs
		}
		return nil
	}
	size := (len(files) + splitInto - 1) / splitInto
	for i := 0; i < len(files); i += size {
		if err := search(ctx, src, root, files[i:min(i+size, len(files))], held, c); err != nil {
			return err
		}
	}
	return nil
}

// unreadable counts a file that was checked in the sense that it was looked at,
// and could not be read.
func (c *Counts) unreadable(why error) {
	c.Checked++
	c.Unreadable++
	if c.FirstErr == nil {
		c.FirstErr = why
	}
}

// resolveHeld names the processes behind a Search result, from one snapshot.
func resolveHeld(src Source, held map[string][]locks.Holder, env Env) ([]Finding, error) {
	if len(held) == 0 {
		return nil, nil
	}
	ps, err := src.Processes()
	if err != nil {
		return nil, fmt.Errorf("read processes: %w", err)
	}
	return resolveWith(held, ps, env), nil
}

func resolveWith(held map[string][]locks.Holder, ps Processes, env Env) []Finding {
	files := make([]string, 0, len(held))
	for f := range held {
		files = append(files, f)
	}
	sort.Strings(files)
	var out []Finding
	for _, file := range files {
		for _, h := range held[file] {
			if f, ok := Resolve(h, file, ps, env); ok {
				out = append(out, f)
			}
		}
	}
	return out
}

// Scan checks a file, or every file in a folder, and reports as batches finish.
// emit is never called twice at the same time, and not at all once ctx has
// ended; the last event it gets has Done set. Working folders are not part of a
// scan: DoRecheck reads those.
func Scan(ctx context.Context, src Source, t Target, env Env, emit func(Event)) {
	outer := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var mu sync.Mutex // guards emit, c and fatal
	send := func(e Event) {
		if outer.Err() == nil {
			emit(e)
		}
	}

	src = forTarget(src, t)
	searchRoot := rootOf(t)
	var files []string
	var c Counts
	switch {
	case t.OnlineOnly: // never opened, and a folder is not listed either
		send(Event{Counts: Counts{OnlineOnly: 1}, Done: true})
		return
	case t.Folder:
		var err error
		files, c, err = List(ctx, src, t.walk(), maxFiles)
		if err != nil {
			send(Event{Counts: c, Done: true, Err: err})
			return
		}
	default:
		files, c = []string{t.walk()}, Counts{Total: 1}
	}
	send(Event{Counts: c})

	var batches [][]string
	for i := 0; i < len(files); i += batchSize {
		batches = append(batches, files[i:min(i+batchSize, len(files))])
	}
	jobs := make(chan []string, len(batches))
	for _, b := range batches {
		jobs <- b
	}
	close(jobs)

	var fatal error
	var wg sync.WaitGroup
	for w := 0; w < min(scanWorkers, len(batches)); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for batch := range jobs {
				if ctx.Err() != nil {
					return
				}
				held, bc, err := Search(ctx, src, searchRoot, batch)
				found, perr := resolveHeld(src, held, env)
				for i := range found {
					found[i].Path = t.show(found[i].Path)
				}
				if err == nil {
					err = perr
				}
				mu.Lock()
				c.Checked += bc.Checked
				c.OnlineOnly += bc.OnlineOnly
				c.Unreadable += bc.Unreadable
				c.Verified += bc.Verified
				if c.FirstErr == nil {
					c.FirstErr = bc.FirstErr
				}
				if err != nil && ctx.Err() == nil && fatal == nil {
					fatal = err
					cancel() // Windows cannot answer: the other workers would only fail the same way
				}
				send(Event{Counts: c, Found: found})
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	mu.Lock()
	send(Event{Counts: c, Done: true, Err: fatal})
	mu.Unlock()
}

// Recheck is the answer to "is it still true?".
type Recheck struct {
	Old     []Finding // the findings this recheck replaces
	Now     []Finding // what is true instead
	Skipped int       // processes whose working folder could not be read
	Gone    bool      // the target no longer exists
}

type answer struct {
	holders []locks.Holder
	err     error
	dropped bool // the path is a link now, or could not be looked at: nothing is said about it
}

// DoRecheck asks again about every file in known, each on its own and four at a
// time because most are still held, and reads every working folder again so new
// ones appear too. Each file is looked at just before its own question, after
// the question has its session slot. A file that is a link now, or is below one,
// or could not be looked at, is not asked about and its finding is dropped, even
// when its process still runs. For a file target it always asks about that
// file. A file that now gives an error keeps its old findings while their
// process still runs: a file being deleted gives "access denied" while somebody
// holds it. If Windows cannot answer, it returns an error and the caller keeps
// what it has.
func DoRecheck(ctx context.Context, src Source, t Target, env Env, known []Finding) (Recheck, error) {
	r := Recheck{Old: append([]Finding(nil), known...)}
	src = forTarget(src, t)
	if !src.Exists(t.looked()) {
		r.Gone = true
		return r, nil
	}

	var files []string
	if !t.Folder {
		if !t.OnlineOnly {
			files = []string{t.Path}
		}
	} else {
		seen := map[string]bool{}
		for _, f := range known {
			if k := strings.ToLower(f.Path); f.How == FileOpen && !seen[k] {
				seen[k] = true
				files = append(files, f.Path)
			}
		}
	}

	searchRoot := rootOf(t)
	answers := make([]answer, len(files))
	idx := make(chan int, len(files))
	for i := range files {
		idx <- i
	}
	close(idx)
	var wg sync.WaitGroup
	for w := 0; w < min(recheckWorkers, len(files)); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range idx {
				if ctx.Err() != nil {
					return
				}
				// askHolders looks at the file just before the question, after the
				// question has its session slot. A file that is not plain is not asked about.
				hs, err := askHolders(ctx, src, searchRoot, []string{t.toWalk(files[i])})
				var changed *stateChanged
				switch {
				case errors.As(err, &changed):
					switch changed.states[0] {
					case fileOnlineOnly:
						answers[i].err = errors.New("online-only") // never asked
					default: // a link now, or it could not be looked at
						answers[i].dropped = true
					}
				default:
					answers[i].holders, answers[i].err = hs, err
				}
			}
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return r, err
	}
	for _, a := range answers {
		if errors.Is(a.err, locks.ErrUnavailable) {
			return r, a.err
		}
	}

	ps, err := src.Processes()
	if err != nil {
		return r, fmt.Errorf("read processes: %w", err)
	}
	for i, file := range files {
		a := answers[i]
		if a.dropped {
			continue
		}
		if a.err == nil {
			for _, h := range a.holders {
				if f, ok := Resolve(h, file, ps, env); ok {
					r.Now = Add(r.Now, []Finding{f})
				}
			}
			continue
		}
		for _, k := range known {
			if k.How != FileOpen || !strings.EqualFold(k.Path, file) {
				continue
			}
			// The process has to still be there, and be the same one. One that
			// cannot be read has no start time to compare, so it stays.
			if cur, ok := ps.Lookup(k.Proc.PID); ok && (cur.Started.IsZero() || cur.Started.Equal(k.Proc.Started)) {
				r.Now = Add(r.Now, []Finding{k})
			}
		}
	}
	wf, skipped := Folders(src, t, ps, env)
	r.Now = Add(r.Now, wf)
	r.Skipped = skipped
	return r, nil
}

type findKey struct {
	pid     uint32
	started int64
	how     How
	path    string
}

func keyOf(f Finding) findKey {
	return findKey{f.Proc.PID, f.Proc.Started.UnixNano(), f.How, strings.ToLower(f.Path)}
}

// Apply puts a recheck's answer into all. It removes what the recheck was
// given, so that a finding added since by a scan is not lost, and adds what is
// true now.
func Apply(all []Finding, r Recheck) []Finding {
	old := make(map[findKey]bool, len(r.Old))
	for _, f := range r.Old {
		old[keyOf(f)] = true
	}
	out := make([]Finding, 0, len(all))
	for _, f := range all {
		if !old[keyOf(f)] {
			out = append(out, f)
		}
	}
	return Add(out, r.Now)
}

// Add appends the findings of more that are not in all yet. Two findings are
// the same when PID, start time, way of holding and path (ignoring case) are.
func Add(all, more []Finding) []Finding {
	have := make(map[findKey]bool, len(all)+len(more))
	for _, f := range all {
		have[keyOf(f)] = true
	}
	out := append([]Finding(nil), all...)
	for _, f := range more {
		if k := keyOf(f); !have[k] {
			have[k] = true
			out = append(out, f)
		}
	}
	return out
}
