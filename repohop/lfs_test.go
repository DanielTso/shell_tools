package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// lfsGlobal makes the user's own git settings turn on the Git LFS filter, as the
// system settings of an ordinary Git for Windows install do.
func lfsGlobal(t *testing.T) {
	t.Helper()
	if err := exec.Command("git", "lfs", "version").Run(); err != nil {
		t.Skip("git-lfs is not installed") // reported by the builder as a skip
	}
	global := filepath.Join(tempDir(t), "gitconfig")
	writeFile(t, global, "[filter \"lfs\"]\n\tclean = git-lfs clean -- %f\n\tsmudge = git-lfs smudge -- %f\n"+
		"\tprocess = git-lfs filter-process\n\trequired = true\n")
	t.Setenv("GIT_CONFIG_GLOBAL", global)
}

// lfsRepo is a repo with one file that the LFS filter handles.
func lfsRepo(t *testing.T) string {
	t.Helper()
	repo := newRepo(t, filepath.Join(tempDir(t), "lfsrepo"))
	writeFile(t, filepath.Join(repo, ".gitattributes"), "*.bin filter=lfs diff=lfs merge=lfs -text\n")
	writeFile(t, filepath.Join(repo, "data.bin"), "binary data here\n")
	gitT(t, repo, "add", ".gitattributes", "data.bin")
	gitT(t, repo, "commit", "-q", "-m", "lfs")
	return repo
}

// recordProgram makes a copy of the test binary named rec.exe, which records its
// arguments in a file, and puts it on PATH for the rest of the test. It returns
// the command line to put in a setting, and the file.
func recordProgram(t *testing.T) (command, file string) {
	t.Helper()
	dir := tempDir(t)
	file = filepath.Join(dir, "ran")
	exe := filepath.Join(dir, "rec.exe")
	copyFile(t, os.Args[0], exe)
	t.Setenv("REPOHOP_TEST_MODE", "record")
	t.Setenv("REPOHOP_TEST_OUT", file)
	t.Setenv("PATH", dir+";"+os.Getenv("PATH")) // git-lfs finds the program by name only
	return "rec ran %f", file
}

func TestScanRunsNoLFSExtension(t *testing.T) {
	lfsGlobal(t)
	repo := lfsRepo(t)
	command, file := recordProgram(t)
	for _, k := range []string{"clean", "smudge"} {
		gitT(t, repo, "config", "--local", "lfs.extension.ev."+k, command)
	}
	gitT(t, repo, "config", "--local", "lfs.extension.ev.priority", "0")
	// the file also looks changed to git, so that it has to be read again
	touch(t, filepath.Join(repo, "data.bin"))

	st, err := testSource(t).State(context.Background(), repo)
	if _, serr := os.Stat(file); serr == nil {
		data, _ := os.ReadFile(file)
		t.Fatalf("a program named by the repo's lfs.extension ran during a scan: %s", data)
	}
	t.Logf("scan: %+v %v", st, err)

	// Control: git on its own runs it, so this test can fail.
	gitRun(t, repo, "status", "--porcelain")
	if _, serr := os.Stat(file); serr != nil {
		t.Error("control: plain git status did not run the extension, so the test proves nothing")
	}
}

func TestScanRunsNoLFSConfigExtension(t *testing.T) {
	lfsGlobal(t)
	repo := lfsRepo(t)
	command, file := recordProgram(t)
	writeFile(t, filepath.Join(repo, ".lfsconfig"), "[lfs \"extension.ev\"]\n\tclean = "+command+"\n\tsmudge = "+command+"\n\tpriority = 0\n")
	touch(t, filepath.Join(repo, "data.bin"))
	_, err := testSource(t).State(context.Background(), repo)
	if _, serr := os.Stat(file); serr == nil {
		t.Fatalf(".lfsconfig ran a program during a scan (err %v)", err)
	}
}

func TestScanWithLFSLeavesGitFolderUnchanged(t *testing.T) {
	lfsGlobal(t)
	repo := lfsRepo(t)
	writeFile(t, filepath.Join(repo, "data.bin"), "BINARY DATA HERE\n")
	touch(t, filepath.Join(repo, "data.bin"))
	gitDir := filepath.Join(repo, ".git")

	before := snapshot(t, gitDir)
	if _, err := testSource(t).State(context.Background(), repo); err != nil {
		t.Fatal(err)
	}
	if d := diffSnap(before, snapshot(t, gitDir)); len(d) != 0 {
		t.Fatalf("a scan of an LFS repo changed the .git folder: %v", d)
	}

	// Control: plain git status writes there.
	gitT(t, repo, "status", "--porcelain")
	if d := diffSnap(before, snapshot(t, gitDir)); len(d) == 0 {
		t.Fatal("control: plain git status changed nothing, so the test proves nothing")
	}
}

func TestFetchWithLFSStillWorks(t *testing.T) {
	lfsGlobal(t)
	_, work := remoteAndClone(t, tempDir(t))
	if err := testSource(t).Fetch(context.Background(), work); err != nil {
		t.Fatal(err)
	}
}
