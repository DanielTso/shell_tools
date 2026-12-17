package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const unc = `\\127.0.0.1\nope\x`

// recordingSource is a gitSource whose "git" only records that it was started.
func recordingSource(t *testing.T) (*gitSource, string) {
	t.Helper()
	dir := tempDir(t)
	exe := filepath.Join(dir, "git.exe")
	copyFile(t, os.Args[0], exe)
	file := filepath.Join(dir, "ran")
	t.Setenv("REPOHOP_TEST_MODE", "record")
	t.Setenv("REPOHOP_TEST_OUT", file)
	g := testSource(t)
	g.exe = exe
	return g, file
}

func TestScanStopsBeforeGitOnANetworkPathInFiles(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, repo string)
		want  string
	}{
		{"gitdir of a .git file", func(t *testing.T, repo string) {
			os.RemoveAll(filepath.Join(repo, ".git"))
			writeFile(t, filepath.Join(repo, ".git"), "gitdir: "+unc+"\n")
		}, ".git"},
		{"gitdir with slashes", func(t *testing.T, repo string) {
			os.RemoveAll(filepath.Join(repo, ".git"))
			writeFile(t, filepath.Join(repo, ".git"), "gitdir: //127.0.0.1/nope/x\r\n")
		}, ".git"},
		{"commondir", func(t *testing.T, repo string) {
			writeFile(t, filepath.Join(repo, ".git", "commondir"), unc+"\n")
		}, "commondir"},
		{"alternates", func(t *testing.T, repo string) {
			writeFile(t, filepath.Join(repo, ".git", "objects", "info", "alternates"), "# a comment\n../fine\n"+unc+"\n")
		}, "alternates"},
		{"alternates, quoted", func(t *testing.T, repo string) {
			writeFile(t, filepath.Join(repo, ".git", "objects", "info", "alternates"), `"\\\\127.0.0.1\\nope\\x"`+"\n")
		}, "alternates"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			repo := newRepo(t, filepath.Join(tempDir(t), "r"))
			c.setup(t, repo)
			g, file := recordingSource(t)
			_, err := g.State(context.Background(), repo)
			if err == nil || !strings.Contains(err.Error(), "network path") || !strings.Contains(err.Error(), c.want) {
				t.Errorf("State: error %v", err)
			}
			if err := g.Fetch(context.Background(), repo); err == nil || !strings.Contains(err.Error(), "network path") {
				t.Errorf("Fetch: error %v", err)
			}
			if _, serr := os.Stat(file); serr == nil {
				t.Error("git was started although the repo points to a network path")
			}
		})
	}
}

func TestScanStopsOnANetworkPathInSettings(t *testing.T) {
	for _, key := range []string{
		"include.path", "includeIf.gitdir:C:/never/.path", "core.worktree", "core.excludesFile",
		"core.attributesFile", "core.hooksPath",
	} {
		t.Run(key, func(t *testing.T) {
			repo := newRepo(t, filepath.Join(tempDir(t), "r"))
			gitT(t, repo, "config", "--local", key, unc)
			st, err := testSource(t).State(context.Background(), repo)
			if err == nil || !strings.Contains(err.Error(), "network path") || !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(key)) {
				t.Errorf("error %v (state %+v)", err, st)
			}
		})
	}
}

func TestScanStopsOnANetworkPathInAnIncludedFile(t *testing.T) {
	// a local include is read, and what it sets is checked too
	repo := newRepo(t, filepath.Join(tempDir(t), "r"))
	inc := filepath.Join(tempDir(t), "inc.cfg")
	writeFile(t, inc, "[core]\n\texcludesFile = "+strings.ReplaceAll(unc, `\`, `\\`)+"\n")
	gitT(t, repo, "config", "--local", "include.path", filepath.ToSlash(inc))
	_, err := testSource(t).State(context.Background(), repo)
	if err == nil || !strings.Contains(err.Error(), "network path") || !strings.Contains(err.Error(), "core.excludesfile") {
		t.Errorf("error %v", err)
	}
}

func TestScanAllowsLocalPathsInFilesAndSettings(t *testing.T) {
	root := tempDir(t)
	repo := newRepo(t, filepath.Join(root, "r"))
	writeFile(t, filepath.Join(repo, ".git", "objects", "info", "alternates"), "../../../other/objects\n")
	gitT(t, repo, "config", "--local", "core.excludesFile", filepath.Join(root, "ignore"))
	gitT(t, repo, "config", "--local", "core.hooksPath", "hooks")
	if _, err := testSource(t).State(context.Background(), repo); err != nil {
		t.Fatal(err)
	}
	// a worktree: a .git file with a local gitdir, and a commondir file
	wt := filepath.Join(root, "wt")
	gitT(t, repo, "worktree", "add", "-q", "-b", "feat", wt)
	if _, err := testSource(t).State(context.Background(), wt); err != nil {
		t.Fatal(err)
	}
	// the user's own settings are trusted, even a network path
	global := filepath.Join(tempDir(t), "gitconfig")
	writeFile(t, global, "[core]\n\texcludesFile = "+strings.ReplaceAll(unc, `\`, `\\`)+"\n")
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	if _, err := testSource(t).State(context.Background(), repo); err != nil {
		t.Fatalf("the user's own network path stopped a scan: %v", err)
	}
}

// ---- alternates, several levels ----

// objectDir makes a folder that looks like an object folder, with an alternates file.
func objectDir(t *testing.T, dir string, alternates ...string) string {
	t.Helper()
	writeFile(t, filepath.Join(dir, "info", "alternates"), strings.Join(alternates, "\n")+"\n")
	return dir
}

func TestAlternatesAreFollowedForSeveralLevels(t *testing.T) {
	// repo -> a -> b -> c -> d -> e -> f -> g; git follows entries up to depth 5 and ignores deeper ones
	chain := func(t *testing.T, netAt int) (string, error) {
		repo := newRepo(t, filepath.Join(tempDir(t), "r"))
		root := tempDir(t)
		names := []string{"a", "b", "c", "d", "e", "f", "g", "h"}
		for i := len(names) - 1; i >= 0; i-- {
			next := unc // the level with the network path lists it; the others list the next folder
			if i != netAt && i+1 < len(names) {
				next = filepath.Join(root, names[i+1])
			} else if i != netAt {
				next = "../nothing"
			}
			objectDir(t, filepath.Join(root, names[i]), next)
		}
		writeFile(t, filepath.Join(repo, ".git", "objects", "info", "alternates"), filepath.Join(root, "a")+"\n")
		return repo, checkRepoFiles(repo)
	}
	// the file of the repo lists a (level 0); a's file lists b (1); ... the file in e is read at level 5
	for netAt, want := range []bool{true, true, true, true, true, true, false, false} { // a..f are read, g and h are too deep
		_, err := chain(t, netAt)
		if got := err != nil; got != want {
			t.Errorf("network path in the alternates file at level %d: error %v, want an error: %v", netAt+1, err, want)
		}
		if err != nil && !strings.Contains(err.Error(), "network path") {
			t.Errorf("level %d: %v", netAt+1, err)
		}
	}
}

func TestAlternatesLoopsEnd(t *testing.T) {
	root := tempDir(t)
	repo := newRepo(t, filepath.Join(root, "r"))
	objectDir(t, filepath.Join(root, "a"), filepath.Join(root, "b"), "../a")
	objectDir(t, filepath.Join(root, "b"), filepath.Join(root, "a"), filepath.Join(root, "b"))
	writeFile(t, filepath.Join(repo, ".git", "objects", "info", "alternates"), filepath.Join(root, "a")+"\n")
	done := make(chan error, 1)
	go func() { done <- checkRepoFiles(repo) }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("a loop of local folders: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the alternates loop did not end")
	}
	// a network path behind the loop is still found
	objectDir(t, filepath.Join(root, "b"), filepath.Join(root, "a"), unc)
	if err := checkRepoFiles(repo); err == nil || !strings.Contains(err.Error(), "network path") {
		t.Errorf("error %v", err)
	}
}

func TestAlternatesRelativeToTheirObjectFolder(t *testing.T) {
	root := tempDir(t)
	repo := newRepo(t, filepath.Join(root, "r"))
	// ../../x/objects from repo/.git/objects is root/r/x/objects... a relative entry is read from the folder that lists it
	objectDir(t, filepath.Join(root, "r", "x", "objects"), "../../y/objects")
	objectDir(t, filepath.Join(root, "r", "y", "objects"), unc)
	writeFile(t, filepath.Join(repo, ".git", "objects", "info", "alternates"), "../../x/objects\n")
	if err := checkRepoFiles(repo); err == nil || !strings.Contains(err.Error(), "network path") {
		t.Errorf("a relative chain: %v", err)
	}
}

// ---- core.worktree and the other settings, read in Go before git starts ----

func TestConfigFileScanner(t *testing.T) {
	net := `//127.0.0.1/nope/w`
	cases := []struct {
		name, text string
		refuse     bool
	}{
		{"plain", "[core]\n\tworktree = " + net + "\n", true},
		{"escaped backslashes", "[core]\n\tworktree = \\\\\\\\127.0.0.1\\\\nope\\\\w\n", true},
		{"quoted", "[core]\n\tworktree = \"" + net + "\"\n", true},
		{"half quoted", "[core]\n\tworktree = \"//127.0.0.1\"/nope\n", true},
		{"upper case", "[CORE]\n\tWorkTree = " + net + "\n", true},
		{"on the section line", "[core] worktree = " + net + "\n", true},
		{"on the section line, after other settings", "[core] bare = false worktree = " + net + "\n", false}, // not one line in git: bare takes the rest
		{"comment after", "[core]\n\tworktree = " + net + " ; a comment\n", true},
		{"hash comment", "[core]\n\tworktree = " + net + " # a comment\n", true},
		{"continuation", "[core]\n\tworktree = //127.0.0.1/\\\n\tnope/w\n", true},
		{"continuation at the start", "[core]\n\tworktree = \\\n//127.0.0.1/nope\n", true},
		{"crlf", "[core]\r\n\tworktree = " + net + "\r\n", true},
		{"crlf continuation", "[core]\r\n\tworktree = //127.0.0.1/\\\r\nnope\r\n", true},
		{"byte order mark", "\xef\xbb\xbf[core]\n\tworktree = " + net + "\n", true},
		{"second section", "[user]\n\tname = x\n[core]\n\tbare = false\n\tworktree = " + net + "\n", true},
		{"after another core section", "[core]\n\tbare = false\n[remote \"o\"]\n\turl = x\n[core]\n\tworktree = " + net + "\n", true},
		{"last one is local, first is not", "[core]\n\tworktree = " + net + "\n\tworktree = ../w\n", true},
		{"a space in the name part", "[core]\n\tworktree=" + net + "\n", true},
		{"no spaces at all", "[core]\nworktree=" + net + "\n", true},
		{"tab before equals", "[core]\n\tworktree\t=\t" + net + "\n", true},
		{"excludes file", "[core]\n\texcludesFile = " + net + "\n", true},
		{"attributes file", "[core]\n\tattributesFile = " + net + "\n", true},
		{"hooks path", "[core]\n\thooksPath = " + net + "\n", true},
		{"include", "[include]\n\tpath = " + net + "\n", true},
		{"includeIf", "[includeIf \"gitdir:C:/x/\"]\n\tpath = " + net + "\n", true},
		{"includeIf, upper case", "[INCLUDEIF \"gitdir:C:/x/\"]\n\tPATH = " + net + "\n", true},
		// git ends a comment at the first newline: a \ at its end continues nothing
		{"comment ending in a backslash", "[core]\n# note \\\n\tworktree = " + net + "\n", true},
		{"semicolon comment ending in a backslash", "[core]\n; note \\\n\tworktree = " + net + "\n", true},
		{"comment after the header ending in a backslash", "[core] # x \\\n\tworktree = " + net + "\n", true},
		{"comment after a value ending in a backslash", "[core]\n\tbare = false # x \\\n\tworktree = " + net + "\n", true},
		{"comment ending in a backslash, crlf", "[core]\r\n# note \\\r\n\tworktree = " + net + "\r\n", true},
		{"comment ending in a backslash, local path", "[core]\n# note \\\n\tworktree = ../w\n", false},
		// cannot be understood: refuse
		{"bad section header", "[core\n\tbare = false\n", true},
		{"section header with a space and no quote", "[core x]\n", true},
		{"unterminated quote", "[core]\n\tworktree = \"//127.0.0.1/nope\n", true},
		{"unknown escape", "[core]\n\tworktree = //127.0.0.1\\q/nope\n", true},
		{"continuation at the end of the file", "[core]\n\tworktree = //127.0.0.1/\\", true},
		// fine
		{"relative", "[core]\n\tworktree = ../w\n", false},
		{"drive", "[core]\n\tworktree = C:/w\n", false},
		{"escaped backslashes, drive", "[core]\n\tworktree = C:\\\\w\n", false},
		{"other section", "[remote \"o\"]\n\tworktree = " + net + "\n", false},
		{"core with a subsection", "[core \"x\"]\n\tworktree = " + net + "\n", false},
		{"core.sub", "[core.x]\n\tworktree = " + net + "\n", false},
		{"commented out", "[core]\n#\tworktree = " + net + "\n;\tworktree = " + net + "\n", false},
		{"in a comment after a value", "[core]\n\tbare = false # worktree = " + net + "\n", false},
		{"in a quoted value", "[core]\n\teditor = \"worktree = " + net + "\"\n", false},
		{"no value", "[core]\n\tworktree\n\tbare\n", false}, // a bare name is true, not a path
		{"empty value", "[core]\n\tworktree =\n", false},
		{"nothing", "", false},
		{"core settings", "[core]\n\trepositoryformatversion = 0\n\tfilemode = false\n\tbare = false\n\tlogallrefupdates = true\n\tsymlinks = false\n\tignorecase = true\n", false},
		{"a clone", "[remote \"origin\"]\n\turl = https://github.com/x/y.git\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n[branch \"main\"]\n\tremote = origin\n\tmerge = refs/heads/main\n", false},
		{"unterminated quote elsewhere", "[user]\n\tname = \"x\n[core]\n\tbare = false\n", false},
	}
	for _, c := range cases {
		err := scanConfig(c.text)
		if (err != nil) != c.refuse {
			t.Errorf("%s: error %v, want a refusal: %v", c.name, err, c.refuse)
		}
	}
}

func TestConfigFilesAreCheckedBeforeGit(t *testing.T) {
	net := "[core]\n\tworktree = //127.0.0.1/nope/w\n"
	files := []struct {
		name  string
		setup func(t *testing.T, repo string)
	}{
		{"config", func(t *testing.T, repo string) { writeFile(t, filepath.Join(repo, ".git", "config"), net) }},
		{"config.worktree", func(t *testing.T, repo string) { writeFile(t, filepath.Join(repo, ".git", "config.worktree"), net) }},
		{"the common folder's config", func(t *testing.T, repo string) {
			common := filepath.Join(filepath.Dir(repo), "common.git")
			writeFile(t, filepath.Join(common, "config"), net)
			writeFile(t, filepath.Join(repo, ".git", "commondir"), common+"\n")
		}},
		{"the common folder's config.worktree", func(t *testing.T, repo string) {
			common := filepath.Join(filepath.Dir(repo), "common.git")
			writeFile(t, filepath.Join(common, "config.worktree"), net)
			writeFile(t, filepath.Join(repo, ".git", "commondir"), common+"\n")
		}},
	}
	for _, f := range files {
		t.Run(f.name, func(t *testing.T) {
			repo := newRepo(t, filepath.Join(tempDir(t), "r"))
			f.setup(t, repo)
			g, file := recordingSource(t)
			_, err := g.State(context.Background(), repo)
			if err == nil || !strings.Contains(err.Error(), "network path") || !strings.Contains(err.Error(), "worktree") {
				t.Errorf("State: %v", err)
			}
			if err := g.Fetch(context.Background(), repo); err == nil || !strings.Contains(err.Error(), "network path") {
				t.Errorf("Fetch: %v", err)
			}
			if _, serr := os.Stat(file); serr == nil {
				t.Error("git was started before the config files were checked")
			}
		})
	}
}

func TestConfigFilesOfARealRepoAreFine(t *testing.T) {
	_, work := remoteAndClone(t, tempDir(t))
	if err := checkRepoFiles(work); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(filepath.Dir(work), "wt")
	gitT(t, work, "worktree", "add", "-q", "-b", "feat", wt)
	if err := checkRepoFiles(wt); err != nil {
		t.Fatal(err)
	}
}

// ---- submodules ----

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

func TestScanStopsBeforeStatusOnASubmoduleWithANetworkPath(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, repo, sub string)
	}{
		{"the .git file", func(t *testing.T, repo, sub string) {
			writeFile(t, filepath.Join(sub, ".git"), "gitdir: "+unc+"\n")
		}},
		{"its config", func(t *testing.T, repo, sub string) {
			gitDir := strings.TrimSpace(gitT(t, sub, "rev-parse", "--absolute-git-dir"))
			writeFile(t, filepath.Join(gitDir, "config"), "[core]\n\tworktree = //127.0.0.1/nope/w\n")
		}},
		{"its alternates", func(t *testing.T, repo, sub string) {
			gitDir := strings.TrimSpace(gitT(t, sub, "rev-parse", "--absolute-git-dir"))
			writeFile(t, filepath.Join(gitDir, "objects", "info", "alternates"), unc+"\n")
		}},
		{"its commondir", func(t *testing.T, repo, sub string) {
			gitDir := strings.TrimSpace(gitT(t, sub, "rev-parse", "--absolute-git-dir"))
			writeFile(t, filepath.Join(gitDir, "commondir"), unc+"\n")
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			repo, sub := repoWithSubmodule(t)
			c.setup(t, repo, sub)
			var err error
			trace := traceOf(t, func() { _, err = testSource(t).State(context.Background(), repo) })
			if err == nil || !strings.Contains(err.Error(), "network path") || !strings.Contains(err.Error(), "libs/sub") {
				t.Errorf("error %v", err)
			}
			if strings.Contains(trace, `"name":"status"`) {
				t.Error("status ran although a submodule points to a network path")
			}
			if !strings.Contains(trace, `"name":"ls-files"`) {
				t.Error("the submodules were not listed with ls-files")
			}
		})
	}
}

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

func TestTooManySubmodulesAreNotChecked(t *testing.T) {
	repo, _ := repoWithSubmodule(t)
	old := maxSubmodules
	maxSubmodules = 0
	t.Cleanup(func() { maxSubmodules = old })
	if _, err := testSource(t).State(context.Background(), repo); err == nil || !strings.Contains(err.Error(), "submodules") {
		t.Errorf("error %v", err)
	}
}

func mkJunction(t *testing.T, link, target string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("cannot make a junction: %v %s", err, out)
	}
	t.Cleanup(func() { os.Remove(link) }) // the junction itself, never what it points to
}

func TestReachesNetworkThroughLinks(t *testing.T) {
	root := tempDir(t)
	real := filepath.Join(root, "real")
	writeFile(t, filepath.Join(real, "f"), "x")
	link := filepath.Join(root, "link")
	mkJunction(t, link, real)
	if reachesNetwork(filepath.Join(link, "f")) || reachesNetwork(filepath.Join(real, "f")) || reachesNetwork(filepath.Join(root, "missing", "f")) {
		t.Error("a link to a local folder was taken for a network path")
	}
	// a link whose target is a network path: the real thing needs a privilege, so the target is faked
	old := readlink
	readlink = func(p string) (string, error) {
		if strings.EqualFold(p, link) {
			return unc, nil
		}
		return old(p)
	}
	t.Cleanup(func() { readlink = old })
	if !reachesNetwork(filepath.Join(link, "f")) || !reachesNetwork(link) {
		t.Error("a link to a network path was not noticed")
	}
	if reachesNetwork(filepath.Join(real, "f")) {
		t.Error("the plain folder was refused")
	}
}

func TestReachesNetworkEndsOnALinkLoop(t *testing.T) {
	root := tempDir(t)
	x, a := filepath.Join(root, "x"), filepath.Join(root, "a")
	os.MkdirAll(x, 0o755)
	mkJunction(t, a, x)
	os.Remove(x)
	mkJunction(t, x, a) // a -> x -> a
	done := make(chan bool, 1)
	go func() { done <- reachesNetwork(filepath.Join(a, "f")) }()
	select {
	case got := <-done:
		if !got {
			t.Error("a loop of links was taken for a safe path")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a loop of links did not end")
	}
}

func TestSubmoduleReachedThroughALinkToANetworkPathIsRefused(t *testing.T) {
	repo, sub := repoWithSubmodule(t)
	libs := filepath.Join(repo, "libs")
	moved := filepath.Join(filepath.Dir(repo), "libs-moved")
	if err := os.Rename(libs, moved); err != nil {
		t.Fatal(err)
	}
	mkJunction(t, libs, moved)
	_ = sub
	old := readlink
	readlink = func(p string) (string, error) {
		if strings.EqualFold(p, libs) {
			return unc, nil
		}
		return old(p)
	}
	t.Cleanup(func() { readlink = old })
	_, err := testSource(t).State(context.Background(), repo)
	if err == nil || !strings.Contains(err.Error(), "network path") || !strings.Contains(err.Error(), "libs/sub") {
		t.Errorf("error %v", err)
	}
}
