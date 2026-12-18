package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// testSource is a real git source whose only root is the folder that tests make
// their repos in, so that a repo is reached from a root, as it is in use.
func testSource(t *testing.T) *gitSource {
	t.Helper()
	temp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.Roots = []string{temp}
	g, err := newGitSource(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func stateOf(t *testing.T, dir string) State {
	t.Helper()
	st, err := testSource(t).State(context.Background(), dir)
	if err != nil {
		t.Fatalf("State(%s): %v", dir, err)
	}
	return st
}

func TestParseStatus(t *testing.T) {
	const oid = "5159fa8c0d6d1c1c4f0e7b6c9a4d2e1f00112233"
	cases := []struct {
		name, out string
		want      State
	}{
		{"ahead and behind", "# branch.oid " + oid + "\n# branch.head main\n# branch.upstream origin/main\n# branch.ab +2 -1\n",
			State{Branch: "main", Commit: "5159fa8", Upstream: "origin/main", Ahead: 2, Behind: 1}},
		{"even", "# branch.oid " + oid + "\n# branch.head main\n# branch.upstream origin/main\n# branch.ab +0 -0\n",
			State{Branch: "main", Commit: "5159fa8", Upstream: "origin/main"}},
		{"no commits", "# branch.oid (initial)\n# branch.head main\n",
			State{Branch: "main"}},
		{"no commits but an upstream is named", "# branch.oid (initial)\n# branch.head main\n# branch.upstream origin/main\n",
			State{Branch: "main", Upstream: "origin/main"}},
		{"detached", "# branch.oid " + oid + "\n# branch.head (detached)\n",
			State{Commit: "5159fa8"}},
		{"no upstream", "# branch.oid " + oid + "\n# branch.head feat/x\n",
			State{Branch: "feat/x", Commit: "5159fa8"}},
		{"upstream gone", "# branch.oid " + oid + "\n# branch.head feat\n# branch.upstream origin/feat\n",
			State{Branch: "feat", Commit: "5159fa8", Upstream: "origin/feat", UpstreamGone: true}},
		{"conflicts and changes",
			"# branch.oid " + oid + "\n# branch.head main\n1 .M N... 100644 100644 100644 aaa bbb a.txt\n" +
				"u UU N... 100644 100644 100644 100644 a b c d.txt\n? new file.txt\n? newdir/\n",
			State{Branch: "main", Commit: "5159fa8", Changed: 2, Conflicts: 1, Untracked: 2}},
		{"rename counts once and unknown lines are ignored",
			"# branch.oid " + oid + "\n# branch.head main\n# stash 3\n# branch.future thing\n" +
				"2 R. N... 100644 100644 100644 aaa bbb R100 new name.txt\told name.txt\n1 A. N... 0 100644 100644 0 b new.txt\n! ignored.log\n",
			State{Branch: "main", Commit: "5159fa8", Changed: 2}},
		{"windows line ends", "# branch.oid " + oid + "\r\n# branch.head main\r\n? x\r\n",
			State{Branch: "main", Commit: "5159fa8", Untracked: 1}},
	}
	for _, c := range cases {
		got, err := parseStatus([]byte(c.out))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", c.name, got, c.want)
		}
	}
	for _, bad := range []string{"", "1 .M N... x\n", "# branch.head main\n"} {
		if _, err := parseStatus([]byte(bad)); err == nil {
			t.Errorf("%q: no error without a branch.oid line", bad)
		}
	}
	if _, err := parseStatus([]byte("# branch.oid " + oid + "\n# branch.ab nonsense\n")); err == nil {
		t.Error("an unreadable branch.ab is not an error")
	}
}

func TestGitMessage(t *testing.T) {
	for in, want := range map[string]string{
		"fatal: not a git repository (or any of the parent directories): .git\n": "not a git repository (or any of the parent directories): .git",
		"warning: x\nhint: y\nFrom origin\nerror: could not read\nmore\n":        "could not read",
		"\n\n  fatal: spaced  \n":     "spaced",
		"warning: only\nhint: only\n": "",
		"":                            "",
		"plain text":                  "plain text",
		"fatal: \nreal line":          "real line",
	} {
		if got := gitMessage(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

// remoteAndClone makes a bare "origin" and a clone of it called work, both under root.
func remoteAndClone(t *testing.T, root string) (origin, work string) {
	t.Helper()
	seed := newRepo(t, filepath.Join(root, "seed"))
	origin = filepath.Join(root, "origin.git")
	gitT(t, root, "clone", "-q", "--bare", seed, origin)
	work = filepath.Join(root, "work")
	gitT(t, root, "clone", "-q", origin, work)
	// A fetch only accepts a server, so work fetches over http from 127.0.0.1 and pushes to the folder.
	gitT(t, work, "remote", "set-url", "--push", "origin", origin)
	gitT(t, work, "remote", "set-url", "origin", serveRepos(t, root)+"/origin.git")
	return origin, work
}

func TestStateCounts(t *testing.T) {
	root := tempDir(t)
	origin, work := remoteAndClone(t, root)
	commitFile(t, work, "a.txt", "one\n")
	commitFile(t, work, "b.txt", "two\n")
	gitT(t, work, "push", "-q")
	// a second clone adds one commit upstream
	other := filepath.Join(root, "other")
	gitT(t, root, "clone", "-q", origin, other)
	commitFile(t, other, "o.txt", "other\n")
	gitT(t, other, "push", "-q")
	// work: 2 commits ahead, then learns of the 1 it is behind
	commitFile(t, work, "c1.txt", "1\n")
	commitFile(t, work, "c2.txt", "2\n")
	gitT(t, work, "fetch", "-q")
	// 1 edited, 1 renamed, 1 new file and 1 new folder with two files
	writeFile(t, filepath.Join(work, "a.txt"), "edited\n")
	gitT(t, work, "mv", "b.txt", "b-renamed.txt")
	writeFile(t, filepath.Join(work, "new.txt"), "new\n")
	writeFile(t, filepath.Join(work, "newdir", "x.txt"), "x\n")
	writeFile(t, filepath.Join(work, "newdir", "y.txt"), "y\n")

	st := stateOf(t, work)
	if st.Changed != 2 || st.Untracked != 2 || st.Conflicts != 0 {
		t.Errorf("changed %d untracked %d conflicts %d", st.Changed, st.Untracked, st.Conflicts)
	}
	if st.Ahead != 2 || st.Behind != 1 || st.Unpushed != 2 {
		t.Errorf("ahead %d behind %d unpushed %d", st.Ahead, st.Behind, st.Unpushed)
	}
	if st.Branch != "main" || st.Upstream != "origin/main" || st.UpstreamGone || !st.HasRemote || len(st.Commit) != 7 {
		t.Errorf("%+v", st)
	}
	if time.Since(st.LastCommit) > time.Minute || time.Since(st.LastCommit) < -time.Minute {
		t.Errorf("last commit %v", st.LastCommit)
	}
	if want := filepath.Join(work, ".git"); !strings.EqualFold(st.CommonDir, want) {
		t.Errorf("common dir %q want %q", st.CommonDir, want)
	}
}

func TestStateNoCommits(t *testing.T) {
	dir := filepath.Join(tempDir(t), "empty")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gitT(t, dir, "init", "-q", "-b", "main")
	writeFile(t, filepath.Join(dir, "x.txt"), "x\n")
	st := stateOf(t, dir)
	if st.Commit != "" || st.Branch != "main" || !st.LastCommit.IsZero() || st.Untracked != 1 || st.Unpushed != 0 || st.CommonDir == "" {
		t.Fatalf("%+v", st)
	}
}

func TestStateNoUpstream(t *testing.T) {
	root := tempDir(t)
	_, work := remoteAndClone(t, root)
	gitT(t, work, "checkout", "-q", "-b", "topic")
	commitFile(t, work, "t.txt", "t\n")
	st := stateOf(t, work)
	if st.Upstream != "" || st.UpstreamGone || !st.HasRemote || st.Unpushed != 1 || st.Ahead != 0 {
		t.Fatalf("unpushed commit: %+v", st)
	}
	gitT(t, work, "push", "-q", "origin", "topic") // no -u: still no upstream
	st = stateOf(t, work)
	if st.Upstream != "" || st.Unpushed != 0 {
		t.Fatalf("pushed commit: %+v", st)
	}
}

func TestStateUpstreamGone(t *testing.T) {
	root := tempDir(t)
	_, work := remoteAndClone(t, root)
	gitT(t, work, "checkout", "-q", "-b", "feat")
	commitFile(t, work, "f.txt", "f\n")
	gitT(t, work, "push", "-q", "-u", "origin", "feat")
	gitT(t, work, "update-ref", "-d", "refs/remotes/origin/feat") // the remote branch is gone
	st := stateOf(t, work)
	if st.Upstream != "origin/feat" || !st.UpstreamGone || st.Ahead != 0 || st.Behind != 0 {
		t.Fatalf("%+v", st)
	}
	if st.Unpushed != 1 { // the commit is on no remote branch
		t.Fatalf("unpushed %d", st.Unpushed)
	}
}

func TestStateDetached(t *testing.T) {
	dir := newRepo(t, filepath.Join(tempDir(t), "r"))
	gitT(t, dir, "checkout", "-q", "--detach")
	st := stateOf(t, dir)
	if st.Branch != "" || len(st.Commit) != 7 || st.Upstream != "" {
		t.Fatalf("%+v", st)
	}
}

func TestStateConflict(t *testing.T) {
	dir := newRepo(t, filepath.Join(tempDir(t), "r"))
	gitT(t, dir, "checkout", "-q", "-b", "other")
	commitFile(t, dir, "README.md", "other side\n")
	gitT(t, dir, "checkout", "-q", "main")
	commitFile(t, dir, "README.md", "main side\n")
	if _, err := gitRun(t, dir, "merge", "other"); err == nil {
		t.Fatal("the merge did not conflict")
	}
	st := stateOf(t, dir)
	if st.Conflicts != 1 || st.Changed != 1 {
		t.Fatalf("%+v", st)
	}
}

func TestStateNoRemote(t *testing.T) {
	dir := newRepo(t, filepath.Join(tempDir(t), "r"))
	st := stateOf(t, dir)
	if st.HasRemote || st.Unpushed != 0 || st.Upstream != "" || !st.LastFetch.IsZero() {
		t.Fatalf("%+v", st)
	}
}

func TestStateBrokenGitFolder(t *testing.T) {
	outer := newRepo(t, filepath.Join(tempDir(t), "outer"))
	inner := filepath.Join(outer, "inner")
	if err := os.MkdirAll(filepath.Join(inner, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	st, err := testSource(t).State(context.Background(), inner)
	if err == nil {
		t.Fatalf("the outer repo's state was shown for the inner folder: %+v", st)
	}
	var nc notCheckedError
	if !errors.As(err, &nc) || nc.Reason != reasonGitFolder { // version 2: refused by Go, git is not asked
		t.Errorf("error %q", err)
	}
}

func TestStateOtherOwner(t *testing.T) {
	dir := newRepo(t, filepath.Join(tempDir(t), "r"))
	t.Setenv("GIT_TEST_ASSUME_DIFFERENT_OWNER", "1")
	_, err := testSource(t).State(context.Background(), dir)
	if err == nil || !strings.Contains(err.Error(), "dubious ownership") {
		t.Fatalf("error %v", err)
	}
	if strings.Contains(err.Error(), "safe.directory") || strings.Contains(err.Error(), "git config") {
		t.Errorf("the message suggests changing settings: %q", err)
	}
}

func TestStateTimeout(t *testing.T) {
	dir := newRepo(t, filepath.Join(tempDir(t), "r"))
	g := testSource(t)
	g.limit = time.Nanosecond
	if _, err := g.State(context.Background(), dir); !errors.Is(err, errTimeout) {
		t.Fatalf("error %v", err)
	}
	g.limit = time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := g.State(ctx, dir); !errors.Is(err, context.Canceled) {
		t.Fatalf("a caller that gave up gets %v", err)
	}
}

func TestStateWaitingForASlotRespectsContext(t *testing.T) {
	dir := newRepo(t, filepath.Join(tempDir(t), "r"))
	g := testSource(t)
	for i := 0; i < cap(g.slots); i++ {
		g.slots <- struct{}{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := g.State(ctx, dir)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 3*time.Second {
		t.Fatalf("error %v after %v", err, time.Since(start))
	}
	<-g.slots
	if _, err := g.State(context.Background(), dir); err != nil {
		t.Fatalf("with a free slot: %v", err)
	}
}

func TestLastFetchIgnoresEmptyFile(t *testing.T) {
	dir := newRepo(t, filepath.Join(tempDir(t), "r"))
	gitDir := filepath.Join(dir, ".git")
	writeFile(t, filepath.Join(gitDir, "FETCH_HEAD"), "")
	if st := stateOf(t, dir); !st.LastFetch.IsZero() {
		t.Fatalf("an empty FETCH_HEAD gave %v", st.LastFetch)
	}
	writeFile(t, filepath.Join(gitDir, "FETCH_HEAD"), "abc\n")
	when := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	os.Chtimes(filepath.Join(gitDir, "FETCH_HEAD"), when, when)
	if st := stateOf(t, dir); !st.LastFetch.Equal(when) {
		t.Fatalf("got %v want %v", st.LastFetch, when)
	}
}

func TestFetchInWorktreeCountsForTheMainRepo(t *testing.T) {
	root := tempDir(t)
	_, work := remoteAndClone(t, root)
	wt := filepath.Join(root, "wt")
	gitT(t, work, "worktree", "add", "-q", "-b", "feat", wt)
	g := testSource(t)
	if err := g.Fetch(context.Background(), wt); err != nil {
		t.Fatal(err)
	}
	st, err := g.State(context.Background(), wt)
	if err != nil || st.LastFetch.IsZero() || time.Since(st.LastFetch) > time.Minute {
		t.Fatalf("worktree: %+v %v", st, err)
	}
	main, _ := g.State(context.Background(), work)
	if main.LastFetch.IsZero() || !strings.EqualFold(main.CommonDir, st.CommonDir) {
		t.Fatalf("the main repo does not see the worktree's fetch: %+v vs %+v", main, st)
	}
}

func TestFetch(t *testing.T) {
	root := tempDir(t)
	origin, work := remoteAndClone(t, root)
	g := testSource(t)
	before := stateOf(t, work)
	if before.Behind != 0 || !before.LastFetch.IsZero() {
		t.Fatalf("before: %+v", before)
	}
	other := filepath.Join(root, "other")
	gitT(t, root, "clone", "-q", origin, other)
	commitFile(t, other, "n.txt", "n\n")
	gitT(t, other, "push", "-q")
	if err := g.Fetch(context.Background(), work); err != nil {
		t.Fatal(err)
	}
	after := stateOf(t, work)
	if after.Behind != 1 || after.LastFetch.IsZero() || time.Since(after.LastFetch) > time.Minute {
		t.Fatalf("after: %+v", after)
	}
}

func TestFetchRefusals(t *testing.T) {
	root := tempDir(t)
	g := testSource(t)

	// no remote
	plain := newRepo(t, filepath.Join(root, "plain"))
	if err := g.Fetch(context.Background(), plain); !errors.Is(err, errNoRemote) {
		t.Errorf("no remote: %v", err)
	}

	// the repo's own settings name a program: nothing is fetched, nothing runs
	for _, key := range []string{"core.sshCommand", "remote.origin.uploadpack", "core.gitProxy", "credential.helper"} {
		t.Run(key, func(t *testing.T) {
			_, work := remoteAndClone(t, tempDir(t))
			marker := filepath.Join(tempDir(t), "marker")
			gitT(t, work, "config", "--local", key, `echo ran > "`+filepath.ToSlash(marker)+`"`)
			err := g.Fetch(context.Background(), work)
			// refused by the fetch list, or earlier by the read list (core.gitProxy is not on it)
			var op repoSettingsError
			var nc notCheckedError
			switch {
			case errors.As(err, &op):
				if len(op.Keys) != 1 || !strings.EqualFold(op.Keys[0], key) {
					t.Fatalf("error %v", err)
				}
			case errors.As(err, &nc):
				if nc.Reason != reasonSettings || !strings.Contains(strings.ToLower(nc.Text), strings.ToLower(key)) {
					t.Fatalf("error %v", err)
				}
			default:
				t.Fatalf("error %v", err)
			}
			if _, serr := os.Stat(marker); serr == nil {
				t.Fatal("the repo's program ran")
			}
			if _, serr := os.Stat(filepath.Join(work, ".git", "FETCH_HEAD")); serr == nil {
				t.Fatal("something was fetched")
			}
		})
	}

	// a remote that is not there gives git's own message
	broken := newRepo(t, filepath.Join(root, "broken"))
	gitT(t, broken, "remote", "add", "origin", serveRepos(t, root)+"/nothing.git")
	err := g.Fetch(context.Background(), broken)
	if err == nil || errors.Is(err, errNoRemote) || !strings.Contains(err.Error(), "not found") ||
		strings.HasPrefix(err.Error(), "fatal:") || strings.Contains(err.Error(), "\n") {
		t.Errorf("missing remote: %v", err)
	}
}

func TestFetchIgnoresUsersOwnSettings(t *testing.T) {
	global := filepath.Join(tempDir(t), "gitconfig")
	writeFile(t, global, "[core]\n\tsshCommand = ssh -oBatchMode=yes\n[credential]\n\thelper = store\n")
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	_, work := remoteAndClone(t, tempDir(t))
	if err := testSource(t).Fetch(context.Background(), work); err != nil {
		t.Fatalf("the user's own settings stopped a fetch: %v", err)
	}
}

func TestFetchTimeout(t *testing.T) {
	_, work := remoteAndClone(t, tempDir(t))
	g := testSource(t)
	g.fetchLimit = time.Nanosecond
	if err := g.Fetch(context.Background(), work); !errors.Is(err, errTimeout) {
		t.Fatalf("error %v", err)
	}
}

// ---- repos are not trusted ----

type marks struct {
	dir   string
	names []string
}

// cmd returns a shell command that records that it ran, then does what the
// stand-in program in its place would.
func (m *marks) cmd(name, rest string) string {
	m.names = append(m.names, name)
	return `echo ran > "` + filepath.ToSlash(filepath.Join(m.dir, name)) + `"` + rest
}

func (m *marks) found() []string {
	var out []string
	for _, n := range m.names {
		if _, err := os.Stat(filepath.Join(m.dir, n)); err == nil {
			out = append(out, n)
		}
	}
	return out
}

func (m *marks) clear() {
	for _, n := range m.names {
		os.Remove(filepath.Join(m.dir, n))
	}
}

// touch rewrites a tracked file with the same content, so git has to look at it again.
func touch(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Hour)
	os.Chtimes(path, later, later)
}

func TestScanRunsNoRepoPrograms(t *testing.T) {
	root := tempDir(t)
	mk := &marks{dir: tempDir(t)}

	sub := newRepo(t, filepath.Join(root, "libsrc"))
	writeFile(t, filepath.Join(sub, ".gitattributes"), "* filter=sf\n")
	gitT(t, sub, "add", ".gitattributes")
	gitT(t, sub, "commit", "-q", "-m", "attributes")

	repo := newRepo(t, filepath.Join(root, "repo"))
	writeFile(t, filepath.Join(repo, ".gitattributes"), "*.md filter=x\n*.txt filter=y\n")
	writeFile(t, filepath.Join(repo, "data.txt"), "data\n")
	gitT(t, repo, "add", ".gitattributes", "data.txt")
	gitT(t, repo, "commit", "-q", "-m", "attributes")
	gitT(t, repo, "-c", "protocol.file.allow=always", "submodule", "add", "-q", sub, "libs/sub")
	gitT(t, repo, "commit", "-q", "-m", "submodule")
	hooks := filepath.Join(root, "hooks")
	writeFile(t, filepath.Join(hooks, "post-index-change"), "#!/bin/sh\n"+mk.cmd("hook-post-index-change", "")+"\n")

	// Only now does the repo name programs, so nothing ran while it was built.
	set := func(dir, key, value string) { gitT(t, dir, "config", "--local", key, value) }
	set(repo, "core.fsmonitor", mk.cmd("fsmonitor", ""))
	// x uses the long-running protocol, which wins over clean and smudge. y uses clean and smudge.
	set(repo, "filter.x.clean", mk.cmd("filter-x-clean", "; cat"))
	set(repo, "filter.x.process", mk.cmd("filter-x-process", ""))
	set(repo, "filter.y.clean", mk.cmd("filter-y-clean", "; cat"))
	set(repo, "filter.y.smudge", mk.cmd("filter-y-smudge", "; cat"))
	set(repo, "filter.y.required", "true")
	set(repo, "core.hooksPath", filepath.ToSlash(hooks))
	set(repo, "hook.x.command", mk.cmd("hook-config", ""))
	set(repo, "hook.x.event", "post-index-change")
	set(repo, "log.showSignature", "true")
	set(repo, "gpg.program", mk.cmd("gpg", "; false"))
	subDir := filepath.Join(repo, "libs", "sub")
	set(subDir, "filter.sf.clean", mk.cmd("submodule-filter-clean", "; cat"))
	set(subDir, "filter.sf.required", "true")
	mk.clear()
	touch(t, filepath.Join(repo, "README.md"))
	touch(t, filepath.Join(repo, "data.txt"))
	touch(t, filepath.Join(subDir, "README.md"))

	g := testSource(t)
	for _, dir := range []string{repo, subDir} {
		if _, err := g.State(context.Background(), dir); err != nil {
			t.Logf("State(%s): %v", dir, err) // an error is allowed here; a program running is not
		}
	}
	// version 2 refuses this repo (a core.fsmonitor that is a shell command is not a plain path,
	// and hook.* is not on the read list)
	if _, err := g.State(context.Background(), repo); err == nil {
		t.Error("a repo with core.fsmonitor set to a shell command was read")
	} else {
		notChecked(t, err, reasonSettings)
	}
	if got := mk.found(); len(got) != 0 {
		t.Fatalf("programs from the repo ran during a scan: %v", got)
	}
	// Even with the settings check out of the way, git cannot start any of them: the one-process job.
	for _, dir := range []string{repo, subDir} {
		g.git(context.Background(), dir, overrides(nil), true, "status", "--porcelain")
	}
	if got := mk.found(); len(got) != 0 {
		t.Fatalf("programs from the repo ran under the one-process limit: %v", got)
	}

	// Control: git on its own does run them, so this test can fail. The file
	// system monitor would hide changes from the filters, so they are tried
	// again with it off.
	expectRan := func(args []string, want ...string) {
		t.Helper()
		mk.clear()
		touch(t, filepath.Join(repo, "README.md"))
		touch(t, filepath.Join(repo, "data.txt"))
		touch(t, filepath.Join(subDir, "README.md"))
		gitRun(t, repo, args...)
		got := mk.found()
		for _, w := range want {
			found := false
			for _, g := range got {
				found = found || g == w
			}
			if !found {
				t.Errorf("control: plain git %v did not run %s (ran: %v), so the test proves nothing about it", args, w, got)
			}
		}
	}
	expectRan([]string{"status", "--porcelain"}, "fsmonitor", "filter-x-process")
	expectRan([]string{"-c", "core.fsmonitor=false", "status", "--porcelain"}, "filter-y-clean", "submodule-filter-clean")
}

type fileSnap struct {
	size int64
	mod  int64
	sum  [32]byte
	dir  bool
}

func snapshot(t *testing.T, root string) map[string]fileSnap {
	t.Helper()
	out := map[string]fileSnap{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Stat(path) // not d.Info(): NTFS listings can hold stale folder dates
		if err != nil {
			return err
		}
		s := fileSnap{size: info.Size(), mod: info.ModTime().UnixNano(), dir: d.IsDir()}
		if d.IsDir() {
			s.size = 0
		} else {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			s.sum = sha256.Sum256(data)
		}
		out[path] = s
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func diffSnap(a, b map[string]fileSnap) []string {
	var d []string
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			d = append(d, k)
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			d = append(d, k)
		}
	}
	return d
}

func TestScanLeavesGitFolderUnchanged(t *testing.T) {
	_, work := remoteAndClone(t, tempDir(t))
	wt := filepath.Join(filepath.Dir(work), "wt")
	gitT(t, work, "worktree", "add", "-q", "-b", "feat", wt)
	touch(t, filepath.Join(work, "README.md"))
	touch(t, filepath.Join(wt, "README.md"))
	gitDir := filepath.Join(work, ".git")

	before := snapshot(t, gitDir)
	g := testSource(t)
	for _, dir := range []string{work, wt} {
		if _, err := g.State(context.Background(), dir); err != nil {
			t.Fatal(err)
		}
	}
	if d := diffSnap(before, snapshot(t, gitDir)); len(d) != 0 {
		t.Fatalf("a scan changed the .git folder: %v", d)
	}

	// Control: plain git status does change it.
	gitT(t, work, "status", "--porcelain")
	if d := diffSnap(before, snapshot(t, gitDir)); len(d) == 0 {
		t.Fatal("control: plain git status changed nothing, so the test proves nothing")
	}
}

func TestOnlyGitSourceCallsRunJob(t *testing.T) {
	// Every command goes through gitSource.git, the only caller of runJob.
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "job_windows.go" || f == "git.go" {
			continue
		}
		data, _ := os.ReadFile(f)
		if strings.Contains(string(data), "runJob(") || strings.Contains(string(data), `exec.Command("git"`) {
			t.Errorf("%s runs a program by itself", f)
		}
	}
	data, _ := os.ReadFile("git.go")
	if n := strings.Count(string(data), "runJob("); n != 1 {
		t.Errorf("git.go calls runJob %d times", n)
	}
}

func TestGitMessageSkipsAWarningAndItsList(t *testing.T) {
	// what git-lfs prints for unsafe keys in a repo's .lfsconfig, before the real error
	in := "warning: These unsafe '.lfsconfig' keys were ignored:\n\n  lfs.extension.ev.clean\n  lfs.extension.ev.smudge\n" +
		"Error cleaning Git LFS object: exit status 1\nerror: external filter 'git-lfs filter-process' failed\nfatal: data.bin: clean filter 'lfs' failed\n"
	if got, want := gitMessage(in), "Error cleaning Git LFS object: exit status 1"; got != want {
		t.Errorf("got %q want %q", got, want)
	}
	if got := gitMessage("WARNING: x\n  y\nfatal: real\n"); got != "real" {
		t.Errorf("upper case warning: %q", got)
	}
	// an indented line that does not follow a warning is still a message
	if got := gitMessage("  fatal: spaced\n"); got != "spaced" {
		t.Errorf("got %q", got)
	}
	// only a warning: nothing to show
	if got := gitMessage("warning: These unsafe '.lfsconfig' keys were ignored:\n\n  lfs.extension.ev.clean\n"); got != "" {
		t.Errorf("got %q", got)
	}
}

func TestNewGitSourceAcceptsOnlyAnExe(t *testing.T) {
	dir := tempDir(t)
	real, err := exec.LookPath("git.exe")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "git.cmd"), "@echo off\r\necho hacked\r\n")
	writeFile(t, filepath.Join(dir, "git.bat"), "@echo off\r\n")
	t.Setenv("PATH", dir)
	if g, err := newGitSource(DefaultConfig()); err == nil {
		t.Fatalf("a git.cmd was accepted: %s", g.exe)
	}
	// a real git.exe later on PATH is found, and the script before it is not used
	t.Setenv("PATH", dir+";"+filepath.Dir(real))
	g, err := newGitSource(DefaultConfig())
	if err != nil || !strings.EqualFold(filepath.Ext(g.exe), ".exe") {
		t.Fatalf("exe %v err %v", g, err)
	}
}

func TestScanRunsNoSubmoduleProgramWhateverTheRepoSaysAboutSubmodules(t *testing.T) {
	root := tempDir(t)
	mk := &marks{dir: tempDir(t)}
	sub := newRepo(t, filepath.Join(root, "libsrc"))
	writeFile(t, filepath.Join(sub, ".gitattributes"), "* filter=sf\n")
	gitT(t, sub, "add", ".gitattributes")
	gitT(t, sub, "commit", "-q", "-m", "attributes")
	repo := newRepo(t, filepath.Join(root, "repo"))
	gitT(t, repo, "-c", "protocol.file.allow=always", "submodule", "add", "-q", sub, "libs/sub")
	gitT(t, repo, "commit", "-q", "-m", "submodule")
	subDir := filepath.Join(repo, "libs", "sub")
	gitT(t, subDir, "config", "--local", "filter.sf.clean", mk.cmd("submodule-filter", "; cat"))
	gitT(t, subDir, "config", "--local", "filter.sf.required", "true")
	gitT(t, repo, "config", "--local", "submodule.libs/sub.ignore", "none")
	gitT(t, repo, "config", "--local", "diff.ignoreSubmodules", "none")
	gitT(t, repo, "config", "--local", "status.submoduleSummary", "true")
	mk.clear()
	touch(t, filepath.Join(subDir, "README.md"))
	if _, err := testSource(t).State(context.Background(), repo); err != nil {
		t.Logf("State: %v", err)
	}
	if got := mk.found(); len(got) != 0 {
		t.Fatalf("a submodule's program ran during a scan: %v", got)
	}
	// Control: plain git does run it with these settings.
	gitRun(t, repo, "status", "--porcelain")
	if len(mk.found()) == 0 {
		t.Error("control: plain git status did not run the submodule's filter")
	}
}

// ---- version 2: what git can and cannot do while reading ----

// TestReadingGitCannotStartAProgram has three repos whose filters run a program
// that leaves a mark: a filter called x, one called "" and one whose name is not
// UTF-8. No override is given for them, so only the one-process job is left to
// stop them. A control runs the same command without the limit.
func TestReadingGitCannotStartAProgram(t *testing.T) {
	for _, c := range []struct{ name, section, attr string }{
		{"x", `[filter "x"]`, "* filter=x\n"},
		{"empty", `[filter ""]`, "* filter=\n"},
		{"not utf-8", "[filter \"\xff\"]", "* filter=\xff\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			repo := newRepo(t, filepath.Join(tempDir(t), "r"))
			mk := &marks{dir: tempDir(t)}
			writeFile(t, filepath.Join(repo, ".gitattributes"), c.attr)
			gitT(t, repo, "add", ".gitattributes")
			gitT(t, repo, "commit", "-q", "-m", "attributes")
			cfg := filepath.Join(repo, ".git", "config")
			old, _ := os.ReadFile(cfg)
			if err := os.WriteFile(cfg, append(old, []byte("\n"+c.section+"\n\tclean = "+mk.cmd("clean", "; cat")+"\n")...), 0o644); err != nil {
				t.Fatal(err)
			}
			mk.clear()
			// the same length, a later date: git has to look at the file again
			writeFile(t, filepath.Join(repo, "README.md"), "world\n")
			later := time.Now().Add(time.Hour)
			os.Chtimes(filepath.Join(repo, "README.md"), later, later)

			g := testSource(t)
			out, err := g.git(context.Background(), repo, overrides(nil), true, "status", "--porcelain=v2")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(out), "README.md") {
				t.Errorf("the changed file is not in the status: %q", out)
			}
			if got := mk.found(); len(got) != 0 {
				t.Fatalf("a program from the repo ran: %v", got)
			}

			// Control: with no limit the same command runs the program.
			mk.clear()
			touch(t, filepath.Join(repo, "README.md"))
			args := []string{"--no-optional-locks", "-C", repo, "status", "--porcelain=v2"}
			if _, _, err := runJob(context.Background(), 0, "", g.exe, args, gitEnv(os.Environ(), repo, overrides(nil), true)); err != nil {
				t.Fatal(err)
			}
			if len(mk.found()) == 0 {
				t.Fatal("control: git without the limit did not run the filter, so the test proves nothing")
			}
		})
	}
}

// bareLookalike is a folder with an empty .git beside HEAD, objects, refs and a
// config that plants a remote. Git takes such a folder for a bare repo.
func bareLookalike(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(tempDir(t), "fake")
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "HEAD"), "ref: refs/heads/main\n")
	os.MkdirAll(filepath.Join(dir, "objects"), 0o755)
	os.MkdirAll(filepath.Join(dir, "refs"), 0o755)
	writeFile(t, filepath.Join(dir, "config"), "[remote \"planted\"]\n\turl = x\n")
	return dir
}

func TestBareFallbackIsOff(t *testing.T) {
	dir := bareLookalike(t)
	g := testSource(t)
	// Control: without the setting git reads the planted config.
	args := []string{"-C", dir, "config", "--list"}
	out, _, err := runJob(context.Background(), 1, "", g.exe, args, gitEnv(os.Environ(), dir, nil, true))
	if err != nil || !strings.Contains(string(out), "planted") {
		t.Skipf("control: git does not use the folder as a bare repo (%v %q), so the test proves nothing", err, out)
	}
	// `config --list` needs no repo, so it may succeed, but it must not read the planted file;
	// a command that needs a repo fails.
	out, _ = g.git(context.Background(), dir, overrides(nil), true, "config", "--list")
	if strings.Contains(string(out), "planted") {
		t.Errorf("the planted config was read: %q", out)
	}
	if out, err := g.git(context.Background(), dir, overrides(nil), true, "rev-parse", "--git-dir"); err == nil {
		t.Fatalf("git used the folder as a bare repo: %q", out)
	}
}

func TestWorktreeSettingIsNotUsed(t *testing.T) {
	root := tempDir(t)
	a := newRepo(t, filepath.Join(root, "a"))
	b := newRepo(t, filepath.Join(root, "b"))
	gitT(t, a, "config", "--local", "core.worktree", filepath.ToSlash(b))
	g := testSource(t)
	out, err := g.git(context.Background(), a, overrides(nil), true, "rev-parse", "--show-toplevel")
	if err != nil {
		t.Fatal(err)
	}
	if got := filepath.FromSlash(strings.TrimSpace(string(out))); !strings.EqualFold(got, a) {
		t.Errorf("the top folder is %q, want %q", got, a)
	}
}
