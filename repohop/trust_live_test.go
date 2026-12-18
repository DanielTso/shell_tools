package main

import (
	"context"
	"crypto/sha1"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// Tests of reading a repo the version 2 way. They run the real git on repos made
// in temp folders. "git was never started" is checked with the source's onGit
// hook, which sees every command's arguments just before it starts.

const unc = `\\127.0.0.1\nope\x`

// recordCommands makes g note the arguments of every git command it starts.
func recordCommands(g *gitSource) *[][]string {
	var ran [][]string
	g.onGit = func(args []string) { ran = append(ran, append([]string(nil), args...)) }
	return &ran
}

// started reports whether a command with this name (its first argument after
// -C <repo>) was started.
func started(ran [][]string, name string) bool {
	for _, args := range ran {
		for i, a := range args {
			if a == "-C" {
				if i+2 < len(args) && args[i+2] == name {
					return true
				}
			}
		}
	}
	return false
}

// repoWithSubmodule makes a repo with a populated submodule at libs/sub.
func repoWithSubmodule(t *testing.T) (repo, subDir string) {
	t.Helper()
	root := tempDir(t)
	sub := newRepo(t, filepath.Join(root, "libsrc"))
	repo = newRepo(t, filepath.Join(root, "repo"))
	gitT(t, repo, "-c", "protocol.file.allow=always", "submodule", "add", "-q", sub, "libs/sub")
	gitT(t, repo, "commit", "-q", "-m", "submodule")
	return repo, filepath.Join(repo, "libs", "sub")
}

// traceOf runs fn with git writing a trace2 event log, and returns the log.
func traceOf(t *testing.T, fn func()) string {
	t.Helper()
	file := filepath.Join(tempDir(t), "trace.json")
	t.Setenv("GIT_TRACE2_EVENT", file)
	fn()
	t.Setenv("GIT_TRACE2_EVENT", "")
	data, _ := os.ReadFile(file)
	return string(data)
}

// writeIndex replaces a repo's index with version 2 entries whose names are
// taken as given. Each entry has mode 100644, a zero stat block and the given
// blob id, so git has to read the file to compare.
func writeIndex(t *testing.T, repo string, entries map[string]string) { // name -> blob id in hex
	t.Helper()
	names := make([]string, 0, len(entries))
	for n := range entries {
		names = append(names, n)
	}
	sort.Strings(names)
	var buf []byte
	buf = append(buf, "DIRC"...)
	buf = binary.BigEndian.AppendUint32(buf, 2)
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(names)))
	for _, n := range names {
		start := len(buf)
		for i := 0; i < 10; i++ { // ctime s, ns, mtime s, ns, dev, ino, mode, uid, gid, size
			v := uint32(0)
			if i == 6 {
				v = 0o100644
			}
			buf = binary.BigEndian.AppendUint32(buf, v)
		}
		id := entries[n]
		for i := 0; i < 20; i++ {
			var b byte
			for _, c := range id[2*i : 2*i+2] {
				b = b<<4 | byte(strings.IndexRune("0123456789abcdef", c))
			}
			buf = append(buf, b)
		}
		buf = binary.BigEndian.AppendUint16(buf, uint16(len(n)))
		buf = append(buf, n...)
		pad := 8 - (len(buf)-start)%8
		buf = append(buf, make([]byte, pad)...) // 1 to 8 NULs
	}
	sum := sha1.Sum(buf)
	buf = append(buf, sum[:]...)
	if err := os.WriteFile(filepath.Join(repo, ".git", "index"), buf, 0o644); err != nil {
		t.Fatal(err)
	}
}

func notChecked(t *testing.T, err error, want reason) notCheckedError {
	t.Helper()
	var nc notCheckedError
	if !errors.As(err, &nc) {
		t.Fatalf("error %v (%T) is not a notCheckedError", err, err)
	}
	if nc.Reason != want {
		t.Errorf("reason %q, want %q: %v", nc.Reason, want, err)
	}
	return nc
}

func TestScanStopsOnAnOrderFile(t *testing.T) {
	repo := newRepo(t, filepath.Join(tempDir(t), "r"))
	gitT(t, repo, "config", "--local", "diff.orderFile", "order.txt")
	writeFile(t, filepath.Join(repo, "README.md"), "changed\n")
	g := testSource(t)
	ran := recordCommands(g)
	_, err := g.State(context.Background(), repo)
	nc := notChecked(t, err, reasonSettings)
	if !strings.Contains(nc.Text, "diff.orderfile") || !strings.Contains(nc.Text, "does not know to be harmless") {
		t.Errorf("text %q", nc.Text)
	}
	if started(*ran, "status") {
		t.Error("status was started")
	}
	// the keys are named, five at most
	for i := 0; i < 7; i++ {
		gitT(t, repo, "config", "--local", "zzz"+string(rune('a'+i))+".k", "1")
	}
	_, err = g.State(context.Background(), repo)
	if nc := notChecked(t, err, reasonSettings); !strings.Contains(nc.Text, " and 3 more") {
		t.Errorf("text %q", nc.Text)
	}
}

func TestScanStopsOnAnInclude(t *testing.T) {
	repo := newRepo(t, filepath.Join(tempDir(t), "r"))
	writeFile(t, filepath.Join(repo, ".git", "x.cfg"), "[user]\n\tname = x\n")
	gitT(t, repo, "config", "--local", "include.path", "x.cfg")
	g := testSource(t)
	ran := recordCommands(g)
	_, err := g.State(context.Background(), repo)
	notChecked(t, err, reasonInclude)
	if len(*ran) != 0 {
		t.Errorf("git was started: %v", *ran)
	}
}

func TestScanStopsOnAnOutsideIndexName(t *testing.T) {
	repo := newRepo(t, filepath.Join(tempDir(t), "r"))
	id := strings.TrimSpace(gitT(t, repo, "rev-parse", "HEAD:README.md"))
	writeIndex(t, repo, map[string]string{"README.md": id, "../outside/o.txt": id})
	g := testSource(t)
	ran := recordCommands(g)
	_, err := g.State(context.Background(), repo)
	nc := notChecked(t, err, reasonIndexName)
	if !strings.Contains(nc.Text, "../outside/o.txt") {
		t.Errorf("text %q", nc.Text)
	}
	if !started(*ran, "ls-files") || started(*ran, "status") {
		t.Errorf("commands: %v", *ran)
	}
}

func TestScanStopsOnAnEmptyGitFolder(t *testing.T) {
	dir := bareLookalike(t)
	g := testSource(t)
	ran := recordCommands(g)
	_, err := g.State(context.Background(), dir)
	notChecked(t, err, reasonGitFolder)
	if len(*ran) != 0 {
		t.Errorf("git was started: %v", *ran)
	}
}

func TestScanStopsOnAGitFileThatIsNotPlain(t *testing.T) {
	for _, text := range []string{`\??\UNC\127.0.0.1\x\y`, `//127.0.0.1/x/y`, `C:x`, `\\127.0.0.1\x\y`} {
		repo := newRepo(t, filepath.Join(tempDir(t), "r"))
		os.RemoveAll(filepath.Join(repo, ".git"))
		writeFile(t, filepath.Join(repo, ".git"), "gitdir: "+text+"\n")
		g := testSource(t)
		ran := recordCommands(g)
		_, err := g.State(context.Background(), repo)
		notChecked(t, err, reasonPath)
		if len(*ran) != 0 {
			t.Errorf("%s: git was started: %v", text, *ran)
		}
		if err := g.Fetch(context.Background(), repo); err == nil {
			t.Errorf("%s: a fetch was accepted", text)
		} else {
			notChecked(t, err, reasonPath)
		}
	}
}

func TestScanStopsOnAQuotedAlternate(t *testing.T) {
	repo := newRepo(t, filepath.Join(tempDir(t), "r"))
	writeFile(t, filepath.Join(repo, ".git", "objects", "info", "alternates"), `"\\\\127.0.0.1\\nope\\x"`+"\n")
	g := testSource(t)
	ran := recordCommands(g)
	_, err := g.State(context.Background(), repo)
	notChecked(t, err, reasonPath)
	if len(*ran) != 0 {
		t.Errorf("git was started: %v", *ran)
	}
}

func TestScanStopsOnAJunctionInsideGit(t *testing.T) {
	repo := newRepo(t, filepath.Join(tempDir(t), "r"))
	mkJunction(t, filepath.Join(repo, ".git", "hooks2"), tempDir(t))
	g := testSource(t)
	ran := recordCommands(g)
	_, err := g.State(context.Background(), repo)
	notChecked(t, err, reasonLink)
	if len(*ran) != 0 {
		t.Errorf("git was started: %v", *ran)
	}
}

func TestScanStopsOnANestedGitFile(t *testing.T) {
	repo := newRepo(t, filepath.Join(tempDir(t), "r"))
	writeFile(t, filepath.Join(repo, "new", ".git"), "gitdir: //127.0.0.1/x/y\n")
	g := testSource(t)
	ran := recordCommands(g)
	_, err := g.State(context.Background(), repo)
	notChecked(t, err, reasonPath)
	if started(*ran, "status") {
		t.Error("status was started")
	}
}

func TestScanStopsOnASubmoduleWithANetworkPath(t *testing.T) {
	repo, sub := repoWithSubmodule(t)
	writeFile(t, filepath.Join(sub, ".git"), "gitdir: "+unc+"\n")
	g := testSource(t)
	ran := recordCommands(g)
	_, err := g.State(context.Background(), repo)
	nc := notChecked(t, err, reasonPath)
	if !strings.HasPrefix(nc.Text, "submodule libs/sub: ") {
		t.Errorf("text %q", nc.Text)
	}
	if started(*ran, "status") {
		t.Error("status was started")
	}
}

func TestSubmoduleBehindAJunctionIsRefused(t *testing.T) {
	repo, _ := repoWithSubmodule(t)
	libs := filepath.Join(repo, "libs")
	moved := filepath.Join(filepath.Dir(repo), "libs-moved")
	if err := os.Rename(libs, moved); err != nil {
		t.Fatal(err)
	}
	mkJunction(t, libs, moved)
	g := testSource(t)
	ran := recordCommands(g)
	_, err := g.State(context.Background(), repo)
	notChecked(t, err, reasonLink)
	if started(*ran, "status") {
		t.Error("status was started")
	}
}

func TestTooManySubmodulesAreNotRead(t *testing.T) {
	repo, _ := repoWithSubmodule(t)
	old := maxSubmodules
	maxSubmodules = 0
	t.Cleanup(func() { maxSubmodules = old })
	_, err := testSource(t).State(context.Background(), repo)
	if nc := notChecked(t, err, reasonTooBig); !strings.Contains(nc.Text, "submodules") {
		t.Errorf("text %q", nc.Text)
	}
}

func TestWayOutTurnsNewFilesOff(t *testing.T) {
	root := tempDir(t)
	repo := newRepo(t, filepath.Join(root, "r"))
	writeFile(t, filepath.Join(repo, "README.md"), "changed\n")
	writeFile(t, filepath.Join(repo, "new.txt"), "new\n")
	outside := filepath.Join(root, "outside")
	writeFile(t, filepath.Join(outside, "o.txt"), "x")
	mkJunction(t, filepath.Join(repo, "pkg"), outside)
	st, err := testSource(t).State(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	if st.Changed != 1 || st.Untracked != 0 || !strings.Contains(st.NewFilesNote, "pkg is a link that leads out of this repo") {
		t.Errorf("%+v", st)
	}
}

func TestJunctionInsideTheRepoIsFine(t *testing.T) {
	repo := newRepo(t, filepath.Join(tempDir(t), "r"))
	writeFile(t, filepath.Join(repo, "src", "a.txt"), "x")
	writeFile(t, filepath.Join(repo, "new.txt"), "new\n")
	mkJunction(t, filepath.Join(repo, "alias"), filepath.Join(repo, "src"))
	st, err := testSource(t).State(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	if st.NewFilesNote != "" || st.Untracked < 1 {
		t.Errorf("%+v", st)
	}
}

func TestWorktreeAndSubmoduleAreRead(t *testing.T) {
	repo, sub := repoWithSubmodule(t)
	wt := filepath.Join(filepath.Dir(repo), "wt")
	gitT(t, repo, "worktree", "add", "-q", "-b", "feat", wt)
	g := testSource(t)
	for _, c := range []struct{ dir, branch string }{{repo, "main"}, {wt, "feat"}, {sub, "main"}} {
		st, err := g.State(context.Background(), c.dir)
		if err != nil || st.Branch != c.branch {
			t.Errorf("%s: %+v %v", c.dir, st, err)
		}
	}
}

func TestRepoUnderAJunctionRootIsRead(t *testing.T) {
	root := tempDir(t)
	real := filepath.Join(root, "real")
	newRepo(t, filepath.Join(real, "repo"))
	link := filepath.Join(root, "link")
	mkJunction(t, link, real)
	g := testSource(t)
	g.cfg.Roots = []string{link}
	st, err := g.State(context.Background(), filepath.Join(link, "repo"))
	if err != nil || st.Branch != "main" {
		t.Errorf("%+v %v", st, err)
	}
}

func TestGitMustAgreeOnTheFolders(t *testing.T) {
	p := &gitPlace{GitDir: `C:\Work\r\.git\worktrees\wt`, Common: `C:\Work\r\.git`}
	cases := []struct {
		name, out, trueGit, trueCommon string
		want                           bool
	}{
		{"the same", "C:/Work/r/.git/worktrees/wt\nC:/Work/r/.git\n", "", "", true},
		{"another case and slashes", "c:/work/R/.GIT/worktrees/WT\nc:\\work\\r\\.git\n", "", "", true},
		{"windows line ends", "C:/Work/r/.git/worktrees/wt\r\nC:/Work/r/.git\r\n", "", "", true},
		{"the true path", "D:/Real/r/.git/worktrees/wt\nD:/Real/r/.git\n", `D:\Real\r\.git\worktrees\wt`, `D:\Real\r\.git`, true},
		{"another git folder", "C:/Work/other/.git\nC:/Work/r/.git\n", "", "", false},
		{"another common folder", "C:/Work/r/.git/worktrees/wt\nC:/Work/other/.git\n", "", "", false},
		{"the lines swapped", "C:/Work/r/.git\nC:/Work/r/.git/worktrees/wt\n", "", "", false},
		{"one line", "C:/Work/r/.git/worktrees/wt\n", "", "", false},
		{"three lines", "C:/Work/r/.git/worktrees/wt\nC:/Work/r/.git\nx\n", "", "", false},
		{"nothing", "", "", "", false},
	}
	for _, c := range cases {
		if got := agree([]byte(c.out), p, c.trueGit, c.trueCommon); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

// changingFS returns other content for config the second time it is read.
type changingFS struct {
	repoFS
	reads int
}

func (c *changingFS) Read(path string, max int64) ([]byte, error) {
	if strings.HasSuffix(strings.ToLower(path), `\config`) {
		c.reads++
		if c.reads == 2 {
			return []byte("[user]\n\tname = changed\n"), nil
		}
	}
	return c.repoFS.Read(path, max)
}

func TestChangedSettingsDiscardTheResult(t *testing.T) {
	repo := newRepo(t, filepath.Join(tempDir(t), "r"))
	g := testSource(t)
	g.newFS = func(r string) repoFS { return &changingFS{repoFS: newWinFS(r, g.cfg.Roots)} }
	st, err := g.State(context.Background(), repo)
	notChecked(t, err, reasonChanged)
	if st.Commit != "" || st.Branch != "" {
		t.Errorf("a state was kept: %+v", st)
	}
}

func TestLastFetchDoesNotFollowLinks(t *testing.T) {
	f := newFakeFS()
	f.plainRepo(`C:\r`)
	f.link(`C:\r\.git\FETCH_HEAD`, `\??\C:\elsewhere\FETCH_HEAD`, false, false)
	f.put(`C:\elsewhere\FETCH_HEAD`, &fakeNode{kind: kindFile, content: "x", mod: time.Unix(5000, 0)})
	p, err := checkBeforeGit(context.Background(), f, `C:\r`)
	if err == nil {
		t.Fatal("a link inside the git folder was accepted")
	}
	_ = p
	// when only the date is asked for, a link gives no date and nothing behind it is touched
	g := newFakeFS()
	g.plainRepo(`C:\r`)
	pp, err := checkBeforeGit(context.Background(), g, `C:\r`)
	if err != nil {
		t.Fatal(err)
	}
	g.link(`C:\r\.git\FETCH_HEAD`, `\??\C:\elsewhere\FETCH_HEAD`, false, false)
	g.put(`C:\elsewhere\FETCH_HEAD`, &fakeNode{kind: kindFile, content: "x", mod: time.Unix(5000, 0)})
	if got := lastFetch(g, pp); !got.IsZero() {
		t.Errorf("got %v", got)
	}
	if g.touchedBelow(`C:\elsewhere`) {
		t.Error("something behind the link was touched")
	}
	// a worktree's own FETCH_HEAD counts, an empty one does not
	h := worktreeFake()
	h.put(`C:\main\.git\worktrees\wt\FETCH_HEAD`, &fakeNode{kind: kindFile, content: "x", mod: time.Unix(7000, 0)})
	h.put(`C:\main\.git\FETCH_HEAD`, &fakeNode{kind: kindFile, content: "x", mod: time.Unix(6000, 0)})
	hp, err := checkBeforeGit(context.Background(), h, `C:\wt`)
	if err != nil {
		t.Fatal(err)
	}
	if got := lastFetch(h, hp); !got.Equal(time.Unix(7000, 0)) {
		t.Errorf("got %v", got)
	}
	h.put(`C:\main\.git\worktrees\wt\FETCH_HEAD`, &fakeNode{kind: kindFile, mod: time.Unix(9000, 0)})
	h.size0(`C:\main\.git\worktrees\wt\FETCH_HEAD`)
	if got := lastFetch(h, hp); !got.Equal(time.Unix(6000, 0)) {
		t.Errorf("with an empty one: got %v", got)
	}
}

// size0 makes a file empty, whatever its content says.
func (f *fakeFS) size0(path string) {
	f.nodes[fkey(path)].content = ""
	f.nodes[fkey(path)].size = 0
}

// ---- carried over from version 1: what status opens inside submodules ----

func TestScanOfASubmoduleThatIsFine(t *testing.T) {
	repo, sub := repoWithSubmodule(t)
	var err error
	trace := traceOf(t, func() { _, err = testSource(t).State(context.Background(), repo) })
	if err != nil || !strings.Contains(trace, `"name":"status"`) {
		t.Fatalf("error %v", err)
	}
	// a submodule that is not checked out has no .git, and is skipped
	os.RemoveAll(sub)
	os.MkdirAll(sub, 0o755)
	if _, err := testSource(t).State(context.Background(), repo); err != nil {
		t.Fatalf("an empty submodule folder: %v", err)
	}
	os.RemoveAll(sub)
	if _, err := testSource(t).State(context.Background(), repo); err != nil {
		t.Fatalf("a missing submodule folder: %v", err)
	}
}

func TestListingSubmodulesOpensNothingInside(t *testing.T) {
	repo, _ := repoWithSubmodule(t)
	g := testSource(t)
	count := func(args ...string) int {
		trace := traceOf(t, func() {
			if _, err := g.git(context.Background(), repo, overrides(nil), true, args...); err != nil {
				t.Fatal(err)
			}
		})
		return strings.Count(trace, `"event":"def_repo"`)
	}
	// def_repo is written once for each repository that git opens in this process
	if n := count("ls-files", "--stage", "-z"); n != 1 {
		t.Errorf("ls-files opened %d repos, want only the one it was started in", n)
	}
	// control: status does open the submodule, which is why its .git file must be checked
	if n := count("status", "--porcelain=v2", "--branch", "--ignore-submodules=dirty"); n != 2 {
		t.Errorf("status opened %d repos, want 2 (the repo and its submodule)", n)
	}
}

func TestStatusOpensOnlyTheFirstLevelOfSubmodules(t *testing.T) {
	// If git ever opened submodules of submodules too, they would need the same check.
	root := tempDir(t)
	inner := newRepo(t, filepath.Join(root, "inner"))
	mid := newRepo(t, filepath.Join(root, "mid"))
	gitT(t, mid, "-c", "protocol.file.allow=always", "submodule", "add", "-q", inner, "deep")
	gitT(t, mid, "commit", "-q", "-m", "s")
	repo := newRepo(t, filepath.Join(root, "repo"))
	gitT(t, repo, "-c", "protocol.file.allow=always", "submodule", "add", "-q", mid, "libs/mid")
	gitT(t, repo, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--recursive", "-q")
	gitT(t, repo, "commit", "-q", "-m", "s")
	gitT(t, repo, "config", "--local", "submodule.libs/mid.ignore", "none")
	gitT(t, repo, "config", "--local", "diff.ignoreSubmodules", "none")
	var err error
	trace := traceOf(t, func() { _, err = testSource(t).State(context.Background(), repo) })
	if err != nil {
		t.Fatal(err)
	}
	// every git command writes its own def_repo for repo 1; a submodule is repo 2 and one inside it repo 3
	if n := strings.Count(trace, `"repo":2,"worktree"`); n != 1 || strings.Contains(trace, `"repo":3,"worktree"`) {
		t.Errorf("status opened %d submodules (and some inside them: %v), want only the first level, once", n, strings.Contains(trace, `"repo":3,"worktree"`))
	}
}

// TestRepoFolderNamedWithATrailingDotIsRefused is the reviewer's case: a folder
// whose name ends in a dot is opened as written by the no-link walk, but git
// and the file search follow the Windows rules and land in the folder without
// the dot. The two must never be different folders, so the repo is refused
// before anything is opened.
func TestRepoFolderNamedWithATrailingDotIsRefused(t *testing.T) {
	root := tempDir(t)
	other := newRepo(t, filepath.Join(root, "other"))
	proj := filepath.Join(root, "proj")
	writeFile(t, filepath.Join(proj, ".git"), "gitdir: "+filepath.ToSlash(filepath.Join(other, ".git"))+"\n")
	// proj. (with the dot) holds a clean looking repo, made through a \\?\ path
	dotted := `\\?\` + proj + "."
	for _, d := range []string{`.git\objects`, `.git\refs`} {
		if err := os.MkdirAll(dotted+`\`+d, 0o755); err != nil {
			t.Skipf("this machine cannot make a folder that ends in a dot: %v", err)
		}
	}
	t.Cleanup(func() { os.RemoveAll(dotted) })
	for name, text := range map[string]string{"HEAD": "ref: refs/heads/main\n", "config": "[core]\n\tbare = false\n"} {
		if err := os.WriteFile(dotted+`\.git\`+name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, repo := range []string{proj + ".", proj + " ", filepath.Join(root, "a.", "r"), filepath.Join(root, "a ", "r")} {
		g := testSource(t)
		ran := recordCommands(g)
		_, err := g.State(context.Background(), repo)
		if err == nil {
			t.Errorf("%q was read", repo)
			continue
		}
		notChecked(t, err, reasonPath)
		if len(*ran) != 0 {
			t.Errorf("%q: git was started: %v", repo, *ran)
		}
		if err := g.Fetch(context.Background(), repo); err == nil {
			t.Errorf("%q: a fetch was accepted", repo)
		} else {
			notChecked(t, err, reasonPath)
		}
	}
}

func TestHuskyRepoIsRead(t *testing.T) {
	repo := newRepo(t, filepath.Join(tempDir(t), "r"))
	mk := &marks{dir: tempDir(t)}
	gitT(t, repo, "config", "--local", "core.hooksPath", ".husky/_")
	for _, hook := range []string{"post-checkout", "pre-commit", "reference-transaction"} {
		writeFile(t, filepath.Join(repo, ".husky", "_", hook), "#!/bin/sh\n"+mk.cmd("hook-"+hook, "")+"\n")
	}
	writeFile(t, filepath.Join(repo, "new.txt"), "x")
	st, err := testSource(t).State(context.Background(), repo)
	if err != nil || st.Untracked < 1 {
		t.Fatalf("%+v %v", st, err)
	}
	if got := mk.found(); len(got) != 0 {
		t.Errorf("a hook ran: %v", got)
	}
}

// TestRefStorageWithAPlaceIsRefused: with core.repositoryformatversion=1,
// extensions.refStorage=files://<folder> makes git read HEAD and every ref from
// that folder (here a local one; a network path would be opened by every reading
// command). Only the one git command that lists the settings may run: it does not
// read refs.
func TestRefStorageWithAPlaceIsRefused(t *testing.T) {
	root := tempDir(t)
	repo := newRepo(t, filepath.Join(root, "r"))
	alt := filepath.Join(root, "altrefs")
	writeFile(t, filepath.Join(alt, "HEAD"), "ref: refs/heads/elsewhere\n")
	cfg := filepath.Join(repo, ".git", "config")
	data, _ := os.ReadFile(cfg)
	text := strings.Replace(string(data), "repositoryformatversion = 0", "repositoryformatversion = 1", 1) +
		"[extensions]\n\trefStorage = files://" + filepath.ToSlash(alt) + "\n"
	if err := os.WriteFile(cfg, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	// control: git reads the branch from the other folder
	if out, _ := gitRun(t, repo, "symbolic-ref", "HEAD"); !strings.Contains(out, "elsewhere") {
		t.Skipf("control: git does not read refs from the place named (%q), so this proves nothing", out)
	}
	g := testSource(t)
	ran := recordCommands(g)
	_, err := g.State(context.Background(), repo)
	nc := notChecked(t, err, reasonSettings)
	if !strings.Contains(nc.Text, "extensions.refstorage") {
		t.Errorf("text %q", nc.Text)
	}
	for _, name := range []string{"status", "ls-files", "rev-parse", "rev-list", "for-each-ref", "symbolic-ref"} {
		if started(*ran, name) {
			t.Errorf("%s was started", name)
		}
	}
	if err := g.Fetch(context.Background(), repo); err == nil {
		t.Error("a fetch was accepted")
	} else {
		notChecked(t, err, reasonSettings)
	}
}

// TestJunctionIntoAGitFolderTurnsNewFilesOff: a junction inside the repo that
// points into a .git folder lets git follow a .git file that the walk never saw
// (it does not enter .git folders). Status then prints the junction as a folder
// that holds a repo. So such a junction is a way out, like one that leaves the repo.
func TestJunctionIntoAGitFolderTurnsNewFilesOff(t *testing.T) {
	for _, nested := range []bool{false, true} {
		root := tempDir(t)
		repo := newRepo(t, filepath.Join(root, "r"))
		other := newRepo(t, filepath.Join(root, "other"))
		gitDir := filepath.Join(repo, ".git")
		if nested {
			sub := filepath.Join(repo, "sub")
			os.MkdirAll(sub, 0o755)
			gitT(t, sub, "init", "-q", "-b", "main")
			gitDir = filepath.Join(sub, ".git")
		}
		pl := filepath.Join(gitDir, "pl")
		writeFile(t, filepath.Join(pl, ".git"), "gitdir: "+filepath.ToSlash(filepath.Join(other, ".git"))+"\n")
		mkJunction(t, filepath.Join(repo, "j1"), pl)
		writeFile(t, filepath.Join(repo, "new.txt"), "x")

		// control: git, asked to look for new files, follows the junction and reads the .git file
		out, _ := gitRun(t, repo, "status", "--porcelain=v2", "--untracked-files=all")
		followed := strings.Contains(out, "j1/")

		g := testSource(t)
		st, err := g.State(context.Background(), repo)
		if err != nil {
			t.Fatalf("nested %v: %v", nested, err)
		}
		if !strings.Contains(st.NewFilesNote, "j1 is a link that leads out of this repo") || st.Untracked != 0 {
			t.Errorf("nested %v: %+v", nested, st)
		}
		if !followed {
			t.Logf("nested %v: control: git did not list j1/, so only the note is proved", nested)
		}
	}
}

func TestTrackedFileThatBecameAFolderIsLookedAtWhenTheWalkStops(t *testing.T) {
	old := maxWorkEntries
	maxWorkEntries = 2
	t.Cleanup(func() { maxWorkEntries = old })
	repo := newRepo(t, filepath.Join(tempDir(t), "r"))
	for _, n := range []string{"aaa1", "aaa2", "aaa3", "zzz"} {
		writeFile(t, filepath.Join(repo, n), n)
	}
	gitT(t, repo, "add", "-A")
	gitT(t, repo, "commit", "-q", "-m", "files")
	os.Remove(filepath.Join(repo, "zzz"))
	writeFile(t, filepath.Join(repo, "zzz", ".git"), "gitdir: //127.0.0.1/x/y\n")
	g := testSource(t)
	ran := recordCommands(g)
	_, err := g.State(context.Background(), repo)
	notChecked(t, err, reasonPath)
	if started(*ran, "status") {
		t.Error("status was started")
	}
}

// TestTrackedPathThroughAJunctionThatLeadsOutIsRefused: a repo tracks j1/pl, and
// j1 has become a junction to a folder with a .git file in it. The walk of the work
// folder finishes (and says "a way out"), so git is told not to look for new
// files, but git still follows the .git file under the tracked path: status shows
// j1/pl as a repo. The tracked paths are looked at whenever there is a note.
func TestTrackedPathThroughAJunctionThatLeadsOutIsRefused(t *testing.T) {
	for _, intoGit := range []bool{true, false} {
		root := tempDir(t)
		repo := newRepo(t, filepath.Join(root, "r"))
		other := newRepo(t, filepath.Join(root, "other"))
		writeFile(t, filepath.Join(repo, "j1", "pl"), "tracked")
		gitT(t, repo, "add", "j1/pl")
		gitT(t, repo, "commit", "-q", "-m", "j1")
		os.RemoveAll(filepath.Join(repo, "j1"))
		target := filepath.Join(root, "outside")
		if intoGit {
			target = filepath.Join(repo, ".git", "x") // rule 4 lets a .git file lie inside .git
		}
		writeFile(t, filepath.Join(target, "pl", ".git"), "gitdir: "+filepath.ToSlash(filepath.Join(other, ".git"))+"\n")
		mkJunction(t, filepath.Join(repo, "j1"), target)

		g := testSource(t)
		ran := recordCommands(g)
		_, err := g.State(context.Background(), repo)
		if err == nil {
			t.Errorf("into .git %v: the repo was read", intoGit)
			continue
		}
		notChecked(t, err, reasonLink)
		if started(*ran, "status") {
			t.Errorf("into .git %v: status was started", intoGit)
		}
	}
}

// A junction that leads out and is not on the way to a tracked path keeps its
// note, and the repo is still read (an npm-linked package).
func TestJunctionOutsideOnNoTrackedPathIsStillANote(t *testing.T) {
	root := tempDir(t)
	repo := newRepo(t, filepath.Join(root, "r"))
	writeFile(t, filepath.Join(root, "pkg", "index.js"), "x")
	mkJunction(t, filepath.Join(repo, "linked"), filepath.Join(root, "pkg"))
	st, err := testSource(t).State(context.Background(), repo)
	if err != nil || !strings.Contains(st.NewFilesNote, "linked is a link") {
		t.Errorf("%+v %v", st, err)
	}
}

// Rule 19 must see a nested .git file that is swapped after it was checked.
func TestNestedGitFilesAreFingerprinted(t *testing.T) {
	f := newFakeFS()
	f.plainRepo(`C:\r`)
	f.plainRepo(`C:\r\other`)
	f.file(`C:\r\new\.git`, "gitdir: ../other/.git\n")
	f.plainRepo(`C:\r\nested`)
	f.file(`C:\r\nested\.git\commondir`, "../../other/.git\n")
	p, err := checkBeforeGit(context.Background(), f, `C:\r`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := checkWorkFolder(context.Background(), f, p); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`C:\r\new\.git`, `C:\r\nested\.git\commondir`} {
		if len(p.files[want]) != 64 {
			t.Errorf("%s: fingerprint %q", want, p.files[want])
		}
	}
	if got, err := p.changed(f); got || err != nil {
		t.Fatalf("nothing changed: %v %v", got, err)
	}
	f.file(`C:\r\new\.git`, "gitdir: //h/s/x\n")
	if got, _ := p.changed(f); !got {
		t.Error("a nested .git file that was swapped was not noticed")
	}
	f2 := newFakeFS()
	f2.plainRepo(`C:\r`)
	f2.plainRepo(`C:\r\nested`)
	q, _ := checkBeforeGit(context.Background(), f2, `C:\r`)
	checkWorkFolder(context.Background(), f2, q)
	if q.files[`C:\r\nested\.git\commondir`] != absent {
		t.Errorf("a commondir that is not there: %q", q.files[`C:\r\nested\.git\commondir`])
	}
	f2.file(`C:\r\nested\.git\commondir`, "//h/s")
	if got, _ := q.changed(f2); !got {
		t.Error("a commondir that appeared was not noticed")
	}
}
