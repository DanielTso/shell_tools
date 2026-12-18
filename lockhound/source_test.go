package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/DanielTso/shell_tools/internal/locks"
)

// spySource is the real machine that remembers which files it was asked about.
type spySource struct {
	*winSource
	mu    sync.Mutex
	asked []string
	looks map[string]time.Time // when each file was last looked at, by lower-case path
	gaps  []time.Duration      // for each question, how long after the last look at the file it was asked
}

func (s *spySource) States(root string, files []string) []FileState {
	out := s.winSource.States(root, files)
	now := time.Now()
	s.mu.Lock()
	if s.looks == nil {
		s.looks = map[string]time.Time{}
	}
	for _, f := range files {
		s.looks[strings.ToLower(f)] = now
	}
	s.mu.Unlock()
	return out
}

func (s *spySource) Holders(files []string) ([]locks.Holder, error) {
	now := time.Now()
	s.mu.Lock()
	s.asked = append(s.asked, files...)
	for _, f := range files {
		if at, ok := s.looks[strings.ToLower(f)]; ok {
			s.gaps = append(s.gaps, now.Sub(at))
		} else {
			s.gaps = append(s.gaps, time.Hour) // never looked at
		}
	}
	s.mu.Unlock()
	return s.winSource.Holders(files)
}

func (s *spySource) wasAsked(path string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.asked {
		if strings.EqualFold(a, path) {
			return true
		}
	}
	return false
}

func names(es []Entry) map[string]Entry {
	out := map[string]Entry{}
	for _, e := range es {
		out[e.Name] = e
	}
	return out
}

func TestLiveEntriesSeeAJunctionAsALink(t *testing.T) {
	root := tempRoot(t)
	writeFile(t, filepath.Join(root, "real", "a.txt"))
	writeFile(t, filepath.Join(root, "plain.txt"))
	mkJunction(t, filepath.Join(root, "link"), filepath.Join(root, "real"))
	src := newWinSource()
	dir, err := src.OpenFolder(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	es, err := dir.Entries()
	if err != nil {
		t.Fatal(err)
	}
	got := names(es)
	if len(es) != 3 {
		t.Fatalf("entries %+v", es)
	}
	if e := got["link"]; !e.Link || !e.Dir || e.OnlineOnly {
		t.Errorf("junction %+v", e)
	}
	if e := got["real"]; e.Link || !e.Dir {
		t.Errorf("folder %+v", e)
	}
	if e := got["plain.txt"]; e.Link || e.Dir || e.OnlineOnly {
		t.Errorf("file %+v", e)
	}
	if _, err := src.OpenFolder(filepath.Join(root, "missing")); err == nil {
		t.Error("a missing folder was opened")
	}
	real, err := dir.Child("real")
	if err != nil {
		t.Fatal(err)
	}
	defer real.Close()
	if es, err := real.Entries(); err != nil || len(es) != 1 {
		t.Errorf("real: %v %v", es, err)
	}
	// A junction is not entered, and says so.
	if f, err := dir.Child("link"); !errors.Is(err, errBecameLink) {
		if f != nil {
			f.Close()
		}
		t.Errorf("a junction opened as a folder: %v", err)
	}
	// Neither is a folder that is not a folder, or that is not there.
	if f, err := dir.Child("plain.txt"); err == nil {
		f.Close()
		t.Error("a file opened as a folder")
	}
	if f, err := dir.Child("missing"); err == nil {
		f.Close()
		t.Error("a missing name opened")
	}
	// A path with a junction in it is a folder that became a link.
	if f, err := src.OpenFolder(filepath.Join(root, "link")); !errors.Is(err, errBecameLink) {
		if f != nil {
			f.Close()
		}
		t.Errorf("OpenFolder through a junction: %v", err)
	}
}

// Between the listing of a folder and the opening of what is in it, a subfolder
// is swapped for a junction to a folder outside. It is not entered.
func TestLiveListDoesNotEnterASwappedJunction(t *testing.T) {
	base := tempRoot(t)
	target := filepath.Join(base, "target")
	writeFile(t, filepath.Join(target, "a", "b", "inside.txt"))
	writeFile(t, filepath.Join(target, "a", "top.txt"))
	outside := filepath.Join(base, "outside")
	writeFile(t, filepath.Join(outside, "secret.txt"))

	swapped := false
	afterLevel = func(level int) {
		if level != 1 || swapped { // level 1 is the folder "a": its listing has been read, "b" is not opened yet
			return
		}
		swapped = true
		if err := os.Rename(filepath.Join(target, "a", "b"), filepath.Join(target, "a", "b-moved")); err != nil {
			t.Error(err)
			return
		}
		mkJunction(t, filepath.Join(target, "a", "b"), outside)
	}
	t.Cleanup(func() { afterLevel = nil })

	files, c, err := List(ctxBG, newWinSource(), target, maxFiles)
	if err != nil {
		t.Fatal(err)
	}
	if !swapped {
		t.Fatal("the hook did not run at level 1")
	}
	for _, f := range files {
		if strings.HasSuffix(f, "secret.txt") || strings.HasSuffix(f, "inside.txt") {
			t.Errorf("a file below the swapped folder was listed: %q", files)
		}
	}
	if len(files) != 1 || !strings.HasSuffix(files[0], "top.txt") {
		t.Errorf("files %q", files)
	}
	if c.Unreadable != 0 {
		t.Errorf("counts %+v: a folder that became a link is not unreadable", c)
	}
}

// No handle outlives a scan or a recheck: the folder can be renamed and removed.
func TestLiveScanLeavesTheFolderFree(t *testing.T) {
	base := tempRoot(t)
	dir := filepath.Join(base, "target")
	for _, p := range []string{"a.txt", `s\b.txt`, `s\t\c.txt`, `u\d.txt`} {
		writeFile(t, filepath.Join(dir, p))
	}
	tgt, err := ResolveTarget(dir)
	if err != nil {
		t.Fatal(err)
	}
	src := newWinSource()
	evs := runScanWith(t, ctxBG, src, tgt, liveEnv())
	if last := evs[len(evs)-1]; !last.Done || last.Err != nil || last.Checked != 4 {
		t.Fatalf("last %+v", last)
	}
	if _, err := DoRecheck(ctxBG, src, tgt, liveEnv(), nil); err != nil {
		t.Fatal(err)
	}
	src.Canonical(dir)
	moved := filepath.Join(base, "moved")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatalf("the folder cannot be renamed after a scan: %v", err)
	}
	if err := os.RemoveAll(moved); err != nil {
		t.Fatalf("the folder cannot be removed after a scan: %v", err)
	}
}

func TestLiveScanWithJunctionLoopFinishes(t *testing.T) {
	root := tempRoot(t)
	writeFile(t, filepath.Join(root, "b.txt"))
	writeFile(t, filepath.Join(root, "sub", "a.txt"))
	mkJunction(t, filepath.Join(root, "sub", "loop"), root) // a link back to the top
	evs := runScanWith(t, ctxBG, newWinSource(), Target{Path: root, Folder: true}, liveEnv())
	last := evs[len(evs)-1]
	if !last.Done || last.Err != nil || last.Total != 2 || last.Checked != 2 || last.Capped {
		t.Fatalf("last %+v", last)
	}
}

func TestLiveOfflineFileIsSkipped(t *testing.T) {
	root := tempRoot(t)
	writeFile(t, filepath.Join(root, "normal.txt"))
	off := writeFile(t, filepath.Join(root, "offline.txt"))
	p, _ := windows.UTF16PtrFromString(off)
	a, err := windows.GetFileAttributes(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetFileAttributes(p, a|windows.FILE_ATTRIBUTE_OFFLINE); err != nil {
		t.Skipf("cannot set the offline attribute: %v", err)
	}
	t.Cleanup(func() { windows.SetFileAttributes(p, a) })
	// A helper holds the offline file, so a check would find it.
	startHelper(t, "", off)

	src := &spySource{winSource: newWinSource()}
	if st := src.States(root, []string{off}); st[0] != fileOnlineOnly {
		t.Fatalf("the offline file is not seen as online-only: %v", st)
	}
	evs := runScanWith(t, ctxBG, src, Target{Path: root, Folder: true}, liveEnv())
	last := evs[len(evs)-1]
	if !last.Done || last.Err != nil || last.OnlineOnly != 1 || last.Total != 1 || last.Checked != 1 {
		t.Fatalf("last %+v", last)
	}
	if src.wasAsked(off) {
		t.Fatal("the offline file was checked")
	}
	if len(allFound(evs)) != 0 {
		t.Errorf("found %+v", allFound(evs))
	}
	if got, _ := windows.GetFileAttributes(p); got&windows.FILE_ATTRIBUTE_OFFLINE == 0 {
		t.Error("the offline attribute is gone")
	}

	// As the target itself it is not checked either.
	tgt, err := ResolveTarget(off)
	if err != nil || !tgt.OnlineOnly || tgt.Folder {
		t.Fatalf("target %+v err %v", tgt, err)
	}
	evs = runScanWith(t, ctxBG, src, tgt, liveEnv())
	if src.wasAsked(off) || evs[len(evs)-1].OnlineOnly != 1 {
		t.Fatal("the offline file was checked as a target")
	}
}

func TestLiveLockedFileThreeLevelsDeep(t *testing.T) {
	root := tempRoot(t)
	held := writeFile(t, filepath.Join(root, "a", "b", "c", "held.txt"))
	for _, p := range []string{"top.txt", `a\one.txt`, `a\b\two.txt`, `a\b\c\three.txt`} {
		writeFile(t, filepath.Join(root, p))
	}
	h := startHelper(t, "", held)
	tgt, err := ResolveTarget(root)
	if err != nil {
		t.Fatal(err)
	}
	evs := runScanWith(t, ctxBG, newWinSource(), tgt, liveEnv())
	last := evs[len(evs)-1]
	if !last.Done || last.Err != nil || last.Checked != 5 {
		t.Fatalf("last %+v", last)
	}
	found := allFound(evs)
	if len(found) != 1 || found[0].Proc.PID != h.pid || found[0].How != FileOpen {
		t.Fatalf("found %+v", found)
	}
	if !found[0].Proc.Started.Equal(h.id(t).Started) {
		t.Errorf("start time %v, winproc says %v", found[0].Proc.Started, h.id(t).Started)
	}
	rows := BuildRows(found, tgt)
	if len(rows) != 1 || rows[0].Where != `a\b\c\held.txt` || rows[0].PID != h.pid {
		t.Fatalf("rows %+v", rows)
	}
	if rows[0].refused != nil || rows[0].System {
		t.Errorf("our helper is refused: %v system %v", rows[0].refused, rows[0].System)
	}
}

func TestLiveWorkingFolder(t *testing.T) {
	base := tempRoot(t)
	root := filepath.Join(base, "Project-With-A-Long-Name")
	inner := filepath.Join(root, "inner-folder-name")
	if err := os.MkdirAll(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	other := tempRoot(t)
	link := filepath.Join(other, "link")
	mkJunction(t, link, inner)
	short := windowsShort(t, inner)

	variants := []struct{ name, dir string }{
		{"as it is", inner},
		{"upper case", strings.ToUpper(inner)},
		{"short name", short},
		{"through a junction", link},
	}
	for _, v := range variants {
		t.Run(v.name, func(t *testing.T) {
			if v.dir == "" || (v.name == "short name" && strings.EqualFold(v.dir, inner)) {
				t.Skip("this volume has no short names")
			}
			h := startHelper(t, v.dir)
			tgt, err := ResolveTarget(root)
			if err != nil {
				t.Fatal(err)
			}
			r, err := DoRecheck(ctxBG, newWinSource(), tgt, liveEnv(), nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range r.Now {
				if f.Proc.PID == h.pid {
					if f.How != WorkingFolder {
						t.Errorf("how %q", f.How)
					}
					if rel, ok := Inside(root, f.Path); !ok || !strings.EqualFold(rel, "inner-folder-name") {
						t.Errorf("path %q is not the true path inside %q", f.Path, root)
					}
					return
				}
			}
			t.Fatalf("the helper (PID %d, folder given as %q) was not found among %d findings", h.pid, v.dir, len(r.Now))
		})
	}
}

func windowsShort(t *testing.T, path string) string {
	t.Helper()
	in, _ := windows.UTF16PtrFromString(path)
	buf := make([]uint16, 1024)
	n, err := windows.GetShortPathName(in, &buf[0], uint32(len(buf)))
	if err != nil || int(n) >= len(buf) {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

func TestLiveCanonical(t *testing.T) {
	base := tempRoot(t)
	real := filepath.Join(base, "Real-Folder-Name")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(tempRoot(t), "link")
	mkJunction(t, link, real)
	src := newWinSource()
	if got := src.Canonical(strings.ToUpper(real)); got != real {
		t.Errorf("upper case: %q want %q", got, real)
	}
	if got := src.Canonical(link); got != real {
		t.Errorf("junction: %q want %q", got, real)
	}
	if s := windowsShort(t, real); s != "" && !strings.EqualFold(s, real) {
		if got := src.Canonical(s); got != real {
			t.Errorf("short name: %q want %q", got, real)
		}
	}
	missing := filepath.Join(base, "does-not-exist")
	if got := src.Canonical(missing); got != "" {
		t.Errorf("a folder that is not there cannot be told: %q", got)
	}
	for _, net := range []string{`\\server\share\x`, `\\?\UNC\server\share`} {
		start := time.Now()
		if got := src.Canonical(net); got != net {
			t.Errorf("%q came back as %q", net, got)
		}
		if time.Since(start) > time.Second {
			t.Errorf("%q took %v: was it opened?", net, time.Since(start))
		}
	}
	// Several goroutines at once, for the race detector's sake and for a plain crash.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); src.Canonical(strings.ToUpper(real)) }()
	}
	wg.Wait()
}

func TestResolveTarget(t *testing.T) {
	root := tempRoot(t)
	sub := filepath.Join(root, "Sub-Folder-Name")
	file := writeFile(t, filepath.Join(sub, "f.txt"))
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(tempRoot(t), "link")
	mkJunction(t, link, sub)

	ok := func(arg, wantPath string, folder bool) {
		t.Helper()
		got, err := ResolveTarget(arg)
		if err != nil {
			t.Errorf("%q: %v", arg, err)
			return
		}
		if got.Path != wantPath || got.Folder != folder || got.OnlineOnly {
			t.Errorf("%q: got %+v, want %q folder=%v", arg, got, wantPath, folder)
		}
	}
	ok(sub, sub, true)
	ok(sub+`\`, sub, true)
	ok(sub+`"`, sub, true) // a quoted path that ends in \
	ok(strings.ToUpper(sub), sub, true)
	ok(file, file, false)
	ok(`\\?\`+sub, sub, true)
	ok(link, sub, true) // a junction is followed
	if s := windowsShort(t, sub); s != "" && !strings.EqualFold(s, sub) {
		ok(s, sub, true)
	}
	t.Run("relative", func(t *testing.T) {
		t.Chdir(root)
		ok("Sub-Folder-Name", sub, true)
		ok(`.\Sub-Folder-Name\..\Sub-Folder-Name`, sub, true)
	})

	if _, err := ResolveTarget(filepath.Join(root, "missing")); !errors.Is(err, errNotFound) {
		t.Errorf("missing: %v", err)
	}
	if _, err := ResolveTarget(""); err == nil {
		t.Error("an empty path was accepted")
	}
	for _, p := range []string{`\\server\share`, `\\server\share\dir\file.txt`, `//server/share`, `\\?\UNC\server\share`, `\\.\pipe\x`} {
		start := time.Now()
		if _, err := ResolveTarget(p); !errors.Is(err, errNetwork) {
			t.Errorf("%q: %v", p, err)
		}
		if time.Since(start) > 500*time.Millisecond {
			t.Errorf("%q took %v: was the network touched?", p, time.Since(start))
		}
	}
}

func TestResolveTargetRefusesANetworkDrive(t *testing.T) {
	old := driveType
	driveType = func(root string) uint32 {
		if strings.HasPrefix(strings.ToUpper(root), "Q:") {
			return windows.DRIVE_REMOTE
		}
		return old(root)
	}
	t.Cleanup(func() { driveType = old })
	if _, err := ResolveTarget(`Q:\work`); !errors.Is(err, errNetwork) {
		t.Fatalf("got %v", err)
	}
	if got := newWinSource().Canonical(`Q:\work`); got != `Q:\work` {
		t.Errorf("a network drive was opened: %q", got)
	}
}

func TestResolveTargetOnlineOnlyIsNotOpened(t *testing.T) {
	root := tempRoot(t)
	off := writeFile(t, filepath.Join(root, "offline-file-with-a-long-name.txt"))
	p, _ := windows.UTF16PtrFromString(off)
	a, _ := windows.GetFileAttributes(p)
	if err := windows.SetFileAttributes(p, a|windows.FILE_ATTRIBUTE_OFFLINE); err != nil {
		t.Skipf("cannot set the offline attribute: %v", err)
	}
	t.Cleanup(func() { windows.SetFileAttributes(p, a) })
	got, err := ResolveTarget(strings.ToUpper(off))
	if err != nil || !got.OnlineOnly || got.Folder {
		t.Fatalf("got %+v err %v", got, err)
	}
	if !strings.EqualFold(got.Path, off) {
		t.Errorf("path %q", got.Path)
	}
	if after, _ := windows.GetFileAttributes(p); after&windows.FILE_ATTRIBUTE_OFFLINE == 0 {
		t.Error("the attribute changed")
	}
}

func TestLiveExists(t *testing.T) {
	root := tempRoot(t)
	f := writeFile(t, filepath.Join(root, "a.txt"))
	deep := writeFile(t, filepath.Join(root, "real", "deep", "b.txt"))
	mkJunction(t, filepath.Join(root, "link"), filepath.Join(root, "real"))
	src := newWinSource()
	for _, p := range []string{f, root, deep, filepath.Join(root, "real", "deep"), filepath.Join(root, "link"),
		filepath.Join(root, "link", "deep", "b.txt"), // below a junction: a link on the way is not claimed to be gone
		strings.ToUpper(f), root + `\`} {
		if !src.Exists(p) {
			t.Errorf("Exists(%q) is false", p)
		}
	}
	for _, p := range []string{filepath.Join(root, "nope.txt"), filepath.Join(root, "nope", "x"), filepath.Join(root, "real", "nope", "x", "y")} {
		if src.Exists(p) {
			t.Errorf("Exists(%q) is true", p)
		}
	}
	if src.Exists(`Q:\no-such-drive-for-lockhound-test`) && driveLetterIsFree('Q') {
		t.Error("a drive that is not there exists")
	}
}

func driveLetterIsFree(l byte) bool {
	mask, err := windows.GetLogicalDrives()
	return err == nil && mask&(1<<(l-'A')) == 0
}

// A target below an online-only part keeps the part that was looked at apart
// from what was typed after it. Nothing below that part is looked at.
func TestResolveTargetKeepsTheLookedAtPart(t *testing.T) {
	root := tempRoot(t)
	cloud := offlineFolder(t, root, "cloud")
	typed := filepath.Join(cloud, "deep", "f.txt")
	got, err := ResolveTarget(typed)
	if err != nil || !got.OnlineOnly {
		t.Fatalf("got %+v %v", got, err)
	}
	if got.Looked != cloud {
		t.Errorf("Looked %q, want %q", got.Looked, cloud)
	}
	if !strings.EqualFold(got.Path, typed) {
		t.Errorf("Path %q, want %q", got.Path, typed)
	}
	// An ordinary target is looked at as a whole.
	file := writeFile(t, filepath.Join(root, "plain", "p.txt"))
	if got, err = ResolveTarget(file); err != nil || got.OnlineOnly || got.Looked != got.Path || got.Path != file {
		t.Errorf("ordinary file: %+v %v", got, err)
	}
	if got, err = ResolveTarget(cloud); err != nil || !got.OnlineOnly || got.Looked != cloud || got.Path != cloud {
		t.Errorf("the online-only folder itself: %+v %v", got, err)
	}
}

func TestLiveStates(t *testing.T) {
	root := tempRoot(t)
	plain := writeFile(t, filepath.Join(root, "plain.txt"))
	deep := writeFile(t, filepath.Join(root, "d", "e", "deep.txt"))
	missing := filepath.Join(root, "missing.txt")
	missingMid := filepath.Join(root, "nope", "x.txt")
	off := writeFile(t, filepath.Join(root, "off.txt"))
	setOffline(t, off)
	cloudDir := offlineFolder(t, root, "cloud")
	below := filepath.Join(cloudDir, "inner.txt") // below an online-only folder: it is not looked into
	swapped := writeFile(t, filepath.Join(root, "s", "f.txt"))
	elsewhere := writeFile(t, filepath.Join(tempRoot(t), "f.txt"))
	if err := os.Rename(filepath.Join(root, "s"), filepath.Join(root, "s-moved")); err != nil {
		t.Fatal(err)
	}
	mkJunction(t, filepath.Join(root, "s"), filepath.Dir(elsewhere))
	fileLinkPath := filepath.Join(root, "fl.txt")
	if out, err := exec.Command("cmd", "/c", "mklink", fileLinkPath, plain).CombinedOutput(); err != nil {
		t.Logf("cannot make a symbolic link to a file here (%v: %s): that case is left out", err, out)
		fileLinkPath = ""
	} else {
		t.Cleanup(func() { os.Remove(fileLinkPath) })
	}
	// A file that is held with no sharing at all. It is only looked up, not opened.
	held := writeFile(t, filepath.Join(root, "held.txt"))
	hp, _ := windows.UTF16PtrFromString(held)
	hh, err := windows.CreateFile(hp, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(hh)

	files := []string{plain, deep, missing, missingMid, off, below, filepath.Join(root, "s", "f.txt"), held, strings.ToUpper(plain)}
	want := []FileState{filePlain, filePlain, fileGone, fileGone, fileOnlineOnly, fileOnlineOnly, fileLink, filePlain, filePlain}
	if fileLinkPath != "" {
		files = append(files, fileLinkPath)
		want = append(want, fileLink)
	}
	_ = swapped
	got := newWinSource().States(root, files)
	if len(got) != len(files) {
		t.Fatalf("%d states for %d files", len(got), len(files))
	}
	for i := range files {
		if got[i] != want[i] {
			t.Errorf("%s: state %d, want %d", files[i], got[i], want[i])
		}
	}
	// The root itself cannot be read, or is a link: nothing below it is looked at.
	if got := newWinSource().States(filepath.Join(root, "s"), []string{filepath.Join(root, "s", "f.txt")}); got[0] != fileLink {
		t.Errorf("below a root that is a link: %v", got)
	}
	if got := newWinSource().States(filepath.Join(root, "gone-root"), []string{filepath.Join(root, "gone-root", "f.txt")}); got[0] != fileUnreadable {
		t.Errorf("below a root that is missing: %v", got)
	}
	// A path that is not below the root is not looked up there.
	if got := newWinSource().States(root, []string{`C:\Windows\notepad.exe`}); got[0] != fileUnreadable {
		t.Errorf("a file outside the root: %v", got)
	}
	// Nothing stays open: the folder can be renamed.
	if err := os.Rename(filepath.Join(root, "d"), filepath.Join(root, "d2")); err != nil {
		t.Errorf("a folder cannot be renamed after States: %v", err)
	}
}

// A folder that held a file the scan found is swapped for a junction to a folder
// that has a held file of the same name. The recheck does not report it.
func TestLiveRecheckDoesNotFollowASwappedJunction(t *testing.T) {
	base := tempRoot(t)
	target := filepath.Join(base, "target")
	inTarget := writeFile(t, filepath.Join(target, "cache", "held.txt"))
	outside := writeFile(t, filepath.Join(base, "outside", "held.txt"))
	first := startHelper(t, "", inTarget)
	second := startHelper(t, "", outside) // holds the file that a followed junction would reach

	tgt, err := ResolveTarget(target)
	if err != nil {
		t.Fatal(err)
	}
	src := newWinSource()
	evs := runScanWith(t, ctxBG, src, tgt, liveEnv())
	found := allFound(evs)
	if len(found) != 1 || found[0].Proc.PID != first.pid {
		t.Fatalf("scan found %+v", found)
	}
	first.release(t)
	if err := os.Rename(filepath.Join(target, "cache"), filepath.Join(target, "cache-moved")); err != nil {
		t.Fatal(err)
	}
	mkJunction(t, filepath.Join(target, "cache"), filepath.Dir(outside))

	r, err := DoRecheck(ctxBG, src, tgt, liveEnv(), found)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range r.Now {
		if f.How == FileOpen {
			t.Errorf("the recheck reported %+v (helper %d holds the file the junction leads to, helper %d held the old one)", f, second.pid, first.pid)
		}
	}
}

// The look at a file and the question about it are close together: the look is
// made after the question has its session slot, not once for the whole group.
func TestLiveRecheckLooksJustBeforeEachQuestion(t *testing.T) {
	root := tempRoot(t)
	var files []string
	for i := 0; i < 40; i++ {
		files = append(files, writeFile(t, filepath.Join(root, "d", fmt.Sprintf("held%02d.txt", i))))
	}
	startHelper(t, "", files...)
	tgt, err := ResolveTarget(root)
	if err != nil {
		t.Fatal(err)
	}
	src := &spySource{winSource: newWinSource()}
	var known []Finding // runScanWith gives a scan 20 seconds: with 40 held files each question can take a second
	Scan(withSessionLimit(ctxBG, maxSessions), src, tgt, liveEnv(), func(e Event) { known = append(known, e.Found...) })
	if len(known) != 40 {
		t.Fatalf("scan found %d of 40", len(known))
	}
	src.mu.Lock()
	src.gaps = nil
	src.mu.Unlock()
	r, err := DoRecheck(withSessionLimit(ctxBG, maxSessions), src, tgt, liveEnv(), known)
	if err != nil || len(r.Now) != 40 {
		t.Fatalf("recheck: %d findings, %v", len(r.Now), err)
	}
	src.mu.Lock()
	defer src.mu.Unlock()
	var worst time.Duration
	for _, g := range src.gaps {
		worst = max(worst, g)
	}
	t.Logf("%d questions, the longest %v after the look at its file", len(src.gaps), worst)
	if len(src.gaps) != 40 || worst > 250*time.Millisecond {
		t.Errorf("%d questions, the longest %v after its look: the look is too far from the question", len(src.gaps), worst)
	}
}

// A name that ends in a dot is its own file. GetFullPathName, which filepath.Abs
// calls, drops the dot, so a typed absolute path is not given to it.
func TestLiveResolveTargetKeepsANameEndingInADot(t *testing.T) {
	root := tempRoot(t)
	mk := func(rel string, dir bool) string {
		p := filepath.Join(root, rel)
		var err error
		if dir {
			err = os.Mkdir(`\\?\`+p, 0o700)
		} else {
			err = os.WriteFile(`\\?\`+p, []byte("x"), 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Remove(`\\?\` + p) })
		return p
	}
	plain, dotted := mk("rep.txt", false), mk("rep.txt.", false)
	plainDir, dottedDir := mk("build", true), mk("build.", true)
	for _, c := range []struct {
		typed, want string
		folder      bool
	}{
		{dotted, dotted, false},
		{`\\?\` + dotted, dotted, false},
		{plain, plain, false},
		{`\\?\` + plain, plain, false},
		{dottedDir, dottedDir, true},
		{`\\?\` + dottedDir, dottedDir, true},
		{plainDir, plainDir, true},
		{strings.ReplaceAll(dotted, `\`, `/`), dotted, false},
	} {
		got, err := ResolveTarget(c.typed)
		if err != nil || got.Path != c.want || got.Folder != c.folder {
			t.Errorf("%q: got %+v %v, want %q", c.typed, got, err, c.want)
		}
	}
}

func TestLiveProcessesAreReadable(t *testing.T) {
	ps, err := newWinSource().Processes()
	if err != nil {
		t.Fatal(err)
	}
	if in, ok := ps.Lookup(uint32(os.Getpid())); !ok || in.Name == "" || len(ps.All()) < 10 {
		t.Fatalf("self %+v ok %v", in, ok)
	}
}

// A 32-bit program shows the system folder in the block a 64-bit reader sees.
// This one is started elsewhere and then moves into the target.
func TestLiveWow64ProcessInTheTargetIsFound(t *testing.T) {
	const exe = `C:\Windows\SysWOW64\cmd.exe`
	if _, err := os.Stat(exe); err != nil {
		t.Skipf("no 32-bit command prompt: %v", err)
	}
	root := tempRoot(t)
	inner := filepath.Join(root, "inner")
	if err := os.MkdirAll(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	elsewhere := tempRoot(t)
	cmd := exec.Command(exe, "/q", "/k")
	cmd.Dir = elsewhere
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
	pid := uint32(cmd.Process.Pid)
	time.Sleep(300 * time.Millisecond)

	tgt, err := ResolveTarget(root)
	if err != nil {
		t.Fatal(err)
	}
	src := newWinSource()
	// Still in the folder it was started in: not a holder of the target.
	r, err := DoRecheck(ctxBG, src, tgt, liveEnv(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range r.Now {
		if f.Proc.PID == pid {
			t.Fatalf("listed before it moved: %+v", f)
		}
	}
	io.WriteString(in, "cd /d "+inner+"\r\n")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, err = DoRecheck(ctxBG, src, tgt, liveEnv(), nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range r.Now {
			if f.Proc.PID == pid {
				if f.How != WorkingFolder || !strings.EqualFold(f.Path, inner) {
					t.Fatalf("finding %+v", f)
				}
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("the 32-bit process (PID %d) working in %s was not found", pid, inner)
}

// A working folder that is inside the target by its text, but is a junction to
// somewhere else, does not block the target.
func TestLiveJunctionInsideTheTargetLeadingOutsideIsNotListed(t *testing.T) {
	root := tempRoot(t)
	real := filepath.Join(root, "real")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := tempRoot(t)
	link := filepath.Join(root, "j")
	mkJunction(t, link, outside)
	inReal := startHelper(t, real)
	inLink := startHelper(t, link)

	tgt, err := ResolveTarget(root)
	if err != nil {
		t.Fatal(err)
	}
	r, err := DoRecheck(ctxBG, newWinSource(), tgt, liveEnv(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var sawReal bool
	for _, f := range r.Now {
		switch f.Proc.PID {
		case inReal.pid:
			sawReal = f.How == WorkingFolder && strings.EqualFold(f.Path, real)
		case inLink.pid:
			t.Errorf("a process working in %s (really %s) is listed: %+v", link, outside, f)
		}
	}
	if !sawReal {
		t.Errorf("the process working in %s is not listed", real)
	}
}

// spyOpener records the path of every part that real walks open, other than a
// link, which is only read.
func spyOpener(t *testing.T) *[]string {
	t.Helper()
	var opened []string
	var mu sync.Mutex
	old := onHandleOpen
	onHandleOpen = func(path string) {
		mu.Lock()
		opened = append(opened, path)
		mu.Unlock()
		old(path)
	}
	t.Cleanup(func() { onHandleOpen = old })
	return &opened
}

// openedAtOrBelow gives the first of opened that is path or inside it, or "".
func openedAtOrBelow(opened []string, path string) string {
	for _, p := range opened {
		if _, ok := Inside(path, p); ok {
			return p
		}
	}
	return ""
}

func setOffline(t *testing.T, path string) {
	t.Helper()
	p, _ := windows.UTF16PtrFromString(path)
	a, err := windows.GetFileAttributes(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetFileAttributes(p, a|windows.FILE_ATTRIBUTE_OFFLINE); err != nil {
		t.Skipf("cannot set the offline attribute: %v", err)
	}
	t.Cleanup(func() { windows.SetFileAttributes(p, a) })
}

func TestAnOnlineOnlyTargetIsNeverOpened(t *testing.T) {
	root := tempRoot(t)
	file := writeFile(t, filepath.Join(root, "cloud-file.txt"))
	dir := filepath.Join(root, "cloud-folder")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	setOffline(t, file)
	setOffline(t, dir)
	opened := spyOpener(t)

	for _, p := range []string{file, dir} {
		got, err := ResolveTarget(p)
		if err != nil || !got.OnlineOnly {
			t.Fatalf("%s: %+v %v", p, got, err)
		}
	}
	if got := newWinSource().Canonical(dir); !strings.EqualFold(got, dir) {
		t.Errorf("Canonical gave %q", got)
	}
	for _, p := range []string{file, dir} {
		if o := openedAtOrBelow(*opened, p); o != "" {
			t.Fatalf("an online-only path was opened: %q", *opened)
		}
	}
	// The spy does see an ordinary path, so it would have noticed.
	if _, err := ResolveTarget(root); err != nil || openedAtOrBelow(*opened, root) == "" {
		t.Errorf("the spy saw nothing for an ordinary folder: %v %v", *opened, err)
	}
}

// Below an online-only folder nothing may be opened or looked up, and the
// online-only folder itself is looked up in its parent's listing and not opened.
func TestResolveTargetBelowAnOnlineOnlyFolderOpensNothingAtOrBelowIt(t *testing.T) {
	root := tempRoot(t)
	cloud := offlineFolder(t, root, "cloud")
	file := writeFile(t, filepath.Join(cloud, "sub", "inner.txt"))
	opened := spyOpener(t)

	got, err := ResolveTarget(file)
	if err != nil || !got.OnlineOnly || got.Folder {
		t.Fatalf("got %+v %v", got, err)
	}
	if !strings.EqualFold(got.Path, file) {
		t.Errorf("path %q, want %q", got.Path, file)
	}
	if p := openedAtOrBelow(*opened, cloud); p != "" {
		t.Errorf("opened %q, at or below an online-only folder", p)
	}
	if openedAtOrBelow(*opened, root) == "" {
		t.Error("the spy saw nothing above the online-only folder")
	}
}

// Each part of a path is opened once and nothing is opened again by its name.
func TestResolveTargetOpensEachPartOnce(t *testing.T) {
	root := tempRoot(t)
	file := writeFile(t, filepath.Join(root, "d", "a.txt"))
	opened := spyOpener(t)
	if got, err := ResolveTarget(file); err != nil || got.Folder || got.Path != file {
		t.Fatalf("%+v %v", got, err)
	}
	seen := map[string]bool{}
	for _, p := range *opened {
		if seen[strings.ToLower(p)] {
			t.Errorf("%q was opened twice: %q", p, *opened)
		}
		seen[strings.ToLower(p)] = true
	}
}

// A junction inside the target that leads to an online-only folder outside it:
// a program working there is judged by where it really is, not by the text.
func TestLiveJunctionToAnOnlineOnlyFolderOutsideIsNotListed(t *testing.T) {
	root := tempRoot(t)
	real := filepath.Join(root, "real")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := offlineFolder(t, tempRoot(t), "cloud-outside")
	link := filepath.Join(root, "j")
	mkJunction(t, link, outside)
	inReal := startHelper(t, real)
	inLink := startHelper(t, link)

	tgt, err := ResolveTarget(root)
	if err != nil {
		t.Fatal(err)
	}
	opened := spyOpener(t)
	r, err := DoRecheck(ctxBG, newWinSource(), tgt, liveEnv(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var sawReal bool
	for _, f := range r.Now {
		switch f.Proc.PID {
		case inReal.pid:
			sawReal = true
		case inLink.pid:
			t.Errorf("a program working in %s (really the online-only %s) is listed: %+v", link, outside, f)
		}
	}
	if !sawReal {
		t.Error("the program in the real folder is not listed")
	}
	for _, p := range *opened {
		if strings.EqualFold(p, link) || strings.HasPrefix(strings.ToLower(p), strings.ToLower(outside)) {
			t.Errorf("opened %q", p)
		}
	}
}
