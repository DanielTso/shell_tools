package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// worktreeFake is repo C:\wt, a linked worktree of C:\main.
func worktreeFake() *fakeFS {
	f := newFakeFS()
	f.plainRepo(`C:\main`)
	f.file(`C:\wt\.git`, "gitdir: C:/main/.git/worktrees/wt\n")
	f.file(`C:\main\.git\worktrees\wt\HEAD`, "ref: refs/heads/feat\n")
	f.file(`C:\main\.git\worktrees\wt\commondir`, "../..\n")
	return f
}

func TestFindsAnOrdinaryRepo(t *testing.T) {
	f := newFakeFS()
	f.plainRepo(`C:\r`)
	p, err := findGitFolders(f, `C:\r`)
	if err != nil {
		t.Fatal(err)
	}
	if p.GitDir != `C:\r\.git` || p.Common != `C:\r\.git` || p.Repo != `C:\r` {
		t.Errorf("%+v", p)
	}
}

func TestFindsAWorktree(t *testing.T) {
	f := worktreeFake()
	p, err := findGitFolders(f, `C:\wt`)
	if err != nil {
		t.Fatal(err)
	}
	if p.GitDir != `C:\main\.git\worktrees\wt` || p.Common != `C:\main\.git` {
		t.Errorf("%+v", p)
	}
}

func TestGitFileMustStartWithGitdir(t *testing.T) {
	for _, content := range []string{"junk\ngitdir: x\n", "gitdir:x", "gitdir: ", "gitdir: \r\n", "", "GITDIR: x"} {
		f := newFakeFS()
		f.plainRepo(`C:\x`)
		f.file(`C:\r\.git`, content)
		_, err := findGitFolders(f, `C:\r`)
		if err == nil {
			t.Errorf("%q was accepted", content)
			continue
		}
		asNotChecked(t, err, reasonGitFolder)
	}
}

func TestGitFilePathMustBePlain(t *testing.T) {
	for _, text := range []string{`\\h\s`, `//h/s`, `\\?\C:\a`, `\??\UNC\h\s`, `\??\C:\a`, `\\.\C:`, `\a`, `C:a`, `C:a\..\b`,
		`a:b`, `a.\b`, `a \b`, `..\..\..\x`, "a\tb"} {
		f := newFakeFS()
		f.file(`C:\r\.git`, "gitdir: "+text+"\r\n")
		_, err := findGitFolders(f, `C:\r`)
		if err == nil {
			t.Errorf("%q was accepted", text)
			continue
		}
		asNotChecked(t, err, reasonPath)
		for _, touched := range f.touched {
			if touched != `c:\r\.git` {
				t.Errorf("%q: %s was touched", text, touched)
			}
		}
		if !strings.Contains(err.Error(), ".git") {
			t.Errorf("the message does not name the file: %v", err)
		}
	}
}

func TestGitEntryMayNotBeALink(t *testing.T) {
	for _, dir := range []bool{false, true} {
		f := newFakeFS()
		f.plainRepo(`C:\other`)
		f.link(`C:\r\.git`, `\??\C:\other\.git`, false, dir)
		_, err := findGitFolders(f, `C:\r`)
		if err == nil {
			t.Fatalf("a .git link (to a folder: %v) was accepted", dir)
		}
		asNotChecked(t, err, reasonLink)
		if f.touchedBelow(`C:\other`) {
			t.Error("something behind the link was touched")
		}
	}
}

func TestEmptyGitFolderIsRefused(t *testing.T) {
	f := newFakeFS()
	f.folder(`C:\r\.git`)
	f.file(`C:\r\HEAD`, "ref: refs/heads/main\n")
	f.file(`C:\r\config`, "[remote \"planted\"]\n\turl = x\n")
	f.folder(`C:\r\objects`)
	f.folder(`C:\r\refs`)
	_, err := findGitFolders(f, `C:\r`)
	if err == nil {
		t.Fatal("an empty .git folder was accepted")
	}
	asNotChecked(t, err, reasonGitFolder)
	// no .git at all: not a repo either
	g := newFakeFS()
	g.file(`C:\r\HEAD`, "x")
	if _, err := findGitFolders(g, `C:\r`); err == nil {
		t.Fatal("a folder without .git was accepted")
	}
}

func TestCommondirMustBePlain(t *testing.T) {
	for _, text := range []string{`\\h\s`, `C:x\..\evil`, `\evil`, "", "\n"} {
		f := newFakeFS()
		f.plainRepo(`C:\r`)
		f.file(`C:\r\.git\commondir`, text)
		_, err := findGitFolders(f, `C:\r`)
		if err == nil {
			t.Errorf("%q was accepted", text)
			continue
		}
		if text == "" || text == "\n" {
			asNotChecked(t, err, reasonGitFolder)
		} else {
			asNotChecked(t, err, reasonPath)
		}
		for _, touched := range f.touched {
			if strings.Contains(touched, "evil") || strings.HasPrefix(touched, `\\`) {
				t.Errorf("%q: %s was touched", text, touched)
			}
		}
	}
}

func TestLinkOnTheWayToTheGitFolderIsRefused(t *testing.T) {
	f := newFakeFS()
	f.file(`C:\r\.git`, "gitdir: sub/lnk/gd\n")
	f.link(`C:\r\sub\lnk`, `\??\C:\elsewhere`, false, true)
	f.plainRepo(`C:\elsewhere\gd\x`)
	_, err := findGitFolders(f, `C:\r`)
	if err == nil {
		t.Fatal("a link on the way was accepted")
	}
	asNotChecked(t, err, reasonLink)
	if !strings.Contains(err.Error(), `sub\lnk`) {
		t.Errorf("the message does not name the link: %v", err)
	}
}

func TestRootFilesMayNotBeLinks(t *testing.T) {
	for _, name := range []string{".gitmodules", ".gitattributes", ".gitignore"} {
		f := newFakeFS()
		f.plainRepo(`C:\r`)
		f.link(`C:\r\`+name, `\??\C:\elsewhere\f`, false, false)
		err := checkRootFiles(f, `C:\r`)
		if err == nil {
			t.Errorf("%s as a link was accepted", name)
			continue
		}
		asNotChecked(t, err, reasonLink)
	}
	f := newFakeFS()
	f.plainRepo(`C:\r`)
	f.file(`C:\r\.gitignore`, "x")
	if err := checkRootFiles(f, `C:\r`); err != nil {
		t.Error(err)
	}
}

func TestIncludeBytesAreRefused(t *testing.T) {
	for _, content := range []string{
		"[include]\n\tpath = x\n", "[INCLUDE]\n", "[includeIf \"gitdir:**\"]\n\tpath = x\n", "# a comment\n[include]\n",
		"[core] x = 1\n[include] path = y\n", "[core]\n\tx = 1\x00\n[include]\n", "[Include]",
	} {
		f := newFakeFS()
		f.plainRepo(`C:\r`)
		f.file(`C:\r\.git\config`, content)
		p, err := findGitFolders(f, `C:\r`)
		if err != nil {
			t.Fatal(err)
		}
		err = checkSettingsFiles(f, p)
		if err == nil {
			t.Errorf("%q was accepted", content)
			continue
		}
		asNotChecked(t, err, reasonInclude)
		if !strings.Contains(err.Error(), "config") {
			t.Errorf("the message does not name the file: %v", err)
		}
	}
	// the same in config.worktree
	f := newFakeFS()
	f.plainRepo(`C:\r`)
	f.file(`C:\r\.git\config.worktree`, "[include]\n\tpath = x\n")
	p, _ := findGitFolders(f, `C:\r`)
	err := checkSettingsFiles(f, p)
	if err == nil {
		t.Fatal("an include in config.worktree was accepted")
	}
	asNotChecked(t, err, reasonInclude)
	if !strings.Contains(err.Error(), "config.worktree") {
		t.Errorf("the message does not name the file: %v", err)
	}
	// text that only holds the word is fine
	for _, content := range []string{"[branch \"include-me\"]\n\tremote = origin\n", "[remote \"o\"]\n\turl = https://h/include\n", "[core]\n\tx = include\n"} {
		f := newFakeFS()
		f.plainRepo(`C:\r`)
		f.file(`C:\r\.git\config`, content)
		p, _ := findGitFolders(f, `C:\r`)
		if err := checkSettingsFiles(f, p); err != nil {
			t.Errorf("%q: %v", content, err)
		}
	}
}

func TestIncludeSpellingsGitAccepts(t *testing.T) {
	spellings := []string{
		"[include]\n\tpath = bad.cfg\n",
		"[INCLUDE]\n\tPATH = bad.cfg\n",
		"[ include]\n\tpath = bad.cfg\n",
		"[\tinclude]\n\tpath = bad.cfg\n",
		"[\ninclude]\n\tpath = bad.cfg\n",
		"[inc\\\nlude]\n\tpath = bad.cfg\n",
		"[inc\rlude]\n\tpath = bad.cfg\n",
		"[include.path]\n\tx = bad.cfg\n",
		"[includeIf \"gitdir:**\"]\n\tpath = bad.cfg\n",
		"[includeif.gitdir:**]\n\tpath = bad.cfg\n",
		"# x [core]\n[include]\n\tpath = bad.cfg\n",
		"[core] x = 1\n[include] path = bad.cfg\n",
		"\xef\xbb\xbf[include]\n\tpath = bad.cfg\n",
		"[core]\n\tx = 1\x00\n[include]\n\tpath = bad.cfg\n",
		"[core]\n\tinclude.path = bad.cfg\n",
	}
	named := 0
	for i, text := range spellings {
		repo := newRepo(t, filepath.Join(tempDir(t), "r"))
		cfg := filepath.Join(repo, ".git", "config")
		old, err := os.ReadFile(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfg, append(old, text...), 0o644); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(repo, ".git", "bad.cfg"), "this is [not a config file\n")
		out, _ := gitRun(t, repo, "rev-parse", "--git-dir")
		if !strings.Contains(out, "bad.cfg") {
			continue
		}
		named++
		data, _ := os.ReadFile(cfg)
		if !hasIncludeBytes(data) {
			t.Errorf("spelling %d: git read bad.cfg but hasIncludeBytes did not see an include in %q", i, text)
		}
	}
	if named < 3 {
		t.Errorf("git read bad.cfg for only %d of the %d spellings, so this test proves nothing", named, len(spellings))
	}
}

func TestSettingsFileTooLong(t *testing.T) {
	f := newFakeFS()
	f.plainRepo(`C:\r`)
	f.bigFile(`C:\r\.git\config`, configFileLimit+1)
	p, err := findGitFolders(f, `C:\r`)
	if err != nil {
		t.Fatal(err)
	}
	err = checkSettingsFiles(f, p)
	if err == nil {
		t.Fatal("a config over the limit was accepted")
	}
	asNotChecked(t, err, reasonGitFolder)
	// exactly the limit is fine
	g := newFakeFS()
	g.plainRepo(`C:\r`)
	g.bigFile(`C:\r\.git\config`, configFileLimit)
	p, _ = findGitFolders(g, `C:\r`)
	if err := checkSettingsFiles(g, p); err != nil {
		t.Errorf("a config of exactly the limit: %v", err)
	}
}

func TestMissingConfigIsRefused(t *testing.T) {
	f := newFakeFS()
	f.plainRepo(`C:\r`)
	f.remove(`C:\r\.git\config`)
	p, err := findGitFolders(f, `C:\r`)
	if err != nil {
		t.Fatal(err)
	}
	err = checkSettingsFiles(f, p)
	if err == nil {
		t.Fatal("a repo without config was accepted")
	}
	asNotChecked(t, err, reasonGitFolder)
}

func TestFingerprintsAreKept(t *testing.T) {
	f := worktreeFake()
	p, err := findGitFolders(f, `C:\wt`)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkSettingsFiles(f, p); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`C:\wt\.git`, `C:\main\.git\worktrees\wt\commondir`, `C:\main\.git\config`} {
		if v := p.files[want]; len(v) != 64 {
			t.Errorf("%s: fingerprint %q", want, v)
		}
	}
	if v := p.files[`C:\main\.git\worktrees\wt\config.worktree`]; v != "absent" {
		t.Errorf("config.worktree: %q", v)
	}
	// an ordinary repo: the commondir that is not there is kept as absent, and there is no .git file
	g := newFakeFS()
	g.plainRepo(`C:\r`)
	q, _ := findGitFolders(g, `C:\r`)
	checkSettingsFiles(g, q)
	if q.files[`C:\r\.git\commondir`] != "absent" || q.files[`C:\r\.git\config.worktree`] != "absent" {
		t.Errorf("%v", q.files)
	}
	if _, ok := q.files[`C:\r\.git`]; ok {
		t.Error(".git is a folder here and has no fingerprint")
	}
}

func TestRefuseForTexts(t *testing.T) {
	err := refuseFor(linkOnWayError{Path: `C:\r\x`}, `C:\r\x\y`)
	asNotChecked(t, err, reasonLink)
	if !strings.Contains(err.Error(), `C:\r\x`) || !strings.Contains(err.Error(), "does not follow links") {
		t.Error(err)
	}
	err = refuseFor(os.ErrPermission, `C:\r\x`)
	asNotChecked(t, err, reasonGitFolder)
	if !strings.Contains(err.Error(), "could not be checked") {
		t.Error(err)
	}
	if got := showPath(`C:\r`, `C:\r\.git\config`); got != `.git\config` {
		t.Errorf("showPath: %q", got)
	}
	if got := showPath(`C:\r`, `C:\rr\x`); got != `C:\rr\x` {
		t.Errorf("showPath: %q", got)
	}
	if got := showPath(`C:\r`, `c:\R\x`); got != `x` {
		t.Errorf("showPath: %q", got)
	}
}

// ---- B3: walking the git folders, and alternates ----

func TestLinkInsideGitFolderIsRefused(t *testing.T) {
	for _, name := range []string{`config`, `HEAD`, `index`, `FETCH_HEAD`, `objects\info`, `refs\heads\x`, `objects\ab\cdef`, `packed-refs`} {
		f := newFakeFS()
		f.plainRepo(`C:\r`)
		f.link(`C:\r\.git\`+name, `\??\C:\elsewhere\x`, false, strings.Contains(name, "info"))
		_, err := checkGitData(context.Background(), f, `C:\r`)
		if err == nil {
			t.Errorf("%s as a link was accepted", name)
			continue
		}
		asNotChecked(t, err, reasonLink)
		if !strings.Contains(err.Error(), name) {
			t.Errorf("%s: the message does not name the entry: %v", name, err)
		}
		if f.touchedBelow(`C:\elsewhere`) {
			t.Errorf("%s: something behind the link was touched", name)
		}
	}
}

func TestWorktreeGitFolderIsWalkedOnce(t *testing.T) {
	f := worktreeFake()
	f.folder(`C:\main\.git\worktrees\wt\logs`)
	if _, err := checkGitData(context.Background(), f, `C:\wt`); err != nil {
		t.Fatal(err)
	}
	if n := f.walks[`c:\main\.git`]; n != 1 {
		t.Errorf("the common folder was walked %d times", n)
	}
	if n := f.walks[`c:\main\.git\worktrees\wt`]; n != 0 {
		t.Errorf("the worktree's folder, inside the common folder, was walked %d times on its own", n)
	}
	// a git folder outside the common folder is walked too
	g := newFakeFS()
	g.plainRepo(`C:\main`)
	g.file(`C:\wt\.git`, "gitdir: C:/elsewhere/gd\n")
	g.file(`C:\elsewhere\gd\HEAD`, "x")
	g.file(`C:\elsewhere\gd\commondir`, "C:/main/.git")
	if _, err := checkGitData(context.Background(), g, `C:\wt`); err != nil {
		t.Fatal(err)
	}
	if g.walks[`c:\elsewhere\gd`] != 1 || g.walks[`c:\main\.git`] != 1 {
		t.Errorf("walks %v", g.walks)
	}
}

func TestTooManyEntriesIsRefused(t *testing.T) {
	old := maxGitEntries
	maxGitEntries = 10
	t.Cleanup(func() { maxGitEntries = old })
	build := func(extra int) *fakeFS {
		f := newFakeFS()
		f.plainRepo(`C:\r`) // 4 entries
		for i := 0; i < extra; i++ {
			f.file(fmt.Sprintf(`C:\r\.git\f%02d`, i), "x")
		}
		return f
	}
	if _, err := checkGitData(context.Background(), build(6), `C:\r`); err != nil {
		t.Errorf("exactly the limit: %v", err)
	}
	_, err := checkGitData(context.Background(), build(7), `C:\r`)
	if err == nil {
		t.Fatal("11 entries were accepted")
	}
	asNotChecked(t, err, reasonTooBig)
	if !strings.Contains(err.Error(), "more than 10 entries") {
		t.Error(err)
	}
	if got := withCommas(500000); got != "500,000" {
		t.Errorf("withCommas: %q", got)
	}
}

func TestWalkStopsWhenTheContextEnds(t *testing.T) {
	f := newFakeFS()
	f.plainRepo(`C:\r`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := checkGitData(ctx, f, `C:\r`)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error %v", err)
	}
	var nc notCheckedError
	if errors.As(err, &nc) {
		t.Errorf("a cancelled read became a refusal: %v", err)
	}
}

func TestLegacyRemoteFilesAreReported(t *testing.T) {
	f := newFakeFS()
	f.plainRepo(`C:\r`)
	f.file(`C:\r\.git\remotes\origin`, "URL: x")
	f.file(`C:\r\.git\branches\x\y`, "x")
	f.folder(`C:\r\.git\remotes\sub`)
	p, err := checkGitData(context.Background(), f, `C:\r`)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(p.Legacy, "|")
	for _, want := range []string{"remotes/origin (an old way to name a remote)", "branches/x/y (an old way to name a remote)"} {
		if !strings.Contains(got, want) {
			t.Errorf("Legacy %q lacks %q", got, want)
		}
	}
	if len(p.Legacy) != 2 {
		t.Errorf("Legacy %q", got)
	}
	// in a worktree, the folder of the worktree has its own remotes folder
	g := worktreeFake()
	g.file(`C:\main\.git\worktrees\wt\remotes\o`, "x")
	g.file(`C:\main\.git\remotes\c`, "x")
	q, err := checkGitData(context.Background(), g, `C:\wt`)
	if err != nil {
		t.Fatal(err)
	}
	if len(q.Legacy) != 2 {
		t.Errorf("worktree Legacy %q", q.Legacy)
	}
}

func TestAlternatesQuotedLineIsRefused(t *testing.T) {
	for _, line := range []string{`"\\\\h\\s"x`, `"C:/alt/objects"`} {
		f := newFakeFS()
		f.plainRepo(`C:\r`)
		f.folder(`C:\alt\objects`)
		f.file(`C:\r\.git\objects\info\alternates`, line+"\n")
		_, err := checkGitData(context.Background(), f, `C:\r`)
		if err == nil {
			t.Errorf("%s was accepted", line)
			continue
		}
		asNotChecked(t, err, reasonPath)
		if f.touchedBelow(`C:\alt`) || f.touchedBelow(`\\h\s`) || f.touchedBelow(`C:\h`) {
			t.Errorf("%s: something named by the line was touched: %v", line, f.touched)
		}
	}
}

func TestAlternatesLinesAreNotTrimmed(t *testing.T) {
	f := newFakeFS()
	f.plainRepo(`C:\r`)
	f.file(`C:\r\.git\objects\info\alternates`, "C:/alt/objects\r\n")
	_, err := checkGitData(context.Background(), f, `C:\r`)
	if err == nil {
		t.Fatal("a line ending in a carriage return was accepted")
	}
	asNotChecked(t, err, reasonPath)
	// a leading space is part of the name
	g := newFakeFS()
	g.plainRepo(`C:\r`)
	g.file(`C:\r\.git\objects\info\alternates`, " alt\\objects\n# comment\n\n")
	if _, err := checkGitData(context.Background(), g, `C:\r`); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, touched := range g.touched {
		found = found || touched == `c:\r\.git\objects\ alt\objects`
	}
	if !found {
		t.Errorf("the name with its leading space was not looked at: %v", g.touched)
	}
}

func alternatesChain(f *fakeFS, names ...string) {
	for i, n := range names {
		f.folder(`C:\` + n + `\objects`)
		if i+1 < len(names) {
			f.file(`C:\`+n+`\objects\info\alternates`, "C:/"+names[i+1]+"/objects\n")
		}
	}
}

func TestAlternatesChainIsWalked(t *testing.T) {
	f := newFakeFS()
	f.plainRepo(`C:\r`)
	alternatesChain(f, "a", "b", "c")
	f.file(`C:\r\.git\objects\info\alternates`, "C:/a/objects\n")
	if _, err := checkGitData(context.Background(), f, `C:\r`); err != nil {
		t.Fatal(err)
	}
	if f.walks[`c:\c\objects`] != 1 {
		t.Errorf("the third folder was not walked: %v", f.walks)
	}
	f.link(`C:\c\objects\info`, `\??\C:\elsewhere`, false, true)
	_, err := checkGitData(context.Background(), f, `C:\r`)
	if err == nil {
		t.Fatal("a link in the third folder was accepted")
	}
	asNotChecked(t, err, reasonLink)
	// a chain that is too long is read down to the sixth level, and no further
	g := newFakeFS()
	g.plainRepo(`C:\r`)
	alternatesChain(g, "a", "b", "c", "d", "e", "f", "g", "h", "i")
	g.file(`C:\r\.git\objects\info\alternates`, "C:/a/objects\n")
	g.link(`C:\i\objects\info`, `\??\C:\elsewhere`, false, true) // beyond the last level read
	if _, err := checkGitData(context.Background(), g, `C:\r`); err != nil {
		t.Errorf("a link beyond the sixth level: %v", err)
	}
	g.link(`C:\g\objects\info`, `\??\C:\elsewhere`, false, true) // the seventh folder
	if _, err := checkGitData(context.Background(), g, `C:\r`); err == nil {
		t.Errorf("a link inside the seventh folder was not seen")
	}
}

func TestAlternatesLoopEnds(t *testing.T) {
	f := newFakeFS()
	f.plainRepo(`C:\r`)
	f.folder(`C:\a\objects`)
	f.folder(`C:\b\objects`)
	f.file(`C:\a\objects\info\alternates`, "C:/b/objects\n../../r/.git/objects\n")
	f.file(`C:\b\objects\info\alternates`, "C:/a/objects\n")
	f.file(`C:\r\.git\objects\info\alternates`, "C:/a/objects\n")
	if _, err := checkGitData(context.Background(), f, `C:\r`); err != nil {
		t.Fatal(err)
	}
}

func TestAlternatesNetworkEntryIsRefused(t *testing.T) {
	for _, line := range []string{`//h/s/objects`, `\\h\s\objects`, `\??\UNC\h\s`, `C:x`, `\x`} {
		f := newFakeFS()
		f.plainRepo(`C:\r`)
		f.file(`C:\r\.git\objects\info\alternates`, "../ok\n"+line+"\n")
		_, err := checkGitData(context.Background(), f, `C:\r`)
		if err == nil {
			t.Errorf("%s was accepted", line)
			continue
		}
		asNotChecked(t, err, reasonPath)
		for _, touched := range f.touched {
			if strings.HasPrefix(touched, `\`) || strings.Contains(touched, "unc") {
				t.Errorf("%s: %s was touched", line, touched)
			}
		}
	}
}

func TestAlternatesFolderThatIsMissingIsSkipped(t *testing.T) {
	f := newFakeFS()
	f.plainRepo(`C:\r`)
	f.file(`C:\r\.git\objects\info\alternates`, "C:/nothing/objects\n")
	if _, err := checkGitData(context.Background(), f, `C:\r`); err != nil {
		t.Fatal(err)
	}
}

func TestCheckBeforeGitLooksAtRootFiles(t *testing.T) {
	f := newFakeFS()
	f.plainRepo(`C:\r`)
	f.link(`C:\r\.gitattributes`, `\??\C:\x`, false, false)
	_, err := checkBeforeGit(context.Background(), f, `C:\r`)
	if err == nil {
		t.Fatal("a .gitattributes link was accepted")
	}
	asNotChecked(t, err, reasonLink)
}

func TestChangedNoticesEachFile(t *testing.T) {
	setup := func() (*fakeFS, *gitPlace) {
		f := newFakeFS()
		f.plainRepo(`C:\r`)
		f.put(`C:\r\.git\index`, &fakeNode{kind: kindFile, content: "index", mod: time.Unix(1000, 0)})
		f.file(`C:\r\.git\objects\info\alternates`, "C:/a/objects\n")
		f.file(`C:\a\objects\info\alternates`, "# nothing\n")
		p, err := checkBeforeGit(context.Background(), f, `C:\r`)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.stampIndex(f); err != nil {
			t.Fatal(err)
		}
		return f, p
	}
	f, p := setup()
	if got, err := p.changed(f); got || err != nil {
		t.Fatalf("nothing changed, got %v %v", got, err)
	}
	for name, change := range map[string]func(f *fakeFS){
		"config":           func(f *fakeFS) { f.file(`C:\r\.git\config`, "[core]\n\tbare = true\n") },
		"commondir":        func(f *fakeFS) { f.file(`C:\r\.git\commondir`, ".") },
		"alternates":       func(f *fakeFS) { f.file(`C:\r\.git\objects\info\alternates`, "C:/a/objects\nC:/b/objects\n") },
		"nested alternate": func(f *fakeFS) { f.file(`C:\a\objects\info\alternates`, "# changed\n") },
		"config.worktree":  func(f *fakeFS) { f.file(`C:\r\.git\config.worktree`, "[core]\n") },
		"index size": func(f *fakeFS) {
			f.put(`C:\r\.git\index`, &fakeNode{kind: kindFile, content: "index!", mod: time.Unix(1000, 0)})
		},
		"index date": func(f *fakeFS) {
			f.put(`C:\r\.git\index`, &fakeNode{kind: kindFile, content: "index", mod: time.Unix(2000, 0)})
		},
		"index removed":   func(f *fakeFS) { f.remove(`C:\r\.git\index`) },
		"git folder file": func(f *fakeFS) { f.file(`C:\r\.git\objects\info\alternates`, "") },
	} {
		f, p := setup()
		change(f)
		got, err := p.changed(f)
		if err != nil || !got {
			t.Errorf("%s: changed gave %v, %v", name, got, err)
		}
	}
	// without a stamp the index is not compared
	g := newFakeFS()
	g.plainRepo(`C:\r`)
	q, _ := checkBeforeGit(context.Background(), g, `C:\r`)
	g.file(`C:\r\.git\index`, "new")
	if got, _ := q.changed(g); got {
		t.Error("the index was compared without a stamp")
	}
	// a file that turned into a link is an error with reason link, not a quiet "unchanged"
	h, r := setup()
	h.link(`C:\r\.git\config`, `\??\C:\x`, false, false)
	if _, err := r.changed(h); err == nil {
		t.Error("a config that became a link was not noticed")
	} else {
		asNotChecked(t, err, reasonLink)
	}
}
