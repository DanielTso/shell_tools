package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func paths(repos []Repo) []string {
	out := []string{}
	for _, r := range repos {
		out = append(out, r.Path)
	}
	return out
}

func mkGit(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func cfgFor(depth int, exclude []string, roots ...string) Config {
	return Config{Roots: roots, MaxDepth: depth, Exclude: exclude}
}

func TestFindNormalNestedWorktree(t *testing.T) {
	root := tempDir(t)
	plain := newRepo(t, filepath.Join(root, "plain"))
	outer := newRepo(t, filepath.Join(root, "outer"))
	inner := newRepo(t, filepath.Join(outer, "tools", "inner"))
	main := newRepo(t, filepath.Join(root, "main"))
	sub := newRepo(t, filepath.Join(root, "libsrc"))
	gitT(t, main, "-c", "protocol.file.allow=always", "submodule", "add", "-q", sub, "libs/sub")
	wt := filepath.Join(root, "wt")
	gitT(t, main, "worktree", "add", "-q", "-b", "feature", wt)

	repos, errs := Find(context.Background(), cfgFor(5, nil, root))
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	want := []string{
		filepath.Join(root, "libsrc"), filepath.Join(main, "libs", "sub"), main,
		outer, inner, plain, wt,
	}
	// sorted by path, ignoring case
	wantSorted := append([]string(nil), want...)
	for i := range wantSorted {
		for j := i + 1; j < len(wantSorted); j++ {
			if strings.ToLower(wantSorted[j]) < strings.ToLower(wantSorted[i]) {
				wantSorted[i], wantSorted[j] = wantSorted[j], wantSorted[i]
			}
		}
	}
	if got := paths(repos); !reflect.DeepEqual(got, wantSorted) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(wantSorted, "\n"))
	}
	for _, r := range repos {
		if r.Name != filepath.Base(r.Path) {
			t.Errorf("name %q for %s", r.Name, r.Path)
		}
	}
}

func TestFindDepthAndExclude(t *testing.T) {
	root := tempDir(t)
	d5 := filepath.Join(root, "a", "b", "c", "d", "e")
	d6 := filepath.Join(d5, "f")
	mkGit(t, d5)
	mkGit(t, d6)
	mkGit(t, filepath.Join(root, "Node_Modules", "pkg"))
	mkGit(t, filepath.Join(root, "x", "NODE_MODULES"))
	mkGit(t, filepath.Join(root, "keep"))
	mkGit(t, filepath.Join(root, "x", "y", "00_archive", "z"))

	repos, errs := Find(context.Background(), cfgFor(5, []string{"node_modules", "00_Archive"}, root))
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	want := []string{d5, filepath.Join(root, "keep")}
	if got := paths(repos); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}

	// Depth 0 checks only the roots themselves.
	mkGit(t, root)
	repos, _ = Find(context.Background(), cfgFor(0, nil, root))
	if got := paths(repos); !reflect.DeepEqual(got, []string{root}) {
		t.Fatalf("depth 0: %v", got)
	}
}

func TestFindRootIsNeverExcluded(t *testing.T) {
	root := filepath.Join(tempDir(t), "node_modules")
	mkGit(t, filepath.Join(root, "pkg"))
	repos, errs := Find(context.Background(), cfgFor(3, []string{"node_modules"}, root))
	if len(errs) != 0 || len(repos) != 1 {
		t.Fatalf("repos %v errs %v", repos, errs)
	}
}

func TestFindSkipsJunctionLoop(t *testing.T) {
	root := tempDir(t)
	a := filepath.Join(root, "a")
	mkGit(t, a)
	link := filepath.Join(a, "loop")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, root).CombinedOutput(); err != nil {
		t.Skipf("cannot make a junction here: %v %s", err, out) // reported by the caller as a skip
	}
	t.Cleanup(func() { os.Remove(link) }) // the junction itself, never what it points to

	done := make(chan struct{})
	var repos []Repo
	var errs []error
	go func() {
		repos, errs = Find(context.Background(), cfgFor(5, nil, root))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("Find did not finish: it followed the junction")
	}
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	if got := paths(repos); !reflect.DeepEqual(got, []string{a}) {
		t.Fatalf("got %v", got)
	}
	if tag, err := reparseTag(link); err != nil || !pointsElsewhere(tag) {
		t.Errorf("junction tag %#x err %v", tag, err)
	}
	if tag, err := reparseTag(a); err != nil || tag != 0 {
		t.Errorf("plain folder tag %#x err %v", tag, err)
	}
	// A root that is a link is followed, because the user named it.
	repos, errs = Find(context.Background(), cfgFor(1, nil, link))
	if len(errs) != 0 || len(repos) != 1 || !strings.EqualFold(repos[0].Path, filepath.Join(link, "a")) {
		t.Fatalf("root link: %v %v", repos, errs)
	}
}

func TestPointsElsewhere(t *testing.T) {
	for tag, want := range map[uint32]bool{
		0xA000000C: true,  // symbolic link
		0xA0000003: true,  // junction
		0x9000001A: false, // OneDrive and other cloud files
		0x9000701A: false,
		0x80000017: false,
		0:          false,
	} {
		if got := pointsElsewhere(tag); got != want {
			t.Errorf("%#x: %v", tag, got)
		}
	}
}

func TestFindSkipsBareAndGitFolder(t *testing.T) {
	root := tempDir(t)
	bare := filepath.Join(root, "bare.git")
	gitT(t, root, "init", "-q", "--bare", bare)
	mkGit(t, filepath.Join(bare, "hooks", "planted")) // inside a bare repo: never entered
	real := newRepo(t, filepath.Join(root, "real"))
	mkGit(t, filepath.Join(real, ".git", "modules", "planted"))
	mkGit(t, filepath.Join(real, ".git", "planted"))

	repos, errs := Find(context.Background(), cfgFor(6, nil, root))
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	if got := paths(repos); !reflect.DeepEqual(got, []string{real}) {
		t.Fatalf("got %v", got)
	}
}

func TestFindOverlapAndErrors(t *testing.T) {
	root := tempDir(t)
	a := filepath.Join(root, "sub", "a")
	mkGit(t, a)
	mkGit(t, filepath.Join(root, "b"))
	file := filepath.Join(root, "afile")
	writeFile(t, file, "x")
	missing := filepath.Join(root, "none")

	repos, errs := Find(context.Background(), cfgFor(5, nil,
		root, filepath.Join(root, "sub"), strings.ToUpper(filepath.Join(root, "sub")), missing, file))
	if got := paths(repos); len(got) != 2 || got[0] != filepath.Join(root, "b") || got[1] != a {
		t.Fatalf("got %v", got)
	}
	if len(errs) != 2 {
		t.Fatalf("errors: %v", errs)
	}
	var rm rootMissingError
	if !errors.As(errs[0], &rm) || rm.Path != missing || errs[0].Error() != missing+" does not exist." {
		t.Errorf("missing root error: %v", errs[0])
	}
	if !strings.Contains(errs[1].Error(), "afile") {
		t.Errorf("file root error: %v", errs[1])
	}
}

func TestFindLabels(t *testing.T) {
	root := tempDir(t)
	mkGit(t, filepath.Join(root, "x", "app"))
	mkGit(t, filepath.Join(root, "y", "App"))
	mkGit(t, filepath.Join(root, "z", "other"))
	mkGit(t, filepath.Join(root, "p", "q", "twin"))
	mkGit(t, filepath.Join(root, "r", "q", "twin"))
	repos, errs := Find(context.Background(), cfgFor(5, nil, root))
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	got := map[string]string{}
	for _, r := range repos {
		got[filepath.Join(filepath.Base(filepath.Dir(r.Path)), r.Name)] = r.Label
	}
	want := map[string]string{
		`x\app`: "app (x)", `y\App`: "App (y)", `z\other`: "other",
		`q\twin`: "", // two entries share this key; checked below
	}
	for k, v := range want {
		if k != `q\twin` && got[k] != v {
			t.Errorf("%s: label %q want %q", k, got[k], v)
		}
	}
	labels := map[string]bool{}
	for _, r := range repos {
		if labels[strings.ToLower(r.Label)] {
			t.Errorf("label %q is not unique", r.Label)
		}
		labels[strings.ToLower(r.Label)] = true
		if r.Name == "twin" && !strings.Contains(r.Label, `q\`) {
			t.Errorf("twin label %q", r.Label)
		}
	}
}

func TestFindStopsWhenCancelled(t *testing.T) {
	root := tempDir(t)
	mkGit(t, filepath.Join(root, "a"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	repos, errs := Find(ctx, cfgFor(5, nil, root))
	if len(repos) != 0 || len(errs) != 1 || !errors.Is(errs[0], context.Canceled) {
		t.Fatalf("repos %v errs %v", repos, errs)
	}
}

func TestFindNoReposIsEmptyNotNil(t *testing.T) {
	repos, errs := Find(context.Background(), cfgFor(5, nil, tempDir(t)))
	if len(repos) != 0 || len(errs) != 0 {
		t.Fatalf("repos %v errs %v", repos, errs)
	}
}
