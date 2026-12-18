package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestBaseFor(t *testing.T) {
	roots := []string{`C:\dev`, `D:\x`}
	for _, c := range []struct {
		path, base string
		parts      []string
	}{
		// a repo and what is inside it start at the configured root, so that the folder
		// of the repo is walked to, never opened by its own path
		{`C:\dev\a\.git\config`, `C:\dev`, []string{"a", ".git", "config"}},
		{`c:\DEV\b\.git`, `C:\dev`, []string{"b", ".git"}},
		{`C:\dev\ab`, `C:\dev`, []string{"ab"}},
		{`C:\dev`, `C:\dev`, nil},
		{`C:\other\x`, `C:\`, []string{"other", "x"}},
		{`C:\devx\y`, `C:\`, []string{"devx", "y"}},
		{`D:\x\r\.git`, `D:\x`, []string{"r", ".git"}},
		{`E:\q`, `E:\`, []string{"q"}},
		{`C:\`, `C:\`, nil},
	} {
		base, parts, err := baseFor(c.path, `C:\dev\a`, roots)
		if err != nil || !strings.EqualFold(base, c.base) || !reflect.DeepEqual(parts, c.parts) {
			t.Errorf("%s: base %q parts %q err %v; want %q %q", c.path, base, parts, err, c.base, c.parts)
		}
	}
	// the longest root wins
	base, parts, err := baseFor(`C:\dev\x\y`, `C:\dev\x`, []string{`C:\dev`, `C:\dev\x`})
	if err != nil || base != `C:\dev\x` || !reflect.DeepEqual(parts, []string{"y"}) {
		t.Errorf("longest root: %q %q %v", base, parts, err)
	}
	for _, bad := range []string{`\\h\s\x`, `\\?\C:\x`, `x`, `C:x`, ``, `\x`} {
		if _, _, err := baseFor(bad, `C:\dev\a`, roots); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// liveFS makes a winFS whose only root is the given folder.
func liveFS(root string) *winFS { return newWinFS(root, []string{root}) }

func TestWinFSLook(t *testing.T) {
	root := tempDir(t)
	writeFile(t, filepath.Join(root, "dir", "file.txt"), "hello")
	real := filepath.Join(root, "real")
	writeFile(t, filepath.Join(real, "f"), "x")
	mkJunction(t, filepath.Join(root, "jn"), real)
	fs := liveFS(root)

	info, err := fs.Look(filepath.Join(root, "dir", "file.txt"))
	if err != nil || info.Kind != kindFile || info.Size != 5 || info.ModTime.IsZero() {
		t.Errorf("file: %+v %v", info, err)
	}
	if info, err := fs.Look(filepath.Join(root, "dir")); err != nil || info.Kind != kindFolder {
		t.Errorf("folder: %+v %v", info, err)
	}
	if info, err := fs.Look(root); err != nil || info.Kind != kindFolder {
		t.Errorf("the base itself: %+v %v", info, err)
	}
	if info, err := fs.Look(filepath.Join(root, "missing")); err != nil || info.Kind != kindMissing {
		t.Errorf("missing: %+v %v", info, err)
	}
	if info, err := fs.Look(filepath.Join(root, "missing", "deeper", "x")); err != nil || info.Kind != kindMissing {
		t.Errorf("missing in the middle: %+v %v", info, err)
	}
	if info, err := fs.Look(filepath.Join(root, "dir", "file.txt", "x")); err != nil || info.Kind != kindMissing {
		t.Errorf("below a file: %+v %v", info, err)
	}
	info, err = fs.Look(filepath.Join(root, "jn"))
	if err != nil || info.Kind != kindLink || !info.Dir || !strings.HasPrefix(info.Target, `\??\`) || info.Relative {
		t.Errorf("junction: %+v %v", info, err)
	}
}

func TestWinFSLinkOnTheWay(t *testing.T) {
	root := tempDir(t)
	real := filepath.Join(root, "real")
	writeFile(t, filepath.Join(real, "f"), "x")
	jn := filepath.Join(root, "jn")
	mkJunction(t, jn, real)
	fs := liveFS(root)
	var onWay linkOnWayError
	_, err := fs.Look(filepath.Join(jn, "f"))
	if !errors.As(err, &onWay) || !strings.EqualFold(onWay.Path, jn) {
		t.Errorf("Look: %v", err)
	}
	_, err = fs.Read(filepath.Join(jn, "f"), 100)
	if !errors.As(err, &onWay) || !strings.EqualFold(onWay.Path, jn) {
		t.Errorf("Read: %v", err)
	}
	// a file that is itself a link is also a link on the way, for Read
	if _, err = fs.Read(jn, 100); !errors.As(err, &onWay) {
		t.Errorf("Read of the link itself: %v", err)
	}
	if _, err = fs.Hold(filepath.Join(jn, "f")); !errors.As(err, &onWay) {
		t.Errorf("Hold: %v", err)
	}
	if err = fs.Walk(context.Background(), jn, func(string, dirEntry) bool { return true }); !errors.As(err, &onWay) {
		t.Errorf("Walk: %v", err)
	}
}

// TestWinFSDoesNotFollowTheRepoFolder is the reason the walk starts at the root:
// a repo folder that is swapped for a link after it was found is not followed.
func TestWinFSDoesNotFollowTheRepoFolder(t *testing.T) {
	root := tempDir(t)
	repo := newRepo(t, filepath.Join(root, "repo"))
	other := newRepo(t, filepath.Join(root, "other"))
	fs := newWinFS(repo, []string{root})
	if info, err := fs.Look(filepath.Join(repo, ".git")); err != nil || info.Kind != kindFolder {
		t.Fatalf("before: %+v %v", info, err)
	}
	moved := filepath.Join(root, "moved")
	if err := os.Rename(repo, moved); err != nil {
		t.Fatal(err)
	}
	mkJunction(t, repo, other)
	var onWay linkOnWayError
	if _, err := fs.Look(filepath.Join(repo, ".git")); !errors.As(err, &onWay) || !strings.EqualFold(onWay.Path, repo) {
		t.Errorf("a repo folder that became a link was followed: %v", err)
	}
	if _, err := fs.Read(filepath.Join(repo, ".git", "config"), 1<<20); !errors.As(err, &onWay) {
		t.Errorf("Read: %v", err)
	}
}

func TestWinFSReadLimits(t *testing.T) {
	root := tempDir(t)
	writeFile(t, filepath.Join(root, "f.txt"), "12345")
	os.MkdirAll(filepath.Join(root, "d"), 0o755)
	fs := liveFS(root)
	if data, err := fs.Read(filepath.Join(root, "f.txt"), 5); err != nil || string(data) != "12345" {
		t.Errorf("exact: %q %v", data, err)
	}
	if _, err := fs.Read(filepath.Join(root, "f.txt"), 4); !errors.Is(err, errTooLong) {
		t.Errorf("over the limit: %v", err)
	}
	if _, err := fs.Read(filepath.Join(root, "missing"), 4); !errors.Is(err, errAbsent) {
		t.Errorf("missing: %v", err)
	}
	if _, err := fs.Read(filepath.Join(root, "missing", "x"), 4); !errors.Is(err, errAbsent) {
		t.Errorf("missing in the middle: %v", err)
	}
	if _, err := fs.Read(filepath.Join(root, "d"), 4); !errors.Is(err, errNotFile) {
		t.Errorf("a folder: %v", err)
	}
	if _, err := fs.Read(root, 4); !errors.Is(err, errNotFile) {
		t.Errorf("the base: %v", err)
	}
}

func TestWinFSWalkDoesNotEnterAJunction(t *testing.T) {
	root := tempDir(t)
	writeFile(t, filepath.Join(root, "real", "f.txt"), "x")
	writeFile(t, filepath.Join(root, "top", "a.txt"), "x")
	mkJunction(t, filepath.Join(root, "top", "jn"), filepath.Join(root, "real"))
	fs := liveFS(root)
	seen := map[string]dirEntry{}
	err := fs.Walk(context.Background(), filepath.Join(root, "top"), func(rel string, e dirEntry) bool {
		seen[rel] = e
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for k := range seen {
		names = append(names, k)
	}
	sort.Strings(names)
	if !reflect.DeepEqual(names, []string{"a.txt", "jn"}) {
		t.Errorf("seen %v", names)
	}
	if e := seen["jn"]; e.Kind != kindLink || !e.Dir {
		t.Errorf("jn: %+v", e)
	}
	if e := seen["a.txt"]; e.Kind != kindFile || e.Dir {
		t.Errorf("a.txt: %+v", e)
	}
	// a folder that is not entered is not listed
	seen = map[string]dirEntry{}
	fs.Walk(context.Background(), root, func(rel string, e dirEntry) bool {
		seen[rel] = e
		return rel != "real"
	})
	if _, ok := seen[`real\f.txt`]; ok {
		t.Error("a folder was entered although visit said no")
	}
	if _, ok := seen[`top\a.txt`]; !ok {
		t.Error("a folder was not entered although visit said yes")
	}
	if err := fs.Walk(context.Background(), filepath.Join(root, "nope"), func(string, dirEntry) bool { return true }); !errors.Is(err, errAbsent) {
		t.Errorf("missing folder: %v", err)
	}
}

func TestWinFSTruePath(t *testing.T) {
	root := tempDir(t)
	os.MkdirAll(filepath.Join(root, "RealFolder", "Sub"), 0o755)
	fs := liveFS(root)
	got, err := fs.TruePath(filepath.Join(root, "realfolder", "SUB"))
	if err != nil || got != filepath.Join(root, "RealFolder", "Sub") {
		t.Errorf("got %q %v", got, err)
	}
	if got, err := fs.TruePath(root); err != nil || !strings.EqualFold(got, root) {
		t.Errorf("the base: %q %v", got, err)
	}
}

func TestWinFSHoldBlocksWritesUntilClosed(t *testing.T) {
	root := tempDir(t)
	file := filepath.Join(root, "config")
	writeFile(t, file, "one")
	fs := liveFS(root)
	h, err := fs.Hold(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("two"), 0o644); err == nil {
		t.Error("a held file could be written")
	}
	if err := os.Rename(file, file+".moved"); err == nil {
		t.Error("a held file could be renamed")
	}
	if data, err := fs.Read(file, 10); err != nil || string(data) != "one" {
		t.Errorf("a held file cannot be read: %q %v", data, err)
	}
	h.Close()
	if err := os.WriteFile(file, []byte("two"), 0o644); err != nil {
		t.Errorf("after the hold: %v", err)
	}
	if _, err := fs.Hold(filepath.Join(root, "missing")); !errors.Is(err, errAbsent) {
		t.Errorf("missing: %v", err)
	}
	if _, err := fs.Hold(root); !errors.Is(err, errNotFile) {
		t.Errorf("a folder: %v", err)
	}
}

func TestRealRepoPassesTheChecks(t *testing.T) {
	root := tempDir(t)
	repo := newRepo(t, filepath.Join(root, "repo"))
	run := func(dir string) *gitPlace {
		t.Helper()
		p, err := checkBeforeGit(context.Background(), liveFS(root), dir)
		if err != nil {
			t.Fatalf("%s: %v", dir, err)
		}
		return p
	}
	p := run(repo)
	if p.GitDir != filepath.Join(repo, ".git") || p.Common != p.GitDir {
		t.Errorf("%+v", p)
	}
	wt := filepath.Join(root, "wt")
	gitT(t, repo, "worktree", "add", "-q", "-b", "feat", wt)
	q := run(wt)
	if !strings.EqualFold(q.Common, filepath.Join(repo, ".git")) || strings.EqualFold(q.GitDir, q.Common) {
		t.Errorf("worktree: %+v", q)
	}
	sub := newRepo(t, filepath.Join(root, "libsrc"))
	gitT(t, repo, "-c", "protocol.file.allow=always", "submodule", "add", "-q", sub, "libs/sub")
	s := run(filepath.Join(repo, "libs", "sub"))
	if !strings.Contains(strings.ToLower(s.GitDir), `.git\modules\libs\sub`) {
		t.Errorf("submodule: %+v", s)
	}
}

func TestRealJunctionInsideGitIsRefused(t *testing.T) {
	root := tempDir(t)
	repo := newRepo(t, filepath.Join(root, "repo"))
	elsewhere := filepath.Join(root, "elsewhere")
	os.MkdirAll(elsewhere, 0o755)
	mkJunction(t, filepath.Join(repo, ".git", "hooks2"), elsewhere)
	_, err := checkBeforeGit(context.Background(), liveFS(root), repo)
	if err == nil {
		t.Fatal("a junction inside .git was accepted")
	}
	asNotChecked(t, err, reasonLink)
	if !strings.Contains(err.Error(), "hooks2") {
		t.Error(err)
	}
}

func TestWinFSLookSymlink(t *testing.T) {
	root := tempDir(t)
	os.MkdirAll(filepath.Join(root, "real"), 0o755)
	writeFile(t, filepath.Join(root, "real", "f"), "x")
	mkSymlink(t, filepath.Join(root, "rel"), "real")
	fs := liveFS(root)
	info, err := fs.Look(filepath.Join(root, "rel"))
	if err != nil || info.Kind != kindLink || !info.Dir || !info.Relative || info.Target != "real" {
		t.Errorf("relative link: %+v %v", info, err)
	}
	var onWay linkOnWayError
	if _, err := fs.Read(filepath.Join(root, "rel", "f"), 10); !errors.As(err, &onWay) {
		t.Errorf("below the link: %v", err)
	}
	mkSymlink(t, filepath.Join(root, "file-link"), filepath.Join(root, "real", "f"))
	info, err = fs.Look(filepath.Join(root, "file-link"))
	if err != nil || info.Kind != kindLink || info.Dir || info.Relative {
		t.Errorf("link to a file: %+v %v", info, err)
	}
}
