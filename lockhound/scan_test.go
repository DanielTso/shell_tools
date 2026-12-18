package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/DanielTso/shell_tools/internal/locks"
	"github.com/DanielTso/shell_tools/internal/winproc"
)

func init() { unavailableWait = time.Millisecond }

// fakeSource is a whole machine in memory: folders, who holds which file, and a
// log of every question asked.
type fakeSource struct {
	mu            sync.Mutex
	dirs          map[string][]Entry                      // by lower-case folder path
	dirErr        map[string]error                        // a folder that cannot be opened
	listErr       map[string]error                        // a folder that opens but cannot be listed
	becameLink    map[string]bool                         // lower-case path of a folder that Child finds is a link now
	held          map[string][]locks.Holder               // by lower-case file path
	denied        map[string]bool                         // Restart Manager refuses these, which fails the whole batch
	online        map[string]bool                         // files that States says are online-only, by lower-case path
	linkNow       map[string]bool                         // files that States says are links now, or below one
	unreadableNow map[string]bool                         // files that States could not look at
	missing       map[string]bool                         // files that States says are not there
	stateCalls    [][]string                              // every States call, in order
	statesHook    func(n int, files []string) []FileState // when it gives an answer for call n (from 1), that is used
	ps            Processes
	psErr         error
	canon         map[string]string
	gone          bool
	exists        []string // every path Exists was asked about

	openedDirs []string // every folder opened
	openNow    int      // folders opened and not closed
	onEntries  func(path string)

	calls       [][]string // every Holders call, in order
	psCalls     int
	unavailable int // Holders calls that fail with ErrUnavailable first; -1 means all of them
	delay       time.Duration
	inflight    int
	maxInflight int
	onHolders   func(files []string)
}

func newFake(ps Processes) *fakeSource {
	return &fakeSource{
		dirs: map[string][]Entry{}, dirErr: map[string]error{}, listErr: map[string]error{}, becameLink: map[string]bool{}, held: map[string][]locks.Holder{},
		denied: map[string]bool{}, online: map[string]bool{},
		linkNow: map[string]bool{}, unreadableNow: map[string]bool{}, missing: map[string]bool{}, canon: map[string]string{}, ps: ps,
	}
}

func lc(s string) string { return strings.ToLower(s) }

func (f *fakeSource) add(dir string, e Entry) { f.dirs[lc(dir)] = append(f.dirs[lc(dir)], e) }

func (f *fakeSource) ensureDir(dir string) {
	if _, ok := f.dirs[lc(dir)]; ok {
		return
	}
	f.dirs[lc(dir)] = []Entry{}
	if parent := filepath.Dir(dir); parent != dir {
		f.ensureDir(parent)
		f.add(parent, Entry{Name: filepath.Base(dir), Dir: true})
	}
}

// addFile puts a plain file in the tree, with the folders above it.
func (f *fakeSource) addFile(path string) {
	dir := filepath.Dir(path)
	f.ensureDir(dir)
	f.add(dir, Entry{Name: filepath.Base(path)})
}

// holdFile makes pid hold path.
func (f *fakeSource) holdFile(path string, hs ...locks.Holder) { f.held[lc(path)] = hs }

// fakeFolder is a folder opened from the fake. The fake counts how many are open.
type fakeFolder struct {
	f      *fakeSource
	path   string
	closed bool
}

// open opens a folder of the fake: it fails the way a folder that cannot be read does.
func (f *fakeSource) open(path string) (Folder, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.dirErr[lc(path)]; err != nil {
		return nil, err
	}
	if _, ok := f.dirs[lc(path)]; !ok {
		return nil, windows.ERROR_PATH_NOT_FOUND
	}
	f.openedDirs = append(f.openedDirs, path)
	f.openNow++
	return &fakeFolder{f: f, path: path}, nil
}

func (f *fakeSource) OpenFolder(path string) (Folder, error) { return f.open(path) }

func (d *fakeFolder) Entries() ([]Entry, error) {
	d.f.mu.Lock()
	hook := d.f.onEntries
	d.f.mu.Unlock()
	if hook != nil {
		hook(d.path)
	}
	d.f.mu.Lock()
	defer d.f.mu.Unlock()
	if err := d.f.listErr[lc(d.path)]; err != nil {
		return nil, err
	}
	return append([]Entry(nil), d.f.dirs[lc(d.path)]...), nil
}

func (d *fakeFolder) Child(name string) (Folder, error) {
	p := filepath.Join(d.path, name)
	d.f.mu.Lock()
	became := d.f.becameLink[lc(p)]
	d.f.mu.Unlock()
	if became {
		return nil, errBecameLink
	}
	return d.f.open(p)
}

func (d *fakeFolder) Close() {
	d.f.mu.Lock()
	defer d.f.mu.Unlock()
	if !d.closed {
		d.closed = true
		d.f.openNow--
	}
}

// States answers from the maps of the fake, as the real one does from the folders.
func (f *fakeSource) States(root string, files []string) []FileState {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stateCalls = append(f.stateCalls, append([]string(nil), files...))
	if f.statesHook != nil {
		if out := f.statesHook(len(f.stateCalls), files); out != nil {
			return out
		}
	}
	out := make([]FileState, len(files))
	for i, file := range files {
		k := lc(file)
		switch {
		case f.linkNow[k]:
			out[i] = fileLink
		case f.unreadableNow[k]:
			out[i] = fileUnreadable
		case f.online[k]:
			out[i] = fileOnlineOnly
		case f.missing[k]:
			out[i] = fileGone
		}
	}
	return out
}

func (f *fakeSource) Holders(files []string) ([]locks.Holder, error) {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string(nil), files...))
	f.inflight++
	f.maxInflight = max(f.maxInflight, f.inflight)
	fail := f.unavailable != 0
	if f.unavailable > 0 {
		f.unavailable--
	}
	hook, delay := f.onHolders, f.delay
	f.mu.Unlock()
	defer func() { f.mu.Lock(); f.inflight--; f.mu.Unlock() }()
	if hook != nil {
		hook(files)
	}
	if delay > 0 {
		time.Sleep(delay)
	}
	if fail {
		return nil, fmt.Errorf("%w: RmStartSession: %w", locks.ErrUnavailable, windows.Errno(353))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	seen := map[winproc.ID]bool{}
	var out []locks.Holder
	for _, file := range files {
		if f.denied[lc(file)] {
			return nil, fmt.Errorf("RmRegisterResources: %w", windows.ERROR_ACCESS_DENIED)
		}
		if _, isDir := f.dirs[lc(file)]; isDir {
			return nil, fmt.Errorf("RmRegisterResources: %w", windows.ERROR_ACCESS_DENIED)
		}
		for _, h := range f.held[lc(file)] {
			if !seen[h.ID] {
				seen[h.ID] = true
				out = append(out, h)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	return out, nil
}

func (f *fakeSource) Processes() (Processes, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.psCalls++
	return f.ps, f.psErr
}

func (f *fakeSource) Canonical(folder string) string {
	if v, ok := f.canon[lc(folder)]; ok {
		return v
	}
	return folder
}

func (f *fakeSource) Exists(path string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.exists = append(f.exists, path)
	return !f.gone
}

func (f *fakeSource) askedAbout(path string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		for _, x := range c {
			if strings.EqualFold(x, path) {
				return true
			}
		}
	}
	return false
}

func (f *fakeSource) callCount() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }

const root = `C:\p`

var ctxBG = context.Background()

func fileNames(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf(`%s\f%03d.txt`, root, i)
	}
	return out
}

// ---- List ----

func TestListSkipsLinksAndFinishesWithALoop(t *testing.T) {
	f := newFake(nil)
	f.addFile(root + `\a.txt`)
	f.addFile(root + `\sub\b.txt`)
	f.add(root, Entry{Name: "loop", Dir: true, Link: true})
	f.add(root, Entry{Name: "filelink", Link: true})
	// A link back to the root. Followed, it would be walked until the limit.
	f.dirs[lc(root+`\loop`)] = f.dirs[lc(root)]
	files, c, err := List(ctxBG, f, root, maxFiles)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{root + `\a.txt`, root + `\sub\b.txt`}
	if !reflect.DeepEqual(files, want) || c.Capped || c.Total != 2 {
		t.Fatalf("files %v counts %+v", files, c)
	}
}

func TestListStopsAtTheLimit(t *testing.T) {
	f := newFake(nil)
	for _, p := range fileNames(10) {
		f.addFile(p)
	}
	files, c, err := List(ctxBG, f, root, 4)
	if err != nil || len(files) != 4 || !c.Capped {
		t.Fatalf("files %d counts %+v err %v", len(files), c, err)
	}
	// Exactly the limit is not a cap.
	files, c, _ = List(ctxBG, f, root, 10)
	if len(files) != 10 || c.Capped {
		t.Fatalf("files %d counts %+v", len(files), c)
	}
	// Online-only files count towards the limit too.
	g := newFake(nil)
	for i := 0; i < 3; i++ {
		g.add(root, Entry{Name: fmt.Sprintf("cloud%d.txt", i), OnlineOnly: true})
	}
	for _, p := range fileNames(4) {
		g.addFile(p)
	}
	files, c, _ = List(ctxBG, g, root, 6)
	if len(files) != 3 || c.OnlineOnly != 3 || !c.Capped {
		t.Fatalf("files %d counts %+v", len(files), c)
	}
}

func TestListShallowFirst(t *testing.T) {
	f := newFake(nil)
	f.addFile(root + `\a\b\c\deep.txt`)
	f.addFile(root + `\a\mid.txt`)
	f.addFile(root + `\top.txt`)
	f.addFile(root + `\z\also-mid.txt`)
	files, _, err := List(ctxBG, f, root, maxFiles)
	if err != nil {
		t.Fatal(err)
	}
	depth := func(p string) int { return strings.Count(p, `\`) }
	if !sort.SliceIsSorted(files, func(i, j int) bool { return depth(files[i]) < depth(files[j]) }) || len(files) != 4 {
		t.Fatalf("not shallow first: %v", files)
	}
}

func TestListSkipsOnlineOnlyAndCountsThem(t *testing.T) {
	f := newFake(nil)
	f.addFile(root + `\here.txt`)
	f.add(root, Entry{Name: "cloud.txt", OnlineOnly: true})
	f.add(root, Entry{Name: "clouddir", Dir: true, OnlineOnly: true})
	f.dirs[lc(root+`\clouddir`)] = []Entry{{Name: "inside.txt"}}
	files, c, _ := List(ctxBG, f, root, maxFiles)
	if !reflect.DeepEqual(files, []string{root + `\here.txt`}) || c.OnlineOnly != 2 {
		t.Fatalf("files %v counts %+v", files, c)
	}
}

func TestListCountsUnreadableFolders(t *testing.T) {
	f := newFake(nil)
	f.addFile(root + `\ok\a.txt`)
	f.addFile(root + `\locked\b.txt`)
	f.dirErr[lc(root+`\locked`)] = windows.ERROR_ACCESS_DENIED
	files, c, err := List(ctxBG, f, root, maxFiles)
	if err != nil || c.Unreadable != 1 || !reflect.DeepEqual(files, []string{root + `\ok\a.txt`}) {
		t.Fatalf("files %v counts %+v err %v", files, c, err)
	}
	f.dirErr[lc(root)] = windows.ERROR_ACCESS_DENIED
	if _, _, err := List(ctxBG, f, root, maxFiles); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("an unreadable root gave %v", err)
	}
}

func TestListStopsWhenCancelled(t *testing.T) {
	f := newFake(nil)
	for _, p := range fileNames(5) {
		f.addFile(p)
	}
	ctx, cancel := context.WithCancel(ctxBG)
	cancel()
	if _, _, err := List(ctx, f, root, maxFiles); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
}

// A folder that was listed as a plain folder and is a link when it is opened is
// skipped like any link: nothing below it is listed, and it is not unreadable.
func TestListSkipsAFolderThatBecameALink(t *testing.T) {
	f := newFake(nil)
	f.addFile(root + `\a.txt`)
	f.addFile(root + `\b\inside.txt`)
	f.addFile(root + `\c\other.txt`)
	f.becameLink[lc(root+`\b`)] = true
	files, c, err := List(ctxBG, f, root, maxFiles)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{root + `\a.txt`, root + `\c\other.txt`}; !reflect.DeepEqual(files, want) {
		t.Fatalf("files %v, want %v", files, want)
	}
	if c.Unreadable != 0 || c.FirstErr != nil || c.Total != 2 {
		t.Errorf("counts %+v", c)
	}
	for _, p := range f.openedDirs {
		if strings.EqualFold(p, root+`\b`) {
			t.Errorf("the folder that became a link was opened: %q", f.openedDirs)
		}
	}
	if f.openNow != 0 {
		t.Errorf("%d folders left open", f.openNow)
	}
}

func TestListCountsAFolderThatCannotBeListedOnceItIsOpen(t *testing.T) {
	f := newFake(nil)
	f.addFile(root + `\ok\a.txt`)
	f.addFile(root + `\bad\b.txt`)
	f.listErr[lc(root+`\bad`)] = windows.ERROR_ACCESS_DENIED
	files, c, err := List(ctxBG, f, root, maxFiles)
	if err != nil || c.Unreadable != 1 || !errors.Is(c.FirstErr, windows.ERROR_ACCESS_DENIED) || len(files) != 1 {
		t.Fatalf("files %v counts %+v err %v", files, c, err)
	}
	f.listErr[lc(root)] = windows.ERROR_ACCESS_DENIED
	if _, _, err := List(ctxBG, f, root, maxFiles); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("an unlistable root gave %v", err)
	}
	if f.openNow != 0 {
		t.Errorf("%d folders left open", f.openNow)
	}
}

// Every folder List opened is closed again, however it returns.
func TestListClosesEveryFolder(t *testing.T) {
	tree := func() *fakeSource {
		f := newFake(nil)
		for i := 0; i < 6; i++ {
			f.addFile(fmt.Sprintf(`%s\d%d\sub\f.txt`, root, i))
			f.addFile(fmt.Sprintf(`%s\d%d\g.txt`, root, i))
		}
		f.addFile(root + `\top.txt`)
		return f
	}
	f := tree()
	if _, _, err := List(ctxBG, f, root, maxFiles); err != nil || f.openNow != 0 || len(f.openedDirs) < 13 {
		t.Fatalf("normal end: err %v, %d open, %d opened", err, f.openNow, len(f.openedDirs))
	}
	f = tree()
	if _, c, err := List(ctxBG, f, root, 3); err != nil || !c.Capped || f.openNow != 0 {
		t.Fatalf("limit: err %v capped %v, %d left open", err, c.Capped, f.openNow)
	}
	// The limit is reached in a level that has folders open for the next one.
	f = tree()
	if _, c, err := List(ctxBG, f, root, 8); err != nil || !c.Capped || f.openNow != 0 {
		t.Fatalf("limit below the top: err %v capped %v, %d left open", err, c.Capped, f.openNow)
	}
	// The context ends while the folders of a level are open.
	f = tree()
	ctx, cancel := context.WithCancel(ctxBG)
	f.onEntries = func(path string) {
		if strings.HasSuffix(path, `d2`) {
			cancel()
		}
	}
	if _, _, err := List(ctx, f, root, maxFiles); !errors.Is(err, context.Canceled) || f.openNow != 0 {
		t.Fatalf("cancel: err %v, %d left open", err, f.openNow)
	}
	// A root that cannot be listed.
	f = tree()
	f.listErr[lc(root)] = windows.ERROR_ACCESS_DENIED
	if _, _, err := List(ctxBG, f, root, maxFiles); err == nil || f.openNow != 0 {
		t.Fatalf("root: err %v, %d left open", err, f.openNow)
	}
}

// The hook between the levels is called with each level's number.
func TestListCallsAfterLevelForEachLevel(t *testing.T) {
	f := newFake(nil)
	f.addFile(root + `\a\b\c.txt`)
	var got []int
	afterLevel = func(l int) { got = append(got, l) }
	t.Cleanup(func() { afterLevel = nil })
	if _, _, err := List(ctxBG, f, root, maxFiles); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []int{0, 1, 2}) {
		t.Errorf("levels %v", got)
	}
}

// ---- Search ----

func holdersOf(held map[string][]locks.Holder) map[string][]uint32 {
	out := map[string][]uint32{}
	for k, hs := range held {
		for _, h := range hs {
			out[k] = append(out[k], h.PID)
		}
	}
	return out
}

func TestSearchFindsTheHeldFile(t *testing.T) {
	for _, pos := range []int{0, 49, 99} {
		t.Run(fmt.Sprint(pos), func(t *testing.T) {
			f := newFake(nil)
			files := fileNames(100)
			f.holdFile(files[pos], holder(10, "node.exe", started))
			held, c, err := Search(ctxBG, f, root, files)
			if err != nil {
				t.Fatal(err)
			}
			if want := map[string][]uint32{files[pos]: {10}}; !reflect.DeepEqual(holdersOf(held), want) {
				t.Fatalf("got %v want %v", holdersOf(held), want)
			}
			if c.Checked != 100 || c.Unreadable != 0 {
				t.Errorf("counts %+v", c)
			}
			// Narrowing by 8 parts takes a few calls, not one per file.
			if n := f.callCount(); n > 30 {
				t.Errorf("%d calls to find one file", n)
			}
		})
	}
}

func TestSearchNothingHeldIsOneCall(t *testing.T) {
	f := newFake(nil)
	held, c, err := Search(ctxBG, f, root, fileNames(100))
	if err != nil || len(held) != 0 || f.callCount() != 1 || c.Checked != 100 {
		t.Fatalf("held %v calls %d counts %+v err %v", held, f.callCount(), c, err)
	}
}

func TestSearchTwoHoldersOfDifferentFiles(t *testing.T) {
	f := newFake(nil)
	files := fileNames(100)
	f.holdFile(files[3], holder(10, "node.exe", started))
	f.holdFile(files[97], holder(11, "OneDrive.exe", started), holder(10, "node.exe", started))
	held, _, err := Search(ctxBG, f, root, files)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]uint32{files[3]: {10}, files[97]: {10, 11}}
	if !reflect.DeepEqual(holdersOf(held), want) {
		t.Fatalf("got %v want %v", holdersOf(held), want)
	}
}

func TestSearchDeniedFileDoesNotHideAHolder(t *testing.T) {
	f := newFake(nil)
	files := fileNames(100)
	f.denied[lc(files[40])] = true
	f.holdFile(files[70], holder(10, "node.exe", started))
	held, c, err := Search(ctxBG, f, root, files)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string][]uint32{files[70]: {10}}; !reflect.DeepEqual(holdersOf(held), want) {
		t.Fatalf("got %v want %v", holdersOf(held), want)
	}
	if c.Unreadable != 1 || c.Checked != 100 {
		t.Errorf("counts %+v", c)
	}
}

func TestSearchKeepsTheReasonOfAFileItCouldNotRead(t *testing.T) {
	f := newFake(nil)
	files := fileNames(10)
	f.denied[lc(files[3])] = true
	_, c, err := Search(ctxBG, f, root, files)
	if err != nil || c.Unreadable != 1 || c.Verified != 9 || !errors.Is(c.FirstErr, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("counts %+v err %v", c, err)
	}
	// A single file that cannot be read has nothing verified.
	_, c, _ = Search(ctxBG, f, root, files[3:4])
	if c.Verified != 0 || c.Unreadable != 1 || c.Checked != 1 || c.FirstErr == nil {
		t.Fatalf("counts %+v", c)
	}
}

func TestScanOfAFileThatCannotBeCheckedSaysSo(t *testing.T) {
	f := newFake(scanProcs())
	file := root + `\locked.txt`
	f.denied[lc(file)] = true
	evs := runScan(t, ctxBG, f, Target{Path: file})
	last := evs[len(evs)-1]
	if !last.Done || last.Err != nil || last.Unreadable != 1 || last.Verified != 0 || !errors.Is(last.FirstErr, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("last %+v", last)
	}
}

func TestListKeepsTheReasonOfAFolderItCouldNotRead(t *testing.T) {
	f := newFake(nil)
	f.addFile(root + `\locked\b.txt`)
	f.dirErr[lc(root+`\locked`)] = windows.ERROR_ACCESS_DENIED
	_, c, _ := List(ctxBG, f, root, maxFiles)
	if c.Unreadable != 1 || !errors.Is(c.FirstErr, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("counts %+v", c)
	}
}

func TestSearchUnavailableIsRetriedNotSplit(t *testing.T) {
	f := newFake(nil)
	files := fileNames(100)
	f.holdFile(files[5], holder(10, "node.exe", started))
	f.unavailable = 2 // fails twice, then answers
	held, _, err := Search(ctxBG, f, root, files)
	if err != nil || len(held) != 1 {
		t.Fatalf("held %v err %v", held, err)
	}
	for i, c := range f.calls[:3] {
		if len(c) != 100 {
			t.Errorf("call %d had %d files: it was split instead of retried", i, len(c))
		}
	}

	f = newFake(nil)
	f.unavailable = -1 // never answers
	_, _, err = Search(ctxBG, f, root, files)
	if !errors.Is(err, locks.ErrUnavailable) {
		t.Fatalf("err %v", err)
	}
	if n := f.callCount(); n != 4 {
		t.Errorf("%d calls, want 1 and 3 retries", n)
	}
	for _, c := range f.calls {
		if len(c) != 100 {
			t.Fatalf("a call had %d files", len(c))
		}
	}
}

func TestSearchLeavesOutAFileThatTurnedOnlineOnly(t *testing.T) {
	f := newFake(nil)
	files := fileNames(10)
	f.online[lc(files[4])] = true
	f.holdFile(files[4], holder(10, "node.exe", started)) // would be found if it were asked
	held, c, err := Search(ctxBG, f, root, files)
	if err != nil || len(held) != 0 || c.OnlineOnly != 1 || c.Checked != 9 {
		t.Fatalf("held %v counts %+v err %v", held, c, err)
	}
	if f.askedAbout(files[4]) {
		t.Error("the online-only file was asked about")
	}
}

// Just before a question, a path that has become a link, or is below one, is not
// asked about. It is counted with the files that could not be read, and says why.
func TestSearchLeavesOutAPathThatBecameALink(t *testing.T) {
	f := newFake(nil)
	files := fileNames(3)
	f.linkNow[lc(files[1])] = true
	f.holdFile(files[1], holder(10, "node.exe", started)) // would be found if it were asked
	held, c, err := Search(ctxBG, f, root, files)
	if err != nil || len(held) != 0 {
		t.Fatalf("held %v err %v", held, err)
	}
	if f.askedAbout(files[1]) {
		t.Fatalf("Holders was asked about the link: %v", f.calls)
	}
	if c.Unreadable != 1 || c.Verified != 2 || c.Checked != 3 || !errors.Is(c.FirstErr, errBecameLink) {
		t.Errorf("counts %+v", c)
	}
	// A file that could not be looked at is left out the same way, with its own reason.
	g := newFake(nil)
	g.unreadableNow[lc(files[0])] = true
	_, c, err = Search(ctxBG, g, root, files)
	if err != nil || g.askedAbout(files[0]) || c.Unreadable != 1 || c.Verified != 2 || c.FirstErr == nil || errors.Is(c.FirstErr, errBecameLink) {
		t.Errorf("unreadable: counts %+v err %v calls %v", c, err, g.calls)
	}
	// A file that is not there is asked about, as before: nobody holds it.
	h := newFake(nil)
	h.missing[lc(files[2])] = true
	_, c, err = Search(ctxBG, h, root, files)
	if err != nil || !h.askedAbout(files[2]) || c.Unreadable != 0 || c.Verified != 3 {
		t.Errorf("missing: counts %+v err %v", c, err)
	}
}

// Windows could not answer, and while the lookup waited, a file turned into a
// link. The second question does not have it.
func TestSearchRetriesFilterAgain(t *testing.T) {
	f := newFake(nil)
	files := fileNames(4)
	f.unavailable = 1
	f.onHolders = func([]string) {
		f.mu.Lock()
		f.linkNow[lc(files[2])] = true
		f.mu.Unlock()
	}
	_, c, err := Search(ctxBG, f, root, files)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) != 2 {
		t.Fatalf("%d calls: %v", len(f.calls), f.calls)
	}
	for _, x := range f.calls[1] {
		if strings.EqualFold(x, files[2]) {
			t.Fatalf("the retry asked about a file that had turned into a link: %v", f.calls[1])
		}
	}
	if c.Unreadable != 1 || c.Verified != 3 || !errors.Is(c.FirstErr, errBecameLink) {
		t.Errorf("counts %+v", c)
	}
}

func TestSearchStopsWhenCancelled(t *testing.T) {
	f := newFake(nil)
	ctx, cancel := context.WithCancel(ctxBG)
	cancel()
	if _, _, err := Search(ctx, f, root, fileNames(5)); !errors.Is(err, context.Canceled) || f.callCount() != 0 {
		t.Fatalf("err %v calls %d", err, f.callCount())
	}
}

// ---- Scan ----

func scanProcs() fakeProcs {
	return procs(proc(10, "node", `C:\work`), proc(11, "OneDrive", `C:\work`))
}

// runScan runs Scan and returns every event. It checks that emit is never
// called twice at once.
func runScan(t *testing.T, ctx context.Context, src Source, tgt Target) []Event {
	t.Helper()
	return runScanWith(t, ctx, src, tgt, env)
}

func runScanWith(t *testing.T, ctx context.Context, src Source, tgt Target, env Env) []Event {
	t.Helper()
	var mu sync.Mutex
	var evs []Event
	var inside atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		Scan(ctx, src, tgt, env, func(e Event) {
			if inside.Add(1) != 1 {
				t.Error("emit called twice at the same time")
			}
			time.Sleep(time.Millisecond)
			mu.Lock()
			evs = append(evs, e)
			mu.Unlock()
			inside.Add(-1)
		})
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("scan did not finish")
	}
	return evs
}

func allFound(evs []Event) []Finding {
	var out []Finding
	for _, e := range evs {
		out = append(out, e.Found...)
	}
	return out
}

func TestScanFindsAFileThreeLevelsDeep(t *testing.T) {
	f := newFake(scanProcs())
	held := root + `\a\b\c\held.txt`
	f.addFile(held)
	for _, p := range fileNames(150) {
		f.addFile(p)
	}
	f.holdFile(held, holder(10, "node.exe", started))
	evs := runScan(t, ctxBG, f, Target{Path: root, Folder: true})
	got := allFound(evs)
	if len(got) != 1 || got[0].Proc.PID != 10 || got[0].Path != held || got[0].How != FileOpen {
		t.Fatalf("found %+v", got)
	}
	last := evs[len(evs)-1]
	if !last.Done || last.Err != nil || last.Checked != 151 || last.Total != 151 {
		t.Errorf("last event %+v", last)
	}
	rows := BuildRows(got, Target{Path: root, Folder: true})
	if len(rows) != 1 || rows[0].Where != `a\b\c\held.txt` {
		t.Errorf("rows %+v", rows)
	}
}

func TestScanEmitsDoneLast(t *testing.T) {
	f := newFake(scanProcs())
	for _, p := range fileNames(450) {
		f.addFile(p)
	}
	f.holdFile(fileNames(450)[200], holder(10, "node.exe", started))
	f.delay = time.Millisecond
	evs := runScan(t, ctxBG, f, Target{Path: root, Folder: true})
	dones := 0
	var prev Counts
	for i, e := range evs {
		if e.Done {
			dones++
			if i != len(evs)-1 {
				t.Errorf("Done event %d of %d", i, len(evs))
			}
		}
		if e.Checked < prev.Checked {
			t.Errorf("progress went backwards: %d then %d", prev.Checked, e.Checked)
		}
		prev = e.Counts
	}
	if dones != 1 {
		t.Fatalf("%d Done events", dones)
	}
	if f.maxInflight > scanWorkers {
		t.Errorf("%d lookups at once, limit %d", f.maxInflight, scanWorkers)
	}
}

func TestScanTakesOneSnapshotPerBatchWithHits(t *testing.T) {
	f := newFake(scanProcs())
	files := fileNames(300)
	for _, p := range files {
		f.addFile(p)
	}
	f.holdFile(files[1], holder(10, "node.exe", started), holder(11, "OneDrive.exe", started))
	f.holdFile(files[2], holder(10, "node.exe", started))
	runScan(t, ctxBG, f, Target{Path: root, Folder: true})
	if f.psCalls != 1 {
		t.Errorf("%d snapshots for one batch with hits", f.psCalls)
	}
}

func TestScanNeverAsksAboutOnlineOnlyFiles(t *testing.T) {
	f := newFake(scanProcs())
	files := fileNames(20)
	for _, p := range files {
		f.addFile(p)
	}
	cloud := root + `\cloud.txt`
	f.add(root, Entry{Name: "cloud.txt", OnlineOnly: true}) // online-only in the listing
	late := files[7]                                        // becomes online-only after the listing
	f.holdFile(cloud, holder(10, "node.exe", started))      // would be found if asked
	f.holdFile(late, holder(10, "node.exe", started))       // the same
	f.online[lc(late)] = true                               // OnlineOnly says so from the first question on
	evs := runScan(t, ctxBG, f, Target{Path: root, Folder: true})
	if f.askedAbout(cloud) || f.askedAbout(late) {
		t.Fatalf("an online-only file reached Holders: %v", f.calls)
	}
	last := evs[len(evs)-1]
	if last.OnlineOnly != 2 || len(allFound(evs)) != 0 || last.Checked != 19 {
		t.Errorf("last %+v found %v", last, allFound(evs))
	}
}

func TestScanOfAnOnlineOnlyFileAsksNothing(t *testing.T) {
	f := newFake(scanProcs())
	evs := runScan(t, ctxBG, f, Target{Path: `C:\p\cloud.txt`, OnlineOnly: true})
	if f.callCount() != 0 {
		t.Fatal("asked about an online-only file")
	}
	last := evs[len(evs)-1]
	if !last.Done || last.OnlineOnly != 1 || last.Checked != 0 {
		t.Errorf("last %+v", last)
	}
}

func TestScanOfAnOnlineOnlyFolderListsNothing(t *testing.T) {
	f := newFake(scanProcs())
	f.addFile(root + `.txt`)
	evs := runScan(t, ctxBG, f, Target{Path: root, Folder: true, OnlineOnly: true})
	last := evs[len(evs)-1]
	if f.callCount() != 0 || !last.Done || last.OnlineOnly != 1 || last.Total != 0 {
		t.Fatalf("calls %d last %+v", f.callCount(), last)
	}
}

func TestScanOfAFileIsOneBatchOfOne(t *testing.T) {
	f := newFake(scanProcs())
	file := root + `\one.txt`
	f.holdFile(file, holder(10, "node.exe", started))
	evs := runScan(t, ctxBG, f, Target{Path: file})
	if f.callCount() != 1 || len(allFound(evs)) != 1 || !evs[len(evs)-1].Done {
		t.Fatalf("calls %d events %+v", f.callCount(), evs)
	}
}

func TestScanUnavailableEndsWithAnError(t *testing.T) {
	f := newFake(scanProcs())
	for _, p := range fileNames(300) {
		f.addFile(p)
	}
	f.unavailable = -1
	evs := runScan(t, ctxBG, f, Target{Path: root, Folder: true})
	last := evs[len(evs)-1]
	if !last.Done || !errors.Is(last.Err, locks.ErrUnavailable) {
		t.Fatalf("last %+v", last)
	}
}

func TestScanFailsWhenTheRootCannotBeRead(t *testing.T) {
	f := newFake(scanProcs())
	evs := runScan(t, ctxBG, f, Target{Path: root, Folder: true}) // not in the fake
	last := evs[len(evs)-1]
	if !last.Done || last.Err == nil || len(evs) != 1 {
		t.Fatalf("events %+v", evs)
	}
}

func TestScanStopsWhenCancelled(t *testing.T) {
	f := newFake(scanProcs())
	for _, p := range fileNames(3000) {
		f.addFile(p)
	}
	f.delay = 5 * time.Millisecond
	ctx, cancel := context.WithCancel(ctxBG)
	defer cancel()
	var after atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		Scan(ctx, f, Target{Path: root, Folder: true}, env, func(e Event) {
			if after.Load() {
				t.Error("an event came after the cancel returned")
			}
			cancel()
		})
	}()
	select {
	case <-done:
		after.Store(true)
	case <-time.After(10 * time.Second):
		t.Fatal("scan kept going after cancel")
	}
	if n := f.callCount(); n >= 30 {
		t.Errorf("%d lookups, the scan did not stop", n)
	}
}

// ---- Recheck ----

func knownFinding(t *testing.T, ps Processes, pid uint32, file string) Finding {
	t.Helper()
	f, ok := Resolve(holder(pid, "node.exe", started), file, ps, env)
	if !ok {
		t.Fatal("setup: not resolved")
	}
	return f
}

func TestRecheckDropsReleasedFile(t *testing.T) {
	ps := scanProcs()
	f := newFake(ps)
	file := root + `\a.txt`
	known := []Finding{knownFinding(t, ps, 10, file)}
	f.holdFile(file) // nobody holds it any more
	r, err := DoRecheck(ctxBG, f, Target{Path: root, Folder: true}, env, known)
	if err != nil || len(r.Now) != 0 || !reflect.DeepEqual(r.Old, known) || r.Gone {
		t.Fatalf("recheck %+v err %v", r, err)
	}
	if got := Apply(known, r); len(got) != 0 {
		t.Errorf("applied: %+v", got)
	}
}

func TestRecheckAsksAboutEachKnownFileOnItsOwn(t *testing.T) {
	ps := scanProcs()
	f := newFake(ps)
	var known []Finding
	for i := 0; i < 12; i++ {
		file := fmt.Sprintf(`%s\k%d.txt`, root, i)
		f.holdFile(file, holder(10, "node.exe", started))
		known = append(known, knownFinding(t, ps, 10, file))
	}
	f.delay = 3 * time.Millisecond
	r, err := DoRecheck(ctxBG, f, Target{Path: root, Folder: true}, env, known)
	if err != nil || len(r.Now) != 12 {
		t.Fatalf("now %d err %v", len(r.Now), err)
	}
	for _, c := range f.calls {
		if len(c) != 1 {
			t.Fatalf("a call had %d files", len(c))
		}
	}
	if f.maxInflight > recheckWorkers {
		t.Errorf("%d at once, limit %d", f.maxInflight, recheckWorkers)
	}
	if f.psCalls != 1 {
		t.Errorf("%d snapshots", f.psCalls)
	}
}

func TestRecheckKeepsFileThatTurnsDenied(t *testing.T) {
	ps := scanProcs()
	f := newFake(ps)
	file := root + `\a.txt`
	known := []Finding{knownFinding(t, ps, 10, file)}
	f.denied[lc(file)] = true // being deleted: access denied while somebody holds it
	r, err := DoRecheck(ctxBG, f, Target{Path: root, Folder: true}, env, known)
	if err != nil || len(r.Now) != 1 || r.Now[0].Proc.PID != 10 || r.Now[0].Path != file {
		t.Fatalf("recheck %+v err %v", r, err)
	}
}

func TestRecheckDropsDeniedFileWhenItsProcessEnded(t *testing.T) {
	ps := scanProcs()
	f := newFake(ps)
	file := root + `\a.txt`
	known := []Finding{knownFinding(t, ps, 10, file)}
	delete(ps.info, 10) // the process has ended
	f.denied[lc(file)] = true
	r, err := DoRecheck(ctxBG, f, Target{Path: root, Folder: true}, env, known)
	if err != nil || len(r.Now) != 0 {
		t.Fatalf("recheck %+v err %v", r, err)
	}
	// And a process that ended with its PID reused by a stranger.
	ps = scanProcs()
	f = newFake(ps)
	known = []Finding{knownFinding(t, ps, 10, file)}
	stranger := proc(10, "stranger", "")
	stranger.Started = started.Add(time.Hour)
	ps.info[10] = stranger
	f.denied[lc(file)] = true
	r, _ = DoRecheck(ctxBG, f, Target{Path: root, Folder: true}, env, known)
	if len(r.Now) != 0 {
		t.Fatalf("a reused PID kept a finding: %+v", r.Now)
	}
}

// A finding on a path that is a link now is dropped, though its process still runs.
func TestRecheckDropsAHolderOnAPathThatBecameALink(t *testing.T) {
	ps := scanProcs()
	f := newFake(ps)
	kept, linked := root+`\kept.txt`, root+`\cache\held.txt`
	f.holdFile(kept, holder(10, "node.exe", started))
	f.holdFile(linked, holder(10, "node.exe", started)) // the process is still in the snapshot
	known := []Finding{knownFinding(t, ps, 10, kept), knownFinding(t, ps, 10, linked)}
	f.linkNow[lc(linked)] = true
	r, err := DoRecheck(ctxBG, f, Target{Path: root, Folder: true}, env, known)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Now) != 1 || r.Now[0].Path != kept {
		t.Fatalf("now %+v", r.Now)
	}
	if f.askedAbout(linked) {
		t.Error("Holders was asked about the link")
	}
	// The same for a file that could not be looked at.
	f = newFake(ps)
	f.holdFile(linked, holder(10, "node.exe", started))
	f.unreadableNow[lc(linked)] = true
	if r, err = DoRecheck(ctxBG, f, Target{Path: root, Folder: true}, env, known[1:]); err != nil || len(r.Now) != 0 {
		t.Fatalf("unreadable: now %+v err %v", r.Now, err)
	}
	// Online-only is as before: never asked, and a known finding stays while its process runs.
	f = newFake(ps)
	f.online[lc(linked)] = true
	if r, err = DoRecheck(ctxBG, f, Target{Path: root, Folder: true}, env, known[1:]); err != nil || len(r.Now) != 1 || f.callCount() != 0 {
		t.Fatalf("online-only: now %+v err %v calls %d", r.Now, err, f.callCount())
	}
	// Each file is looked at on its own, just before its own question.
	if len(f.stateCalls) != 1 || len(f.stateCalls[0]) != 1 {
		t.Errorf("States calls %v", f.stateCalls)
	}
}

// The look at a file is made after the question has its session slot, one file at
// a time, so that nothing that happens while a question waits for a slot, or
// while the others are asked, lies between the look and the question.
func TestRecheckNeverAsksAboutAFileThatBecameALinkWhileItWaited(t *testing.T) {
	ps := scanProcs()
	f := newFake(ps)
	a, b := root+`\a.txt`, root+`\b.txt`
	f.holdFile(a, holder(10, "node.exe", started))
	f.holdFile(b, holder(10, "node.exe", started))
	known := []Finding{knownFinding(t, ps, 10, a), knownFinding(t, ps, 10, b)}
	var once sync.Once
	f.onHolders = func(files []string) {
		once.Do(func() { // while the first question runs, the other file becomes a link
			f.mu.Lock()
			defer f.mu.Unlock()
			for _, x := range known {
				if !strings.EqualFold(x.Path, files[0]) {
					f.linkNow[lc(x.Path)] = true
				}
			}
		})
	}
	f.delay = 20 * time.Millisecond
	ctx := withSessionLimit(ctxBG, 1) // the second question waits for the slot
	r, err := DoRecheck(ctx, f, Target{Path: root, Folder: true}, env, known)
	if err != nil {
		t.Fatal(err)
	}
	if f.callCount() != 1 || len(r.Now) != 1 {
		t.Fatalf("%d questions, %d findings: %v", f.callCount(), len(r.Now), f.calls)
	}
	for _, c := range f.stateCalls {
		if len(c) != 1 {
			t.Errorf("a look at %d files at once: %v", len(c), c)
		}
	}
}

// A file that gets a different answer at each look: a link at the look before a
// retry, and plain at the next. Its finding is dropped, not kept.
func TestRecheckDropsAFileThatBecameALinkEvenIfTheNextLookSaysPlain(t *testing.T) {
	ps := scanProcs()
	f := newFake(ps)
	file := root + `\a.txt`
	f.holdFile(file, holder(10, "node.exe", started))
	known := []Finding{knownFinding(t, ps, 10, file)}
	f.unavailable = 1
	f.statesHook = func(n int, files []string) []FileState {
		if n == 2 { // the look before the retry
			return []FileState{fileLink}
		}
		return nil
	}
	r, err := DoRecheck(ctxBG, f, Target{Path: root, Folder: true}, env, known)
	if err != nil || len(r.Now) != 0 {
		t.Fatalf("now %+v err %v", r.Now, err)
	}
}

// Files that change at every look cannot keep Search going: each repeat leaves
// at least one file out, so it ends, and every file is accounted for.
func TestSearchEndsWhenFilesKeepChanging(t *testing.T) {
	f := newFake(nil)
	files := fileNames(8)
	f.unavailable = -1
	f.statesHook = func(n int, fs []string) []FileState {
		if n > 400 {
			return nil // a safety stop for the test, so that a loop is reported and not endless
		}
		out := make([]FileState, len(fs))
		if n%2 == 0 {
			out[0] = fileLink // at every second look the first file of the group is a link
		}
		return out
	}
	_, c, err := Search(ctxBG, f, root, files)
	f.mu.Lock()
	looks := len(f.stateCalls)
	f.mu.Unlock()
	if looks > 100 {
		t.Fatalf("%d looks: Search did not end", looks)
	}
	if !errors.Is(err, locks.ErrUnavailable) && c.Checked != len(files) {
		t.Errorf("err %v counts %+v", err, c)
	}
}

// The target of a volume that is mounted in a folder: everything is looked at
// through the link-free form, Restart Manager gets that form too, and what is
// reported is in the form the user typed.
func TestScanAndRecheckOnAMountedVolumeLookThroughTheLinkFreeForm(t *testing.T) {
	const walk, shown = `\\?\Volume{1234}\sub`, `C:\mnt\x\sub`
	tgt := Target{Path: shown, Folder: true, Walk: walk, Looked: walk}
	ps := scanProcs()
	f := newFake(ps)
	f.addFile(walk + `\d\a.txt`)
	f.addFile(walk + `\b.txt`)
	f.holdFile(walk+`\d\a.txt`, holder(10, "node.exe", started))
	evs := runScan(t, ctxBG, f, tgt)
	found := allFound(evs)
	if last := evs[len(evs)-1]; last.Err != nil || last.Checked != 2 || len(found) != 1 || found[0].Path != shown+`\d\a.txt` {
		t.Fatalf("last %+v found %+v", evs[len(evs)-1], found)
	}
	for _, c := range f.calls {
		for _, x := range c {
			if !strings.HasPrefix(x, walk) {
				t.Errorf("Restart Manager was asked about %q, not the form that was looked at", x)
			}
		}
	}
	for _, c := range f.stateCalls {
		for _, x := range c {
			if !strings.HasPrefix(x, walk) {
				t.Errorf("a look at %q", x)
			}
		}
	}
	rows := BuildRows(found, tgt)
	if len(rows) != 1 || rows[0].Where != `d\a.txt` {
		t.Errorf("rows %+v", rows)
	}

	f.exists, f.stateCalls, f.calls = nil, nil, nil
	r, err := DoRecheck(ctxBG, f, tgt, env, found)
	if err != nil || len(r.Now) != 1 || r.Now[0].Path != shown+`\d\a.txt` {
		t.Fatalf("recheck %+v err %v", r.Now, err)
	}
	if !reflect.DeepEqual(f.exists, []string{walk}) {
		t.Errorf("Exists was asked about %q", f.exists)
	}
	if len(f.stateCalls) != 1 || f.stateCalls[0][0] != walk+`\d\a.txt` {
		t.Errorf("looks %q", f.stateCalls)
	}
	if len(f.calls) != 1 || f.calls[0][0] != walk+`\d\a.txt` {
		t.Errorf("questions %q", f.calls)
	}
}

// A file that turns into a link while a retry waits is dropped, not kept.
func TestRecheckDropsAFileThatTurnsIntoALinkDuringARetry(t *testing.T) {
	ps := scanProcs()
	f := newFake(ps)
	file := root + `\a.txt`
	known := []Finding{knownFinding(t, ps, 10, file)}
	f.holdFile(file, holder(10, "node.exe", started))
	f.unavailable = 1
	f.onHolders = func([]string) { f.mu.Lock(); f.linkNow[lc(file)] = true; f.mu.Unlock() }
	r, err := DoRecheck(ctxBG, f, Target{Path: root, Folder: true}, env, known)
	if err != nil || len(r.Now) != 0 {
		t.Fatalf("now %+v err %v", r.Now, err)
	}
}

func TestApplyKeepsWhatAScanAddedMeanwhile(t *testing.T) {
	ps := scanProcs()
	a := knownFinding(t, ps, 10, root+`\a.txt`)
	b := knownFinding(t, ps, 11, root+`\b.txt`)
	c := knownFinding(t, ps, 10, root+`\c.txt`)
	// The recheck started when only a and c were known. A scan then added b.
	r := Recheck{Old: []Finding{a, c}, Now: []Finding{c}}
	got := Apply([]Finding{a, b, c}, r)
	if len(got) != 2 || got[0].Path != b.Path || got[1].Path != c.Path {
		t.Fatalf("got %+v", got)
	}
}

func TestAddHasNoDuplicates(t *testing.T) {
	ps := scanProcs()
	a := knownFinding(t, ps, 10, root+`\a.txt`)
	upper := a
	upper.Path = strings.ToUpper(a.Path)
	other := knownFinding(t, ps, 10, root+`\b.txt`)
	wf := a
	wf.How = WorkingFolder
	got := Add([]Finding{a}, []Finding{upper, other, a, wf})
	if len(got) != 3 {
		t.Fatalf("got %+v", got)
	}
}

func TestRecheckFindsANewWorkingFolder(t *testing.T) {
	ps := procs(proc(10, "node", `C:\elsewhere`), proc(12, "esbuild", `C:\p\sub`))
	f := newFake(ps)
	r, err := DoRecheck(ctxBG, f, Target{Path: root, Folder: true}, env, nil)
	if err != nil || len(r.Now) != 1 || r.Now[0].Proc.PID != 12 || r.Now[0].How != WorkingFolder {
		t.Fatalf("recheck %+v err %v", r, err)
	}
	// It is the same working folder the next time: nothing to add or drop.
	got := Apply(r.Now, Recheck{Old: r.Now, Now: r.Now})
	if len(got) != 1 {
		t.Errorf("got %+v", got)
	}
}

func TestRecheckCountsUnreadableProcesses(t *testing.T) {
	a := proc(20, "svc", "")
	a.NeedsAdmin = true
	f := newFake(procs(a, proc(21, "x", "")))
	r, err := DoRecheck(ctxBG, f, Target{Path: root, Folder: true}, env, nil)
	if err != nil || r.Skipped != 1 {
		t.Fatalf("recheck %+v err %v", r, err)
	}
}

func TestRecheckReportsTargetGone(t *testing.T) {
	ps := scanProcs()
	f := newFake(ps)
	f.gone = true
	r, err := DoRecheck(ctxBG, f, Target{Path: root, Folder: true}, env, []Finding{knownFinding(t, ps, 10, root+`\a.txt`)})
	if err != nil || !r.Gone || len(r.Now) != 0 {
		t.Fatalf("recheck %+v err %v", r, err)
	}
}

// The recheck asks "does it still exist" about the part that was looked at, and
// never about a path with an unread part in it.
func TestOnlineOnlyTargetIsNotAskedBelow(t *testing.T) {
	ps := scanProcs()
	f := newFake(ps)
	tgt := Target{Path: `C:\od\cloud\deep\f.txt`, Looked: `C:\od\cloud`, OnlineOnly: true}
	if _, err := DoRecheck(ctxBG, f, tgt, env, nil); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.exists, []string{`C:\od\cloud`}) {
		t.Fatalf("Exists was asked about %q", f.exists)
	}
	// A target made by hand without Looked is looked at as a whole.
	f = newFake(ps)
	DoRecheck(ctxBG, f, Target{Path: root, Folder: true}, env, nil)
	if !reflect.DeepEqual(f.exists, []string{root}) {
		t.Fatalf("Exists was asked about %q", f.exists)
	}
}

func TestRecheckOfAFileAlwaysAsksAboutIt(t *testing.T) {
	ps := scanProcs()
	f := newFake(ps)
	file := root + `\one.txt`
	f.holdFile(file, holder(10, "node.exe", started)) // not known yet
	r, err := DoRecheck(ctxBG, f, Target{Path: file}, env, nil)
	if err != nil || len(r.Now) != 1 || r.Now[0].Path != file {
		t.Fatalf("recheck %+v err %v", r, err)
	}
	// An online-only file is never asked about.
	f = newFake(ps)
	r, err = DoRecheck(ctxBG, f, Target{Path: file, OnlineOnly: true}, env, nil)
	if err != nil || f.callCount() != 0 || len(r.Now) != 0 {
		t.Fatalf("recheck %+v err %v calls %d", r, err, f.callCount())
	}
}

func TestRecheckFailsWhenWindowsCannotAnswer(t *testing.T) {
	ps := scanProcs()
	f := newFake(ps)
	f.unavailable = -1
	known := []Finding{knownFinding(t, ps, 10, root+`\a.txt`)}
	if _, err := DoRecheck(ctxBG, f, Target{Path: root, Folder: true}, env, known); !errors.Is(err, locks.ErrUnavailable) {
		t.Fatalf("err %v", err)
	}
	f = newFake(ps)
	f.psErr = errors.New("no snapshot")
	if _, err := DoRecheck(ctxBG, f, Target{Path: root, Folder: true}, env, nil); err == nil {
		t.Fatal("a failed snapshot was not reported")
	}
}

func TestRecheckStopsWhenCancelled(t *testing.T) {
	ps := scanProcs()
	f := newFake(ps)
	ctx, cancel := context.WithCancel(ctxBG)
	cancel()
	known := []Finding{knownFinding(t, ps, 10, root+`\a.txt`)}
	if _, err := DoRecheck(ctx, f, Target{Path: root, Folder: true}, env, known); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
}

var _ = winproc.ErrGone

func TestSearchChecksOnlineOnlyAgainBeforeEachRetry(t *testing.T) {
	f := newFake(nil)
	files := fileNames(4)
	f.unavailable = 1
	f.onHolders = func([]string) {
		// While Windows could not answer, one file went online-only.
		f.mu.Lock()
		f.online[lc(files[2])] = true
		f.mu.Unlock()
	}
	_, c, err := Search(ctxBG, f, root, files)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) != 2 {
		t.Fatalf("%d calls: %v", len(f.calls), f.calls)
	}
	for _, x := range f.calls[1] {
		if strings.EqualFold(x, files[2]) {
			t.Fatalf("the retry asked about a file that had turned online-only: %v", f.calls[1])
		}
	}
	if c.OnlineOnly != 1 || c.Checked != 3 {
		t.Errorf("counts %+v", c)
	}
}
