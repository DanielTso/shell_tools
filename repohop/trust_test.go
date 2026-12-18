package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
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

// ---- B7: the index and submodules ----

func TestParseIndex(t *testing.T) {
	out := "100644 aaaa 0\tREADME.md\x00100644 bbbb 0\tmy file\twith tab.txt\x00160000 cccc 0\tlibs/sub\x00"
	got, err := parseIndex([]byte(out))
	if err != nil {
		t.Fatal(err)
	}
	want := []indexEntry{{"100644", "README.md"}, {"100644", "my file\twith tab.txt"}, {"160000", "libs/sub"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
	if got, err := parseIndex(nil); err != nil || len(got) != 0 {
		t.Errorf("empty: %v %v", got, err)
	}
	for _, bad := range []string{"100644 aaaa 0 no tab\x00", "10064 aaaa 0\tx\x00", "abcdef aaaa 0\tx\x00", "100644 aaaa 0\tok\x00junk"} {
		if _, err := parseIndex([]byte(bad)); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestCheckIndexNames(t *testing.T) {
	for _, name := range []string{`//h/s/x`, `/x`, `C:/x`, `a/../x`, `../x`, `a\b`, `a//b`, `a./b`, `a:b`, ``, "a\nb"} {
		err := checkIndexNames([]indexEntry{{"100644", "fine.txt"}, {"100644", name}})
		if err == nil {
			t.Errorf("%q was accepted", name)
			continue
		}
		asNotChecked(t, err, reasonIndexName)
	}
	if err := checkIndexNames([]indexEntry{{"100644", "dir/"}}); err == nil {
		t.Error(`"dir/" with mode 100644 was accepted`)
	}
	ok := []indexEntry{{"100644", "a/b.txt"}, {"100644", "my file.txt"}, {"100644", "caf\u00e9.txt"}, {"100644", "caf\xe9.txt"}, {"040000", "dir/"}, {"160000", "libs/sub"}}
	if err := checkIndexNames(ok); err != nil {
		t.Error(err)
	}
}

func submoduleFake(gitfile string) *fakeFS {
	f := newFakeFS()
	f.plainRepo(`C:\r`)
	f.file(`C:\r\libs\sub\.git`, gitfile)
	f.file(`C:\r\.git\modules\libs\sub\HEAD`, "ref: refs/heads/main\n")
	f.file(`C:\r\.git\modules\libs\sub\config`, "[core]\n")
	f.folder(`C:\r\.git\modules\libs\sub\objects`)
	f.folder(`C:\r\.git\modules\libs\sub\refs`)
	return f
}

func TestSubmoduleFolderIsChecked(t *testing.T) {
	es := []indexEntry{{"100644", "README.md"}, {"160000", "libs/sub"}}
	f := submoduleFake("gitdir: //h/s/x\n")
	p, err := checkBeforeGit(context.Background(), f, `C:\r`)
	if err != nil {
		t.Fatal(err)
	}
	err = checkSubmoduleFolders(context.Background(), f, p, es)
	if err == nil {
		t.Fatal("a submodule with a network path was accepted")
	}
	asNotChecked(t, err, reasonPath)
	if !strings.HasPrefix(err.Error(), "submodule libs/sub: ") {
		t.Errorf("the message does not say which submodule: %v", err)
	}
	if f.touchedBelow(`\\h\s`) {
		t.Error("something at the network path was touched")
	}
	// a plain gitdir passes, and its files are kept for the check afterwards
	g := submoduleFake("gitdir: ../../.git/modules/libs/sub\n")
	p, _ = checkBeforeGit(context.Background(), g, `C:\r`)
	if err := checkSubmoduleFolders(context.Background(), g, p, es); err != nil {
		t.Fatal(err)
	}
	if _, ok := p.files[`C:\r\libs\sub\.git`]; !ok {
		t.Errorf("the submodule's files were not kept: %v", p.files)
	}
	if _, ok := p.files[`C:\r\.git\modules\libs\sub\config`]; !ok {
		t.Errorf("the submodule's config was not kept: %v", p.files)
	}
	// one that is not checked out has no .git and is skipped
	h := newFakeFS()
	h.plainRepo(`C:\r`)
	h.folder(`C:\r\libs\sub`)
	p, _ = checkBeforeGit(context.Background(), h, `C:\r`)
	if err := checkSubmoduleFolders(context.Background(), h, p, es); err != nil {
		t.Errorf("not checked out: %v", err)
	}
	// a link in the submodule's git folder is refused, with the name in front
	k := submoduleFake("gitdir: ../../.git/modules/libs/sub\n")
	p, _ = checkBeforeGit(context.Background(), k, `C:\r`)
	k.link(`C:\r\.git\modules\libs\sub\objects`, `\??\C:\x`, false, true)
	err = checkSubmoduleFolders(context.Background(), k, p, es)
	if err == nil || !strings.HasPrefix(err.Error(), "submodule libs/sub: ") {
		t.Errorf("a link in a submodule's git folder: %v", err)
	} else {
		asNotChecked(t, err, reasonLink)
	}
}

func TestTooManySubmodulesAreRefused(t *testing.T) {
	old := maxSubmodules
	maxSubmodules = 2
	t.Cleanup(func() { maxSubmodules = old })
	f := newFakeFS()
	f.plainRepo(`C:\r`)
	p, _ := checkBeforeGit(context.Background(), f, `C:\r`)
	es := []indexEntry{{"160000", "a"}, {"160000", "b"}}
	if err := checkSubmoduleFolders(context.Background(), f, p, es); err != nil {
		t.Errorf("exactly the limit: %v", err)
	}
	err := checkSubmoduleFolders(context.Background(), f, p, append(es, indexEntry{"160000", "c"}))
	if err == nil {
		t.Fatal("three submodules were accepted")
	}
	asNotChecked(t, err, reasonTooBig)
	if !strings.Contains(err.Error(), "more than 2 submodules") {
		t.Error(err)
	}
}

// ---- B8: the work folder and new files ----

func TestWorkFolderWithNothingSpecial(t *testing.T) {
	f := newFakeFS()
	f.plainRepo(`C:\r`)
	f.file(`C:\r\a.txt`, "x")
	f.file(`C:\r\src\b.txt`, "x")
	p, _ := checkBeforeGit(context.Background(), f, `C:\r`)
	note, err := checkWorkFolder(context.Background(), f, p)
	if err != nil || note != "" {
		t.Errorf("note %q err %v", note, err)
	}
}

func TestWorkWalkDoesNotEnterGitFolders(t *testing.T) {
	f := newFakeFS()
	f.plainRepo(`C:\r`)
	f.file(`C:\r\sub\.git\HEAD`, "x")
	f.file(`C:\r\sub\.GIT\config`, "x")
	f.file(`C:\r\sub\file.txt`, "x")
	p, _ := checkBeforeGit(context.Background(), f, `C:\r`)
	f.visited = nil // what the checks of the git folders walked is not the work folder walk
	if _, err := checkWorkFolder(context.Background(), f, p); err != nil {
		t.Fatal(err)
	}
	if f.visitedBelow(`C:\r\.git`) || f.visitedBelow(`C:\r\sub\.git`) {
		t.Errorf("a .git folder was entered: %v", f.visited)
	}
	found := false
	for _, v := range f.visited {
		found = found || v == `c:\r\sub\file.txt`
	}
	if !found {
		t.Error("the rest of the work folder was not walked")
	}
}

func TestNestedGitFileIsChecked(t *testing.T) {
	for _, c := range []struct {
		name, content string
		bad           reason
	}{
		{"a network path", "gitdir: \\\\h\\s\n", reasonPath},
		{"slashes", "gitdir: //h/s\n", reasonPath},
		{"a local path to a plain folder", "gitdir: ../other/.git\n", ""},
		{"not a git file", "hello", ""},
		{"empty", "", ""},
	} {
		f := newFakeFS()
		f.plainRepo(`C:\r`)
		f.file(`C:\r\new\.git`, c.content)
		f.plainRepo(`C:\r\other`)
		err := checkNestedGit(f, `C:\r`, `C:\r\new`)
		if c.bad == "" {
			if err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s was accepted", c.name)
			continue
		}
		asNotChecked(t, err, c.bad)
		if f.touchedBelow(`\\h\s`) {
			t.Errorf("%s: the network path was touched", c.name)
		}
	}
	f := newFakeFS()
	f.plainRepo(`C:\r`)
	f.bigFile(`C:\r\new\.git`, smallFileLimit+1)
	err := checkNestedGit(f, `C:\r`, `C:\r\new`)
	if err == nil {
		t.Fatal("a nested .git over 64 KB was accepted")
	}
	asNotChecked(t, err, reasonGitFolder)
}

func TestNestedGitFolderLinksAreRefused(t *testing.T) {
	// a nested .git folder whose objects is a link
	f := newFakeFS()
	f.plainRepo(`C:\r\new`)
	f.link(`C:\r\new\.git\objects`, `\??\C:\x`, false, true)
	err := checkNestedGit(f, `C:\r`, `C:\r\new`)
	if err == nil {
		t.Fatal("objects as a link was accepted")
	}
	asNotChecked(t, err, reasonLink)
	// a commondir that names a network path
	g := newFakeFS()
	g.plainRepo(`C:\r\new`)
	g.file(`C:\r\new\.git\commondir`, "//h/s")
	err = checkNestedGit(g, `C:\r`, `C:\r\new`)
	if err == nil {
		t.Fatal("a commondir with a network path was accepted")
	}
	asNotChecked(t, err, reasonPath)
	if g.touchedBelow(`\\h\s`) {
		t.Error("the network path was touched")
	}
	// a nested .git that is itself a link
	h := newFakeFS()
	h.plainRepo(`C:\r`)
	h.link(`C:\r\new\.git`, `\??\C:\x`, false, true)
	err = checkNestedGit(h, `C:\r`, `C:\r\new`)
	if err == nil {
		t.Fatal("a nested .git link was accepted")
	}
	asNotChecked(t, err, reasonLink)
	// a nested .git file whose folder holds a link as HEAD, and one whose commondir folder does
	k := newFakeFS()
	k.file(`C:\r\new\.git`, "gitdir: gd\n")
	k.plainRepo(`C:\r\new\x`)
	k.link(`C:\r\new\gd`, `\??\C:\x`, false, true)
	if err := checkNestedGit(k, `C:\r`, `C:\r\new`); err == nil {
		t.Error("a gitdir behind a link was accepted")
	} else {
		asNotChecked(t, err, reasonLink)
	}
	m := newFakeFS()
	m.plainRepo(`C:\r\new`)
	m.plainRepo(`C:\common`)
	m.file(`C:\r\new\.git\commondir`, "C:/common/.git\n")
	m.link(`C:\common\.git\refs`, `\??\C:\x`, false, true)
	if err := checkNestedGit(m, `C:\r`, `C:\r\new`); err == nil {
		t.Error("a link in the common folder was accepted")
	} else {
		asNotChecked(t, err, reasonLink)
	}
}

func TestNestedGitThatIsOnlyIncompleteIsFine(t *testing.T) {
	f := newFakeFS()
	f.folder(`C:\r\new\.git`)
	if err := checkNestedGit(f, `C:\r`, `C:\r\new`); err != nil {
		t.Error(err)
	}
	g := newFakeFS()
	g.file(`C:\r\new\.git`, "gitdir: nowhere\n")
	if err := checkNestedGit(g, `C:\r`, `C:\r\new`); err != nil {
		t.Error(err)
	}
	if err := checkNestedGit(newFakeFS(), `C:\r`, `C:\r\nothing`); err != nil {
		t.Error(err)
	}
}

func TestLinkTargetForms(t *testing.T) {
	cases := []struct {
		name string
		link string
		e    entryInfo
		out  bool
		bad  bool
	}{
		{"inside", `C:\r\node_modules\p`, entryInfo{Kind: kindLink, Dir: true, Target: `\??\C:\r\node_modules\.pnpm\x`}, false, false},
		{"the repo itself", `C:\r\p`, entryInfo{Kind: kindLink, Dir: true, Target: `\??\C:\r`}, false, false},
		{"elsewhere", `C:\r\p`, entryInfo{Kind: kindLink, Dir: true, Target: `\??\C:\elsewhere`}, true, false},
		{"a sibling with the same start", `C:\r\p`, entryInfo{Kind: kindLink, Dir: true, Target: `\??\C:\rr\x`}, true, false},
		{"another case", `C:\r\p`, entryInfo{Kind: kindLink, Dir: true, Target: `\??\c:\R\x`}, false, false},
		{"unc", `C:\r\p`, entryInfo{Kind: kindLink, Dir: true, Target: `\??\UNC\h\s`}, false, true},
		{"mup", `C:\r\p`, entryInfo{Kind: kindLink, Dir: true, Target: `\Device\Mup\h\s`}, false, true},
		{"volume", `C:\r\p`, entryInfo{Kind: kindLink, Dir: true, Target: `\??\Volume{1}\x`}, false, true},
		{"global", `C:\r\p`, entryInfo{Kind: kindLink, Dir: true, Target: `\GLOBAL??\C:\x`}, false, true},
		{"not read", `C:\r\p`, entryInfo{Kind: kindLink, Dir: true, Target: ``}, false, true},
		{"relative, out", `C:\r\a\l`, entryInfo{Kind: kindLink, Dir: true, Relative: true, Target: `..\..\x`}, true, false},
		{"relative, in", `C:\r\a\l`, entryInfo{Kind: kindLink, Dir: true, Relative: true, Target: `..\b`}, false, false},
		{"relative, not plain", `C:\r\a\l`, entryInfo{Kind: kindLink, Dir: true, Relative: true, Target: `\\h\s`}, false, true},
		{"relative, above the drive", `C:\r\a\l`, entryInfo{Kind: kindLink, Dir: true, Relative: true, Target: `..\..\..\..\x`}, false, true},
		{"a file link", `C:\r\f`, entryInfo{Kind: kindLink, Dir: false, Target: `\??\C:\elsewhere\f`}, false, false},
		{"a file link to a network path", `C:\r\f`, entryInfo{Kind: kindLink, Dir: false, Target: `\??\UNC\h\s`}, false, true},
		{"a drive target that is not plain", `C:\r\p`, entryInfo{Kind: kindLink, Dir: true, Target: `\??\C:x`}, false, true},
	}
	for _, c := range cases {
		out, err := linkLeadsOut(`C:\r`, c.link, c.e)
		if c.bad {
			if err == nil {
				t.Errorf("%s: no refusal", c.name)
				continue
			}
			asNotChecked(t, err, reasonLink)
			continue
		}
		if err != nil || out != c.out {
			t.Errorf("%s: out %v err %v, want out %v", c.name, out, err, c.out)
		}
	}
}

func TestWayOutGivesANote(t *testing.T) {
	f := newFakeFS()
	f.plainRepo(`C:\r`)
	f.link(`C:\r\node_modules\pkg`, `\??\C:\elsewhere\pkg`, false, true)
	f.link(`C:\r\inside`, `\??\C:\r\src`, false, true)
	f.folder(`C:\r\src`)
	p, _ := checkBeforeGit(context.Background(), f, `C:\r`)
	note, err := checkWorkFolder(context.Background(), f, p)
	if err != nil {
		t.Fatal(err)
	}
	if note != `node_modules\pkg is a link that leads out of this repo` {
		t.Errorf("note %q", note)
	}
	// a link inside the repo is no way out
	g := newFakeFS()
	g.plainRepo(`C:\r`)
	g.link(`C:\r\inside`, `\??\C:\r\src`, false, true)
	g.folder(`C:\r\src`)
	p, _ = checkBeforeGit(context.Background(), g, `C:\r`)
	if note, err := checkWorkFolder(context.Background(), g, p); err != nil || note != "" {
		t.Errorf("note %q err %v", note, err)
	}
	// a link that cannot be understood refuses the repo, even after a way out was found
	h := newFakeFS()
	h.plainRepo(`C:\r`)
	h.link(`C:\r\a`, `\??\C:\elsewhere`, false, true)
	h.link(`C:\r\b`, `\??\UNC\h\s`, false, true)
	p, _ = checkBeforeGit(context.Background(), h, `C:\r`)
	if _, err := checkWorkFolder(context.Background(), h, p); err == nil {
		t.Error("a link to a network path was accepted")
	} else {
		asNotChecked(t, err, reasonLink)
	}
	if h.touchedBelow(`\\h`) {
		t.Error("the network path was touched")
	}
}

func TestWalkLimitTurnsNewFilesOff(t *testing.T) {
	old := maxWorkEntries
	maxWorkEntries = 5
	t.Cleanup(func() { maxWorkEntries = old })
	f := newFakeFS()
	f.plainRepo(`C:\r`) // the .git folder is not entered and not counted
	for i := 0; i < 6; i++ {
		f.file(fmt.Sprintf(`C:\r\f%d`, i), "x")
	}
	p, _ := checkBeforeGit(context.Background(), f, `C:\r`)
	if note, err := checkWorkFolder(context.Background(), f, p); err != nil || note == "" {
		// f0..f5 are six entries, and .git is not counted: the limit is 5
		t.Errorf("six entries: note %q err %v", note, err)
	} else if !strings.Contains(note, "more than 5 files and folders") {
		t.Errorf("note %q", note)
	}
	f.remove(`C:\r\f5`)
	if note, err := checkWorkFolder(context.Background(), f, p); err != nil || note != "" {
		t.Errorf("five entries: note %q err %v", note, err)
	}
}

func TestWorkFolderContextEndsTheWalk(t *testing.T) {
	f := newFakeFS()
	f.plainRepo(`C:\r`)
	p, _ := checkBeforeGit(context.Background(), f, `C:\r`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := checkWorkFolder(ctx, f, p); !errors.Is(err, context.Canceled) {
		t.Errorf("error %v", err)
	}
}

// ---- a link that leads into a .git folder ----

func TestLinkIntoAGitFolderIsAWayOut(t *testing.T) {
	build := func() *fakeFS {
		f := newFakeFS()
		f.plainRepo(`C:\r`)
		f.file(`C:\r\.git\pl\.git`, "gitdir: C:/other/.git\n")
		f.file(`C:\r\sub\.git\HEAD`, "x")
		f.file(`C:\r\sub\.git\pl\.git`, "gitdir: C:/other/.git\n")
		f.file(`C:\r\src\a.txt`, "x")
		return f
	}
	for name, c := range map[string]struct {
		target string
		out    bool
		trueOf map[string]string
	}{
		"into the repo's .git folder":      {`\??\C:\r\.git\pl`, true, nil},
		"the .git folder itself":           {`\??\C:\r\.git`, true, nil},
		"into a nested .git folder":        {`\??\C:\r\sub\.git\pl`, true, nil},
		"the nested .git folder":           {`\??\C:\r\sub\.git`, true, nil},
		"another case":                     {`\??\c:\R\.GIT\pl`, true, nil},
		"a short name":                     {`\??\C:\r\GIT~1\pl`, true, map[string]string{`c:\r\git~1\pl`: `C:\r\.git\pl`}},
		"a short name of a plain folder":   {`\??\C:\r\SRC~1`, false, map[string]string{`c:\r\src~1`: `C:\r\src`}},
		"a folder that was walked":         {`\??\C:\r\src`, false, nil},
		"the same in another case":         {`\??\C:\R\SRC`, false, nil},
		"the repo itself":                  {`\??\C:\r`, false, nil},
		"a folder that is not there":       {`\??\C:\r\nothing`, true, nil},
		"a place that cannot be looked at": {`\??\C:\r\src\a.txt\x`, true, nil},
	} {
		f := build()
		for k, v := range c.trueOf {
			f.trueOf[k] = v
		}
		f.link(`C:\r\j1`, c.target, false, true)
		p, err := checkBeforeGit(context.Background(), f, `C:\r`)
		if err != nil {
			t.Fatal(err)
		}
		note, err := checkWorkFolder(context.Background(), f, p)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if (note != "") != c.out {
			t.Errorf("%s: note %q, want a way out: %v", name, note, c.out)
		}
		if c.out && note != "j1 is a link that leads out of this repo" {
			t.Errorf("%s: note %q", name, note)
		}
	}
	// a relative link says the same
	f := build()
	f.link(`C:\r\src\j`, `..\.git\pl`, true, true)
	p, _ := checkBeforeGit(context.Background(), f, `C:\r`)
	if note, err := checkWorkFolder(context.Background(), f, p); err != nil || note == "" {
		t.Errorf("a relative link into .git: note %q err %v", note, err)
	}
}

// ---- a walk that did not finish ----

// brokenWalkFS fails every Walk of the work folder, as a folder that cannot be listed does.
type brokenWalkFS struct {
	repoFS
	look func(path string) error
}

func (b brokenWalkFS) Walk(ctx context.Context, dir string, visit func(string, dirEntry) bool) error {
	return errors.New("access is denied")
}

func (b brokenWalkFS) Look(path string) (entryInfo, error) {
	if b.look != nil {
		if err := b.look(path); err != nil {
			return entryInfo{}, err
		}
	}
	return b.repoFS.Look(path)
}

// plantedRepo is a repo with a tracked file zzz/a that is now a folder holding a .git file.
func plantedRepo(gitfile string) (*fakeFS, []indexEntry) {
	f := newFakeFS()
	f.plainRepo(`C:\r`)
	for i := 0; i < 5; i++ {
		f.file(fmt.Sprintf(`C:\r\aaa\f%d`, i), "x")
	}
	f.file(`C:\r\zzz\a\.git`, gitfile)
	return f, []indexEntry{{"100644", "aaa/f0"}, {"100644", "zzz/a"}, {"160000", "libs/sub"}}
}

func TestTooBigWalkStillLooksAtTrackedPaths(t *testing.T) {
	old := maxWorkEntries
	maxWorkEntries = 3
	t.Cleanup(func() { maxWorkEntries = old })
	f, es := plantedRepo("gitdir: //h/s/x\n")
	p, _ := checkBeforeGit(context.Background(), f, `C:\r`)
	note, err := checkWorkFolder(context.Background(), f, p)
	if err != nil || !strings.Contains(note, "more than 3 files and folders") {
		t.Fatalf("note %q err %v", note, err)
	}
	if !p.walkIncomplete {
		t.Fatal("the walk was cut short and says it was not")
	}
	err = checkTrackedPaths(context.Background(), f, p, es)
	if err == nil {
		t.Fatal("a .git file under a tracked path was not noticed")
	}
	asNotChecked(t, err, reasonPath)
	if f.touchedBelow(`\\h\s`) {
		t.Error("the network path was touched")
	}
	// a plain gitdir, and nothing planted, are fine
	g, es := plantedRepo("gitdir: ../other/.git\n")
	g.plainRepo(`C:\r\other`)
	q, _ := checkBeforeGit(context.Background(), g, `C:\r`)
	checkWorkFolder(context.Background(), g, q)
	if err := checkTrackedPaths(context.Background(), g, q, es); err != nil {
		t.Errorf("plain: %v", err)
	}
}

func TestWalkErrorStillLooksAtTrackedPaths(t *testing.T) {
	f, es := plantedRepo("gitdir: //h/s/x\n")
	p, _ := checkBeforeGit(context.Background(), f, `C:\r`)
	bf := brokenWalkFS{repoFS: f}
	note, err := checkWorkFolder(context.Background(), bf, p)
	if err != nil || !strings.Contains(note, "could not be read") || !p.walkIncomplete {
		t.Fatalf("note %q err %v incomplete %v", note, err, p.walkIncomplete)
	}
	err = checkTrackedPaths(context.Background(), bf, p, es)
	if err == nil {
		t.Fatal("a .git file under a tracked path was not noticed")
	}
	asNotChecked(t, err, reasonPath)
	// a look that fails for any reason but "not there" refuses the repo
	g, es := plantedRepo("gitdir: ../other/.git\n")
	q, _ := checkBeforeGit(context.Background(), g, `C:\r`)
	bad := brokenWalkFS{repoFS: g, look: func(path string) error {
		if strings.HasSuffix(strings.ToLower(path), `\zzz`) {
			return errors.New("access is denied")
		}
		return nil
	}}
	err = checkTrackedPaths(context.Background(), bad, q, es)
	if err == nil {
		t.Fatal("a folder that could not be looked at was accepted")
	}
	asNotChecked(t, err, reasonGitFolder)
	// a tracked path that became a link is refused
	h, es := plantedRepo("gitdir: ../other/.git\n")
	h.remove(`C:\r\zzz`)
	h.link(`C:\r\zzz`, `\??\C:\elsewhere`, false, true)
	r, _ := checkBeforeGit(context.Background(), h, `C:\r`)
	err = checkTrackedPaths(context.Background(), h, r, es)
	if err == nil {
		t.Fatal("a tracked path that became a link was accepted")
	}
	asNotChecked(t, err, reasonLink)
}

func TestCompleteWalkIsNotIncomplete(t *testing.T) {
	f, _ := plantedRepo("gitdir: ../other/.git\n")
	f.plainRepo(`C:\r\other`)
	p, _ := checkBeforeGit(context.Background(), f, `C:\r`)
	if _, err := checkWorkFolder(context.Background(), f, p); err != nil || p.walkIncomplete {
		t.Errorf("err %v incomplete %v", err, p.walkIncomplete)
	}
}

func TestTrackedPathsThatAreFilesAreLookedAtOnce(t *testing.T) {
	f := newFakeFS()
	f.plainRepo(`C:\r`)
	for i := 0; i < 20; i++ {
		f.file(fmt.Sprintf(`C:\r\d\f%d`, i), "x")
	}
	p, _ := checkBeforeGit(context.Background(), f, `C:\r`)
	var es []indexEntry
	for i := 0; i < 20; i++ {
		es = append(es, indexEntry{"100644", fmt.Sprintf("d/f%d", i)}, indexEntry{"040000", "d/"})
	}
	f.touched = nil
	if err := checkTrackedPaths(context.Background(), f, p, es); err != nil {
		t.Fatal(err)
	}
	count := map[string]int{}
	for _, tp := range f.touched {
		count[tp]++
	}
	if count[`c:\r\d`] > 1 {
		t.Errorf("the folder d was looked at %d times", count[`c:\r\d`])
	}
}
